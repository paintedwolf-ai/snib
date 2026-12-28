package snib

import (
	"go/ast"
	"go/token"
	"strconv"
	"strings"
)

// Under reports whether f lies at or below any module-relative dir or is one of
// the named files.
func Under(f *GoFile, dirs ...string) bool {
	for _, dir := range dirs {
		dir = strings.Trim(cleanRel(dir), "/")
		if dir == "." || f.Rel == dir || f.Dir == dir || strings.HasPrefix(f.Dir, dir+"/") {
			return true
		}
	}
	return false
}

// Funcs visits every function declaration with a body.
func (f *GoFile) Funcs(visit func(fn *ast.FuncDecl)) {
	if !f.hasAnyFuncBody() {
		return
	}
	for _, decl := range f.Syntax().Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			visit(fn)
		}
	}
}

// FuncName is Name for a function and Type.Name for a method.
func FuncName(fn *ast.FuncDecl) string {
	if recv := ReceiverType(fn); recv != "" {
		return recv + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// EnclosingFunc returns the function declaration holding pos, or nil.
func (f *GoFile) EnclosingFunc(pos token.Pos) *ast.FuncDecl {
	file := f.Syntax()
	if f.corpus != nil {
		if tfPos := f.corpus.Fset.File(pos); tfPos != nil {
			if tfFile := f.corpus.Fset.File(file.Pos()); tfFile != nil {
				off := tfPos.Offset(pos)
				for _, decl := range file.Decls {
					if fn, ok := decl.(*ast.FuncDecl); ok && tfFile.Offset(fn.Pos()) <= off && off < tfFile.Offset(fn.End()) {
						return fn
					}
				}
				return nil
			}
		}
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Pos() <= pos && pos < fn.End() {
			return fn
		}
	}
	return nil
}

func funcSiteName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	expr := ast.Unparen(fn.Recv.List[0].Type)
	ptr := false
	if star, ok := expr.(*ast.StarExpr); ok {
		ptr = true
		expr = ast.Unparen(star.X)
	}
	name := typeName(expr)
	if name == "" {
		return fn.Name.Name
	}
	if ptr {
		return "(*" + name + ")." + fn.Name.Name
	}
	return name + "." + fn.Name.Name
}

// Site keys pos as "file:Func" for a function, "file:T.Name" or
// "file:(*T).Name" for a method, or "file:<package>" for a package-level
// declaration.
func (f *GoFile) Site(pos token.Pos) string {
	if f.corpus != nil {
		if tf := f.corpus.Fset.File(pos); tf != nil {
			off := tf.Offset(pos)
			for _, fn := range f.funcs {
				if fn.start <= off && off < fn.end {
					return f.Rel + ":" + fn.site
				}
			}
			return f.Rel + ":<package>"
		}
	}
	if fn := f.EnclosingFunc(pos); fn != nil {
		return f.Rel + ":" + funcSiteName(fn)
	}
	return f.Rel + ":<package>"
}

// LiteralString returns the value of a string literal expression.
// Use Run.StringValue to evaluate constant expressions.
func LiteralString(expr ast.Expr) (string, bool) {
	lit, ok := ast.Unparen(expr).(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

// StringLits visits every string literal below node, skipping import specs.
func StringLits(node ast.Node, visit func(lit *ast.BasicLit, value string)) {
	ast.Inspect(node, func(n ast.Node) bool {
		if _, ok := n.(*ast.ImportSpec); ok {
			return false
		}
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		if value, err := strconv.Unquote(lit.Value); err == nil {
			visit(lit, value)
		}
		return true
	})
}

// SelectorName returns "X.Sel" for a selector on an identifier, or "".
// It inspects AST spelling only and makes no identity claim: it does not
// resolve imports, aliases, shadowing, or types.
func SelectorName(expr ast.Expr) string {
	sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		return id.Name + "." + sel.Sel.Name
	}
	return ""
}

// CalleeName returns the called function's bare name: Name for Name(...),
// pkg.Name(...) and x.y.Name(...).
// It inspects AST spelling only and makes no identity claim: it does not
// resolve imports, aliases, shadowing, or types.
func CalleeName(call *ast.CallExpr) string {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	case *ast.IndexExpr:
		return CalleeName(&ast.CallExpr{Fun: fun.X})
	case *ast.IndexListExpr:
		return CalleeName(&ast.CallExpr{Fun: fun.X})
	}
	return ""
}

// CallExprs visits every call expression below node, including builtins,
// conversions, and calls through function variables, struct fields, or
// closures. It is a plain AST walk and makes no identity claim.
func CallExprs(node ast.Node, visit func(*ast.CallExpr)) {
	if node == nil || visit == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			visit(call)
		}
		return true
	})
}
