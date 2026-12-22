// Package snib evaluates cross-tree repository invariants over one fail-closed
// corpus per test binary. An invariant fails when it finds a violation, when a
// reference cannot be resolved from evidence, when an anchor it names is
// missing, when an exemption it declares matches nothing, when a target
// cannot be established, or when a load error or empty selection ends the check.
package snib

import (
	"errors"
	"fmt"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

// Family is a named table of invariants, each reported as family/name.
type Family struct {
	Name       string
	Invariants []Invariant
}

// Rule selects a named rule and binds its family to subsequent evaluations.
func (f Family) Rule(name string) (Invariant, bool) {
	for _, rule := range f.Invariants {
		if rule.Name == name {
			rule.family = f.Name
			return rule, true
		}
	}
	return Invariant{}, false
}

// Invariant is one checked property of a repository. Check reports through the
// Run; it never touches testing.T.
type Invariant struct {
	family string
	Name   string
	// Claim states the repository property and why it matters.
	Claim string
	// Anchors must resolve in the corpus, so a rename cannot silence the invariant.
	Anchors []Anchor
	// Exempt entries are consumed by Run.Exempt; one never consumed fails.
	Exempt []Exemption
	Check  func(*Run)
}

// Exemption permits one key the invariant would otherwise report. Reason says
// why, in the table, for review.
type Exemption struct {
	Key    string
	Reason string
}

// Finding is one structured violation or unresolved reference recorded during
// evaluation.
type Finding struct {
	File    string
	Line    int
	Key     string
	Message string
	Reason  UnresolvedReason
	pos     token.Pos
	origin  violationSite
}

type violationSite struct {
	family, rule, file, key string
	line                    int
}

// ViolationRule identifies an unchanged violation site for the snibtest fixture check.
// Unresolved findings and rules evaluated outside a family carry no identity.
func (f Finding) ViolationRule() (family, rule string, ok bool) {
	v := f.origin
	if v.family == "" || v.rule == "" || v.file != f.File || v.line != f.Line || v.key != f.Key {
		return "", "", false
	}
	return v.family, v.rule, true
}

// String renders the finding for diagnostic output.
func (f Finding) String() string {
	if f.Reason != ReasonNone {
		msg := f.Reason.String()
		if f.Message != "" {
			msg += ": " + f.Message
		}
		if f.File != "" {
			return fmt.Sprintf("%s:%d: %s", f.File, f.Line, msg)
		}
		return msg
	}
	msg := f.Message
	if f.File != "" {
		msg = fmt.Sprintf("%s:%d: %s", f.File, f.Line, msg)
	}
	if f.Key != "" {
		msg += fmt.Sprintf(" [key: %s]", f.Key)
	}
	return msg
}

// Result is what one evaluation found.
type Result struct {
	TargetFailures []TargetFailure
	// Family is empty for a rule selected without Family.Rule.
	Family          string
	Rule            string
	Claim           string
	Violations      []Finding
	Unresolved      []Finding
	MissingAnchors  []string
	StaleExemptions []string
	// Err is a load failure or an empty selection; it ends the check.
	Err error
}

// Failed reports whether the invariant failed for any reason.
func (r Result) Failed() bool {
	return r.Err != nil || len(r.TargetFailures)+len(r.Violations)+len(r.Unresolved)+len(r.MissingAnchors)+len(r.StaleExemptions) > 0
}

// String renders the result for a test failure.
func (r Result) String() string {
	var b strings.Builder
	if r.Failed() && r.Claim != "" {
		fmt.Fprintln(&b, r.Claim)
	}
	if r.Err != nil {
		fmt.Fprintf(&b, "error: %v\n", r.Err)
	}
	section := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "%s (%d):\n", title, len(items))
		for _, item := range items {
			b.WriteString("  - ")
			b.WriteString(strings.ReplaceAll(item, "\n", "\n    "))
			b.WriteByte('\n')
		}
	}
	findings := func(title string, items []Finding) {
		if len(items) == 0 {
			return
		}
		strs := make([]string, len(items))
		for i, item := range items {
			strs[i] = item.String()
		}
		section(title, strs)
	}
	var targets []string
	for _, failure := range r.TargetFailures {
		targets = append(targets, failure.String())
	}
	section("invalid targets", targets)
	findings("violations", r.Violations)
	findings("unresolved references", r.Unresolved)
	section("anchors not found", r.MissingAnchors)
	section("exemptions that match nothing", r.StaleExemptions)
	return b.String()
}

type unresolvedKey struct {
	pos    token.Pos
	reason UnresolvedReason
}

// Run is the state of one invariant evaluation.
type Run struct {
	targets        map[Identity]TargetFailure
	targetFailures []TargetFailure
	*Corpus
	rule           *Invariant
	partName       string
	inPart         bool
	exempt         map[string]bool
	violations     []Finding
	unresolved     []Finding
	seenUnresolved map[unresolvedKey]bool
}

