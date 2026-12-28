package snib

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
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
	ctx            BuildContext
	env            []string
	listFlags      []string
	imp            *programImporter
	onDemandUnits  *atomic.Int64
	onDemandChecks *atomic.Int64
	extCache       sync.Map // pkgPath -> *onceValue[*types.Package]
	pkgMainCache   sync.Map // pkgPath -> bool (derived from go list Module.Main && Module.Path == mainModule)

	listingOnce sync.Once
	listingErr  error
	prodUnits   map[string]*onDemandUnit
	fileToUnit  map[*GoFile]*onDemandUnit
	skipReasons map[string]string
}

// packageForFile returns the typed package owning f, if f is in the typed program.
func (p *Program) packageForFile(f *GoFile) (*TypedPackage, bool) {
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

// typeErrors returns any type-checker errors recorded while checking a cgo
// package, in deterministic order. Non-cgo packages fail loading on any type
// error and always return nil.
func (p *TypedPackage) typeErrors() []string {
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

// Context returns the build context this program was type-checked under.
func (p *Program) Context() BuildContext {
	return p.ctx
}

// ErrPackageAbsent reports that a requested package exists on disk but has no
// active Go files in a build context (only ignored files, no invalid files).
var ErrPackageAbsent = errors.New("package absent in build context")

func isBuildExcludedPackage(pkg listedPackage) bool {
	return pkg.Error != nil &&
		pkg.Dir != "" &&
		len(pkg.GoFiles) == 0 &&
		len(pkg.CgoFiles) == 0 &&
		len(pkg.InvalidGoFiles) == 0 &&
		len(pkg.IgnoredGoFiles) > 0
}

// ImportPackage loads and caches a package's types in this program's build
// context, using export data on demand for packages outside the main module.
// It returns an error wrapping ErrPackageAbsent when go list reports only
// ignored Go files in the package directory; all other errors indicate load
// or build failures.
func (p *Program) ImportPackage(pkgPath string) (*types.Package, error) {
	if tp, ok := p.Packages[pkgPath]; ok {
		return tp.Types, nil
	}
	if pkg, ok := p.imp.getImported(pkgPath); ok {
		return pkg, nil
	}
	raw, _ := p.extCache.LoadOrStore(pkgPath, &onceValue[*types.Package]{})
	return raw.(*onceValue[*types.Package]).get(func() (*types.Package, error) {
		if p.imp.hasExport(pkgPath) {
			return p.imp.Import(pkgPath)
		}
		args := append(append([]string(nil), p.listFlags...), "-deps", "-export", pkgPath)
		deps, err := goListRaw(p.corpus.ModuleDir, p.env, fullListFields, args...)
		if err != nil {
			return nil, err
		}
		more := make(map[string]string, len(deps))
		var targetPkg *listedPackage
		for i := range deps {
			dp := &deps[i]
			p.recordListedModule(*dp)
			if dp.ImportPath == pkgPath {
				targetPkg = dp
			}
			if dp.Error == nil && dp.Export != "" {
				more[dp.ImportPath] = dp.Export
			}
		}
		if targetPkg == nil {
			return nil, fmt.Errorf("package %s not found in go list output", pkgPath)
		}
		if targetPkg.Error != nil {
			if isBuildExcludedPackage(*targetPkg) {
				return nil, fmt.Errorf("package %s: %w", pkgPath, ErrPackageAbsent)
			}
			return nil, fmt.Errorf("package %s: %s", pkgPath, targetPkg.Error.Err)
		}
		if targetPkg.Export == "" {
			return nil, fmt.Errorf("package %s: no export data produced", pkgPath)
		}
		p.imp.addExports(more)
		return p.imp.Import(pkgPath)
	})
}

func isSelectedMainModule(pkg listedPackage, mainModule string) bool {
	return pkg.Module != nil && pkg.Module.Main && pkg.Module.Path == mainModule
}

func (p *Program) recordListedModule(pkg listedPackage) {
	if p == nil || pkg.ImportPath == "" {
		return
	}
	if pkg.Module != nil {
		p.pkgMainCache.Store(pkg.ImportPath, isSelectedMainModule(pkg, p.corpus.Module))
	} else if pkg.Error == nil {
		p.pkgMainCache.Store(pkg.ImportPath, false)
	}
}

// IsMainModulePackage reports whether pkgPath belongs to the main module in
// this program's build context, based on go list module metadata.
func (p *Program) IsMainModulePackage(pkgPath string) bool {
	if p == nil || pkgPath == "" {
		return false
	}
	if _, ok := p.Packages[pkgPath]; ok {
		return true
	}
	if v, ok := p.pkgMainCache.Load(pkgPath); ok {
		return v.(bool)
	}
	mod := p.corpus.Module
	if pkgPath != mod && !strings.HasPrefix(pkgPath, mod+"/") {
		p.pkgMainCache.Store(pkgPath, false)
		return false
	}
	args := append(append([]string(nil), p.listFlags...), pkgPath)
	listed, err := goListRaw(p.corpus.ModuleDir, p.env, "ImportPath,Module,Error", args...)
	isMain := false
	if err == nil {
		for _, pkg := range listed {
			if pkg.ImportPath != pkgPath {
				continue
			}
			isMain = isSelectedMainModule(pkg, mod)
			break
		}
	}
	p.pkgMainCache.Store(pkgPath, isMain)
	return isMain
}

// ResolveImportPattern resolves a Go import path or subtree pattern (e.g.
// "net/http" or "golang.org/x/...") in this program's build context and returns
// the matching import paths that resolved without error. Real package load
// errors (anything other than a build-excluded package) are returned as errors.
func (p *Program) ResolveImportPattern(pattern string) ([]string, error) {
	args := append(append([]string(nil), p.listFlags...), pattern)
	listed, err := goListRaw(p.corpus.ModuleDir, p.env, "ImportPath,Dir,GoFiles,CgoFiles,InvalidGoFiles,IgnoredGoFiles,Module,Error", args...)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, pkg := range listed {
		p.recordListedModule(pkg)
		if pkg.Error != nil {
			if isBuildExcludedPackage(pkg) {
				continue
			}
			return nil, fmt.Errorf("package %s: %s", pkg.ImportPath, pkg.Error.Err)
		}
		if pkg.ImportPath != "" {
			out = append(out, pkg.ImportPath)
		}
	}
	return out, nil
}

func (c *Corpus) programAt(idx int) *Program {
	g := c.Go()
	ctxs := c.layout.resolvedContexts()
	c.progMu.Lock()
	if len(c.progSlots) != len(ctxs) {
		c.progSlots = make([]*onceValue[*Program], len(ctxs))
		for i := range c.progSlots {
			c.progSlots[i] = &onceValue[*Program]{}
		}
	}
	slot := c.progSlots[idx]
	c.progMu.Unlock()

	prog, err := slot.get(func() (*Program, error) {
		c.typings.Add(1)
		fixEnv, err := c.fixtureEnv()
		if err != nil {
			return nil, err
		}
		return typeCheckContext(g, ctxs[idx], fixEnv, idx == 0, &c.onDemandUnits, &c.onDemandChecks)
	})
	if err != nil {
		panic(abort{fmt.Errorf("type-check Go corpus: %w", err)})
	}
	return prog
}

// Types returns the type-checked program for the primary build context; a
// failure ends the check.
func (c *Corpus) Types() *Program {
	return c.programAt(0)
}

// Programs returns the type-checked program for every build context declared
// in Layout.Contexts (or the single host context when Layout.Contexts is empty).
func (c *Corpus) Programs() []*Program {
	ctxs := c.layout.resolvedContexts()
	out := make([]*Program, len(ctxs))
	for i := range ctxs {
		out[i] = c.programAt(i)
	}
	return out
}

type listedPackage struct {
	ImportPath     string
	Name           string
	Dir            string
	GoFiles        []string
	CgoFiles       []string
	InvalidGoFiles []string
	TestGoFiles    []string
	XTestGoFiles   []string
	IgnoredGoFiles []string
	Imports        []string
	ImportMap      map[string]string
	Export         string
	Module         *struct {
		Path string
		Main bool
	}
	ForTest string
	Error   *struct{ Err string }
}

func goListRaw(moduleDir string, env []string, fields string, args ...string) ([]listedPackage, error) {
	cmdArgs := append([]string{"list", "-e", "-json=" + fields}, args...)
	cmd := exec.Command("go", cmdArgs...)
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

const listMetaFields = "ImportPath,Name,Dir,GoFiles,CgoFiles,InvalidGoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,Imports,Module,Error"
const fullListFields = "ImportPath,Name,Dir,GoFiles,CgoFiles,InvalidGoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,Imports,ImportMap,Export,Module,ForTest,Error"

// FixtureImportError identifies an external package a fixture could not load.
type FixtureImportError struct {
	ImportPath string
	Err        error
}

func (e *FixtureImportError) Error() string {
	return fmt.Sprintf("%s (declare a local module with require and replace in the fixture go.mod)", e.Err)
}

func (e *FixtureImportError) Unwrap() error { return e.Err }

func (g *GoCorpus) listError(pkg listedPackage) error {
	err := fmt.Errorf("go list %s: %s", pkg.ImportPath, pkg.Error.Err)
	if g.fixture && pkg.Dir == "" && pkg.ImportPath != g.Module && !strings.HasPrefix(pkg.ImportPath, g.Module+"/") {
		return &FixtureImportError{ImportPath: pkg.ImportPath, Err: err}
	}
	return err
}

func (g *GoCorpus) goListWith(env, flags []string, args ...string) ([]listedPackage, error) {
	allArgs := append(append([]string(nil), flags...), args...)
	pkgs, err := goListRaw(g.ModuleDir, env, fullListFields, allArgs...)
	if err != nil {
		return nil, err
	}
	for _, pkg := range pkgs {
		if pkg.Error != nil {
			return nil, g.listError(pkg)
		}
	}
	return pkgs, nil
}

func goListNames(moduleDir string, env, flags, importPaths []string) ([]listedPackage, error) {
	args := append(append([]string(nil), flags...), importPaths...)
	return goListRaw(moduleDir, env, "ImportPath,Name,Error", args...)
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

func isBuildConstraintOnlyError(pkg listedPackage) bool {
	return isBuildExcludedPackage(pkg)
}

func isExcludedByTypeCheck(dir string, layout Layout) bool {
	dir = strings.Trim(cleanRel(dir), "/")
	for _, ex := range layout.excludeTypeCheck() {
		ex = strings.Trim(cleanRel(ex), "/")
		if ex == "" || ex == "." {
			continue
		}
		if dir == ex || strings.HasPrefix(dir, ex+"/") {
			return true
		}
	}
	return false
}

func isListedPackageExcluded(moduleDir, module string, pkg listedPackage, layout Layout) bool {
	if pkg.Dir != "" {
		dir := pkg.Dir
		if eval, err := filepath.EvalSymlinks(dir); err == nil {
			dir = eval
		}
		if rel, err := filepath.Rel(moduleDir, dir); err == nil {
			rel = cleanRel(rel)
			if rel != ".." && !strings.HasPrefix(rel, "../") {
				return isExcludedByTypeCheck(rel, layout)
			}
		}
	}
	srcPath := sourceImportPath(pkg.ImportPath)
	if srcPath == module {
		return isExcludedByTypeCheck(".", layout)
	}
	if strings.HasPrefix(srcPath, module+"/") {
		return isExcludedByTypeCheck(strings.TrimPrefix(srcPath, module+"/"), layout)
	}
	return false
}

func isPackageUnderRoots(module, importPath string, roots []string) bool {
	if len(roots) == 0 {
		return false
	}
	var rel string
	if importPath == module {
		rel = "."
	} else if strings.HasPrefix(importPath, module+"/") {
		rel = strings.TrimPrefix(importPath, module+"/")
	} else {
		return false
	}
	for _, root := range roots {
		r, err := normalizeGoRoot(root)
		if err != nil {
			continue
		}
		if r == "." || rel == r || strings.HasPrefix(rel, r+"/") {
			return true
		}
	}
	return false
}

func (g *GoCorpus) listPackages() ([]listedPackage, error) {
	g.listOnce.Do(func() {
		allRoots := append(append([]string(nil), g.layout.goRoots()...), g.layout.sourceRoots()...)
		patterns := listPatterns(g.ModuleDir, allRoots)
		if len(patterns) == 0 {
			g.listErr = errors.New("no Go roots found for listing")
			return
		}
		args := append(append([]string(nil), g.baseFlags...), "-deps")
		args = append(args, patterns...)
		g.listed, g.listErr = goListRaw(g.ModuleDir, g.baseEnv, listMetaFields, args...)
		if g.listErr == nil {
			g.buildCoverageIndex()
			g.listDone.Store(true)
		}
	})
	return g.listed, g.listErr
}

func upFrontMainPackages(moduleDir, module string, listed []listedPackage, layout Layout) map[string]bool {
	srcRoots := layout.sourceRoots()
	byPath := make(map[string]listedPackage, len(listed))
	upFront := map[string]bool{}
	var queue []string
	for _, pkg := range listed {
		isMain := isSelectedMainModule(pkg, module) ||
			(pkg.Module == nil && (pkg.ImportPath == module || strings.HasPrefix(pkg.ImportPath, module+"/")))
		if !isMain || isListedPackageExcluded(moduleDir, module, pkg, layout) {
			continue
		}
		byPath[pkg.ImportPath] = pkg
		if isPackageUnderRoots(module, pkg.ImportPath, srcRoots) {
			upFront[pkg.ImportPath] = true
			queue = append(queue, pkg.ImportPath)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, imp := range byPath[cur].Imports {
			if upFront[imp] {
				continue
			}
			if _, ok := byPath[imp]; ok {
				upFront[imp] = true
				queue = append(queue, imp)
			}
		}
	}
	return upFront
}

func (g *GoCorpus) buildCoverageIndex() {
	g.coverage = make(map[string]fileCoverage)
	g.listedPkgNames = make(map[string]string, len(g.listed))
	upFront := upFrontMainPackages(g.ModuleDir, g.Module, g.listed, g.layout)
	for _, pkg := range g.listed {
		if pkg.Error == nil && pkg.Name != "" {
			g.listedPkgNames[pkg.ImportPath] = pkg.Name
		}
		isMain := isSelectedMainModule(pkg, g.Module) ||
			(pkg.Module == nil && (pkg.ImportPath == g.Module || strings.HasPrefix(pkg.ImportPath, g.Module+"/")))
		if !isMain || isListedPackageExcluded(g.ModuleDir, g.Module, pkg, g.layout) {
			continue
		}
		dir := pkg.Dir
		if eval, err := filepath.EvalSymlinks(dir); err == nil {
			dir = eval
		}
		prodCov := coverageTypedOnDemand
		if upFront[pkg.ImportPath] {
			prodCov = coverageTypedUpFront
		}
		for _, list := range [][]string{pkg.GoFiles, pkg.CgoFiles} {
			for _, name := range list {
				g.coverage[filepath.Join(dir, name)] = prodCov
			}
		}
		for _, list := range [][]string{pkg.TestGoFiles, pkg.XTestGoFiles} {
			for _, name := range list {
				g.coverage[filepath.Join(dir, name)] = coverageTypedOnDemand
			}
		}
		for _, name := range pkg.IgnoredGoFiles {
			p := filepath.Join(dir, name)
			if _, ok := g.coverage[p]; !ok {
				g.coverage[p] = coverageBuildConstraint
			}
		}
	}
}

func sourceImportPath(importPath string) string {
	src, _, _ := strings.Cut(importPath, " ")
	return src
}

func typeCheckContext(g *GoCorpus, rc resolvedContext, fixtureEnv []string, isPrimary bool, onDemandUnits, onDemandChecks *atomic.Int64) (*Program, error) {
	layout := g.layout
	env := rc.goEnv(fixtureEnv)
	flags := rc.goListFlags()

	var listed []listedPackage
	var err error
	if isPrimary {
		listed, err = g.listPackages()
	} else {
		allRoots := append(append([]string(nil), layout.goRoots()...), layout.sourceRoots()...)
		patterns := listPatterns(g.ModuleDir, allRoots)
		if len(patterns) == 0 {
			return nil, errors.New("no Go roots found for listing")
		}
		args := append(append([]string(nil), flags...), "-deps")
		args = append(args, patterns...)
		listed, err = goListRaw(g.ModuleDir, env, listMetaFields, args...)
	}
	if err != nil {
		return nil, err
	}
	upFront := upFrontMainPackages(g.ModuleDir, g.Module, listed, layout)
	var local []listedPackage
	isLocal := map[string]bool{}
	var sawBuildConstraintExcluded bool
	for _, pkg := range listed {
		if pkg.Error != nil {
			if isListedPackageExcluded(g.ModuleDir, g.Module, pkg, layout) ||
				!upFront[pkg.ImportPath] {
				continue
			}
			if isBuildConstraintOnlyError(pkg) {
				sawBuildConstraintExcluded = true
				continue
			}
			return nil, g.listError(pkg)
		}
		if isSelectedMainModule(pkg, g.Module) {
			if isListedPackageExcluded(g.ModuleDir, g.Module, pkg, layout) ||
				!upFront[pkg.ImportPath] {
				continue
			}
			if len(pkg.GoFiles) == 0 && len(pkg.CgoFiles) == 0 {
				continue
			}
			local = append(local, pkg)
			isLocal[pkg.ImportPath] = true
		}
	}
	if len(local) == 0 && !sawBuildConstraintExcluded {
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
		deps, err := g.goListWith(env, flags, append([]string{"-deps", "-export"}, sortedKeys(external)...)...)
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
		ctx:            rc.ctx,
		env:            env,
		listFlags:      flags,
		imp:            imp,
		onDemandUnits:  onDemandUnits,
		onDemandChecks: onDemandChecks,
	}
	for _, pkg := range listed {
		prog.recordListedModule(pkg)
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
			typed, err := checkPackage(g, imp, pkg, rc.ctx.GOARCH)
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

func checkDepOnlyPackage(imp types.Importer, pkg listedPackage, goarch string) (*types.Package, error) {
	dir, err := filepath.EvalSymlinks(pkg.Dir)
	if err != nil {
		return nil, err
	}
	srcPath := sourceImportPath(pkg.ImportPath)
	tmpFset := token.NewFileSet()
	var files []*ast.File
	for _, name := range append(append([]string(nil), pkg.GoFiles...), pkg.CgoFiles...) {
		path := filepath.Join(dir, name)
		parsed, err := parser.ParseFile(tmpFset, path, nil, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse %s/%s: %w", pkg.ImportPath, name, err)
		}
		files = append(files, parsed)
	}
	var typeErrs []string
	var sizes types.Sizes
	if goarch != "" {
		sizes = types.SizesFor("gc", goarch)
	}
	conf := types.Config{
		Importer:    imp,
		Sizes:       sizes,
		FakeImportC: len(pkg.CgoFiles) > 0,
		Error: func(err error) {
			typeErrs = append(typeErrs, err.Error())
		},
	}
	checked, _ := conf.Check(srcPath, tmpFset, files, nil)
	if len(typeErrs) > 0 && len(pkg.CgoFiles) == 0 {
		sort.Strings(typeErrs)
		n := len(typeErrs)
		if n > 5 {
			n = 5
		}
		return nil, fmt.Errorf("type-check %s:\n  %s", pkg.ImportPath, strings.Join(typeErrs[:n], "\n  "))
	}
	return checked, nil
}

func isUnwalkedMainDir(moduleDir, dir string) bool {
	rel, err := filepath.Rel(moduleDir, dir)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(filepath.Clean(rel))
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "testdata" || strings.HasPrefix(seg, ".") || strings.HasPrefix(seg, "_") {
			return true
		}
	}
	return false
}

func checkPackage(g *GoCorpus, imp types.Importer, pkg listedPackage, goarch string) (*TypedPackage, error) {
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
			if !isPackageUnderRoots(g.Module, pkg.ImportPath, g.layout.goRoots()) {
				return nil, fmt.Errorf("package %s (%s) is in the main module but outside GoRoots; add its directory to GoRoots", pkg.ImportPath, name)
			}
			return nil, fmt.Errorf("%s/%s is not in the Go corpus", pkg.ImportPath, name)
		}
		typed.Files = append(typed.Files, f)
		files = append(files, f.Syntax())
	}
	typed.syntax = files
	var typeErrs []cgoTypeError
	var sizes types.Sizes
	if goarch != "" {
		sizes = types.SizesFor("gc", goarch)
	}
	conf := types.Config{
		Importer:    imp,
		Sizes:       sizes,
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
	mu       sync.Mutex
	local    map[string]*types.Package
	imported map[string]*types.Package
	exports  map[string]string
	export   types.Importer
}

func newProgramImporter(fset *token.FileSet, exports map[string]string) *programImporter {
	imp := &programImporter{
		local:    map[string]*types.Package{},
		imported: map[string]*types.Package{},
		exports:  exports,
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

func (i *programImporter) getImported(p string) (*types.Package, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if pkg, ok := i.local[p]; ok {
		return pkg, true
	}
	pkg, ok := i.imported[p]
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
	if pkg, ok := i.imported[p]; ok {
		return pkg, nil
	}
	pkg, err := i.export.Import(p)
	if err == nil && pkg != nil {
		i.imported[p] = pkg
	}
	return pkg, err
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

func (p *Program) onDemandIndex(f *GoFile) (*onDemandFileIndex, string) {
	p.listingOnce.Do(func() {
		p.listingErr = p.loadOnDemandListing()
	})
	if p.listingErr != nil {
		panic(abort{fmt.Errorf("list on-demand packages: %w", p.listingErr)})
	}
	u, ok := p.fileToUnit[f]
	if !ok {
		return nil, p.skipReasonFor(f)
	}
	if err := u.check(p); err != nil {
		panic(abort{fmt.Errorf("type-check %s: %w", u.name, err)})
	}
	return u.files[f], ""
}

func (p *Program) skipReasonFor(f *GoFile) string {
	if f == nil {
		return ""
	}
	if reason, ok := p.skipReasons[f.path]; ok {
		return reason
	}
	if reason, ok := p.skipReasons[filepath.Dir(f.path)]; ok {
		return reason
	}
	return ""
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
	args := append(append([]string(nil), p.listFlags...), "-test", "-deps")
	args = append(args, patterns...)
	listed, err := goListRaw(g.ModuleDir, p.env, fullListFields, args...)
	if err != nil {
		return err
	}

	p.prodUnits = map[string]*onDemandUnit{}
	p.fileToUnit = map[*GoFile]*onDemandUnit{}
	p.skipReasons = map[string]string{}

	onDemandLocal := map[string]listedPackage{}
	localFiles := map[string][]*GoFile{}
	depOnlyLocal := map[string]bool{}
	listedErrs := map[string]error{}
	for _, pkg := range listed {
		p.recordListedModule(pkg)
		if pkg.Error != nil {
			listedErrs[pkg.ImportPath] = g.listError(pkg)
		}
		if !isSelectedMainModule(pkg, g.Module) {
			continue
		}
		if pkg.Name == "main" && pkg.ForTest != "" && strings.HasSuffix(pkg.ImportPath, ".test") {
			continue
		}
		excluded := isListedPackageExcluded(g.ModuleDir, g.Module, pkg, p.layout)
		if excluded && pkg.ForTest != "" {
			// Skip tests of excluded packages themselves, but keep excluded
			// helpers rebuilt for a non-excluded package's test unit.
			forTestExcluded := false
			if pkg.ForTest == g.Module {
				forTestExcluded = isExcludedByTypeCheck(".", p.layout)
			} else if strings.HasPrefix(pkg.ForTest, g.Module+"/") {
				forTestExcluded = isExcludedByTypeCheck(strings.TrimPrefix(pkg.ForTest, g.Module+"/"), p.layout)
			}
			if forTestExcluded {
				continue
			}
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
			if !excluded {
				reason := fmt.Sprintf("package %s skipped: resolve directory %s: %v", pkg.ImportPath, pkg.Dir, err)
				cleanDir := filepath.Clean(pkg.Dir)
				p.skipReasons[cleanDir] = reason
				for _, name := range append(append([]string(nil), pkg.GoFiles...), pkg.CgoFiles...) {
					p.skipReasons[filepath.Join(cleanDir, name)] = reason
				}
			}
			continue
		}
		var gfiles []*GoFile
		var missing string
		for _, name := range append(append([]string(nil), pkg.GoFiles...), pkg.CgoFiles...) {
			gf, ok := g.byPath[filepath.Join(dir, name)]
			if !ok {
				missing = name
				break
			}
			gfiles = append(gfiles, gf)
		}
		if missing != "" {
			if isUnwalkedMainDir(g.ModuleDir, dir) {
				onDemandLocal[pkg.ImportPath] = pkg
				localFiles[pkg.ImportPath] = nil
				depOnlyLocal[pkg.ImportPath] = true
				continue
			}
			if !excluded {
				reason := fmt.Sprintf("package %s skipped: %s is not in the Go corpus", pkg.ImportPath, missing)
				p.skipReasons[dir] = reason
				for _, name := range append(append([]string(nil), pkg.GoFiles...), pkg.CgoFiles...) {
					p.skipReasons[filepath.Join(dir, name)] = reason
				}
			}
			continue
		}
		onDemandLocal[pkg.ImportPath] = pkg
		localFiles[pkg.ImportPath] = gfiles
		if excluded {
			depOnlyLocal[pkg.ImportPath] = true
		}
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
	extErrs := map[string]error{}
	extImports := map[string][]string{}
	if len(newExternal) > 0 {
		var extKeys []string
		for _, dep := range sortedKeys(newExternal) {
			if strings.Contains(dep, " ") {
				return fmt.Errorf("test-variant package %q reached external export listing", dep)
			}
			if p.IsMainModulePackage(dep) {
				if !isPackageUnderRoots(g.Module, dep, p.layout.goRoots()) {
					extErrs[dep] = fmt.Errorf("package %s is in the main module but outside GoRoots; add its directory to GoRoots", dep)
					continue
				}
				if err, ok := listedErrs[dep]; ok {
					extErrs[dep] = err
					continue
				}
				return fmt.Errorf("main-module package %q reached external export listing", dep)
			}
			extKeys = append(extKeys, dep)
		}
		if len(extKeys) > 0 {
			args := append(append([]string(nil), p.listFlags...), "-deps", "-export")
			args = append(args, extKeys...)
			deps, err := goListRaw(g.ModuleDir, p.env, fullListFields, args...)
			if err != nil {
				return err
			}
			more := make(map[string]string, len(deps))
			for _, pkg := range deps {
				if pkg.Error != nil {
					extErrs[pkg.ImportPath] = g.listError(pkg)
					continue
				}
				extImports[pkg.ImportPath] = pkg.Imports
				if pkg.Export != "" {
					more[pkg.ImportPath] = pkg.Export
				}
			}
			p.imp.addExports(more)
		}
	}
	findExtErr := func(imports []string) error {
		if len(extErrs) == 0 {
			return nil
		}
		seen := map[string]bool{}
		queue := append([]string(nil), imports...)
		for len(queue) > 0 {
			dep := queue[0]
			queue = queue[1:]
			if seen[dep] {
				continue
			}
			seen[dep] = true
			if err, ok := extErrs[dep]; ok {
				return err
			}
			for _, next := range extImports[dep] {
				if !seen[next] {
					queue = append(queue, next)
				}
			}
		}
		return nil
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
				u.listErr = g.listError(pkg)
			} else if err := findExtErr(pkg.Imports); err != nil {
				u.listErr = err
			}
			if !depOnlyLocal[pkg.ImportPath] {
				for _, gf := range gfiles {
					if p.byFile[gf] == nil {
						u.ownedFiles[gf] = true
						p.fileToUnit[gf] = u
					}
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
		if u.listErr == nil {
			if pkg.Error != nil {
				u.listErr = g.listError(pkg)
			} else if err := findExtErr(pkg.Imports); err != nil {
				u.listErr = err
			}
		}
	}
	for _, key := range sortedKeys(testUnits) {
		u := testUnits[key]
		for _, pkg := range u.pkgs {
			if depOnlyLocal[pkg.ImportPath] {
				continue
			}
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
			if p.onDemandChecks != nil {
				p.onDemandChecks.Add(1)
			}
			if len(u.pkgFiles[pkg.ImportPath]) == 0 {
				checked, err := checkDepOnlyPackage(imp, pkg, p.ctx.GOARCH)
				if err != nil {
					u.err = err
					return
				}
				unitPkgs[pkg.ImportPath] = checked
				if u.isProd {
					u.prod = checked
					p.imp.add(pkg.ImportPath, checked)
				}
				continue
			}
			typed, err := checkPackage(p.corpus, imp, pkg, p.ctx.GOARCH)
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
