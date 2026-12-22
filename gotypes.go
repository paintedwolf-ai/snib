package snib

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Program is the module's production packages type-checked from the parsed
// corpus, for the host platform. Dependencies outside the module come from
// compiler export data. Files outside SourceRoots (tests and other GoRoots)
// are type-checked on demand per unit.
type Program struct {
	Fset     *token.FileSet
	Packages map[string]*TypedPackage
	// Order lists package paths with each package after its imports.
	Order  []string
	byFile map[*GoFile]*TypedPackage

	corpus         *GoCorpus
	layout         Layout
	imp            *programImporter
	onDemandUnits  *atomic.Int64
	onDemandChecks *atomic.Int64

	listingOnce sync.Once
	listingErr  error
	prodUnits   map[string]*onDemandUnit
	fileToUnit  map[*GoFile]*onDemandUnit
}

// PackageForFile returns the typed package owning f, if f is in the typed program.
func (p *Program) PackageForFile(f *GoFile) (*TypedPackage, bool) {
	if p == nil || f == nil {
		return nil, false
	}
	tp, ok := p.byFile[f]
	return tp, ok
}

type cgoTypeError struct {
	pos token.Pos
	msg string
}

// TypedPackage is one type-checked package.
type TypedPackage struct {
	Path      string
	Types     *types.Package
	Info      *types.Info
	Files     []*GoFile
	syntax    []*ast.File
	hasCgo    bool
	cgoErrs   []cgoTypeError
	cgoIdents map[*ast.Ident]bool
}

// TypeErrors returns any type-checker errors recorded while checking a cgo
// package, in deterministic order. Non-cgo packages fail loading on any type
// error and always return nil.
func (p *TypedPackage) TypeErrors() []string {
	if p == nil || len(p.cgoErrs) == 0 {
		return nil
	}
	out := make([]string, len(p.cgoErrs))
	for i, e := range p.cgoErrs {
		out[i] = e.msg
	}
	sort.Strings(out)
	return out
}

// Syntax returns the package's parsed files matching Info.
func (p *TypedPackage) Syntax() []*ast.File {
	return p.syntax
}

// Types returns the type-checked program; a failure ends the check.
func (c *Corpus) Types() *Program {
	g := c.Go()
	prog, err := c.typed.get(func() (*Program, error) {
		c.typings.Add(1)
		return typeCheck(g, c.layout, &c.onDemandUnits, &c.onDemandChecks)
	})
	if err != nil {
		panic(abort{fmt.Errorf("type-check Go corpus: %w", err)})
	}
	return prog
}

type listedPackage struct {
	ImportPath string
	Name       string
	Dir        string
	GoFiles    []string
	CgoFiles   []string
	Imports    []string
	ImportMap  map[string]string
	Export     string
	Module     *struct{ Main bool }
	ForTest    string
	Error      *struct{ Err string }
}

func goListRaw(moduleDir string, env []string, args ...string) ([]listedPackage, error) {
	cmd := exec.Command("go", append([]string{"list", "-e", "-json=ImportPath,Name,Dir,GoFiles,CgoFiles,Imports,ImportMap,Export,Module,ForTest,Error"}, args...)...)
	cmd.Dir = moduleDir
	cmd.Env = append(append(os.Environ(), "PWD="+moduleDir), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %s: %w\n%s", strings.Join(args, " "), err, stderr.String())
	}
	var pkgs []listedPackage
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg listedPackage
		if err := dec.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		pkgs = append(pkgs, pkg)
	}
	return pkgs, nil
}

func goList(moduleDir string, env []string, args ...string) ([]listedPackage, error) {
	pkgs, err := goListRaw(moduleDir, env, args...)
	if err != nil {
		return nil, err
	}
	for _, pkg := range pkgs {
		if pkg.Error != nil {
			return nil, fmt.Errorf("go list %s: %s", pkg.ImportPath, pkg.Error.Err)
		}
	}
	return pkgs, nil
}

func listPatterns(moduleDir string, roots []string) []string {
	var patterns []string
	seen := map[string]bool{}
	for _, root := range roots {
		norm := strings.Trim(cleanRel(root), "/")
		var pat string
		if norm == "" || norm == "." {
			pat = "./..."
		} else {
			if _, err := os.Stat(filepath.Join(moduleDir, filepath.FromSlash(norm))); err != nil {
				continue
			}
			pat = "./" + norm + "/..."
		}
		if !seen[pat] {
			seen[pat] = true
			patterns = append(patterns, pat)
		}
	}
	return patterns
}

