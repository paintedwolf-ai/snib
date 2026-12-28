package arch

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strconv"

	"github.com/paintedwolf-ai/snib"
)

// ForbidImports checks that no package in from directly imports a path in to.
// Findings use name "import", reported at the import specification, with key
// "file:<importPath>". Forbidden paths need not exist or appear in go.mod.
func ForbidImports(r *snib.Run, id string, from Scope, to Paths) {
	r.BeginCheck(id)
	if to == nil {
		r.Fatalf("ForbidImports: nil target paths")
	}
	if err := to.validate(); err != nil {
		r.Fatal(err)
	}
	dirs := from.resolveDirs(r)
	progs := r.Corpus.Programs()
	checkUnexamined(r, id, progs, dirs)

	g := r.Go()
	dirSet := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		dirSet[d] = true
	}

	var findings findingCollector
	for _, prog := range progs {
		for _, pkgPath := range prog.Order {
			dir, ok := pkgPathToDir(g.Module, pkgPath)
			if !ok || !dirSet[dir] {
				continue
			}
			tp := prog.Packages[pkgPath]
			for _, f := range tp.Files {
				for _, spec := range f.Syntax().Imports {
					impPath, err := strconv.Unquote(spec.Path.Value)
					if err != nil {
						continue
					}
					if to.matchImport(g.Module, impPath) {
						key := f.Rel + ":" + impPath
						findings.add(spec.Pos(), "import", key, fmt.Sprintf("forbidden import %q", impPath))
					}
				}
			}
		}
	}
	findings.emit(r, id)
}

// ForbidReferences checks that no code in from references any target.
// Targets may be functions, methods, variables, or constants.
// Findings use name "reference", reported at the reference, with key
// "file:Func:<targetIdentity>".
func ForbidReferences(r *snib.Run, id string, from Scope, targets ...snib.Identity) {
	r.BeginCheck(id)
	if len(targets) == 0 {
		r.Fatalf("ForbidReferences: empty target list")
	}
	for _, t := range targets {
		validateIdentitySyntax(r, "ForbidReferences", t)
	}
	dirs := from.resolveDirs(r)
	progs := r.Corpus.Programs()
	checkUnexamined(r, id, progs, dirs)

	targetSet := make(map[snib.Identity]bool, len(targets))
	allValid := true
	for _, t := range targets {
		if !validateTarget(r, progs, t, kindRefTarget) {
			allValid = false
			continue
		}
		targetSet[t] = true
	}
	if !allValid {
		return
	}

	g := r.Go()
	dirSet := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		dirSet[d] = true
	}

	var findings findingCollector
	for _, prog := range progs {
		for _, pkgPath := range prog.Order {
			dir, ok := pkgPathToDir(g.Module, pkgPath)
			if !ok || !dirSet[dir] {
				continue
			}
			tp := prog.Packages[pkgPath]
			for _, f := range tp.Files {
				ast.Inspect(f.Syntax(), func(n ast.Node) bool {
					if _, ok := n.(*ast.ImportSpec); ok {
						return false
					}
					ident, ok := n.(*ast.Ident)
					if !ok {
						return true
					}
					obj := tp.Info.Uses[ident]
					if obj == nil {
						return true
					}
					objID, _, ok := snib.IdentityOf(obj)
					if !ok || !targetSet[objID] {
						return true
					}
					key := f.Site(ident.Pos()) + ":" + objID.String()
					findings.add(ident.Pos(), "reference", key, fmt.Sprintf("forbidden reference to %s", objID))
					return true
				})
			}
		}
	}
	findings.emit(r, id)
}

// RequireImports checks that every package in from directly imports at least
// one path in to. Findings use name "no_import", reported at the package clause
// of the package's first file by name, with key set to the package directory.
// Targets in to must resolve.
func RequireImports(r *snib.Run, id string, from Scope, to Paths) {
	r.BeginCheck(id)
	if to == nil {
		r.Fatalf("RequireImports: nil target paths")
	}
	if err := to.validate(); err != nil {
		r.Fatal(err)
	}
	dirs := from.resolveDirs(r)
	progs := r.Corpus.Programs()
	checkUnexamined(r, id, progs, dirs)
	to.requireResolved(r, progs)

	g := r.Go()
	dirSet := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		dirSet[d] = true
	}

	var findings findingCollector
	for _, prog := range progs {
		for _, pkgPath := range prog.Order {
			dir, ok := pkgPathToDir(g.Module, pkgPath)
			if !ok || !dirSet[dir] {
				continue
			}
			tp := prog.Packages[pkgPath]
			if len(tp.Files) == 0 {
				continue
			}
			hasImport := false
			for _, f := range tp.Files {
				for _, spec := range f.Syntax().Imports {
					impPath, err := strconv.Unquote(spec.Path.Value)
					if err != nil {
						continue
					}
					if to.matchImport(g.Module, impPath) {
						hasImport = true
						break
					}
				}
				if hasImport {
					break
				}
			}
			if !hasImport {
				files := append([]*snib.GoFile(nil), tp.Files...)
				sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
				first := files[0]
				findings.add(first.Syntax().Package, "no_import", dir, fmt.Sprintf("package %s does not import any required path", dir))
			}
		}
	}
	findings.emit(r, id)
}

