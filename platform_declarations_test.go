package snib_test

import (
	"go/ast"
	"strings"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func evalOnFile(t *testing.T, files map[string]string, target string, check func(r *snib.Run, f *snib.GoFile)) (snib.Result, snib.FileCoverageForTest) {
	t.Helper()
	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()
	var cov snib.FileCoverageForTest
	rule := snib.Invariant{
		Name:    "check",
		Claim:   "Platform declarations must identify the same subject for every supported build.",
		Anchors: []snib.Anchor{snib.GoPath("internal/a/a.go")},
		Check: func(r *snib.Run) {
			f := r.GoFile(target)
			cov = f.CoverageForTest()
			check(r, f)
		},
	}
	res := snib.Evaluate(corpus, rule)
	return res, cov
}

func TestPlatformDeclKindsAndValues(t *testing.T) {
	const body = `
import (
	"time"
	"example.com/fixture/internal/sys"
)

func NAME() {
	sys.Exit(1)
	fn := sys.Exit
	_ = fn
	_ = time.Duration(5)
	_ = sys.Sep
	_ = sys.Joined
	var x int
	_ = x
	_ = true
}
`
	files := map[string]string{
		"internal/sys/a_win.go":  "//go:build windows\n\npackage sys\n\nvar Exit = func(int) {}\n\nconst Sep = \"\\\\\"\n\nconst Joined = Sep + \"x\"\n",
		"internal/sys/b_host.go": "//go:build !windows\n\npackage sys\n\nfunc Exit(int) {}\n\nconst Sep = \"/\"\n\nconst Joined = Sep + \"x\"\n",
		"internal/a/a.go":        "package a\n" + strings.Replace(body, "NAME", "use", 1),
		"internal/a/a_test.go":   "package a\n" + strings.Replace(body, "NAME", "useT", 1),
		"internal/a/a_plan9.go":  "package a\n" + strings.Replace(body, "NAME", "useP", 1),
	}

	exitID := snib.Identity{Pkg: "example.com/fixture/internal/sys", Name: "Exit"}
	for _, tc := range []struct {
		target      string
		wantCov     snib.FileCoverageForTest
		wantCall    bool
		wantValKind snib.ObjectKindForTest
		wantSep     string
		wantSepOK   bool
		wantUnres   bool
	}{
		{
			target:      "internal/a/a.go",
			wantCov:     snib.CoverageTypedUpFrontForTest,
			wantCall:    true,
			wantValKind: snib.ObjFuncForTest,
			wantSep:     "/",
			wantSepOK:   true,
		},
		{
			target:      "internal/a/a_test.go",
			wantCov:     snib.CoverageTypedOnDemandForTest,
			wantCall:    true,
			wantValKind: snib.ObjUnknownForTest,
			wantSep:     "/",
			wantSepOK:   true,
		},
		{
			target:      "internal/a/a_plan9.go",
			wantCov:     snib.CoverageBuildConstraintForTest,
			wantCall:    false,
			wantValKind: snib.ObjUnknownForTest,
			wantSep:     "",
			wantSepOK:   false,
			wantUnres:   true,
		},
	} {
		t.Run(tc.target, func(t *testing.T) {
			var (
				sawCall   bool
				sawVal    bool
				valKind   snib.ObjectKindForTest
				sepVal    string
				sepOK     bool
				joinedVal string
				joinedOK  bool
				sawInt    bool
				sawTrue   bool
				intKind   snib.ObjectKindForTest
				trueKind  snib.ObjectKindForTest
				unresInt  bool
				unresTrue bool
			)
			res, cov := evalOnFile(t, files, tc.target, func(r *snib.Run, f *snib.GoFile) {
				snib.CallExprs(f.Syntax(), func(call *ast.CallExpr) {
					result := r.ResolveCall(f, call)
					if !result.IsResolved() {
						return
					}
					id := result.Object
					if id == exitID {
						sawCall = true
					}
				})
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					if ref.Use == snib.RefValueForTest && ref.Object == exitID {
						sawVal = true
						valKind = ref.ObjKind
					}
				}, exitID)
				ast.Inspect(f.Syntax(), func(n ast.Node) bool {
					sel, ok := n.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					switch sel.Sel.Name {
					case "Sep":
						var status snib.StringStatus
						sepVal, status = r.StringValue(f, sel, snib.AcceptUse("only constant values are collected"))
						sepOK = status == snib.StringConstant
					case "Joined":
						var status snib.StringStatus
						joinedVal, status = r.StringValue(f, sel, snib.AcceptUse("only constant values are collected"))
						joinedOK = status == snib.StringConstant
					}
					return true
				})
				r.ReferencesForTest(f, f.Syntax(), func(ref snib.Reference) {
					if ref.Object == (snib.Identity{Name: "int"}) {
						sawInt = true
						intKind = ref.ObjKind
					}
					if ref.Object == (snib.Identity{Name: "true"}) {
						sawTrue = true
						trueKind = ref.ObjKind
					}
				})
			})
			if cov != tc.wantCov {
				t.Fatalf("coverage = %v, want %v", cov, tc.wantCov)
			}
			if sawCall != tc.wantCall {
				t.Errorf("sawCall = %v, want %v", sawCall, tc.wantCall)
			}
			if !sawVal {
				t.Errorf("missing value reference to %v", exitID)
			} else if valKind != tc.wantValKind {
				t.Errorf("value ObjKind = %v, want %v", valKind, tc.wantValKind)
			}
			if sepOK != tc.wantSepOK || sepVal != tc.wantSep {
				t.Errorf("StringValue(Sep) = (%q, %v), want (%q, %v)", sepVal, sepOK, tc.wantSep, tc.wantSepOK)
			}
			if tc.wantSepOK {
				if !joinedOK || joinedVal != "/x" {
					t.Errorf("StringValue(Joined) = (%q, %v), want (\"/x\", true)", joinedVal, joinedOK)
				}
			} else if joinedOK {
				t.Errorf("StringValue(Joined) = (%q, true), want false", joinedVal)
			}
			if !sawInt || intKind != snib.ObjType {
				t.Errorf("int reference = (seen=%v, kind=%v), want (true, ObjType)", sawInt, intKind)
			}
			if !sawTrue || trueKind != snib.ObjConstForTest {
				t.Errorf("true reference = (seen=%v, kind=%v), want (true, ObjConst)", sawTrue, trueKind)
			}
			for _, u := range res.Unresolved {
				if strings.Contains(u.Message, "int") {
					unresInt = true
				}
				if strings.Contains(u.Message, "true") {
					unresTrue = true
				}
			}
			if unresInt || unresTrue {
				t.Errorf("unexpected unresolved universe names: %v", res.Unresolved)
			}
			if (len(res.Unresolved) > 0) != tc.wantUnres {
				t.Errorf("len(Unresolved) = %d (%v), wantUnres = %v", len(res.Unresolved), res.Unresolved, tc.wantUnres)
			}
		})
	}
}

