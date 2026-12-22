package snib

import (
	"go/ast"
	"go/token"
	"sort"
	"strings"
)

type identRoleKind uint8

const (
	roleUse identRoleKind = iota + 1
	roleNonUse
	roleCompositeKey
	roleSelectorSel
)

type selEntry struct {
	selPos  token.Pos
	xPos    token.Pos
	xIdent  string
	selName string
}

type declBindings struct {
	start token.Pos
	end   token.Pos
	names map[string]bool
}

type fileSynIndex struct {
	roles map[token.Pos]identRoleKind
	sels  map[token.Pos]selEntry
	decls []declBindings
}

func (f *GoFile) synIndex() *fileSynIndex {
	f.mu.Lock()
	if f.cachedAST != nil && f.cachedSyn != nil {
		idx := f.cachedSyn
		f.mu.Unlock()
		return idx
	}
	f.mu.Unlock()

	file := f.Syntax()
	idx := buildFileSynIndex(file)

	f.mu.Lock()
	if f.cachedAST == file {
		f.cachedSyn = idx
	}
	f.mu.Unlock()
	return idx
}

func buildFileSynIndex(file *ast.File) *fileSynIndex {
	idx := &fileSynIndex{
		roles: make(map[token.Pos]identRoleKind),
		sels:  make(map[token.Pos]selEntry),
		decls: make([]declBindings, 0, len(file.Decls)),
	}
	if file.Name != nil {
		idx.roles[file.Name.Pos()] = roleNonUse
	}
	for _, decl := range file.Decls {
		db := declBindings{
			start: decl.Pos(),
			end:   decl.End(),
		}
		addBind := func(name string) {
			if name == "" || name == "_" {
				return
			}
			if db.names == nil {
				db.names = make(map[string]bool)
			}
			db.names[name] = true
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			switch x := n.(type) {
			case *ast.ImportSpec:
				if x.Name != nil {
					idx.roles[x.Name.Pos()] = roleNonUse
				}
			case *ast.FuncDecl:
				if x.Name != nil {
					idx.roles[x.Name.Pos()] = roleNonUse
				}
				recordFieldListBindings(x.Recv, addBind)
				recordRecvTypeParams(x.Recv, idx.roles, addBind)
				recordFieldListBindings(x.Type.TypeParams, addBind)
				recordFieldListBindings(x.Type.Params, addBind)
				recordFieldListBindings(x.Type.Results, addBind)
			case *ast.FuncLit:
				recordFieldListBindings(x.Type.Params, addBind)
				recordFieldListBindings(x.Type.Results, addBind)
			case *ast.TypeSpec:
				if x.Name != nil {
					idx.roles[x.Name.Pos()] = roleNonUse
					addBind(x.Name.Name)
				}
				recordFieldListBindings(x.TypeParams, addBind)
			case *ast.ValueSpec:
				for _, id := range x.Names {
					if id != nil {
						idx.roles[id.Pos()] = roleNonUse
						addBind(id.Name)
					}
				}
			case *ast.Field:
				for _, id := range x.Names {
					if id != nil {
						idx.roles[id.Pos()] = roleNonUse
					}
				}
			case *ast.LabeledStmt:
				if x.Label != nil {
					idx.roles[x.Label.Pos()] = roleNonUse
				}
			case *ast.BranchStmt:
				if x.Label != nil {
					idx.roles[x.Label.Pos()] = roleNonUse
				}
			case *ast.AssignStmt:
				if x.Tok == token.DEFINE {
					for _, lhs := range x.Lhs {
						if id, ok := lhs.(*ast.Ident); ok {
							idx.roles[id.Pos()] = roleNonUse
							addBind(id.Name)
						}
					}
				}
			case *ast.RangeStmt:
				if x.Tok == token.DEFINE {
					if id, ok := x.Key.(*ast.Ident); ok {
						idx.roles[id.Pos()] = roleNonUse
						addBind(id.Name)
					}
					if id, ok := x.Value.(*ast.Ident); ok {
						idx.roles[id.Pos()] = roleNonUse
						addBind(id.Name)
					}
				}
			case *ast.KeyValueExpr:
				if id, ok := ast.Unparen(x.Key).(*ast.Ident); ok {
					idx.roles[id.Pos()] = roleCompositeKey
				}
			case *ast.SelectorExpr:
				if x.Sel != nil {
					idx.roles[x.Sel.Pos()] = roleSelectorSel
					xName := ""
					if id, ok := ast.Unparen(x.X).(*ast.Ident); ok {
						xName = id.Name
					}
					idx.sels[x.Sel.Pos()] = selEntry{
						selPos:  x.Sel.Pos(),
						xPos:    x.Pos(),
						xIdent:  xName,
						selName: x.Sel.Name,
					}
				}
			case *ast.Ident:
				if _, exists := idx.roles[x.Pos()]; !exists {
					idx.roles[x.Pos()] = roleUse
				}
			}
			return true
		})
		idx.decls = append(idx.decls, db)
	}
	return idx
}

