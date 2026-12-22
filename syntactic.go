package snib

import (
	"go/ast"
	"go/token"
	"strings"
)

// resolveSelectorSyntactic resolves a selector expression using syntactic
// evidence alone. A selector whose base is not a known import name may still
// be a method reference and returns Unresolved with ReasonTypesRequired.
func (f *GoFile) resolveSelectorSyntactic(sel *ast.SelectorExpr) Resolution {
	if sel == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	return f.resolveSelector(sel, false, false)
}

// resolveCallSyntactic resolves a call expression using syntactic evidence
// alone. For external packages, ObjKind stays ObjUnknown because syntax cannot
// distinguish a function call from a type conversion.
func (f *GoFile) resolveCallSyntactic(call *ast.CallExpr) Resolution {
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
	pos := callPos(call, fun)
	switch fn := fun.(type) {
	case *ast.SelectorExpr:
		return f.resolveSelector(fn, true, false)
	case *ast.Ident:
		if len(f.dots) > 0 {
			return Resolution{Kind: Unresolved, Reason: ReasonDotImport, Pos: pos}
		}
		return f.resolveUnqualifiedSyntactic(fn, true, pos)
	case *ast.StarExpr, *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.StructType, *ast.InterfaceType, *ast.FuncType:
		return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
	default:
		return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
	}
}

// resolveIdentSyntactic resolves an identifier using syntactic evidence alone.
// Identifiers in non-use positions return NotAReference; composite-literal keys
// return Unresolved with ReasonTypesRequired; selector targets delegate to
// selector resolution; unqualified uses in files with dot imports return
// Unresolved with ReasonDotImport.
func (f *GoFile) resolveIdentSyntactic(id *ast.Ident) Resolution {
	if id == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	role, parentSel := f.identRole(id)
	switch role {
	case roleNonUse:
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: id.Pos()}
	case roleCompositeKey:
		return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: id.Pos()}
	case roleSelectorSel:
		return f.resolveSelector(parentSel, false, false)
	}
	if len(f.dots) > 0 {
		return Resolution{Kind: Unresolved, Reason: ReasonDotImport, Pos: id.Pos()}
	}
	return f.resolveUnqualifiedSyntactic(id, false, id.Pos())
}

// resolvePackageRefSyntactic answers whether expr refers to a package-level
// declaration. Unlike resolveSelectorSyntactic, a selector whose base is
// definitely not an import name (and the file has no unknown import names)
// returns NotAReference without requiring types.
func (f *GoFile) resolvePackageRefSyntactic(expr ast.Expr) Resolution {
	if expr == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	e := ast.Unparen(expr)
	switch idx := e.(type) {
	case *ast.IndexExpr:
		e = ast.Unparen(idx.X)
	case *ast.IndexListExpr:
		e = ast.Unparen(idx.X)
	}
	switch x := e.(type) {
	case *ast.SelectorExpr:
		return f.resolveSelector(x, false, true)
	case *ast.Ident:
		return f.resolveIdentSyntactic(x)
	default:
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: e.Pos()}
	}
}

