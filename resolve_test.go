package snib_test

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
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

	findCallsInFunc := func(pkg *snib.TypedPackage, dir, funcName string) ([]snib.Resolution, snib.Result) {
		var out []snib.Resolution
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "find-calls-" + funcName,
			Claim:   "Each selected reference must resolve so rules identify the declaration in use.",
			Anchors: []snib.Anchor{snib.Package(dir)},
			Check: func(r *snib.Run) {
				for i, sf := range pkg.Syntax() {
					f := pkg.Files[i]
					for _, decl := range sf.Decls {
						fn, ok := decl.(*ast.FuncDecl)
						if !ok || fn.Name.Name != funcName || fn.Body == nil {
							continue
						}
						ast.Inspect(fn.Body, func(n ast.Node) bool {
							if call, ok := n.(*ast.CallExpr); ok {
								out = append(out, r.ResolveCall(f, call))
							}
							return true
						})
					}
				}
			},
		})
		return out, res
	}

	t.Run("direct qualified call", func(t *testing.T) {
		got, res := findCallsInFunc(pkgA, "internal/a", "direct")
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(got) != 1 || !got[0].IsResolved() || !got[0].Object.Is("os", "Exit") {
			t.Fatalf("direct = %+v, want resolved os.Exit", got)
		}
	})

	t.Run("shadowed qualifier resolves to fake.Exit regardless of local name", func(t *testing.T) {
		got1, res1 := findCallsInFunc(pkgA, "internal/a", "shadow")
		got2, res2 := findCallsInFunc(pkgA, "internal/a", "shadowRenamed")
		snibtest.Expect(t, res1, snibtest.Passes, 0)
		snibtest.Expect(t, res2, snibtest.Passes, 0)
		want := snib.Identity{Pkg: "example.com/fixture/internal/a", Recv: "fake", Name: "Exit"}
		if len(got1) != 1 || !got1[0].IsResolved() || got1[0].Object != want {
			t.Fatalf("shadow = %+v, want %v", got1, want)
		}
		if len(got2) != 1 || !got2[0].IsResolved() || got2[0].Object != want {
			t.Fatalf("shadowRenamed = %+v, want %v", got2, want)
		}
	})

	t.Run("dot import resolves to os.Exit", func(t *testing.T) {
		got, res := findCallsInFunc(pkgA, "internal/a", "dot")
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(got) != 1 || !got[0].IsResolved() || !got[0].Object.Is("os", "Exit") {
			t.Fatalf("dot = %+v, want resolved os.Exit", got)
		}
	})

	t.Run("versioned import path resolves to yaml.v3.Load", func(t *testing.T) {
		got, res := findCallsInFunc(pkgA, "internal/a", "versioned")
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(got) != 1 || !got[0].IsResolved() || !got[0].Object.Is("example.com/fixture/internal/yaml.v3", "Load") {
			t.Fatalf("versioned = %+v, want resolved yaml.v3.Load", got)
		}
	})

	t.Run("function value is dynamic call while selector resolves to os.Exit", func(t *testing.T) {
		got, res := findCallsInFunc(pkgA, "internal/a", "fnVal")
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(got) != 1 || !got[0].IsDynamicCall() {
			t.Fatalf("fnVal call = %+v, want dynamic call", got)
		}
		var selRes []snib.Resolution
		evalRes := snib.Evaluate(corpus, snib.Invariant{
			Name:    "fnval-selector",
			Claim:   "Each selected reference must resolve so rules identify the declaration in use.",
			Anchors: []snib.Anchor{snib.Package("internal/a")},
			Check: func(r *snib.Run) {
				for i, sf := range pkgA.Syntax() {
					f := pkgA.Files[i]
					for _, decl := range sf.Decls {
						fn, ok := decl.(*ast.FuncDecl)
						if !ok || fn.Name.Name != "fnVal" {
							continue
						}
						ast.Inspect(fn.Body, func(n ast.Node) bool {
							if sel, ok := n.(*ast.SelectorExpr); ok {
								selRes = append(selRes, r.ResolveSelector(f, sel))
							}
							return true
						})
					}
				}
			},
		})
		snibtest.Expect(t, evalRes, snibtest.Passes, 0)
		if len(selRes) != 1 || !selRes[0].IsResolved() || !selRes[0].Object.Is("os", "Exit") {
			t.Fatalf("fnVal selector = %+v, want resolved os.Exit", selRes)
		}
	})

	t.Run("conversion and builtin are not references", func(t *testing.T) {
		got, res := findCallsInFunc(pkgA, "internal/a", "convAndBuiltin")
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(got) != 2 {
			t.Fatalf("convAndBuiltin len = %d, want 2", len(got))
		}
		if !got[0].IsNotReference() || got[0].NotRefForTest() != snib.NotRefConversionForTest {
			t.Fatalf("got[0] = %+v, want NotRefConversion", got[0])
		}
		if name, ok := got[1].Builtin(); !got[1].IsNotReference() || !ok || name != "len" {
			t.Fatalf("got[1] = %+v, want NotRefBuiltin", got[1])
		}
	})

	t.Run("receivers: aliases, named/unnamed/local interfaces, export data, error, generics", func(t *testing.T) {
		got, res := findCallsInFunc(pkgA, "internal/a", "receivers")
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(got) != 11 {
			t.Fatalf("receivers len = %d, want 11: %+v", len(got), got)
		}
		pkg := "example.com/fixture/internal/a"
		wantResolved := []struct {
			idx int
			id  snib.Identity
		}{
			{0, snib.Identity{Pkg: pkg, Recv: "T", Name: "M"}},
			{1, snib.Identity{Pkg: pkg, Recv: "T", Name: "M"}},
			{2, snib.Identity{Pkg: pkg, Recv: "T", Name: "PM"}},
			{3, snib.Identity{Pkg: pkg, Recv: "I", Name: "M"}},
			{4, snib.Identity{Pkg: "io", Recv: "Closer", Name: "Close"}},
			{5, snib.Identity{Pkg: "net", Recv: "Conn", Name: "Close"}},
			{6, snib.Identity{Pkg: "io", Recv: "Closer", Name: "Close"}},
			{7, snib.Identity{Pkg: "", Recv: "error", Name: "Error"}},
			{8, snib.Identity{Pkg: pkg, Recv: "Box", Name: "Get"}},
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

		localCalls, localRes := findCallsInFunc(pkgA, "internal/a", "localInterface")
		snibtest.Expect(t, localRes, snibtest.Passes, 0)
		if len(localCalls) != 1 || !localCalls[0].IsDynamicCall() {
			t.Fatalf("local interface call = %+v, want dynamic call", localCalls)
		}
	})

	t.Run("cgo C.name resolves and untypeable cgo expression is unresolved", func(t *testing.T) {
		pkgC, ok := prog.Packages["example.com/fixture/internal/cgo"]
		if !ok {
			t.Fatal("internal/cgo not in typed program")
		}
		got, res := findCallsInFunc(pkgC, "internal/cgo", "useCgo")
		snibtest.Expect(t, res, snibtest.Unresolved, 1)
		if len(got) != 2 {
			t.Fatalf("useCgo len = %d, want 2: %+v", len(got), got)
		}
		if !got[0].IsResolved() || !got[0].Object.Is("C", "malloc") {
			t.Errorf("C.malloc = %+v, want resolved C.malloc", got[0])
		}
		if !got[1].IsUnresolved() || got[1].ReasonForTest() != snib.ReasonCgoTypeError {
			t.Errorf("v.Unknown() = %+v, want unresolved ReasonCgoTypeError", got[1])
		}
	})
}

