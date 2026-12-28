package snib

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/mod/modfile"
)

type importSpec struct {
	alias string
	path  string
}

type funcSpan struct {
	name    string
	site    string
	hasBody bool
	start   int
	end     int
}

type declKind uint8

const (
	declOther declKind = iota
	declFunc
	declType
	declVar
	declConst
	declMember
)

func (k declKind) objKind() ObjectKind {
	switch k {
	case declFunc:
		return ObjFunc
	case declType:
		return ObjType
	case declVar:
		return ObjVar
	case declConst:
		return ObjConst
	default:
		return ObjUnknown
	}
}

type declEntry struct {
	file        *GoFile
	kind        declKind
	hasBody     bool
	constStr    string
	hasConstStr bool
}

type indexedDecl struct {
	name        string
	kind        declKind
	hasBody     bool
	constStr    string
	hasConstStr bool
}

// GoFile is one indexed source file. Rel and Dir are relative to the module.
// Full syntax trees and source bytes are loaded on demand so the shared corpus
// retains only compact metadata, imports, and declaration/function indexes.
type GoFile struct {
	Rel     string
	Dir     string
	path    string
	Pkg     string
	PkgName string
	IsTest  bool

	corpus           *GoCorpus
	rawImports       []importSpec
	importsOnce      sync.Once
	imports          map[string]string
	hasUnknownImport bool
	allImports       []string
	dots             []string
	funcs            []funcSpan
	sha256           [sha256.Size]byte

	mu             sync.Mutex
	tokenFile      *token.File
	cachedAST      *ast.File
	cachedSyn      *fileSynIndex
	onDemandParses atomic.Int64
	unknownImports map[string]bool
	ignoreOnly     bool
}

// GoCorpus is every Go file below Layout.GoRoots, indexed once with comments
// validated. Full syntax trees are parsed on demand per file.
type GoCorpus struct {
	Fset         *token.FileSet
	Module       string
	ModuleDir    string
	layout       Layout
	baseEnv      []string
	baseFlags    []string
	fixture      bool
	files        []*GoFile
	byRel        map[string]*GoFile
	byPath       map[string]*GoFile
	decls        map[string][]declEntry
	testDecls    map[string][]declEntry
	testPackages map[string]map[string]bool
	outsideDecls map[string][]declEntry
	libPkgs      map[string]bool
	dirPkg       map[string]string
	modPkgNames  map[string]string

	listOnce       sync.Once
	listed         []listedPackage
	listErr        error
	listDone       atomic.Bool
	coverage       map[string]fileCoverage
	listedPkgNames map[string]string

	extListOnce sync.Once
	extPkgNames map[string]string
	extListErr  error
	extNameErrs map[string]error
}

// Declaration is one top-level declaration, a method, or a struct field.
type Declaration struct {
	File *GoFile
	Node ast.Node
	Pos  token.Pos
}

// Go returns the indexed Go corpus; a load or parse failure ends the check.
func (c *Corpus) Go() *GoCorpus {
	c.goOnce.Do(func() {
		c.parses.Add(1)
		fixEnv, err := c.fixtureEnv()
		if err != nil {
			c.goErr = err
			return
		}
		rc := c.layout.resolvedContexts()[0]
		c.goSrc, c.goErr = parseGo(c.ModuleDir(), c.layout, rc.goEnv(fixEnv), rc.goListFlags(), c.fixture)
	})
	if c.goErr != nil {
		panic(abort{fmt.Errorf("load Go corpus: %w", c.goErr)})
	}
	return c.goSrc
}

