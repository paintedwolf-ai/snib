package snib

import (
	"errors"
	"go/ast"
	"os"
	"strings"
)

// Anchor is something an invariant depends on. A missing anchor fails the
// invariant, so renaming what it guards cannot silence it.
type Anchor interface {
	String() string
	resolve(*Corpus) error
}

type anchorFunc struct {
	name      string
	file      string
	moduleRel bool
	fn        func(*Corpus) error
}

func (a anchorFunc) String() string { return a.name }

func (a anchorFunc) resolve(c *Corpus) (err error) {
	defer func() {
		if p := recover(); p != nil {
			failure, ok := p.(abort)
			if !ok {
				panic(p)
			}
			err = failure
		}
	}()
	return a.fn(c)
}

// AnchorFunc anchors on a custom lookup, such as a catalog or document key.
// The lookup may read the corpus; a load failure ends the check.
func AnchorFunc(name string, fn func(*Corpus) error) Anchor {
	return anchorFunc{name: name, fn: fn}
}

// File anchors on a non-empty repository file.
func File(rel string) Anchor {
	return anchorFunc{name: "file " + rel, file: cleanRel(rel), fn: func(c *Corpus) error {
		_, err := c.readFile(rel)
		return err
	}}
}

// Dir anchors on a repository directory.
func Dir(rel string) Anchor {
	return AnchorFunc("dir "+rel, func(c *Corpus) error {
		info, err := os.Stat(c.Path(rel))
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("not a directory")
		}
		return nil
	})
}

// GoPath anchors on a parsed Go file, relative to the module.
func GoPath(rel string) Anchor {
	return anchorFunc{name: "go file " + rel, file: cleanRel(rel), moduleRel: true, fn: func(c *Corpus) error {
		if _, ok := c.Go().file(rel); !ok {
			return errors.New("not in the Go corpus")
		}
		return nil
	}}
}

// Package anchors on a module directory holding production Go files.
func Package(dir string) Anchor {
	norm := cleanRel(dir)
	return AnchorFunc("package "+dir, func(c *Corpus) error {
		for _, f := range c.Go().files {
			if f.Dir == norm && !f.IsTest {
				return nil
			}
		}
		return errors.New("no production files")
	})
}

// Decl anchors on a production declaration in a module directory. Methods,
// struct fields and interface methods are named Type.Member.
func Decl(dir, name string) Anchor {
	return AnchorFunc(dir+"."+name, func(c *Corpus) error {
		g := c.Go()
		if !g.hasDecl(g.Pkg(dir), name) {
			return errors.New("not declared")
		}
		return nil
	})
}

// Func anchors on a production function or method with a body.
func Func(dir, name string) Anchor {
	return AnchorFunc("func "+dir+"."+name, func(c *Corpus) error {
		g := c.Go()
		if !g.hasDecl(g.Pkg(dir), name) {
			return errors.New("not declared")
		}
		if !g.hasFunc(g.Pkg(dir), name) {
			return errors.New("not a function with a body")
		}
		return nil
	})
}

// Named anchors on a production function or method named name at or below a
// module directory, whatever its receiver.
func Named(dir, name string) Anchor {
	return AnchorFunc("func named "+name+" below "+dir, func(c *Corpus) error {
		for _, f := range c.Go().files {
			if f.IsTest || f.isOutsideDirPkg() || !Under(f, dir) {
				continue
			}
			if f.hasFuncName(name) {
				return nil
			}
		}
		return errors.New("not declared")
	})
}

// GoFiles returns the Go files below each module-relative dir that keep
// accepts. Every dir must contribute at least one file.
func (r *Run) GoFiles(keep func(*GoFile) bool, dirs ...string) []*GoFile {
	if len(dirs) == 0 {
		r.Fatalf("Go selection names no directory")
	}
	g := r.Go()
	var out []*GoFile
	seen := make(map[string]bool)
	for _, dir := range dirs {
		dir = strings.Trim(cleanRel(dir), "/")
		n := 0
		for _, f := range g.files {
			if (dir == "." || f.Dir == dir || strings.HasPrefix(f.Dir, dir+"/") || f.Rel == dir) && keep(f) {
				if !seen[f.Rel] {
					seen[f.Rel] = true
					out = append(out, f)
				}
				n++
			}
		}
		r.Expect(n, "Go files below "+dir)
	}
	return out
}

// Production selects non-test files.
func Production(f *GoFile) bool { return !f.IsTest }

// Tests selects _test.go files.
func Tests(f *GoFile) bool { return f.IsTest }

// AnyGo selects every file.
func AnyGo(*GoFile) bool { return true }

// GoFile returns one parsed Go file by module-relative path.
func (r *Run) GoFile(rel string) *GoFile {
	f, ok := r.Go().file(rel)
	if !ok {
		r.Fatalf("Go file %s is not in the corpus", rel)
	}
	return f
}

// Declaration returns a production declaration or ends the check.
func (r *Run) Declaration(dir, name string) Declaration {
	g := r.Go()
	d, ok := g.decl(g.Pkg(dir), name)
	if !ok {
		r.Fatalf("%s.%s is not declared", dir, name)
	}
	return d
}

// FuncDecl returns a production function or method with a body.
func (r *Run) FuncDecl(dir, name string) *ast.FuncDecl {
	fn, ok := r.Declaration(dir, name).Node.(*ast.FuncDecl)
	if !ok || fn.Body == nil {
		r.Fatalf("%s.%s is not a function with a body", dir, name)
	}
	return fn
}

// FuncNamed returns the one production function or method named name in a
// module directory, whatever its receiver. None or several ends the check.
func (r *Run) FuncNamed(dir, name string) (*GoFile, *ast.FuncDecl) {
	norm := cleanRel(dir)
	var file *GoFile
	matches := 0
	for _, f := range r.Go().files {
		if f.IsTest || f.isOutsideDirPkg() || f.Dir != norm {
			continue
		}
		for _, fn := range f.funcs {
			if fn.hasBody && fn.name == name {
				matches++
				file = f
			}
		}
	}
	if matches == 0 {
		r.Fatalf("%s declares no function %s", dir, name)
	}
	if matches > 1 {
		r.Fatalf("%s declares %s more than once", dir, name)
	}
	for _, decl := range file.Syntax().Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && fn.Name.Name == name {
			return file, fn
		}
	}
	r.Fatalf("%s declares no function %s", dir, name)
	return nil, nil
}
