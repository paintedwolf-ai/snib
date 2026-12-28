package snib

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

// RefUse classifies whether a reference is invoked or used as a value.
type RefUse uint8

const (
	// RefCall means the reference is invoked in call position. In a test file
	// or an untyped file, a conversion to a type declared in another package
	// (such as time.Duration(x)) and a call through another module's function
	// variable look like calls and are reported with RefCall rather than
	// RefValue, so rules should not depend on the use kind for types or
	// variables from outside the module.
	RefCall RefUse = iota + 1
	// RefValue means the reference is named outside call position (function or
	// method value, type, variable, constant, or conversion target).
	RefValue
)

func (u RefUse) String() string {
	switch u {
	case RefCall:
		return "call"
	case RefValue:
		return "value"
	default:
		return fmt.Sprintf("RefUse(%d)", u)
	}
}

// Reference is one resolved use of a package-level declaration or method.
type Reference struct {
	file    *GoFile
	Node    ast.Node // *ast.CallExpr for RefCall; *ast.SelectorExpr or *ast.Ident for RefValue
	Pos     token.Pos
	Object  Identity
	ObjKind ObjectKind
	Use     RefUse
}

// RefsInPackage visits every resolved reference to a package-level declaration
// or method below node in a specific typed package (such as one from
// Corpus.Programs), and records any unresolved reference on r.
func (r *Run) RefsInPackage(tp *TypedPackage, f *GoFile, node ast.Node, visit func(Reference)) {
	if node == nil || f == nil || tp == nil {
		return
	}
	skip := map[ast.Node]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.CallExpr:
			res := tp.resolveCall(x)
			if res.IsUnresolved() {
				r.recordUnresolved(res)
			}
			fun := unwrapCallFun(x)
			if res.IsResolved() {
				markHandledCallee(skip, fun, res)
				if visit != nil {
					visit(Reference{
						file:    f,
						Node:    x,
						Pos:     res.pos,
						Object:  res.Object,
						ObjKind: res.objKind,
						Use:     RefCall,
					})
				}
			} else if res.IsUnresolved() {
				markHandledCallee(skip, fun, res)
			} else if res.notRef == notRefBuiltin {
				if id, ok := fun.(*ast.Ident); ok {
					skip[id] = true
				}
			}
			return true
		case *ast.SelectorExpr:
			skip[x.Sel] = true
			if skip[x] {
				return true
			}
			res := tp.resolveSelector(x)
			if res.IsUnresolved() {
				r.recordUnresolved(res)
			}
			if shouldSkipSelectorBase(x, res) {
				skip[ast.Unparen(x.X)] = true
			}
			if res.IsResolved() && visit != nil {
				visit(Reference{
					file:    f,
					Node:    x,
					Pos:     res.pos,
					Object:  res.Object,
					ObjKind: res.objKind,
					Use:     RefValue,
				})
			}
			return true
		case *ast.Ident:
			if skip[x] {
				return true
			}
			res := tp.resolveIdent(x)
			if res.IsUnresolved() {
				r.recordUnresolved(res)
			}
			if res.IsResolved() && visit != nil {
				visit(Reference{
					file:    f,
					Node:    x,
					Pos:     res.pos,
					Object:  res.Object,
					ObjKind: res.objKind,
					Use:     RefValue,
				})
			}
			return true
		}
		return true
	})
}

// references visits every resolved reference to a package-level declaration or
// method below node, tagged RefCall or a value use, and records any unresolved
// reference on r.
func (r *Run) references(f *GoFile, node ast.Node, visit func(Reference)) {
	if node == nil || f == nil {
		return
	}
	skip := map[ast.Node]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.CallExpr:
			res := r.ResolveCall(f, x)
			fun := unwrapCallFun(x)
			if res.IsResolved() {
				markHandledCallee(skip, fun, res)
				if visit != nil {
					visit(Reference{
						file:    f,
						Node:    x,
						Pos:     res.pos,
						Object:  res.Object,
						ObjKind: res.objKind,
						Use:     RefCall,
					})
				}
			} else if res.IsUnresolved() {
				markHandledCallee(skip, fun, res)
			} else if res.notRef == notRefBuiltin {
				if id, ok := fun.(*ast.Ident); ok {
					skip[id] = true
				}
			}
			return true
		case *ast.SelectorExpr:
			skip[x.Sel] = true
			if skip[x] {
				return true
			}
			res := r.ResolveSelector(f, x)
			if shouldSkipSelectorBase(x, res) {
				skip[ast.Unparen(x.X)] = true
			}
			if res.IsResolved() && visit != nil {
				visit(Reference{
					file:    f,
					Node:    x,
					Pos:     res.pos,
					Object:  res.Object,
					ObjKind: res.objKind,
					Use:     RefValue,
				})
			}
			return true
		case *ast.Ident:
			if skip[x] {
				return true
			}
			res := r.ResolveIdent(f, x)
			if res.IsResolved() && visit != nil {
				visit(Reference{
					file:    f,
					Node:    x,
					Pos:     res.pos,
					Object:  res.Object,
					ObjKind: res.objKind,
					Use:     RefValue,
				})
			}
			return true
		}
		return true
	})
}

