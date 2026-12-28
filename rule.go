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
			rule.boundName = rule.Name
			return rule, true
		}
	}
	return Invariant{}, false
}

// Invariant is one checked property of a repository. Check reports through the
// Run; it never touches testing.T.
type Invariant struct {
	family    string
	boundName string
	Name      string
	// Claim states the repository property and why it matters.
	Claim string
	// Anchors must resolve in the corpus, so a rename cannot silence the invariant.
	Anchors []Anchor
	// Exempt entries are consumed by Run.Exempt and built-in checks; one never consumed fails.
	Exempt []Exemption
	Check  func(*Run)
}

// ID identifies a finding within a rule by call ID, finding name, and key.
// Call and Finding must match ^[a-z][a-z0-9_]*$.
type ID struct {
	Call    string
	Finding string
	Key     string
}

// String renders the finding identity.
func (id ID) String() string {
	if id.Key == "" {
		return id.Call + "/" + id.Finding
	}
	return id.Call + "/" + id.Finding + ":" + id.Key
}

func isValidIdent(s string) bool {
	if len(s) == 0 {
		return false
	}
	if s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// Exemption permits every violation in the rule matching Call, Finding, and Key.
// All four fields are required.
type Exemption struct {
	Call    string
	Finding string
	Key     string
	Reason  string
}

func (e Exemption) id() ID {
	return ID{Call: e.Call, Finding: e.Finding, Key: e.Key}
}

// Finding is one structured violation or unresolved reference recorded during
// evaluation.
type Finding struct {
	Call     string
	Name     string
	File     string
	Line     int
	Column   int
	Key      string
	Message  string
	Reason   UnresolvedReason
	Evidence []InputSite
	pos      token.Pos
	origin   violationSite
}

type violationSite struct {
	family, rule, call, name, file, key string
	line, column                        int
}

// ViolationRule identifies an unchanged violation site for the snibtest fixture check.
// Unresolved findings and rules evaluated outside a family carry no identity.
func (f Finding) ViolationRule() (family, rule string, ok bool) {
	v := f.origin
	if v.family == "" || v.rule == "" ||
		v.call != f.Call || v.name != f.Name ||
		v.file != f.File || v.line != f.Line || v.column != f.Column || v.key != f.Key {
		return "", "", false
	}
	return v.family, v.rule, true
}

// ID returns the finding's identity.
func (f Finding) ID() ID {
	return ID{Call: f.Call, Finding: f.Name, Key: f.Key}
}

// String renders the finding for diagnostic output.
func (f Finding) String() string {
	site := ""
	if f.File != "" {
		if f.Column > 0 {
			site = fmt.Sprintf("%s:%d:%d", f.File, f.Line, f.Column)
		} else {
			site = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
	}
	if f.Reason != ReasonNone {
		msg := f.Reason.String()
		if f.Message != "" {
			msg += ": " + f.Message
		}
		if site != "" {
			return site + ": " + msg
		}
		return msg
	}
	msg := f.Message
	if site != "" {
		msg = site + ": " + msg
	}
	if f.Call != "" || f.Name != "" || f.Key != "" {
		msg += fmt.Sprintf(" [%s]", f.ID())
	}
	return msg
}

// Result is what one evaluation found.
type Result struct {
	TargetFailures []TargetFailure
	// Family is empty for a rule selected without Family.Rule.
	Family             string
	Rule               string
	Claim              string
	Violations         []Finding
	Unresolved         []Finding
	MissingAnchors     []Finding
	StaleExemptions    []ID
	ConsumedExemptions []ID
	// Unexamined lists non-test Go files in scope that no build context compiled.
	Unexamined []string
	// Err is a load failure, usage error, or empty selection; it ends the check.
	Err error
}

// SiteError is an error associated with a call ID and source site.
type SiteError struct {
	Call    string
	File    string
	Line    int
	Column  int
	Message string
}

// Error renders the site error for diagnostic output.
func (e *SiteError) Error() string {
	var loc string
	if e.File != "" {
		if e.Column > 0 {
			loc = fmt.Sprintf("%s:%d:%d", e.File, e.Line, e.Column)
		} else if e.Line > 0 {
			loc = fmt.Sprintf("%s:%d", e.File, e.Line)
		} else {
			loc = e.File
		}
	}
	if loc != "" && e.Call != "" {
		return fmt.Sprintf("%s (%s): %s", loc, e.Call, e.Message)
	}
	if loc != "" {
		return fmt.Sprintf("%s: %s", loc, e.Message)
	}
	if e.Call != "" {
		return fmt.Sprintf("%s: %s", e.Call, e.Message)
	}
	return e.Message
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
	var stale []string
	for _, id := range r.StaleExemptions {
		stale = append(stale, id.String())
	}
	section("invalid targets", targets)
	findings("violations", r.Violations)
	findings("unresolved references", r.Unresolved)
	findings("anchors not found", r.MissingAnchors)
	section("exemptions that match nothing", stale)
	section("unexamined files", r.Unexamined)
	return b.String()
}

type unresolvedKey struct {
	pos    token.Pos
	file   string
	line   int
	column int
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
	exempt         map[ID]bool
	extraStale     map[ID]bool
	unexamined     map[string]bool
	builtinCalls   map[string]bool
	customCalls    map[string]bool
	violations     []Finding
	unresolved     []Finding
	missingAnchors []Finding
	seenUnresolved map[unresolvedKey]bool
	evidenceFailed bool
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
				f.origin = violationSite{
					family: rule.family,
					rule:   rule.Name,
					call:   f.Call,
					name:   f.Name,
					file:   f.File,
					key:    f.Key,
					line:   f.Line,
					column: f.Column,
				}
			}
		}
	}()
	if rule.family != "" && rule.Name != rule.boundName {
		return Result{Err: fmt.Errorf("rule %s/%s was renamed to %q after selection", rule.family, rule.boundName, rule.Name)}
	}
	if strings.TrimSpace(rule.Name) == "" {
		return Result{Err: fmt.Errorf("rule needs a name")}
	}
	if strings.TrimSpace(rule.Claim) == "" {
		return Result{Err: fmt.Errorf("rule %s needs a claim", rule.Name)}
	}
	if rule.Check == nil {
		return Result{Err: fmt.Errorf("rule %s has no check", rule.Name)}
	}
	if len(rule.Anchors) == 0 {
		return Result{Err: fmt.Errorf("rule %s names no anchor", rule.Name)}
	}
	run := &Run{
		Corpus:       c,
		rule:         &rule,
		exempt:       map[ID]bool{},
		builtinCalls: map[string]bool{},
		customCalls:  map[string]bool{},
	}
	for _, ex := range rule.Exempt {
		if !isValidIdent(ex.Call) {
			return Result{Err: fmt.Errorf("exemption %s has invalid call ID %q", ex.id(), ex.Call)}
		}
		if !isValidIdent(ex.Finding) {
			return Result{Err: fmt.Errorf("exemption %s has invalid finding name %q", ex.id(), ex.Finding)}
		}
		if strings.TrimSpace(ex.Key) == "" || strings.TrimSpace(ex.Reason) == "" {
			return Result{Err: fmt.Errorf("exemption %s needs a call, finding, key, and reason", ex.id())}
		}
		id := ex.id()
		if _, dup := run.exempt[id]; dup {
			return Result{Err: fmt.Errorf("exemption %s is listed twice", id)}
		}
		run.exempt[id] = false
	}
	for _, anchor := range rule.Anchors {
		if err := anchor.resolve(c); err != nil {
			var failure abort
			if errors.As(err, &failure) {
				return Result{Err: failure.err}
			}
			var file string
			if af, ok := anchor.(anchorFunc); ok {
				file = af.file
				if af.moduleRel {
					file = c.corpusRel(file)
				}
			}
			res.MissingAnchors = append(res.MissingAnchors, Finding{
				File:    file,
				Message: fmt.Sprintf("%s: %v", anchor, err),
			})
		}
	}
	if len(res.MissingAnchors) > 0 {
		sortFindings(res.MissingAnchors)
		return res
	}
	defer func() {
		res.TargetFailures = run.targetFailures
		if len(run.unexamined) > 0 {
			res.Unexamined = make([]string, 0, len(run.unexamined))
			for f := range run.unexamined {
				res.Unexamined = append(res.Unexamined, f)
			}
			sort.Strings(res.Unexamined)
		}
		if p := recover(); p != nil {
			failure, ok := p.(abort)
			if !ok {
				panic(p)
			}
			res.Err = failure.err
		}
		if len(run.missingAnchors) > 0 {
			res.MissingAnchors = append(res.MissingAnchors, run.missingAnchors...)
			sortFindings(res.MissingAnchors)
		}
		if len(run.violations) > 0 {
			res.Violations = append([]Finding(nil), run.violations...)
			sortFindings(res.Violations)
		}
		if len(run.unresolved) > 0 {
			res.Unresolved = append([]Finding(nil), run.unresolved...)
			sortFindings(res.Unresolved)
		}
	}()
	rule.Check(run)
	seenStale := map[ID]bool{}
	for id, used := range run.exempt {
		if used {
			res.ConsumedExemptions = append(res.ConsumedExemptions, id)
		} else {
			seenStale[id] = true
			res.StaleExemptions = append(res.StaleExemptions, id)
		}
	}
	for id := range run.extraStale {
		if !seenStale[id] {
			seenStale[id] = true
			res.StaleExemptions = append(res.StaleExemptions, id)
		}
	}
	sortIDs(res.ConsumedExemptions)
	sortIDs(res.StaleExemptions)
	return res
}