type abort struct{ err error }

func (a abort) Error() string { return a.err.Error() }

// Evaluate checks one invariant against c.
func Evaluate(c *Corpus, rule Invariant) (res Result) {
	defer func() {
		res.Family, res.Rule, res.Claim = rule.family, rule.Name, rule.Claim
		if rule.family != "" {
			for i := range res.Violations {
				f := &res.Violations[i]
				f.origin = violationSite{rule.family, rule.Name, f.File, f.Key, f.Line}
			}
		}
	}()
	if strings.TrimSpace(rule.Claim) == "" {
		return Result{Err: fmt.Errorf("rule %s needs a claim", rule.Name)}
	}
	if rule.Check == nil {
		return Result{Err: fmt.Errorf("rule %s has no check", rule.Name)}
	}
	if len(rule.Anchors) == 0 {
		return Result{Err: fmt.Errorf("rule %s names no anchor", rule.Name)}
	}
	run := &Run{Corpus: c, rule: &rule, exempt: map[string]bool{}}
	for _, ex := range rule.Exempt {
		if ex.Key == "" || strings.TrimSpace(ex.Reason) == "" {
			return Result{Err: fmt.Errorf("exemption %q needs a key and a reason", ex.Key)}
		}
		if _, dup := run.exempt[ex.Key]; dup {
			return Result{Err: fmt.Errorf("exemption %q is listed twice", ex.Key)}
		}
		run.exempt[ex.Key] = false
	}
	for _, anchor := range rule.Anchors {
		if err := anchor.resolve(c); err != nil {
			var failure abort
			if errors.As(err, &failure) {
				return Result{Err: failure.err}
			}
			res.MissingAnchors = append(res.MissingAnchors, fmt.Sprintf("%s: %v", anchor, err))
		}
	}
	if len(res.MissingAnchors) > 0 {
		return res
	}
	defer func() {
		res.TargetFailures = run.targetFailures
		if p := recover(); p != nil {
			failure, ok := p.(abort)
			if !ok {
				panic(p)
			}
			res.Err = failure.err
		}
	}()
	rule.Check(run)
	res.Violations = run.violations
	sortFindings(res.Violations)
	res.Unresolved = run.unresolved
	sortFindings(res.Unresolved)
	for key, used := range run.exempt {
		if !used {
			res.StaleExemptions = append(res.StaleExemptions, key)
		}
	}
	sort.Strings(res.StaleExemptions)
	return res
}

// Fatal ends the check with err.
func (r *Run) Fatal(err error) {
	panic(abort{err})
}

// Fatalf ends the check with a formatted error.
func (r *Run) Fatalf(format string, args ...any) {
	r.Fatal(fmt.Errorf(format, args...))
}

// Must ends the check when err is not nil.
func (r *Run) Must(err error) {
	if err != nil {
		panic(abort{err})
	}
}

// InputSite locates a violation in a repository-relative input file.
// Line is one-based. Use zero for an input without line numbers.
type InputSite struct {
	File string
	Line int
	Key  string
}

// ReportInput records a data violation unless its key is exempt.
func (r *Run) ReportInput(site InputSite, format string, args ...any) {
	r.validateInput(site)
	r.report(site, token.NoPos, format, args...)
}