// RefsTo visits every reference below node targeting any of targets, tagged
// RefCall or a value use. Expressions whose name matches none of targets are
// skipped without resolving and without recording unresolved sites.
//
// An empty target list, a target whose Name or non-empty Recv is not a plain
// Go identifier, or a target with neither Pkg nor Recv (builtins have no
// identity) ends the check. Targets under the main module’s Go roots must have
// a matching declaration, including in fixtures. A call through an interface has the identity of the interface's
// method, not of the concrete type behind it.
func (r *Run) RefsTo(f *GoFile, node ast.Node, visit func(Reference), targets ...Identity) {
	if len(targets) == 0 {
		r.Fatalf("RefsTo: empty target list")
	}
	targetSet := make(map[Identity]bool, len(targets))
	wantName := make(map[string]bool, len(targets))
	hasMethod := make(map[string]bool, len(targets))
	pkgTargets := make(map[string]map[string]bool, len(targets))
	for _, t := range targets {
		if t.Name == "" || t.Name == "_" || !token.IsIdentifier(t.Name) || token.IsKeyword(t.Name) {
			r.Fatalf("RefsTo: target %v has invalid Name %q (must be a non-blank plain Go identifier)", t, t.Name)
		}
		if t.Recv != "" && (t.Recv == "_" || !token.IsIdentifier(t.Recv) || token.IsKeyword(t.Recv)) {
			r.Fatalf("RefsTo: target %v has invalid Recv %q (must be a non-blank plain Go identifier)", t, t.Recv)
		}
		if t.Pkg == "" && t.Recv == "" {
			r.Fatalf("RefsTo: target %v has neither Pkg nor Recv (builtins have no identity)", t)
		}
		if t.Pkg == "" && t.Recv != "" && (t.Recv != "error" || t.Name != "Error") {
			r.Fatalf("RefsTo: target %v has Recv without Pkg (only (error).Error has no package)", t)
		}
		if t.Recv == "" && t.Name == "init" {
			r.Fatalf("RefsTo: target %v names a package-level init function (init has no identity)", t)
		}
		r.checkTarget(t)
		targetSet[t] = true
		wantName[t.Name] = true
		if t.Recv != "" {
			hasMethod[t.Name] = true
		} else {
			if pkgTargets[t.Name] == nil {
				pkgTargets[t.Name] = map[string]bool{}
			}
			pkgTargets[t.Name][t.Pkg] = true
		}
	}
	if node == nil || f == nil {
		return
	}

	var cov fileCoverage
	var covLoaded bool
	fileCov := func() fileCoverage {
		if !covLoaded {
			cov = r.Corpus.Go().fileCoverage(f)
			covLoaded = true
		}
		return cov
	}

	skip := map[ast.Node]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.CallExpr:
			fun := unwrapCallFun(x)
			name := exprRefName(fun)
			if !wantName[name] {
				return true
			}
			res := r.resolveTargetCall(f, x, fun, fileCov(), hasMethod[name], pkgTargets[name])
			if res.IsUnresolved() {
				r.recordUnresolved(res)
				markHandledCallee(skip, fun, res)
			} else if res.IsResolved() {
				markHandledCallee(skip, fun, res)
				if targetSet[res.Object] && visit != nil {
					visit(Reference{
						file:    f,
						Node:    x,
						Pos:     res.pos,
						Object:  res.Object,
						ObjKind: res.objKind,
						Use:     RefCall,
					})
				}
			} else if res.notRef == notRefBuiltin {
				if id, ok := fun.(*ast.Ident); ok {
					skip[id] = true
				}
			}
			return true
		case *ast.SelectorExpr:
			skip[x.Sel] = true
			if skip[x] {
				return true
			}
			name := x.Sel.Name
			if !wantName[name] {
				return true
			}
			res := r.resolveTargetSelector(f, x, fileCov(), hasMethod[name], pkgTargets[name])
			if res.IsUnresolved() {
				r.recordUnresolved(res)
			}
			if shouldSkipSelectorBase(x, res) {
				skip[ast.Unparen(x.X)] = true
			}
			if res.IsResolved() && targetSet[res.Object] && visit != nil {
				visit(Reference{
					file:    f,
					Node:    x,
					Pos:     res.pos,
					Object:  res.Object,
					ObjKind: res.objKind,
					Use:     RefValue,
				})
			}
			return true
		case *ast.Ident:
			if skip[x] {
				return true
			}
			name := x.Name
			if !wantName[name] {
				return true
			}
			res := r.resolveTargetIdent(f, x, fileCov(), pkgTargets[name])
			if res.IsUnresolved() {
				r.recordUnresolved(res)
			}
			if res.IsResolved() && targetSet[res.Object] && visit != nil {
				visit(Reference{
					file:    f,
					Node:    x,
					Pos:     res.pos,
					Object:  res.Object,
					ObjKind: res.objKind,
					Use:     RefValue,
				})
			}
			return true
		}
		return true
	})
}

