package snib

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

// ResolutionKind classifies what a reference resolves to.
type ResolutionKind uint8

const (
	// Resolved means the reference resolved to a package-level declaration or method.
	Resolved ResolutionKind = iota + 1
	// NotAReference means the syntax does not refer to a package-level declaration
	// or method (for example a local variable, type conversion, builtin, or dynamic call).
	NotAReference
	// Unresolved means resolution could not establish an identity from evidence.
	Unresolved
)

func (k ResolutionKind) String() string {
	switch k {
	case Resolved:
		return "resolved"
	case NotAReference:
		return "not a reference"
	case Unresolved:
		return "unresolved"
	default:
		return fmt.Sprintf("ResolutionKind(%d)", k)
	}
}

// NotRefKind classifies why a syntax node is NotAReference.
type NotRefKind uint8

const (
	NotRefOther NotRefKind = iota
	NotRefConversion
	NotRefBuiltin
	NotRefDynamicCall
	NotRefLocal
)

func (k NotRefKind) String() string {
	switch k {
	case NotRefOther:
		return "other"
	case NotRefConversion:
		return "conversion"
	case NotRefBuiltin:
		return "builtin"
	case NotRefDynamicCall:
		return "dynamic call"
	case NotRefLocal:
		return "local"
	default:
		return fmt.Sprintf("NotRefKind(%d)", k)
	}
}

// UnresolvedReason is the closed set of reasons resolution failed to establish
// an identity from evidence.
type UnresolvedReason uint8

const (
	ReasonNone UnresolvedReason = iota
	// ReasonShadowedQualifier means a syntactic file has a binding of the
	// qualifier name in the enclosing top-level declaration.
	ReasonShadowedQualifier
	// ReasonUnknownImportName means a syntactic file's import has no known
	// package name from the corpus or toolchain listing.
	ReasonUnknownImportName
	// ReasonDotImport means a syntactic file with a dot import contains an
	// unqualified identifier that syntax cannot attribute.
	ReasonDotImport
	// ReasonCgoTypeError means a cgo package had type errors affecting the
	// expression.
	ReasonCgoTypeError
	// ReasonMissingTypeInfo means a typed file had no type-checker entry for
	// the expression.
	ReasonMissingTypeInfo
	// ReasonTypesRequired means syntactic evidence alone cannot answer the
	// question (for example a method call, a composite-literal key, or an
	// unqualified identifier not declared in the package or predeclared).
	ReasonTypesRequired
)

func (r UnresolvedReason) String() string {
	switch r {
	case ReasonNone:
		return ""
	case ReasonShadowedQualifier:
		return "shadowed qualifier"
	case ReasonUnknownImportName:
		return "unknown import package name"
	case ReasonDotImport:
		return "unqualified identifier in file with dot import"
	case ReasonCgoTypeError:
		return "cgo type error"
	case ReasonMissingTypeInfo:
		return "missing type information"
	case ReasonTypesRequired:
		return "types required"
	default:
		return fmt.Sprintf("UnresolvedReason(%d)", r)
	}
}

// ObjectKind classifies a resolved package-level declaration or method.
type ObjectKind uint8

const (
	ObjUnknown ObjectKind = iota
	ObjFunc
	ObjMethod
	ObjVar
	ObjConst
	ObjType
)

func (k ObjectKind) String() string {
	switch k {
	case ObjUnknown:
		return "unknown"
	case ObjFunc:
		return "func"
	case ObjMethod:
		return "method"
	case ObjVar:
		return "var"
	case ObjConst:
		return "const"
	case ObjType:
		return "type"
	default:
		return fmt.Sprintf("ObjectKind(%d)", k)
	}
}

// Identity uniquely identifies a Go package-level declaration or method by
// canonical source import path, receiver type name (non-empty for methods),
// and name. Comparable directly with ==.
type Identity struct {
	Pkg  string
	Recv string
	Name string
}

