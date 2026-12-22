package snib

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
)

// RefUse classifies whether a reference is invoked or used as a value.
type RefUse uint8

const (
	// RefCall means the reference is invoked in call position. In an untyped
	// file without type information, a conversion to a type declared in another
	// package (such as time.Duration(x)) looks like a call and is reported with
	// RefCall rather than RefValue, so rules should not depend on RefCall vs
	// RefValue for types.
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
	File    *GoFile
	Node    ast.Node // *ast.CallExpr for RefCall; *ast.SelectorExpr or *ast.Ident for RefValue
	Pos     token.Pos
	Object  Identity
	ObjKind ObjectKind
	Use     RefUse
}

// References visits every resolved reference to a package-level declaration or
// method below node, tagged RefCall or RefValue, and records any unresolved
// reference on r.
func (r *Run) References(f *GoFile, node ast.Node, visit func(Reference)) {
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
						File:    f,
						Node:    x,
						Pos:     res.Pos,
						Object:  res.Object,
						ObjKind: res.ObjKind,
						Use:     RefCall,
					})
				}
			} else if res.IsUnresolved() {
				markHandledCallee(skip, fun, res)
			} else if res.NotRef == NotRefBuiltin {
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
					File:    f,
					Node:    x,
					Pos:     res.Pos,
					Object:  res.Object,
					ObjKind: res.ObjKind,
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
					File:    f,
					Node:    x,
					Pos:     res.Pos,
					Object:  res.Object,
					ObjKind: res.ObjKind,
					Use:     RefValue,
				})
			}
			return true
		}
		return true
	})
}

// RefsTo visits every reference below node targeting any of targets, tagged
// RefCall or RefValue. Expressions whose name matches none of targets are
// skipped without resolving and without recording unresolved sites.
//
// An empty target list, a target whose Name or non-empty Recv is not a plain
// Go identifier, or a target with neither Pkg nor Recv (builtins have no
// identity) ends the check. Well-formed targets that do not exist in the
// corpus are allowed; a rule guarding a declaration in the module should also
// anchor it. A call through an interface has the identity of the interface's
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

	var cov FileCoverage
	var covLoaded bool
	fileCov := func() FileCoverage {
		if !covLoaded {
			cov = r.Corpus.Go().FileCoverage(f)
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
						File:    f,
						Node:    x,
						Pos:     res.Pos,
						Object:  res.Object,
						ObjKind: res.ObjKind,
						Use:     RefCall,
					})
				}
			} else if res.NotRef == NotRefBuiltin {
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
					File:    f,
					Node:    x,
					Pos:     res.Pos,
					Object:  res.Object,
					ObjKind: res.ObjKind,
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
					File:    f,
					Node:    x,
					Pos:     res.Pos,
					Object:  res.Object,
					ObjKind: res.ObjKind,
					Use:     RefValue,
				})
			}
			return true
		}
		return true
	})
}

// PackageRefs visits every reference below node targeting a package-level
// declaration in pkg, tagged RefCall or RefValue. Files that neither belong to
// nor import pkg are skipped without escalating to on-demand type-checking.
// An empty pkg ends the check.
func (r *Run) PackageRefs(f *GoFile, node ast.Node, pkg string, visit func(Reference)) {
	if pkg == "" {
		r.Fatalf("PackageRefs: empty package path")
	}
	if node == nil || f == nil {
		return
	}
	ownPkg := f.ownPkgPath()
	if !f.Imports(pkg) && ownPkg != pkg {
		return
	}
	wantPkgs := map[string]bool{pkg: true}
	imports, hasUnknown := f.resolvedImports()
	canUnqualified := ownPkg == pkg || f.DotImports(pkg)

	var cov FileCoverage
	var covLoaded bool
	fileCov := func() FileCoverage {
		if !covLoaded {
			cov = r.Corpus.Go().FileCoverage(f)
			covLoaded = true
		}
		return cov
	}

	canSelectorMatch := func(sel *ast.SelectorExpr) bool {
		id, ok := ast.Unparen(sel.X).(*ast.Ident)
		if !ok {
			return false
		}
		if p, ok := imports[id.Name]; ok {
			return p == pkg
		}
		return hasUnknown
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
						File:    f,
						Node:    x,
						Pos:     res.Pos,
						Object:  res.Object,
						ObjKind: res.ObjKind,
						Use:     RefCall,
					})
				}
			} else if res.NotRef == NotRefBuiltin {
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
					File:    f,
					Node:    x,
					Pos:     res.Pos,
					Object:  res.Object,
					ObjKind: res.ObjKind,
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
					File:    f,
					Node:    x,
					Pos:     res.Pos,
					Object:  res.Object,
					ObjKind: res.ObjKind,
					Use:     RefValue,
				})
			}
			return true
		}
		return true
	})
}

