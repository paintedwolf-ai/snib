package snib

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"
	"unicode/utf8"
)

func (r *Run) validateProjection(proj Projection) {
	if proj != Value && proj != ByIdentity {
		r.Fatalf("invalid projection %d", proj)
	}
}

func pkgDirFor(prog *Program, pkgPath string) (string, bool) {
	if prog == nil {
		return "", false
	}
	tp, ok := prog.Packages[pkgPath]
	if !ok || len(tp.Files) == 0 || tp.Files[0].Dir == "" {
		return "", false
	}
	return tp.Files[0].Dir, true
}

func (r *Run) evidencePackage(pkg string) (*TypedPackage, bool) {
	prog := r.Types()
	tp, ok := prog.Packages[r.Go().Pkg(pkg)]
	if !ok {
		r.ReportMissingAnchor(InputSite{}, "package %s: not found", pkg)
		return nil, false
	}
	return tp, true
}

func (r *Run) extractExprKey(tp *TypedPackage, expr ast.Expr, proj Projection) (string, bool) {
	if expr == nil {
		return "", false
	}
	inner := ast.Unparen(expr)
	switch proj {
	case Value:
		tv, ok := tp.Info.Types[expr]
		if !ok {
			tv, ok = tp.Info.Types[inner]
		}
		if !ok || tp.hasInvalidType(tv.Type) || tv.Value == nil || tv.Value.Kind() != constant.String {
			r.recordEvidenceUnresolved(expr.Pos(), "expression is not a constant string")
			return "", false
		}
		val := constant.StringVal(tv.Value)
		if !utf8.ValidString(val) {
			r.recordEvidenceUnresolved(expr.Pos(), "constant string contains invalid UTF-8 bytes")
			return "", false
		}
		return val, true
	case ByIdentity:
		var obj types.Object
		switch e := inner.(type) {
		case *ast.Ident:
			obj = tp.Info.Uses[e]
		case *ast.SelectorExpr:
			obj = tp.Info.Uses[e.Sel]
		default:
			r.recordEvidenceUnresolved(expr.Pos(), "ByIdentity requires a named constant")
			return "", false
		}
		c, ok := obj.(*types.Const)
		if !ok || tp.hasInvalidType(c.Type()) || c.Pkg() == nil || c.Parent() != c.Pkg().Scope() || c.Val() == nil || c.Val().Kind() != constant.String {
			r.recordEvidenceUnresolved(expr.Pos(), "ByIdentity requires a package-level named string constant")
			return "", false
		}
		dir, ok := pkgDirFor(r.Types(), c.Pkg().Path())
		if !ok {
			r.recordEvidenceUnresolved(expr.Pos(), "ByIdentity requires a constant in the main module (got %s)", c.Pkg().Path())
			return "", false
		}
		return dir + "." + c.Name(), true
	default:
		r.Fatalf("invalid projection %d", proj)
		return "", false
	}
}

