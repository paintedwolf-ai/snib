package snib_test

import (
	"go/ast"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func collectCalls(f *snib.GoFile) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(f.Syntax(), func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			calls = append(calls, call)
		}
		return true
	})
	return calls
}

func collectSelectors(f *snib.GoFile) []*ast.SelectorExpr {
	var sels []*ast.SelectorExpr
	ast.Inspect(f.Syntax(), func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			sels = append(sels, sel)
		}
		return true
	})
	return sels
}

func TestSyntacticBuildConstrainedPositive(t *testing.T) {
	t.Parallel()
	corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"internal/yaml.v3/yaml.go": "package yaml\n\nfunc Load() {}\n",
		"internal/app/app.go":      "package app\n\nfunc Run() {}\n",
		"internal/app/other_os.go": "//go:build windows && darwin\n\npackage app\n\nimport (\n\t\"os\"\n\t\"example.com/fixture/internal/yaml.v3\"\n)\n\nfunc otherOS() {\n\tos.Exit(1)\n\tyaml.Load()\n}\n",
	})
	defer corpus.Close()

	g := corpus.Go()
	f, ok := g.File("internal/app/other_os.go")
	if !ok {
		t.Fatal("missing internal/app/other_os.go")
	}
	if cov := corpus.FileCoverage(f); cov != snib.CoverageBuildConstraint {
		t.Fatalf("coverage = %v, want %v", cov, snib.CoverageBuildConstraint)
	}
	if cov := f.Coverage(); cov != snib.CoverageBuildConstraint {
		t.Fatalf("f.Coverage() = %v, want %v", cov, snib.CoverageBuildConstraint)
	}

	calls := collectCalls(f)
	if len(calls) != 2 {
		t.Fatalf("got %d calls, want 2", len(calls))
	}

	want := []struct {
		line int
		obj  snib.Identity
	}{
		{line: 11, obj: snib.Identity{Pkg: "os", Name: "Exit", Kind: snib.ObjFunc}},
		{line: 12, obj: snib.Identity{Pkg: "example.com/fixture/internal/yaml.v3", Name: "Load", Kind: snib.ObjFunc}},
	}
	for i, w := range want {
		res := f.ResolveCallSyntactic(calls[i])
		if res.Kind != snib.Resolved {
			t.Fatalf("call %d: kind = %v (reason %v), want %v", i, res.Kind, res.Reason, snib.Resolved)
		}
		if res.Object != w.obj {
			t.Fatalf("call %d: object = %+v, want %+v", i, res.Object, w.obj)
		}
		if gotLine := g.Line(res.Pos); gotLine != w.line {
			t.Fatalf("call %d: line = %d, want %d", i, gotLine, w.line)
		}
	}
}

func TestSyntacticShadowingCountercases(t *testing.T) {
	t.Parallel()
	src := `//go:build windows && darwin

package app

import "os"

type fake struct{}

func (fake) Exit(int) {}

func shadowBefore() {
	os := fake{}
	os.Exit(1)
}

func shadowAfter() {
	os.Exit(1)
	{
		os := fake{}
		_ = os
	}
}

func shadowParam(os fake) {
	os.Exit(1)
}

func shadowResult() (os fake) {
	os.Exit(1)
	return
}

func (os fake) shadowRecv() {
	os.Exit(1)
}

func shadowRange(xs []fake) {
	for _, os := range xs {
		os.Exit(1)
	}
}

func shadowTypeSwitch(v any) {
	switch os := v.(type) {
	case fake:
		os.Exit(1)
	}
}
`
	corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"internal/app/app.go":    "package app\n",
		"internal/app/shadow.go": src,
	})
	defer corpus.Close()

	g := corpus.Go()
	f, ok := g.File("internal/app/shadow.go")
	if !ok {
		t.Fatal("missing internal/app/shadow.go")
	}

	wantLines := []int{13, 17, 25, 29, 34, 39, 46}
	calls := collectCalls(f)
	if len(calls) != len(wantLines) {
		t.Fatalf("got %d calls, want %d", len(calls), len(wantLines))
	}
	for i, call := range calls {
		res := f.ResolveCallSyntactic(call)
		if res.Kind != snib.Unresolved {
			t.Fatalf("call %d (line %d): kind = %v, want %v", i, g.Line(call.Pos()), res.Kind, snib.Unresolved)
		}
		if res.Reason != snib.ReasonShadowedQualifier {
			t.Fatalf("call %d (line %d): reason = %v, want %v", i, g.Line(call.Pos()), res.Reason, snib.ReasonShadowedQualifier)
		}
		if gotLine := g.Line(res.Pos); gotLine != wantLines[i] {
			t.Fatalf("call %d: line = %d, want %d", i, gotLine, wantLines[i])
		}
	}
}

