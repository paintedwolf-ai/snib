package snib

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"sort"
	"strings"
)

// resolutionKind classifies what a reference resolves to.
type resolutionKind uint8

const (
	// Resolved means the reference resolved to a package-level declaration or method.
	resolved resolutionKind = iota + 1
	// NotAReference means the syntax does not refer to a package-level declaration
	// or method (for example a local variable, type conversion, builtin, or dynamic call).
	notAReference
	// Unresolved means resolution could not establish an identity from evidence.
	unresolved
)

func (k resolutionKind) String() string {
	switch k {
	case resolved:
		return "resolved"
	case notAReference:
		return "not a reference"
	case unresolved:
		return "unresolved"
	default:
		return fmt.Sprintf("ResolutionKind(%d)", k)
	}
}

// notRefKind classifies why a syntax node is NotAReference.
type notRefKind uint8

const (
	notRefOther notRefKind = iota
	notRefConversion
	notRefBuiltin
	notRefDynamicCall
	notRefLocal
)

func (k notRefKind) String() string {
	switch k {
	case notRefOther:
		return "other"
	case notRefConversion:
		return "conversion"
	case notRefBuiltin:
		return "builtin"
	case notRefDynamicCall:
		return "dynamic call"
	case notRefLocal:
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
	// reasonShadowedQualifier means a syntactic file has a binding of the
	// qualifier name in the enclosing top-level declaration.
	ReasonShadowedQualifier
	// reasonUnknownImportName means a syntactic file's import has no known
	// package name from the corpus or toolchain listing.
	ReasonUnknownImportName
	// reasonDotImport means a syntactic file with a dot import contains an
	// unqualified identifier that syntax cannot attribute.
	ReasonDotImport
	// reasonCgoTypeError means a cgo package had type errors affecting the
	// expression.
	ReasonCgoTypeError
	// reasonMissingTypeInfo means a typed file had no type-checker entry for
	// the expression.
	ReasonMissingTypeInfo
	// ReasonTypesRequired means syntactic evidence alone cannot answer the
	// question (for example a method call, a composite-literal key, or an
	// unqualified identifier not declared in the package or predeclared).
	ReasonTypesRequired
	// ReasonUnresolvedEvidence means an evidence query could not establish
	// complete items from the Go source (for example a non-constant value,
	// unkeyed struct literal, or post-initialization mutation).
	ReasonUnresolvedEvidence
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
	case ReasonUnresolvedEvidence:
		return "unresolved evidence"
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
	kind    resolutionKind
	Object  Identity
	objKind ObjectKind
	notRef  notRefKind
	builtin string
	reason  UnresolvedReason
	detail  string
	pos     token.Pos
}

// IsResolved reports whether r resolved to a declared object.
func (r Resolution) IsResolved() bool { return r.kind == resolved }

// IsUnresolved reports whether r could not be resolved from evidence.
func (r Resolution) IsUnresolved() bool { return r.kind == unresolved }

// IsNotReference reports a local name, builtin, conversion or other expression
// that does not refer to a package-level declaration or method.
func (r Resolution) IsNotReference() bool { return r.kind == notAReference }

// Builtin returns the predeclared function name when resolution proves it.
func (r Resolution) Builtin() (name string, ok bool) {
	if !r.IsNotReference() || r.notRef != notRefBuiltin {
		return "", false
	}
	return r.builtin, true
}

// IsDynamicCall reports whether r is a call through a function value (variable,
// parameter, field, literal, or call result).
func (r Resolution) IsDynamicCall() bool {
	return r.kind == notAReference && r.notRef == notRefDynamicCall
}

// Pos returns the token position of the resolved symbol or callee identifier.
func (r Resolution) Pos() token.Pos { return r.pos }

// String renders r for diagnostics.
func (r Resolution) String() string {
	switch r.kind {
	case resolved:
		return r.Object.String()
	case notAReference:
		return "not a reference (" + r.notRef.String() + ")"
	case unresolved:
		if r.detail != "" {
			return "unresolved (" + r.reason.String() + ": " + r.detail + ")"
		}
		return "unresolved (" + r.reason.String() + ")"
	default:
		return "invalid resolution"
	}
}

// fileCoverage states whether a GoFile is covered by the type checker and why
// if it is not.
type fileCoverage uint8

const (
	coverageTypedUpFront fileCoverage = iota + 1
	coverageTypedOnDemand
	coverageBuildConstraint
	coverageExcludedLayout
	coverageNotListed
)

func (c fileCoverage) String() string {
	switch c {
	case coverageTypedUpFront:
		return "typed up front"
	case coverageTypedOnDemand:
		return "typed on demand"
	case coverageBuildConstraint:
		return "excluded by build constraint"
	case coverageExcludedLayout:
		return "excluded by layout"
	case coverageNotListed:
		return "not listed by toolchain"
	default:
		return fmt.Sprintf("FileCoverage(%d)", c)
	}
}

// resolveIdent resolves an identifier use through the package's type information.
func (p *TypedPackage) resolveIdent(id *ast.Ident) Resolution {
	if id == nil {
		return Resolution{kind: notAReference, notRef: notRefOther}
	}
	if p == nil || p.Info == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: id.Pos()}
	}
	if p.cgoIdents[id] {
		return Resolution{
			kind:   resolved,
			Object: Identity{Pkg: "C", Name: id.Name},
			pos:    id.Pos(),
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
				return Resolution{kind: resolved, Object: ident, objKind: okind, pos: id.Pos()}
			}
			return Resolution{kind: notAReference, notRef: notRefBuiltin, builtin: o.Name(), pos: id.Pos()}
		case *types.PkgName:
			return Resolution{kind: notAReference, notRef: notRefOther, pos: id.Pos()}
		case *types.Var:
			if o.IsField() {
				return Resolution{kind: notAReference, notRef: notRefOther, pos: id.Pos()}
			}
			if ident, okind, ok := IdentityOf(o); ok {
				return Resolution{kind: resolved, Object: ident, objKind: okind, pos: id.Pos()}
			}
			return Resolution{kind: notAReference, notRef: notRefLocal, pos: id.Pos()}
		case *types.Func, *types.Const, *types.TypeName:
			if ident, okind, ok := IdentityOf(o); ok {
				return Resolution{kind: resolved, Object: ident, objKind: okind, pos: id.Pos()}
			}
			return Resolution{kind: notAReference, notRef: notRefLocal, pos: id.Pos()}
		default:
			return Resolution{kind: notAReference, notRef: notRefOther, pos: id.Pos()}
		}
	}
	if _, inDefs := p.Info.Defs[id]; inDefs {
		return Resolution{kind: notAReference, notRef: notRefOther, pos: id.Pos()}
	}
	for _, sf := range p.syntax {
		if sf.Name == id {
			return Resolution{kind: notAReference, notRef: notRefOther, pos: id.Pos()}
		}
	}
	return p.unresolvedFor(id.Pos(), id.Pos(), id.End())
}