func TestStringValueByCoverage(t *testing.T) {
	const cbody = `
import "net/http"

const pkgBase = "lib"
const pkgJoined = pkgBase + "/x"
type S string

func NAME() {
	const local = "L"
	probe(local)
	probe("a" + "b")
	probe(pkgBase)
	probe(pkgJoined)
	probe(http.MethodGet)
	probe(string("conv"))
	probe(("paren"))
	v := "var"
	probe(v)
	probe(S("x"))
	const number = 3
	probe(number)
}
func PROBE(any) {}
`
	variant := func(suffix string) string {
		b := strings.NewReplacer(
			"NAME", "use"+suffix,
			"PROBE", "probe"+suffix,
			"probe(", "probe"+suffix+"(",
			"pkgBase", "pkgBase"+suffix,
			"pkgJoined", "pkgJoined"+suffix,
			"type S", "type S"+suffix,
			"S(\"x\")", "S"+suffix+"(\"x\")",
		).Replace(cbody)
		return "package a\n" + b
	}
	files := map[string]string{
		"internal/a/a.go":       variant("A"),
		"internal/a/a_test.go":  variant("T"),
		"internal/a/a_plan9.go": variant("P"),
	}

	type want struct {
		val    string
		status snib.StringStatus
		unres  int
	}
	typedWant := []want{
		{"L", snib.StringConstant, 0},
		{"ab", snib.StringConstant, 0},
		{"lib", snib.StringConstant, 0},
		{"lib/x", snib.StringConstant, 0},
		{"GET", snib.StringConstant, 0},
		{"conv", snib.StringConstant, 0},
		{"paren", snib.StringConstant, 0},
		{"", snib.NotConstant, 0},
		{"x", snib.StringConstant, 0},
		{"", snib.NotConstant, 0},
	}
	untypedWant := []want{
		{"", snib.StringUnresolved, 1},
		{"ab", snib.StringConstant, 0},
		{"lib", snib.StringConstant, 0},
		{"", snib.StringUnresolved, 1},
		{"", snib.StringUnresolved, 1},
		{"conv", snib.StringConstant, 0},
		{"paren", snib.StringConstant, 0},
		{"", snib.NotConstant, 0},
		{"", snib.StringUnresolved, 1},
		{"", snib.StringUnresolved, 1},
	}

	for _, tc := range []struct {
		target string
		want   []want
	}{
		{"internal/a/a.go", typedWant},
		{"internal/a/a_test.go", typedWant},
		{"internal/a/a_plan9.go", untypedWant},
	} {
		t.Run(tc.target, func(t *testing.T) {
			corpus := snibtest.Fixture(t, rootLayout, "", files)
			defer corpus.Close()
			for i, w := range tc.want {
				var gotVal string
				var status snib.StringStatus
				found := false
				res := snib.Evaluate(corpus, snib.Invariant{
					Name:    "probe",
					Claim:   "Platform declarations must identify the same subject for every supported build.",
					Anchors: []snib.Anchor{snib.GoPath("internal/a/a.go")},
					Check: func(r *snib.Run) {
						f := r.GoFile(tc.target)
						n := 0
						snib.CallExprs(f.Syntax(), func(c *ast.CallExpr) {
							if !strings.HasPrefix(snib.CalleeName(c), "probe") {
								return
							}
							if n == i {
								gotVal, status = r.StringValue(f, r.Argument(c, 0), snib.AcceptUse("only constant values are collected"))
								found = true
							}
							n++
						})
					},
				})
				if res.Err != nil {
					t.Fatalf("probe %d unexpected error: %v", i+1, res.Err)
				}
				if !found {
					t.Fatalf("probe %d not found", i+1)
				}
				if gotVal != w.val || status != w.status || len(res.Unresolved) != w.unres {
					t.Errorf("probe %d: got (%q, %v, unres=%d %v), want (%q, %v, unres=%d)",
						i+1, gotVal, status, len(res.Unresolved), res.Unresolved, w.val, w.status, w.unres)
				}
			}
		})
	}
}