// PackageRefs visits every reference below node targeting a package-level
// Declaration in pkg, tagged RefCall or a value use. Files that neither belong to
// nor import pkg are skipped without escalating to on-demand type-checking.
// An empty pkg ends the check. Within the main module’s Go roots the
// package must exist even when the walk selects no files.
func (r *Run) PackageRefs(f *GoFile, node ast.Node, pkg string, visit func(Reference)) {
	if pkg == "" {
		r.Fatalf("PackageRefs: empty package path")
	}
	r.checkTarget(Identity{Pkg: pkg})
	if node == nil || f == nil {
		return
	}
	ownPkg := f.ownPkgPath()
	isOutside := f.isOutsideDirPkg()
	if !f.Imports(pkg) && ownPkg != pkg {
		return
	}
	wantPkgs := map[string]bool{pkg: true}
	imports, _ := f.resolvedImports()
	canUnqualified := ownPkg == pkg || f.DotImports(pkg)

	var cov fileCoverage
	var covLoaded bool
	fileCov := func() fileCoverage {
		if !covLoaded {
			cov = r.Corpus.Go().fileCoverage(f)
			covLoaded = true
		}
		return cov
	}
	if isOutside && ownPkg == pkg {
		if fileCov() != coverageTypedUpFront {
			if !f.Imports(pkg) {
				return
			}
			canUnqualified = f.DotImports(pkg)
		}
	}

	canSelectorMatch := func(sel *ast.SelectorExpr) bool {
		id, ok := ast.Unparen(sel.X).(*ast.Ident)
		if !ok {
			return false
		}
		if p, ok := imports[id.Name]; ok {
			return p == pkg
		}
		return f.isUnknownImport(pkg)
	}

	skip := map[ast.Node]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.CallExpr:
			fun := unwrapCallFun(x)
			switch fn := fun.(type) {
			case *ast.SelectorExpr:
				if !canSelectorMatch(fn) {
					return true
				}
			case *ast.Ident:
				if !canUnqualified {
					return true
				}
			default:
				return true
			}
			res := r.resolveTargetCall(f, x, fun, fileCov(), false, wantPkgs)
			if res.IsUnresolved() {
				r.recordUnresolved(res)
				markHandledCallee(skip, fun, res)
			} else if res.IsResolved() {
				markHandledCallee(skip, fun, res)
				if res.Object.Recv == "" && res.Object.Pkg == pkg && visit != nil {
					visit(Reference{
						file:    f,
						Node:    x,
						Pos:     res.pos,
						Object:  res.Object,
						ObjKind: res.objKind,
						Use:     RefCall,
					})
				}
			} else if res.notRef == notRefBuiltin {
				if id, ok := fun.(*ast.Ident); ok {
					skip[id] = true
				}
			}
			return true
		case *ast.SelectorExpr:
			skip[x.Sel] = true
			if skip[x] || !canSelectorMatch(x) {
				return true
			}
			res := r.resolveTargetSelector(f, x, fileCov(), false, wantPkgs)
			if res.IsUnresolved() {
				r.recordUnresolved(res)
			}
			if shouldSkipSelectorBase(x, res) {
				skip[ast.Unparen(x.X)] = true
			}
			if res.IsResolved() && res.Object.Recv == "" && res.Object.Pkg == pkg && visit != nil {
				visit(Reference{
					file:    f,
					Node:    x,
					Pos:     res.pos,
					Object:  res.Object,
					ObjKind: res.objKind,
					Use:     RefValue,
				})
			}
			return true
		case *ast.Ident:
			if skip[x] || !canUnqualified {
				return true
			}
			res := r.resolveTargetIdent(f, x, fileCov(), wantPkgs)
			if res.IsUnresolved() {
				r.recordUnresolved(res)
			}
			if res.IsResolved() && res.Object.Recv == "" && res.Object.Pkg == pkg && visit != nil {
				visit(Reference{
					file:    f,
					Node:    x,
					Pos:     res.pos,
					Object:  res.Object,
					ObjKind: res.objKind,
					Use:     RefValue,
				})
			}
			return true
		}
		return true
	})
}