func (f *GoFile) resolveSelector(sel *ast.SelectorExpr, inCall, packageOnly bool) Resolution {
	pos := sel.Sel.Pos()
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	if !ok {
		if packageOnly {
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		}
		return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
	}
	imports, hasUnknown := f.resolvedImports()
	importPath, isImport := imports[id.Name]
	if isImport {
		if f.isShadowed(sel.Pos(), id.Name) {
			return Resolution{Kind: Unresolved, Reason: ReasonShadowedQualifier, Pos: pos}
		}
		if importPath == "C" {
			return Resolution{
				Kind:    Resolved,
				Object:  Identity{Pkg: "C", Name: sel.Sel.Name},
				ObjKind: ObjUnknown,
				Pos:     pos,
			}
		}
		objKind := ObjUnknown
		if f.corpus != nil {
			if entry, hasDecl := f.corpus.decls[importPath+"."+sel.Sel.Name]; hasDecl {
				if inCall {
					switch entry.kind {
					case declType:
						return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
					case declVar, declConst:
						return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
					case declFunc:
						objKind = ObjFunc
					}
				} else {
					objKind = entry.kind.objKind()
				}
			}
		}
		return Resolution{
			Kind:    Resolved,
			Object:  Identity{Pkg: importPath, Name: sel.Sel.Name},
			ObjKind: objKind,
			Pos:     pos,
		}
	}
	if hasUnknown {
		return Resolution{Kind: Unresolved, Reason: ReasonUnknownImportName, Pos: pos}
	}
	if packageOnly {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
	return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
}

func (f *GoFile) resolveUnqualifiedSyntactic(id *ast.Ident, inCall bool, pos token.Pos) Resolution {
	imports, _ := f.resolvedImports()
	if _, isImport := imports[id.Name]; isImport {
		if !f.isShadowed(pos, id.Name) {
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		}
		if inCall {
			return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
		}
		return Resolution{Kind: NotAReference, NotRef: NotRefLocal, Pos: pos}
	}

	if entry, pkgPath, ok := f.lookupPackageDecl(id.Name); ok {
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
			Kind:    Resolved,
			Object:  Identity{Pkg: pkgPath, Name: id.Name},
			ObjKind: entry.kind.objKind(),
			Pos:     pos,
		}
	}

	if f.isShadowed(pos, id.Name) {
		if inCall {
			return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
		}
		return Resolution{Kind: NotAReference, NotRef: NotRefLocal, Pos: pos}
	}

	if isPredeclaredBuiltin(id.Name) {
		return Resolution{Kind: NotAReference, NotRef: NotRefBuiltin, Pos: pos}
	}
	if inCall && isPredeclaredType(id.Name) {
		return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
	}
	if id.Name == "nil" {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
	return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
}

func (f *GoFile) lookupPackageDecl(name string) (declEntry, string, bool) {
	if f.corpus == nil {
		return declEntry{}, "", false
	}
	if f.IsTest {
		if entry, ok := f.corpus.testDecls[f.Pkg+"\x00"+f.PkgName+"."+name]; ok {
			pkgPath := f.Pkg
			if strings.HasSuffix(f.PkgName, "_test") {
				pkgPath = f.Pkg + "_test"
			}
			return entry, pkgPath, true
		}
		if strings.HasSuffix(f.PkgName, "_test") {
			return declEntry{}, "", false
		}
	}
	if entry, ok := f.corpus.decls[f.Pkg+"."+name]; ok {
		return entry, f.Pkg, true
	}
	return declEntry{}, "", false
}

type identRoleKind uint8

const (
	roleUse identRoleKind = iota
	roleNonUse
	roleCompositeKey
	roleSelectorSel
)

func (f *GoFile) identRole(target *ast.Ident) (identRoleKind, *ast.SelectorExpr) {
	file := f.Syntax()
	if file.Name == target {
		return roleNonUse, nil
	}
	role := roleUse
	var parentSel *ast.SelectorExpr
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		switch x := n.(type) {
		case *ast.ImportSpec:
			if x.Name == target {
				role = roleNonUse
				found = true
				return false
			}
		case *ast.FuncDecl:
			if x.Name == target || recvTypeParamIsTarget(x.Recv, target) {
				role = roleNonUse
				found = true
				return false
			}
		case *ast.TypeSpec:
			if x.Name == target {
				role = roleNonUse
				found = true
				return false
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				if id == target {
					role = roleNonUse
					found = true
					return false
				}
			}
		case *ast.Field:
			for _, id := range x.Names {
				if id == target {
					role = roleNonUse
					found = true
					return false
				}
			}
		case *ast.LabeledStmt:
			if x.Label == target {
				role = roleNonUse
				found = true
				return false
			}
		case *ast.BranchStmt:
			if x.Label == target {
				role = roleNonUse
				found = true
				return false
			}
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				for _, lhs := range x.Lhs {
					if lhs == target {
						role = roleNonUse
						found = true
						return false
					}
				}
			}
		case *ast.RangeStmt:
			if x.Tok == token.DEFINE && (x.Key == target || x.Value == target) {
				role = roleNonUse
				found = true
				return false
			}
		case *ast.KeyValueExpr:
			if ast.Unparen(x.Key) == target {
				role = roleCompositeKey
				found = true
				return false
			}
		case *ast.SelectorExpr:
			if x.Sel == target {
				role = roleSelectorSel
				parentSel = x
				found = true
				return false
			}
		}
		return true
	})
	return role, parentSel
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
				recvTypeParamsBindName(x.Recv, name) ||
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

func recvTypeParamsBindName(recv *ast.FieldList, name string) bool {
	if recv == nil {
		return false
	}
	for _, field := range recv.List {
		t := ast.Unparen(field.Type)
		if star, ok := t.(*ast.StarExpr); ok {
			t = ast.Unparen(star.X)
		}
		switch idx := t.(type) {
		case *ast.IndexExpr:
			if id, ok := ast.Unparen(idx.Index).(*ast.Ident); ok && id.Name == name {
				return true
			}
		case *ast.IndexListExpr:
			for _, elem := range idx.Indices {
				if id, ok := ast.Unparen(elem).(*ast.Ident); ok && id.Name == name {
					return true
				}
			}
		}
	}
	return false
}

func recvTypeParamIsTarget(recv *ast.FieldList, target *ast.Ident) bool {
	if recv == nil {
		return false
	}
	for _, field := range recv.List {
		t := ast.Unparen(field.Type)
		if star, ok := t.(*ast.StarExpr); ok {
			t = ast.Unparen(star.X)
		}
		switch idx := t.(type) {
		case *ast.IndexExpr:
			if ast.Unparen(idx.Index) == target {
				return true
			}
		case *ast.IndexListExpr:
			for _, elem := range idx.Indices {
				if ast.Unparen(elem) == target {
					return true
				}
			}
		}
	}
	return false
}

func isPredeclaredBuiltin(name string) bool {
	switch name {
	case "append", "cap", "clear", "close", "complex", "copy", "delete",
		"imag", "len", "make", "max", "min", "new", "panic", "print",
		"println", "real", "recover":
		return true
	}
	return false
}

func isPredeclaredType(name string) bool {
	switch name {
	case "any", "bool", "byte", "comparable", "complex64", "complex128",
		"error", "float32", "float64", "int", "int8", "int16", "int32",
		"int64", "rune", "string", "uint", "uint8", "uint16", "uint32",
		"uint64", "uintptr":
		return true
	}
	return false
}