func TestResolveEdgeCases(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"internal/chain/chain.go": `package chain

import "os"

type B struct {
	f int
}

func (b B) X() B { return b }
func (b B) Y() B { return b }

func chained(b B) {
	b.X().Y()
	_ = b.f
}

func plain(b B) {
	b.X()
}

func declForms(v any) {
	_ = v
	switch w := v.(type) {
	case int:
		_ = w
	}
	os.Exit(0)
}
`,
		"internal/cgoclean/c.go": `package cgoclean

/*
#include <stdlib.h>
*/
import "C"

func okCgo() {
	_ = C.malloc(1)
}
`,
		"internal/cgoerr/c.go": `package cgoerr

/*
#include <stdlib.h>
*/
import "C"

func badCgo() {
	var n int = "not an int"
	_ = n
	missing()
	v := C.malloc(1)
	v.G()
}
`,
		"internal/embed/embed.go": `package embed

import "io"

type Base struct{}

type H struct {
	Base
	io.Closer
	named Base
}
`,
	}

	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()
	prog := corpus.Types()

	t.Run("chained calls have distinct positions while plain call has one", func(t *testing.T) {
		pkg := prog.Packages["example.com/fixture/internal/chain"]
		var chainCalls, plainCalls []snib.Resolution
		var fieldRes snib.Resolution
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "chain-edge",
			Claim:   "Each selected reference must resolve so rules identify the declaration in use.",
			Anchors: []snib.Anchor{snib.Package("internal/chain")},
			Check: func(r *snib.Run) {
				for i, sf := range pkg.Syntax() {
					f := pkg.Files[i]
					for _, decl := range sf.Decls {
						fn, ok := decl.(*ast.FuncDecl)
						if !ok || fn.Body == nil {
							continue
						}
						ast.Inspect(fn.Body, func(n ast.Node) bool {
							if call, ok := n.(*ast.CallExpr); ok {
								res := r.ResolveCall(f, call)
								if fn.Name.Name == "chained" {
									chainCalls = append(chainCalls, res)
								} else if fn.Name.Name == "plain" {
									plainCalls = append(plainCalls, res)
								}
							}
							if fn.Name.Name == "chained" {
								if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "f" {
									fieldRes = r.ResolveIdent(f, sel.Sel)
								}
							}
							return true
						})
					}
				}
			},
		})
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(chainCalls) != 2 {
			t.Fatalf("chained calls = %d, want 2", len(chainCalls))
		}
		if chainCalls[0].PosForTest() == chainCalls[1].PosForTest() {
			t.Fatalf("chained calls share position %v", chainCalls[0].PosForTest())
		}
		if len(plainCalls) != 1 || !plainCalls[0].IsResolved() {
			t.Fatalf("plain calls = %+v, want 1 resolved", plainCalls)
		}
		if !fieldRes.IsNotReference() || fieldRes.NotRefForTest() != snib.NotRefOtherForTest {
			t.Fatalf("field ident = %+v, want NotRefOther", fieldRes)
		}
	})

	t.Run("package name, type-switch var, and blank ident are not unresolved while real use resolves", func(t *testing.T) {
		pkg := prog.Packages["example.com/fixture/internal/chain"]
		sf := pkg.Syntax()[0]
		f := pkg.Files[0]
		var sawExit bool
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "decl-forms",
			Claim:   "Each selected reference must resolve so rules identify the declaration in use.",
			Anchors: []snib.Anchor{snib.Package("internal/chain")},
			Check: func(r *snib.Run) {
				if res := r.ResolveIdent(f, sf.Name); !res.IsNotReference() {
					t.Fatalf("package name = %+v, want NotAReference", res)
				}
				for _, decl := range sf.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok || fn.Name.Name != "declForms" {
						continue
					}
					ast.Inspect(fn.Body, func(n ast.Node) bool {
						id, ok := n.(*ast.Ident)
						if !ok {
							return true
						}
						res := r.ResolveIdent(f, id)
						if res.IsUnresolved() {
							t.Errorf("ident %q at %v unexpectedly unresolved: %s", id.Name, corpus.Go().Position(id.Pos()), res)
						}
						if id.Name == "Exit" && res.IsResolved() && res.Object.Is("os", "Exit") {
							sawExit = true
						}
						return true
					})
				}
			},
		})
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if !sawExit {
			t.Fatal("expected os.Exit use beside declaration forms to resolve")
		}
	})

	t.Run("C.malloc yields equal Identity from Call, Selector, and Ident; clean cgo has no type errors", func(t *testing.T) {
		pkg := prog.Packages["example.com/fixture/internal/cgoclean"]
		if errs := pkg.TypeErrorsForTest(); len(errs) != 0 {
			t.Fatalf("clean cgo package reported TypeErrors: %v", errs)
		}
		var callRes, selRes, idRes snib.Resolution
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "cgo-clean",
			Claim:   "Each selected reference must resolve so rules identify the declaration in use.",
			Anchors: []snib.Anchor{snib.Package("internal/cgoclean")},
			Check: func(r *snib.Run) {
				for i, sf := range pkg.Syntax() {
					f := pkg.Files[i]
					ast.Inspect(sf, func(n ast.Node) bool {
						if call, ok := n.(*ast.CallExpr); ok {
							callRes = r.ResolveCall(f, call)
						}
						if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "malloc" {
							selRes = r.ResolveSelector(f, sel)
							idRes = r.ResolveIdent(f, sel.Sel)
						}
						return true
					})
				}
			},
		})
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if !callRes.IsResolved() || !selRes.IsResolved() || !idRes.IsResolved() {
			t.Fatalf("expected all three resolved: call=%+v sel=%+v id=%+v", callRes, selRes, idRes)
		}
		if callRes.Object != selRes.Object || selRes.Object != idRes.Object {
			t.Fatalf("C.malloc identities differ: call=%+v sel=%+v id=%+v", callRes.Object, selRes.Object, idRes.Object)
		}
	})

	t.Run("type error in cgo package is visible via TypeErrors and only cited when in span", func(t *testing.T) {
		pkg := prog.Packages["example.com/fixture/internal/cgoerr"]
		if errs := pkg.TypeErrorsForTest(); len(errs) == 0 {
			t.Fatal("expected TypeErrors on cgo package with type errors, got none")
		}
		var missingRes, gRes snib.Resolution
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "cgo-err",
			Claim:   "Each selected reference must resolve so rules identify the declaration in use.",
			Anchors: []snib.Anchor{snib.Package("internal/cgoerr")},
			Check: func(r *snib.Run) {
				for i, sf := range pkg.Syntax() {
					f := pkg.Files[i]
					ast.Inspect(sf, func(n ast.Node) bool {
						call, ok := n.(*ast.CallExpr)
						if !ok {
							return true
						}
						switch fn := call.Fun.(type) {
						case *ast.Ident:
							if fn.Name == "missing" {
								missingRes = r.ResolveCall(f, call)
							}
						case *ast.SelectorExpr:
							if fn.Sel.Name == "G" {
								gRes = r.ResolveCall(f, call)
							}
						}
						return true
					})
				}
			},
		})
		snibtest.Expect(t, res, snibtest.Unresolved, 2)
		if !missingRes.IsUnresolved() || missingRes.ReasonForTest() != snib.ReasonCgoTypeError || !strings.Contains(missingRes.DetailForTest(), "undefined: missing") {
			t.Fatalf("missing() = %+v, want unresolved ReasonCgoTypeError citing undefined: missing", missingRes)
		}
		if !gRes.IsUnresolved() || gRes.ReasonForTest() != snib.ReasonCgoTypeError {
			t.Fatalf("v.G() = %+v, want unresolved ReasonCgoTypeError", gRes)
		}
		if strings.Contains(gRes.DetailForTest(), "not an int") || !strings.Contains(gRes.DetailForTest(), "type errors in cgo package") {
			t.Fatalf("v.G() Detail = %q, must not cite unrelated assignment error and must give the package error count", gRes.DetailForTest())
		}
	})

	t.Run("embedded fields resolve to their types while named field type also resolves", func(t *testing.T) {
		pkg := prog.Packages["example.com/fixture/internal/embed"]
		var got []snib.Identity
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "embed-fields",
			Claim:   "Each selected reference must resolve so rules identify the declaration in use.",
			Anchors: []snib.Anchor{snib.Package("internal/embed")},
			Check: func(r *snib.Run) {
				for i, sf := range pkg.Syntax() {
					f := pkg.Files[i]
					for _, decl := range sf.Decls {
						gd, ok := decl.(*ast.GenDecl)
						if !ok {
							continue
						}
						for _, spec := range gd.Specs {
							ts, ok := spec.(*ast.TypeSpec)
							if !ok || ts.Name.Name != "H" {
								continue
							}
							st := ts.Type.(*ast.StructType)
							for _, field := range st.Fields.List {
								ast.Inspect(field.Type, func(n ast.Node) bool {
									if id, ok := n.(*ast.Ident); ok {
										if res := r.ResolveIdent(f, id); res.IsResolved() {
											got = append(got, res.Object)
										}
									}
									return true
								})
							}
						}
					}
				}
			},
		})
		snibtest.Expect(t, res, snibtest.Passes, 0)
		want := []snib.Identity{
			{Pkg: "example.com/fixture/internal/embed", Name: "Base"},
			{Pkg: "io", Name: "Closer"},
			{Pkg: "example.com/fixture/internal/embed", Name: "Base"},
		}
		if len(got) != len(want) {
			t.Fatalf("embedded/named field types = %+v, want %+v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("field[%d] = %+v, want %+v", i, got[i], want[i])
			}
		}
	})
}