func parseGo(moduleDir string, layout Layout, baseEnv, baseFlags []string, fixture bool) (*GoCorpus, error) {
	roots := layout.goRoots()
	moduleDir, err := filepath.EvalSymlinks(moduleDir)
	if err != nil {
		return nil, err
	}
	modData, err := os.ReadFile(filepath.Join(moduleDir, "go.mod"))
	if err != nil {
		return nil, err
	}
	module := modfile.ModulePath(modData)
	if module == "" {
		return nil, errors.New("go.mod declares no module")
	}
	seen := map[string]bool{}
	var paths []string
	for _, root := range roots {
		norm := cleanRel(root)
		dir := moduleDir
		if norm != "" && norm != "." {
			dir = filepath.Join(moduleDir, filepath.FromSlash(norm))
		}
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(dir, func(p string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := entry.Name()
			if entry.IsDir() {
				if p != dir && (name == "testdata" || name == "vendor" || name == "node_modules" ||
					strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(name, ".go") {
				if !entry.Type().IsRegular() {
					return fmt.Errorf("%s is not a regular file", p)
				}
				if !seen[p] {
					seen[p] = true
					paths = append(paths, p)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no Go files below %s", moduleDir)
	}
	sort.Strings(paths)

	g := &GoCorpus{
		Fset:         token.NewFileSet(),
		Module:       module,
		ModuleDir:    moduleDir,
		layout:       layout,
		baseEnv:      baseEnv,
		baseFlags:    baseFlags,
		fixture:      fixture,
		files:        make([]*GoFile, len(paths)),
		byRel:        make(map[string]*GoFile, len(paths)),
		byPath:       make(map[string]*GoFile, len(paths)),
		decls:        map[string][]declEntry{},
		testDecls:    map[string][]declEntry{},
		testPackages: map[string]map[string]bool{},
		outsideDecls: map[string][]declEntry{},
		libPkgs:      map[string]bool{},
		dirPkg:       map[string]string{},
		modPkgNames:  map[string]string{},
	}
	fileDecls := make([][]indexedDecl, len(paths))
	errs := make([]error, len(paths))
	var wg sync.WaitGroup
	next := make(chan int)
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range next {
				g.files[idx], fileDecls[idx], errs[idx] = g.indexFile(paths[idx])
			}
		}()
	}
	for i := range paths {
		next <- i
	}
	close(next)
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	mainPkgs := map[string]bool{}
	dirNonMain := map[string]string{}
	dirConflict := map[string]bool{}
	for _, f := range g.files {
		g.byRel[f.Rel] = f
		g.byPath[f.path] = f
		if !f.IsTest && !f.ignoreOnly {
			if f.PkgName == "main" {
				mainPkgs[f.Pkg] = true
			} else if f.PkgName != "" {
				g.libPkgs[f.Pkg] = true
				if prev, ok := dirNonMain[f.Pkg]; ok && prev != f.PkgName {
					dirConflict[f.Pkg] = true
				} else {
					dirNonMain[f.Pkg] = f.PkgName
				}
			}
		}
	}
	for pkg, name := range dirNonMain {
		if !dirConflict[pkg] {
			g.dirPkg[pkg] = name
		}
	}
	for pkg := range mainPkgs {
		if !g.libPkgs[pkg] {
			g.dirPkg[pkg] = "main"
		}
	}
	modPkgConflict := map[string]bool{}
	for i, f := range g.files {
		if f.isOutsideDirPkg() {
			for _, d := range fileDecls[i] {
				key := f.outsideDeclKey(d.name)
				g.outsideDecls[key] = append(g.outsideDecls[key], declEntry{
					file:        f,
					kind:        d.kind,
					hasBody:     d.hasBody,
					constStr:    d.constStr,
					hasConstStr: d.hasConstStr,
				})
			}
			continue
		}
		if !f.IsTest {
			if f.PkgName != "" && f.PkgName != "main" {
				if prev, ok := g.modPkgNames[f.Pkg]; ok && prev != f.PkgName {
					modPkgConflict[f.Pkg] = true
				} else {
					g.modPkgNames[f.Pkg] = f.PkgName
				}
			}
			for _, d := range fileDecls[i] {
				key := f.Pkg + "." + d.name
				g.decls[key] = append(g.decls[key], declEntry{
					file:        f,
					kind:        d.kind,
					hasBody:     d.hasBody,
					constStr:    d.constStr,
					hasConstStr: d.hasConstStr,
				})
			}
		} else {
			prefix := f.testDeclPrefix()
			pkg := f.ownPkgPath()
			if g.testPackages[pkg] == nil {
				g.testPackages[pkg] = map[string]bool{}
			}
			g.testPackages[pkg][prefix] = true
			for _, d := range fileDecls[i] {
				key := prefix + d.name
				g.testDecls[key] = append(g.testDecls[key], declEntry{
					file:        f,
					kind:        d.kind,
					hasBody:     d.hasBody,
					constStr:    d.constStr,
					hasConstStr: d.hasConstStr,
				})
			}
		}
	}
	for pkg := range modPkgConflict {
		delete(g.modPkgNames, pkg)
	}
	return g, nil
}

func (g *GoCorpus) indexFile(abs string) (*GoFile, []indexedDecl, error) {
	src, err := os.ReadFile(abs)
	if err != nil {
		return nil, nil, err
	}
	tmpFset := token.NewFileSet()
	file, err := parser.ParseFile(tmpFset, abs, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	rel, err := filepath.Rel(g.ModuleDir, abs)
	if err != nil {
		return nil, nil, err
	}
	rel = filepath.ToSlash(rel)
	dir := path.Dir(rel)
	pkgPath := g.Module
	if dir != "." && dir != "" {
		pkgPath = g.Module + "/" + dir
	}
	f := &GoFile{
		Rel:        rel,
		Dir:        dir,
		path:       abs,
		Pkg:        pkgPath,
		PkgName:    file.Name.Name,
		IsTest:     strings.HasSuffix(rel, "_test.go"),
		corpus:     g,
		sha256:     sha256.Sum256(src),
		ignoreOnly: requiresIgnoreTag(file),
	}
	if len(file.Imports) > 0 {
		f.allImports = make([]string, 0, len(file.Imports))
		f.rawImports = make([]importSpec, 0, len(file.Imports))
	}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, nil, err
		}
		if !slices.Contains(f.allImports, importPath) {
			f.allImports = append(f.allImports, importPath)
		}
		alias := ""
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		switch alias {
		case ".":
			f.dots = append(f.dots, importPath)
		case "_":
		default:
			f.rawImports = append(f.rawImports, importSpec{alias: alias, path: importPath})
		}
	}

	tf := tmpFset.File(file.Pos())
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			f.funcs = append(f.funcs, funcSpan{
				name:    fn.Name.Name,
				site:    funcSiteName(fn),
				hasBody: fn.Body != nil,
				start:   tf.Offset(fn.Pos()),
				end:     tf.Offset(fn.End()),
			})
		}
	}

	decls := extractDecls(file)
	return f, decls, nil
}

func extractDecls(file *ast.File) []indexedDecl {
	var out []indexedDecl
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if recv := ReceiverType(d); recv != "" {
				name = recv + "." + name
			}
			out = append(out, indexedDecl{name: name, kind: declFunc, hasBody: d.Body != nil})
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					out = append(out, indexedDecl{name: s.Name.Name, kind: declType})
					indexMembers(s, func(member string, _ token.Pos) {
						out = append(out, indexedDecl{name: s.Name.Name + "." + member, kind: declMember})
					})
				case *ast.ValueSpec:
					vk := declVar
					if d.Tok == token.CONST {
						vk = declConst
					}
					for i, name := range s.Names {
						var constStr string
						var hasConstStr bool
						if i < len(s.Values) {
							constStr, hasConstStr = LiteralString(s.Values[i])
						}
						out = append(out, indexedDecl{
							name:        name.Name,
							kind:        vk,
							constStr:    constStr,
							hasConstStr: hasConstStr,
						})
					}
				}
			}
		}
	}
	return out
}