func TestStringValueTypedNeverFallsBack(t *testing.T) {
	files := map[string]string{
		"internal/sys/a_win.go":  "//go:build windows\n\npackage sys\n\nconst Name = \"WIN\"\n",
		"internal/sys/b_host.go": "//go:build !windows\n\npackage sys\n\nvar Name = \"host\"\n",
		"internal/a/a.go":        "package a\n\nimport \"example.com/fixture/internal/sys\"\n\nfunc u() { _ = sys.Name }\n",
		"internal/a/a_plan9.go":  "package a\n\nimport \"example.com/fixture/internal/sys\"\n\nfunc p() { _ = sys.Name }\n",
	}
	for _, tc := range []struct {
		target    string
		wantUnres bool
	}{
		{"internal/a/a.go", false},
		{"internal/a/a_plan9.go", true},
	} {
		t.Run(tc.target, func(t *testing.T) {
			var (
				gotVal string
				gotOK  bool
			)
			res, _ := evalOnFile(t, files, tc.target, func(r *snib.Run, f *snib.GoFile) {
				ast.Inspect(f.Syntax(), func(n ast.Node) bool {
					if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "Name" {
						var status snib.StringStatus
						gotVal, status = r.StringValue(f, s, snib.AcceptUse("only constant values are collected"))
						gotOK = status == snib.StringConstant
					}
					return true
				})
			})
			if gotOK || gotVal != "" {
				t.Errorf("StringValue(sys.Name) = (%q, %v), want (\"\", false)", gotVal, gotOK)
			}
			if (len(res.Unresolved) > 0) != tc.wantUnres {
				t.Errorf("len(Unresolved) = %d (%v), wantUnres = %v", len(res.Unresolved), res.Unresolved, tc.wantUnres)
			}
		})
	}
}