func (r *Run) validateInput(site InputSite) {
	if !fs.ValidPath(site.File) || site.File == "." || strings.Contains(site.File, `\`) || !filepath.IsLocal(site.File) || strings.TrimSpace(site.Key) == "" || site.Line < 0 {
		r.Fatalf("invalid input site %+v", site)
	}
}

// Report records a summary without a site.
func (r *Run) Report(format string, args ...any) {
	r.report(InputSite{}, token.NoPos, format, args...)
}

// ReportAt records a violation at a Go source position unless key is exempt.
// Use ReportInput for data and Report for a summary.
func (r *Run) ReportAt(pos token.Pos, key, format string, args ...any) {
	if strings.TrimSpace(key) == "" {
		r.Fatalf("ReportAt requires a key")
	}
	if !pos.IsValid() || r.Corpus == nil {
		r.Fatalf("ReportAt requires a Go position")
	}
	file, line := r.Go().fileLine(pos)
	if file == "" || line <= 0 {
		r.Fatalf("ReportAt position is outside the corpus")
	}
	r.report(InputSite{File: file, Line: line, Key: key}, pos, format, args...)
}

func (r *Run) report(site InputSite, pos token.Pos, format string, args ...any) {
	if r.inPart {
		r.Fatalf("RunPart %q cannot report a violation. Report from the rule instead", r.partName)
	}
	if site.Key != "" && r.Exempt(site.Key) {
		return
	}
	if pos.IsValid() && site.File == "" && r.Corpus != nil {
		site.File, site.Line = r.Go().fileLine(pos)
	}
	r.violations = append(r.violations, Finding{
		File: site.File, Line: site.Line, Key: site.Key,
		Message: fmt.Sprintf(format, args...),
		pos:     pos,
	})
}

func (r *Run) recordUnresolved(res Resolution) {
	if !res.IsUnresolved() {
		return
	}
	var file string
	var line int
	if res.pos.IsValid() && r.Corpus != nil {
		file, line = r.Go().fileLine(res.pos)
		if res.reason == ReasonUnknownImportName && r.Corpus.fixture {
			if f, ok := r.Go().file(file); ok {
				if err := f.importNameError(); err != nil {
					panic(abort{err})
				}
			}
		}
	}
	r.addUnresolved(Finding{
		File:    file,
		Line:    line,
		Message: r.sanitizeDetail(res.detail),
		Reason:  res.reason,
		pos:     res.pos,
	})
}

func (r *Run) addUnresolved(f Finding) {
	if r.seenUnresolved == nil {
		r.seenUnresolved = map[unresolvedKey]bool{}
	}
	key := unresolvedKey{pos: f.pos, reason: f.Reason}
	if r.seenUnresolved[key] {
		return
	}
	r.seenUnresolved[key] = true
	r.unresolved = append(r.unresolved, f)
}

func (r *Run) sanitizeDetail(detail string) string {
	if detail == "" || r.Corpus == nil {
		return detail
	}
	strip := func(dir string) {
		if dir == "" {
			return
		}
		detail = strings.ReplaceAll(detail, dir+"/", "")
		if sep := string(filepath.Separator); sep != "/" {
			detail = strings.ReplaceAll(detail, dir+sep, "")
		}
	}
	dir := r.Corpus.ModuleDir()
	strip(dir)
	if eval, err := filepath.EvalSymlinks(dir); err == nil && eval != dir {
		strip(eval)
	}
	return detail
}

func sortFindings(items []Finding) {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.pos != b.pos {
			return a.pos < b.pos
		}
		if a.Message != b.Message {
			return a.Message < b.Message
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Reason < b.Reason
	})
}

// Exempt reports whether key is exempt, and marks the exemption as used.
func (r *Run) Exempt(key string) bool {
	if r.inPart {
		r.Fatalf("RunPart %q cannot call Exempt; check exemptions from the rule instead", r.partName)
	}
	if _, ok := r.exempt[key]; !ok {
		return false
	}
	r.exempt[key] = true
	return true
}

// Expect fails the check when a selection is empty.
func (r *Run) Expect(n int, what string) {
	if n == 0 {
		r.Fatalf("empty selection: %s", what)
	}
}

// Item identifies a comparison key at its declaration.
type Item struct {
	pos  token.Pos
	site InputSite
}

// GoItem identifies key at a Go position in this corpus.
func GoItem(key string, pos token.Pos) Item {
	return Item{pos: pos, site: InputSite{Key: key}}
}

// InputItem identifies a data entry by its site and exemption key.
func InputItem(site InputSite) Item {
	return Item{site: site}
}

// Side names one source of a set. An empty set needs an explicit reason.
type Side struct {
	Name             string
	Items            []Item
	AllowEmptyReason string
}

// Agree reports each key present on only one side at the site that declares it.
// Both sides are validated before any difference consumes an exemption.
func (r *Run) Agree(left, right Side) {
	if strings.TrimSpace(left.Name) == strings.TrimSpace(right.Name) {
		r.Fatalf("comparison needs distinct side names, got %q and %q", left.Name, right.Name)
	}
	a, b := r.indexSide(left), r.indexSide(right)
	reportMissing := func(have, want map[string]Item, name string) {
		for _, key := range sortedKeys(have) {
			if _, ok := want[key]; !ok {
				item := have[key]
				r.report(item.site, item.pos, "%s is missing %q", name, key)
			}
		}
	}
	reportMissing(a, b, right.Name)
	reportMissing(b, a, left.Name)
}

func (r *Run) indexSide(side Side) map[string]Item {
	if strings.TrimSpace(side.Name) == "" {
		r.Fatalf("comparison needs a side name")
	}
	if len(side.Items) == 0 && strings.TrimSpace(side.AllowEmptyReason) == "" {
		r.Fatalf("empty comparison side %q", side.Name)
	}
	items := make(map[string]Item, len(side.Items))
	for _, item := range side.Items {
		key := item.site.Key
		if _, found := items[key]; found {
			r.Fatalf("duplicate key %q in %s", key, side.Name)
		}
		if item.pos.IsValid() {
			file, line := r.Go().fileLine(item.pos)
			if strings.TrimSpace(key) == "" || file == "" || line <= 0 {
				r.Fatalf("invalid Go item %q in %s", key, side.Name)
			}
		} else {
			r.validateInput(item.site)
		}
		items[key] = item
	}
	return items
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}