// selectors visits every resolved selector below node (package-qualified
// references and method selections) and records any unresolved selector on r.
func (r *Run) selectors(f *GoFile, node ast.Node, visit func(sel *ast.SelectorExpr, id Identity)) {
	if node == nil || f == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if res := r.ResolveSelector(f, sel); res.IsResolved() && visit != nil {
			visit(sel, res.Object)
		}
		return true
	})
}

// Qualified resolves a selector expression through the resolver and returns its
// Identity when it refers to a package-level declaration. Unresolved selectors
// are recorded on r.
func (r *Run) Qualified(f *GoFile, expr ast.Expr) (Identity, bool) {
	if expr == nil || f == nil {
		return Identity{}, false
	}
	sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok {
		return Identity{}, false
	}
	res := r.ResolveSelector(f, sel)
	if !res.IsResolved() || res.Object.Recv != "" {
		return Identity{}, false
	}
	return res.Object, true
}

func (r *Run) constantString(f *GoFile, expr ast.Expr) (string, StringStatus) {
	if value, ok := LiteralString(expr); ok {
		return value, StringConstant
	}

	var value string
	var ok bool
	var unres Resolution
	switch r.Go().fileCoverage(f) {
	case coverageTypedUpFront:
		value, ok, unres = r.Types().constString(f, expr)
	case coverageTypedOnDemand:
		if value, ok, _ := f.foldConstString(expr); ok {
			return value, StringConstant
		}
		value, ok, unres = r.Types().constString(f, expr)
	default:
		value, ok, unres = f.foldConstString(expr)
	}
	if unres.IsUnresolved() {
		r.recordUnresolved(unres)
		return "", StringUnresolved
	}
	if !ok {
		return "", NotConstant
	}
	return value, StringConstant
}

func typedConstString(info *types.Info, expr ast.Expr) (val string, ok bool, known bool) {
	if tv, found := info.Types[expr]; found {
		if tv.Type == nil || tv.Type == types.Typ[types.Invalid] {
			return "", false, false
		}
		if tv.Value != nil && tv.Value.Kind() == constant.String {
			return constant.StringVal(tv.Value), true, true
		}
		return "", false, true
	}
	if unp := ast.Unparen(expr); unp != expr {
		if tv, found := info.Types[unp]; found {
			if tv.Type == nil || tv.Type == types.Typ[types.Invalid] {
				return "", false, false
			}
			if tv.Value != nil && tv.Value.Kind() == constant.String {
				return constant.StringVal(tv.Value), true, true
			}
			return "", false, true
		}
	}
	return "", false, false
}