func TestIdentityOfSpecialDeclsAndTypedNil(t *testing.T) {
	t.Parallel()

	t.Run("typed nil pointers return false without panicking", func(t *testing.T) {
		for _, obj := range []types.Object{
			nil,
			(*types.Func)(nil),
			(*types.Var)(nil),
			(*types.Const)(nil),
			(*types.TypeName)(nil),
		} {
			if id, kind, ok := snib.IdentityOf(obj); ok || kind != snib.ObjUnknown || id != (snib.Identity{}) {
				t.Errorf("IdentityOf(%T(nil)) = (%+v, %v, %v), want zero/false", obj, id, kind, ok)
			}
		}
	})

	t.Run("init functions and blank declarations have no identity while normal func does", func(t *testing.T) {
		files := map[string]string{
			"internal/special/s.go": `package special

type T struct{}

func init() {}
func init() {}
func (T) _() {}
func _() {}
func Normal() {}
`,
		}
		corpus := snibtest.Fixture(t, rootLayout, "", files)
		defer corpus.Close()

		prog := corpus.Types()
		pkg := prog.Packages["example.com/fixture/internal/special"]
		if pkg == nil {
			t.Fatal("internal/special not in typed program")
		}
		var initCount, blankMethodCount, blankFuncCount, normalCount int
		for _, sf := range pkg.Syntax() {
			for _, decl := range sf.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				obj := pkg.Info.Defs[fn.Name]
				if obj == nil {
					t.Fatalf("missing Defs entry for %s", fn.Name.Name)
				}
				id, kind, hasID := snib.IdentityOf(obj)
				switch {
				case fn.Name.Name == "init" && fn.Recv == nil:
					initCount++
					if hasID || kind != snib.ObjUnknown || id != (snib.Identity{}) {
						t.Errorf("init() IdentityOf = (%+v, %v, %v), want no identity", id, kind, hasID)
					}
				case fn.Name.Name == "_" && fn.Recv != nil:
					blankMethodCount++
					if hasID || kind != snib.ObjUnknown || id != (snib.Identity{}) {
						t.Errorf("(T)._() IdentityOf = (%+v, %v, %v), want no identity", id, kind, hasID)
					}
				case fn.Name.Name == "_" && fn.Recv == nil:
					blankFuncCount++
					if hasID || kind != snib.ObjUnknown || id != (snib.Identity{}) {
						t.Errorf("_() IdentityOf = (%+v, %v, %v), want no identity", id, kind, hasID)
					}
				case fn.Name.Name == "Normal":
					normalCount++
					if !hasID || kind != snib.ObjFunc || !id.Is("example.com/fixture/internal/special", "Normal") {
						t.Errorf("Normal() IdentityOf = (%+v, %v, %v), want special.Normal", id, kind, hasID)
					}
				}
			}
		}
		if initCount != 2 || blankMethodCount != 1 || blankFuncCount != 1 || normalCount != 1 {
			t.Fatalf("counts: init=%d blankMethod=%d blankFunc=%d normal=%d, want 2/1/1/1",
				initCount, blankMethodCount, blankFuncCount, normalCount)
		}
	})
}

