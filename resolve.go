package snib

import (
	"fmt"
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
// canonical source import path, receiver type name (for methods on named types),
// name, and kind. Comparable directly with ==.
type Identity struct {
	Pkg  string
	Recv string
	Name string
	Kind ObjectKind
}

// Is reports whether id is a package-level declaration named name in pkg.
// It ignores Kind apart from methods (which lets C.name match without a kind)
// and never matches a method.
func (id Identity) Is(pkg, name string) bool {
	return id.Kind != ObjMethod && id.Recv == "" && id.Pkg == pkg && id.Name == name
}

// IsMethod reports whether id is a method named name on receiver type recv in pkg.
func (id Identity) IsMethod(pkg, recv, name string) bool {
	return id.Kind == ObjMethod && id.Pkg == pkg && id.Recv == recv && id.Name == name
}

// String renders id as "pkg.Name" or "(pkg.Recv).Name".
func (id Identity) String() string {
	if id.Kind == ObjMethod {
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
// canonical Identity. Locals, parameters, results, struct fields, and methods
// on receivers with no package-level name (unnamed interfaces or function-local
// types) have no Identity and return (Identity{}, false).
func IdentityOf(obj types.Object) (Identity, bool) {
	if obj == nil {
		return Identity{}, false
	}
	pkgPath := ""
	if p := obj.Pkg(); p != nil {
		pkgPath = p.Path()
	}
	switch o := obj.(type) {
	case *types.Func:
		sig, _ := o.Type().(*types.Signature)
		if sig != nil && sig.Recv() != nil {
			recv, ok := receiverTypeName(sig.Recv().Type())
			if !ok {
				return Identity{}, false
			}
			return Identity{
				Pkg:  pkgPath,
				Recv: recv,
				Name: o.Name(),
				Kind: ObjMethod,
			}, true
		}
		if isPackageScope(o) {
			return Identity{
				Pkg:  pkgPath,
				Name: o.Name(),
				Kind: ObjFunc,
			}, true
		}
		return Identity{}, false
	case *types.Var:
		if isPackageScope(o) && !o.IsField() {
			return Identity{
				Pkg:  pkgPath,
				Name: o.Name(),
				Kind: ObjVar,
			}, true
		}
		return Identity{}, false
	case *types.Const:
		if isPackageScope(o) {
			return Identity{
				Pkg:  pkgPath,
				Name: o.Name(),
				Kind: ObjConst,
			}, true
		}
		return Identity{}, false
	case *types.TypeName:
		if isPackageScope(o) {
			return Identity{
				Pkg:  pkgPath,
				Name: o.Name(),
				Kind: ObjType,
			}, true
		}
		return Identity{}, false
	default:
		return Identity{}, false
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
	Kind   ResolutionKind
	Object Identity
	NotRef NotRefKind
	Reason UnresolvedReason
	Pos    token.Pos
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
		return "unresolved (" + r.Reason.String() + ")"
	default:
		return "invalid resolution"
	}
}

// FileCoverage states whether a GoFile is covered by the type checker and why
// if it is not.
type FileCoverage uint8

const (
	CoverageTyped FileCoverage = iota + 1
	CoverageBuildConstraint
	CoverageExcludedLayout
	CoverageNotListed
)

func (c FileCoverage) String() string {
	switch c {
	case CoverageTyped:
		return "typed"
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
