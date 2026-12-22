package snib_test

import (
	"go/ast"
	"os"
	"path/filepath"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
)

var rootLayout = snib.Layout{
	GoRoots:          []string{"."},
	SourceRoots:      []string{"."},
	ExcludeTypeCheck: []string{"test"},
}

var probeRule = snib.Invariant{
	Name:    "no-exit-outside-door",
	Anchors: []snib.Anchor{snib.Func("internal/door", "Exit")},
	Exempt:  []snib.Exemption{{Key: "internal/app/main.go:main", Reason: "process entry point"}},
	Check: func(r *snib.Run) {
		for _, f := range r.GoFiles(snib.Production, "internal") {
			f.Calls(f.Syntax(), func(call *ast.CallExpr, pkg, name string) {
				if pkg == "os" && name == "Exit" && !snib.Under(f, "internal/door") && !r.Exempt(f.Site(call.Pos())) {
					r.ReportAt(call.Pos(), "os.Exit outside internal/door")
				}
			})
		}
	},
}

var probeTree = map[string]string{
	"internal/door/door.go":  "package door\n\nimport \"os\"\n\nfunc Exit(code int) { os.Exit(code) }\n",
	"internal/app/main.go":   "package app\n\nimport \"os\"\n\nfunc main() { os.Exit(0) }\n",
	"internal/app/clean.go":  "package app\n\nfunc clean() {}\n",
	"internal/app/x_test.go": "package app\n\nimport \"os\"\n\nfunc helper() { os.Exit(1) }\n",
}

func TestEvaluateFailsClosed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files      map[string]string
		want       snibtest.Outcome
		violations int
	}{
		"clean tree passes": {files: probeTree, want: snibtest.Passes},
		"seeded violation fails": {
			files: snibtest.With(probeTree, map[string]string{
				"internal/app/clean.go": "package app\n\nimport quit \"os\"\n\nfunc clean() { quit.Exit(2) }\n",
			}),
			want:       snibtest.Violates,
			violations: 1,
		},
		"renamed anchor fails": {
			files: snibtest.With(probeTree, map[string]string{
				"internal/door/door.go": "package door\n\nimport \"os\"\n\nfunc Quit(code int) { os.Exit(code) }\n",
			}),
			want: snibtest.MissesAnchor,
		},
		"stale exemption fails": {
			files: snibtest.With(probeTree, map[string]string{
				"internal/app/main.go": "package app\n\nfunc main() {}\n",
			}),
			want: snibtest.StaleExemption,
		},
		"empty corpus fails": {files: nil, want: snibtest.Fails},
		"unparsable file fails": {
			files: snibtest.With(probeTree, map[string]string{
				"internal/app/broken.go": "package app\n\nfunc broken( {\n",
			}),
			want: snibtest.Fails,
		},
	} {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			corpus := snibtest.Fixture(t, rootLayout, "", tc.files)
			defer corpus.Close()
			snibtest.Expect(t, snib.Evaluate(corpus, probeRule), tc.want, tc.violations)
		})
	}
}

func TestEvaluateRefusesMalformedRules(t *testing.T) {
	t.Parallel()
	corpus := snibtest.Fixture(t, rootLayout, "", probeTree)
	defer corpus.Close()
	check := func(*snib.Run) {}
	anchor := []snib.Anchor{snib.Package("internal/door")}
	for name, r := range map[string]snib.Invariant{
		"no check":            {Name: "x", Anchors: anchor},
		"no anchor":           {Name: "x", Check: check},
		"unreasoned exempt":   {Name: "x", Anchors: anchor, Check: check, Exempt: []snib.Exemption{{Key: "k"}}},
		"duplicate exemption": {Name: "x", Anchors: anchor, Check: check, Exempt: []snib.Exemption{{Key: "k", Reason: "a"}, {Key: "k", Reason: "b"}}},
	} {
		r := r
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			snibtest.Expect(t, snib.Evaluate(corpus, r), snibtest.Fails, 0)
		})
	}
}

func TestTextAndTreeFailClosed(t *testing.T) {
	t.Parallel()
	corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"docs/empty.md":   "  \n",
		"docs/guide.md":   "# Guide\n",
		"internal/x/x.go": "package x\n",
		"assets/a.txt":    "a\n",
	})
	defer corpus.Close()
	for name, read := range map[string]func(*snib.Run){
		"missing file":       func(r *snib.Run) { r.Text("docs/missing.md") },
		"empty file":         func(r *snib.Run) { r.Text("docs/empty.md") },
		"empty tree":         func(r *snib.Run) { r.Tree("assets", ".ts") },
		"no glob match":      func(r *snib.Run) { r.Glob("docs/*.yaml") },
		"missing decl":       func(r *snib.Run) { r.Declaration("internal/x", "Missing") },
		"missing Go file":    func(r *snib.Run) { r.GoFile("internal/x/missing.go") },
		"empty Go selection": func(r *snib.Run) { r.GoFiles(snib.Production, "internal/none") },
	} {
		read := read
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rule := snib.Invariant{
				Name:    name,
				Anchors: []snib.Anchor{snib.Package("internal/x")},
				Check:   read,
			}
			snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Fails, 0)
		})
	}
}

func TestTypedProgramAndRootPackage(t *testing.T) {
	t.Parallel()
	corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"main.go":               "package main\n\nimport \"example.com/fixture/internal/door\"\n\nfunc main() { door.Exit(0) }\n",
		"internal/door/door.go": "package door\n\nimport \"os\"\n\nfunc Exit(code int) { os.Exit(code) }\n",
	})
	defer corpus.Close()

	rule := snib.Invariant{
		Name:    "typed-callee-check",
		Anchors: []snib.Anchor{snib.Func(".", "main"), snib.Func("internal/door", "Exit")},
		Check: func(r *snib.Run) {
			pkg := r.TypedPackage(".")
			found := 0
			for _, f := range pkg.Syntax() {
				ast.Inspect(f, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					if res := pkg.Callee(call); res.IsResolved() && res.Object.Is("example.com/fixture/internal/door", "Exit") {
						found++
					}
					return true
				})
			}
			r.Expect(found, "typed call to door.Exit")
		},
	}
	snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)
	if stats := corpus.Stats(); stats.GoParses != 1 || stats.TypeChecks != 1 {
		t.Fatalf("stats = %+v, want 1 parse and 1 typecheck", stats)
	}
}

func TestNestedLayoutAndOnClose(t *testing.T) {
	t.Parallel()
	nested := snib.Layout{
		ModuleSubdir:        "submod",
		GoRoots:             []string{"internal"},
		SourceRoots:         []string{"internal"},
		FixturePlaceholders: []string{"cmd"},
	}
	corpus := snibtest.Fixture(t, nested, "", map[string]string{
		"submod/internal/a/a.go": "package a\n\nfunc Hello() string { return \"hi\" }\n",
	})
	closed := false
	corpus.OnClose(func() error {
		closed = true
		return nil
	})
	rule := snib.Invariant{
		Name:    "nested-decl",
		Anchors: []snib.Anchor{snib.Func("internal/a", "Hello")},
		Check: func(r *snib.Run) {
			files := r.GoFiles(snib.Production, "internal/a")
			r.Expect(len(files), "internal/a files")
		},
	}
	snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)
	if _, err := os.Stat(filepath.Join(corpus.ModuleDir(), "cmd/placeholder/placeholder.go")); err != nil {
		t.Fatalf("expected placeholder file: %v", err)
	}
	if err := corpus.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if !closed {
		t.Fatal("expected OnClose callback to run")
	}
}