func (f *GoFile) foldConstString(expr ast.Expr) (string, bool, Resolution) {
	if expr == nil {
		return "", false, Resolution{}
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		if v, ok := LiteralString(e); ok {
			return v, true, Resolution{}
		}
		return "", false, Resolution{}
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false, Resolution{}
		}
		lv, lok, lu := f.foldConstString(e.X)
		rv, rok, ru := f.foldConstString(e.Y)
		if lok && rok {
			return lv + rv, true, Resolution{}
		}
		if lu.IsUnresolved() {
			return "", false, lu
		}
		if ru.IsUnresolved() {
			return "", false, ru
		}
		return "", false, Resolution{}
	case *ast.Ident:
		res := f.resolveIdentSyntactic(e)
		if res.IsUnresolved() {
			return "", false, res
		}
		if !res.IsResolved() {
			if res.kind == notAReference && res.notRef == notRefLocal && f.synIndex().hasLocalConst(e.Pos(), e.Name) {
				return "", false, Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: e.Pos()}
			}
			if f.isOutsideDirPkg() {
				if shadowed, found := f.synIndex().isShadowed(e.Pos(), e.Name); found && !shadowed {
					if entries := f.corpus.outsideDecls[f.outsideDeclKey(e.Name)]; len(entries) > 0 {
						return f.constStringFromEntries(entries, e.Pos())
					}
				}
			}
			return "", false, Resolution{}
		}
		if res.Object.Recv != "" {
			return "", false, Resolution{}
		}
		return f.constStringFromObject(res.Object, e.Pos())
	case *ast.SelectorExpr:
		res := f.resolveSelectorSyntactic(e)
		if res.IsUnresolved() {
			// Only an unknown import name or shadowed package qualifier could
			// still refer to a package constant; other selectors are fields or
			// methods, which cannot be constants.
			if res.reason == ReasonUnknownImportName || res.reason == ReasonShadowedQualifier {
				return "", false, res
			}
			return "", false, Resolution{}
		}
		if !res.IsResolved() || res.Object.Recv != "" {
			return "", false, Resolution{}
		}
		return f.constStringFromObject(res.Object, e.Sel.Pos())
	case *ast.CallExpr:
		if len(e.Args) != 1 || e.Ellipsis.IsValid() {
			return "", false, Resolution{}
		}
		arg := e.Args[0]
		switch fn := ast.Unparen(e.Fun).(type) {
		case *ast.Ident:
			res := f.resolveIdentSyntactic(fn)
			if res.IsResolved() && res.Object == (Identity{Name: "string"}) && res.objKind == ObjType {
				if v, ok, _ := f.foldConstString(arg); ok {
					return v, true, Resolution{}
				}
				if f.mayBeConst(arg) {
					return "", false, Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: e.Pos()}
				}
				return "", false, Resolution{}
			}
			if (res.IsResolved() && (res.objKind == ObjType || res.objKind == ObjUnknown)) || res.IsUnresolved() {
				if f.mayBeConst(arg) {
					return "", false, Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: e.Pos()}
				}
			}
			return "", false, Resolution{}
		case *ast.SelectorExpr:
			res := f.resolveSelectorSyntactic(fn)
			if res.IsResolved() && res.Object.Recv == "" && (res.objKind == ObjType || res.objKind == ObjUnknown) {
				if f.mayBeConst(arg) {
					return "", false, Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: e.Pos()}
				}
				return "", false, Resolution{}
			}
			if res.IsUnresolved() && (res.reason == ReasonUnknownImportName || res.reason == ReasonShadowedQualifier) {
				if f.mayBeConst(arg) {
					return "", false, res
				}
			}
			return "", false, Resolution{}
		default:
			return "", false, Resolution{}
		}
	default:
		return "", false, Resolution{}
	}
}

func (f *GoFile) mayBeConst(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		return true
	case *ast.BinaryExpr:
		return f.mayBeConst(e.X) && f.mayBeConst(e.Y)
	case *ast.UnaryExpr:
		switch e.Op {
		case token.ADD, token.SUB, token.XOR, token.NOT:
			return f.mayBeConst(e.X)
		default:
			return false
		}
	case *ast.Ident:
		res := f.resolveIdentSyntactic(e)
		if res.IsUnresolved() {
			return true
		}
		if res.IsResolved() {
			return res.objKind == ObjConst || res.objKind == ObjUnknown
		}
		if res.kind == notAReference && res.notRef == notRefLocal {
			return f.synIndex().hasLocalConst(e.Pos(), e.Name)
		}
		if f.isOutsideDirPkg() {
			if shadowed, found := f.synIndex().isShadowed(e.Pos(), e.Name); found && !shadowed {
				if entries := f.corpus.outsideDecls[f.outsideDeclKey(e.Name)]; len(entries) > 0 {
					kind, agreed := agreedDeclKind(entries)
					return !agreed || kind == declConst
				}
			}
		}
		return false
	case *ast.SelectorExpr:
		res := f.resolveSelectorSyntactic(e)
		if res.IsResolved() {
			return res.Object.Recv == "" && (res.objKind == ObjConst || res.objKind == ObjUnknown)
		}
		if res.IsUnresolved() {
			return res.reason == ReasonUnknownImportName || res.reason == ReasonShadowedQualifier
		}
		return false
	case *ast.CallExpr:
		if len(e.Args) != 1 || e.Ellipsis.IsValid() {
			return false
		}
		switch fn := ast.Unparen(e.Fun).(type) {
		case *ast.Ident:
			res := f.resolveIdentSyntactic(fn)
			return ((res.IsResolved() && (res.objKind == ObjType || res.objKind == ObjUnknown)) || res.IsUnresolved()) && f.mayBeConst(e.Args[0])
		case *ast.SelectorExpr:
			res := f.resolveSelectorSyntactic(fn)
			return ((res.IsResolved() && res.Object.Recv == "" && (res.objKind == ObjType || res.objKind == ObjUnknown)) ||
				(res.IsUnresolved() && (res.reason == ReasonUnknownImportName || res.reason == ReasonShadowedQualifier))) && f.mayBeConst(e.Args[0])
		default:
			return false
		}
	default:
		return false
	}
}

