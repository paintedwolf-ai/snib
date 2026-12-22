package snib

import (
	"errors"
	"go/ast"
	"strings"
	"testing"
)

func findFileCallsInFunc(prog *Program, f *GoFile, funcName string) []resolution {
	var out []resolution
	for _, decl := range f.Syntax().Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != funcName || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				out = append(out, prog.resolveCall(f, call))
			}
			return true
		})
	}
	return out
}

func TestOnDemandResolutionShapesAndRoots(t *testing.T) {
	t.Parallel()

	layout := Layout{
		GoRoots:     []string{"."},
		SourceRoots: []string{"internal"},
	}
	files := map[string]string{
		"internal/yaml.v3/y.go": "package yaml\n\nfunc Load() {}\n",
		"internal/a/a.go": `package a

func Target() {}
`,
		"internal/a/a_test.go": `package a
import (
	"os"
	"testing"
	"example.com/fixture/internal/yaml.v3"
)

type fake struct{}

func (fake) Exit(int) {}

var _ = os.Exit

func testHelper() {}

func TestInPkg(t *testing.T) {
	_ = t
	os := fake{}
	os.Exit(1)
	yaml.Load()
	Target()
	testHelper()
}
`,
		"internal/a/dot_test.go": `package a
import (
	. "os"
	"testing"
)

func TestInPkgDot(t *testing.T) {
	_ = t
	Exit(1)
}
`,
		"internal/a/ext_test.go": `package a_test
import (
	"os"
	"testing"
	"example.com/fixture/internal/a"
	"example.com/fixture/internal/yaml.v3"
)

type extFake struct{}

func (extFake) Exit(int) {}

var _ = os.Exit

func TestExternal(t *testing.T) {
	_ = t
	os := extFake{}
	os.Exit(1)
	yaml.Load()
	a.Target()
}
`,
		"internal/a/ext_dot_test.go": `package a_test
import (
	. "os"
	"testing"
)

func TestExternalDot(t *testing.T) {
	_ = t
	Exit(1)
}
`,
		"config/cfg.go": `package config
import (
	"os"
	"example.com/fixture/internal/a"
	"example.com/fixture/internal/yaml.v3"
)

func Init() {
	os.Exit(0)
	yaml.Load()
	a.Target()
}
`,
		"internal/b/b.go": `package b

import "example.com/fixture/internal/a"

func CallTarget() {
	a.Target()
}
`,
	}

	corpus := syntacticFixture(t, layout, files)
	defer corpus.Close()

	prog := corpus.Types()
	g := corpus.Go()

	// Production-only corpus has not triggered any on-demand checking.
	if stats := corpus.Stats(); stats.TypeChecks != 1 || stats.onDemandUnits != 0 || stats.onDemandChecks != 0 {
		t.Fatalf("before on-demand: stats = %+v, want TypeChecks=1 OnDemandUnits=0 OnDemandChecks=0", stats)
	}

	// Non-SourceRoots production package config/cfg.go is not in up-front Packages.
	if _, upFront := prog.Packages["example.com/fixture/config"]; upFront {
		t.Fatal("config should not be loaded up front when SourceRoots is [internal]")
	}

	// 1. In-package test: shadowed os.Exit -> fake.Exit, versioned yaml.v3.Load, a.Target.
	inPkgFile, ok := g.file("internal/a/a_test.go")
	if !ok {
		t.Fatal("missing internal/a/a_test.go")
	}
	inPkgCalls := findFileCallsInFunc(prog, inPkgFile, "TestInPkg")
	if len(inPkgCalls) != 4 {
		t.Fatalf("TestInPkg calls = %d, want 4: %+v", len(inPkgCalls), inPkgCalls)
	}
	wantFake := Identity{Pkg: "example.com/fixture/internal/a", Recv: "fake", Name: "Exit"}
	wantYAML := Identity{Pkg: "example.com/fixture/internal/yaml.v3", Name: "Load"}
	wantTarget := Identity{Pkg: "example.com/fixture/internal/a", Name: "Target"}
	if !inPkgCalls[0].IsResolved() || inPkgCalls[0].Object != wantFake {
		t.Errorf("in-pkg shadowed os.Exit = %+v, want %v", inPkgCalls[0], wantFake)
	}
	if !inPkgCalls[1].IsResolved() || inPkgCalls[1].Object != wantYAML {
		t.Errorf("in-pkg yaml.Load = %+v, want %v", inPkgCalls[1], wantYAML)
	}
	if !inPkgCalls[2].IsResolved() || inPkgCalls[2].Object != wantTarget {
		t.Errorf("in-pkg Target() = %+v, want %v", inPkgCalls[2], wantTarget)
	}

	// 2. Dot-imported Exit(1) in in-package test (same unit; also exercises re-parse after eviction).
	inPkgDotFile, ok := g.file("internal/a/dot_test.go")
	if !ok {
		t.Fatal("missing internal/a/dot_test.go")
	}
	inPkgDotCalls := findFileCallsInFunc(prog, inPkgDotFile, "TestInPkgDot")
	if len(inPkgDotCalls) != 1 || !inPkgDotCalls[0].IsResolved() || !inPkgDotCalls[0].Object.Is("os", "Exit") {
		t.Errorf("in-pkg dot Exit(1) = %+v, want resolved os.Exit", inPkgDotCalls)
	}

	// 3. External _test package: shadowed os.Exit -> extFake.Exit, yaml.v3.Load, a.Target.
	extFile, ok := g.file("internal/a/ext_test.go")
	if !ok {
		t.Fatal("missing internal/a/ext_test.go")
	}
	extCalls := findFileCallsInFunc(prog, extFile, "TestExternal")
	if len(extCalls) != 3 {
		t.Fatalf("TestExternal calls = %d, want 3: %+v", len(extCalls), extCalls)
	}
	wantExtFake := Identity{Pkg: "example.com/fixture/internal/a_test", Recv: "extFake", Name: "Exit"}
	if !extCalls[0].IsResolved() || extCalls[0].Object != wantExtFake {
		t.Errorf("ext shadowed os.Exit = %+v, want %v", extCalls[0], wantExtFake)
	}
	if !extCalls[1].IsResolved() || extCalls[1].Object != wantYAML {
		t.Errorf("ext yaml.Load = %+v, want %v", extCalls[1], wantYAML)
	}
	if !extCalls[2].IsResolved() || extCalls[2].Object != wantTarget {
		t.Errorf("ext a.Target = %+v, want %v", extCalls[2], wantTarget)
	}

	// 4. External _test package dot-imported Exit(1).
	extDotFile, ok := g.file("internal/a/ext_dot_test.go")
	if !ok {
		t.Fatal("missing internal/a/ext_dot_test.go")
	}
	extDotCalls := findFileCallsInFunc(prog, extDotFile, "TestExternalDot")
	if len(extDotCalls) != 1 || !extDotCalls[0].IsResolved() || !extDotCalls[0].Object.Is("os", "Exit") {
		t.Errorf("ext dot Exit(1) = %+v, want resolved os.Exit", extDotCalls)
	}

	// All four test files belong to the same test target unit (2 listed packages: a [a.test] and a_test [a.test]).
	if stats := corpus.Stats(); stats.onDemandUnits != 1 || stats.onDemandChecks != 2 {
		t.Fatalf("after one test unit: stats = %+v, want OnDemandUnits=1 OnDemandChecks=2", stats)
	}

	// 5. Same Identity across production (internal/b), in-package test, and external test.
	prodBFile, ok := g.file("internal/b/b.go")
	if !ok {
		t.Fatal("missing internal/b/b.go")
	}
	prodBCalls := findFileCallsInFunc(prog, prodBFile, "CallTarget")
	if len(prodBCalls) != 1 || !prodBCalls[0].IsResolved() {
		t.Fatalf("prod b.CallTarget = %+v, want resolved", prodBCalls)
	}
	if prodBCalls[0].Object != inPkgCalls[2].Object || inPkgCalls[2].Object != extCalls[2].Object {
		t.Fatalf("identities differ across prod/in-pkg/ext: prod=%v in-pkg=%v ext=%v",
			prodBCalls[0].Object, inPkgCalls[2].Object, extCalls[2].Object)
	}

	// 6. Non-SourceRoots production package config/cfg.go resolves via on-demand typing.
	cfgFile, ok := g.file("config/cfg.go")
	if !ok {
		t.Fatal("missing config/cfg.go")
	}
	cfgCalls := findFileCallsInFunc(prog, cfgFile, "Init")
	if len(cfgCalls) != 3 {
		t.Fatalf("config.Init calls = %d, want 3: %+v", len(cfgCalls), cfgCalls)
	}
	if !cfgCalls[0].IsResolved() || !cfgCalls[0].Object.Is("os", "Exit") {
		t.Errorf("config os.Exit = %+v, want os.Exit", cfgCalls[0])
	}
	if !cfgCalls[1].IsResolved() || cfgCalls[1].Object != wantYAML {
		t.Errorf("config yaml.Load = %+v, want %v", cfgCalls[1], wantYAML)
	}
	if !cfgCalls[2].IsResolved() || cfgCalls[2].Object != wantTarget {
		t.Errorf("config a.Target = %+v, want %v", cfgCalls[2], wantTarget)
	}
	if stats := corpus.Stats(); stats.onDemandUnits != 2 || stats.onDemandChecks != 3 {
		t.Fatalf("after test unit + config unit: stats = %+v, want OnDemandUnits=2 OnDemandChecks=3", stats)
	}
}

