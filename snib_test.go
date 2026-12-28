package snib_test

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"strings"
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
	Claim:   "Only the exit boundary may end the process so callers can finish cleanup.",
	Anchors: []snib.Anchor{snib.Func("internal/door", "Exit")},
	Exempt:  []snib.Exemption{{Call: "no_exit", Finding: "exit", Key: "internal/app/main.go:main", Reason: "process entry point"}},
	Check: func(r *snib.Run) {
		for _, f := range r.GoFiles(snib.Production, "internal") {
			snib.CallExprs(f.Syntax(), func(call *ast.CallExpr) {
				result := r.ResolveCall(f, call)
				if !result.IsResolved() {
					return
				}
				id := result.Object
				if id.Is("os", "Exit") && !snib.Under(f, "internal/door") {
					r.ReportAt(call.Pos(), snib.ID{Call: "no_exit", Finding: "exit", Key: f.Site(call.Pos())}, "os.Exit outside internal/door")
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

func TestClaimPreservesFindings(t *testing.T) {
	t.Parallel()
	const path = "internal/app/clean.go"
	c := snibtest.Fixture(t, rootLayout, "", snibtest.With(probeTree, map[string]string{path: "package app\nimport \"os\"\nfunc clean(){ os.Exit(1) }\n"}))
	defer c.Close()
	rule := probeRule
	for _, claim := range []string{rule.Claim, "Libraries must leave shutdown to their caller."} {
		rule.Claim = claim
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, path, 3, 15, snib.ID{Call: "no_exit", Finding: "exit", Key: path + ":clean"})
		if res.Claim != claim {
			t.Fatalf("claim = %q, want %q", res.Claim, claim)
		}
		t.Log(res)
	}
}

func TestEvaluateRefusesMalformedRules(t *testing.T) {
	t.Parallel()
	corpus := snibtest.Fixture(t, rootLayout, "", probeTree)
	defer corpus.Close()
	check := func(*snib.Run) {}
	anchor := []snib.Anchor{snib.Package("internal/door")}
	for name, r := range map[string]snib.Invariant{
		"missing name":        {Claim: "Each selected input must be readable so missing evidence fails the rule.", Anchors: anchor, Check: check},
		"blank name":          {Name: " \t\n", Claim: "Each selected input must be readable so missing evidence fails the rule.", Anchors: anchor, Check: check},
		"unicode blank name":  {Name: "\u0085", Claim: "Each selected input must be readable so missing evidence fails the rule.", Anchors: anchor, Check: check},
		"blank claim":         {Name: "x", Claim: " \n\t", Anchors: anchor, Check: check},
		"missing claim":       {Name: "x", Anchors: anchor, Check: check},
		"no check":            {Claim: "Each selected input must be readable so missing evidence fails the rule.", Name: "x", Anchors: anchor},
		"no anchor":           {Claim: "Each selected input must be readable so missing evidence fails the rule.", Name: "x", Check: check},
		"unreasoned exempt":   {Claim: "Each selected input must be readable so missing evidence fails the rule.", Name: "x", Anchors: anchor, Check: check, Exempt: []snib.Exemption{{Call: "c", Finding: "f", Key: "k"}}},
		"duplicate exemption": {Claim: "Each selected input must be readable so missing evidence fails the rule.", Name: "x", Anchors: anchor, Check: check, Exempt: []snib.Exemption{{Call: "c", Finding: "f", Key: "k", Reason: "a"}, {Call: "c", Finding: "f", Key: "k", Reason: "b"}}},
		"invalid exempt call": {Claim: "Each selected input must be readable so missing evidence fails the rule.", Name: "x", Anchors: anchor, Check: check, Exempt: []snib.Exemption{{Call: "Bad", Finding: "f", Key: "k", Reason: "a"}}},
		"invalid exempt name": {Claim: "Each selected input must be readable so missing evidence fails the rule.", Name: "x", Anchors: anchor, Check: check, Exempt: []snib.Exemption{{Call: "c", Finding: "Bad", Key: "k", Reason: "a"}}},
		"missing exempt key":  {Claim: "Each selected input must be readable so missing evidence fails the rule.", Name: "x", Anchors: anchor, Check: check, Exempt: []snib.Exemption{{Call: "c", Finding: "f", Reason: "a"}}},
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
				Claim:   "Each selected input must be readable so missing evidence fails the rule.",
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
		Claim:   "Each selected input must be readable so missing evidence fails the rule.",
		Anchors: []snib.Anchor{snib.Func(".", "main"), snib.Func("internal/door", "Exit")},
		Check: func(r *snib.Run) {
			pkg := r.TypedPackage(".")
			found := 0
			for i, sf := range pkg.Syntax() {
				f := pkg.Files[i]
				ast.Inspect(sf, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					if res := r.ResolveCall(f, call); res.IsResolved() && res.Object.Is("example.com/fixture/internal/door", "Exit") {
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
		Claim:   "Each selected input must be readable so missing evidence fails the rule.",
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

func TestFindingsReportAndReportAt(t *testing.T) {
	t.Parallel()

	corpus := snibtest.Fixture(t, rootLayout, "", probeTree)
	defer corpus.Close()

	t.Run("Report records empty key and no site", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "report-plain",
			Claim:   "Each selected input must be readable so missing evidence fails the rule.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				r.Report(snib.ID{Call: "summary", Finding: "plain"}, "plain violation")
			},
		}
		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSites(t, res.Violations, []snib.Finding{{Call: "summary", Name: "plain", File: "", Line: 0, Column: 0, Key: ""}})
	})

	t.Run("Report rejects non-empty key", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "report-with-key",
			Claim:   "Each selected input must be readable so missing evidence fails the rule.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				r.Report(snib.ID{Call: "summary", Finding: "plain", Key: "k"}, "plain violation")
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Fails, 0)
	})

	t.Run("ReportAt records key and displays it in Result.String", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "report-key-unexempt",
			Claim:   "Each selected input must be readable so missing evidence fails the rule.",
			Anchors: []snib.Anchor{snib.Func("internal/app", "main")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/app/main.go")
				snib.CallExprs(f.Syntax(), func(call *ast.CallExpr) {
					result := r.ResolveCall(f, call)
					if !result.IsResolved() {
						return
					}
					id := result.Object
					if id.Is("os", "Exit") {
						r.ReportAt(call.Pos(), snib.ID{Call: "no_exit", Finding: "exit", Key: f.Site(call.Pos())}, "os.Exit call")
					}
				})
			},
		}
		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/app/main.go", 5, 15, snib.ID{Call: "no_exit", Finding: "exit", Key: "internal/app/main.go:main"})
		if !strings.Contains(res.String(), "[no_exit/exit:internal/app/main.go:main]") {
			t.Fatalf("Result.String() missing finding ID:\n%s", res)
		}
	})

	t.Run("ReportAt with exempted key passes and consumes exemption", func(t *testing.T) {
		t.Parallel()
		exemptID := snib.ID{Call: "no_exit", Finding: "exit", Key: "internal/app/main.go:main"}
		rule := snib.Invariant{
			Name:    "report-key-exempt",
			Claim:   "Each selected input must be readable so missing evidence fails the rule.",
			Anchors: []snib.Anchor{snib.Func("internal/app", "main")},
			Exempt:  []snib.Exemption{{Call: "no_exit", Finding: "exit", Key: "internal/app/main.go:main", Reason: "entry point"}},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/app/main.go")
				snib.CallExprs(f.Syntax(), func(call *ast.CallExpr) {
					result := r.ResolveCall(f, call)
					if !result.IsResolved() {
						return
					}
					id := result.Object
					if id.Is("os", "Exit") {
						r.ReportAt(call.Pos(), snib.ID{Call: "no_exit", Finding: "exit", Key: f.Site(call.Pos())}, "os.Exit call")
					}
				})
			},
		}
		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(res.ConsumedExemptions) != 1 || res.ConsumedExemptions[0] != exemptID {
			t.Fatalf("ConsumedExemptions = %+v, want [%v]", res.ConsumedExemptions, exemptID)
		}
	})

	t.Run("ReportAt with unused exemption fails StaleExemption", func(t *testing.T) {
		t.Parallel()
		staleID := snib.ID{Call: "no_exit", Finding: "exit", Key: "internal/app/clean.go:clean"}
		rule := snib.Invariant{
			Name:    "report-key-stale",
			Claim:   "Each selected input must be readable so missing evidence fails the rule.",
			Anchors: []snib.Anchor{snib.Func("internal/app", "clean")},
			Exempt:  []snib.Exemption{{Call: "no_exit", Finding: "exit", Key: "internal/app/clean.go:clean", Reason: "no longer needed"}},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/app/clean.go")
				snib.CallExprs(f.Syntax(), func(call *ast.CallExpr) {
					result := r.ResolveCall(f, call)
					if !result.IsResolved() {
						return
					}
					r.ReportAt(call.Pos(), snib.ID{Call: "no_exit", Finding: "exit", Key: f.Site(call.Pos())}, "unexpected call")
				})
			},
		}
		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.StaleExemption, 0)
		if len(res.StaleExemptions) != 1 || res.StaleExemptions[0] != staleID {
			t.Fatalf("StaleExemptions = %+v, want [%v]", res.StaleExemptions, staleID)
		}
	})

	t.Run("ReportAt rejects NoPos", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "report-key-nopos",
			Claim:   "Each selected input must be readable so missing evidence fails the rule.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				r.ReportAt(token.NoPos, snib.ID{Call: "custom", Finding: "missing", Key: "custom-key"}, "missing item")
			},
		}
		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.Fails, 1)
	})
}

