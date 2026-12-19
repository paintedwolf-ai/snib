// Package snibtest builds fixture repositories and checks invariant outcomes
// for invariant family tests.
package snibtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paintedwolf-ai/snib"
)

// DefaultModule is the go.mod written by Fixture when no module header is
// supplied and files does not provide go.mod.
const DefaultModule = "module example.com/fixture\n\ngo 1.23.0\n"

// Fixture writes a repository tree, keyed by repository-relative path, and
// returns a corpus over it using layout. go.mod is added inside the module
// directory unless supplied; a nil files map writes nothing else.
func Fixture(t *testing.T, layout snib.Layout, moduleHeader string, files map[string]string) *snib.Corpus {
	t.Helper()
	root := t.TempDir()
	files = With(files, nil)
	if moduleHeader == "" {
		moduleHeader = DefaultModule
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
	for _, r := range family.Invariants {
		if r.Name == name {
			return r
		}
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
	MissesAnchor
	StaleExemption
	Fails
)

func (o Outcome) String() string {
	return [...]string{"passes", "violates", "misses an anchor", "has a stale exemption", "fails to load"}[o]
}

// Expect asserts the single kind of result an evaluation produced and, for
// violations, how many.
func Expect(t *testing.T, res snib.Result, want Outcome, violations int) {
	t.Helper()
	got := Passes
	switch {
	case res.Err != nil:
		got = Fails
	case len(res.MissingAnchors) > 0:
		got = MissesAnchor
	case len(res.StaleExemptions) > 0:
		got = StaleExemption
	case len(res.Violations) > 0:
		got = Violates
	}
	if got != want {
		t.Fatalf("rule %s, want it to %s:\n%s", got, want, res)
	}
	if want == Violates && violations > 0 && len(res.Violations) != violations {
		t.Fatalf("%d violations, want %d:\n%s", len(res.Violations), violations, strings.Join(res.Violations, "\n"))
	}
}