func TestSyntacticDotImportUnresolved(t *testing.T) {
	t.Parallel()
	corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"internal/app/app.go": "package app\n",
		"internal/app/dot.go": "//go:build windows && darwin\n\npackage app\n\nimport . \"os\"\n\nfunc run() {\n\tExit(1)\n}\n",
	})
	defer corpus.Close()

	g := corpus.Go()
	f, ok := g.File("internal/app/dot.go")
	if !ok {
		t.Fatal("missing internal/app/dot.go")
	}

	calls := collectCalls(f)
	if len(calls) != 1 {
		t.Fatalf("got %d calls, want 1", len(calls))
	}
	res := f.ResolveCallSyntactic(calls[0])
	if res.Kind != snib.Unresolved || res.Reason != snib.ReasonDotImport {
		t.Fatalf("call resolution = %+v, want Unresolved/ReasonDotImport", res)
	}
	if gotLine := g.Line(res.Pos); gotLine != 8 {
		t.Fatalf("call line = %d, want 8", gotLine)
	}

	id, ok := calls[0].Fun.(*ast.Ident)
	if !ok {
		t.Fatalf("call.Fun = %T, want *ast.Ident", calls[0].Fun)
	}
	idRes := f.ResolveIdentSyntactic(id)
	if idRes.Kind != snib.Unresolved || idRes.Reason != snib.ReasonDotImport {
		t.Fatalf("ident resolution = %+v, want Unresolved/ReasonDotImport", idRes)
	}
	if gotLine := g.Line(idRes.Pos); gotLine != 8 {
		t.Fatalf("ident line = %d, want 8", gotLine)
	}
}

func TestSyntacticPackageNameDiffersFromDir(t *testing.T) {
	t.Parallel()
	corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"internal/my-pkg/p.go": "package mypkg\n\nfunc Ping() {}\n",
		"internal/app/use.go":  "//go:build windows && darwin\n\npackage app\n\nimport \"example.com/fixture/internal/my-pkg\"\n\nfunc use() {\n\tmypkg.Ping()\n}\n",
		"internal/app/app.go":  "package app\n",
	})
	defer corpus.Close()

	g := corpus.Go()
	f, ok := g.File("internal/app/use.go")
	if !ok {
		t.Fatal("missing internal/app/use.go")
	}

	if got, ok := f.ImportPath("mypkg"); !ok || got != "example.com/fixture/internal/my-pkg" {
		t.Fatalf("ImportPath(mypkg) = (%q, %v), want (example.com/fixture/internal/my-pkg, true)", got, ok)
	}
	if got, ok := f.ImportPath("my-pkg"); ok {
		t.Fatalf("ImportPath(my-pkg) = (%q, true), want (_, false)", got)
	}

	calls := collectCalls(f)
	if len(calls) != 1 {
		t.Fatalf("got %d calls, want 1", len(calls))
	}
	res := f.ResolveCallSyntactic(calls[0])
	want := snib.Identity{Pkg: "example.com/fixture/internal/my-pkg", Name: "Ping", Kind: snib.ObjFunc}
	if res.Kind != snib.Resolved || res.Object != want {
		t.Fatalf("resolution = %+v, want Resolved %+v", res, want)
	}
	if gotLine := g.Line(res.Pos); gotLine != 8 {
		t.Fatalf("line = %d, want 8", gotLine)
	}
}