// RequireCalls checks that every function or method in sources directly calls
// at least one target. Findings use name "no_call", reported at the function
// declaration, with key "file:Func".
func RequireCalls(r *snib.Run, id string, sources []snib.Identity, targets ...snib.Identity) {
	r.BeginCheck(id)
	if len(sources) == 0 {
		r.Fatalf("RequireCalls: empty sources list")
	}
	if len(targets) == 0 {
		r.Fatalf("RequireCalls: empty targets list")
	}
	g := r.Go()
	dirSet := map[string]bool{}
	var scopeDirs []string
	for _, s := range sources {
		validateIdentitySyntax(r, "RequireCalls", s)
		dir, ok := pkgPathToDir(g.Module, s.Pkg)
		if !ok {
			r.Fatalf("RequireCalls: source %s must be in the main module", s)
		}
		if !dirSet[dir] {
			dirSet[dir] = true
			scopeDirs = append(scopeDirs, dir)
		}
	}
	for _, t := range targets {
		validateIdentitySyntax(r, "RequireCalls", t)
	}

	progs := r.Corpus.Programs()
	checkUnexamined(r, id, progs, scopeDirs)

	allValid := true
	for _, s := range sources {
		if !validateTarget(r, progs, s, kindFuncOrMethod) {
			allValid = false
		}
	}
	targetSet := make(map[snib.Identity]bool, len(targets))
	for _, t := range targets {
		if !validateTarget(r, progs, t, kindFuncOrMethod) {
			allValid = false
			continue
		}
		targetSet[t] = true
	}
	if !allValid {
		return
	}

	var findings findingCollector
	for _, src := range sources {
		foundBody := false
		for _, prog := range progs {
			tp, ok := prog.Packages[src.Pkg]
			if !ok {
				continue
			}
			f, fn := findFuncDecl(tp, src)
			if fn == nil || fn.Body == nil {
				continue
			}
			foundBody = true
			called := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if called {
					return false
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if callee, ok := resolveDirectCall(tp, call); ok && targetSet[callee] {
					called = true
					return false
				}
				return true
			})
			if !called {
				key := f.Site(fn.Pos())
				findings.add(fn.Pos(), "no_call", key, fmt.Sprintf("%s does not directly call any required target", src))
			}
		}
		if !foundBody {
			r.RecordTargetFailure(snib.TargetFailure{Target: src, Reason: snib.TargetUndeclared})
			return
		}
	}
	findings.emit(r, id)
}