// resolveSelector resolves a selector expression through the package's type information.
// Its position is sel.Sel.Pos() so chained selectors have distinct positions.
func (p *TypedPackage) resolveSelector(sel *ast.SelectorExpr) Resolution {
	if sel == nil {
		return Resolution{kind: notAReference, notRef: notRefOther}
	}
	pos := sel.Sel.Pos()
	if p == nil || p.Info == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: pos}
	}
	if p.isCgoSelector(sel) {
		return Resolution{
			kind:   resolved,
			Object: Identity{Pkg: "C", Name: sel.Sel.Name},
			pos:    pos,
		}
	}
	if s, ok := p.Info.Selections[sel]; ok {
		switch s.Kind() {
		case types.MethodVal, types.MethodExpr:
			return resolveMethodSelection(s, pos, notRefOther)
		case types.FieldVal:
			return Resolution{kind: notAReference, notRef: notRefOther, pos: pos}
		}
	}
	if obj, ok := p.Info.Uses[sel.Sel]; ok && obj != nil {
		if b, isBuiltin := obj.(*types.Builtin); isBuiltin {
			if ident, okind, ok := IdentityOf(b); ok {
				return Resolution{kind: resolved, Object: ident, objKind: okind, pos: pos}
			}
			return Resolution{kind: notAReference, notRef: notRefBuiltin, builtin: b.Name(), pos: pos}
		}
		if ident, okind, ok := IdentityOf(obj); ok {
			return Resolution{kind: resolved, Object: ident, objKind: okind, pos: pos}
		}
		return Resolution{kind: notAReference, notRef: notRefOther, pos: pos}
	}
	return p.unresolvedFor(pos, sel.Pos(), sel.End())
}