// Is reports whether id is a package-level declaration named name in pkg.
// It never matches a method (which always has a non-empty Recv).
func (id Identity) Is(pkg, name string) bool {
	return id.Recv == "" && id.Pkg == pkg && id.Name == name
}

// IsMethod reports whether id is a method named name on receiver type recv in pkg.
func (id Identity) IsMethod(pkg, recv, name string) bool {
	return id.Recv != "" && id.Pkg == pkg && id.Recv == recv && id.Name == name
}

// String renders id as "pkg.Name" or "(pkg.Recv).Name".
func (id Identity) String() string {
	if id.Recv != "" {
		if id.Pkg == "" {
			return "(" + id.Recv + ")." + id.Name
		}
		return "(" + id.Pkg + "." + id.Recv + ")." + id.Name
	}
	if id.Pkg == "" {
		return id.Name
	}
	return id.Pkg + "." + id.Name
}

// IdentityOf converts a package-level declaration or method types.Object to its
// canonical Identity and ObjectKind. Locals, parameters, results, struct fields,
// blank declarations, package-level init functions, and methods on receivers with
// no package-level name (unnamed interfaces or function-local types) have no
// Identity and return (Identity{}, ObjUnknown, false).
func IdentityOf(obj types.Object) (Identity, ObjectKind, bool) {
	if obj == nil {
		return Identity{}, ObjUnknown, false
	}
	pkgPathOf := func(o types.Object) string {
		if p := o.Pkg(); p != nil {
			return p.Path()
		}
		return ""
	}
	switch o := obj.(type) {
	case *types.Func:
		if o == nil || o.Name() == "_" {
			return Identity{}, ObjUnknown, false
		}
		sig, _ := o.Type().(*types.Signature)
		if sig != nil && sig.Recv() != nil {
			recv, ok := receiverTypeName(sig.Recv().Type())
			if !ok {
				return Identity{}, ObjUnknown, false
			}
			return Identity{
				Pkg:  pkgPathOf(o),
				Recv: recv,
				Name: o.Name(),
			}, ObjMethod, true
		}
		if o.Name() == "init" {
			return Identity{}, ObjUnknown, false
		}
		if isPackageScope(o) {
			return Identity{
				Pkg:  pkgPathOf(o),
				Name: o.Name(),
			}, ObjFunc, true
		}
		return Identity{}, ObjUnknown, false
	case *types.Var:
		if o == nil || o.Name() == "_" {
			return Identity{}, ObjUnknown, false
		}
		if isPackageScope(o) && !o.IsField() {
			return Identity{
				Pkg:  pkgPathOf(o),
				Name: o.Name(),
			}, ObjVar, true
		}
		return Identity{}, ObjUnknown, false
	case *types.Const:
		if o == nil || o.Name() == "_" {
			return Identity{}, ObjUnknown, false
		}
		if isPackageScope(o) {
			return Identity{
				Pkg:  pkgPathOf(o),
				Name: o.Name(),
			}, ObjConst, true
		}
		return Identity{}, ObjUnknown, false
	case *types.TypeName:
		if o == nil || o.Name() == "_" {
			return Identity{}, ObjUnknown, false
		}
		if isPackageScope(o) {
			return Identity{
				Pkg:  pkgPathOf(o),
				Name: o.Name(),
			}, ObjType, true
		}
		return Identity{}, ObjUnknown, false
	case *types.Builtin:
		if o != nil && o.Pkg() != nil && o.Name() != "_" {
			return Identity{
				Pkg:  o.Pkg().Path(),
				Name: o.Name(),
			}, ObjFunc, true
		}
		return Identity{}, ObjUnknown, false
	default:
		return Identity{}, ObjUnknown, false
	}
}

func isPackageScope(obj types.Object) bool {
	p := obj.Pkg()
	if p == nil {
		// Universe-scope types/objects such as error have nil Pkg and live in types.Universe.
		return obj.Parent() == types.Universe
	}
	return obj.Parent() == p.Scope()
}

