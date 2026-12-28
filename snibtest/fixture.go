// Package snibtest builds fixture repositories and checks invariant outcomes
// for invariant family tests.
package snibtest

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/paintedwolf-ai/snib"
)

// defaultModule is the go.mod written by Fixture when no module header is
// supplied and files does not provide go.mod.
const defaultModule = "module example.com/fixture\n\ngo 1.23.0\n"

// Fixture writes a repository tree, keyed by repository-relative path, and
// returns a corpus over it using layout. go.mod is added inside the module
// directory unless supplied. A nil files map writes nothing else.
// Fixtures load offline even when the environment sets GOPROXY. Supply external
// dependencies as local modules with require and replace in the fixture go.mod.
func Fixture(t *testing.T, layout snib.Layout, moduleHeader string, files map[string]string) *snib.Corpus {
	t.Helper()
	root := t.TempDir()
	files = With(files, nil)
	if moduleHeader == "" {
		moduleHeader = defaultModule
	}
	modPrefix := ""
	if layout.ModuleSubdir != "" && layout.ModuleSubdir != "." {
		modPrefix = strings.Trim(filepath.ToSlash(layout.ModuleSubdir), "/") + "/"
	}
	goModPath := modPrefix + "go.mod"
	if _, ok := files[goModPath]; !ok {
		files[goModPath] = moduleHeader
	}
	for _, dir := range layout.FixturePlaceholders {
		dir = strings.Trim(filepath.ToSlash(dir), "/")
		if len(files) > 1 && !hasPrefix(files, modPrefix+dir+"/") {
			files[modPrefix+dir+"/placeholder/placeholder.go"] = "package placeholder\n"
		}
	}
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("create directory %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write file %s: %v", p, err)
		}
	}
	return snib.LoadFixture(root, layout)
}

func hasPrefix(files map[string]string, prefix string) bool {
	for rel := range files {
		if strings.HasPrefix(rel, prefix) {
			return true
		}
	}
	return false
}

// With returns files plus overrides; an empty override deletes the path.
func With(files map[string]string, overrides map[string]string) map[string]string {
	out := make(map[string]string, len(files)+len(overrides))
	for rel, body := range files {
		out[rel] = body
	}
	for rel, body := range overrides {
		if body == "" {
			delete(out, rel)
			continue
		}
		out[rel] = body
	}
	return out
}

// Rule returns an invariant of a family by name.
func Rule(t *testing.T, family snib.Family, name string) snib.Invariant {
	t.Helper()
	if r, ok := family.Rule(name); ok {
		return r
	}
	t.Fatalf("family %s has no rule %s", family.Name, name)
	return snib.Invariant{}
}

// Bare returns rule without its exemptions, which name repository files a
// fixture does not hold.
func Bare(r snib.Invariant) snib.Invariant {
	r.Exempt = nil
	return r
}

// Outcome names what an evaluation found, for table tests.
type Outcome int

const (
	Passes Outcome = iota
	Violates
	Unresolved
	MissesAnchor
	StaleExemption
	Fails
	UndeclaredTarget
	UnknownTarget
	PromotedTarget
)

func (o Outcome) String() string {
	return [...]string{
		"passes",
		"violates",
		"has unresolved references",
		"misses an anchor",
		"has a stale exemption",
		"fails to load",
		"targets an undeclared object", "targets an uncertain declaration", "targets a promoted method",
	}[o]
}

// Expect asserts the single kind of result an evaluation produced and, for
// violations or unresolved references, how many when count > 0.
func Expect(t *testing.T, res snib.Result, want Outcome, count int) {
	t.Helper()
	got := Passes
	switch {
	case res.Err != nil:
		got = Fails
	case len(res.MissingAnchors) > 0:
		got = MissesAnchor
	case len(res.TargetFailures) > 0:
		for _, f := range res.TargetFailures {
			switch f.Reason {
			case snib.TargetUndeclared:
				got = UndeclaredTarget
			case snib.TargetUnknown:
				got = UnknownTarget
			case snib.TargetPromoted:
				got = PromotedTarget
			default:
				t.Fatalf("unknown target failure: %v", f)
			}
			if got != want {
				t.Fatalf("rule %s, want it to %s: %s", got, want, res)
			}
		}
		if count > 0 && len(res.TargetFailures) != count {
			t.Fatalf("%d target failures, want %d: %s", len(res.TargetFailures), count, res)
		}
	case len(res.StaleExemptions) > 0:
		got = StaleExemption
	case len(res.Unresolved) > 0:
		got = Unresolved
	case len(res.Violations) > 0:
		got = Violates
	}
	if got != want {
		t.Fatalf("rule %s, want it to %s:\n%s", got, want, res)
	}
	if want == Violates && count > 0 && len(res.Violations) != count {
		t.Fatalf("%d violations, want %d:\n%s", len(res.Violations), count, res)
	}
	if want == Unresolved && count > 0 && len(res.Unresolved) != count {
		t.Fatalf("%d unresolved references, want %d:\n%s", len(res.Unresolved), count, res)
	}
}

// ExpectSite asserts that findings contains at least one entry matching file,
// line, column, and id.
func ExpectSite(t *testing.T, findings []snib.Finding, file string, line, column int, id snib.ID) {
	t.Helper()
	enrolled.expectSite(t, findings, file, line, column, id)
}

func (c coverage) expectSite(t *testing.T, findings []snib.Finding, file string, line, column int, id snib.ID) {
	t.Helper()
	for _, f := range findings {
		if f.File == file && f.Line == line && f.Column == column &&
			f.Call == id.Call && f.Name == id.Finding && f.Key == id.Key {
			c.record(f)
			return
		}
	}
	t.Fatalf("no finding at %s:%d:%d (%s) in:\n%s", file, line, column, id, formatFindings(findings))
}

// ExpectSites asserts that findings has the same length as want and matches
// each entry's Call, Name, File, Line, Column, Key, and Evidence in order.
func ExpectSites(t *testing.T, findings []snib.Finding, want []snib.Finding) {
	t.Helper()
	if len(findings) != len(want) {
		t.Fatalf("got %d findings, want %d:\ngot:\n%s\nwant:\n%s", len(findings), len(want), formatFindings(findings), formatFindings(want))
	}
	for i := range want {
		g, w := findings[i], want[i]
		if g.Call != w.Call || g.Name != w.Name ||
			g.File != w.File || g.Line != w.Line || g.Column != w.Column || g.Key != w.Key ||
			!slices.Equal(g.Evidence, w.Evidence) {
			t.Fatalf("finding[%d] = (%q/%q %q:%d:%d key=%q evidence=%+v), want (%q/%q %q:%d:%d key=%q evidence=%+v):\ngot:\n%s",
				i, g.Call, g.Name, g.File, g.Line, g.Column, g.Key, g.Evidence,
				w.Call, w.Name, w.File, w.Line, w.Column, w.Key, w.Evidence,
				formatFindings(findings))
		}
	}
	for _, f := range findings {
		enrolled.record(f)
	}
}

func formatFindings(findings []snib.Finding) string {
	if len(findings) == 0 {
		return "  (none)"
	}
	var b strings.Builder
	for _, f := range findings {
		fmt.Fprintf(&b, "  - %s\n", f)
	}
	return strings.TrimRight(b.String(), "\n")
}