func isExcludedDir(moduleDir, pkgDir string, excludes []string) bool {
	if len(excludes) == 0 || pkgDir == "" {
		return false
	}
	dir, err := filepath.EvalSymlinks(pkgDir)
	if err != nil {
		dir = pkgDir
	}
	rel, err := filepath.Rel(moduleDir, dir)
	if err != nil {
		return false
	}
	rel = cleanRel(rel)
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}
	for _, ex := range excludes {
		ex = strings.Trim(cleanRel(ex), "/")
		if ex == "" || ex == "." {
			continue
		}
		if rel == ex || strings.HasPrefix(rel, ex+"/") {
			return true
		}
	}
	return false
}

func sourceImportPath(importPath string) string {
	src, _, _ := strings.Cut(importPath, " ")
	return src
}

func typeCheck(g *GoCorpus, layout Layout, onDemandUnits, onDemandChecks *atomic.Int64) (*Program, error) {
	patterns := listPatterns(g.ModuleDir, layout.sourceRoots())
	if len(patterns) == 0 {
		return nil, errors.New("no source roots found for type-checking")
	}
	listed, err := goList(g.ModuleDir, layout.GoEnv, append([]string{"-deps"}, patterns...)...)
	if err != nil {
		return nil, err
	}
	excludes := layout.excludeTypeCheck()
	var local []listedPackage
	isLocal := map[string]bool{}
	for _, pkg := range listed {
		if pkg.Module != nil && pkg.Module.Main {
			if isExcludedDir(g.ModuleDir, pkg.Dir, excludes) {
				continue
			}
			if len(pkg.GoFiles) == 0 && len(pkg.CgoFiles) == 0 {
				continue
			}
			local = append(local, pkg)
			isLocal[pkg.ImportPath] = true
		}
	}
	if len(local) == 0 {
		return nil, errors.New("go list found no module packages")
	}
	external := map[string]bool{}
	for _, pkg := range local {
		for _, imp := range pkg.Imports {
			if !isLocal[imp] && imp != "C" && imp != "unsafe" {
				external[imp] = true
			}
		}
	}
	exports := map[string]string{}
	if len(external) > 0 {
		deps, err := goList(g.ModuleDir, layout.GoEnv, append([]string{"-deps", "-export"}, sortedKeys(external)...)...)
		if err != nil {
			return nil, err
		}
		for _, pkg := range deps {
			exports[pkg.ImportPath] = pkg.Export
		}
	}

	imp := newProgramImporter(g.Fset, exports)
	prog := &Program{
		Fset:           g.Fset,
		Packages:       map[string]*TypedPackage{},
		byFile:         map[*GoFile]*TypedPackage{},
		corpus:         g,
		layout:         layout,
		imp:            imp,
		onDemandUnits:  onDemandUnits,
		onDemandChecks: onDemandChecks,
	}
	done := map[string]chan struct{}{}
	for _, pkg := range local {
		done[pkg.ImportPath] = make(chan struct{})
		prog.Order = append(prog.Order, pkg.ImportPath)
	}
	var (
		mu   sync.Mutex
		errs []error
		wg   sync.WaitGroup
	)
	limit := runtime.GOMAXPROCS(0)
	if limit > 4 {
		limit = 4
	}
	if limit < 1 {
		limit = 1
	}
	slots := make(chan struct{}, limit)
	for _, pkg := range local {
		pkg := pkg
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done[pkg.ImportPath])
			for _, dep := range pkg.Imports {
				if ch, ok := done[dep]; ok {
					<-ch
				}
			}
			slots <- struct{}{}
			defer func() { <-slots }()
			typed, err := checkPackage(g, imp, pkg)
			if err == nil {
				imp.add(pkg.ImportPath, typed.Types)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			prog.Packages[pkg.ImportPath] = typed
			for _, f := range typed.Files {
				prog.byFile[f] = typed
			}
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return prog, nil
}

func checkPackage(g *GoCorpus, imp types.Importer, pkg listedPackage) (*TypedPackage, error) {
	dir, err := filepath.EvalSymlinks(pkg.Dir)
	if err != nil {
		return nil, err
	}
	srcPath := sourceImportPath(pkg.ImportPath)
	typed := &TypedPackage{Path: srcPath, Info: &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
		Implicits:  map[ast.Node]types.Object{},
		Instances:  map[*ast.Ident]types.Instance{},
	}}
	var files []*ast.File
	for _, name := range append(append([]string(nil), pkg.GoFiles...), pkg.CgoFiles...) {
		f, ok := g.byPath[filepath.Join(dir, name)]
		if !ok {
			return nil, fmt.Errorf("%s/%s is not in the Go corpus", pkg.ImportPath, name)
		}
		typed.Files = append(typed.Files, f)
		files = append(files, f.Syntax())
	}
	typed.syntax = files
	var typeErrs []cgoTypeError
	conf := types.Config{
		Importer:    imp,
		FakeImportC: len(pkg.CgoFiles) > 0,
		Error: func(err error) {
			var pos token.Pos
			if te, ok := err.(types.Error); ok {
				pos = te.Pos
			}
			typeErrs = append(typeErrs, cgoTypeError{pos: pos, msg: err.Error()})
		},
	}
	checked, _ := conf.Check(srcPath, g.Fset, files, typed.Info)
	typed.hasCgo = len(pkg.CgoFiles) > 0
	if len(typeErrs) > 0 {
		if !typed.hasCgo {
			msgs := make([]string, len(typeErrs))
			for i, e := range typeErrs {
				msgs[i] = e.msg
			}
			sort.Strings(msgs)
			n := len(msgs)
			if n > 5 {
				n = 5
			}
			return nil, fmt.Errorf("type-check %s:\n  %s", pkg.ImportPath, strings.Join(msgs[:n], "\n  "))
		}
		typed.cgoErrs = typeErrs
	}
	if typed.hasCgo {
		typed.cgoIdents = indexCgoIdents(files, typed.Info)
	}
	typed.Types = checked
	return typed, nil
}