func receiverTypeName(t types.Type) (string, bool) {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok {
		return "", false
	}
	obj := named.Obj()
	if obj == nil || !isPackageScope(obj) {
		return "", false
	}
	return obj.Name(), true
}

// Resolution is the three-state result of resolving a reference.
type Resolution struct {
	Kind    ResolutionKind
	Object  Identity
	ObjKind ObjectKind
	NotRef  NotRefKind
	Reason  UnresolvedReason
	Detail  string
	Pos     token.Pos
}

// IsResolved reports whether r resolved to a declared object.
func (r Resolution) IsResolved() bool { return r.Kind == Resolved }

// IsUnresolved reports whether r could not be resolved from evidence.
func (r Resolution) IsUnresolved() bool { return r.Kind == Unresolved }

// IsDynamicCall reports whether r is a call through a function value (variable,
// parameter, field, literal, or call result).
func (r Resolution) IsDynamicCall() bool {
	return r.Kind == NotAReference && r.NotRef == NotRefDynamicCall
}

// String renders r for diagnostics.
func (r Resolution) String() string {
	switch r.Kind {
	case Resolved:
		return r.Object.String()
	case NotAReference:
		return "not a reference (" + r.NotRef.String() + ")"
	case Unresolved:
		if r.Detail != "" {
			return "unresolved (" + r.Reason.String() + ": " + r.Detail + ")"
		}
		return "unresolved (" + r.Reason.String() + ")"
	default:
		return "invalid resolution"
	}
}

// FileCoverage states whether a GoFile is covered by the type checker and why
// if it is not.
type FileCoverage uint8

const (
	CoverageTypedUpFront FileCoverage = iota + 1
	CoverageTypedOnDemand
	CoverageBuildConstraint
	CoverageExcludedLayout
	CoverageNotListed
)

func (c FileCoverage) String() string {
	switch c {
	case CoverageTypedUpFront:
		return "typed up front"
	case CoverageTypedOnDemand:
		return "typed on demand"
	case CoverageBuildConstraint:
		return "excluded by build constraint"
	case CoverageExcludedLayout:
		return "excluded by layout"
	case CoverageNotListed:
		return "not listed by toolchain"
	default:
		return fmt.Sprintf("FileCoverage(%d)", c)
	}
}

// resolveIdent resolves an identifier use through the package's type information.
func (p *TypedPackage) resolveIdent(id *ast.Ident) Resolution {
	if id == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	if p == nil || p.Info == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: id.Pos()}
	}
	if p.cgoIdents[id] {
		return Resolution{
			Kind:   Resolved,
			Object: Identity{Pkg: "C", Name: id.Name},
			Pos:    id.Pos(),
		}
	}
	// Check Uses before Defs so embedded struct fields (present in both) resolve
	// to the embedded type.
	if obj, ok := p.Info.Uses[id]; ok {
		if obj == nil {
			return p.unresolvedFor(id.Pos(), id.Pos(), id.End())
		}
		switch o := obj.(type) {
		case *types.Builtin:
			if ident, okind, ok := IdentityOf(o); ok {
				return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: id.Pos()}
			}
			return Resolution{Kind: NotAReference, NotRef: NotRefBuiltin, Pos: id.Pos()}
		case *types.PkgName:
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: id.Pos()}
		case *types.Var:
			if o.IsField() {
				return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: id.Pos()}
			}
			if ident, okind, ok := IdentityOf(o); ok {
				return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: id.Pos()}
			}
			return Resolution{Kind: NotAReference, NotRef: NotRefLocal, Pos: id.Pos()}
		case *types.Func, *types.Const, *types.TypeName:
			if ident, okind, ok := IdentityOf(o); ok {
				return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: id.Pos()}
			}
			return Resolution{Kind: NotAReference, NotRef: NotRefLocal, Pos: id.Pos()}
		default:
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: id.Pos()}
		}
	}
	if _, inDefs := p.Info.Defs[id]; inDefs {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: id.Pos()}
	}
	for _, sf := range p.syntax {
		if sf.Name == id {
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: id.Pos()}
		}
	}
	return p.unresolvedFor(id.Pos(), id.Pos(), id.End())
}