func TestBuiltinAndShadow(t *testing.T) {
	cases := map[string]string{
		"append": "_ = append([]int{}, 1)", "cap": "_ = cap([]int{})",
		"clear": "clear([]int{})", "close": "close(ch)", "complex": "_ = complex(1, 2)",
		"copy": "_ = copy([]int{}, []int{})", "delete": "delete(map[int]int{}, 1)",
		"imag": "_ = imag(1i)", "len": "_ = len(s)", "make": "_ = make([]int, 1)",
		"max": "_ = max(1, 2)", "min": "_ = min(1, 2)", "new": "_ = new(int)",
		"panic": "panic(s)", "print": "print(s)", "println": "println(s)",
		"real": "_ = real(1i)", "recover": "_ = recover()",
	}
	var src strings.Builder
	src.WriteString("package p\n")
	for _, name := range types.Universe.Names() {
		if _, ok := types.Universe.Lookup(name).(*types.Builtin); !ok {
			continue
		}
		if cases[name] == "" {
			t.Fatalf("missing builtin call for %s", name)
		}
		src.WriteString("func use_" + name + "(s string, ch chan int) {\n" + cases[name] + "\n" + name + " := func() {}\n" + name + "()\n}\n")
	}
	for _, path := range []string{"p.go", "p_test.go", "excluded/p.go"} {
		t.Run(path, func(t *testing.T) {
			c := snibtest.Fixture(t, snib.Layout{ExcludeTypeCheck: []string{"excluded"}}, "", map[string]string{
				"base.go": "package p",
				path:      src.String(),
			})
			var f *snib.GoFile
			for _, file := range c.Go().Files() {
				if file.Rel == path {
					f = file
				}
			}
			if f == nil {
				t.Fatalf("missing %s", path)
			}
			count := 0
			f.Funcs(func(fn *ast.FuncDecl) {
				count++
				name := strings.TrimPrefix(fn.Name.Name, "use_")
				t.Run(name, func(t *testing.T) {
					var calls, ids []snib.Resolution
					result := snib.Evaluate(c, snib.Invariant{
						Name:    "builtin-" + name,
						Claim:   "A local declaration shadows a builtin only after it enters scope.",
						Anchors: []snib.Anchor{snib.GoPath(path)},
						Check: func(r *snib.Run) {
							snib.CallExprs(fn.Body, func(call *ast.CallExpr) {
								calls = append(calls, r.ResolveCall(f, call))
								ids = append(ids, r.ResolveIdent(f, call.Fun.(*ast.Ident)))
							})
						},
					})
					excluded := path == "excluded/p.go"
					if excluded {
						snibtest.Expect(t, result, snibtest.Unresolved, 2)
					} else {
						snibtest.Expect(t, result, snibtest.Passes, 0)
					}
					for _, pair := range [][]snib.Resolution{calls, ids} {
						if len(pair) != 2 {
							t.Fatalf("got %v", pair)
						}
						if excluded {
							if !pair[0].IsUnresolved() || !pair[1].IsUnresolved() {
								t.Fatalf("without types: %v", pair)
							}
							continue
						}
						if got, ok := pair[0].Builtin(); !ok || got != name || !pair[0].IsNotReference() {
							t.Fatalf("predeclared %s resolved as %v", name, pair[0])
						}
						if got, ok := pair[1].Builtin(); ok || got != "" || !pair[1].IsNotReference() {
							t.Fatalf("shadow of %s resolved as %v", name, pair[1])
						}
					}
				})
			})
			if count != len(cases) {
				t.Fatalf("checked %d builtins, want %d", count, len(cases))
			}
		})
	}
}

