package snib

import (
	"errors"
	"go/ast"
	"go/token"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRecordUnresolvedSameLineAndDedup(t *testing.T) {
	t.Parallel()

	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/a/a.go": "package a\n\nfunc f(x any) { _ = x; _ = x }\n",
	})
	defer corpus.Close()

	rule := Invariant{
		Name:    "unresolved-same-line",
		Claim:   "Rules sharing a scan must observe the same failures so evaluation order cannot hide a finding.",
		Anchors: []Anchor{Func("internal/a", "f")},
		Exempt:  []Exemption{{Call: "custom", Finding: "check", Key: "internal/a/a.go:f", Reason: "should not hide unresolved"}},
		Check: func(r *Run) {
			f := r.GoFile("internal/a/a.go")
			var idents []*ast.Ident
			ast.Inspect(f.Syntax(), func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "x" {
					idents = append(idents, id)
				}
				return true
			})
			// idents[0] is parameter x; idents[1] and idents[2] are the two uses on line 3.
			if len(idents) != 3 {
				r.Fatalf("got %d x idents, want 3", len(idents))
			}
			pos1 := idents[1].Pos()
			pos2 := idents[2].Pos()

			// Consume the exemption so it is not stale; it must still not hide unresolved findings.
			_ = r.Exempt(ID{Call: "custom", Finding: "check", Key: f.Site(pos1)})

			detail := r.ModuleDir() + "/internal/a/a.go:3: missing info"
			r.recordUnresolved(Resolution{
				kind:   unresolved,
				reason: ReasonTypesRequired,
				detail: detail,
				pos:    pos1,
			})
			// Duplicate (pos1, ReasonTypesRequired) must deduplicate.
			r.recordUnresolved(Resolution{
				kind:   unresolved,
				reason: ReasonTypesRequired,
				detail: detail,
				pos:    pos1,
			})
			// Second distinct token.Pos on the same line must be kept.
			r.recordUnresolved(Resolution{
				kind:   unresolved,
				reason: ReasonTypesRequired,
				pos:    pos2,
			})
			// Non-unresolved resolution is ignored.
			r.recordUnresolved(Resolution{
				kind:   notAReference,
				notRef: notRefLocal,
				pos:    pos1,
			})
		},
	}

	res := Evaluate(corpus, rule)
	if !res.Failed() {
		t.Fatal("expected Result.Failed() == true")
	}
	if res.Err != nil {
		t.Fatalf("unexpected Err: %v", res.Err)
	}
	if len(res.Violations) != 0 {
		t.Fatalf("got %d violations, want 0", len(res.Violations))
	}
	if len(res.StaleExemptions) != 0 {
		t.Fatalf("got %d stale exemptions, want 0", len(res.StaleExemptions))
	}
	if len(res.Unresolved) != 2 {
		t.Fatalf("got %d unresolved findings, want 2:\n%s", len(res.Unresolved), res)
	}
	for i, got := range res.Unresolved {
		if got.File != "internal/a/a.go" || got.Line != 3 || got.Reason != ReasonTypesRequired {
			t.Fatalf("unresolved[%d] = %+v, want internal/a/a.go:3 (%v)", i, got, ReasonTypesRequired)
		}
	}
	if res.Unresolved[0].pos == res.Unresolved[1].pos {
		t.Fatalf("expected distinct positions on line 3, both had %v", res.Unresolved[0].pos)
	}
	if strings.Contains(res.Unresolved[0].Message, corpus.ModuleDir()) {
		t.Fatalf("Finding.Message leaked absolute module dir: %q", res.Unresolved[0].Message)
	}
	if res.Unresolved[0].Message != "internal/a/a.go:3: missing info" {
		t.Fatalf("Finding.Message = %q, want %q", res.Unresolved[0].Message, "internal/a/a.go:3: missing info")
	}
	if strings.Contains(res.String(), corpus.ModuleDir()) {
		t.Fatalf("Result.String() leaked absolute module dir:\n%s", res)
	}
}

