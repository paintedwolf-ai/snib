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
	start  token.Pos
	end    token.Pos
	names  map[string]bool
	consts map[string]bool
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
			case *ast.GenDecl:
				if x.Tok == token.CONST {
					for _, spec := range x.Specs {
						if vs, ok := spec.(*ast.ValueSpec); ok {
							for _, id := range vs.Names {
								if id != nil && id.Name != "" && id.Name != "_" {
									if db.consts == nil {
										db.consts = make(map[string]bool)
									}
									db.consts[id.Name] = true
								}
							}
						}
					}
				}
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

func (idx *fileSynIndex) hasLocalConst(pos token.Pos, name string) bool {
	i := sort.Search(len(idx.decls), func(i int) bool {
		return idx.decls[i].end > pos
	})
	if i >= len(idx.decls) || pos < idx.decls[i].start {
		return false
	}
	return idx.decls[i].consts[name]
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
			if entries := f.corpus.decls[importPath+"."+se.selName]; len(entries) > 0 {
				kind, agreed := agreedDeclKind(entries)
				if inCall {
					if !agreed {
						return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
					}
					switch kind {
					case declType:
						return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
					case declVar, declConst:
						return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
					case declFunc:
						objKind = ObjFunc
					}
				} else if agreed {
					objKind = kind.objKind()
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
	if id.Name == "_" {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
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

	if entries, pkgPath, ok := f.lookupPackageDecls(id.Name); ok {
		if f.isOutsideDirPkg() {
			return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
		}
		if shadowed {
			return Resolution{Kind: Unresolved, Reason: ReasonShadowedQualifier, Pos: pos}
		}
		kind, agreed := agreedDeclKind(entries)
		if inCall {
			if !agreed {
				return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
			}
			switch kind {
			case declType:
				return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
			case declVar, declConst:
				return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
			}
		}
		objKind := ObjUnknown
		if agreed {
			objKind = kind.objKind()
		}
		return Resolution{
			Kind:    Resolved,
			Object:  Identity{Pkg: pkgPath, Name: id.Name},
			ObjKind: objKind,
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
	if isPredeclaredType(id.Name) {
		if inCall {
			return Resolution{Kind: NotAReference, NotRef: NotRefConversion, Pos: pos}
		}
		return Resolution{
			Kind:    Resolved,
			Object:  Identity{Name: id.Name},
			ObjKind: ObjType,
			Pos:     pos,
		}
	}
	if isPredeclaredConst(id.Name) {
		if inCall {
			return Resolution{Kind: NotAReference, NotRef: NotRefDynamicCall, Pos: pos}
		}
		return Resolution{
			Kind:    Resolved,
			Object:  Identity{Name: id.Name},
			ObjKind: ObjConst,
			Pos:     pos,
		}
	}
	if id.Name == "nil" {
		return Resolution{Kind: NotAReference, NotRef: NotRefOther, Pos: pos}
	}
	return Resolution{Kind: Unresolved, Reason: ReasonTypesRequired, Pos: pos}
}

func (f *GoFile) lookupPackageDecls(name string) ([]declEntry, string, bool) {
	if f.corpus == nil || name == "_" || name == "init" {
		return nil, "", false
	}
	if f.isOutsideDirPkg() {
		if entries := f.corpus.outsideDecls[f.outsideDeclKey(name)]; len(entries) > 0 {
			return entries, "", true
		}
		return nil, "", false
	}
	if f.IsTest {
		testEntries := f.corpus.testDecls[f.testDeclPrefix()+name]
		if strings.HasSuffix(f.PkgName, "_test") {
			if len(testEntries) > 0 {
				return testEntries, f.ownPkgPath(), true
			}
			return nil, "", false
		}
		prodEntries := f.corpus.decls[f.Pkg+"."+name]
		if len(testEntries) == 0 {
			if len(prodEntries) > 0 {
				return prodEntries, f.Pkg, true
			}
			return nil, "", false
		}
		if len(prodEntries) == 0 {
			return testEntries, f.Pkg, true
		}
		combined := make([]declEntry, 0, len(testEntries)+len(prodEntries))
		combined = append(combined, testEntries...)
		combined = append(combined, prodEntries...)
		return combined, f.Pkg, true
	}
	if entries := f.corpus.decls[f.Pkg+"."+name]; len(entries) > 0 {
		return entries, f.Pkg, true
	}
	return nil, "", false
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

func isPredeclaredConst(name string) bool {
	return name == "true" || name == "false" || name == "iota"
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

func (f *GoFile) testDeclPrefix() string { return f.Pkg + "\x00" + f.PkgName + "." }
