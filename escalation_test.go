package snib

import (
	"go/ast"
	"os"
	"path/filepath"
	"testing"
)

func writeEscalationFixture(t *testing.T, layout Layout, files map[string]string) *Corpus {
	t.Helper()
	root := t.TempDir()
	modDir := layout.moduleDir(root)
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte("module example.com/fixture\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, body := range files {
		abs := filepath.Join(modDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return LoadFixture(root, layout)
}

func TestEvidenceFirstEscalation(t *testing.T) {
	t.Parallel()

	layout := Layout{
		GoRoots:     []string{"."},
		SourceRoots: []string{"."},
	}

	t.Run("clean qualified call in _test.go resolves syntactically without type-checking", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"internal/a/a_test.go": `package a

import (
	"os"
	"testing"
)

func TestClean(t *testing.T) {
	_ = t
	os.Exit(1)
}
`,
		}
		corpus := writeEscalationFixture(t, layout, files)
		defer corpus.Close()

		tf, ok := corpus.Go().file("internal/a/a_test.go")
		if !ok {
			t.Fatal("missing internal/a/a_test.go")
		}
		var callRes, selRes resolution
		ast.Inspect(tf.Syntax(), func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				callRes = corpus.resolveCall(tf, node)
			case *ast.SelectorExpr:
				if node.Sel.Name == "Exit" {
					selRes = corpus.resolveSelector(tf, node)
				}
			}
			return true
		})
		if !callRes.IsResolved() || !callRes.Object.Is("os", "Exit") {
			t.Fatalf("resolveCall = %+v, want resolved os.Exit", callRes)
		}
		if !selRes.IsResolved() || !selRes.Object.Is("os", "Exit") {
			t.Fatalf("resolveSelector = %+v, want resolved os.Exit", selRes)
		}
		var gotRefs []Reference
		res := Evaluate(corpus, Invariant{
			Name:    "refs-to-clean-test",
			Claim:   "Unrelated test code cannot require type information for a targeted check.",
			Anchors: []Anchor{Func("internal/a", "Ok")},
			Check: func(r *Run) {
				f := r.GoFile("internal/a/a_test.go")
				r.RefsTo(f, f.Syntax(), func(ref Reference) {
					gotRefs = append(gotRefs, ref)
				}, Identity{Pkg: "os", Name: "Exit"})
			},
		})
		if res.Failed() {
			t.Fatalf("RefsTo failed:\n%s", res)
		}
		if len(gotRefs) != 1 || !gotRefs[0].Object.Is("os", "Exit") || gotRefs[0].Use != RefCall {
			t.Fatalf("RefsTo = %+v, want [RefCall os.Exit]", gotRefs)
		}
		if stats := corpus.Stats(); stats.TypeChecks != 0 || stats.onDemandUnits != 0 || stats.onDemandChecks != 0 {
			t.Fatalf("clean syntactic call should not trigger type-checking: stats = %+v", stats)
		}
	})

	t.Run("shadowed call in _test.go escalates to on-demand typing and resolves accurately", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"internal/a/a_test.go": `package a

import (
	"os"
	"testing"
)

type fake struct{}

func (fake) Exit(int) {}

var _ = os.Exit

func TestShadowed(t *testing.T) {
	_ = t
	os := fake{}
	os.Exit(1)
}
`,
		}
		corpus := writeEscalationFixture(t, layout, files)
		defer corpus.Close()

		tf, ok := corpus.Go().file("internal/a/a_test.go")
		if !ok {
			t.Fatal("missing internal/a/a_test.go")
		}
		var callRes resolution
		ast.Inspect(tf.Syntax(), func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				callRes = corpus.resolveCall(tf, call)
			}
			return true
		})
		want := Identity{Pkg: "example.com/fixture/internal/a", Recv: "fake", Name: "Exit"}
		if !callRes.IsResolved() || callRes.Object != want {
			t.Fatalf("shadowed resolveCall = %+v, want %v", callRes, want)
		}
		if stats := corpus.Stats(); stats.TypeChecks != 1 || stats.onDemandUnits != 1 || stats.onDemandChecks != 1 {
			t.Fatalf("shadowed call should escalate once: stats = %+v, want TypeChecks=1 OnDemandUnits=1 OnDemandChecks=1", stats)
		}
	})

	t.Run("excluded file stays unresolved without escalating to type-checking", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"test/ex/ex.go": `package ex

import "os"

type fake struct{}

func (fake) Exit(int) {}

var _ = os.Exit

func shadowed() {
	os := fake{}
	os.Exit(1)
}
`,
		}
		corpus := writeEscalationFixture(t, layout, files)
		defer corpus.Close()

		ef, ok := corpus.Go().file("test/ex/ex.go")
		if !ok {
			t.Fatal("missing test/ex/ex.go")
		}
		var callRes resolution
		ast.Inspect(ef.Syntax(), func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				callRes = corpus.resolveCall(ef, call)
			}
			return true
		})
		if !callRes.isUnresolved() || callRes.reason != reasonShadowedQualifier {
			t.Fatalf("excluded shadowed call = %+v, want Unresolved(ReasonShadowedQualifier)", callRes)
		}
		if stats := corpus.Stats(); stats.TypeChecks != 0 || stats.onDemandUnits != 0 {
			t.Fatalf("excluded file must not escalate to type-checking: stats = %+v", stats)
		}
	})
}