func findDeclInAST(file *ast.File, want string) (ast.Node, token.Pos, bool) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if recv := ReceiverType(d); recv != "" {
				name = recv + "." + name
			}
			if name == want {
				return d, d.Name.Pos(), true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Name.Name == want {
						return s, s.Name.Pos(), true
					}
					var foundPos token.Pos
					var found bool
					indexMembers(s, func(member string, pos token.Pos) {
						if !found && s.Name.Name+"."+member == want {
							foundPos = pos
							found = true
						}
					})
					if found {
						return s, foundPos, true
					}
				case *ast.ValueSpec:
					for _, name := range s.Names {
						if name.Name == want {
							return s, name.Pos(), true
						}
					}
				}
			}
		}
	}
	return nil, token.NoPos, false
}

func (f *GoFile) readVerifiedSource() ([]byte, error) {
	src, err := os.ReadFile(f.path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.Rel, err)
	}
	if sha256.Sum256(src) != f.sha256 {
		return nil, fmt.Errorf("%s changed after Go corpus index was built", f.Rel)
	}
	return src, nil
}

// Syntax parses and returns f's syntax tree on demand, caching the result.
// Each GoFile registers at most one token.File in GoCorpus.Fset; re-parses
// after eviction align a temporary FileSet to that base so positions remain
// identical without growing GoCorpus.Fset.
func (f *GoFile) Syntax() *ast.File {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cachedAST != nil {
		return f.cachedAST
	}
	src, err := f.readVerifiedSource()
	if err != nil {
		panic(abort{err})
	}
	var file *ast.File
	if f.tokenFile == nil {
		file, err = parser.ParseFile(f.corpus.Fset, f.path, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			panic(abort{fmt.Errorf("parse %s: %w", f.Rel, err)})
		}
		f.tokenFile = f.corpus.Fset.File(file.Pos())
	} else {
		tmpFset := token.NewFileSet()
		if base := f.tokenFile.Base(); base > 1 {
			tmpFset.AddFile("", 1, base-2)
		}
		file, err = parser.ParseFile(tmpFset, f.path, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			panic(abort{fmt.Errorf("parse %s: %w", f.Rel, err)})
		}
		if gotBase := tmpFset.File(file.Pos()).Base(); gotBase != f.tokenFile.Base() {
			panic(abort{fmt.Errorf("re-parse %s: position base %d != %d", f.Rel, gotBase, f.tokenFile.Base())})
		}
	}
	f.onDemandParses.Add(1)
	f.cachedAST = file
	return file
}