// Fatal ends the check with err. A nil error still fails the check.
func (r *Run) Fatal(err error) {
	if err == nil {
		err = errors.New("snib: Fatal called with nil error")
	}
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

// InputSite locates a violation or evidence item in a repository-relative file.
// Line and Column are one-based byte offsets; zero means unknown.
type InputSite struct {
	File   string
	Line   int
	Column int
	Key    string
}

func (r *Run) validateID(id ID, requireKey bool) {
	if !isValidIdent(id.Call) {
		r.Fatalf("invalid call ID %q (must match ^[a-z][a-z0-9_]*$)", id.Call)
	}
	if !isValidIdent(id.Finding) {
		r.Fatalf("invalid finding name %q (must match ^[a-z][a-z0-9_]*$)", id.Finding)
	}
	if requireKey {
		if strings.TrimSpace(id.Key) == "" {
			r.Fatalf("finding %s requires a non-blank key", id)
		}
	} else if id.Key != "" {
		r.Fatalf("siteless finding %s must have an empty key", id)
	}
}

func (r *Run) registerBuiltinCall(callID string) {
	if r.inPart {
		r.Fatalf("RunPart %q cannot run a built-in check. Run checks from the rule instead", r.partName)
	}
	if !isValidIdent(callID) {
		r.Fatalf("invalid call ID %q (must match ^[a-z][a-z0-9_]*$)", callID)
	}
	if r.builtinCalls[callID] {
		r.Fatalf("duplicate call ID %q in rule", callID)
	}
	if r.customCalls[callID] {
		r.Fatalf("call ID %q collides with a custom finding in the same rule", callID)
	}
	if r.builtinCalls == nil {
		r.builtinCalls = map[string]bool{}
	}
	r.builtinCalls[callID] = true
}

func (r *Run) useCustomCall(callID string) {
	if r.builtinCalls[callID] {
		r.Fatalf("custom call ID %q collides with a built-in check in the same rule", callID)
	}
	if r.customCalls == nil {
		r.customCalls = map[string]bool{}
	}
	r.customCalls[callID] = true
}

// BeginCheck registers a built-in check call ID for this rule.
// Call IDs must match ^[a-z][a-z0-9_]*$ and be unique within the rule.
func (r *Run) BeginCheck(callID string) {
	r.registerBuiltinCall(callID)
}

func (r *Run) corpusFileLineCol(pos token.Pos) (string, int, int) {
	if !pos.IsValid() || r.Corpus == nil {
		return "", 0, 0
	}
	file, line, col := r.Go().fileLineCol(pos)
	return r.Corpus.corpusRel(file), line, col
}

// ReportCheckAt records a built-in check violation at a Go source position
// unless id is exempt. The call ID must have been registered with BeginCheck.
func (r *Run) ReportCheckAt(pos token.Pos, id ID, format string, args ...any) {
	if r.inPart {
		r.Fatalf("RunPart %q cannot report a violation. Report from the rule instead", r.partName)
	}
	r.validateID(id, true)
	if !r.builtinCalls[id.Call] {
		r.Fatalf("built-in call ID %q was not registered with BeginCheck", id.Call)
	}
	if !pos.IsValid() || r.Corpus == nil {
		r.Fatalf("ReportCheckAt requires a Go position")
	}
	file, line, col := r.corpusFileLineCol(pos)
	if file == "" || line <= 0 {
		r.Fatalf("ReportCheckAt position is outside the corpus")
	}
	r.reportViolation(id, InputSite{File: file, Line: line, Column: col, Key: id.Key}, pos, nil, format, args...)
}

// RecordTargetFailure records an invalid target failure on this run.
func (r *Run) RecordTargetFailure(f TargetFailure) {
	r.recordTarget(f)
}

// RecordStaleExemption records an unused owner or stale unexamined-file entry.
func (r *Run) RecordStaleExemption(id ID) {
	if r.inPart {
		r.Fatalf("RunPart %q cannot record stale exemptions", r.partName)
	}
	if r.extraStale == nil {
		r.extraStale = map[ID]bool{}
	}
	r.extraStale[id] = true
}

// RecordUnexamined records module-relative paths of non-test Go files in scope
// that no build context compiled.
func (r *Run) RecordUnexamined(files ...string) {
	if len(files) == 0 {
		return
	}
	if r.unexamined == nil {
		r.unexamined = map[string]bool{}
	}
	for _, f := range files {
		if f != "" {
			r.unexamined[cleanRel(f)] = true
		}
	}
}

func (r *Run) validateInputSite(site InputSite) {
	r.validateInputSiteFor("", site)
}

func (r *Run) validateInputSiteFor(callID string, site InputSite) {
	if !fs.ValidPath(site.File) || site.File == "." || strings.Contains(site.File, `\`) || !filepath.IsLocal(site.File) || site.Line < 0 || site.Column < 0 {
		if callID != "" {
			r.Fatal(&SiteError{Call: callID, Message: fmt.Sprintf("invalid input site %+v", site)})
		}
		r.Fatalf("invalid input site %+v", site)
	}
}

// ReportInput records a data violation unless its id is exempt.
func (r *Run) ReportInput(site InputSite, id ID, format string, args ...any) {
	if r.inPart {
		r.Fatalf("RunPart %q cannot report a violation. Report from the rule instead", r.partName)
	}
	r.validateInputSite(site)
	r.validateID(id, true)
	r.useCustomCall(id.Call)
	site.Key = id.Key
	r.reportViolation(id, site, token.NoPos, nil, format, args...)
}

// Report records a siteless violation. A siteless finding must have an empty
// key and cannot be exempted.
func (r *Run) Report(id ID, format string, args ...any) {
	if r.inPart {
		r.Fatalf("RunPart %q cannot report a violation. Report from the rule instead", r.partName)
	}
	r.validateID(id, false)
	r.useCustomCall(id.Call)
	r.violations = append(r.violations, Finding{
		Call:    id.Call,
		Name:    id.Finding,
		Message: fmt.Sprintf(format, args...),
	})
}

// ReportAt records a violation at a Go source position unless id is exempt.
// Use ReportInput for data and Report for a siteless summary.
func (r *Run) ReportAt(pos token.Pos, id ID, format string, args ...any) {
	if r.inPart {
		r.Fatalf("RunPart %q cannot report a violation. Report from the rule instead", r.partName)
	}
	r.validateID(id, true)
	r.useCustomCall(id.Call)
	if !pos.IsValid() || r.Corpus == nil {
		r.Fatalf("ReportAt requires a Go position")
	}
	file, line, col := r.corpusFileLineCol(pos)
	if file == "" || line <= 0 {
		r.Fatalf("ReportAt position is outside the corpus")
	}
	r.reportViolation(id, InputSite{File: file, Line: line, Column: col, Key: id.Key}, pos, nil, format, args...)
}

func (r *Run) reportViolation(id ID, site InputSite, pos token.Pos, evidence []InputSite, format string, args ...any) {
	if r.inPart {
		r.Fatalf("RunPart %q cannot report a violation. Report from the rule instead", r.partName)
	}
	if id.Key != "" && r.exemptID(id) {
		return
	}
	if pos.IsValid() && site.File == "" && r.Corpus != nil {
		site.File, site.Line, site.Column = r.corpusFileLineCol(pos)
	}
	r.violations = append(r.violations, Finding{
		Call:     id.Call,
		Name:     id.Finding,
		File:     site.File,
		Line:     site.Line,
		Column:   site.Column,
		Key:      id.Key,
		Message:  fmt.Sprintf(format, args...),
		Evidence: evidence,
		pos:      pos,
	})
}

// ReportMissingAnchor records a located missing-anchor finding on Result.MissingAnchors.
func (r *Run) ReportMissingAnchor(site InputSite, format string, args ...any) {
	if site.File != "" {
		r.validateInputSite(site)
	}
	r.evidenceFailed = true
	r.missingAnchors = append(r.missingAnchors, Finding{
		File:    site.File,
		Line:    site.Line,
		Column:  site.Column,
		Message: r.sanitizeDetail(fmt.Sprintf(format, args...)),
	})
}

// RecordUnresolved records a located unresolved-evidence finding on Result.Unresolved.
func (r *Run) RecordUnresolved(site InputSite, format string, args ...any) {
	if site.File != "" {
		r.validateInputSite(site)
	}
	r.evidenceFailed = true
	r.addUnresolved(Finding{
		File:    site.File,
		Line:    site.Line,
		Column:  site.Column,
		Message: r.sanitizeDetail(fmt.Sprintf(format, args...)),
		Reason:  ReasonUnresolvedEvidence,
	})
}

func (r *Run) recordEvidenceUnresolved(pos token.Pos, format string, args ...any) {
	r.evidenceFailed = true
	var file string
	var line, col int
	if pos.IsValid() && r.Corpus != nil {
		file, line, col = r.corpusFileLineCol(pos)
	}
	r.addUnresolved(Finding{
		File:    file,
		Line:    line,
		Column:  col,
		Message: r.sanitizeDetail(fmt.Sprintf(format, args...)),
		Reason:  ReasonUnresolvedEvidence,
		pos:     pos,
	})
}

func (r *Run) recordUnresolved(res Resolution) {
	if !res.IsUnresolved() {
		return
	}
	var file string
	var line, col int
	if res.pos.IsValid() && r.Corpus != nil {
		modFile, l, c := r.Go().fileLineCol(res.pos)
		line, col = l, c
		if res.reason == ReasonUnknownImportName && r.Corpus.fixture {
			if f, ok := r.Go().file(modFile); ok {
				if err := f.importNameError(); err != nil {
					panic(abort{err})
				}
			}
		}
		file = r.Corpus.corpusRel(modFile)
	}
	r.addUnresolved(Finding{
		File:    file,
		Line:    line,
		Column:  col,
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
	if !f.pos.IsValid() {
		key.file = f.File
		key.line = f.Line
		key.column = f.Column
	}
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
		if a.Call != b.Call {
			return a.Call < b.Call
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		if a.Reason != b.Reason {
			return a.Reason < b.Reason
		}
		if a.pos != b.pos {
			return a.pos < b.pos
		}
		return a.Message < b.Message
	})
}

func sortIDs(ids []ID) {
	sort.Slice(ids, func(i, j int) bool {
		a, b := ids[i], ids[j]
		if a.Call != b.Call {
			return a.Call < b.Call
		}
		if a.Finding != b.Finding {
			return a.Finding < b.Finding
		}
		return a.Key < b.Key
	})
}

func (r *Run) exemptID(id ID) bool {
	if _, ok := r.exempt[id]; !ok {
		return false
	}
	r.exempt[id] = true
	return true
}

// Exempt reports whether id is exempt, and marks the exemption as used.
func (r *Run) Exempt(id ID) bool {
	if r.inPart {
		r.Fatalf("RunPart %q cannot call Exempt; check exemptions from the rule instead", r.partName)
	}
	r.validateID(id, true)
	r.useCustomCall(id.Call)
	return r.exemptID(id)
}

// Expect fails the check when a selection is empty.
func (r *Run) Expect(n int, what string) {
	if n == 0 {
		r.Fatalf("empty selection: %s", what)
	}
}

// Projection selects whether Go evidence extracts constant string values or
// named constant identities.
type Projection int

const (
	// Value extracts the constant string value from the type checker.
	Value Projection = iota
	// ByIdentity extracts a named constant's identity ("pkgDir.Name").
	ByIdentity
)

func (p Projection) String() string {
	switch p {
	case Value:
		return "Value"
	case ByIdentity:
		return "ByIdentity"
	default:
		return fmt.Sprintf("Projection(%d)", p)
	}
}

// Item identifies a comparison key at its declaration.
type Item struct {
	pos     token.Pos
	site    InputSite
	proj    Projection
	derived bool
}

// GoItem identifies key at a Go position in this corpus.
func GoItem(key string, pos token.Pos) Item {
	return Item{pos: pos, site: InputSite{Key: key}, proj: Value}
}

// InputItem identifies a data entry by its site and key.
func InputItem(site InputSite) Item {
	return Item{site: site, proj: Value}
}

// Key returns the item's comparison key.
func (i Item) Key() string { return i.site.Key }

// Site returns the item's located site.
func (i Item) Site() InputSite { return i.site }

// Derived reports whether the item came from a derived collection whose
// compiler representation has already merged duplicates.
func (i Item) Derived() bool { return i.derived }

// AsDerived returns a copy of i marked as derived.
func (i Item) AsDerived() Item {
	i.derived = true
	return i
}

// WithKey returns a copy of i with its key replaced, keeping its site and metadata.
func (i Item) WithKey(key string) Item {
	i.site.Key = key
	return i
}

// Projection returns whether i carries a string value or a named constant identity.
func (i Item) Projection() Projection { return i.proj }

// Side names one source of a collection. An empty side needs a nonblank AllowEmptyReason.
type Side struct {
	Name             string
	Items            []Item
	AllowEmptyReason string
}

type resolvedItem struct {
	key     string
	site    InputSite
	pos     token.Pos
	proj    Projection
	derived bool
}

func (r *Run) resolveSide(callID string, side Side) ([]resolvedItem, bool) {
	if strings.TrimSpace(side.Name) == "" {
		r.Fatal(&SiteError{Call: callID, Message: "comparison needs a side name"})
	}
	if len(side.Items) == 0 {
		if strings.TrimSpace(side.AllowEmptyReason) != "" {
			return nil, true
		}
		if side.Items == nil && r.evidenceFailed {
			return nil, false
		}
		r.Fatal(&SiteError{Call: callID, Message: fmt.Sprintf("empty comparison side %q", side.Name)})
	}
	out := make([]resolvedItem, 0, len(side.Items))
	for _, item := range side.Items {
		var site InputSite
		if item.pos.IsValid() {
			if r.Corpus == nil {
				r.Fatal(&SiteError{Call: callID, Message: fmt.Sprintf("invalid Go item %q in %s: no corpus", item.site.Key, side.Name)})
			}
			file, line, col := r.corpusFileLineCol(item.pos)
			if file == "" || line <= 0 {
				r.Fatal(&SiteError{Call: callID, Message: fmt.Sprintf("invalid Go item %q in %s: position outside corpus", item.site.Key, side.Name)})
			}
			site = InputSite{File: file, Line: line, Column: col, Key: item.site.Key}
		} else {
			r.validateInputSiteFor(callID, item.site)
			site = item.site
		}
		if strings.TrimSpace(site.Key) == "" {
			r.Fatal(&SiteError{
				Call:    callID,
				File:    site.File,
				Line:    site.Line,
				Column:  site.Column,
				Message: fmt.Sprintf("blank key in %s", side.Name),
			})
		}
		out = append(out, resolvedItem{
			key:     site.Key,
			site:    site,
			pos:     item.pos,
			proj:    item.proj,
			derived: item.derived,
		})
	}
	return out, true
}

func (r *Run) checkProjections(callID string, sides ...[]resolvedItem) {
	var have bool
	var want Projection
	for _, items := range sides {
		for _, item := range items {
			if !have {
				want = item.proj
				have = true
				continue
			}
			if item.proj != want {
				r.Fatal(&SiteError{Call: callID, Message: fmt.Sprintf("mixed projections in %s: cannot compare %s and %s items", callID, want, item.proj)})
			}
		}
	}
}

func (r *Run) validateTwoSideNames(callID string, left, right Side) {
	if strings.TrimSpace(left.Name) == "" || strings.TrimSpace(right.Name) == "" {
		r.Fatal(&SiteError{Call: callID, Message: "comparison needs a side name"})
	}
	if strings.TrimSpace(left.Name) == strings.TrimSpace(right.Name) {
		r.Fatal(&SiteError{Call: callID, Message: fmt.Sprintf("comparison needs distinct side names, got %q and %q", left.Name, right.Name)})
	}
}

// ExactCoverage checks that each key occurs exactly once on each side and that
// both sides hold the same keys.
func (r *Run) ExactCoverage(callID string, declared, registered Side) {
	r.registerBuiltinCall(callID)
	r.validateTwoSideNames(callID, declared, registered)
	declItems, ok1 := r.resolveSide(callID, declared)
	regItems, ok2 := r.resolveSide(callID, registered)
	if !ok1 || !ok2 {
		return
	}
	r.checkProjections(callID, declItems, regItems)

	declFirst := make(map[string]resolvedItem, len(declItems))
	var declDups []struct {
		dup   resolvedItem
		first resolvedItem
	}
	for _, item := range declItems {
		if first, exists := declFirst[item.key]; exists {
			declDups = append(declDups, struct {
				dup   resolvedItem
				first resolvedItem
			}{dup: item, first: first})
		} else {
			declFirst[item.key] = item
		}
	}

	regFirst := make(map[string]resolvedItem, len(regItems))
	var regDups []struct {
		dup   resolvedItem
		first resolvedItem
	}
	for _, item := range regItems {
		if first, exists := regFirst[item.key]; exists {
			regDups = append(regDups, struct {
				dup   resolvedItem
				first resolvedItem
			}{dup: item, first: first})
		} else {
			regFirst[item.key] = item
		}
	}

	for _, d := range declDups {
		id := ID{Call: callID, Finding: "duplicate_in_declared", Key: d.dup.key}
		r.reportViolation(id, d.dup.site, d.dup.pos, []InputSite{d.first.site}, "duplicate key %q in %s", d.dup.key, declared.Name)
	}
	for _, d := range regDups {
		id := ID{Call: callID, Finding: "duplicate_in_registered", Key: d.dup.key}
		r.reportViolation(id, d.dup.site, d.dup.pos, []InputSite{d.first.site}, "duplicate key %q in %s", d.dup.key, registered.Name)
	}
	for _, key := range sortedKeys(declFirst) {
		if _, ok := regFirst[key]; !ok {
			item := declFirst[key]
			id := ID{Call: callID, Finding: "only_in_declared", Key: key}
			r.reportViolation(id, item.site, item.pos, nil, "%s is missing %q", registered.Name, key)
		}
	}
	for _, key := range sortedKeys(regFirst) {
		if _, ok := declFirst[key]; !ok {
			item := regFirst[key]
			id := ID{Call: callID, Finding: "only_in_registered", Key: key}
			r.reportViolation(id, item.site, item.pos, nil, "%s is missing %q", declared.Name, key)
		}
	}
}

// EquivalentSets checks that both sides hold the same distinct keys.
// Repetition and order are ignored.
func (r *Run) EquivalentSets(callID string, left, right Side) {
	r.registerBuiltinCall(callID)
	r.validateTwoSideNames(callID, left, right)
	leftItems, ok1 := r.resolveSide(callID, left)
	rightItems, ok2 := r.resolveSide(callID, right)
	if !ok1 || !ok2 {
		return
	}
	r.checkProjections(callID, leftItems, rightItems)

	leftFirst := make(map[string]resolvedItem, len(leftItems))
	for _, item := range leftItems {
		if _, exists := leftFirst[item.key]; !exists {
			leftFirst[item.key] = item
		}
	}
	rightFirst := make(map[string]resolvedItem, len(rightItems))
	for _, item := range rightItems {
		if _, exists := rightFirst[item.key]; !exists {
			rightFirst[item.key] = item
		}
	}

	for _, key := range sortedKeys(leftFirst) {
		if _, ok := rightFirst[key]; !ok {
			item := leftFirst[key]
			id := ID{Call: callID, Finding: "only_in_left", Key: key}
			r.reportViolation(id, item.site, item.pos, nil, "%s is missing %q", right.Name, key)
		}
	}
	for _, key := range sortedKeys(rightFirst) {
		if _, ok := leftFirst[key]; !ok {
			item := rightFirst[key]
			id := ID{Call: callID, Finding: "only_in_right", Key: key}
			r.reportViolation(id, item.site, item.pos, nil, "%s is missing %q", left.Name, key)
		}
	}
}

// Subset checks that every member key appears in allowed.
func (r *Run) Subset(callID string, members, allowed Side) {
	r.registerBuiltinCall(callID)
	r.validateTwoSideNames(callID, members, allowed)
	memberItems, ok1 := r.resolveSide(callID, members)
	allowedItems, ok2 := r.resolveSide(callID, allowed)
	if !ok1 || !ok2 {
		return
	}
	r.checkProjections(callID, memberItems, allowedItems)

	allowedSet := make(map[string]bool, len(allowedItems))
	for _, item := range allowedItems {
		allowedSet[item.key] = true
	}
	for _, item := range memberItems {
		if !allowedSet[item.key] {
			id := ID{Call: callID, Finding: "not_allowed", Key: item.key}
			r.reportViolation(id, item.site, item.pos, nil, "%q in %s is not in %s", item.key, members.Name, allowed.Name)
		}
	}
}

// Unique checks that no key occurs more than once in members.
func (r *Run) Unique(callID string, members Side) {
	r.registerBuiltinCall(callID)
	items, ok := r.resolveSide(callID, members)
	if !ok {
		return
	}
	r.checkProjections(callID, items)
	for _, item := range items {
		if item.derived {
			r.Fatal(&SiteError{
				Call:    callID,
				File:    item.site.File,
				Line:    item.site.Line,
				Column:  item.site.Column,
				Message: fmt.Sprintf("Unique cannot check derived items in %s", members.Name),
			})
		}
	}

	firstSeen := make(map[string]resolvedItem, len(items))
	for _, item := range items {
		if first, exists := firstSeen[item.key]; exists {
			id := ID{Call: callID, Finding: "duplicate", Key: item.key}
			r.reportViolation(id, item.site, item.pos, []InputSite{first.site}, "duplicate key %q in %s", item.key, members.Name)
		} else {
			firstSeen[item.key] = item
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}