// StringConstants returns every package-level constant of the named string type
// typeName declared in pkg in the primary build context. If any package-level
// constant in pkg has an invalid or unresolved type, StringConstants records an
// unresolved finding rather than silently omitting it.
func (r *Run) StringConstants(pkg, typeName string, proj Projection) []Item {
	r.validateProjection(proj)
	if strings.TrimSpace(typeName) == "" {
		r.Fatalf("StringConstants requires a type name")
	}
	tp, ok := r.evidencePackage(pkg)
	if !ok {
		return nil
	}
	obj := tp.Types.Scope().Lookup(typeName)
	if obj == nil {
		r.ReportMissingAnchor(InputSite{}, "%s.%s: not declared", pkg, typeName)
		return nil
	}
	tn, ok := obj.(*types.TypeName)
	if !ok {
		r.recordEvidenceUnresolved(obj.Pos(), "%s.%s is not a type", pkg, typeName)
		return nil
	}
	unaliased := types.Unalias(tn.Type())
	named, ok := unaliased.(*types.Named)
	if !ok {
		r.recordEvidenceUnresolved(obj.Pos(), "%s.%s is not a named string type", pkg, typeName)
		return nil
	}
	basic, ok := named.Underlying().(*types.Basic)
	if !ok || basic.Kind() != types.String {
		r.recordEvidenceUnresolved(obj.Pos(), "%s.%s is not a named string type", pkg, typeName)
		return nil
	}

	items := []Item{}
	for _, sf := range tp.Syntax() {
		for _, decl := range sf.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, ident := range vs.Names {
					if ident.Name == "_" {
						continue
					}
					c, ok := tp.Info.Defs[ident].(*types.Const)
					if !ok || tp.hasInvalidType(c.Type()) {
						r.recordEvidenceUnresolved(ident.Pos(), "constant %s has invalid or unresolved type", ident.Name)
						return nil
					}
					if !types.Identical(c.Type(), tn.Type()) {
						continue
					}
					if c.Val() == nil || c.Val().Kind() != constant.String {
						r.recordEvidenceUnresolved(ident.Pos(), "constant %s has no string value", ident.Name)
						return nil
					}
					var key string
					switch proj {
					case Value:
						key = constant.StringVal(c.Val())
						if !utf8.ValidString(key) {
							r.recordEvidenceUnresolved(ident.Pos(), "constant %s contains invalid UTF-8 bytes", ident.Name)
							return nil
						}
					case ByIdentity:
						dir, ok := pkgDirFor(r.Types(), c.Pkg().Path())
						if !ok {
							r.recordEvidenceUnresolved(ident.Pos(), "ByIdentity requires a constant in the main module (got %s)", c.Pkg().Path())
							return nil
						}
						key = dir + "." + c.Name()
					}
					file, line, col := r.corpusFileLineCol(ident.Pos())
					items = append(items, Item{
						pos:  ident.Pos(),
						site: InputSite{File: file, Line: line, Column: col, Key: key},
						proj: proj,
					})
				}
			}
		}
	}
	return items
}

func findPackageVarInit(tp *TypedPackage, varObj *types.Var) (ast.Expr, bool) {
	for _, sf := range tp.Syntax() {
		for _, decl := range sf.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, ident := range vs.Names {
					if tp.Info.Defs[ident] == varObj {
						if i < len(vs.Values) {
							return vs.Values[i], true
						}
						return nil, false
					}
				}
			}
		}
	}
	return nil, false
}

func rootIdent(expr ast.Expr) *ast.Ident {
	for expr != nil {
		expr = ast.Unparen(expr)
		switch e := expr.(type) {
		case *ast.Ident:
			return e
		case *ast.IndexExpr:
			expr = e.X
		case *ast.SliceExpr:
			expr = e.X
		case *ast.SelectorExpr:
			expr = e.X
		case *ast.StarExpr:
			expr = e.X
		default:
			return nil
		}
	}
	return nil
}

func sameSliceBound(tp *TypedPackage, high, max ast.Expr) bool {
	if high == nil || max == nil {
		return false
	}
	high = ast.Unparen(high)
	max = ast.Unparen(max)
	if htv, ok := tp.Info.Types[high]; ok && htv.Value != nil && htv.Value.Kind() == constant.Int {
		if mtv, ok := tp.Info.Types[max]; ok && mtv.Value != nil && mtv.Value.Kind() == constant.Int {
			return constant.Compare(htv.Value, token.EQL, mtv.Value)
		}
	}
	if hid, ok := high.(*ast.Ident); ok {
		if mid, ok := max.(*ast.Ident); ok {
			hobj := tp.Info.Uses[hid]
			return hobj != nil && hobj == tp.Info.Uses[mid]
		}
	}
	return false
}