// resolveCall resolves the callee of a call expression through the package's type information.
// Its position is the callee identifier (Sel.Pos() for a selector, ident.Pos() for a plain call,
// or call.Lparen when there is no callee identifier) so chained calls have distinct positions.
func (p *TypedPackage) resolveCall(call *ast.CallExpr) Resolution {
	if call == nil {
		return Resolution{kind: notAReference, notRef: notRefOther}
	}
	fun := ast.Unparen(call.Fun)
	pos := callPos(call, fun)
	if p == nil || p.Info == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: pos}
	}
	if tv, ok := p.Info.Types[fun]; ok && tv.IsType() {
		return Resolution{kind: notAReference, notRef: notRefConversion, pos: pos}
	}
	if idx, ok := fun.(*ast.IndexExpr); ok {
		fun = ast.Unparen(idx.X)
	}
	if idx, ok := fun.(*ast.IndexListExpr); ok {
		fun = ast.Unparen(idx.X)
	}
	pos = callPos(call, fun)
	if tv, ok := p.Info.Types[fun]; ok && tv.IsType() {
		return Resolution{kind: notAReference, notRef: notRefConversion, pos: pos}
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
				return Resolution{kind: resolved, Object: ident, objKind: okind, pos: pos}
			}
			return Resolution{kind: notAReference, notRef: notRefBuiltin, builtin: o.Name(), pos: pos}
		case *types.TypeName:
			return Resolution{kind: notAReference, notRef: notRefConversion, pos: pos}
		case *types.Func:
			if ident, okind, ok := IdentityOf(o); ok {
				return Resolution{kind: resolved, Object: ident, objKind: okind, pos: pos}
			}
			return Resolution{kind: notAReference, notRef: notRefDynamicCall, pos: pos}
		case *types.Var:
			if p.hasInvalidType(o.Type()) {
				return p.unresolvedFor(pos, call.Pos(), call.End())
			}
			return Resolution{kind: notAReference, notRef: notRefDynamicCall, pos: pos}
		default:
			return Resolution{kind: notAReference, notRef: notRefDynamicCall, pos: pos}
		}
	case *ast.SelectorExpr:
		if p.isCgoSelector(f) {
			return Resolution{
				kind:   resolved,
				Object: Identity{Pkg: "C", Name: f.Sel.Name},
				pos:    pos,
			}
		}
		if s, ok := p.Info.Selections[f]; ok {
			switch s.Kind() {
			case types.MethodVal, types.MethodExpr:
				return resolveMethodSelection(s, pos, notRefDynamicCall)
			case types.FieldVal:
				if p.hasInvalidType(s.Obj().Type()) {
					return p.unresolvedFor(pos, call.Pos(), call.End())
				}
				return Resolution{kind: notAReference, notRef: notRefDynamicCall, pos: pos}
			}
		}
		if obj, ok := p.Info.Uses[f.Sel]; ok && obj != nil {
			switch o := obj.(type) {
			case *types.Builtin:
				if ident, okind, ok := IdentityOf(o); ok {
					return Resolution{kind: resolved, Object: ident, objKind: okind, pos: pos}
				}
				return Resolution{kind: notAReference, notRef: notRefBuiltin, builtin: o.Name(), pos: pos}
			case *types.Func:
				if ident, okind, ok := IdentityOf(o); ok {
					return Resolution{kind: resolved, Object: ident, objKind: okind, pos: pos}
				}
				return Resolution{kind: notAReference, notRef: notRefDynamicCall, pos: pos}
			case *types.TypeName:
				return Resolution{kind: notAReference, notRef: notRefConversion, pos: pos}
			case *types.Var:
				if p.hasInvalidType(o.Type()) {
					return p.unresolvedFor(pos, call.Pos(), call.End())
				}
				return Resolution{kind: notAReference, notRef: notRefDynamicCall, pos: pos}
			}
		}
		return p.unresolvedFor(pos, call.Pos(), call.End())
	default:
		if tv, ok := p.Info.Types[fun]; ok && p.hasInvalidType(tv.Type) {
			return p.unresolvedFor(pos, call.Pos(), call.End())
		}
		return Resolution{kind: notAReference, notRef: notRefDynamicCall, pos: pos}
	}
}