func (f *GoFile) hasCachedAST() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cachedAST != nil
}

func (f *GoFile) evictAST() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cachedAST = nil
	f.cachedSyn = nil
}

// Bytes reads f's raw source bytes on demand without retaining them in the corpus.
func (f *GoFile) Bytes() []byte {
	src, err := f.readVerifiedSource()
	if err != nil {
		panic(abort{err})
	}
	return src
}

func (f *GoFile) hasFuncName(name string) bool {
	for _, fn := range f.funcs {
		if fn.name == name {
			return true
		}
	}
	return false
}

func (f *GoFile) hasAnyFuncBody() bool {
	for _, fn := range f.funcs {
		if fn.hasBody {
			return true
		}
	}
	return false
}

// Pkg turns a module-relative directory into its import path. "." or "" returns
// the module path itself.
func (g *GoCorpus) Pkg(dir string) string {
	dir = strings.Trim(cleanRel(dir), "/")
	if dir == "" || dir == "." {
		return g.Module
	}
	return g.Module + "/" + dir
}

// Position renders pos with a module-relative file name.
func (g *GoCorpus) Position(pos token.Pos) string {
	p := g.Fset.Position(pos)
	if rel, err := filepath.Rel(g.ModuleDir, p.Filename); err == nil {
		p.Filename = filepath.ToSlash(rel)
	}
	return fmt.Sprintf("%s:%d", p.Filename, p.Line)
}

func (g *GoCorpus) fileLine(pos token.Pos) (string, int) {
	file, line, _ := g.fileLineCol(pos)
	return file, line
}

func (g *GoCorpus) fileLineCol(pos token.Pos) (string, int, int) {
	if !pos.IsValid() {
		return "", 0, 0
	}
	p := g.Fset.Position(pos)
	if p.Filename == "" {
		return "", p.Line, p.Column
	}
	if rel, err := filepath.Rel(g.ModuleDir, p.Filename); err == nil {
		p.Filename = filepath.ToSlash(rel)
	}
	return p.Filename, p.Line, p.Column
}

// File returns the file at a module-relative path, if indexed.
func (g *GoCorpus) file(rel string) (*GoFile, bool) {
	f, ok := g.byRel[cleanRel(rel)]
	return f, ok
}

// isOutsideDirPkg reports whether a non-test file is outside its directory's
// package: either its package clause differs from the clause of the files that
// do not require the ignore build tag, or it is package main beside a library.
// A directory with only ignored files keeps all of its files inside.
func (f *GoFile) isOutsideDirPkg() bool {
	if f == nil || f.IsTest || f.corpus == nil {
		return false
	}
	if f.PkgName == "main" && f.corpus.libPkgs[f.Pkg] {
		return true
	}
	if dirPkg := f.corpus.dirPkg[f.Pkg]; dirPkg != "" && f.PkgName != dirPkg {
		return true
	}
	return false
}

func (f *GoFile) outsideDeclKey(name string) string {
	return f.Pkg + "\x00" + f.PkgName + "." + name
}

func requiresIgnoreTag(file *ast.File) bool {
	for _, g := range file.Comments {
		if g.Pos() > file.Package {
			break
		}
		for _, c := range g.List {
			text := strings.TrimSpace(c.Text)
			if !constraint.IsGoBuild(text) && !constraint.IsPlusBuild(text) {
				continue
			}
			expr, err := constraint.Parse(text)
			if err != nil {
				continue
			}
			if requiresIgnoreExpr(expr, false) {
				return true
			}
		}
	}
	return false
}