// appendForcedToAllocate reports whether arg is a 3-index slice expression
// whose high and max bounds are provably equal (len == cap), forcing builtin
// append to allocate rather than overwrite the backing array in place.
func appendForcedToAllocate(tp *TypedPackage, arg ast.Expr) bool {
	se, ok := ast.Unparen(arg).(*ast.SliceExpr)
	if !ok || !se.Slice3 {
		return false
	}
	return sameSliceBound(tp, se.High, se.Max)
}

func findVarMutation(tp *TypedPackage, varObj *types.Var) (token.Pos, string, bool) {
	var mutPos token.Pos
	var mutMsg string
	for _, sf := range tp.Syntax() {
		ast.Inspect(sf, func(n ast.Node) bool {
			if mutPos.IsValid() {
				return false
			}
			switch node := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range node.Lhs {
					if id := rootIdent(lhs); id != nil && tp.Info.Uses[id] == varObj {
						mutPos = lhs.Pos()
						mutMsg = fmt.Sprintf("%s is mutated after initialization", varObj.Name())
						return false
					}
				}
			case *ast.RangeStmt:
				if node.Tok == token.ASSIGN {
					for _, expr := range []ast.Expr{node.Key, node.Value} {
						if id := rootIdent(expr); id != nil && tp.Info.Uses[id] == varObj {
							mutPos = expr.Pos()
							mutMsg = fmt.Sprintf("%s is mutated by range assignment", varObj.Name())
							return false
						}
					}
				}
			case *ast.IncDecStmt:
				if id := rootIdent(node.X); id != nil && tp.Info.Uses[id] == varObj {
					mutPos = node.X.Pos()
					mutMsg = fmt.Sprintf("%s is mutated after initialization", varObj.Name())
					return false
				}
			case *ast.UnaryExpr:
				if node.Op == token.AND {
					if id := rootIdent(node.X); id != nil && tp.Info.Uses[id] == varObj {
						mutPos = node.Pos()
						mutMsg = fmt.Sprintf("address of %s is taken", varObj.Name())
						return false
					}
				}
			case *ast.CallExpr:
				if fun, ok := ast.Unparen(node.Fun).(*ast.Ident); ok {
					if b, ok := tp.Info.Uses[fun].(*types.Builtin); ok && len(node.Args) > 0 {
						switch b.Name() {
						case "delete", "copy", "clear":
							if id := rootIdent(node.Args[0]); id != nil && tp.Info.Uses[id] == varObj {
								mutPos = node.Pos()
								mutMsg = fmt.Sprintf("%s is mutated by %s", varObj.Name(), b.Name())
								return false
							}
						case "append":
							if id := rootIdent(node.Args[0]); id != nil && tp.Info.Uses[id] == varObj {
								if !appendForcedToAllocate(tp, node.Args[0]) {
									mutPos = node.Pos()
									mutMsg = fmt.Sprintf("%s is mutated by append", varObj.Name())
									return false
								}
							}
						}
					}
				}
			}
			return true
		})
		if mutPos.IsValid() {
			return mutPos, mutMsg, true
		}
	}
	return token.NoPos, "", false
}

func (r *Run) lookupPackageVar(pkg, symbol string) (*TypedPackage, *types.Var, ast.Expr, bool) {
	if strings.TrimSpace(symbol) == "" {
		r.Fatalf("symbol name is required")
	}
	tp, ok := r.evidencePackage(pkg)
	if !ok {
		return nil, nil, nil, false
	}
	obj := tp.Types.Scope().Lookup(symbol)
	if obj == nil {
		r.ReportMissingAnchor(InputSite{}, "%s.%s: not declared", pkg, symbol)
		return nil, nil, nil, false
	}
	varObj, ok := obj.(*types.Var)
	if !ok {
		r.recordEvidenceUnresolved(obj.Pos(), "%s.%s is not a package-level var", pkg, symbol)
		return nil, nil, nil, false
	}
	initExpr, ok := findPackageVarInit(tp, varObj)
	if !ok || initExpr == nil {
		r.recordEvidenceUnresolved(varObj.Pos(), "%s.%s has no initializer", pkg, symbol)
		return nil, nil, nil, false
	}
	if mutPos, mutMsg, mutated := findVarMutation(tp, varObj); mutated {
		r.recordEvidenceUnresolved(mutPos, "%s", mutMsg)
		return nil, nil, nil, false
	}
	return tp, varObj, initExpr, true
}

