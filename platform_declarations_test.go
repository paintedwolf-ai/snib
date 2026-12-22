package snib_test

import (
	"go/ast"
	"strings"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func evalOnFile(t *testing.T, files map[string]string, target string, check func(r *snib.Run, f *snib.GoFile)) (snib.Result, snib.FileCoverage) {
	t.Helper()
	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()
	var cov snib.FileCoverage
	rule := snib.Invariant{
		Name:    "check",
		Anchors: []snib.Anchor{snib.GoPath("internal/a/a.go")},
		Check: func(r *snib.Run) {
			f := r.GoFile(target)
			cov = f.Coverage()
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
		wantCov     snib.FileCoverage
		wantCall    bool
		wantValKind snib.ObjectKind
		wantSep     string
		wantSepOK   bool
		wantUnres   bool
	}{
		{
			target:      "internal/a/a.go",
			wantCov:     snib.CoverageTypedUpFront,
			wantCall:    true,
			wantValKind: snib.ObjFunc,
			wantSep:     "/",
			wantSepOK:   true,
		},
		{
			target:      "internal/a/a_test.go",
			wantCov:     snib.CoverageTypedOnDemand,
			wantCall:    true,
			wantValKind: snib.ObjFunc,
			wantSep:     "/",
			wantSepOK:   true,
		},
		{
			target:      "internal/a/a_plan9.go",
			wantCov:     snib.CoverageBuildConstraint,
			wantCall:    false,
			wantValKind: snib.ObjUnknown,
			wantSep:     "",
			wantSepOK:   false,
			wantUnres:   true,
		},
	} {
		t.Run(tc.target, func(t *testing.T) {
			var (
				sawCall    bool
				sawVal     bool
				valKind    snib.ObjectKind
				sepVal     string
				sepOK      bool
				joinedVal  string
				joinedOK   bool
				sawInt     bool
				sawTrue    bool
				intKind    snib.ObjectKind
				trueKind   snib.ObjectKind
				unresInt   bool
				unresTrue  bool
			)
			res, cov := evalOnFile(t, files, tc.target, func(r *snib.Run, f *snib.GoFile) {
				r.Calls(f, f.Syntax(), func(_ *ast.CallExpr, id snib.Identity) {
					if id == exitID {
						sawCall = true
					}
				})
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					if ref.Use == snib.RefValue && ref.Object == exitID {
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
						sepVal, sepOK = r.ConstString(f, sel)
					case "Joined":
						joinedVal, joinedOK = r.ConstString(f, sel)
					}
					return true
				})
				r.References(f, f.Syntax(), func(ref snib.Reference) {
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
				t.Errorf("ConstString(Sep) = (%q, %v), want (%q, %v)", sepVal, sepOK, tc.wantSep, tc.wantSepOK)
			}
			if tc.wantSepOK {
				if !joinedOK || joinedVal != "/x" {
					t.Errorf("ConstString(Joined) = (%q, %v), want (\"/x\", true)", joinedVal, joinedOK)
				}
			} else if joinedOK {
				t.Errorf("ConstString(Joined) = (%q, true), want false", joinedVal)
			}
			if !sawInt || intKind != snib.ObjType {
				t.Errorf("int reference = (seen=%v, kind=%v), want (true, ObjType)", sawInt, intKind)
			}
			if !sawTrue || trueKind != snib.ObjConst {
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

func TestConstStringByCoverage(t *testing.T) {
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
}
func PROBE(string) {}
`
	variant := func(suffix string) string {
		b := strings.NewReplacer(
			"NAME", "use"+suffix,
			"PROBE", "probe"+suffix,
			"probe(", "probe"+suffix+"(",
			"pkgBase", "pkgBase"+suffix,
			"pkgJoined", "pkgJoined"+suffix,
			"type S", "type S"+suffix,
		).Replace(cbody)
		return "package a\n" + b
	}
	files := map[string]string{
		"internal/a/a.go":       variant("A"),
		"internal/a/a_test.go":  variant("T"),
		"internal/a/a_plan9.go": variant("P"),
	}

	type want struct {
		val string
		ok  bool
	}
	typedWant := []want{
		{"L", true},
		{"ab", true},
		{"lib", true},
		{"lib/x", true},
		{"GET", true},
		{"conv", true},
		{"paren", true},
		{"", false},
	}
	untypedWant := []want{
		{"", false},
		{"ab", true},
		{"lib", true},
		{"", false},
		{"", false},
		{"", false},
		{"paren", true},
		{"", false},
	}

	for _, tc := range []struct {
		target    string
		want      []want
		wantUnres bool
	}{
		{"internal/a/a.go", typedWant, false},
		{"internal/a/a_test.go", typedWant, false},
		{"internal/a/a_plan9.go", untypedWant, true},
	} {
		t.Run(tc.target, func(t *testing.T) {
			var got []want
			res, _ := evalOnFile(t, files, tc.target, func(r *snib.Run, f *snib.GoFile) {
				snib.CallExprs(f.Syntax(), func(c *ast.CallExpr) {
					if !strings.HasPrefix(snib.CalleeName(c), "probe") {
						return
					}
					v, ok := r.ConstString(f, c.Args[0])
					got = append(got, want{v, ok})
				})
			})
			if len(got) != len(tc.want) {
				t.Fatalf("got %d probes (%v), want %d", len(got), got, len(tc.want))
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("probe %d: got %+v, want %+v", i+1, got[i], tc.want[i])
				}
			}
			if (len(res.Unresolved) > 0) != tc.wantUnres {
				t.Errorf("len(Unresolved) = %d (%v), wantUnres = %v", len(res.Unresolved), res.Unresolved, tc.wantUnres)
			}
		})
	}
}

func TestConstStringTypedNeverFallsBack(t *testing.T) {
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
						gotVal, gotOK = r.ConstString(f, s)
					}
					return true
				})
			})
			if gotOK || gotVal != "" {
				t.Errorf("ConstString(sys.Name) = (%q, %v), want (\"\", false)", gotVal, gotOK)
			}
			if (len(res.Unresolved) > 0) != tc.wantUnres {
				t.Errorf("len(Unresolved) = %d (%v), wantUnres = %v", len(res.Unresolved), res.Unresolved, tc.wantUnres)
			}
		})
	}
}

func TestIgnoredMainBesideLibrary(t *testing.T) {
	files := map[string]string{
		"internal/sys/a_gen.go": "//go:build ignore\n\npackage main\n\nvar Exit = func(int) {}\n\nconst Sep = \"GEN\"\n\nfunc main() { Exit(1) }\n",
		"internal/sys/sys.go":   "package sys\n\nfunc Exit(int) {}\n\nconst Sep = \"/\"\n",
		"internal/a/a.go":       "package a\n\nfunc Ok() {}\n",
		"internal/a/a_test.go":  "package a\n\nimport \"example.com/fixture/internal/sys\"\n\nfunc u() { sys.Exit(1); _ = sys.Sep }\n",
	}
	exitID := snib.Identity{Pkg: "example.com/fixture/internal/sys", Name: "Exit"}

	var (
		gotRef  snib.Reference
		sawRef  bool
		gotSep  string
		gotOK   bool
	)
	res, _ := evalOnFile(t, files, "internal/a/a_test.go", func(r *snib.Run, f *snib.GoFile) {
		r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
			sawRef = true
			gotRef = ref
		}, exitID)
		ast.Inspect(f.Syntax(), func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "Sep" {
				gotSep, gotOK = r.ConstString(f, s)
			}
			return true
		})
	})
	if len(res.Unresolved) > 0 {
		t.Fatalf("unexpected unresolved: %v", res.Unresolved)
	}
	if !sawRef || gotRef.Use != snib.RefCall || gotRef.ObjKind != snib.ObjFunc {
		t.Errorf("RefsTo(sys.Exit) = (seen=%v, use=%v, kind=%v), want (true, call, func)", sawRef, gotRef.Use, gotRef.ObjKind)
	}
	if !gotOK || gotSep != "/" {
		t.Errorf("ConstString(sys.Sep) = (%q, %v), want (\"/\", true)", gotSep, gotOK)
	}

	// Inside the ignored package main file, names declared there never match the library.
	mainRefs := 0
	resMain, _ := evalOnFile(t, files, "internal/sys/a_gen.go", func(r *snib.Run, f *snib.GoFile) {
		r.RefsTo(f, f.Syntax(), func(snib.Reference) {
			mainRefs++
		}, exitID)
	})
	if mainRefs != 0 || len(resMain.Unresolved) != 0 {
		t.Errorf("a_gen.go RefsTo(sys.Exit): refs=%d unresolved=%v, want 0 and none", mainRefs, resMain.Unresolved)
	}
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