func requiresIgnoreExpr(expr constraint.Expr, neg bool) bool {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		return !neg && e.Tag == "ignore"
	case *constraint.NotExpr:
		return requiresIgnoreExpr(e.X, !neg)
	case *constraint.AndExpr:
		if neg {
			return requiresIgnoreExpr(e.X, true) && requiresIgnoreExpr(e.Y, true)
		}
		return requiresIgnoreExpr(e.X, false) || requiresIgnoreExpr(e.Y, false)
	case *constraint.OrExpr:
		if neg {
			return requiresIgnoreExpr(e.X, true) || requiresIgnoreExpr(e.Y, true)
		}
		return requiresIgnoreExpr(e.X, false) && requiresIgnoreExpr(e.Y, false)
	default:
		return false
	}
}

// agreedDeclKind returns the common declKind when every entry agrees on it.
func agreedDeclKind(entries []declEntry) (declKind, bool) {
	if len(entries) == 0 {
		return declOther, false
	}
	k := entries[0].kind
	for _, e := range entries[1:] {
		if e.kind != k {
			return declOther, false
		}
	}
	return k, true
}

// agreedConstString returns the common string value when every entry is a
// constant with a known string value and all entries agree.
func agreedConstString(entries []declEntry) (string, bool) {
	if len(entries) == 0 {
		return "", false
	}
	first := entries[0]
	if first.kind != declConst || !first.hasConstStr {
		return "", false
	}
	for _, e := range entries[1:] {
		if e.kind != declConst || !e.hasConstStr || e.constStr != first.constStr {
			return "", false
		}
	}
	return first.constStr, true
}

// hasDecl reports whether a production declaration exists without parsing its AST.
func (g *GoCorpus) hasDecl(pkg, name string) bool {
	return len(g.decls[pkg+"."+name]) > 0
}

// hasFunc reports whether a production function or method with a body exists
// without parsing its AST.
func (g *GoCorpus) hasFunc(pkg, name string) bool {
	for _, d := range g.decls[pkg+"."+name] {
		if d.kind == declFunc && d.hasBody {
			return true
		}
	}
	return false
}

// Decl looks up a production declaration by import path and name, parsing only
// the declaring file on demand. Methods and fields are named Type.Member.
func (g *GoCorpus) decl(pkg, name string) (Declaration, bool) {
	entries := g.decls[pkg+"."+name]
	if len(entries) == 0 {
		return Declaration{}, false
	}
	for _, entry := range entries {
		if entry.kind == declFunc && entry.hasBody {
			if node, pos, found := findDeclInAST(entry.file.Syntax(), name); found {
				return Declaration{File: entry.file, Node: node, Pos: pos}, true
			}
		}
	}
	entry := entries[0]
	node, pos, found := findDeclInAST(entry.file.Syntax(), name)
	if !found {
		return Declaration{}, false
	}
	return Declaration{File: entry.file, Node: node, Pos: pos}, true
}

func indexMembers(s *ast.TypeSpec, add func(string, token.Pos)) {
	var fields *ast.FieldList
	switch t := s.Type.(type) {
	case *ast.StructType:
		fields = t.Fields
	case *ast.InterfaceType:
		fields = t.Methods
	}
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		for _, name := range field.Names {
			add(name.Name, name.Pos())
		}
		if len(field.Names) == 0 {
			if name := typeName(field.Type); name != "" {
				add(name, field.Pos())
			}
		}
	}
}

// ReceiverType returns a method's receiver type name without pointer or type
// parameters, or "" for a function.
func ReceiverType(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	return typeName(fn.Recv.List[0].Type)
}

// TypeName returns the bare name of a type expression: T, *T, pkg.T, T[P].
func TypeName(expr ast.Expr) string { return typeName(expr) }

func typeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return typeName(t.X)
	case *ast.IndexExpr:
		return typeName(t.X)
	case *ast.IndexListExpr:
		return typeName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return t.Sel.Name
	}
	return ""
}

func (f *GoFile) resolvedImports() (map[string]string, bool) {
	f.importsOnce.Do(func() {
		f.imports = make(map[string]string, len(f.rawImports))
		for _, spec := range f.rawImports {
			if spec.alias != "" {
				f.imports[spec.alias] = spec.path
				continue
			}
			if spec.path == "C" {
				f.imports["C"] = "C"
				continue
			}
			if f.corpus == nil {
				f.hasUnknownImport = true
				if f.unknownImports == nil {
					f.unknownImports = map[string]bool{}
				}
				f.unknownImports[spec.path] = true
				continue
			}
			if name, ok := f.corpus.importPkgName(spec.path); ok {
				f.imports[name] = spec.path
			} else {
				f.hasUnknownImport = true
				if f.unknownImports == nil {
					f.unknownImports = map[string]bool{}
				}
				f.unknownImports[spec.path] = true
			}
		}
	})
	return f.imports, f.hasUnknownImport
}