func TestSyntacticCgoAndUnknownImport(t *testing.T) {
	t.Parallel()
	corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"internal/app/app.go":     "package app\n",
		"internal/app/cgo_os.go":  "//go:build windows && darwin\n\npackage app\n\nimport \"C\"\n\nfunc callC() {\n\tC.puts(nil)\n\t_ = C.errno\n}\n",
		"internal/app/unknown.go": "//go:build windows && darwin\n\npackage app\n\nimport \"example.com/missing/mystery\"\n\nfunc callMissing() {\n\tmystery.Run()\n}\n",
	})
	defer corpus.Close()

	g := corpus.Go()

	cgoFile, ok := g.File("internal/app/cgo_os.go")
	if !ok {
		t.Fatal("missing internal/app/cgo_os.go")
	}
	calls := collectCalls(cgoFile)
	if len(calls) != 1 {
		t.Fatalf("got %d cgo calls, want 1", len(calls))
	}
	cgoRes := cgoFile.ResolveCallSyntactic(calls[0])
	wantCall := snib.Identity{Pkg: "C", Name: "puts", Kind: snib.ObjFunc}
	if cgoRes.Kind != snib.Resolved || cgoRes.Object != wantCall {
		t.Fatalf("cgo call = %+v, want Resolved %+v", cgoRes, wantCall)
	}
	if gotLine := g.Line(cgoRes.Pos); gotLine != 8 {
		t.Fatalf("cgo call line = %d, want 8", gotLine)
	}

	sels := collectSelectors(cgoFile)
	if len(sels) != 2 {
		t.Fatalf("got %d cgo selectors, want 2", len(sels))
	}
	errnoRes := cgoFile.ResolveSelectorSyntactic(sels[1])
	wantSel := snib.Identity{Pkg: "C", Name: "errno", Kind: snib.ObjUnknown}
	if errnoRes.Kind != snib.Resolved || errnoRes.Object != wantSel {
		t.Fatalf("cgo selector = %+v, want Resolved %+v", errnoRes, wantSel)
	}
	if gotLine := g.Line(errnoRes.Pos); gotLine != 9 {
		t.Fatalf("cgo selector line = %d, want 9", gotLine)
	}

	unkFile, ok := g.File("internal/app/unknown.go")
	if !ok {
		t.Fatal("missing internal/app/unknown.go")
	}
	unkCalls := collectCalls(unkFile)
	if len(unkCalls) != 1 {
		t.Fatalf("got %d unknown calls, want 1", len(unkCalls))
	}
	unkRes := unkFile.ResolveCallSyntactic(unkCalls[0])
	if unkRes.Kind != snib.Unresolved || unkRes.Reason != snib.ReasonUnknownImportName {
		t.Fatalf("unknown import call = %+v, want Unresolved/ReasonUnknownImportName", unkRes)
	}
	if gotLine := g.Line(unkRes.Pos); gotLine != 8 {
		t.Fatalf("unknown import line = %d, want 8", gotLine)
	}
}

func TestFileCoverageReasons(t *testing.T) {
	t.Parallel()
	corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"internal/app/main.go":      "package app\n\nfunc Main() {}\n",
		"internal/app/main_test.go": "package app\n\nimport \"testing\"\n\nfunc TestMain(t *testing.T) {}\n",
		"internal/app/other_os.go":  "//go:build windows && darwin\n\npackage app\n\nfunc otherOS() {}\n",
		"test/helper.go":            "package test\n\nfunc Helper() {}\n",
	})
	defer corpus.Close()

	g := corpus.Go()
	want := map[string]snib.FileCoverage{
		"internal/app/main.go":      snib.CoverageTyped,
		"internal/app/main_test.go": snib.CoverageTyped,
		"internal/app/other_os.go":  snib.CoverageBuildConstraint,
		"test/helper.go":            snib.CoverageExcludedLayout,
	}
	for rel, wantCov := range want {
		f, ok := g.File(rel)
		if !ok {
			t.Fatalf("missing %s", rel)
		}
		if got := corpus.FileCoverage(f); got != wantCov {
			t.Errorf("%s: FileCoverage = %v, want %v", rel, got, wantCov)
		}
		if got := f.Coverage(); got != wantCov {
			t.Errorf("%s: f.Coverage() = %v, want %v", rel, got, wantCov)
		}
	}
	if stats := corpus.Stats(); stats.TypeChecks != 0 {
		t.Fatalf("FileCoverage triggered type-check: stats = %+v", stats)
	}
}