func TestInterfaceMethodOriginsExplicitOuterStopsDescent(t *testing.T) {
	pkg := types.NewPackage("example.com/p", "p")

	innerName := types.NewTypeName(token.NoPos, pkg, "Inner", nil)
	inner := types.NewNamed(innerName, nil, nil)
	innerSig := types.NewSignatureType(types.NewVar(token.NoPos, pkg, "", inner), nil, nil, nil, nil, false)
	innerClose := types.NewFunc(token.NoPos, pkg, "Close", innerSig)
	innerIface := types.NewInterfaceType([]*types.Func{innerClose}, nil)
	innerIface.Complete()
	inner.SetUnderlying(innerIface)
	pkg.Scope().Insert(innerName)

	outerName := types.NewTypeName(token.NoPos, pkg, "Outer", nil)
	outer := types.NewNamed(outerName, nil, nil)
	outerSig := types.NewSignatureType(types.NewVar(token.NoPos, pkg, "", outer), nil, nil, nil, nil, false)
	outerClose := types.NewFunc(token.NoPos, pkg, "Close", outerSig)
	outerIface := types.NewInterfaceType([]*types.Func{outerClose}, []types.Type{inner})
	outerIface.Complete()
	outer.SetUnderlying(outerIface)
	pkg.Scope().Insert(outerName)

	isIface, origins, unnamed := snib.InterfaceMethodOrigins(outer, []int{0}, outerClose)
	if !isIface || unnamed != 0 {
		t.Fatalf("isIface=%v unnamed=%d, want true, 0", isIface, unnamed)
	}
	want := snib.Identity{Pkg: "example.com/p", Recv: "Outer", Name: "Close"}
	if len(origins) != 1 || origins[0] != want {
		t.Fatalf("origins = %v, want [%v]", origins, want)
	}
}