func resolveMethodSelection(s *types.Selection, pos token.Pos, noIDNotRef notRefKind) Resolution {
	if fn, ok := s.Obj().(*types.Func); ok {
		isIface, origins, unnamedCount := InterfaceMethodOrigins(s.Recv(), s.Index(), fn)
		if isIface {
			if len(origins) > 1 || (len(origins) == 1 && unnamedCount > 0) {
				names := make([]string, len(origins))
				for i, o := range origins {
					names[i] = o.String()
				}
				if unnamedCount > 0 {
					names = append(names, "<unnamed interface>")
				}
				return Resolution{
					kind:   unresolved,
					reason: ReasonUnresolvedEvidence,
					detail: fmt.Sprintf("ambiguous embedded interface method %s (%s)", fn.Name(), strings.Join(names, ", ")),
					pos:    pos,
				}
			}
			if len(origins) == 1 {
				return Resolution{kind: resolved, Object: origins[0], objKind: ObjMethod, pos: pos}
			}
			return Resolution{kind: notAReference, notRef: noIDNotRef, pos: pos}
		}
	}
	if ident, okind, ok := IdentityOf(s.Obj()); ok {
		return Resolution{kind: resolved, Object: ident, objKind: okind, pos: pos}
	}
	return Resolution{kind: notAReference, notRef: noIDNotRef, pos: pos}
}

// InterfaceMethodOrigins collects every explicitly declared origin of method
// when selected through an interface receiver (including through struct
// embedding of an interface along index). It matches methods by types.Func.Id
// so unexported methods from different packages do not collide, and stops
// descending into embedded interfaces when an interface explicitly declares
// the method itself.
func InterfaceMethodOrigins(recv types.Type, index []int, method *types.Func) (isIface bool, origins []Identity, unnamedCount int) {
	if method == nil {
		return false, nil, 0
	}
	t := recv
	for i := 0; i < len(index)-1; i++ {
		t = types.Unalias(t)
		if ptr, ok := t.(*types.Pointer); ok {
			t = ptr.Elem()
		}
		st, ok := t.Underlying().(*types.Struct)
		if !ok || index[i] < 0 || index[i] >= st.NumFields() {
			return false, nil, 0
		}
		t = st.Field(index[i]).Type()
	}
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	iface, ok := t.Underlying().(*types.Interface)
	if !ok {
		return false, nil, 0
	}
	targetID := method.Id()
	seenIface := map[*types.Interface]bool{}
	seenID := map[Identity]bool{}
	var walk func(*types.Interface)
	walk = func(cur *types.Interface) {
		if cur == nil || seenIface[cur] {
			return
		}
		seenIface[cur] = true
		explicitMatch := false
		for i := 0; i < cur.NumExplicitMethods(); i++ {
			m := cur.ExplicitMethod(i)
			if m.Id() != targetID {
				continue
			}
			explicitMatch = true
			if id, _, ok := IdentityOf(m); ok {
				if !seenID[id] {
					seenID[id] = true
					origins = append(origins, id)
				}
			} else {
				unnamedCount++
			}
		}
		if explicitMatch {
			return
		}
		for i := 0; i < cur.NumEmbeddeds(); i++ {
			et := types.Unalias(cur.EmbeddedType(i))
			if sub, ok := et.Underlying().(*types.Interface); ok {
				walk(sub)
			}
		}
	}
	walk(iface)
	sort.Slice(origins, func(i, j int) bool {
		return origins[i].String() < origins[j].String()
	})
	return true, origins, unnamedCount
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
		typeErrors: tp.typeErrors(),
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
			return "", false, Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: expr.Pos()}
		}
		v, ok, known := typedConstString(tp.Info, expr)
		if !known && tp.hasCgo {
			return "", false, tp.unresolvedFor(expr.Pos(), expr.Pos(), expr.End())
		}
		return v, ok, Resolution{}
	}
	idx, skipReason := p.onDemandIndex(f)
	if idx == nil {
		return "", false, Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, detail: skipReason, pos: expr.Pos()}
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

// typeErrors returns any type-checker errors recorded for f's package (for cgo
// packages), in deterministic order. For an on-demand file, this triggers
// on-demand checking of f's unit if needed.
func (p *Program) typeErrors(f *GoFile) []string {
	if p == nil || f == nil {
		return nil
	}
	if tp, ok := p.byFile[f]; ok {
		return tp.typeErrors()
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
		return Resolution{kind: notAReference, notRef: notRefOther}
	}
	if p == nil || f == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: id.Pos()}
	}
	if tp, ok := p.byFile[f]; ok {
		return tp.resolveIdent(id)
	}
	idx, skipReason := p.onDemandIndex(f)
	if idx == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, detail: skipReason, pos: id.Pos()}
	}
	if res, ok := idx.idents[id.Pos()]; ok {
		return res
	}
	return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: id.Pos()}
}