// precheckDuplicateStructField inspects the syntactic AST of pkg.symbol before
// type-checking so a struct literal that sets field twice is reported as
// unresolved rather than failing package type-checking.
func (r *Run) precheckDuplicateStructField(pkg, symbol, field string) bool {
	g := r.Go()
	d, ok := g.decl(g.Pkg(pkg), symbol)
	if !ok {
		return false
	}
	vs, ok := d.Node.(*ast.ValueSpec)
	if !ok {
		return false
	}
	var initExpr ast.Expr
	for i, ident := range vs.Names {
		if ident.Name == symbol && i < len(vs.Values) {
			initExpr = vs.Values[i]
			break
		}
	}
	lit, ok := ast.Unparen(initExpr).(*ast.CompositeLit)
	if !ok {
		return false
	}
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			elt = kv.Value
		}
		elt = ast.Unparen(elt)
		if u, ok := elt.(*ast.UnaryExpr); ok && u.Op == token.AND {
			elt = ast.Unparen(u.X)
		}
		slit, ok := elt.(*ast.CompositeLit)
		if !ok {
			continue
		}
		seen := false
		for _, selt := range slit.Elts {
			kv, ok := selt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			id, ok := kv.Key.(*ast.Ident)
			if !ok || id.Name != field {
				continue
			}
			if seen {
				r.recordEvidenceUnresolved(kv.Pos(), "field %q set twice in struct literal", field)
				return true
			}
			seen = true
		}
	}
	return false
}

// resolveDenseSequence validates that a slice or array composite literal has
// dense, complete index coverage with no holes or omitted zero elements.
// For a fixed-length array [N]T, all N indices 0..N-1 must be populated.
// Returns element expressions in index order 0..len-1.
func (r *Run) resolveDenseSequence(tp *TypedPackage, lit *ast.CompositeLit, fixedLen int64) ([]ast.Expr, bool) {
	if len(lit.Elts) == 0 {
		if fixedLen > 0 {
			r.recordEvidenceUnresolved(lit.Pos(), "array literal omits elements (expected %d, got 0)", fixedLen)
			return nil, false
		}
		return []ast.Expr{}, true
	}
	byIdx := make(map[int64]ast.Expr, len(lit.Elts))
	var nextIdx int64
	var maxIdx int64 = -1
	for _, elt := range lit.Elts {
		var idx int64
		var val ast.Expr
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			tv, ok := tp.Info.Types[kv.Key]
			if !ok || tv.Value == nil || tv.Value.Kind() != constant.Int {
				r.recordEvidenceUnresolved(kv.Key.Pos(), "non-constant index in composite literal")
				return nil, false
			}
			v, exact := constant.Int64Val(tv.Value)
			if !exact || v < 0 {
				r.recordEvidenceUnresolved(kv.Key.Pos(), "invalid index in composite literal")
				return nil, false
			}
			idx = v
			val = kv.Value
		} else {
			idx = nextIdx
			val = elt
		}
		if _, dup := byIdx[idx]; dup {
			r.recordEvidenceUnresolved(elt.Pos(), "duplicate index %d in composite literal", idx)
			return nil, false
		}
		byIdx[idx] = val
		if idx > maxIdx {
			maxIdx = idx
		}
		nextIdx = idx + 1
	}
	wantLen := maxIdx + 1
	if fixedLen >= 0 && wantLen != fixedLen {
		r.recordEvidenceUnresolved(lit.Pos(), "incomplete array literal: got %d elements for length %d", len(byIdx), fixedLen)
		return nil, false
	}
	if int64(len(byIdx)) != wantLen {
		r.recordEvidenceUnresolved(lit.Pos(), "sparse composite literal has omitted index in 0..%d", maxIdx)
		return nil, false
	}
	out := make([]ast.Expr, wantLen)
	for i := int64(0); i < wantLen; i++ {
		e, ok := byIdx[i]
		if !ok {
			r.recordEvidenceUnresolved(lit.Pos(), "sparse composite literal omits index %d", i)
			return nil, false
		}
		out[i] = e
	}
	return out, true
}

