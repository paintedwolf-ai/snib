package snib

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"testing"
)

var syntacticRootLayout = Layout{
	GoRoots:          []string{"."},
	SourceRoots:      []string{"."},
	ExcludeTypeCheck: []string{"test"},
}

func syntacticFixture(t *testing.T, layout Layout, files map[string]string) *Corpus {
	t.Helper()
	root := t.TempDir()
	if _, ok := files["go.mod"]; !ok {
		p := filepath.Join(root, "go.mod")
		if err := os.WriteFile(p, []byte("module example.com/fixture\n\ngo 1.23.0\n"), 0o644); err != nil {
			t.Fatalf("write go.mod: %v", err)
		}
	}
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	return LoadFixture(root, layout)
}

func collectCalls(f *GoFile) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(f.Syntax(), func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			calls = append(calls, call)
		}
		return true
	})
	return calls
}

func collectSelectors(f *GoFile) []*ast.SelectorExpr {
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
	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/yaml.v3/yaml.go": "package yaml\n\nfunc Load() {}\n",
		"internal/app/app.go":      "package app\n\nfunc Run() {}\n",
		"internal/app/other_os.go": "//go:build windows && darwin\n\npackage app\n\nimport (\n\t\"os\"\n\t\"example.com/fixture/internal/yaml.v3\"\n)\n\nfunc otherOS() {\n\tos.Exit(1)\n\tyaml.Load()\n}\n",
	})
	defer corpus.Close()

	g := corpus.Go()
	f, ok := g.file("internal/app/other_os.go")
	if !ok {
		t.Fatal("missing internal/app/other_os.go")
	}
	if cov := corpus.fileCoverage(f); cov != coverageBuildConstraint {
		t.Fatalf("coverage = %v, want %v", cov, coverageBuildConstraint)
	}
	if cov := f.coverage(); cov != coverageBuildConstraint {
		t.Fatalf("f.Coverage() = %v, want %v", cov, coverageBuildConstraint)
	}

	calls := collectCalls(f)
	if len(calls) != 2 {
		t.Fatalf("got %d calls, want 2", len(calls))
	}

	want := []struct {
		line    int
		obj     Identity
		objKind ObjectKind
	}{
		{line: 11, obj: Identity{Pkg: "os", Name: "Exit"}, objKind: ObjUnknown},
		{line: 12, obj: Identity{Pkg: "example.com/fixture/internal/yaml.v3", Name: "Load"}, objKind: ObjFunc},
	}
	for i, w := range want {
		res := f.resolveCallSyntactic(calls[i])
		if res.kind != resolved {
			t.Fatalf("call %d: kind = %v (reason %v), want %v", i, res.kind, res.reason, resolved)
		}
		if res.Object != w.obj {
			t.Fatalf("call %d: object = %+v, want %+v", i, res.Object, w.obj)
		}
		if res.objKind != w.objKind {
			t.Fatalf("call %d: objKind = %v, want %v", i, res.objKind, w.objKind)
		}
		if gotLine := g.Line(res.pos); gotLine != w.line {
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

type Box[T interface{ Exit(int) }] struct{ v T }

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

func (b Box[os]) shadowRecvTypeParam() {
	os.Exit(b.v, 1)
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
	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/app/app.go":    "package app\n",
		"internal/app/shadow.go": src,
	})
	defer corpus.Close()

	g := corpus.Go()
	f, ok := g.file("internal/app/shadow.go")
	if !ok {
		t.Fatal("missing internal/app/shadow.go")
	}

	wantLines := []int{15, 19, 27, 31, 36, 40, 45, 52}
	calls := collectCalls(f)
	if len(calls) != len(wantLines) {
		t.Fatalf("got %d calls, want %d", len(calls), len(wantLines))
	}
	for i, call := range calls {
		res := f.resolveCallSyntactic(call)
		if res.kind != unresolved {
			t.Fatalf("call %d (line %d): kind = %v, want %v", i, g.Line(call.Pos()), res.kind, unresolved)
		}
		if res.reason != ReasonShadowedQualifier {
			t.Fatalf("call %d (line %d): reason = %v, want %v", i, g.Line(call.Pos()), res.reason, ReasonShadowedQualifier)
		}
		if gotLine := g.Line(res.pos); gotLine != wantLines[i] {
			t.Fatalf("call %d: line = %d, want %d", i, gotLine, wantLines[i])
		}
	}
}