// resolveSelector resolves a selector expression in f through the program's
// type information, type-checking f's unit on demand if f was not loaded up front.
func (p *Program) resolveSelector(f *GoFile, sel *ast.SelectorExpr) Resolution {
	if sel == nil {
		return Resolution{kind: notAReference, notRef: notRefOther}
	}
	pos := sel.Sel.Pos()
	if p == nil || f == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: pos}
	}
	if tp, ok := p.byFile[f]; ok {
		return tp.resolveSelector(sel)
	}
	idx, skipReason := p.onDemandIndex(f)
	if idx == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, detail: skipReason, pos: pos}
	}
	if res, ok := idx.selectors[pos]; ok {
		return res
	}
	return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: pos}
}

// resolveCall resolves the callee of call in f through the program's type
// information, type-checking f's unit on demand if f was not loaded up front.
func (p *Program) resolveCall(f *GoFile, call *ast.CallExpr) Resolution {
	if call == nil {
		return Resolution{kind: notAReference, notRef: notRefOther}
	}
	keyPos := callKeyPos(call)
	if p == nil || f == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: keyPos}
	}
	if tp, ok := p.byFile[f]; ok {
		return tp.resolveCall(call)
	}
	idx, skipReason := p.onDemandIndex(f)
	if idx == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, detail: skipReason, pos: keyPos}
	}
	if res, ok := idx.calls[keyPos]; ok {
		return res
	}
	return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: keyPos}
}

// ResolveCallIn resolves the callee of call within a specific typed package
// (such as one from Corpus.Programs) and records any unresolved resolution on r.
func (r *Run) ResolveCallIn(tp *TypedPackage, call *ast.CallExpr) Resolution {
	res := tp.resolveCall(call)
	r.recordUnresolved(res)
	return res
}

// RecordUnresolvedIn records an unresolved finding on r for a syntax span in tp
// whose type information is missing or invalid (for example due to cgo errors).
func (r *Run) RecordUnresolvedIn(tp *TypedPackage, pos, start, end token.Pos) {
	r.recordUnresolved(tp.unresolvedFor(pos, start, end))
}

// ResolveIdent resolves an identifier use in f and records any unresolved
// Resolution on r.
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
// Resolution on r.
func (r *Run) ResolveCall(f *GoFile, call *ast.CallExpr) Resolution {
	res := r.Corpus.resolveCall(f, call)
	r.recordUnresolved(res)
	return res
}

func (c *Corpus) resolveIdent(f *GoFile, id *ast.Ident) Resolution {
	if id == nil {
		return Resolution{kind: notAReference, notRef: notRefOther}
	}
	if c == nil || f == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: id.Pos()}
	}
	cov := c.Go().fileCoverage(f)
	if cov == coverageTypedUpFront {
		return c.Types().resolveIdent(f, id)
	}
	res := f.resolveIdentSyntactic(id)
	if res.IsUnresolved() && cov == coverageTypedOnDemand {
		return c.Types().resolveIdent(f, id)
	}
	return res
}

func (c *Corpus) resolveSelector(f *GoFile, sel *ast.SelectorExpr) Resolution {
	if sel == nil {
		return Resolution{kind: notAReference, notRef: notRefOther}
	}
	if c == nil || f == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: sel.Sel.Pos()}
	}
	cov := c.Go().fileCoverage(f)
	if cov == coverageTypedUpFront {
		return c.Types().resolveSelector(f, sel)
	}
	res := f.resolveSelectorSyntactic(sel)
	if res.IsUnresolved() && cov == coverageTypedOnDemand {
		return c.Types().resolveSelector(f, sel)
	}
	return res
}

func (c *Corpus) resolveCall(f *GoFile, call *ast.CallExpr) Resolution {
	if call == nil {
		return Resolution{kind: notAReference, notRef: notRefOther}
	}
	if c == nil || f == nil {
		return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: callKeyPos(call)}
	}
	cov := c.Go().fileCoverage(f)
	if cov == coverageTypedUpFront {
		return c.Types().resolveCall(f, call)
	}
	res := f.resolveCallSyntactic(call)
	if res.IsUnresolved() && cov == coverageTypedOnDemand {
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
			kind:   unresolved,
			reason: ReasonCgoTypeError,
			detail: p.cgoErrorFor(start, end),
			pos:    pos,
		}
	}
	return Resolution{kind: unresolved, reason: ReasonMissingTypeInfo, pos: pos}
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
		return "1 type error in cgo package"
	}
	return fmt.Sprintf("%d type errors in cgo package", len(p.cgoErrs))
}