type programImporter struct {
	mu      sync.Mutex
	local   map[string]*types.Package
	exports map[string]string
	export  types.Importer
}

func newProgramImporter(fset *token.FileSet, exports map[string]string) *programImporter {
	imp := &programImporter{
		local:   map[string]*types.Package{},
		exports: exports,
	}
	imp.export = importer.ForCompiler(fset, "gc", func(p string) (io.ReadCloser, error) {
		expPath := imp.exports[p]
		if expPath == "" {
			return nil, fmt.Errorf("no export data for %s", p)
		}
		return os.Open(expPath)
	})
	return imp
}

func (i *programImporter) add(p string, pkg *types.Package) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.local[p] = pkg
}

func (i *programImporter) getLocal(p string) (*types.Package, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	pkg, ok := i.local[p]
	return pkg, ok
}

func (i *programImporter) hasExport(p string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.exports[p] != ""
}

func (i *programImporter) addExports(more map[string]string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for k, v := range more {
		if v != "" {
			i.exports[k] = v
		}
	}
}

func (i *programImporter) Import(p string) (*types.Package, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if pkg, ok := i.local[p]; ok {
		return pkg, nil
	}
	return i.export.Import(p)
}

type onDemandUnit struct {
	name       string
	isProd     bool
	pkgs       []listedPackage
	pkgFiles   map[string][]*GoFile
	ownedFiles map[*GoFile]bool
	listErr    error

	once  sync.Once
	err   error
	prod  *types.Package
	files map[*GoFile]*onDemandFileIndex
}

type unitImporter struct {
	prog      *Program
	unitPkgs  map[string]*types.Package
	importMap map[string]string
}

func (u *unitImporter) Import(path string) (*types.Package, error) {
	resolved := path
	if mapped, ok := u.importMap[path]; ok {
		resolved = mapped
	}
	if pkg, ok := u.unitPkgs[resolved]; ok {
		return pkg, nil
	}
	if pkg, ok := u.prog.imp.getLocal(resolved); ok {
		return pkg, nil
	}
	if _, ok := u.prog.prodUnits[resolved]; ok {
		return u.prog.ensureProdDemand(resolved)
	}
	return u.prog.imp.Import(resolved)
}

func (p *Program) onDemandIndex(f *GoFile) *onDemandFileIndex {
	p.listingOnce.Do(func() {
		p.listingErr = p.loadOnDemandListing()
	})
	if p.listingErr != nil {
		panic(abort{fmt.Errorf("list on-demand packages: %w", p.listingErr)})
	}
	u, ok := p.fileToUnit[f]
	if !ok {
		return nil
	}
	if err := u.check(p); err != nil {
		panic(abort{fmt.Errorf("type-check %s: %w", u.name, err)})
	}
	return u.files[f]
}