func TestOnDemandCountercasesAndEviction(t *testing.T) {
	t.Parallel()

	t.Run("test helper is not visible in production and production identity is unchanged by tests", func(t *testing.T) {
		prodOnly := map[string]string{
			"internal/p/p.go": `package p

func Helper() {}

func Run() {
	Helper()
}
`,
		}
		withTest := map[string]string{
			"internal/p/p.go": prodOnly["internal/p/p.go"],
			"internal/p/p_test.go": `package p

import "testing"

func onlyInTest() {}

func TestP(t *testing.T) {
	_ = t
	onlyInTest()
	Helper()
}
`,
		}

		c1 := syntacticFixture(t, syntacticRootLayout, prodOnly)
		defer c1.Close()
		c2 := syntacticFixture(t, syntacticRootLayout, withTest)
		defer c2.Close()

		p1 := c1.Types()
		p2 := c2.Types()

		// Trigger on-demand check of p_test.go in c2.
		tf, ok := c2.Go().file("internal/p/p_test.go")
		if !ok {
			t.Fatal("missing internal/p/p_test.go")
		}
		testCalls := findFileCallsInFunc(p2, tf, "TestP")
		if len(testCalls) != 2 || !testCalls[0].IsResolved() || !testCalls[0].Object.Is("example.com/fixture/internal/p", "onlyInTest") {
			t.Fatalf("TestP calls = %+v, want onlyInTest resolved", testCalls)
		}

		// Production package scope must not contain onlyInTest.
		prodPkg := p2.Packages["example.com/fixture/internal/p"]
		if prodPkg.Types.Scope().Lookup("onlyInTest") != nil {
			t.Fatal("onlyInTest from _test.go leaked into production package scope")
		}

		// Production resolution yields identical Identity with or without tests.
		f1, _ := c1.Go().file("internal/p/p.go")
		f2, _ := c2.Go().file("internal/p/p.go")
		calls1 := findFileCallsInFunc(p1, f1, "Run")
		calls2 := findFileCallsInFunc(p2, f2, "Run")
		if len(calls1) != 1 || len(calls2) != 1 || calls1[0].Object != calls2[0].Object {
			t.Fatalf("production identity changed with tests: without=%+v with=%+v", calls1, calls2)
		}
	})

	t.Run("re-parsing evicted test file resolves identically for Call, Selector, and Ident", func(t *testing.T) {
		files := map[string]string{
			"internal/ev/ev.go": "package ev\n\nfunc Ping() {}\n",
			"internal/ev/first_test.go": `package ev

import "testing"

func TestFirst(t *testing.T) {
	_ = t
	Ping()
}
`,
			"internal/ev/second_test.go": `package ev
import (
	"os"
	"testing"
)

func TestSecond(t *testing.T) {
	_ = t
	os.Exit(1)
	Ping()
}
`,
		}
		offlineLayout := syntacticRootLayout
		offlineLayout.GoEnv = append(append([]string(nil), syntacticRootLayout.GoEnv...), "GOPROXY=off")
		corpus := syntacticFixture(t, offlineLayout, files)
		defer corpus.Close()

		prog := corpus.Types()
		g := corpus.Go()

		// Resolve first_test.go first; second_test.go is not yet cached, so its AST is
		// parsed during unit checking and evicted immediately after indexing.
		first, _ := g.file("internal/ev/first_test.go")
		second, _ := g.file("internal/ev/second_test.go")
		firstCalls := findFileCallsInFunc(prog, first, "TestFirst")
		if len(firstCalls) != 1 || !firstCalls[0].IsResolved() || !firstCalls[0].Object.Is("example.com/fixture/internal/ev", "Ping") {
			t.Fatalf("TestFirst = %+v, want ev.Ping", firstCalls)
		}

		// Calling second.Syntax() now re-parses from disk using the preserved tokenFile base.
		sf := second.Syntax()
		var gotExitCall, gotExitSel, gotExitIdent, gotPingCall resolution
		ast.Inspect(sf, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				res := prog.resolveCall(second, node)
				if res.IsResolved() && res.Object.Is("os", "Exit") {
					gotExitCall = res
				}
				if res.IsResolved() && res.Object.Is("example.com/fixture/internal/ev", "Ping") {
					gotPingCall = res
				}
			case *ast.SelectorExpr:
				if node.Sel.Name == "Exit" {
					gotExitSel = prog.resolveSelector(second, node)
					gotExitIdent = prog.resolveIdent(second, node.Sel)
				}
			}
			return true
		})
		if !gotExitCall.IsResolved() || !gotExitCall.Object.Is("os", "Exit") {
			t.Errorf("re-parsed ResolveCall(os.Exit) = %+v, want resolved os.Exit", gotExitCall)
		}
		if !gotExitSel.IsResolved() || !gotExitSel.Object.Is("os", "Exit") {
			t.Errorf("re-parsed ResolveSelector(os.Exit) = %+v, want resolved os.Exit", gotExitSel)
		}
		if !gotExitIdent.IsResolved() || !gotExitIdent.Object.Is("os", "Exit") {
			t.Errorf("re-parsed ResolveIdent(Exit) = %+v, want resolved os.Exit", gotExitIdent)
		}
		if !gotPingCall.IsResolved() || !gotPingCall.Object.Is("example.com/fixture/internal/ev", "Ping") {
			t.Errorf("re-parsed ResolveCall(Ping) = %+v, want resolved ev.Ping", gotPingCall)
		}
		if stats := corpus.Stats(); stats.onDemandUnits != 1 || stats.onDemandChecks != 1 {
			t.Fatalf("stats = %+v, want OnDemandUnits=1 OnDemandChecks=1", stats)
		}
	})

	t.Run("excluded and build-constrained files return Unresolved ReasonMissingTypeInfo", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"internal/a/win_only.go": `//go:build ignore

package a

import "os"

func win() { os.Exit(1) }
`,
			"test/ex/ex.go": `package ex

import "os"

func excluded() { os.Exit(1) }
`,
		}
		offlineLayout := syntacticRootLayout
		offlineLayout.GoEnv = append(append([]string(nil), syntacticRootLayout.GoEnv...), "GOPROXY=off")
		corpus := syntacticFixture(t, offlineLayout, files)
		defer corpus.Close()

		prog := corpus.Types()
		g := corpus.Go()

		for _, rel := range []string{"internal/a/win_only.go", "test/ex/ex.go"} {
			f, ok := g.file(rel)
			if !ok {
				t.Fatalf("missing %s", rel)
			}
			var calls []resolution
			ast.Inspect(f.Syntax(), func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					calls = append(calls, prog.resolveCall(f, call))
				}
				return true
			})
			if len(calls) != 1 || !calls[0].isUnresolved() || calls[0].reason != reasonMissingTypeInfo {
				t.Errorf("%s call = %+v, want Unresolved(ReasonMissingTypeInfo)", rel, calls)
			}
		}
	})

	t.Run("type error in _test.go fails closed when asked while production-only check passes", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": `package a

func Good() int { return 1 }
`,
			"internal/a/broken_test.go": `package a

import "testing"

func TestBroken(t *testing.T) {
	_ = t
	var x int = "not an int"
	_ = x
	Good()
}
`,
		}
		offlineLayout := syntacticRootLayout
		offlineLayout.GoEnv = append(append([]string(nil), syntacticRootLayout.GoEnv...), "GOPROXY=off")
		corpus := syntacticFixture(t, offlineLayout, files)
		defer corpus.Close()

		prodRule := Invariant{
			Name:    "prod-only",
			Claim:   "Only references used by a rule may trigger checking so independent packages remain isolated.",
			Anchors: []Anchor{Func("internal/a", "Good")},
			Check: func(r *Run) {
				prog := r.Types()
				f := r.GoFile("internal/a/a.go")
				if _, ok := prog.packageForFile(f); !ok {
					r.Fatalf("expected production file in typed program")
				}
			},
		}
		if res := Evaluate(corpus, prodRule); res.Failed() {
			t.Fatalf("prodRule failed:\n%s", res)
		}
		if stats := corpus.Stats(); stats.TypeChecks != 1 || stats.onDemandUnits != 0 {
			t.Fatalf("after prod-only rule: stats = %+v, want TypeChecks=1 OnDemandUnits=0", stats)
		}

		testRule := Invariant{
			Name:    "asks-broken-test",
			Claim:   "Only references used by a rule may trigger checking so independent packages remain isolated.",
			Anchors: []Anchor{Func("internal/a", "Good")},
			Check: func(r *Run) {
				prog := r.Types()
				f := r.GoFile("internal/a/broken_test.go")
				ast.Inspect(f.Syntax(), func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						_ = prog.resolveCall(f, call)
					}
					return true
				})
			},
		}
		if res := Evaluate(corpus, testRule); res.Err == nil {
			t.Fatalf("testRule succeeded, want load/type error:\n%s", res)
		}
		if stats := corpus.Stats(); stats.onDemandUnits != 1 || stats.onDemandChecks != 1 {
			t.Fatalf("after broken test rule: stats = %+v, want OnDemandUnits=1 OnDemandChecks=1", stats)
		}
	})

	t.Run("test unit importing local package outside SourceRoots resolves cleanly", func(t *testing.T) {
		layout := Layout{
			GoRoots:     []string{"internal", "test"},
			SourceRoots: []string{"internal"},
		}
		files := map[string]string{
			"internal/app/app.go":      "package app\n\nfunc Run() {}\n",
			"test/helper/helper.go":    "package helper\n\nfunc Assert() {}\n",
			"internal/app/app_test.go": "package app_test\n\nimport (\n\t\"testing\"\n\t\"example.com/fixture/test/helper\"\n)\n\nfunc TestApp(t *testing.T) {\n\t_ = t\n\thelper.Assert()\n}\n",
		}
		corpus := syntacticFixture(t, layout, files)
		defer corpus.Close()

		prog := corpus.Types()
		tf, ok := corpus.Go().file("internal/app/app_test.go")
		if !ok {
			t.Fatal("missing internal/app/app_test.go")
		}
		calls := findFileCallsInFunc(prog, tf, "TestApp")
		if len(calls) != 1 || !calls[0].IsResolved() || !calls[0].Object.Is("example.com/fixture/test/helper", "Assert") {
			t.Fatalf("TestApp calls = %+v, want resolved helper.Assert", calls)
		}
	})

	t.Run("shared on-demand package and unit checked once across two rules and two importers", func(t *testing.T) {
		layout := Layout{
			GoRoots:     []string{"."},
			SourceRoots: []string{"internal"},
		}
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc A() {}\n",
			"internal/b/b.go": "package b\n\nfunc B() {}\n",
			"shared/s.go":     "package shared\n\nfunc Helper() {}\n",
			"internal/a/a_test.go": `package a
import (
	"testing"
	"example.com/fixture/shared"
)

func TestA(t *testing.T) {
	_ = t
	shared.Helper()
}
`,
			"internal/b/b_test.go": `package b
import (
	"testing"
	"example.com/fixture/shared"
)

func TestB(t *testing.T) {
	_ = t
	shared.Helper()
}
`,
		}
		corpus := syntacticFixture(t, layout, files)
		defer corpus.Close()

		checkTestFile := func(name, rel string) Invariant {
			return Invariant{
				Name:    name,
				Claim:   "Only references used by a rule may trigger checking so independent packages remain isolated.",
				Anchors: []Anchor{Func("internal/a", "A")},
				Check: func(r *Run) {
					prog := r.Types()
					f := r.GoFile(rel)
					found := 0
					ast.Inspect(f.Syntax(), func(n ast.Node) bool {
						if call, ok := n.(*ast.CallExpr); ok {
							if res := prog.resolveCall(f, call); res.IsResolved() && res.Object.Is("example.com/fixture/shared", "Helper") {
								found++
							}
						}
						return true
					})
					r.Expect(found, "shared.Helper call")
				},
			}
		}

		if res := Evaluate(corpus, checkTestFile("rule-a-1", "internal/a/a_test.go")); res.Failed() {
			t.Fatalf("rule-a-1 failed:\n%s", res)
		}
		if stats := corpus.Stats(); stats.onDemandUnits != 2 || stats.onDemandChecks != 2 {
			t.Fatalf("after first importer: stats = %+v, want OnDemandUnits=2 OnDemandChecks=2", stats)
		}

		if res := Evaluate(corpus, checkTestFile("rule-a-2", "internal/a/a_test.go")); res.Failed() {
			t.Fatalf("rule-a-2 failed:\n%s", res)
		}
		if stats := corpus.Stats(); stats.onDemandUnits != 2 || stats.onDemandChecks != 2 {
			t.Fatalf("after second rule on same file: stats = %+v, want OnDemandUnits=2 OnDemandChecks=2", stats)
		}

		if res := Evaluate(corpus, checkTestFile("rule-b", "internal/b/b_test.go")); res.Failed() {
			t.Fatalf("rule-b failed:\n%s", res)
		}
		if stats := corpus.Stats(); stats.onDemandUnits != 3 || stats.onDemandChecks != 3 {
			t.Fatalf("after second importer: stats = %+v, want OnDemandUnits=3 OnDemandChecks=3", stats)
		}
	})

	t.Run("default test exclusion agrees between FileCoverage and on-demand loader", func(t *testing.T) {
		defaultLayout := Layout{
			GoRoots:     []string{"."},
			SourceRoots: []string{"."},
		}
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"test/ex/ex.go": `package ex

import "os"

func excluded() { os.Exit(1) }
`,
		}
		corpus := syntacticFixture(t, defaultLayout, files)
		defer corpus.Close()

		g := corpus.Go()
		exFile, ok := g.file("test/ex/ex.go")
		if !ok {
			t.Fatal("missing test/ex/ex.go")
		}
		if cov := g.fileCoverage(exFile); cov != coverageExcludedLayout {
			t.Fatalf("FileCoverage(test/ex/ex.go) = %v, want CoverageExcludedLayout", cov)
		}
		prog := corpus.Types()
		var calls []resolution
		ast.Inspect(exFile.Syntax(), func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				calls = append(calls, prog.resolveCall(exFile, call))
			}
			return true
		})
		if len(calls) != 1 || !calls[0].isUnresolved() || calls[0].reason != reasonMissingTypeInfo {
			t.Fatalf("excluded test/ex/ex.go call = %+v, want Unresolved(ReasonMissingTypeInfo)", calls)
		}
		if stats := corpus.Stats(); stats.onDemandUnits != 0 || stats.onDemandChecks != 0 {
			t.Fatalf("excluded package must not be typed on demand: stats = %+v", stats)
		}
	})

	t.Run("on-demand cgo test file exposes TypeErrors via Program.TypeErrors", func(t *testing.T) {
		files := map[string]string{
			"internal/cgotest/c.go": `package cgotest

/*
#include <stdlib.h>
*/
import "C"

func Alloc() {
	_ = C.malloc(1)
}
`,
			"internal/cgotest/c_test.go": `package cgotest

import "testing"

func TestCgoErr(t *testing.T) {
	_ = t
	missing()
}
`,
		}
		offlineLayout := syntacticRootLayout
		offlineLayout.GoEnv = append(append([]string(nil), syntacticRootLayout.GoEnv...), "GOPROXY=off")
		corpus := syntacticFixture(t, offlineLayout, files)
		defer corpus.Close()

		prog := corpus.Types()
		tf, ok := corpus.Go().file("internal/cgotest/c_test.go")
		if !ok {
			t.Fatal("missing internal/cgotest/c_test.go")
		}
		calls := findFileCallsInFunc(prog, tf, "TestCgoErr")
		if len(calls) != 1 || !calls[0].isUnresolved() || calls[0].reason != reasonCgoTypeError {
			t.Fatalf("TestCgoErr calls = %+v, want Unresolved(ReasonCgoTypeError)", calls)
		}
		errs := prog.typeErrors(tf)
		if len(errs) == 0 {
			t.Fatal("expected Program.TypeErrors on cgo test file, got none")
		}
		foundMissing := false
		for _, msg := range errs {
			if strings.Contains(msg, "undefined: missing") {
				foundMissing = true
				break
			}
		}
		if !foundMissing {
			t.Fatalf("Program.TypeErrors = %v, want entry mentioning undefined: missing", errs)
		}
	})

	t.Run("bad external import in one test unit does not block other test units", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"internal/a/a_test.go": `package a
import (
	"os"
	"testing"
)

type fakeOS struct{}

func (fakeOS) Exit(int) {}

func TestShadowed(t *testing.T) {
	_ = t
	os := fakeOS{}
	os.Exit(1)
	_ = os
}

func TestReal(t *testing.T) {
	_ = t
	os.Exit(0)
}
`,
			"internal/b/b.go": "package b\n\nfunc Ok() {}\n",
			"internal/b/b_test.go": `package b
import (
	"testing"

	"example.com/nowhere/gone"
)

func TestBrokenImport(t *testing.T) {
	_ = t
	gone.Run()
}
`,
		}
		offlineLayout := syntacticRootLayout
		offlineLayout.GoEnv = append(append([]string(nil), syntacticRootLayout.GoEnv...), "GOPROXY=off")
		corpus := syntacticFixture(t, offlineLayout, files)
		defer corpus.Close()

		// A rule asking about internal/a/a_test.go must succeed even though
		// internal/b/b_test.go has a missing external import.
		ruleA := Invariant{
			Name:    "check-a",
			Claim:   "Only references used by a rule may trigger checking so independent packages remain isolated.",
			Anchors: []Anchor{Func("internal/a", "Ok")},
			Check: func(r *Run) {
				af := r.GoFile("internal/a/a_test.go")
				prog := r.Types()
				shadowCalls := findFileCallsInFunc(prog, af, "TestShadowed")
				if len(shadowCalls) != 1 || !shadowCalls[0].IsResolved() || shadowCalls[0].Object.Name != "Exit" || shadowCalls[0].Object.Pkg == "os" {
					r.Fatalf("TestShadowed calls = %+v, want resolved fakeOS.Exit", shadowCalls)
				}
				realCalls := findFileCallsInFunc(prog, af, "TestReal")
				if len(realCalls) != 1 || !realCalls[0].IsResolved() || realCalls[0].Object != (Identity{Pkg: "os", Name: "Exit"}) {
					r.Fatalf("TestReal calls = %+v, want resolved os.Exit", realCalls)
				}
			},
		}
		if res := Evaluate(corpus, ruleA); res.Failed() {
			t.Fatalf("ruleA failed despite valid internal/a/a_test.go:\n%s", res)
		}

		// A rule asking about internal/b/b_test.go must fail with an error
		// naming internal/b and the missing import.
		ruleB := Invariant{
			Name:    "check-b",
			Claim:   "Only references used by a rule may trigger checking so independent packages remain isolated.",
			Anchors: []Anchor{Func("internal/b", "Ok")},
			Check: func(r *Run) {
				bf := r.GoFile("internal/b/b_test.go")
				prog := r.Types()
				_ = findFileCallsInFunc(prog, bf, "TestBrokenImport")
			},
		}
		resB := Evaluate(corpus, ruleB)
		if resB.Err == nil {
			t.Fatalf("ruleB succeeded, want load/type-check error for internal/b:\n%s", resB)
		}
		var dep *FixtureImportError
		if !errors.As(resB.Err, &dep) || dep.ImportPath != "example.com/nowhere/gone" {
			t.Fatalf("unexpected dependency error: %v", resB.Err)
		}
		errMsg := resB.Err.Error()
		if !strings.Contains(errMsg, "internal/b") || !strings.Contains(errMsg, "example.com/nowhere/gone") {
			t.Fatalf("ruleB Err = %q, want both internal/b and example.com/nowhere/gone", errMsg)
		}
	})

	t.Run("transitive main-module dependency of SourceRoots is typed up front", func(t *testing.T) {
		layout := Layout{
			GoRoots:     []string{"internal", "config", "extra"},
			SourceRoots: []string{"internal"},
		}
		files := map[string]string{
			"config/cfg.go": "package config\n\nfunc Value() int { return 1 }\n",
			"internal/a/a.go": `package a

import "example.com/fixture/config"

func Run() int { return config.Value() }
`,
			"extra/x.go": "package extra\n\nfunc Unused() int { return 2 }\n",
		}
		corpus := syntacticFixture(t, layout, files)
		defer corpus.Close()

		g := corpus.Go()
		cfgFile, ok := g.file("config/cfg.go")
		if !ok {
			t.Fatal("missing config/cfg.go")
		}
		if cov := g.fileCoverage(cfgFile); cov != coverageTypedUpFront {
			t.Fatalf("FileCoverage(config/cfg.go) = %v, want CoverageTypedUpFront", cov)
		}
		extraFile, ok := g.file("extra/x.go")
		if !ok {
			t.Fatal("missing extra/x.go")
		}
		if cov := g.fileCoverage(extraFile); cov != coverageTypedOnDemand {
			t.Fatalf("FileCoverage(extra/x.go) = %v, want CoverageTypedOnDemand", cov)
		}
		prog := corpus.Types()
		if _, ok := prog.Packages["example.com/fixture/config"]; !ok {
			t.Fatal("config imported by SourceRoots should be in up-front Program.Packages")
		}
		if _, ok := prog.Packages["example.com/fixture/extra"]; ok {
			t.Fatal("unimported extra outside SourceRoots should not be in up-front Program.Packages")
		}
	})

	t.Run("test importing excluded main-module helper shares source-typed production types", func(t *testing.T) {
		defaultLayout := Layout{
			SourceRoots: []string{"."},
			GoEnv:       []string{"GOPROXY=off"},
		}
		files := map[string]string{
			"internal/b/b.go": "package b\n\ntype T struct{}\n\nfunc Use(T) {}\n",
			"test/helper/h.go": `package helper

import "example.com/fixture/internal/b"

func Mk() b.T { return b.T{} }
`,
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"internal/a/a_test.go": `package a
import (
	"testing"

	"example.com/fixture/internal/b"
	"example.com/fixture/test/helper"
)

func TestUseHelper(t *testing.T) {
	_ = t
	b.Use(helper.Mk())
}
`,
			"internal/c/c.go": "package c\n\nfunc Ok() {}\n",
			"internal/c/c_test.go": `package c
import (
	"testing"

	"example.com/fixture/internal/b"
	"example.com/fixture/test/helper"
)

func TestUseHelperToo(t *testing.T) {
	_ = t
	b.Use(helper.Mk())
}
`,
		}
		corpus := syntacticFixture(t, defaultLayout, files)
		defer corpus.Close()

		g := corpus.Go()
		hFile, ok := g.file("test/helper/h.go")
		if !ok {
			t.Fatal("missing test/helper/h.go")
		}
		if cov := g.fileCoverage(hFile); cov != coverageExcludedLayout {
			t.Fatalf("FileCoverage(test/helper/h.go) = %v, want CoverageExcludedLayout", cov)
		}

		prog := corpus.Types()
		af, ok := g.file("internal/a/a_test.go")
		if !ok {
			t.Fatal("missing internal/a/a_test.go")
		}
		aCalls := findFileCallsInFunc(prog, af, "TestUseHelper")
		if len(aCalls) != 2 ||
			!aCalls[0].IsResolved() || aCalls[0].Object != (Identity{Pkg: "example.com/fixture/internal/b", Name: "Use"}) ||
			!aCalls[1].IsResolved() || aCalls[1].Object != (Identity{Pkg: "example.com/fixture/test/helper", Name: "Mk"}) {
			t.Fatalf("a_test.go calls = %+v, want [b.Use, helper.Mk]", aCalls)
		}
		// 2 checks: a [test] + test/helper (dependency only).
		if stats := corpus.Stats(); stats.onDemandChecks != 2 {
			t.Fatalf("after first importer: stats = %+v, want OnDemandChecks=2", stats)
		}

		cf, ok := g.file("internal/c/c_test.go")
		if !ok {
			t.Fatal("missing internal/c/c_test.go")
		}
		cCalls := findFileCallsInFunc(prog, cf, "TestUseHelperToo")
		if len(cCalls) != 2 ||
			!cCalls[0].IsResolved() || cCalls[0].Object != (Identity{Pkg: "example.com/fixture/internal/b", Name: "Use"}) ||
			!cCalls[1].IsResolved() || cCalls[1].Object != (Identity{Pkg: "example.com/fixture/test/helper", Name: "Mk"}) {
			t.Fatalf("c_test.go calls = %+v, want [b.Use, helper.Mk]", cCalls)
		}
		// 3 checks total: test/helper was typed once and reused by c [test].
		if stats := corpus.Stats(); stats.onDemandChecks != 3 {
			t.Fatalf("after second importer: stats = %+v, want OnDemandChecks=3", stats)
		}

		// Excluded helper file itself still gets no index and remains unresolved.
		hCalls := findFileCallsInFunc(prog, hFile, "Mk")
		if len(hCalls) != 0 {
			t.Fatalf("expected 0 calls in Mk, got %+v", hCalls)
		}
		var hSels []resolution
		ast.Inspect(hFile.Syntax(), func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				hSels = append(hSels, prog.resolveSelector(hFile, sel))
			}
			return true
		})
		if len(hSels) == 0 || !hSels[0].isUnresolved() || hSels[0].reason != reasonMissingTypeInfo {
			t.Fatalf("excluded h.go selector = %+v, want Unresolved(ReasonMissingTypeInfo)", hSels)
		}
	})

	t.Run("external test with in-package test and rebuilt excluded helper resolves", func(t *testing.T) {
		defaultLayout := Layout{
			SourceRoots: []string{"."},
			GoEnv:       []string{"GOPROXY=off"},
		}
		files := map[string]string{
			"internal/b/b.go": "package b\n\ntype T struct{}\n\nfunc Use(T) {}\n",
			"internal/b/in_test.go": `package b

import "testing"

func TestInPkg(t *testing.T) { _ = t }
`,
			"internal/b/x_test.go": `package b_test
import (
	"testing"

	"example.com/fixture/internal/b"
	"example.com/fixture/test/helper"
)

func TestExternalUsesRebuiltHelper(t *testing.T) {
	_ = t
	b.Use(helper.Mk())
}
`,
			"test/helper/h.go": `package helper

import "example.com/fixture/internal/b"

func Mk() b.T { return b.T{} }
`,
		}
		corpus := syntacticFixture(t, defaultLayout, files)
		defer corpus.Close()

		g := corpus.Go()
		hFile, ok := g.file("test/helper/h.go")
		if !ok {
			t.Fatal("missing test/helper/h.go")
		}
		if cov := g.fileCoverage(hFile); cov != coverageExcludedLayout {
			t.Fatalf("FileCoverage(test/helper/h.go) = %v, want CoverageExcludedLayout", cov)
		}

		prog := corpus.Types()
		xf, ok := g.file("internal/b/x_test.go")
		if !ok {
			t.Fatal("missing internal/b/x_test.go")
		}
		calls := findFileCallsInFunc(prog, xf, "TestExternalUsesRebuiltHelper")
		if len(calls) != 2 ||
			!calls[0].IsResolved() || calls[0].Object != (Identity{Pkg: "example.com/fixture/internal/b", Name: "Use"}) ||
			!calls[1].IsResolved() || calls[1].Object != (Identity{Pkg: "example.com/fixture/test/helper", Name: "Mk"}) {
			t.Fatalf("x_test.go calls = %+v, want [b.Use, helper.Mk]", calls)
		}

		// Excluded helper file still has no index and remains unresolved.
		var hSels []resolution
		ast.Inspect(hFile.Syntax(), func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				hSels = append(hSels, prog.resolveSelector(hFile, sel))
			}
			return true
		})
		if len(hSels) == 0 || !hSels[0].isUnresolved() || hSels[0].reason != reasonMissingTypeInfo {
			t.Fatalf("excluded h.go selector = %+v, want Unresolved(ReasonMissingTypeInfo)", hSels)
		}
	})

	t.Run("main-module import outside GoRoots fails only importing unit", func(t *testing.T) {
		internalOnly := Layout{
			GoRoots:     []string{"internal"},
			SourceRoots: []string{"internal"},
			GoEnv:       []string{"GOPROXY=off"},
		}
		files := map[string]string{
			"tools/x/x.go":    "package x\n\nfunc Run() {}\n",
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"internal/a/a_test.go": `package a
import (
	"testing"

	"example.com/fixture/tools/x"
)

func TestCallsOutsideRoot(t *testing.T) {
	_ = t
	x.Run()
}
`,
			"internal/b/b.go": "package b\n\nfunc Ok() {}\n",
			"internal/b/b_test.go": `package b
import (
	"os"
	"testing"
)

func TestCallsOS(t *testing.T) {
	_ = t
	os.Exit(0)
}
`,
		}
		corpus := syntacticFixture(t, internalOnly, files)
		defer corpus.Close()

		ruleB := Invariant{
			Name:    "check-b",
			Claim:   "Only references used by a rule may trigger checking so independent packages remain isolated.",
			Anchors: []Anchor{Func("internal/b", "Ok")},
			Check: func(r *Run) {
				bf := r.GoFile("internal/b/b_test.go")
				calls := findFileCallsInFunc(r.Types(), bf, "TestCallsOS")
				if len(calls) != 1 || !calls[0].IsResolved() || calls[0].Object != (Identity{Pkg: "os", Name: "Exit"}) {
					r.Fatalf("b_test.go calls = %+v, want [os.Exit]", calls)
				}
			},
		}
		if resB := Evaluate(corpus, ruleB); resB.Failed() {
			t.Fatalf("ruleB failed despite unrelated outside-GoRoots import in a_test.go:\n%s", resB)
		}

		ruleA := Invariant{
			Name:    "check-a",
			Claim:   "Only references used by a rule may trigger checking so independent packages remain isolated.",
			Anchors: []Anchor{Func("internal/a", "Ok")},
			Check: func(r *Run) {
				af := r.GoFile("internal/a/a_test.go")
				_ = findFileCallsInFunc(r.Types(), af, "TestCallsOutsideRoot")
			},
		}
		resA := Evaluate(corpus, ruleA)
		if resA.Err == nil {
			t.Fatalf("ruleA succeeded, want error for outside-GoRoots main-module import:\n%s", resA)
		}
		errMsg := resA.Err.Error()
		if !strings.Contains(errMsg, "example.com/fixture/tools/x") || !strings.Contains(errMsg, "GoRoots") {
			t.Fatalf("ruleA Err = %q, want package path and GoRoots guidance", errMsg)
		}
	})

	t.Run("testdata helper is source-typed as dependency only in direct and rebuilt test units", func(t *testing.T) {
		layout := Layout{
			GoRoots:     []string{"internal"},
			SourceRoots: []string{"internal"},
			GoEnv:       []string{"GOPROXY=off"},
		}
		files := map[string]string{
			"internal/b/b.go": "package b\n\ntype T struct{}\n\nfunc Use(T) {}\n",
			"internal/b/in_test.go": `package b

import "testing"

func TestInPkg(t *testing.T) { _ = t }
`,
			"internal/b/x_test.go": `package b_test

import (
	"testing"

	"example.com/fixture/internal/a/testdata/h"
	"example.com/fixture/internal/b"
)

func TestRebuiltTestdataHelper(t *testing.T) {
	_ = t
	b.Use(h.Mk())
}
`,
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"internal/a/testdata/h/h.go": `package h

import "example.com/fixture/internal/b"

func Mk() b.T { return b.T{} }
`,
			"internal/a/a_test.go": `package a

import (
	"testing"

	"example.com/fixture/internal/a/testdata/h"
	"example.com/fixture/internal/b"
)

func TestDirectTestdataHelper(t *testing.T) {
	_ = t
	b.Use(h.Mk())
}
`,
		}
		corpus := syntacticFixture(t, layout, files)
		defer corpus.Close()

		g := corpus.Go()
		for _, f := range g.Files() {
			if strings.Contains(f.Rel, "testdata") {
				t.Fatalf("testdata file %q must not appear in Files()", f.Rel)
			}
		}

		prog := corpus.Types()
		af, ok := g.file("internal/a/a_test.go")
		if !ok {
			t.Fatal("missing internal/a/a_test.go")
		}
		aCalls := findFileCallsInFunc(prog, af, "TestDirectTestdataHelper")
		if len(aCalls) != 2 ||
			!aCalls[0].IsResolved() || aCalls[0].Object != (Identity{Pkg: "example.com/fixture/internal/b", Name: "Use"}) ||
			!aCalls[1].IsResolved() || aCalls[1].Object != (Identity{Pkg: "example.com/fixture/internal/a/testdata/h", Name: "Mk"}) {
			t.Fatalf("a_test.go calls = %+v, want [b.Use, h.Mk]", aCalls)
		}

		xf, ok := g.file("internal/b/x_test.go")
		if !ok {
			t.Fatal("missing internal/b/x_test.go")
		}
		xCalls := findFileCallsInFunc(prog, xf, "TestRebuiltTestdataHelper")
		if len(xCalls) != 2 ||
			!xCalls[0].IsResolved() || xCalls[0].Object != (Identity{Pkg: "example.com/fixture/internal/b", Name: "Use"}) ||
			!xCalls[1].IsResolved() || xCalls[1].Object != (Identity{Pkg: "example.com/fixture/internal/a/testdata/h", Name: "Mk"}) {
			t.Fatalf("x_test.go calls = %+v, want [b.Use, h.Mk]", xCalls)
		}
	})
}