func TestSyntacticAgreesWithTyped(t *testing.T) {
	t.Parallel()
	corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{
		"internal/yaml.v3/yaml.go": "package yaml\n\nfunc Load() {}\n",
		"internal/agree/real.go": `package agree

import (
	"os"
	quit "os"
)

func realCalls() {
	os.Exit(1)
	quit.Exit(2)
}
`,
		"internal/agree/shadow.go": `package agree

import "os"

type fakeOS struct{}

func (fakeOS) Exit(int) {}

func shadowBefore() {
	os := fakeOS{}
	os.Exit(1)
}

func shadowAfter() {
	os.Exit(1)
	{
		os := fakeOS{}
		_ = os
	}
}
`,
		"internal/agree/dot.go": `package agree

import . "os"

func dotCall() {
	Exit(1)
}
`,
		"internal/agree/ver.go": `package agree

import "example.com/fixture/internal/yaml.v3"

func verCall() {
	yaml.Load()
}
`,
		"internal/agree/val.go": `package agree

import "os"

func valRef() {
	fn := os.Exit
	fn(1)
}
`,
	})
	defer corpus.Close()

	prog := corpus.Types()
	pkg := prog.Packages["example.com/fixture/internal/agree"]
	if pkg == nil {
		t.Fatal("missing typed package example.com/fixture/internal/agree")
	}

	g := corpus.Go()
	resolvedCalls := 0
	resolvedSels := 0
	shadowUnresolved := 0
	dotUnresolved := 0

	for _, f := range pkg.Files {
		ast.Inspect(f.Syntax(), func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				syn := f.ResolveCallSyntactic(node)
				fn := pkg.Callee(node)
				if syn.IsResolved() {
					resolvedCalls++
					if fn == nil {
						t.Errorf("%s:%d: syntactic resolved %v, typed Callee returned nil", f.Rel, g.Line(node.Pos()), syn.Object)
						return true
					}
					typedID, ok := snib.IdentityOf(fn)
					if !ok {
						t.Errorf("%s:%d: typed Callee %v has no Identity", f.Rel, g.Line(node.Pos()), fn)
						return true
					}
					if syn.Object.Pkg != typedID.Pkg || syn.Object.Recv != typedID.Recv || syn.Object.Name != typedID.Name {
						t.Errorf("%s:%d: syntactic = (%s, %s, %s), typed = (%s, %s, %s)",
							f.Rel, g.Line(node.Pos()),
							syn.Object.Pkg, syn.Object.Recv, syn.Object.Name,
							typedID.Pkg, typedID.Recv, typedID.Name)
					}
				}
				if f.Rel == "internal/agree/shadow.go" {
					if syn.Kind != snib.Unresolved || syn.Reason != snib.ReasonShadowedQualifier {
						t.Errorf("%s:%d: got %+v, want Unresolved/ReasonShadowedQualifier", f.Rel, g.Line(node.Pos()), syn)
					}
					shadowUnresolved++
				}
				if f.Rel == "internal/agree/dot.go" {
					if syn.Kind != snib.Unresolved || syn.Reason != snib.ReasonDotImport {
						t.Errorf("%s:%d: got %+v, want Unresolved/ReasonDotImport", f.Rel, g.Line(node.Pos()), syn)
					}
					dotUnresolved++
				}
			case *ast.SelectorExpr:
				syn := f.ResolveSelectorSyntactic(node)
				if !syn.IsResolved() {
					return true
				}
				resolvedSels++
				obj := pkg.Info.Uses[node.Sel]
				if obj == nil {
					if selInfo := pkg.Info.Selections[node]; selInfo != nil {
						obj = selInfo.Obj()
					}
				}
				typedID, ok := snib.IdentityOf(obj)
				if !ok {
					t.Errorf("%s:%d: syntactic resolved selector %v, typed has no Identity", f.Rel, g.Line(node.Pos()), syn.Object)
					return true
				}
				if syn.Object.Pkg != typedID.Pkg || syn.Object.Recv != typedID.Recv || syn.Object.Name != typedID.Name {
					t.Errorf("%s:%d: selector syntactic = (%s, %s, %s), typed = (%s, %s, %s)",
						f.Rel, g.Line(node.Pos()),
						syn.Object.Pkg, syn.Object.Recv, syn.Object.Name,
						typedID.Pkg, typedID.Recv, typedID.Name)
				}
			}
			return true
		})
	}

	if resolvedCalls != 3 {
		t.Errorf("resolvedCalls = %d, want 3 (real.go x2, ver.go x1)", resolvedCalls)
	}
	if resolvedSels != 4 {
		t.Errorf("resolvedSels = %d, want 4 (real.go x2, ver.go x1, val.go x1)", resolvedSels)
	}
	if shadowUnresolved != 2 {
		t.Errorf("shadowUnresolved = %d, want 2", shadowUnresolved)
	}
	if dotUnresolved != 1 {
		t.Errorf("dotUnresolved = %d, want 1", dotUnresolved)
	}
}