func (p *Program) ensureProdDemand(importPath string) (*types.Package, error) {
	u, ok := p.prodUnits[importPath]
	if !ok {
		return nil, fmt.Errorf("on-demand production package %s not found", importPath)
	}
	if err := u.check(p); err != nil {
		return nil, err
	}
	return u.prod, nil
}

func (p *Program) loadOnDemandListing() error {
	g := p.corpus
	patterns := listPatterns(g.ModuleDir, p.layout.goRoots())
	if len(patterns) == 0 {
		return nil
	}
	listed, err := goListRaw(g.ModuleDir, p.layout.GoEnv, append([]string{"-test", "-deps"}, patterns...)...)
	if err != nil {
		return err
	}

	p.prodUnits = map[string]*onDemandUnit{}
	p.fileToUnit = map[*GoFile]*onDemandUnit{}

	onDemandLocal := map[string]listedPackage{}
	localFiles := map[string][]*GoFile{}
	for _, pkg := range listed {
		if pkg.Module == nil || !pkg.Module.Main {
			continue
		}
		if pkg.Name == "main" && pkg.ForTest != "" && strings.HasSuffix(pkg.ImportPath, ".test") {
			continue
		}
		if isExcludedDir(g.ModuleDir, pkg.Dir, p.layout.ExcludeTypeCheck) {
			continue
		}
		if pkg.ForTest == "" {
			if _, upFront := p.Packages[pkg.ImportPath]; upFront {
				continue
			}
		}
		if len(pkg.GoFiles) == 0 && len(pkg.CgoFiles) == 0 {
			continue
		}
		dir, err := filepath.EvalSymlinks(pkg.Dir)
		if err != nil {
			continue
		}
		var gfiles []*GoFile
		allInCorpus := true
		for _, name := range append(append([]string(nil), pkg.GoFiles...), pkg.CgoFiles...) {
			gf, ok := g.byPath[filepath.Join(dir, name)]
			if !ok {
				allInCorpus = false
				break
			}
			gfiles = append(gfiles, gf)
		}
		if !allInCorpus {
			continue
		}
		onDemandLocal[pkg.ImportPath] = pkg
		localFiles[pkg.ImportPath] = gfiles
	}

	newExternal := map[string]bool{}
	for _, pkg := range onDemandLocal {
		if pkg.Error != nil {
			continue
		}
		for _, dep := range pkg.Imports {
			if dep == "C" || dep == "unsafe" {
				continue
			}
			if _, ok := p.Packages[dep]; ok {
				continue
			}
			if _, ok := onDemandLocal[dep]; ok {
				continue
			}
			if p.imp.hasExport(dep) {
				continue
			}
			newExternal[dep] = true
		}
	}
	if len(newExternal) > 0 {
		deps, err := goList(g.ModuleDir, p.layout.GoEnv, append([]string{"-deps", "-export"}, sortedKeys(newExternal)...)...)
		if err != nil {
			return err
		}
		more := make(map[string]string, len(deps))
		for _, pkg := range deps {
			more[pkg.ImportPath] = pkg.Export
		}
		p.imp.addExports(more)
	}

	testUnits := map[string]*onDemandUnit{}
	for _, impPath := range sortedKeys(onDemandLocal) {
		pkg := onDemandLocal[impPath]
		gfiles := localFiles[impPath]
		if pkg.ForTest == "" {
			u := &onDemandUnit{
				name:       pkg.ImportPath,
				isProd:     true,
				pkgs:       []listedPackage{pkg},
				pkgFiles:   map[string][]*GoFile{pkg.ImportPath: gfiles},
				ownedFiles: map[*GoFile]bool{},
			}
			if pkg.Error != nil {
				u.listErr = fmt.Errorf("go list %s: %s", pkg.ImportPath, pkg.Error.Err)
			}
			for _, gf := range gfiles {
				if p.byFile[gf] == nil {
					u.ownedFiles[gf] = true
					p.fileToUnit[gf] = u
				}
			}
			p.prodUnits[pkg.ImportPath] = u
			continue
		}
		u, ok := testUnits[pkg.ForTest]
		if !ok {
			u = &onDemandUnit{
				name:       pkg.ForTest + " [test]",
				pkgs:       nil,
				pkgFiles:   map[string][]*GoFile{},
				ownedFiles: map[*GoFile]bool{},
			}
			testUnits[pkg.ForTest] = u
		}
		u.pkgs = append(u.pkgs, pkg)
		u.pkgFiles[pkg.ImportPath] = gfiles
		if pkg.Error != nil && u.listErr == nil {
			u.listErr = fmt.Errorf("go list %s: %s", pkg.ImportPath, pkg.Error.Err)
		}
	}
	for _, key := range sortedKeys(testUnits) {
		u := testUnits[key]
		for _, pkg := range u.pkgs {
			for _, gf := range u.pkgFiles[pkg.ImportPath] {
				if p.byFile[gf] == nil && p.fileToUnit[gf] == nil {
					u.ownedFiles[gf] = true
					p.fileToUnit[gf] = u
				}
			}
		}
	}
	return nil
}