func TestRunPartPropagatesUnresolvedBothOrders(t *testing.T) {
	t.Parallel()

	for _, order := range []string{"A-then-B", "B-then-A"} {
		order := order
		t.Run(order, func(t *testing.T) {
			t.Parallel()

			corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
				"internal/a/a.go": "package a\n\nfunc f() {}\n",
			})
			defer corpus.Close()

			var loads atomic.Int64
			shared := func(r *Run) string {
				return RunPart(r, "shared-index", func(rec *Run) (string, error) {
					loads.Add(1)
					f := rec.GoFile("internal/a/a.go")
					var fnPos token.Pos
					ast.Inspect(f.Syntax(), func(n ast.Node) bool {
						if fn, ok := n.(*ast.FuncDecl); ok && fn.Name.Name == "f" {
							fnPos = fn.Name.Pos()
							return false
						}
						return true
					})
					rec.recordUnresolved(Resolution{
						kind:   unresolved,
						reason: ReasonDotImport,
						pos:    fnPos,
					})
					return "built", nil
				})
			}

			ruleA := Invariant{
				Name:    "rule-a",
				Claim:   "Rules sharing a scan must observe the same failures so evaluation order cannot hide a finding.",
				Anchors: []Anchor{Func("internal/a", "f")},
				Check: func(r *Run) {
					if got := shared(r); got != "built" {
						r.Fatalf("shared = %q, want built", got)
					}
				},
			}
			ruleB := Invariant{
				Name:    "rule-b",
				Claim:   "Rules sharing a scan must observe the same failures so evaluation order cannot hide a finding.",
				Anchors: []Anchor{Func("internal/a", "f")},
				Check: func(r *Run) {
					if got := shared(r); got != "built" {
						r.Fatalf("shared = %q, want built", got)
					}
				},
			}

			rules := []Invariant{ruleA, ruleB}
			if order == "B-then-A" {
				rules = []Invariant{ruleB, ruleA}
			}

			for _, rule := range rules {
				res := Evaluate(corpus, rule)
				if !res.Failed() {
					t.Fatalf("%s: expected failure", rule.Name)
				}
				if res.Err != nil {
					t.Fatalf("%s: unexpected Err: %v", rule.Name, res.Err)
				}
				if len(res.Violations) != 0 {
					t.Fatalf("%s: got %d violations, want 0", rule.Name, len(res.Violations))
				}
				if len(res.Unresolved) != 1 {
					t.Fatalf("%s: got %d unresolved, want 1:\n%s", rule.Name, len(res.Unresolved), res)
				}
				u := res.Unresolved[0]
				if u.File != "internal/a/a.go" || u.Line != 3 || u.Reason != ReasonDotImport {
					t.Fatalf("%s: unresolved[0] = %+v, want internal/a/a.go:3 (%v)", rule.Name, u, ReasonDotImport)
				}
			}
			if got := loads.Load(); got != 1 {
				t.Fatalf("loader ran %d times, want 1", got)
			}
		})
	}
}

func TestRunPartPropagatesErrors(t *testing.T) {
	t.Parallel()

	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/a/a.go": "package a\n\nfunc f() {}\n",
	})
	defer corpus.Close()

	var loads atomic.Int64
	boom := errors.New("boom")
	rule := Invariant{
		Name:    "failing-part",
		Claim:   "Rules sharing a scan must observe the same failures so evaluation order cannot hide a finding.",
		Anchors: []Anchor{Func("internal/a", "f")},
		Check: func(r *Run) {
			RunPart(r, "bad-part", func(*Run) (int, error) {
				loads.Add(1)
				return 0, boom
			})
		},
	}

	for i := 0; i < 2; i++ {
		res := Evaluate(corpus, rule)
		if res.Err == nil || !errors.Is(res.Err, boom) {
			t.Fatalf("call %d: Err = %v, want wrapping %v", i, res.Err, boom)
		}
	}
	if got := loads.Load(); got != 1 {
		t.Fatalf("loader ran %d times, want 1", got)
	}
}