func TestIgnoredMainBesideLibrary(t *testing.T) {
	files := map[string]string{
		"internal/sys/a_gen.go": "//go:build ignore\n\npackage main\n\nvar Exit = func(int) {}\n\nconst Sep = \"GEN\"\n\nfunc main() { Exit(1); _ = Sep }\n",
		"internal/sys/sys.go":   "package sys\n\nfunc Exit(int) {}\n\nconst Sep = \"/\"\n",
		"internal/a/a.go":       "package a\n\nfunc Ok() {}\n",
		"internal/a/a_test.go":  "package a\n\nimport \"example.com/fixture/internal/sys\"\n\nfunc u() { sys.Exit(1); _ = sys.Sep }\n",
	}
	exitID := snib.Identity{Pkg: "example.com/fixture/internal/sys", Name: "Exit"}

	var (
		gotRef snib.Reference
		sawRef bool
		gotSep string
		gotOK  bool
	)
	res, _ := evalOnFile(t, files, "internal/a/a_test.go", func(r *snib.Run, f *snib.GoFile) {
		r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
			sawRef = true
			gotRef = ref
		}, exitID)
		ast.Inspect(f.Syntax(), func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "Sep" {
				var status snib.StringStatus
				gotSep, status = r.StringValue(f, s, snib.AcceptUse("only constant values are collected"))
				gotOK = status == snib.StringConstant
			}
			return true
		})
	})
	if len(res.Unresolved) > 0 {
		t.Fatalf("unexpected unresolved: %v", res.Unresolved)
	}
	if !sawRef || gotRef.Use != snib.RefCall || gotRef.ObjKind != snib.ObjFuncForTest {
		t.Errorf("RefsTo(sys.Exit) = (seen=%v, use=%v, kind=%v), want (true, call, func)", sawRef, gotRef.Use, gotRef.ObjKind)
	}
	if !gotOK || gotSep != "/" {
		t.Errorf("StringValue(sys.Sep) = (%q, %v), want (\"/\", true)", gotSep, gotOK)
	}

	// Inside the ignored package main file, names declared there never match the library,
	// and its own constants resolve to its own declarations.
	mainRefs := 0
	var mainSep string
	var mainSepOK bool
	resMain, _ := evalOnFile(t, files, "internal/sys/a_gen.go", func(r *snib.Run, f *snib.GoFile) {
		r.RefsTo(f, f.Syntax(), func(snib.Reference) {
			mainRefs++
		}, exitID)
		ast.Inspect(f.Syntax(), func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "Sep" {
				if assign, isAssign := parentAssignRHS(f.Syntax(), id); isAssign {
					var status snib.StringStatus
					mainSep, status = r.StringValue(f, assign, snib.AcceptUse("only constant values are collected"))
					mainSepOK = status == snib.StringConstant
				}
			}
			return true
		})
	})
	if mainRefs != 0 || len(resMain.Unresolved) != 0 {
		t.Errorf("a_gen.go RefsTo(sys.Exit): refs=%d unresolved=%v, want 0 and none", mainRefs, resMain.Unresolved)
	}
	if !mainSepOK || mainSep != "GEN" {
		t.Errorf("a_gen.go StringValue(Sep) = (%q, %v), want (\"GEN\", true)", mainSep, mainSepOK)
	}
}

func parentAssignRHS(file *ast.File, target *ast.Ident) (ast.Expr, bool) {
	var found ast.Expr
	ast.Inspect(file, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok && len(as.Rhs) == 1 && as.Rhs[0] == target {
			found = as.Rhs[0]
			return false
		}
		return found == nil
	})
	return found, found != nil
}