// ExclusiveOwner checks that every reference to any target inside scope lies in
// one of owners. Targets may be functions, methods, variables, or constants.
// Findings use name "reference", reported at the reference, with key
// "file:Func:<targetIdentity>". An owner unused in every build context is a
// stale_exemption.
func ExclusiveOwner(r *snib.Run, id string, scope Scope, targets []snib.Identity, owners ...Owner) {
	r.BeginCheck(id)
	if len(targets) == 0 {
		r.Fatalf("ExclusiveOwner: empty target list")
	}
	for _, t := range targets {
		validateIdentitySyntax(r, "ExclusiveOwner", t)
	}
	dirs := scope.resolveDirs(r)
	progs := r.Corpus.Programs()
	checkUnexamined(r, id, progs, dirs)

	targetSet := make(map[snib.Identity]bool, len(targets))
	allValid := true
	for _, t := range targets {
		if !validateTarget(r, progs, t, kindRefTarget) {
			allValid = false
			continue
		}
		targetSet[t] = true
	}
	resolvedOwners, ownersOK := validateOwners(r, progs, owners)
	if !allValid || !ownersOK {
		return
	}

	g := r.Go()
	dirSet := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		dirSet[d] = true
	}

	ownerUsed := make([]bool, len(resolvedOwners))
	var findings findingCollector
	for _, prog := range progs {
		for _, pkgPath := range prog.Order {
			dir, ok := pkgPathToDir(g.Module, pkgPath)
			if !ok || !dirSet[dir] {
				continue
			}
			tp := prog.Packages[pkgPath]
			for _, f := range tp.Files {
				ast.Inspect(f.Syntax(), func(n ast.Node) bool {
					if _, ok := n.(*ast.ImportSpec); ok {
						return false
					}
					ident, ok := n.(*ast.Ident)
					if !ok {
						return true
					}
					obj := tp.Info.Uses[ident]
					if obj == nil {
						return true
					}
					objID, _, ok := snib.IdentityOf(obj)
					if !ok || !targetSet[objID] {
						return true
					}
					if matchOwners(tp, f, ident.Pos(), resolvedOwners, ownerUsed) {
						return true
					}
					key := f.Site(ident.Pos()) + ":" + objID.String()
					findings.add(ident.Pos(), "reference", key, fmt.Sprintf("reference to %s outside declared owners", objID))
					return true
				})
			}
		}
	}
	reportStaleOwners(r, id, resolvedOwners, ownerUsed)
	findings.emit(r, id)
}

// ConstructionBoundary checks that every construction of named type typ inside
// scope lies in one of owners. Constructions include composite literals (with
// or without & and elided element types), new(T), and uninitialized var
// declarations of T. Type aliases resolve to their target type.
// Findings use name "construction", reported at the construction, with key
// "file:Func:<typeIdentity>". An owner unused in every build context is a
// stale_exemption.
func ConstructionBoundary(r *snib.Run, id string, scope Scope, typ snib.Identity, owners ...Owner) {
	r.BeginCheck(id)
	validateIdentitySyntax(r, "ConstructionBoundary", typ)
	if typ.Recv != "" {
		r.RecordTargetFailure(snib.TargetFailure{Target: typ, Reason: snib.TargetUndeclared})
		return
	}
	dirs := scope.resolveDirs(r)
	progs := r.Corpus.Programs()
	checkUnexamined(r, id, progs, dirs)

	targetPkg, targetName, typOK := resolveNamedTarget(r, progs, typ)
	resolvedOwners, ownersOK := validateOwners(r, progs, owners)
	if !typOK || !ownersOK {
		return
	}
	canonicalID := snib.Identity{Pkg: targetPkg, Name: targetName}

	g := r.Go()
	dirSet := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		dirSet[d] = true
	}

	ownerUsed := make([]bool, len(resolvedOwners))
	var findings findingCollector
	recordSite := func(tp *snib.TypedPackage, f *snib.GoFile, pos token.Pos) {
		if matchOwners(tp, f, pos, resolvedOwners, ownerUsed) {
			return
		}
		key := f.Site(pos) + ":" + canonicalID.String()
		findings.add(pos, "construction", key, fmt.Sprintf("construction of %s outside declared owners", canonicalID))
	}

	for _, prog := range progs {
		for _, pkgPath := range prog.Order {
			dir, ok := pkgPathToDir(g.Module, pkgPath)
			if !ok || !dirSet[dir] {
				continue
			}
			tp := prog.Packages[pkgPath]
			for _, f := range tp.Files {
				ast.Inspect(f.Syntax(), func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.ImportSpec:
						return false
					case *ast.CompositeLit:
						if tv, ok := tp.Info.Types[x]; ok {
							if matchesNamedType(tv.Type, targetPkg, targetName) {
								recordSite(tp, f, x.Pos())
							} else if x.Type == nil {
								if ptr, ok := types.Unalias(tv.Type).(*types.Pointer); ok && matchesNamedType(ptr.Elem(), targetPkg, targetName) {
									recordSite(tp, f, x.Pos())
								}
							}
						}
					case *ast.CallExpr:
						if ident, ok := ast.Unparen(x.Fun).(*ast.Ident); ok && len(x.Args) == 1 {
							if b, ok := tp.Info.Uses[ident].(*types.Builtin); ok && b.Name() == "new" {
								if tv, ok := tp.Info.Types[x.Args[0]]; ok && tv.IsType() && matchesNamedType(tv.Type, targetPkg, targetName) {
									recordSite(tp, f, x.Pos())
								}
							}
						}
					case *ast.GenDecl:
						if x.Tok != token.VAR {
							return true
						}
						for _, spec := range x.Specs {
							vs, ok := spec.(*ast.ValueSpec)
							if !ok || len(vs.Values) > 0 {
								continue
							}
							for _, name := range vs.Names {
								obj := tp.Info.Defs[name]
								if obj != nil && matchesNamedType(obj.Type(), targetPkg, targetName) {
									recordSite(tp, f, name.Pos())
								}
							}
						}
					}
					return true
				})
			}
		}
	}
	reportStaleOwners(r, id, resolvedOwners, ownerUsed)
	findings.emit(r, id)
}