func recordFieldListBindings(fl *ast.FieldList, add func(string)) {
	if fl == nil {
		return
	}
	for _, field := range fl.List {
		for _, id := range field.Names {
			if id != nil {
				add(id.Name)
			}
		}
	}
}

func recordRecvTypeParams(recv *ast.FieldList, roles map[token.Pos]identRoleKind, add func(string)) {
	if recv == nil {
		return
	}
	for _, field := range recv.List {
		t := ast.Unparen(field.Type)
		if star, ok := t.(*ast.StarExpr); ok {
			t = ast.Unparen(star.X)
		}
		switch idx := t.(type) {
		case *ast.IndexExpr:
			if id, ok := ast.Unparen(idx.Index).(*ast.Ident); ok {
				roles[id.Pos()] = roleNonUse
				add(id.Name)
			}
		case *ast.IndexListExpr:
			for _, elem := range idx.Indices {
				if id, ok := ast.Unparen(elem).(*ast.Ident); ok {
					roles[id.Pos()] = roleNonUse
					add(id.Name)
				}
			}
		}
	}
}

func (idx *fileSynIndex) isShadowed(pos token.Pos, name string) (shadowed, found bool) {
	i := sort.Search(len(idx.decls), func(i int) bool {
		return idx.decls[i].end > pos
	})
	if i >= len(idx.decls) || pos < idx.decls[i].start {
		return false, false
	}
	if name == "" || name == "_" {
		return false, true
	}
	return idx.decls[i].names[name], true
}

func (f *GoFile) ownPkgPath() string {
	if f.IsTest && strings.HasSuffix(f.PkgName, "_test") {
		return f.Pkg + "_test"
	}
	return f.Pkg
}

// resolveSelectorSyntactic resolves a selector expression using syntactic
// evidence alone. A selector whose base is not a known import name may still
// be a method reference and returns Unresolved with ReasonTypesRequired.
func (f *GoFile) resolveSelectorSyntactic(sel *ast.SelectorExpr) Resolution {
	if sel == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	xName := ""
	if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
		xName = id.Name
	}
	return f.resolveSelEntry(selEntry{
		selPos:  sel.Sel.Pos(),
		xPos:    sel.Pos(),
		xIdent:  xName,
		selName: sel.Sel.Name,
	}, false)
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
		xName := ""
		if id, ok := ast.Unparen(fn.X).(*ast.Ident); ok {
			xName = id.Name
		}
		return f.resolveSelEntry(selEntry{
			selPos:  fn.Sel.Pos(),
			xPos:    fn.Pos(),
			xIdent:  xName,
			selName: fn.Sel.Name,
		}, true)
	case *ast.Ident:
		if len(f.dots) > 0 {
			return Resolution{Kind: Unresolved, Reason: ReasonDotImport, Pos: pos}
		}
		return f.resolveUnqualifiedSyntactic(fn, true, pos)
	case *ast.StarExpr:
		// (*T)(x) may be a pointer-type conversion or dereferencing a *func.
		return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.StructType, *ast.InterfaceType, *ast.FuncType:
		return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
	default:
		return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
	}
}