// The listing is shared. Only surface a missing import when a reference
// cannot be resolved in the file that needs its package name.
func (f *GoFile) importNameError() error {
	f.resolvedImports()
	for _, spec := range f.rawImports {
		if f.unknownImports[spec.path] {
			if err := f.corpus.extNameErrs[spec.path]; err != nil {
				return err
			}
		}
	}
	return nil
}

func (f *GoFile) isUnknownImport(importPath string) bool {
	f.resolvedImports()
	return f.unknownImports[importPath]
}

func (g *GoCorpus) importPkgName(importPath string) (string, bool) {
	if importPath == "C" {
		return "C", true
	}
	if name, ok := g.modPkgNames[importPath]; ok && name != "" {
		return name, true
	}
	return g.externalPkgName(importPath)
}

func (g *GoCorpus) externalPkgName(importPath string) (string, bool) {
	g.extListOnce.Do(func() {
		g.extPkgNames, g.extListErr = g.loadExternalPkgNames()
	})
	if g.extListErr != nil {
		panic(abort{fmt.Errorf("list import package names: %w", g.extListErr)})
	}
	name, ok := g.extPkgNames[importPath]
	return name, ok && name != ""
}

func (g *GoCorpus) loadExternalPkgNames() (map[string]string, error) {
	need := map[string]bool{}
	for _, f := range g.files {
		for _, spec := range f.rawImports {
			if spec.alias != "" || spec.path == "C" {
				continue
			}
			if _, ok := g.modPkgNames[spec.path]; ok {
				continue
			}
			need[spec.path] = true
		}
	}
	if len(need) == 0 {
		return nil, nil
	}
	names := make(map[string]string, len(need))
	if g.listDone.Load() {
		for p := range need {
			if name, ok := g.listedPkgNames[p]; ok && name != "" {
				names[p] = name
				delete(need, p)
			}
		}
	}
	if len(need) == 0 {
		return names, nil
	}
	listed, err := goListNames(g.ModuleDir, g.baseEnv, g.baseFlags, sortedKeys(need))
	if err != nil {
		return nil, err
	}
	g.extNameErrs = make(map[string]error)
	for _, pkg := range listed {
		if pkg.Error != nil && g.fixture {
			g.extNameErrs[pkg.ImportPath] = g.listError(pkg)
		}
		if pkg.Error == nil && pkg.Name != "" {
			names[pkg.ImportPath] = pkg.Name
		}
	}
	return names, nil
}

// fileCoverage states whether f is covered by the type checker and why if it is
// not. A toolchain listing failure ends the check.
func (g *GoCorpus) fileCoverage(f *GoFile) fileCoverage {
	if f == nil {
		return coverageNotListed
	}
	if isExcludedByTypeCheck(f.Dir, g.layout) {
		return coverageExcludedLayout
	}
	if _, err := g.listPackages(); err != nil {
		panic(abort{fmt.Errorf("list Go packages for coverage: %w", err)})
	}
	if cov, ok := g.coverage[f.path]; ok {
		return cov
	}
	return coverageNotListed
}

// coverage states whether f is covered by the type checker and why if it is not.
func (f *GoFile) coverage() fileCoverage {
	if f == nil || f.corpus == nil {
		return coverageNotListed
	}
	return f.corpus.fileCoverage(f)
}

// ImportPath returns the path a local package name refers to in f, determined
// from explicit aliases, indexed module package clauses, and toolchain listings.
func (f *GoFile) importPath(name string) (string, bool) {
	imports, _ := f.resolvedImports()
	p, ok := imports[name]
	return p, ok
}

// Imports reports whether f imports path under any name, blank included.
func (f *GoFile) Imports(importPath string) bool {
	return slices.Contains(f.allImports, importPath)
}

// DotImports reports whether f imports path with a dot.
func (f *GoFile) DotImports(importPath string) bool {
	return slices.Contains(f.dots, importPath)
}

// Files returns every indexed file.
func (g *GoCorpus) Files() []*GoFile { return g.files }

// Line returns the 1-based line of pos.
func (g *GoCorpus) Line(pos token.Pos) int { return g.Fset.Position(pos).Line }

// Source returns the source text of node.
func (f *GoFile) Source(g *GoCorpus, node ast.Node) string {
	tf := g.Fset.File(node.Pos())
	src := f.Bytes()
	return string(src[tf.Offset(node.Pos()):tf.Offset(node.End())])
}