func TestSyntacticDotImportUnresolved(t *testing.T) {
	t.Parallel()
	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/app/app.go": "package app\n",
		"internal/app/dot.go": "//go:build windows && darwin\n\npackage app\n\nimport . \"os\"\n\nfunc run() {\n\tExit(1)\n}\n",
	})
	defer corpus.Close()

	g := corpus.Go()
	f, ok := g.file("internal/app/dot.go")
	if !ok {
		t.Fatal("missing internal/app/dot.go")
	}

	calls := collectCalls(f)
	if len(calls) != 1 {
		t.Fatalf("got %d calls, want 1", len(calls))
	}
	res := f.resolveCallSyntactic(calls[0])
	if res.kind != unresolved || res.reason != ReasonDotImport {
		t.Fatalf("call resolution = %+v, want Unresolved/ReasonDotImport", res)
	}
	if gotLine := g.Line(res.pos); gotLine != 8 {
		t.Fatalf("call line = %d, want 8", gotLine)
	}

	id, ok := calls[0].Fun.(*ast.Ident)
	if !ok {
		t.Fatalf("call.Fun = %T, want *ast.Ident", calls[0].Fun)
	}
	idRes := f.resolveIdentSyntactic(id)
	if idRes.kind != unresolved || idRes.reason != ReasonDotImport {
		t.Fatalf("ident resolution = %+v, want Unresolved/ReasonDotImport", idRes)
	}
	if gotLine := g.Line(idRes.pos); gotLine != 8 {
		t.Fatalf("ident line = %d, want 8", gotLine)
	}
}

func TestSyntacticPackageNameDiffersFromDir(t *testing.T) {
	t.Parallel()
	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/my-pkg/p.go": "package mypkg\n\nfunc Ping() {}\n",
		"internal/app/use.go":  "//go:build windows && darwin\n\npackage app\n\nimport \"example.com/fixture/internal/my-pkg\"\n\nfunc use() {\n\tmypkg.Ping()\n}\n",
		"internal/app/app.go":  "package app\n",
	})
	defer corpus.Close()

	g := corpus.Go()
	f, ok := g.file("internal/app/use.go")
	if !ok {
		t.Fatal("missing internal/app/use.go")
	}

	if got, ok := f.importPath("mypkg"); !ok || got != "example.com/fixture/internal/my-pkg" {
		t.Fatalf("ImportPath(mypkg) = (%q, %v), want (example.com/fixture/internal/my-pkg, true)", got, ok)
	}
	if got, ok := f.importPath("my-pkg"); ok {
		t.Fatalf("ImportPath(my-pkg) = (%q, true), want (_, false)", got)
	}

	calls := collectCalls(f)
	if len(calls) != 1 {
		t.Fatalf("got %d calls, want 1", len(calls))
	}
	res := f.resolveCallSyntactic(calls[0])
	want := Identity{Pkg: "example.com/fixture/internal/my-pkg", Name: "Ping"}
	if res.kind != resolved || res.Object != want || res.objKind != ObjFunc {
		t.Fatalf("resolution = %+v, want Resolved %+v (ObjFunc)", res, want)
	}
	if gotLine := g.Line(res.pos); gotLine != 8 {
		t.Fatalf("line = %d, want 8", gotLine)
	}
}