// resolveSelector resolves a selector expression through the package's type information.
// Its position is sel.Sel.Pos() so chained selectors have distinct positions.
func (p *TypedPackage) resolveSelector(sel *ast.SelectorExpr) Resolution {
	if sel == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	pos := sel.Sel.Pos()
	if p == nil || p.Info == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: pos}
	}
	if p.isCgoSelector(sel) {
		return Resolution{
			Kind:   Resolved,
			Object: Identity{Pkg: "C", Name: sel.Sel.Name},
			Pos:    pos,
		}
	}
	if s, ok := p.Info.Selections[sel]; ok {
		switch s.Kind() {
		case types.MethodVal, types.MethodExpr:
			if ident, okind, ok := IdentityOf(s.Obj()); ok {
				return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: pos}
			}
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		case types.FieldVal:
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		}
	}
	if obj, ok := p.Info.Uses[sel.Sel]; ok && obj != nil {
		if b, isBuiltin := obj.(*types.Builtin); isBuiltin {
			if ident, okind, ok := IdentityOf(b); ok {
				return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: pos}
			}
			return Resolution{Kind: NotAReference, NotRef: NotRefBuiltin, Pos: pos}
		}
		if ident, okind, ok := IdentityOf(obj); ok {
			return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: pos}
		}
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
	return p.unresolvedFor(pos, sel.Pos(), sel.End())
}

// resolveCall resolves the callee of a call expression through the package's type information.
// Its position is the callee identifier (Sel.Pos() for a selector, ident.Pos() for a plain call,
// or call.Lparen when there is no callee identifier) so chained calls have distinct positions.
func (p *TypedPackage) resolveCall(call *ast.CallExpr) Resolution {
	if call == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	fun := ast.Unparen(call.Fun)
	pos := callPos(call, fun)
	if p == nil || p.Info == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: pos}
	}
	if tv, ok := p.Info.Types[fun]; ok && tv.IsType() {
		return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
	}
	if idx, ok := fun.(*ast.IndexExpr); ok {
		fun = ast.Unparen(idx.X)
	}
	if idx, ok := fun.(*ast.IndexListExpr); ok {
		fun = ast.Unparen(idx.X)
	}
	pos = callPos(call, fun)
	if tv, ok := p.Info.Types[fun]; ok && tv.IsType() {
		return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
	}
	switch f := fun.(type) {
	case *ast.Ident:
		obj, ok := p.Info.Uses[f]
		if !ok || obj == nil {
			return p.unresolvedFor(pos, call.Pos(), call.End())
		}
		switch o := obj.(type) {
		case *types.Builtin:
			if ident, okind, ok := IdentityOf(o); ok {
				return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: pos}
			}
			return Resolution{Kind: NotAReference, NotRef: NotRefBuiltin, Pos: pos}
		case *types.TypeName:
			return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
		case *types.Func:
			if ident, okind, ok := IdentityOf(o); ok {
				return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: pos}
			}
			return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
		case *types.Var:
			if p.hasInvalidType(o.Type()) {
				return p.unresolvedFor(pos, call.Pos(), call.End())
			}
			return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
		default:
			return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
		}
	case *ast.SelectorExpr:
		if p.isCgoSelector(f) {
			return Resolution{
				Kind:   Resolved,
				Object: Identity{Pkg: "C", Name: f.Sel.Name},
				Pos:    pos,
			}
		}
		if s, ok := p.Info.Selections[f]; ok {
			switch s.Kind() {
			case types.MethodVal, types.MethodExpr:
				if ident, okind, ok := IdentityOf(s.Obj()); ok {
					return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: pos}
				}
				return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
			case types.FieldVal:
				if p.hasInvalidType(s.Obj().Type()) {
					return p.unresolvedFor(pos, call.Pos(), call.End())
				}
				return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
			}
		}
		if obj, ok := p.Info.Uses[f.Sel]; ok && obj != nil {
			switch o := obj.(type) {
			case *types.Builtin:
				if ident, okind, ok := IdentityOf(o); ok {
					return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: pos}
				}
				return Resolution{Kind: NotAReference, NotRef: NotRefBuiltin, Pos: pos}
			case *types.Func:
				if ident, okind, ok := IdentityOf(o); ok {
					return Resolution{Kind: Resolved, Object: ident, ObjKind: okind, Pos: pos}
				}
				return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
			case *types.TypeName:
				return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
			case *types.Var:
				if p.hasInvalidType(o.Type()) {
					return p.unresolvedFor(pos, call.Pos(), call.End())
				}
				return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
			}
		}
		return p.unresolvedFor(pos, call.Pos(), call.End())
	default:
		if tv, ok := p.Info.Types[fun]; ok && p.hasInvalidType(tv.Type) {
			return p.unresolvedFor(pos, call.Pos(), call.End())
		}
		return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
	}
}

