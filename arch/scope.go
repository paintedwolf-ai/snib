// Package arch provides typed Go architecture checks built on snib.
package arch

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/paintedwolf-ai/snib"
)

type pathPattern struct {
	raw     string
	prefix  string // normalized directory or import path without trailing /...
	subtree bool   // true for "..." / "./..." / "x/..."
	all     bool   // true for "./..." (matches every module package)
}

func parseModulePattern(raw string) (pathPattern, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return pathPattern{}, fmt.Errorf("empty package pattern")
	}
	if strings.HasPrefix(s, "/") || strings.Contains(s, `\`) {
		return pathPattern{}, fmt.Errorf("invalid package pattern %q", raw)
	}
	if s == "./..." || s == "..." {
		return pathPattern{raw: raw, subtree: true, all: true}, nil
	}
	subtree := false
	if strings.HasSuffix(s, "/...") {
		subtree = true
		s = strings.TrimSuffix(s, "/...")
	}
	if strings.Contains(s, "...") {
		return pathPattern{}, fmt.Errorf("invalid package pattern %q", raw)
	}
	cleaned := path.Clean(s)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return pathPattern{}, fmt.Errorf("package pattern %q escapes module root", raw)
	}
	cleaned = strings.TrimPrefix(cleaned, "./")
	if cleaned == "" || cleaned == "." {
		if subtree {
			return pathPattern{raw: raw, subtree: true, all: true}, nil
		}
		return pathPattern{raw: raw, prefix: "."}, nil
	}
	return pathPattern{raw: raw, prefix: cleaned, subtree: subtree}, nil
}

func (p pathPattern) matchDir(dir string) bool {
	if p.all {
		return true
	}
	if !p.subtree {
		return dir == p.prefix
	}
	return dir == p.prefix || strings.HasPrefix(dir, p.prefix+"/")
}

func (p pathPattern) matchModuleImport(module, importPath string) bool {
	if p.all {
		return importPath == module || strings.HasPrefix(importPath, module+"/")
	}
	if p.prefix == "." {
		return importPath == module
	}
	target := module + "/" + p.prefix
	if !p.subtree {
		return importPath == target
	}
	return importPath == target || strings.HasPrefix(importPath, target+"/")
}

func parseExternalPattern(raw string) (pathPattern, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return pathPattern{}, fmt.Errorf("empty external import pattern")
	}
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.Contains(s, `\`) {
		return pathPattern{}, fmt.Errorf("invalid external import pattern %q", raw)
	}
	subtree := false
	if strings.HasSuffix(s, "/...") {
		subtree = true
		s = strings.TrimSuffix(s, "/...")
	}
	if s == "" || strings.Contains(s, "...") {
		return pathPattern{}, fmt.Errorf("invalid external import pattern %q", raw)
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return pathPattern{}, fmt.Errorf("invalid external import pattern %q", raw)
	}
	return pathPattern{raw: raw, prefix: cleaned, subtree: subtree}, nil
}

func (p pathPattern) matchExternalImport(importPath string) bool {
	if !p.subtree {
		return importPath == p.prefix
	}
	return importPath == p.prefix || strings.HasPrefix(importPath, p.prefix+"/")
}

// Paths selects import paths for ForbidImports and RequireImports.
// Both Scope (returned by Packages) and ExternalPaths (returned by External)
// implement Paths.
type Paths interface {
	isPaths()
	validate() error
	matchImport(module string, mainPkgs map[string]bool, importPath string) bool
	requireResolved(r *snib.Run, progs []*snib.Program)
}

// Scope selects main-module packages by module-relative directory patterns.
type Scope struct {
	includes []string
	excludes []string
}

// Packages selects main-module packages matching patterns.
// "." selects the root package; "x/..." selects x and its subpackages;
// "./..." selects the entire module. Segments match exactly.
func Packages(patterns ...string) Scope {
	return Scope{includes: append([]string(nil), patterns...)}
}

// Except excludes main-module packages matching patterns from the scope.
func (s Scope) Except(patterns ...string) Scope {
	out := Scope{
		includes: append([]string(nil), s.includes...),
		excludes: append([]string(nil), s.excludes...),
	}
	out.excludes = append(out.excludes, patterns...)
	return out
}

func (Scope) isPaths() {}

func (s Scope) parse() (inc, exc []pathPattern, err error) {
	if len(s.includes) == 0 {
		return nil, nil, fmt.Errorf("empty package scope")
	}
	inc = make([]pathPattern, 0, len(s.includes))
	for _, raw := range s.includes {
		p, err := parseModulePattern(raw)
		if err != nil {
			return nil, nil, err
		}
		inc = append(inc, p)
	}
	exc = make([]pathPattern, 0, len(s.excludes))
	for _, raw := range s.excludes {
		p, err := parseModulePattern(raw)
		if err != nil {
			return nil, nil, err
		}
		exc = append(exc, p)
	}
	return inc, exc, nil
}

func (s Scope) validate() error {
	_, _, err := s.parse()
	return err
}

func (s Scope) matchImport(module string, _ map[string]bool, importPath string) bool {
	inc, exc, err := s.parse()
	if err != nil {
		return false
	}
	matched := false
	for _, p := range inc {
		if p.matchModuleImport(module, importPath) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	for _, p := range exc {
		if p.matchModuleImport(module, importPath) {
			return false
		}
	}
	return true
}

func (s Scope) requireResolved(r *snib.Run, _ []*snib.Program) {
	s.resolveDirs(r)
}

// validateGoRoots verifies that every configured Layout.GoRoots directory
// exists under the module directory and returns their normalized module-relative
// paths.
func validateGoRoots(r *snib.Run) []string {
	modDir := r.Corpus.ModuleDir()
	rawRoots := r.Corpus.GoRoots()
	norm := make([]string, 0, len(rawRoots))
	for _, root := range rawRoots {
		cleaned := path.Clean(filepath.ToSlash(strings.TrimSpace(root)))
		cleaned = strings.TrimPrefix(cleaned, "./")
		if cleaned == "" {
			cleaned = "."
		}
		targetDir := modDir
		if cleaned != "." {
			targetDir = filepath.Join(modDir, filepath.FromSlash(cleaned))
		}
		info, err := os.Stat(targetDir)
		if err != nil || !info.IsDir() {
			r.Fatalf("Layout.GoRoots entry %q does not exist as a directory under module root", root)
		}
		norm = append(norm, cleaned)
	}
	return norm
}

func patternCoveredByGoRoots(p pathPattern, goRoots []string) bool {
	for _, root := range goRoots {
		if root == "." {
			return true
		}
	}
	if p.all || p.prefix == "." {
		return false
	}
	for _, root := range goRoots {
		if p.prefix == root || strings.HasPrefix(p.prefix, root+"/") {
			return true
		}
	}
	return false
}

// resolveDirs returns the sorted module-relative package directories in s,
// failing with an error if any GoRoots entry is missing, if any requested
// pattern exceeds Layout.GoRoots, or if the scope is empty before or after Except.
func (s Scope) resolveDirs(r *snib.Run) []string {
	inc, exc, err := s.parse()
	if err != nil {
		r.Fatal(err)
	}
	goRoots := validateGoRoots(r)
	for _, p := range inc {
		if !patternCoveredByGoRoots(p, goRoots) {
			r.Fatalf("package scope %q is not covered by Layout.GoRoots %v (index \".\" or add the root to Layout.GoRoots)", p.raw, goRoots)
		}
	}
	allDirs := modulePackageDirs(r)
	var before []string
	for _, dir := range allDirs {
		for _, p := range inc {
			if p.matchDir(dir) {
				before = append(before, dir)
				break
			}
		}
	}
	if len(before) == 0 {
		r.Fatalf("empty scope: %v matched no packages", s.includes)
	}
	var after []string
	for _, dir := range before {
		excluded := false
		for _, p := range exc {
			if p.matchDir(dir) {
				excluded = true
				break
			}
		}
		if !excluded {
			after = append(after, dir)
		}
	}
	if len(after) == 0 {
		r.Fatalf("empty scope after Except: %v except %v matched no packages", s.includes, s.excludes)
	}
	return after
}

// ExternalPaths selects import paths outside the main module.
type ExternalPaths struct {
	includes []string
	excludes []string
}

// External selects import paths outside the main module, supporting exact
// paths and trailing "/..." subtrees.
func External(paths ...string) ExternalPaths {
	return ExternalPaths{includes: append([]string(nil), paths...)}
}

// Except excludes import paths matching patterns.
func (e ExternalPaths) Except(patterns ...string) ExternalPaths {
	out := ExternalPaths{
		includes: append([]string(nil), e.includes...),
		excludes: append([]string(nil), e.excludes...),
	}
	out.excludes = append(out.excludes, patterns...)
	return out
}

func (ExternalPaths) isPaths() {}

func (e ExternalPaths) parse() (inc, exc []pathPattern, err error) {
	if len(e.includes) == 0 {
		return nil, nil, fmt.Errorf("empty external import paths")
	}
	inc = make([]pathPattern, 0, len(e.includes))
	for _, raw := range e.includes {
		p, err := parseExternalPattern(raw)
		if err != nil {
			return nil, nil, err
		}
		inc = append(inc, p)
	}
	exc = make([]pathPattern, 0, len(e.excludes))
	for _, raw := range e.excludes {
		p, err := parseExternalPattern(raw)
		if err != nil {
			return nil, nil, err
		}
		exc = append(exc, p)
	}
	return inc, exc, nil
}

func (e ExternalPaths) validate() error {
	_, _, err := e.parse()
	return err
}

func mainModulePackages(progs []*snib.Program) map[string]bool {
	pkgs := map[string]bool{}
	for _, prog := range progs {
		for pkgPath := range prog.Packages {
			pkgs[pkgPath] = true
		}
	}
	return pkgs
}

func (e ExternalPaths) matchImport(_ string, mainPkgs map[string]bool, importPath string) bool {
	if mainPkgs[importPath] {
		return false
	}
	inc, exc, err := e.parse()
	if err != nil {
		return false
	}
	matched := false
	for _, p := range inc {
		if p.matchExternalImport(importPath) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	for _, p := range exc {
		if p.matchExternalImport(importPath) {
			return false
		}
	}
	return true
}

func (e ExternalPaths) requireResolved(r *snib.Run, progs []*snib.Program) {
	inc, exc, err := e.parse()
	if err != nil {
		r.Fatal(err)
	}
	mainPkgs := mainModulePackages(progs)
	matchedAnyAfter := false
	for _, p := range inc {
		query := p.prefix
		if p.subtree {
			query = p.prefix + "/..."
		}
		var resolved []string
		for _, prog := range progs {
			pkgs, err := prog.ResolveImportPattern(query)
			if err != nil {
				r.Fatalf("RequireImports target %q failed to resolve: %v", p.raw, err)
			}
			for _, imp := range pkgs {
				if !mainPkgs[imp] {
					resolved = append(resolved, imp)
				}
			}
		}
		if len(resolved) == 0 {
			r.Fatalf("RequireImports target %q did not resolve to an external package", p.raw)
		}
		for _, imp := range resolved {
			excluded := false
			for _, ex := range exc {
				if ex.matchExternalImport(imp) {
					excluded = true
					break
				}
			}
			if !excluded {
				matchedAnyAfter = true
				break
			}
		}
	}
	if !matchedAnyAfter {
		r.Fatalf("RequireImports target %v except %v resolved to no external packages", e.includes, e.excludes)
	}
}

// modulePackageDirs returns sorted module-relative directories containing at
// least one non-test Go file. Non-test files in Layout.ExcludeTypeCheck
// directories are kept so scope-wide checks report them as unexamined unless
// excluded via Except or listed in Layout.Unexamined.
func modulePackageDirs(r *snib.Run) []string {
	g := r.Go()
	seen := map[string]bool{}
	var dirs []string
	for _, f := range g.Files() {
		if f.IsTest {
			continue
		}
		if !seen[f.Dir] {
			seen[f.Dir] = true
			dirs = append(dirs, f.Dir)
		}
	}
	sort.Strings(dirs)
	return dirs
}

func dirToPkgPath(module, dir string) string {
	if dir == "." || dir == "" {
		return module
	}
	return module + "/" + dir
}

func pkgPathToDir(module, pkgPath string) (string, bool) {
	if pkgPath == module {
		return ".", true
	}
	if strings.HasPrefix(pkgPath, module+"/") {
		return strings.TrimPrefix(pkgPath, module+"/"), true
	}
	return "", false
}
