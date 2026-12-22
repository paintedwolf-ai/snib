package snib

import (
	"go/ast"
	"go/token"
	"strings"
)

// ResolveSelectorSyntactic resolves a selector expression using syntactic
// evidence alone: known import package names and absence of shadowing bindings
// anywhere in the enclosing top-level declaration.
func (f *GoFile) ResolveSelectorSyntactic(sel *ast.SelectorExpr) Resolution {
	if sel == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	return f.resolveSelectorSyntactic(sel, false)
}

// ResolveCallSyntactic resolves a call expression using syntactic evidence
// alone. Qualified calls resolve when the qualifier is a known import name not
// shadowed anywhere in the enclosing top-level declaration. Unqualified calls
// in files with dot imports are unresolved.
func (f *GoFile) ResolveCallSyntactic(call *ast.CallExpr) Resolution {
	if call == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	fun := ast.Unparen(call.Fun)
	switch idx := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(idx.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(idx.X)
	}
	switch fn := fun.(type) {
	case *ast.SelectorExpr:
		return f.resolveSelectorSyntactic(fn, true)
	case *ast.Ident:
		if len(f.dots) > 0 {
			return Resolution{Kind: Unresolved, Reason: ReasonDotImport, Pos: call.Pos()}
		}
		return f.resolveUnqualifiedSyntactic(fn, true, call.Pos())
	default:
		return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: call.Pos()}
	}
}

// ResolveIdentSyntactic resolves an unqualified identifier using syntactic
// evidence alone. In a file with any dot import, an unqualified identifier is
// unresolved.
func (f *GoFile) ResolveIdentSyntactic(id *ast.Ident) Resolution {
	if id == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	if len(f.dots) > 0 {
		return Resolution{Kind: Unresolved, Reason: ReasonDotImport, Pos: id.Pos()}
	}
	return f.resolveUnqualifiedSyntactic(id, false, id.Pos())
}

func (f *GoFile) resolveSelectorSyntactic(sel *ast.SelectorExpr, inCall bool) Resolution {
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	if !ok {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: sel.Pos()}
	}
	imports, hasUnknown := f.resolvedImports()
	importPath, isImport := imports[id.Name]
	if isImport {
		if f.isShadowed(sel.Pos(), id.Name) {
			return Resolution{Kind: Unresolved, Reason: ReasonShadowedQualifier, Pos: sel.Pos()}
		}
		if importPath == "C" {
			kind := ObjUnknown
			if inCall {
				kind = ObjFunc
			}
			return Resolution{
				Kind:   Resolved,
				Object: Identity{Pkg: "C", Name: sel.Sel.Name, Kind: kind},
				Pos:    sel.Pos(),
			}
		}
		kind := ObjUnknown
		if f.corpus != nil {
			if entry, hasDecl := f.corpus.decls[importPath+"."+sel.Sel.Name]; hasDecl {
				if inCall {
					switch entry.kind {
					case declType:
						return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: sel.Pos()}
					case declVar, declConst:
						return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: sel.Pos()}
					case declFunc:
						kind = ObjFunc
					}
				} else {
					kind = entry.kind.objKind()
				}
			} else if inCall {
				kind = ObjFunc
			}
		} else if inCall {
			kind = ObjFunc
		}
		return Resolution{
			Kind:   Resolved,
			Object: Identity{Pkg: importPath, Name: sel.Sel.Name, Kind: kind},
			Pos:    sel.Pos(),
		}
	}
	if hasUnknown {
		return Resolution{Kind: Unresolved, Reason: ReasonUnknownImportName, Pos: sel.Pos()}
	}
	return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: sel.Pos()}
}

func (f *GoFile) resolveUnqualifiedSyntactic(id *ast.Ident, inCall bool, pos token.Pos) Resolution {
	if f.corpus == nil || strings.HasSuffix(f.PkgName, "_test") {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
	imports, _ := f.resolvedImports()
	if _, isImport := imports[id.Name]; isImport {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
	entry, ok := f.corpus.decls[f.Pkg+"."+id.Name]
	if !ok {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
	if f.isShadowed(pos, id.Name) {
		return Resolution{Kind: Unresolved, Reason: ReasonShadowedQualifier, Pos: pos}
	}
	if inCall {
		switch entry.kind {
		case declType:
			return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
		case declVar, declConst:
			return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
		}
	}
	return Resolution{
		Kind:   Resolved,
		Object: Identity{Pkg: f.Pkg, Name: id.Name, Kind: entry.kind.objKind()},
		Pos:    pos,
	}
}

func (f *GoFile) enclosingTopDecl(pos token.Pos) ast.Decl {
	file := f.Syntax()
	if f.corpus != nil {
		if tfPos := f.corpus.Fset.File(pos); tfPos != nil {
			if tfFile := f.corpus.Fset.File(file.Pos()); tfFile != nil {
				off := tfPos.Offset(pos)
				for _, decl := range file.Decls {
					if tfFile.Offset(decl.Pos()) <= off && off < tfFile.Offset(decl.End()) {
						return decl
					}
				}
				return nil
			}
		}
	}
	for _, decl := range file.Decls {
		if decl.Pos() <= pos && pos < decl.End() {
			return decl
		}
	}
	return nil
}

func (f *GoFile) isShadowed(pos token.Pos, name string) bool {
	decl := f.enclosingTopDecl(pos)
	if decl == nil {
		return false
	}
	return declBindsName(decl, name)
}

func declBindsName(decl ast.Decl, name string) bool {
	if name == "" || name == "_" {
		return false
	}
	found := false
	ast.Inspect(decl, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncDecl:
			if fieldListBindsName(x.Recv, name) ||
				fieldListBindsName(x.Type.TypeParams, name) ||
				fieldListBindsName(x.Type.Params, name) ||
				fieldListBindsName(x.Type.Results, name) {
				found = true
				return false
			}
		case *ast.FuncLit:
			if fieldListBindsName(x.Type.Params, name) ||
				fieldListBindsName(x.Type.Results, name) {
				found = true
				return false
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				if id != nil && id.Name == name {
					found = true
					return false
				}
			}
		case *ast.TypeSpec:
			if x.Name != nil && x.Name.Name == name {
				found = true
				return false
			}
			if fieldListBindsName(x.TypeParams, name) {
				found = true
				return false
			}
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				for _, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
						found = true
						return false
					}
				}
			}
		case *ast.RangeStmt:
			if x.Tok == token.DEFINE {
				if id, ok := x.Key.(*ast.Ident); ok && id.Name == name {
					found = true
					return false
				}
				if id, ok := x.Value.(*ast.Ident); ok && id.Name == name {
					found = true
					return false
				}
			}
		}
		return true
	})
	return found
}

func fieldListBindsName(fl *ast.FieldList, name string) bool {
	if fl == nil {
		return false
	}
	for _, field := range fl.List {
		for _, id := range field.Names {
			if id != nil && id.Name == name {
				return true
			}
		}
	}
	return false
}