func callPos(call *ast.CallExpr, fun ast.Expr) token.Pos {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Pos()
	case *ast.SelectorExpr:
		return f.Sel.Pos()
	default:
		return call.Lparen
	}
}

func callKeyPos(call *ast.CallExpr) token.Pos {
	fun := ast.Unparen(call.Fun)
	if idx, ok := fun.(*ast.IndexExpr); ok {
		fun = ast.Unparen(idx.X)
	}
	if idx, ok := fun.(*ast.IndexListExpr); ok {
		fun = ast.Unparen(idx.X)
	}
	return callPos(call, fun)
}

type exprSpan struct {
	pos token.Pos
	end token.Pos
}

type onDemandFileIndex struct {
	idents     map[token.Pos]Resolution
	selectors  map[token.Pos]Resolution
	calls      map[token.Pos]Resolution
	constStrs  map[exprSpan]string
	constUnres map[exprSpan]Resolution
	typeErrors []string
}

func buildOnDemandFileIndex(tp *TypedPackage, sf *ast.File) *onDemandFileIndex {
	idx := &onDemandFileIndex{
		idents:     map[token.Pos]Resolution{},
		selectors:  map[token.Pos]Resolution{},
		calls:      map[token.Pos]Resolution{},
		constStrs:  map[exprSpan]string{},
		constUnres: map[exprSpan]Resolution{},
		typeErrors: tp.TypeErrors(),
	}
	ast.Inspect(sf, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.Ident:
			idx.idents[node.Pos()] = tp.resolveIdent(node)
		case *ast.SelectorExpr:
			idx.selectors[node.Sel.Pos()] = tp.resolveSelector(node)
		case *ast.CallExpr:
			idx.calls[callKeyPos(node)] = tp.resolveCall(node)
		}
		if expr, ok := n.(ast.Expr); ok && tp.Info != nil {
			span := exprSpan{pos: expr.Pos(), end: expr.End()}
			if tv, ok := tp.Info.Types[expr]; ok && tv.Type != nil && tv.Type != types.Typ[types.Invalid] {
				if tv.Value != nil && tv.Value.Kind() == constant.String {
					idx.constStrs[span] = constant.StringVal(tv.Value)
				}
			} else if tp.hasCgo {
				idx.constUnres[span] = tp.unresolvedFor(expr.Pos(), expr.Pos(), expr.End())
			}
		}
		return true
	})
	return idx
}