// Calls visits every call below node that resolves to a package-level function
// or method, recording any unresolved call on r. It leaves out builtins,
// conversions, and calls through function variables, struct fields, or
// closures; use CallExprs for a plain AST walk over every call expression.
func (r *Run) Calls(f *GoFile, node ast.Node, visit func(call *ast.CallExpr, id Identity)) {
	if node == nil || f == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if res := r.ResolveCall(f, call); res.IsResolved() && visit != nil {
			visit(call, res.Object)
		}
		return true
	})
}

// Selectors visits every resolved selector below node (package-qualified
// references and method selections) and records any unresolved selector on r.
func (r *Run) Selectors(f *GoFile, node ast.Node, visit func(sel *ast.SelectorExpr, id Identity)) {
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

// ConstString resolves a string literal, a typed string constant value, or a
// string constant declared in the module and resolved through the resolver.
// Unresolved references are recorded on r.
func (r *Run) ConstString(f *GoFile, expr ast.Expr) (string, bool) {
	if expr == nil {
		return "", false
	}
	if value, ok := StringLit(expr); ok {
		return value, true
	}
	if f == nil {
		return "", false
	}
	g := r.Go()
	if g.FileCoverage(f) == CoverageTypedUpFront {
		if tp, ok := r.Types().PackageForFile(f); ok && tp.Info != nil {
			if tv, ok := tp.Info.Types[expr]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
				return constant.StringVal(tv.Value), true
			}
			if unp := ast.Unparen(expr); unp != expr {
				if tv, ok := tp.Info.Types[unp]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
					return constant.StringVal(tv.Value), true
				}
			}
		}
	}
	var res Resolution
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		res = r.ResolveIdent(f, e)
	case *ast.SelectorExpr:
		res = r.ResolveSelector(f, e)
	default:
		return "", false
	}
	if !res.IsResolved() || res.Object.Recv != "" {
		return "", false
	}
	if entry, ok := g.decls[res.Object.Pkg+"."+res.Object.Name]; ok && entry.kind == declConst && entry.hasConstStr {
		return entry.constStr, true
	}
	if f.IsTest && res.Object.Pkg == f.ownPkgPath() {
		if entry, ok := g.testDecls[f.Pkg+"\x00"+f.PkgName+"."+res.Object.Name]; ok && entry.kind == declConst && entry.hasConstStr {
			return entry.constStr, true
		}
	}
	return "", false
}

func (r *Run) resolveTargetCall(f *GoFile, call *ast.CallExpr, fun ast.Expr, cov FileCoverage, allowMethod bool, wantPkgs map[string]bool) Resolution {
	if cov == CoverageTypedUpFront {
		return r.Corpus.Types().resolveCall(f, call)
	}
	switch fn := fun.(type) {
	case *ast.SelectorExpr:
		res := f.resolveTargetSelectorSyntactic(fn, allowMethod, wantPkgs, true)
		if res.IsUnresolved() && cov == CoverageTypedOnDemand {
			return r.Corpus.Types().resolveCall(f, call)
		}
		return res
	case *ast.Ident:
		res := f.resolveTargetIdentSyntactic(fn, wantPkgs, true)
		if res.IsUnresolved() && cov == CoverageTypedOnDemand {
			return r.Corpus.Types().resolveCall(f, call)
		}
		return res
	default:
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: callKeyPos(call)}
	}
}