func TestSyntacticCgoAndUnknownImport(t *testing.T) {
	t.Parallel()
	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/app/app.go":     "package app\n",
		"internal/app/cgo_os.go":  "//go:build windows && darwin\n\npackage app\n\nimport \"C\"\n\nfunc callC() {\n\tC.puts(nil)\n\t_ = C.errno\n}\n",
		"internal/app/unknown.go": "//go:build windows && darwin\n\npackage app\n\nimport \"example.com/missing/mystery\"\n\nfunc callMissing() {\n\tmystery.Run()\n}\n",
	})
	defer corpus.Close()

	g := corpus.Go()

	cgoFile, ok := g.file("internal/app/cgo_os.go")
	if !ok {
		t.Fatal("missing internal/app/cgo_os.go")
	}
	calls := collectCalls(cgoFile)
	if len(calls) != 1 {
		t.Fatalf("got %d cgo calls, want 1", len(calls))
	}
	cgoRes := cgoFile.resolveCallSyntactic(calls[0])
	wantCall := Identity{Pkg: "C", Name: "puts"}
	if cgoRes.kind != resolved || cgoRes.Object != wantCall || cgoRes.objKind != ObjUnknown {
		t.Fatalf("cgo call = %+v, want Resolved %+v (ObjUnknown)", cgoRes, wantCall)
	}
	if gotLine := g.Line(cgoRes.pos); gotLine != 8 {
		t.Fatalf("cgo call line = %d, want 8", gotLine)
	}

	sels := collectSelectors(cgoFile)
	if len(sels) != 2 {
		t.Fatalf("got %d cgo selectors, want 2", len(sels))
	}
	errnoRes := cgoFile.resolveSelectorSyntactic(sels[1])
	wantSel := Identity{Pkg: "C", Name: "errno"}
	if errnoRes.kind != resolved || errnoRes.Object != wantSel || errnoRes.objKind != ObjUnknown {
		t.Fatalf("cgo selector = %+v, want Resolved %+v (ObjUnknown)", errnoRes, wantSel)
	}
	if gotLine := g.Line(errnoRes.pos); gotLine != 9 {
		t.Fatalf("cgo selector line = %d, want 9", gotLine)
	}

	unkFile, ok := g.file("internal/app/unknown.go")
	if !ok {
		t.Fatal("missing internal/app/unknown.go")
	}
	unkCalls := collectCalls(unkFile)
	if len(unkCalls) != 1 {
		t.Fatalf("got %d unknown calls, want 1", len(unkCalls))
	}
	unkRes := unkFile.resolveCallSyntactic(unkCalls[0])
	if unkRes.kind != unresolved || unkRes.reason != ReasonUnknownImportName {
		t.Fatalf("unknown import call = %+v, want Unresolved/ReasonUnknownImportName", unkRes)
	}
	if gotLine := g.Line(unkRes.pos); gotLine != 8 {
		t.Fatalf("unknown import line = %d, want 8", gotLine)
	}
}