func TestStringValueCgoIncompleteType(t *testing.T) {
	files := map[string]string{
		"internal/a/a.go": `package a

/*
#include <stdlib.h>
*/
import "C"

func useCgo() {
	v := "var"
	_ = v
	p := C.malloc(1)
	_ = p.missingConst
}
`,
		"internal/a/a_test.go": `package a

import "testing"

func TestUseCgo(t *testing.T) {
	v := "var"
	_ = v
	p := cgoPtr()
	_ = p.missingConst
}
`,
		"internal/a/helper.go": `package a

/*
#include <stdlib.h>
*/
import "C"

func cgoPtr() *C.char { return nil }
`,
	}
	for _, tc := range []struct {
		target string
		want   snib.FileCoverageForTest
	}{
		{"internal/a/a.go", snib.CoverageTypedUpFrontForTest},
		{"internal/a/a_test.go", snib.CoverageTypedOnDemandForTest},
	} {
		t.Run(tc.target, func(t *testing.T) {
			corpus := snibtest.Fixture(t, rootLayout, "", files)
			defer corpus.Close()

			// Valid string variable: plain false, no unresolved.
			var vVal string
			var vOK bool
			resVar := snib.Evaluate(corpus, snib.Invariant{
				Name:    "cgo-var",
				Claim:   "Platform declarations must identify the same subject for every supported build.",
				Anchors: []snib.Anchor{snib.GoPath("internal/a/a.go")},
				Check: func(r *snib.Run) {
					f := r.GoFile(tc.target)
					if got := f.CoverageForTest(); got != tc.want {
						t.Fatalf("coverage = %v, want %v", got, tc.want)
					}
					ast.Inspect(f.Syntax(), func(n ast.Node) bool {
						if as, ok := n.(*ast.AssignStmt); ok && len(as.Rhs) == 1 {
							if id, ok := as.Rhs[0].(*ast.Ident); ok && id.Name == "v" {
								var status snib.StringStatus
								vVal, status = r.StringValue(f, id, snib.AcceptUse("only constant values are collected"))
								vOK = status == snib.StringConstant
							}
						}
						return true
					})
				},
			})
			if resVar.Err != nil {
				t.Fatalf("valid var unexpected error: %v", resVar.Err)
			}
			if vOK || vVal != "" || len(resVar.Unresolved) != 0 {
				t.Errorf("valid var: got (%q, %v, unres=%v), want (\"\", false, none)", vVal, vOK, resVar.Unresolved)
			}

			// Missing/invalid cgo expression: false and recorded as unresolved with cgo reason.
			var cVal string
			var cOK bool
			resCgo := snib.Evaluate(corpus, snib.Invariant{
				Name:    "cgo-missing",
				Claim:   "Platform declarations must identify the same subject for every supported build.",
				Anchors: []snib.Anchor{snib.GoPath("internal/a/a.go")},
				Check: func(r *snib.Run) {
					f := r.GoFile(tc.target)
					ast.Inspect(f.Syntax(), func(n ast.Node) bool {
						if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "missingConst" {
							var status snib.StringStatus
							cVal, status = r.StringValue(f, sel, snib.AcceptUse("only constant values are collected"))
							cOK = status == snib.StringConstant
						}
						return true
					})
				},
			})
			if resCgo.Err != nil {
				t.Fatalf("missingConst unexpected error: %v", resCgo.Err)
			}
			if cOK || cVal != "" {
				t.Errorf("missingConst: got (%q, %v), want (\"\", false)", cVal, cOK)
			}
			if len(resCgo.Unresolved) != 1 || resCgo.Unresolved[0].Reason != snib.ReasonCgoTypeErrorForTest {
				t.Errorf("missingConst unresolved = %v, want 1 ReasonCgoTypeError", resCgo.Unresolved)
			}
		})
	}
}

func TestIgnoredLibraryBesideCommand(t *testing.T) {
	files := map[string]string{
		"cmd/tool/main.go":       "package main\n\nfunc helper() {}\n\nfunc main() { helper() }\n",
		"cmd/tool/main_plan9.go": "package main\n\nfunc plan9Call() { helper() }\n",
		"cmd/tool/doc_gen.go":    "//go:build ignore\n\npackage tooldoc\n\nfunc docHelper() {}\n",
	}
	helperID := snib.Identity{Pkg: "example.com/fixture/cmd/tool", Name: "helper"}

	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()

	anchorRes := snib.Evaluate(corpus, snib.Invariant{
		Name:    "helper-anchor",
		Claim:   "Platform declarations must identify the same subject for every supported build.",
		Anchors: []snib.Anchor{snib.Func("cmd/tool", "helper")},
		Check:   func(*snib.Run) {},
	})
	if anchorRes.Failed() {
		t.Fatalf("Func(cmd/tool, helper) failed: %s", anchorRes)
	}

	for _, target := range []string{"cmd/tool/main.go", "cmd/tool/main_plan9.go"} {
		t.Run(target, func(t *testing.T) {
			refsTo := 0
			pkgRefs := 0
			res := snib.Evaluate(corpus, snib.Invariant{
				Name:    "refs",
				Claim:   "Platform declarations must identify the same subject for every supported build.",
				Anchors: []snib.Anchor{snib.GoPath(target)},
				Check: func(r *snib.Run) {
					f := r.GoFile(target)
					r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
						if ref.Object == helperID {
							refsTo++
						}
					}, helperID)
					r.PackageRefs(f, f.Syntax(), helperID.Pkg, func(ref snib.Reference) {
						if ref.Object == helperID {
							pkgRefs++
						}
					})
				},
			})
			if refsTo != 1 || pkgRefs != 1 || len(res.Unresolved) != 0 {
				t.Errorf("%s: RefsTo=%d PackageRefs=%d unresolved=%v, want 1, 1, none", target, refsTo, pkgRefs, res.Unresolved)
			}
		})
	}
}