// ArrayKeys returns one item per element of a package-level var initialized
// with a dense slice or array literal of keyed struct literals, extracting
// field according to proj. It describes the declared literal in the primary
// build context and rejects detected direct writes (assignments, dereference
// assignments, range assignments, address-taking, and mutating builtins) on
// the var within its package as unresolved; it does not track final runtime
// values across aliasing, other packages, method calls, or interprocedural
// effects.
func (r *Run) ArrayKeys(pkg, symbol, field string, proj Projection) []Item {
	r.validateProjection(proj)
	if strings.TrimSpace(field) == "" {
		r.Fatalf("ArrayKeys requires a field name")
	}
	if r.precheckDuplicateStructField(pkg, symbol, field) {
		return nil
	}
	tp, varObj, initExpr, ok := r.lookupPackageVar(pkg, symbol)
	if !ok {
		return nil
	}
	var elemType types.Type
	var fixedLen int64 = -1
	switch u := varObj.Type().Underlying().(type) {
	case *types.Slice:
		elemType = u.Elem()
	case *types.Array:
		elemType = u.Elem()
		fixedLen = u.Len()
	default:
		r.recordEvidenceUnresolved(varObj.Pos(), "%s.%s is not a slice or array", pkg, symbol)
		return nil
	}
	if ptr, ok := elemType.Underlying().(*types.Pointer); ok {
		elemType = ptr.Elem()
	}
	if _, ok := elemType.Underlying().(*types.Struct); !ok {
		r.recordEvidenceUnresolved(varObj.Pos(), "%s.%s element type is not a struct", pkg, symbol)
		return nil
	}

	lit, ok := ast.Unparen(initExpr).(*ast.CompositeLit)
	if !ok {
		r.recordEvidenceUnresolved(initExpr.Pos(), "%s.%s is not initialized with a composite literal", pkg, symbol)
		return nil
	}
	elts, ok := r.resolveDenseSequence(tp, lit, fixedLen)
	if !ok {
		return nil
	}
	items := make([]Item, 0, len(elts))
	for _, elt := range elts {
		elt = ast.Unparen(elt)
		if u, ok := elt.(*ast.UnaryExpr); ok && u.Op == token.AND {
			elt = ast.Unparen(u.X)
		}
		slit, ok := elt.(*ast.CompositeLit)
		if !ok {
			r.recordEvidenceUnresolved(elt.Pos(), "element in %s.%s is not a struct literal", pkg, symbol)
			return nil
		}
		var fieldExpr ast.Expr
		fieldCount := 0
		for _, selt := range slit.Elts {
			kv, ok := selt.(*ast.KeyValueExpr)
			if !ok {
				r.recordEvidenceUnresolved(selt.Pos(), "unkeyed struct literal in %s.%s", pkg, symbol)
				return nil
			}
			id, ok := kv.Key.(*ast.Ident)
			if ok && id.Name == field {
				fieldCount++
				if fieldCount > 1 {
					r.recordEvidenceUnresolved(kv.Pos(), "field %q set twice in struct literal", field)
					return nil
				}
				fieldExpr = kv.Value
			}
		}
		if fieldCount == 0 {
			r.recordEvidenceUnresolved(slit.Pos(), "field %q not set in struct literal", field)
			return nil
		}
		key, ok := r.extractExprKey(tp, fieldExpr, proj)
		if !ok {
			return nil
		}
		file, line, col := r.corpusFileLineCol(fieldExpr.Pos())
		items = append(items, Item{
			pos:  fieldExpr.Pos(),
			site: InputSite{File: file, Line: line, Column: col, Key: key},
			proj: proj,
		})
	}
	return items
}