func TestReformatMovesLineOnly(t *testing.T) {
	t.Parallel()

	rule := snib.Invariant{
		Name:    "reformat-check",
		Claim:   "Each selected input must be readable so missing evidence fails the rule.",
		Anchors: []snib.Anchor{snib.Func("internal/app", "main")},
		Check: func(r *snib.Run) {
			f := r.GoFile("internal/app/main.go")
			snib.CallExprs(f.Syntax(), func(call *ast.CallExpr) {
				result := r.ResolveCall(f, call)
				if !result.IsResolved() {
					return
				}
				id := result.Object
				if id.Is("os", "Exit") {
					r.ReportAt(call.Pos(), snib.ID{Call: "no_exit", Finding: "exit", Key: f.Site(call.Pos())}, "os.Exit call")
				}
			})
		},
	}

	c1 := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"internal/app/main.go": "package app\n\nimport \"os\"\n\nfunc main() { os.Exit(0) }\n",
	})
	defer c1.Close()

	c2 := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"internal/app/main.go": "package app\n\nimport \"os\"\n\n\n\nfunc main() {\n\tos.Exit(0)\n}\n",
	})
	defer c2.Close()

	r1 := snib.Evaluate(c1, rule)
	r2 := snib.Evaluate(c2, rule)
	snibtest.Expect(t, r1, snibtest.Violates, 1)
	snibtest.Expect(t, r2, snibtest.Violates, 1)
	snibtest.ExpectSites(t, r1.Violations, []snib.Finding{
		{Call: "no_exit", Name: "exit", File: "internal/app/main.go", Line: 5, Column: 15, Key: "internal/app/main.go:main"},
	})
	snibtest.ExpectSites(t, r2.Violations, []snib.Finding{
		{Call: "no_exit", Name: "exit", File: "internal/app/main.go", Line: 8, Column: 2, Key: "internal/app/main.go:main"},
	})
	if r1.Violations[0].Message != r2.Violations[0].Message {
		t.Fatalf("message changed across reformat: %q vs %q", r1.Violations[0].Message, r2.Violations[0].Message)
	}
}