func (f *GoFile) constStringFromEntries(entries []declEntry, pos token.Pos) (string, bool, Resolution) {
	kind, agreed := agreedDeclKind(entries)
	if !agreed {
		return "", false, Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: pos}
	}
	if kind != declConst {
		return "", false, Resolution{}
	}
	if val, ok := agreedConstString(entries); ok {
		return val, true, Resolution{}
	}
	return "", false, Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: pos}
}

func (f *GoFile) constStringFromObject(obj Identity, pos token.Pos) (string, bool, Resolution) {
	if f.corpus == nil {
		return "", false, Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: pos}
	}
	var entries []declEntry
	if obj.Pkg == "" {
		// Predeclared universe names (like int, true) cannot be string constants.
		return "", false, Resolution{}
	}
	if obj.Pkg == f.ownPkgPath() && !f.isOutsideDirPkg() {
		entries, _, _ = f.lookupPackageDecls(obj.Name)
	} else {
		entries = f.corpus.decls[obj.Pkg+"."+obj.Name]
	}
	if len(entries) == 0 {
		return "", false, Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: pos}
	}
	return f.constStringFromEntries(entries, pos)
}

func (r *Run) resolveTargetCall(f *GoFile, call *ast.CallExpr, fun ast.Expr, cov fileCoverage, allowMethod bool, wantPkgs map[string]bool) Resolution {
	if cov == coverageTypedUpFront {
		return r.Corpus.Types().resolveCall(f, call)
	}
	switch fn := fun.(type) {
	case *ast.SelectorExpr:
		res := f.resolveTargetSelectorSyntactic(fn, allowMethod, wantPkgs, true)
		if res.IsUnresolved() && cov == coverageTypedOnDemand {
			return r.Corpus.Types().resolveCall(f, call)
		}
		return res
	case *ast.Ident:
		res := f.resolveTargetIdentSyntactic(fn, wantPkgs, true)
		if res.IsUnresolved() && cov == coverageTypedOnDemand {
			return r.Corpus.Types().resolveCall(f, call)
		}
		return res
	default:
		return Resolution{kind: notAReference, notRef: notRefOther, pos: callKeyPos(call)}
	}
}

func (r *Run) resolveTargetSelector(f *GoFile, sel *ast.SelectorExpr, cov fileCoverage, allowMethod bool, wantPkgs map[string]bool) Resolution {
	if cov == coverageTypedUpFront {
		return r.Corpus.Types().resolveSelector(f, sel)
	}
	res := f.resolveTargetSelectorSyntactic(sel, allowMethod, wantPkgs, false)
	if res.IsUnresolved() && cov == coverageTypedOnDemand {
		return r.Corpus.Types().resolveSelector(f, sel)
	}
	return res
}

func (r *Run) resolveTargetIdent(f *GoFile, id *ast.Ident, cov fileCoverage, wantPkgs map[string]bool) Resolution {
	if len(wantPkgs) == 0 {
		return Resolution{kind: notAReference, notRef: notRefOther, pos: id.Pos()}
	}
	if cov == coverageTypedUpFront {
		return r.Corpus.Types().resolveIdent(f, id)
	}
	res := f.resolveTargetIdentSyntactic(id, wantPkgs, false)
	if res.IsUnresolved() && cov == coverageTypedOnDemand {
		return r.Corpus.Types().resolveIdent(f, id)
	}
	return res
}