// MapKeys returns one item per key of a package-level var initialized with a
// map literal, extracting each key according to proj. It describes the
// declared literal in the primary build context and rejects detected direct
// writes (assignments, dereference assignments, range assignments,
// address-taking, and mutating builtins) on the var within its package as
// unresolved; it does not track final runtime values across aliasing, other
// packages, method calls, or interprocedural effects.
func (r *Run) MapKeys(pkg, symbol string, proj Projection) []Item {
	r.validateProjection(proj)
	tp, varObj, initExpr, ok := r.lookupPackageVar(pkg, symbol)
	if !ok {
		return nil
	}
	if _, ok := varObj.Type().Underlying().(*types.Map); !ok {
		r.recordEvidenceUnresolved(varObj.Pos(), "%s.%s is not a map", pkg, symbol)
		return nil
	}
	lit, ok := ast.Unparen(initExpr).(*ast.CompositeLit)
	if !ok {
		r.recordEvidenceUnresolved(initExpr.Pos(), "%s.%s is not initialized with a map literal", pkg, symbol)
		return nil
	}
	items := make([]Item, 0, len(lit.Elts))
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			r.recordEvidenceUnresolved(elt.Pos(), "map entry in %s.%s is not a key-value pair", pkg, symbol)
			return nil
		}
		key, ok := r.extractExprKey(tp, kv.Key, proj)
		if !ok {
			return nil
		}
		file, line, col := r.corpusFileLineCol(kv.Key.Pos())
		items = append(items, Item{
			pos:  kv.Key.Pos(),
			site: InputSite{File: file, Line: line, Column: col, Key: key},
			proj: proj,
		})
	}
	return items
}

// Strings returns one value-projected item per element of a package-level var
// initialized with a dense []string or string array literal. It describes the
// declared literal in the primary build context and rejects detected direct
// writes (assignments, dereference assignments, range assignments,
// address-taking, and mutating builtins) on the var within its package as
// unresolved; it does not track final runtime values across aliasing, other
// packages, method calls, or interprocedural effects.
func (r *Run) Strings(pkg, symbol string) []Item {
	tp, varObj, initExpr, ok := r.lookupPackageVar(pkg, symbol)
	if !ok {
		return nil
	}
	var elemType types.Type
	var fixedLen int64 = -1
	switch u := varObj.Type().Underlying().(type) {
	case *types.Slice:
		elemType = u.Elem()
	case *types.Array:
		elemType = u.Elem()
		fixedLen = u.Len()
	default:
		r.recordEvidenceUnresolved(varObj.Pos(), "%s.%s is not a string slice or array", pkg, symbol)
		return nil
	}
	basic, ok := elemType.Underlying().(*types.Basic)
	if !ok || basic.Kind() != types.String {
		r.recordEvidenceUnresolved(varObj.Pos(), "%s.%s element type is not string", pkg, symbol)
		return nil
	}
	lit, ok := ast.Unparen(initExpr).(*ast.CompositeLit)
	if !ok {
		r.recordEvidenceUnresolved(initExpr.Pos(), "%s.%s is not initialized with a slice or array literal", pkg, symbol)
		return nil
	}
	elts, ok := r.resolveDenseSequence(tp, lit, fixedLen)
	if !ok {
		return nil
	}
	items := make([]Item, 0, len(elts))
	for _, elt := range elts {
		key, ok := r.extractExprKey(tp, elt, Value)
		if !ok {
			return nil
		}
		file, line, col := r.corpusFileLineCol(elt.Pos())
		items = append(items, Item{
			pos:  elt.Pos(),
			site: InputSite{File: file, Line: line, Column: col, Key: key},
			proj: Value,
		})
	}
	return items
}