func (p *Program) constString(f *GoFile, expr ast.Expr) (string, bool, Resolution) {
	if p == nil || f == nil || expr == nil {
		return "", false, Resolution{}
	}
	if tp, ok := p.byFile[f]; ok {
		if tp.Info == nil {
			return "", false, Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: expr.Pos()}
		}
		v, ok, known := typedConstString(tp.Info, expr)
		if !known && tp.hasCgo {
			return "", false, tp.unresolvedFor(expr.Pos(), expr.Pos(), expr.End())
		}
		return v, ok, Resolution{}
	}
	idx, skipReason := p.onDemandIndex(f)
	if idx == nil {
		return "", false, Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Detail: skipReason, Pos: expr.Pos()}
	}
	span := exprSpan{pos: expr.Pos(), end: expr.End()}
	if v, ok := idx.constStrs[span]; ok {
		return v, true, Resolution{}
	}
	if unres, ok := idx.constUnres[span]; ok {
		return "", false, unres
	}
	if unp := ast.Unparen(expr); unp != expr {
		unpSpan := exprSpan{pos: unp.Pos(), end: unp.End()}
		if v, ok := idx.constStrs[unpSpan]; ok {
			return v, true, Resolution{}
		}
		if unres, ok := idx.constUnres[unpSpan]; ok {
			return "", false, unres
		}
	}
	return "", false, Resolution{}
}

// TypeErrors returns any type-checker errors recorded for f's package (for cgo
// packages), in deterministic order. For an on-demand file, this triggers
// on-demand checking of f's unit if needed.
func (p *Program) TypeErrors(f *GoFile) []string {
	if p == nil || f == nil {
		return nil
	}
	if tp, ok := p.byFile[f]; ok {
		return tp.TypeErrors()
	}
	idx, _ := p.onDemandIndex(f)
	if idx == nil || len(idx.typeErrors) == 0 {
		return nil
	}
	out := make([]string, len(idx.typeErrors))
	copy(out, idx.typeErrors)
	return out
}

// resolveIdent resolves an identifier use in f through the program's type
// information, type-checking f's unit on demand if f was not loaded up front.
func (p *Program) resolveIdent(f *GoFile, id *ast.Ident) Resolution {
	if id == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	if p == nil || f == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: id.Pos()}
	}
	if tp, ok := p.byFile[f]; ok {
		return tp.resolveIdent(id)
	}
	idx, skipReason := p.onDemandIndex(f)
	if idx == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Detail: skipReason, Pos: id.Pos()}
	}
	if res, ok := idx.idents[id.Pos()]; ok {
		return res
	}
	return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: id.Pos()}
}

// resolveSelector resolves a selector expression in f through the program's
// type information, type-checking f's unit on demand if f was not loaded up front.
func (p *Program) resolveSelector(f *GoFile, sel *ast.SelectorExpr) Resolution {
	if sel == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	pos := sel.Sel.Pos()
	if p == nil || f == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: pos}
	}
	if tp, ok := p.byFile[f]; ok {
		return tp.resolveSelector(sel)
	}
	idx, skipReason := p.onDemandIndex(f)
	if idx == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Detail: skipReason, Pos: pos}
	}
	if res, ok := idx.selectors[pos]; ok {
		return res
	}
	return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: pos}
}

// resolveCall resolves the callee of call in f through the program's type
// information, type-checking f's unit on demand if f was not loaded up front.
func (p *Program) resolveCall(f *GoFile, call *ast.CallExpr) Resolution {
	if call == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	keyPos := callKeyPos(call)
	if p == nil || f == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: keyPos}
	}
	if tp, ok := p.byFile[f]; ok {
		return tp.resolveCall(call)
	}
	idx, skipReason := p.onDemandIndex(f)
	if idx == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Detail: skipReason, Pos: keyPos}
	}
	if res, ok := idx.calls[keyPos]; ok {
		return res
	}
	return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: keyPos}
}

// ResolveIdent resolves an identifier use in f and records any unresolved
// resolution on r.
func (r *Run) ResolveIdent(f *GoFile, id *ast.Ident) Resolution {
	res := r.Corpus.resolveIdent(f, id)
	r.recordUnresolved(res)
	return res
}

// ResolveSelector resolves a selector expression in f and records any
// unresolved resolution on r.
func (r *Run) ResolveSelector(f *GoFile, sel *ast.SelectorExpr) Resolution {
	res := r.Corpus.resolveSelector(f, sel)
	r.recordUnresolved(res)
	return res
}