func TestOutsideDirPkgNeighbours(t *testing.T) {
	t.Run("ignored tooldoc beside command excludes Named anchor", func(t *testing.T) {
		corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
			"cmd/tool/main.go":    "package main\n\nfunc main() {}\n",
			"cmd/tool/doc_gen.go": "//go:build ignore\n\npackage tooldoc\n\nfunc docOnly() {}\n",
		})
		defer corpus.Close()
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "named",
			Claim:   "Platform declarations must identify the same subject for every supported build.",
			Anchors: []snib.Anchor{snib.Named("cmd/tool", "docOnly")},
			Check:   func(*snib.Run) {},
		})
		if !res.Failed() {
			t.Fatalf("Named(cmd/tool, docOnly) passed, want fail")
		}
	})

	t.Run("ignored gen beside library excludes Func and Named anchors", func(t *testing.T) {
		corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
			"internal/sys/sys.go": "package sys\n\nfunc Ok() {}\n",
			"internal/sys/gen.go": "//go:build ignore\n\npackage gen\n\nfunc genOnly() {}\n",
		})
		defer corpus.Close()
		for _, tc := range []struct {
			name   string
			anchor snib.Anchor
		}{
			{"Func", snib.Func("internal/sys", "genOnly")},
			{"Named", snib.Named("internal/sys", "genOnly")},
		} {
			res := snib.Evaluate(corpus, snib.Invariant{
				Name:    tc.name,
				Claim:   "Platform declarations must identify the same subject for every supported build.",
				Anchors: []snib.Anchor{tc.anchor},
				Check:   func(*snib.Run) {},
			})
			if !res.Failed() {
				t.Errorf("%s(internal/sys, genOnly) passed, want fail", tc.name)
			}
		}
	})

	t.Run("ignored gen beside library does not conflict with library Sep and Exit", func(t *testing.T) {
		files := map[string]string{
			"internal/sys/gen.go":   "//go:build ignore\n\npackage gen\n\nvar Exit = func(int) {}\n\nconst Sep = \"GEN\"\n",
			"internal/sys/sys.go":   "package sys\n\nfunc Exit(int) {}\n\nconst Sep = \"/\"\n",
			"internal/a/a.go":       "package a\n\nfunc Ok() {}\n",
			"internal/a/a_plan9.go": "package a\n\nimport \"example.com/fixture/internal/sys\"\n\nfunc p() { sys.Exit(1); _ = sys.Sep }\n",
		}
		exitID := snib.Identity{Pkg: "example.com/fixture/internal/sys", Name: "Exit"}
		var (
			sawCall bool
			sepVal  string
			sepOK   bool
		)
		res, _ := evalOnFile(t, files, "internal/a/a_plan9.go", func(r *snib.Run, f *snib.GoFile) {
			snib.CallExprs(f.Syntax(), func(call *ast.CallExpr) {
				result := r.ResolveCall(f, call)
				if !result.IsResolved() {
					return
				}
				id := result.Object
				if id == exitID {
					sawCall = true
				}
			})
			ast.Inspect(f.Syntax(), func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sep" {
					var status snib.StringStatus
					sepVal, status = r.StringValue(f, sel, snib.AcceptUse("only constant values are collected"))
					sepOK = status == snib.StringConstant
				}
				return true
			})
		})
		if !sawCall {
			t.Errorf("Calls missed %v", exitID)
		}
		if !sepOK || sepVal != "/" {
			t.Errorf("StringValue(sys.Sep) = (%q, %v), want (\"/\", true)", sepVal, sepOK)
		}
		if len(res.Unresolved) != 0 {
			t.Errorf("unexpected unresolved: %v", res.Unresolved)
		}
	})

	t.Run("ignored tooldoc declaring helper does not match command helper inside itself", func(t *testing.T) {
		corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
			"cmd/tool/main.go":    "package main\n\nfunc helper() {}\n\nfunc main() { helper() }\n",
			"cmd/tool/doc_gen.go": "//go:build ignore\n\npackage tooldoc\n\nfunc helper() {}\n\nfunc run() { helper() }\n",
		})
		defer corpus.Close()
		helperID := snib.Identity{Pkg: "example.com/fixture/cmd/tool", Name: "helper"}
		refs := 0
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "refs-in-doc",
			Claim:   "Platform declarations must identify the same subject for every supported build.",
			Anchors: []snib.Anchor{snib.GoPath("cmd/tool/doc_gen.go")},
			Check: func(r *snib.Run) {
				f := r.GoFile("cmd/tool/doc_gen.go")
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					if ref.Object == helperID {
						refs++
					}
				}, helperID)
			},
		})
		if refs != 0 || len(res.Unresolved) != 0 {
			t.Errorf("doc_gen.go RefsTo(cmd/tool.helper): refs=%d unresolved=%v, want 0 and none", refs, res.Unresolved)
		}
	})
}