func (f *GoFile) resolveTargetSelectorSyntactic(sel *ast.SelectorExpr, allowMethod bool, wantPkgs map[string]bool, inCall bool) Resolution {
	pos := sel.Sel.Pos()
	id, isIdent := ast.Unparen(sel.X).(*ast.Ident)
	if !isIdent {
		if allowMethod {
			return Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: pos}
		}
		return Resolution{kind: notAReference, notRef: notRefOther, pos: pos}
	}
	imports, hasUnknown := f.resolvedImports()
	if importPath, isImport := imports[id.Name]; isImport {
		if !wantPkgs[importPath] {
			if !allowMethod {
				return Resolution{kind: notAReference, notRef: notRefOther, pos: pos}
			}
			shadowed, found := f.synIndex().isShadowed(sel.Pos(), id.Name)
			if found && !shadowed {
				return Resolution{kind: notAReference, notRef: notRefOther, pos: pos}
			}
			return Resolution{kind: unresolved, reason: ReasonShadowedQualifier, pos: pos}
		}
		return f.resolveSelEntry(selEntry{
			selPos:  pos,
			xPos:    sel.Pos(),
			xIdent:  id.Name,
			selName: sel.Sel.Name,
		}, inCall)
	}
	if allowMethod {
		return Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: pos}
	}
	if hasUnknown {
		for p := range wantPkgs {
			if p != "" && f.isUnknownImport(p) {
				return Resolution{kind: unresolved, reason: ReasonUnknownImportName, pos: pos}
			}
		}
	}
	return Resolution{kind: notAReference, notRef: notRefOther, pos: pos}
}

func (f *GoFile) resolveTargetIdentSyntactic(id *ast.Ident, wantPkgs map[string]bool, inCall bool) Resolution {
	pos := id.Pos()
	if len(wantPkgs) == 0 {
		return Resolution{kind: notAReference, notRef: notRefOther, pos: pos}
	}
	if !inCall {
		idx := f.synIndex()
		role, ok := idx.roles[pos]
		if !ok {
			return Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: pos}
		}
		if role == roleNonUse || role == roleSelectorSel {
			return Resolution{kind: notAReference, notRef: notRefOther, pos: pos}
		}
	}
	ownPkg := f.ownPkgPath()
	canMatch := (!f.isOutsideDirPkg() && wantPkgs[ownPkg]) || wantPkgs[""]
	if !canMatch && len(f.dots) > 0 {
		for p := range wantPkgs {
			if p != "" && f.DotImports(p) {
				canMatch = true
				break
			}
		}
	}
	if !canMatch {
		return Resolution{kind: notAReference, notRef: notRefOther, pos: pos}
	}
	if len(f.dots) > 0 {
		return Resolution{kind: unresolved, reason: ReasonDotImport, pos: pos}
	}
	if !inCall {
		if role := f.synIndex().roles[pos]; role == roleCompositeKey {
			return Resolution{kind: unresolved, reason: ReasonTypesRequired, pos: pos}
		}
	}
	return f.resolveUnqualifiedSyntactic(id, inCall, pos)
}

func unwrapCallFun(call *ast.CallExpr) ast.Expr {
	fun := ast.Unparen(call.Fun)
	switch idx := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(idx.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(idx.X)
	}
	return fun
}

func exprRefName(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	default:
		return ""
	}
}

func markHandledCallee(skip map[ast.Node]bool, fun ast.Expr, res Resolution) {
	switch fn := fun.(type) {
	case *ast.Ident:
		skip[fn] = true
	case *ast.SelectorExpr:
		skip[fn] = true
		skip[fn.Sel] = true
		if shouldSkipSelectorBase(fn, res) {
			skip[ast.Unparen(fn.X)] = true
		}
	}
}

func shouldSkipSelectorBase(sel *ast.SelectorExpr, res Resolution) bool {
	if _, ok := ast.Unparen(sel.X).(*ast.Ident); !ok {
		return false
	}
	if res.IsResolved() && res.Object.Recv == "" {
		return true
	}
	if res.IsUnresolved() && (res.reason == ReasonShadowedQualifier || res.reason == ReasonUnknownImportName) {
		return true
	}
	return false
}