// ResolveCall resolves the callee of call in f and records any unresolved
// resolution on r.
func (r *Run) ResolveCall(f *GoFile, call *ast.CallExpr) Resolution {
	res := r.Corpus.resolveCall(f, call)
	r.recordUnresolved(res)
	return res
}

func (c *Corpus) resolveIdent(f *GoFile, id *ast.Ident) Resolution {
	if id == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	if c == nil || f == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: id.Pos()}
	}
	cov := c.Go().FileCoverage(f)
	if cov == CoverageTypedUpFront {
		return c.Types().resolveIdent(f, id)
	}
	res := f.resolveIdentSyntactic(id)
	if res.IsUnresolved() && cov == CoverageTypedOnDemand {
		return c.Types().resolveIdent(f, id)
	}
	return res
}

func (c *Corpus) resolveSelector(f *GoFile, sel *ast.SelectorExpr) Resolution {
	if sel == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	if c == nil || f == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: sel.Sel.Pos()}
	}
	cov := c.Go().FileCoverage(f)
	if cov == CoverageTypedUpFront {
		return c.Types().resolveSelector(f, sel)
	}
	res := f.resolveSelectorSyntactic(sel)
	if res.IsUnresolved() && cov == CoverageTypedOnDemand {
		return c.Types().resolveSelector(f, sel)
	}
	return res
}

func (c *Corpus) resolveCall(f *GoFile, call *ast.CallExpr) Resolution {
	if call == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	if c == nil || f == nil {
		return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: callKeyPos(call)}
	}
	cov := c.Go().FileCoverage(f)
	if cov == CoverageTypedUpFront {
		return c.Types().resolveCall(f, call)
	}
	res := f.resolveCallSyntactic(call)
	if res.IsUnresolved() && cov == CoverageTypedOnDemand {
		return c.Types().resolveCall(f, call)
	}
	return res
}

func indexCgoIdents(files []*ast.File, info *types.Info) map[*ast.Ident]bool {
	var out map[*ast.Ident]bool
	for _, sf := range files {
		ast.Inspect(sf, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			pkgName, ok := info.Uses[id].(*types.PkgName)
			if ok && pkgName.Imported() != nil && pkgName.Imported().Path() == "C" {
				if out == nil {
					out = map[*ast.Ident]bool{}
				}
				out[sel.Sel] = true
			}
			return true
		})
	}
	return out
}

func (p *TypedPackage) isCgoSelector(sel *ast.SelectorExpr) bool {
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	pkgName, ok := p.Info.Uses[id].(*types.PkgName)
	return ok && pkgName.Imported() != nil && pkgName.Imported().Path() == "C"
}

func (p *TypedPackage) hasInvalidType(t types.Type) bool {
	return t == nil || t == types.Typ[types.Invalid]
}

func (p *TypedPackage) unresolvedFor(pos, start, end token.Pos) Resolution {
	if p.hasCgo {
		return Resolution{
			Kind:   Unresolved,
			Reason: ReasonCgoTypeError,
			Detail: p.cgoErrorFor(start, end),
			Pos:    pos,
		}
	}
	return Resolution{Kind: Unresolved, Reason: ReasonMissingTypeInfo, Pos: pos}
}

func (p *TypedPackage) cgoErrorFor(start, end token.Pos) string {
	if len(p.cgoErrs) == 0 {
		return ""
	}
	if start.IsValid() && end.IsValid() {
		for _, e := range p.cgoErrs {
			if e.pos.IsValid() && start <= e.pos && e.pos < end {
				return e.msg
			}
		}
	}
	if len(p.cgoErrs) == 1 {
		return "1 type error in cgo package (see TypeErrors)"
	}
	return fmt.Sprintf("%d type errors in cgo package (see TypeErrors)", len(p.cgoErrs))
}