func (r *Run) resolveTargetSelector(f *GoFile, sel *ast.SelectorExpr, cov FileCoverage, allowMethod bool, wantPkgs map[string]bool) Resolution {
	if cov == CoverageTypedUpFront {
		return r.Corpus.Types().resolveSelector(f, sel)
	}
	res := f.resolveTargetSelectorSyntactic(sel, allowMethod, wantPkgs, false)
	if res.IsUnresolved() && cov == CoverageTypedOnDemand {
		return r.Corpus.Types().resolveSelector(f, sel)
	}
	return res
}

func (r *Run) resolveTargetIdent(f *GoFile, id *ast.Ident, cov FileCoverage, wantPkgs map[string]bool) Resolution {
	if len(wantPkgs) == 0 {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: id.Pos()}
	}
	if cov == CoverageTypedUpFront {
		return r.Corpus.Types().resolveIdent(f, id)
	}
	res := f.resolveTargetIdentSyntactic(id, wantPkgs, false)
	if res.IsUnresolved() && cov == CoverageTypedOnDemand {
		return r.Corpus.Types().resolveIdent(f, id)
	}
	return res
}

func (f *GoFile) resolveTargetSelectorSyntactic(sel *ast.SelectorExpr, allowMethod bool, wantPkgs map[string]bool, inCall bool) Resolution {
	pos := sel.Sel.Pos()
	id, isIdent := ast.Unparen(sel.X).(*ast.Ident)
	if !isIdent {
		if allowMethod {
			return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
		}
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
	imports, hasUnknown := f.resolvedImports()
	if importPath, isImport := imports[id.Name]; isImport {
		if !wantPkgs[importPath] {
			if !allowMethod {
				return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
			}
			shadowed, found := f.synIndex().isShadowed(sel.Pos(), id.Name)
			if found && !shadowed {
				return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
			}
			return Resolution{Kind: Unresolved, Reason: ReasonShadowedQualifier, Pos: pos}
		}
		return f.resolveSelEntry(selEntry{
			selPos:  pos,
			xPos:    sel.Pos(),
			xIdent:  id.Name,
			selName: sel.Sel.Name,
		}, inCall)
	}
	if allowMethod {
		return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
	}
	if hasUnknown {
		for p := range wantPkgs {
			if p != "" && f.Imports(p) {
				return Resolution{Kind: Unresolved, Reason: ReasonUnknownImportName, Pos: pos}
			}
		}
	}
	return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
}

func (f *GoFile) resolveTargetIdentSyntactic(id *ast.Ident, wantPkgs map[string]bool, inCall bool) Resolution {
	pos := id.Pos()
	if len(wantPkgs) == 0 {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
	if !inCall {
		idx := f.synIndex()
		role, ok := idx.roles[pos]
		if !ok {
			return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
		}
		if role == roleNonUse || role == roleSelectorSel {
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		}
	}
	ownPkg := f.ownPkgPath()
	canMatch := wantPkgs[ownPkg] || wantPkgs[""]
	if !canMatch && len(f.dots) > 0 {
		for p := range wantPkgs {
			if p != "" && f.DotImports(p) {
				canMatch = true
				break
			}
		}
	}
	if !canMatch {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
	if len(f.dots) > 0 {
		return Resolution{Kind: Unresolved, Reason: ReasonDotImport, Pos: pos}
	}
	if !inCall {
		if role := f.synIndex().roles[pos]; role == roleCompositeKey {
			return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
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
	if res.IsUnresolved() && (res.Reason == ReasonShadowedQualifier || res.Reason == ReasonUnknownImportName) {
		return true
	}
	return false
}