func (u *onDemandUnit) check(p *Program) error {
	u.once.Do(func() {
		if p.onDemandUnits != nil {
			p.onDemandUnits.Add(1)
		}
		if p.onDemandChecks != nil {
			p.onDemandChecks.Add(1)
		}
		if u.listErr != nil {
			u.err = u.listErr
			return
		}
		ordered, err := topoSortUnit(u.pkgs)
		if err != nil {
			u.err = err
			return
		}
		wasCached := map[*GoFile]bool{}
		for _, pkg := range ordered {
			for _, f := range u.pkgFiles[pkg.ImportPath] {
				if _, seen := wasCached[f]; !seen {
					wasCached[f] = f.hasCachedAST()
				}
			}
		}
		defer func() {
			for f, cached := range wasCached {
				if !cached && p.byFile[f] == nil {
					f.evictAST()
				}
			}
		}()

		unitPkgs := make(map[string]*types.Package, len(ordered))
		u.files = make(map[*GoFile]*onDemandFileIndex, len(u.ownedFiles))
		for _, pkg := range ordered {
			imp := &unitImporter{
				prog:      p,
				unitPkgs:  unitPkgs,
				importMap: pkg.ImportMap,
			}
			typed, err := checkPackage(p.corpus, imp, pkg)
			if err != nil {
				u.err = err
				return
			}
			unitPkgs[pkg.ImportPath] = typed.Types
			if u.isProd {
				u.prod = typed.Types
				p.imp.add(pkg.ImportPath, typed.Types)
			}
			for i, f := range typed.Files {
				if u.ownedFiles[f] {
					u.files[f] = buildOnDemandFileIndex(typed, typed.syntax[i])
				}
			}
		}
	})
	return u.err
}

func topoSortUnit(pkgs []listedPackage) ([]listedPackage, error) {
	byPath := make(map[string]listedPackage, len(pkgs))
	paths := make([]string, 0, len(pkgs))
	for _, pkg := range pkgs {
		if _, dup := byPath[pkg.ImportPath]; !dup {
			byPath[pkg.ImportPath] = pkg
			paths = append(paths, pkg.ImportPath)
		}
	}
	sort.Strings(paths)

	state := make(map[string]uint8, len(paths))
	order := make([]listedPackage, 0, len(paths))
	var visit func(p string) error
	visit = func(p string) error {
		switch state[p] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("import cycle involving %s", p)
		}
		state[p] = 1
		pkg := byPath[p]
		for _, dep := range pkg.Imports {
			if _, inUnit := byPath[dep]; inUnit {
				if err := visit(dep); err != nil {
					return err
				}
			}
		}
		state[p] = 2
		order = append(order, pkg)
		return nil
	}
	for _, p := range paths {
		if err := visit(p); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// TypedPackages returns the typed packages at or below each module-relative
// dir. Every dir must contribute a package.
func (r *Run) TypedPackages(dirs ...string) []*TypedPackage {
	prog := r.Types()
	g := r.Go()
	var out []*TypedPackage
	seen := map[string]bool{}
	for _, dir := range dirs {
		target := g.Pkg(dir)
		n := 0
		for _, p := range prog.Order {
			pkg := prog.Packages[p]
			if pkg != nil && len(pkg.Files) > 0 && (p == target || strings.HasPrefix(p, target+"/")) {
				if !seen[p] {
					seen[p] = true
					out = append(out, pkg)
				}
				n++
			}
		}
		r.Expect(n, "typed packages below "+dir)
	}
	return out
}

// TypedPackage returns a typed package by module-relative directory.
func (r *Run) TypedPackage(dir string) *TypedPackage {
	prog := r.Types()
	pkg, ok := prog.Packages[r.Go().Pkg(dir)]
	if !ok {
		r.Fatalf("package %s is not in the typed program", dir)
	}
	return pkg
}

// Callee resolves the callee of call through the package's type information.
func (p *TypedPackage) Callee(call *ast.CallExpr) Resolution {
	return p.ResolveCall(call)
}