func matchesNamedType(t types.Type, targetPkg, targetName string) bool {
	if t == nil {
		return false
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	if obj == nil || obj.Name() != targetName {
		return false
	}
	if obj.Pkg() == nil {
		return targetPkg == ""
	}
	return obj.Pkg().Path() == targetPkg
}

// Precedes checks that in each function or method in within, both first and
// second are directly called and the earliest first call starts before the
// earliest second call in source order.
// Findings use names "no_first", "no_second", and "out_of_order", reported at
// the function declaration, with key "file:Func".
func Precedes(r *snib.Run, id string, within []snib.Identity, first, second snib.Identity) {
	r.BeginCheck(id)
	if len(within) == 0 {
		r.Fatalf("Precedes: empty within list")
	}
	if first == second {
		r.Fatalf("Precedes: first and second targets must differ (%s)", first)
	}
	g := r.Go()
	dirSet := map[string]bool{}
	var scopeDirs []string
	for _, w := range within {
		validateIdentitySyntax(r, "Precedes", w)
		dir, ok := pkgPathToDir(g.Module, w.Pkg)
		if !ok {
			r.Fatalf("Precedes: function %s must be in the main module", w)
		}
		if !dirSet[dir] {
			dirSet[dir] = true
			scopeDirs = append(scopeDirs, dir)
		}
	}
	validateIdentitySyntax(r, "Precedes", first)
	validateIdentitySyntax(r, "Precedes", second)

	progs := r.Corpus.Programs()
	checkUnexamined(r, id, progs, scopeDirs)

	allValid := true
	for _, w := range within {
		if !validateTarget(r, progs, w, kindFuncOrMethod) {
			allValid = false
		}
	}
	if !validateTarget(r, progs, first, kindFuncOrMethod) {
		allValid = false
	}
	if !validateTarget(r, progs, second, kindFuncOrMethod) {
		allValid = false
	}
	if !allValid {
		return
	}

	var findings findingCollector
	for _, w := range within {
		foundBody := false
		for _, prog := range progs {
			tp, ok := prog.Packages[w.Pkg]
			if !ok {
				continue
			}
			f, fn := findFuncDecl(tp, w)
			if fn == nil || fn.Body == nil {
				continue
			}
			foundBody = true
			var earliestFirst, earliestSecond token.Pos
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee, ok := resolveDirectCall(tp, call)
				if !ok {
					return true
				}
				if callee == first && (!earliestFirst.IsValid() || call.Pos() < earliestFirst) {
					earliestFirst = call.Pos()
				}
				if callee == second && (!earliestSecond.IsValid() || call.Pos() < earliestSecond) {
					earliestSecond = call.Pos()
				}
				return true
			})
			key := f.Site(fn.Pos())
			if !earliestFirst.IsValid() {
				findings.add(fn.Pos(), "no_first", key, fmt.Sprintf("%s does not directly call %s", w, first))
			}
			if !earliestSecond.IsValid() {
				findings.add(fn.Pos(), "no_second", key, fmt.Sprintf("%s does not directly call %s", w, second))
			}
			if earliestFirst.IsValid() && earliestSecond.IsValid() && earliestFirst >= earliestSecond {
				findings.add(fn.Pos(), "out_of_order", key, fmt.Sprintf("%s calls %s before %s", w, second, first))
			}
		}
		if !foundBody {
			r.RecordTargetFailure(snib.TargetFailure{Target: w, Reason: snib.TargetUndeclared})
			return
		}
	}
	findings.emit(r, id)
}

func findFuncDecl(tp *snib.TypedPackage, target snib.Identity) (*snib.GoFile, *ast.FuncDecl) {
	for _, f := range tp.Files {
		for _, decl := range f.Syntax().Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			obj := tp.Info.Defs[fn.Name]
			if obj == nil {
				continue
			}
			if id, _, ok := snib.IdentityOf(obj); ok && id == target {
				return f, fn
			}
		}
	}
	return nil, nil
}