// resolveIdentSyntactic resolves an identifier using syntactic evidence alone.
// Lookups use token.Pos in the file's syntactic index so AST re-parses after
// cache eviction remain exact; an unknown position fails closed as Unresolved.
func (f *GoFile) resolveIdentSyntactic(id *ast.Ident) Resolution {
	if id == nil {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther}
	}
	idx := f.synIndex()
	role, ok := idx.roles[id.Pos()]
	if !ok {
		return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: id.Pos()}
	}
	switch role {
	case roleNonUse:
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: id.Pos()}
	case roleCompositeKey:
		return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: id.Pos()}
	case roleSelectorSel:
		entry, ok := idx.sels[id.Pos()]
		if !ok {
			return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: id.Pos()}
		}
		return f.resolveSelEntry(entry, false)
	}
	if len(f.dots) > 0 {
		return Resolution{Kind: Unresolved, Reason: ReasonDotImport, Pos: id.Pos()}
	}
	return f.resolveUnqualifiedSyntactic(id, false, id.Pos())
}

// resolvePackageRefSyntactic answers whether expr refers to the package-level
// declaration (targetPkg, targetName). When targetPkg/targetName are non-empty,
// expressions that syntactically cannot name that target return NotAReference
// without requiring types.
func (f *GoFile) resolvePackageRefSyntactic(expr ast.Expr, targetPkg, targetName string) Resolution {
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
		pos := x.Sel.Pos()
		if targetName != "" && x.Sel.Name != targetName {
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		}
		id, ok := ast.Unparen(x.X).(*ast.Ident)
		if !ok {
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		}
		imports, hasUnknown := f.resolvedImports()
		if importPath, isImport := imports[id.Name]; isImport {
			if targetPkg != "" && importPath != targetPkg {
				return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
			}
			return f.resolveSelEntry(selEntry{
				selPos:  pos,
				xPos:    x.Pos(),
				xIdent:  id.Name,
				selName: x.Sel.Name,
			}, false)
		}
		if hasUnknown {
			if targetPkg != "" && !f.Imports(targetPkg) {
				return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
			}
			return Resolution{Kind: Unresolved, Reason: ReasonUnknownImportName, Pos: pos}
		}
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	case *ast.Ident:
		pos := x.Pos()
		if targetName != "" && x.Name != targetName {
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		}
		if len(f.dots) > 0 {
			if targetPkg != "" && targetPkg != f.ownPkgPath() && !f.DotImports(targetPkg) {
				return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
			}
			return Resolution{Kind: Unresolved, Reason: ReasonDotImport, Pos: pos}
		}
		if targetPkg != "" && targetPkg != f.ownPkgPath() {
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		}
		return f.resolveIdentSyntactic(x)
	default:
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: e.Pos()}
	}
}

func (f *GoFile) resolveSelEntry(se selEntry, inCall bool) Resolution {
	pos := se.selPos
	if se.xIdent == "" {
		return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
	}
	imports, hasUnknown := f.resolvedImports()
	importPath, isImport := imports[se.xIdent]
	if isImport {
		shadowed, found := f.synIndex().isShadowed(se.xPos, se.xIdent)
		if !found {
			return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
		}
		if shadowed {
			return Resolution{Kind: Unresolved, Reason: ReasonShadowedQualifier, Pos: pos}
		}
		if importPath == "C" {
			return Resolution{
				Kind:    Resolved,
				Object:  Identity{Pkg: "C", Name: se.selName},
				ObjKind: ObjUnknown,
				Pos:     pos,
			}
		}
		objKind := ObjUnknown
		if f.corpus != nil {
			if entry, hasDecl := f.corpus.decls[importPath+"."+se.selName]; hasDecl {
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
			Object:  Identity{Pkg: importPath, Name: se.selName},
			ObjKind: objKind,
			Pos:     pos,
		}
	}
	if hasUnknown {
		return Resolution{Kind: Unresolved, Reason: ReasonUnknownImportName, Pos: pos}
	}
	return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
}

func (f *GoFile) resolveUnqualifiedSyntactic(id *ast.Ident, inCall bool, pos token.Pos) Resolution {
	shadowed, found := f.synIndex().isShadowed(pos, id.Name)
	if !found {
		return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
	}

	imports, _ := f.resolvedImports()
	if _, isImport := imports[id.Name]; isImport {
		if !shadowed {
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		}
		if inCall {
			return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
		}
		return Resolution{Kind: NotAReference, NotRef: NotRefLocal, Pos: pos}
	}

	if entry, pkgPath, ok := f.lookupPackageDecl(id.Name); ok {
		if shadowed {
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

	if shadowed {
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
			return entry, f.ownPkgPath(), true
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