func TestSyntacticTypesRequiredAndPackageRef(t *testing.T) {
	t.Parallel()
	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/app/app.go": `package app

import "time"

type S struct{ Name int }

func Name() {}

func use(t time.Time) {
	_ = time.Duration(5)
	_ = S{Name: 1}
	_ = t.Unix()
}
`,
		"internal/app/app_test.go": `package app

import "testing"

func helper() {}

func TestHelper(t *testing.T) {
	helper()
}
`,
		"test/app/other.go": "package app\nfunc Other() {}\n",
		"test/app/app.go": `package app

import "time"

type S struct{ Name int }

func Name() {}

func use(t time.Time) {
	_ = time.Duration(5)
	_ = S{Name: 1}
	_ = t.Unix()
}
`,
	})
	defer corpus.Close()

	g := corpus.Go()
	appFile, ok := g.file("internal/app/app.go")
	if !ok {
		t.Fatal("missing internal/app/app.go")
	}
	calls := collectCalls(appFile)
	if len(calls) != 2 {
		t.Fatalf("got %d calls, want 2", len(calls))
	}

	// time.Duration(5): external package, cannot tell conversion from call.
	durRes := appFile.resolveCallSyntactic(calls[0])
	wantDur := Identity{Pkg: "time", Name: "Duration"}
	if durRes.kind != resolved || durRes.Object != wantDur || durRes.objKind != ObjUnknown {
		t.Fatalf("time.Duration(5) = %+v, want Resolved %+v with ObjUnknown", durRes, wantDur)
	}

	// t.Unix(): non-import base may be a method -> ReasonTypesRequired for general question.
	unixRes := appFile.resolveCallSyntactic(calls[1])
	if unixRes.kind != unresolved || unixRes.reason != ReasonTypesRequired {
		t.Fatalf("t.Unix() general = %+v, want Unresolved/ReasonTypesRequired", unixRes)
	}

	var keyIdent *ast.Ident
	ast.Inspect(appFile.Syntax(), func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Name" {
				keyIdent = id
			}
		}
		return true
	})
	if keyIdent == nil {
		t.Fatal("missing composite literal key Name")
	}
	keyRes := appFile.resolveIdentSyntactic(keyIdent)
	if keyRes.kind != unresolved || keyRes.reason != ReasonTypesRequired {
		t.Fatalf("S{Name: 1} key = %+v, want Unresolved/ReasonTypesRequired", keyRes)
	}

	// Targeted RefsTo on an untyped file rules out t.Unix() and S{Name: 1}
	// syntactically when targeting another package or another name, and reports
	// ReasonTypesRequired only when targeting the file's own package and name.
	runRefsTo := func(target Identity) Result {
		return Evaluate(corpus, Invariant{
			Name:    "refs-to-" + target.String(),
			Claim:   "Unchecked files must preserve binding identity so shadowed names cannot pass silently.",
			Anchors: []Anchor{Package("internal/app")},
			Check: func(r *Run) {
				f := r.GoFile("test/app/app.go")
				r.RefsTo(f, f.Syntax(), func(Reference) {}, target)
			},
		})
	}
	for _, target := range []Identity{
		{Pkg: "os", Name: "Exit"},
		{Pkg: "os", Name: "Unix"},
		{Pkg: "os", Name: "Name"},
		{Pkg: "example.com/fixture/test/app", Name: "Other"},
	} {
		if res := runRefsTo(target); res.Failed() {
			t.Fatalf("RefsTo(%v) on test/app/app.go unexpectedly failed:\n%s", target, res)
		}
	}
	sameNameRes := runRefsTo(Identity{Pkg: "example.com/fixture/test/app", Name: "Name"})
	if len(sameNameRes.Unresolved) != 1 || sameNameRes.Unresolved[0].Reason != ReasonTypesRequired {
		t.Fatalf("RefsTo(test/app.Name) = %+v, want 1 Unresolved(ReasonTypesRequired)", sameNameRes)
	}
	if stats := corpus.Stats(); stats.TypeChecks != 0 || stats.OnDemandUnits != 0 {
		t.Fatalf("excluded file must not escalate to type-checking: stats = %+v", stats)
	}

	// helper() declared in app_test.go must resolve (not NotAReference).
	testFile, ok := g.file("internal/app/app_test.go")
	if !ok {
		t.Fatal("missing internal/app/app_test.go")
	}
	testCalls := collectCalls(testFile)
	if len(testCalls) != 1 {
		t.Fatalf("got %d test calls, want 1", len(testCalls))
	}
	helperRes := testFile.resolveCallSyntactic(testCalls[0])
	wantHelper := Identity{Pkg: "example.com/fixture/internal/app", Name: "helper"}
	if helperRes.kind != resolved || helperRes.Object != wantHelper || helperRes.objKind != ObjFunc {
		t.Fatalf("helper() in test file = %+v, want Resolved %+v (ObjFunc)", helperRes, wantHelper)
	}
}

func TestSyntacticAfterASTCacheEvictionAndMissingPos(t *testing.T) {
	t.Parallel()
	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/app/app.go": `package app

import "os"

type S struct{ Name int }

func Name() {}

type fake struct{}

func (fake) Exit(int) {}

func run() {
	_ = S{Name: 1}
	os := fake{}
	os.Exit(1)
}
`,
	})
	defer corpus.Close()

	f, ok := corpus.Go().file("internal/app/app.go")
	if !ok {
		t.Fatal("missing internal/app/app.go")
	}

	var keyIdent *ast.Ident
	ast.Inspect(f.Syntax(), func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Name" {
				keyIdent = id
			}
		}
		return true
	})
	calls := collectCalls(f)
	if keyIdent == nil || len(calls) != 1 {
		t.Fatalf("setup failed: keyIdent=%v calls=%d", keyIdent, len(calls))
	}

	// Simulate AST cache eviction; subsequent resolution re-parses with new node
	// pointers but identical token.Pos values.
	f.mu.Lock()
	f.cachedAST = nil
	f.mu.Unlock()

	if res := f.resolveIdentSyntactic(keyIdent); res.kind != unresolved || res.reason != ReasonTypesRequired {
		t.Fatalf("after eviction S{Name: 1} = %+v, want Unresolved/ReasonTypesRequired", res)
	}
	if res := f.resolveCallSyntactic(calls[0]); res.kind != unresolved || res.reason != ReasonShadowedQualifier {
		t.Fatalf("after eviction shadowed os.Exit = %+v, want Unresolved/ReasonShadowedQualifier", res)
	}

	// A synthetic identifier whose Pos is not in f's index must fail closed.
	foreign := &ast.Ident{NamePos: 0, Name: "Name"}
	if res := f.resolveIdentSyntactic(foreign); res.kind != unresolved || res.reason != ReasonTypesRequired {
		t.Fatalf("missing pos ident = %+v, want Unresolved/ReasonTypesRequired", res)
	}
}

func TestSyntacticStarExprCallUnresolved(t *testing.T) {
	t.Parallel()
	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/app/star.go": `package app

type T int

func use(x *T, p *func(int)) {
	_ = (*T)(x)
	(*p)(1)
}
`,
	})
	defer corpus.Close()

	f, ok := corpus.Go().file("internal/app/star.go")
	if !ok {
		t.Fatal("missing internal/app/star.go")
	}
	calls := collectCalls(f)
	if len(calls) != 2 {
		t.Fatalf("got %d calls, want 2", len(calls))
	}
	for i, call := range calls {
		res := f.resolveCallSyntactic(call)
		if res.kind != unresolved || res.reason != ReasonTypesRequired {
			t.Fatalf("call %d: got %+v, want Unresolved/ReasonTypesRequired", i, res)
		}
		if res.pos != call.Lparen {
			t.Fatalf("call %d: Pos = %d, want call.Lparen (%d)", i, res.pos, call.Lparen)
		}
	}
}

func TestFileCoverageReasons(t *testing.T) {
	t.Parallel()
	layout := Layout{
		GoRoots:          []string{"."},
		SourceRoots:      []string{"internal"},
		ExcludeTypeCheck: []string{"test"},
	}
	corpus := syntacticFixture(t, layout, map[string]string{
		"internal/app/main.go":      "package app\n\nfunc Main() {}\n",
		"internal/app/main_test.go": "package app\n\nimport \"testing\"\n\nfunc TestMain(t *testing.T) {}\n",
		"internal/app/other_os.go":  "//go:build windows && darwin\n\npackage app\n\nfunc otherOS() {}\n",
		"tools/gen.go":              "package tools\n\nfunc Gen() {}\n",
		"test/helper.go":            "package test\n\nfunc Helper() {}\n",
	})
	defer corpus.Close()

	g := corpus.Go()
	want := map[string]fileCoverage{
		"internal/app/main.go":      coverageTypedUpFront,
		"internal/app/main_test.go": coverageTypedOnDemand,
		"internal/app/other_os.go":  coverageBuildConstraint,
		"tools/gen.go":              coverageTypedOnDemand,
		"test/helper.go":            coverageExcludedLayout,
	}
	for rel, wantCov := range want {
		f, ok := g.file(rel)
		if !ok {
			t.Fatalf("missing %s", rel)
		}
		if got := corpus.fileCoverage(f); got != wantCov {
			t.Errorf("%s: FileCoverage = %v, want %v", rel, got, wantCov)
		}
		if got := f.coverage(); got != wantCov {
			t.Errorf("%s: f.Coverage() = %v, want %v", rel, got, wantCov)
		}
	}
	if stats := corpus.Stats(); stats.TypeChecks != 0 {
		t.Fatalf("FileCoverage triggered type-check: stats = %+v", stats)
	}
}

func TestGoListFailureAbortsFailClosed(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	files := map[string]string{
		"go.mod":              "module example.com/fixture\n\ngo 1.23.0\n",
		"internal/app/app.go": "package app\n\nimport \"os\"\n\nfunc Run() { os.Exit(0) }\n",
	}
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	brokenLayout := Layout{
		GoRoots:          []string{"."},
		SourceRoots:      []string{"."},
		ExcludeTypeCheck: []string{"test"},
		GoEnv:            []string{"GOFLAGS=-invalid-flag-for-test", "GOWORK=off"},
	}

	t.Run("ImportPath aborts", func(t *testing.T) {
		corpus := Load(root, brokenLayout)
		defer corpus.Close()
		res := Evaluate(corpus, Invariant{
			Name:    "broken-go-list-import",
			Claim:   "Unchecked files must preserve binding identity so shadowed names cannot pass silently.",
			Anchors: []Anchor{Package("internal/app")},
			Check: func(r *Run) {
				f := r.GoFile("internal/app/app.go")
				_, _ = f.importPath("os")
			},
		})
		if res.Err == nil {
			t.Fatalf("expected load error when go list fails, got: %s", res)
		}
	})

	t.Run("FileCoverage aborts", func(t *testing.T) {
		corpus := Load(root, brokenLayout)
		defer corpus.Close()
		res := Evaluate(corpus, Invariant{
			Name:    "broken-go-list-coverage",
			Claim:   "Unchecked files must preserve binding identity so shadowed names cannot pass silently.",
			Anchors: []Anchor{Package("internal/app")},
			Check: func(r *Run) {
				f := r.GoFile("internal/app/app.go")
				_ = r.fileCoverage(f)
			},
		})
		if res.Err == nil {
			t.Fatalf("expected load error when go list fails, got: %s", res)
		}
	})
}

func TestSyntacticAgreesWithTyped(t *testing.T) {
	t.Parallel()
	corpus := syntacticFixture(t, syntacticRootLayout, map[string]string{
		"internal/yaml.v3/yaml.go": "package yaml\n\nfunc Load() {}\n",
		"internal/agree/real.go": `package agree

import (
	"os"
	quit "os"
	"time"
)

type S struct{ Name int }

func Name() {}

func realCalls(t time.Time, x *S, p *func(int)) {
	os.Exit(1)
	quit.Exit(2)
	_ = time.Duration(5)
	_ = S{Name: 1}
	_ = t.Unix()
	_ = (*S)(x)
	(*p)(1)
}
`,
		"internal/agree/shadow.go": `package agree

import "os"

type fakeOS struct{}

func (fakeOS) Exit(int) {}

type Box[T interface{ Exit(int) }] struct{ v T }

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

func (b Box[os]) shadowRecvTypeParam() {
	os.Exit(b.v, 1)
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
		"internal/agree/consts.go": `package agree

const cBase = "hello"
const cJoined = cBase + " world"

func constUsers() {
	_ = "lit"
	_ = ("paren")
	_ = "a" + "b"
	_ = cBase
	_ = cJoined
	var x int
	_ = x
	_ = true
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
	shadowUnresolved := 0
	dotUnresolved := 0

	checkAgree := func(fileRel string, kind string, syn, typed Resolution) {
		t.Helper()
		if syn.pos != typed.pos {
			t.Errorf("%s:%d (%s): syntactic Pos=%d != typed Pos=%d",
				fileRel, g.Line(typed.pos), kind, syn.pos, typed.pos)
		}
		if syn.kind == unresolved {
			return
		}
		// External-package type conversion: syntax cannot distinguish time.Duration(5)
		// from a call and leaves ObjKind unset.
		if kind == "call" && typed.kind == notAReference && typed.notRef == notRefConversion &&
			syn.kind == resolved && syn.objKind == ObjUnknown {
			return
		}
		if syn.kind != typed.kind {
			t.Errorf("%s:%d (%s): syntactic Kind=%v (%v) != typed Kind=%v (%v)",
				fileRel, g.Line(typed.pos), kind, syn.kind, syn, typed.kind, typed)
			return
		}
		if syn.kind == resolved {
			if syn.Object != typed.Object {
				t.Errorf("%s:%d (%s): syntactic Object=%v != typed Object=%v",
					fileRel, g.Line(typed.pos), kind, syn.Object, typed.Object)
			}
			if syn.objKind != ObjUnknown && syn.objKind != typed.objKind {
				t.Errorf("%s:%d (%s): syntactic ObjKind=%v != typed ObjKind=%v",
					fileRel, g.Line(typed.pos), kind, syn.objKind, typed.objKind)
			}
		}
	}

	type refRecord struct {
		obj  Identity
		kind ObjectKind
		use  RefUse
		res  Resolution
	}
	collectRefs := func(f *GoFile, resolveCall func(*ast.CallExpr) Resolution, resolveSel func(*ast.SelectorExpr) Resolution, resolveIdent func(*ast.Ident) Resolution) map[token.Pos]refRecord {
		out := map[token.Pos]refRecord{}
		skip := map[ast.Node]bool{}
		ast.Inspect(f.Syntax(), func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ImportSpec:
				return false
			case *ast.CallExpr:
				res := resolveCall(x)
				fun := unwrapCallFun(x)
				if res.IsResolved() {
					markHandledCallee(skip, fun, res)
					out[res.pos] = refRecord{obj: res.Object, kind: res.objKind, use: RefCall, res: res}
				} else if res.IsUnresolved() {
					markHandledCallee(skip, fun, res)
				} else if res.notRef == notRefBuiltin {
					if id, ok := fun.(*ast.Ident); ok {
						skip[id] = true
					}
				}
			case *ast.SelectorExpr:
				skip[x.Sel] = true
				if skip[x] {
					return true
				}
				res := resolveSel(x)
				if shouldSkipSelectorBase(x, res) {
					skip[ast.Unparen(x.X)] = true
				}
				if res.IsResolved() {
					out[res.pos] = refRecord{obj: res.Object, kind: res.objKind, use: RefValue, res: res}
				}
			case *ast.Ident:
				if skip[x] {
					return true
				}
				res := resolveIdent(x)
				if res.IsResolved() {
					out[res.pos] = refRecord{obj: res.Object, kind: res.objKind, use: RefValue, res: res}
				}
			}
			return true
		})
		return out
	}

	for _, f := range pkg.Files {
		ast.Inspect(f.Syntax(), func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.ImportSpec:
				return false
			case *ast.CallExpr:
				syn := f.resolveCallSyntactic(node)
				typed := pkg.resolveCall(node)
				checkAgree(f.Rel, "call", syn, typed)
				if f.Rel == "internal/agree/shadow.go" {
					if syn.kind != unresolved || syn.reason != ReasonShadowedQualifier {
						t.Errorf("%s:%d: got %+v, want Unresolved/ReasonShadowedQualifier", f.Rel, g.Line(node.Pos()), syn)
					}
					shadowUnresolved++
				}
				if f.Rel == "internal/agree/dot.go" {
					if syn.kind != unresolved || syn.reason != ReasonDotImport {
						t.Errorf("%s:%d: got %+v, want Unresolved/ReasonDotImport", f.Rel, g.Line(node.Pos()), syn)
					}
					dotUnresolved++
				}
			case *ast.SelectorExpr:
				syn := f.resolveSelectorSyntactic(node)
				typed := pkg.resolveSelector(node)
				checkAgree(f.Rel, "selector", syn, typed)
			case *ast.Ident:
				syn := f.resolveIdentSyntactic(node)
				typed := pkg.resolveIdent(node)
				checkAgree(f.Rel, "ident", syn, typed)
			}
			if expr, ok := n.(ast.Expr); ok {
				synVal, synOK, synUnres := f.foldConstString(expr)
				typedVal, typedOK, _ := typedConstString(pkg.Info, expr)
				if !synUnres.IsUnresolved() && (synOK != typedOK || (synOK && synVal != typedVal)) {
					t.Errorf("%s:%d (ConstString): syntactic (%q, %v) != typed (%q, %v)",
						f.Rel, g.Line(expr.Pos()), synVal, synOK, typedVal, typedOK)
				}
			}
			return true
		})

		synRefs := collectRefs(f, f.resolveCallSyntactic, f.resolveSelectorSyntactic, f.resolveIdentSyntactic)
		typedRefs := collectRefs(f, pkg.resolveCall, pkg.resolveSelector, pkg.resolveIdent)
		for pos, sr := range synRefs {
			tr, ok := typedRefs[pos]
			if !ok {
				t.Errorf("%s:%d (RefUse): syntactic %+v has no typed counterpart", f.Rel, g.Line(pos), sr)
				continue
			}
			if sr.obj != tr.obj {
				t.Errorf("%s:%d (RefUse): syntactic obj %v != typed obj %v", f.Rel, g.Line(pos), sr.obj, tr.obj)
			}
			if sr.kind != ObjUnknown && sr.kind != tr.kind {
				t.Errorf("%s:%d (RefUse): syntactic kind %v != typed kind %v", f.Rel, g.Line(pos), sr.kind, tr.kind)
			}
			// Documented conversion case: external-package type conversion looks like a call syntactically.
			if sr.use != tr.use && !(sr.use == RefCall && tr.use == RefValue && tr.kind == ObjType && sr.kind == ObjUnknown) {
				t.Errorf("%s:%d (RefUse): syntactic use %v != typed use %v (%v)", f.Rel, g.Line(pos), sr.use, tr.use, sr.obj)
			}
		}
	}

	if shadowUnresolved != 3 {
		t.Errorf("shadowUnresolved = %d, want 3", shadowUnresolved)
	}
	if dotUnresolved != 1 {
		t.Errorf("dotUnresolved = %d, want 1", dotUnresolved)
	}
}
