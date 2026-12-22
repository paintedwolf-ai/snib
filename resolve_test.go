package snib_test

import (
	"go/ast"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func TestResolveCallAndSelector(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"internal/yaml.v3/y.go": "package yaml\n\nfunc Load() {}\n",
		"internal/a/a.go": `package a

import (
	"io"
	"net"
	"os"
	"example.com/fixture/internal/yaml.v3"
)

type fake struct{}

func (fake) Exit(int) {}

type T struct{}
type A = T
type PA = *T

func (A) M() {}
func (PA) PM() {}

type I interface{ M() }

type holder struct {
	io.Closer
	fn func(int)
}

type Box[V any] struct{ v V }

func (b Box[V]) Get() V { return b.v }

func direct() { os.Exit(1) }

func shadow() {
	os := fake{}
	os.Exit(1)
}

func shadowRenamed() {
	x := fake{}
	x.Exit(1)
}

func versioned() { yaml.Load() }

func fnVal() {
	f := os.Exit
	f(1)
}

func convAndBuiltin(x int) int {
	_ = int64(x)
	return len("abc")
}

func receivers(t T, a A, pa PA, i I, c io.Closer, conn net.Conn, h holder, err error, b Box[int], anon interface{ M() }) {
	t.M()
	a.M()
	pa.PM()
	i.M()
	c.Close()
	conn.Close()
	h.Close()
	_ = err.Error()
	_ = b.Get()
	anon.M()
	h.fn(1)
}

func localInterface(x any) {
	type I interface{ M() }
	if v, ok := x.(I); ok {
		v.M()
	}
}
`,
		"internal/a/dot.go": `package a

import . "os"

func dot() { Exit(1) }
`,
		"internal/cgo/c.go": `package cgo

/*
#include <stdlib.h>
*/
import "C"

func useCgo() {
	v := C.malloc(1)
	v.Unknown()
}
`,
	}

	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()

	prog := corpus.Types()
	pkgA, ok := prog.Packages["example.com/fixture/internal/a"]
	if !ok {
		t.Fatal("internal/a not in typed program")
	}

	findCallsInFunc := func(pkg *snib.TypedPackage, funcName string) []snib.Resolution {
		var out []snib.Resolution
		for _, sf := range pkg.Syntax() {
			for _, decl := range sf.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name.Name != funcName || fn.Body == nil {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						out = append(out, pkg.Callee(call))
					}
					return true
				})
			}
		}
		return out
	}

	t.Run("direct qualified call", func(t *testing.T) {
		got := findCallsInFunc(pkgA, "direct")
		if len(got) != 1 || !got[0].IsResolved() || !got[0].Object.Is("os", "Exit") {
			t.Fatalf("direct = %+v, want resolved os.Exit", got)
		}
	})

	t.Run("shadowed qualifier resolves to fake.Exit regardless of local name", func(t *testing.T) {
		got1 := findCallsInFunc(pkgA, "shadow")
		got2 := findCallsInFunc(pkgA, "shadowRenamed")
		want := snib.Identity{Pkg: "example.com/fixture/internal/a", Recv: "fake", Name: "Exit", Kind: snib.ObjMethod}
		if len(got1) != 1 || !got1[0].IsResolved() || got1[0].Object != want {
			t.Fatalf("shadow = %+v, want %v", got1, want)
		}
		if len(got2) != 1 || !got2[0].IsResolved() || got2[0].Object != want {
			t.Fatalf("shadowRenamed = %+v, want %v", got2, want)
		}
	})

	t.Run("dot import resolves to os.Exit", func(t *testing.T) {
		got := findCallsInFunc(pkgA, "dot")
		if len(got) != 1 || !got[0].IsResolved() || !got[0].Object.Is("os", "Exit") {
			t.Fatalf("dot = %+v, want resolved os.Exit", got)
		}
	})

	t.Run("versioned import path resolves to yaml.v3.Load", func(t *testing.T) {
		got := findCallsInFunc(pkgA, "versioned")
		if len(got) != 1 || !got[0].IsResolved() || !got[0].Object.Is("example.com/fixture/internal/yaml.v3", "Load") {
			t.Fatalf("versioned = %+v, want resolved yaml.v3.Load", got)
		}
	})

	t.Run("function value is dynamic call while selector resolves to os.Exit", func(t *testing.T) {
		got := findCallsInFunc(pkgA, "fnVal")
		if len(got) != 1 || !got[0].IsDynamicCall() {
			t.Fatalf("fnVal call = %+v, want dynamic call", got)
		}
		var selRes []snib.Resolution
		for _, sf := range pkgA.Syntax() {
			for _, decl := range sf.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name.Name != "fnVal" {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok {
						selRes = append(selRes, pkgA.ResolveSelector(sel))
					}
					return true
				})
			}
		}
		if len(selRes) != 1 || !selRes[0].IsResolved() || !selRes[0].Object.Is("os", "Exit") {
			t.Fatalf("fnVal selector = %+v, want resolved os.Exit", selRes)
		}
	})

	t.Run("conversion and builtin are not references", func(t *testing.T) {
		got := findCallsInFunc(pkgA, "convAndBuiltin")
		if len(got) != 2 {
			t.Fatalf("convAndBuiltin len = %d, want 2", len(got))
		}
		if got[0].Kind != snib.NotAReference || got[0].NotRef != snib.NotRefConversion {
			t.Fatalf("got[0] = %+v, want NotRefConversion", got[0])
		}
		if got[1].Kind != snib.NotAReference || got[1].NotRef != snib.NotRefBuiltin {
			t.Fatalf("got[1] = %+v, want NotRefBuiltin", got[1])
		}
	})

	t.Run("receivers: aliases, named/unnamed/local interfaces, export data, error, generics", func(t *testing.T) {
		got := findCallsInFunc(pkgA, "receivers")
		if len(got) != 11 {
			t.Fatalf("receivers len = %d, want 11: %+v", len(got), got)
		}
		pkg := "example.com/fixture/internal/a"
		wantResolved := []struct {
			idx int
			id  snib.Identity
		}{
			{0, snib.Identity{Pkg: pkg, Recv: "T", Name: "M", Kind: snib.ObjMethod}},
			{1, snib.Identity{Pkg: pkg, Recv: "T", Name: "M", Kind: snib.ObjMethod}},
			{2, snib.Identity{Pkg: pkg, Recv: "T", Name: "PM", Kind: snib.ObjMethod}},
			{3, snib.Identity{Pkg: pkg, Recv: "I", Name: "M", Kind: snib.ObjMethod}},
			{4, snib.Identity{Pkg: "io", Recv: "Closer", Name: "Close", Kind: snib.ObjMethod}},
			{5, snib.Identity{Pkg: "io", Recv: "Closer", Name: "Close", Kind: snib.ObjMethod}},
			{6, snib.Identity{Pkg: "io", Recv: "Closer", Name: "Close", Kind: snib.ObjMethod}},
			{7, snib.Identity{Pkg: "", Recv: "error", Name: "Error", Kind: snib.ObjMethod}},
			{8, snib.Identity{Pkg: pkg, Recv: "Box", Name: "Get", Kind: snib.ObjMethod}},
		}
		for _, w := range wantResolved {
			if !got[w.idx].IsResolved() || got[w.idx].Object != w.id {
				t.Errorf("receivers[%d] = %+v, want %v", w.idx, got[w.idx], w.id)
			}
		}
		if !got[9].IsDynamicCall() {
			t.Errorf("unnamed interface call receivers[9] = %+v, want dynamic call", got[9])
		}
		if !got[10].IsDynamicCall() {
			t.Errorf("struct field func call receivers[10] = %+v, want dynamic call", got[10])
		}

		localCalls := findCallsInFunc(pkgA, "localInterface")
		if len(localCalls) != 1 || !localCalls[0].IsDynamicCall() {
			t.Fatalf("local interface call = %+v, want dynamic call", localCalls)
		}
	})

	t.Run("cgo C.name resolves and untypeable cgo expression is unresolved", func(t *testing.T) {
		pkgC, ok := prog.Packages["example.com/fixture/internal/cgo"]
		if !ok {
			t.Fatal("internal/cgo not in typed program")
		}
		got := findCallsInFunc(pkgC, "useCgo")
		if len(got) != 2 {
			t.Fatalf("useCgo len = %d, want 2: %+v", len(got), got)
		}
		if !got[0].IsResolved() || !got[0].Object.Is("C", "malloc") {
			t.Errorf("C.malloc = %+v, want resolved C.malloc", got[0])
		}
		if !got[1].IsUnresolved() || got[1].Reason != snib.ReasonCgoTypeError {
			t.Errorf("v.Unknown() = %+v, want unresolved ReasonCgoTypeError", got[1])
		}
	})
}