func TestRunPartRejectsReportingAndExempt(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		call func(r *Run)
	}{
		{
			name: "Report",
			call: func(r *Run) { r.Report(ID{Call: "custom", Finding: "bad"}, "bad thing") },
		},
		{
			name: "ReportAt",
			call: func(r *Run) {
				f := r.GoFile("internal/a/a.go")
				r.ReportAt(f.Syntax().Package, ID{Call: "custom", Finding: "bad", Key: "internal/a/a.go:f"}, "bad thing")
			},
		},
		{
			name: "Exempt",
			call: func(r *Run) { _ = r.Exempt(ID{Call: "custom", Finding: "bad", Key: "internal/a/a.go:f"}) },
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
				"internal/a/a.go": "package a\n\nfunc f() {}\n",
			})
			defer corpus.Close()

			partName := "bad-" + tc.name
			ruleA := Invariant{
				Name:    "reader-a",
				Claim:   "Rules sharing a scan must observe the same failures so evaluation order cannot hide a finding.",
				Anchors: []Anchor{Func("internal/a", "f")},
				Check: func(r *Run) {
					RunPart(r, partName, func(rec *Run) (int, error) {
						tc.call(rec)
						return 1, nil
					})
				},
			}
			ruleB := Invariant{
				Name:    "reader-b",
				Claim:   "Rules sharing a scan must observe the same failures so evaluation order cannot hide a finding.",
				Anchors: []Anchor{Func("internal/a", "f")},
				Check: func(r *Run) {
					RunPart(r, partName, func(rec *Run) (int, error) {
						tc.call(rec)
						return 1, nil
					})
				},
			}

			for _, rule := range []Invariant{ruleA, ruleB} {
				res := Evaluate(corpus, rule)
				if res.Err == nil {
					t.Fatalf("%s: expected error when RunPart calls %s, got:\n%s", rule.Name, tc.name, res)
				}
				msg := res.Err.Error()
				if !strings.Contains(msg, partName) || !strings.Contains(msg, "from the rule") {
					t.Fatalf("%s: Err = %q, want part name %q and guidance to report/check from the rule", rule.Name, msg, partName)
				}
			}
		})
	}

	t.Run("empty part name fails", func(t *testing.T) {
		t.Parallel()

		corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
			"internal/a/a.go": "package a\n\nfunc f() {}\n",
		})
		defer corpus.Close()

		rule := Invariant{
			Name:    "empty-name",
			Claim:   "Rules sharing a scan must observe the same failures so evaluation order cannot hide a finding.",
			Anchors: []Anchor{Func("internal/a", "f")},
			Check: func(r *Run) {
				RunPart(r, "", func(rec *Run) (int, error) {
					rec.Report(ID{Call: "custom", Finding: "bad"}, "bad thing")
					return 1, nil
				})
			},
		}
		res := Evaluate(corpus, rule)
		if res.Err == nil {
			t.Fatalf("expected error for empty RunPart name, got:\n%s", res)
		}
		if !strings.Contains(res.Err.Error(), "empty") {
			t.Fatalf("Err = %q, want message mentioning empty part name", res.Err.Error())
		}
	})
}

func TestFatalNilAlwaysFails(t *testing.T) {
	t.Parallel()

	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/a/a.go": "package a\n\nfunc f() {}\n",
	})
	defer corpus.Close()

	t.Run("direct Fatal(nil)", func(t *testing.T) {
		t.Parallel()
		rule := Invariant{
			Name:    "fatal-nil",
			Claim:   "Fatal(nil) must fail the evaluation.",
			Anchors: []Anchor{Func("internal/a", "f")},
			Check: func(r *Run) {
				r.Fatal(nil)
			},
		}
		res := Evaluate(corpus, rule)
		if res.Err == nil || !res.Failed() {
			t.Fatalf("expected Err != nil on Fatal(nil), got:\n%s", res)
		}
	})

	t.Run("Fatal(nil) inside RunPart", func(t *testing.T) {
		t.Parallel()
		rule := Invariant{
			Name:    "fatal-nil-part",
			Claim:   "Fatal(nil) inside RunPart must fail the evaluation.",
			Anchors: []Anchor{Func("internal/a", "f")},
			Check: func(r *Run) {
				RunPart(r, "nil-fatal-part", func(rec *Run) (int, error) {
					rec.Fatal(nil)
					return 0, nil
				})
			},
		}
		res := Evaluate(corpus, rule)
		if res.Err == nil || !res.Failed() {
			t.Fatalf("expected Err != nil on RunPart Fatal(nil), got:\n%s", res)
		}
	})

	t.Run("RunPart replays missing anchors", func(t *testing.T) {
		t.Parallel()
		shared := func(r *Run) int {
			return RunPart(r, "missing-anchor-part", func(rec *Run) (int, error) {
				rec.ReportMissingAnchor(InputSite{File: "internal/a/a.go", Line: 3, Column: 6}, "missing anchor")
				return 0, nil
			})
		}
		for _, name := range []string{"reader-a", "reader-b"} {
			res := Evaluate(corpus, Invariant{
				Name:    name,
				Claim:   "RunPart must replay missing anchors to every caller.",
				Anchors: []Anchor{Func("internal/a", "f")},
				Check:   func(r *Run) { _ = shared(r) },
			})
			if len(res.MissingAnchors) != 1 {
				t.Fatalf("%s: got %d missing anchors, want 1:\n%s", name, len(res.MissingAnchors), res)
			}
			got := res.MissingAnchors[0]
			if got.File != "internal/a/a.go" || got.Line != 3 || got.Column != 6 {
				t.Fatalf("%s: missing anchor = %+v, want internal/a/a.go:3:6", name, got)
			}
		}
	})
}