func TestFuncAnchorMultipleDecls(t *testing.T) {
	for _, tc := range []struct {
		name     string
		files    map[string]string
		wantFail bool
	}{
		{
			name: "host func, windows var",
			files: map[string]string{
				"internal/sys/a_win.go":  "//go:build windows\n\npackage sys\n\nvar Exit = func(int) {}\n",
				"internal/sys/b_host.go": "//go:build !windows\n\npackage sys\n\nfunc Exit(int) {}\n",
			},
			wantFail: false,
		},
		{
			name: "bodyless asm first",
			files: map[string]string{
				"internal/sys/a_amd64.go": "//go:build windows\n\npackage sys\n\nfunc Exit(int)\n",
				"internal/sys/b_host.go":  "//go:build !windows\n\npackage sys\n\nfunc Exit(int) {}\n",
			},
			wantFail: false,
		},
		{
			name: "only in ignored package main",
			files: map[string]string{
				"internal/sys/a_gen.go": "//go:build ignore\n\npackage main\n\nfunc Exit(int) {}\n\nfunc main() {}\n",
				"internal/sys/sys.go":   "package sys\n\nfunc Other() {}\n",
			},
			wantFail: true,
		},
		{
			name: "standalone package main",
			files: map[string]string{
				"cmd/tool/main.go": "package main\n\nfunc Exit(int) {}\n\nfunc main() {}\n",
			},
			wantFail: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := "internal/sys"
			if tc.name == "standalone package main" {
				dir = "cmd/tool"
			}
			c := snibtest.Fixture(t, rootLayout, "", tc.files)
			defer c.Close()
			res := snib.Evaluate(c, snib.Invariant{
				Name:    "anchor",
				Claim:   "Platform declarations must identify the same subject for every supported build.",
				Anchors: []snib.Anchor{snib.Func(dir, "Exit")},
				Check:   func(*snib.Run) {},
			})
			if res.Failed() != tc.wantFail {
				t.Fatalf("failed=%v, want %v (%s)", res.Failed(), tc.wantFail, res)
			}
		})
	}
}

func TestUnrelatedUnknownImport(t *testing.T) {
	files := map[string]string{
		"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
		"internal/a/a_js.go": `//go:build js && wasm

package a

import (
	"os"
	"syscall/js"
)

type proc struct{}

func (proc) Exit(int) {}

func jsOnly(p proc) {
	_ = js.Global()
	_ = os.Args
	p.Exit(1)
}
`,
	}
	osExit := snib.Identity{Pkg: "os", Name: "Exit"}
	refs := 0
	res, _ := evalOnFile(t, files, "internal/a/a_js.go", func(r *snib.Run, f *snib.GoFile) {
		r.RefsTo(f, f.Syntax(), func(snib.Reference) {
			refs++
		}, osExit)
	})
	if refs != 0 || len(res.Unresolved) != 0 {
		t.Errorf("RefsTo(os.Exit): refs=%d unresolved=%v, want 0 and none", refs, res.Unresolved)
	}

	pkgRefs := 0
	resPkg, _ := evalOnFile(t, files, "internal/a/a_js.go", func(r *snib.Run, f *snib.GoFile) {
		r.PackageRefs(f, f.Syntax(), "os", func(ref snib.Reference) {
			if ref.Object == osExit {
				pkgRefs++
			}
		})
	})
	if pkgRefs != 0 || len(resPkg.Unresolved) != 0 {
		t.Errorf("PackageRefs(os): refs=%d unresolved=%v, want 0 and none", pkgRefs, resPkg.Unresolved)
	}
}
