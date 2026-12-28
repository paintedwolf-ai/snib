package snib

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// BuildContext describes one Go build environment for listing and type-checking.
type BuildContext struct {
	GOOS   string
	GOARCH string
	Tags   []string
	Cgo    bool
}

// UnexaminedFile records a non-test Go file that no build context compiles,
// with the reason it is intentionally unexamined.
type UnexaminedFile struct {
	File   string
	Reason string
}

// Layout describes how a repository arranges its Go module and source roots.
type Layout struct {
	// ModuleSubdir is the module directory relative to the repository root.
	// Leave empty when go.mod lives at the repository root.
	ModuleSubdir string
	// GoRoots are module-relative directories indexed into the Go corpus.
	// Empty defaults to []string{"."}.
	GoRoots []string
	// SourceRoots are module-relative directories type-checked as production
	// packages. Empty defaults to GoRoots with "test" omitted.
	SourceRoots []string
	// ExcludeTypeCheck lists module-relative directory prefixes omitted when
	// type-checking (for example "test" when SourceRoots contains ".").
	ExcludeTypeCheck []string
	// FixturePlaceholders lists module-relative directories populated with a
	// placeholder Go file by snibtest.Fixture when the fixture is non-empty and
	// does not already supply files there.
	FixturePlaceholders []string
	// Contexts lists the Go build contexts evaluated by the corpus.
	// Empty defaults to one context matching the host's `go env`.
	// An explicit context has cgo disabled unless Cgo is true.
	Contexts []BuildContext
	// Unexamined accepts non-test Go files that no build context compiles.
	// Each entry needs a module-relative path and a nonblank reason.
	// An entry for a file that some context compiles is a stale_exemption.
	Unexamined []UnexaminedFile
}

type resolvedContext struct {
	ctx      BuildContext
	explicit bool
}

func (rc resolvedContext) goEnv(fixtureEnv []string) []string {
	var env []string
	if rc.explicit {
		if rc.ctx.GOOS != "" {
			env = append(env, "GOOS="+rc.ctx.GOOS)
		}
		if rc.ctx.GOARCH != "" {
			env = append(env, "GOARCH="+rc.ctx.GOARCH)
		}
		if rc.ctx.Cgo {
			env = append(env, "CGO_ENABLED=1")
		} else {
			env = append(env, "CGO_ENABLED=0")
		}
	}
	env = append(env, fixtureEnv...)
	return env
}

func (rc resolvedContext) goListFlags() []string {
	if !rc.explicit {
		return nil
	}
	var tags []string
	for _, t := range rc.ctx.Tags {
		t = strings.TrimSpace(t)
		if t != "" {
			tags = append(tags, t)
		}
	}
	return []string{"-tags=" + strings.Join(tags, ",")}
}

func (l Layout) resolvedContexts() []resolvedContext {
	if len(l.Contexts) == 0 {
		return []resolvedContext{{explicit: false}}
	}
	out := make([]resolvedContext, len(l.Contexts))
	for i, bc := range l.Contexts {
		out[i] = resolvedContext{ctx: bc, explicit: true}
	}
	return out
}

func (l Layout) moduleDir(root string) string {
	if l.ModuleSubdir == "" || l.ModuleSubdir == "." {
		return root
	}
	return filepath.Join(root, filepath.FromSlash(l.ModuleSubdir))
}

func (l Layout) goRoots() []string {
	if len(l.GoRoots) == 0 {
		return []string{"."}
	}
	return l.GoRoots
}

func (l Layout) sourceRoots() []string {
	if len(l.SourceRoots) > 0 {
		return l.SourceRoots
	}
	var out []string
	for _, root := range l.goRoots() {
		if cleanRel(root) == "test" {
			continue
		}
		out = append(out, root)
	}
	return out
}

func (l Layout) excludeTypeCheck() []string {
	if len(l.ExcludeTypeCheck) > 0 {
		return l.ExcludeTypeCheck
	}
	for _, root := range l.sourceRoots() {
		if cleanRel(root) == "." {
			return []string{"test"}
		}
	}
	return nil
}

// TreeFile is an immutable source snapshot with a slash-separated relative path.
type TreeFile struct {
	path string
	Rel  string
	data []byte
}

// Bytes returns a copy of the file contents.
func (f TreeFile) Bytes() []byte { return append([]byte(nil), f.data...) }

// Text returns the file contents as a string.
func (f TreeFile) Text() string { return string(f.data) }

// Corpus is everything invariants read. Each part loads on first use, once.
// Accessors end the running check on a load error or an empty selection.
type Corpus struct {
	root    string
	layout  Layout
	fixture bool

	goOnce         sync.Once
	goSrc          *GoCorpus
	goErr          error
	progMu         sync.Mutex
	progSlots      []*onceValue[*Program]
	texts          sync.Map // repo-relative path -> *onceValue[[]byte]
	trees          sync.Map // cache key -> *onceValue[[]TreeFile]
	parts          sync.Map // part name -> *onceValue[any]
	runParts       sync.Map // part name -> *onceValue[runPartResult]
	parses         atomic.Int64
	typings        atomic.Int64
	onDemandUnits  atomic.Int64
	onDemandChecks atomic.Int64
	scratch        onceValue[string]

	closeMu sync.Mutex
	closers []func() error
}

// Stats counts the expensive loads one Corpus performed.
type Stats struct {
	// GoParses counts full parses of the Go source tree.
	GoParses int64
	// TypeChecks counts type-checks of the Go production packages.
	TypeChecks int64
	// onDemandUnits counts on-demand units type-checked.
	OnDemandUnits int64
	// onDemandChecks counts on-demand package type-checks.
	OnDemandChecks int64
}

// Load returns a corpus rooted at a repository checkout or a fixture tree.
// Nothing is read until a rule asks.
func Load(root string, layout Layout) *Corpus {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	return &Corpus{root: root, layout: layout}
}

// LoadFixture resolves a fixture offline, overriding any proxy or private
// module configuration in the environment.
func LoadFixture(root string, layout Layout) *Corpus {
	c := Load(root, layout)
	c.fixture = true
	return c
}

func (c *Corpus) fixtureEnv() ([]string, error) {
	if !c.fixture {
		return nil, nil
	}
	dir, err := c.scratchDir()
	if err != nil {
		return nil, err
	}
	// Isolate the cache too. Go can resolve cached dependencies offline.
	// GONOPROXY can bypass GOPROXY even when the proxy is off.
	return []string{
		"GOFLAGS=-mod=mod", "GOWORK=off", "GOTOOLCHAIN=local",
		"GOPROXY=off", "GONOPROXY=none", "GOSUMDB=off",
		"GOMODCACHE=" + filepath.Join(dir, "modcache"),
	}, nil
}

// Unexamined returns a copy of the unexamined-file entries declared in the layout.
func (c *Corpus) Unexamined() []UnexaminedFile {
	if len(c.layout.Unexamined) == 0 {
		return nil
	}
	out := make([]UnexaminedFile, len(c.layout.Unexamined))
	copy(out, c.layout.Unexamined)
	return out
}

// GoRoots returns a copy of the module-relative Go roots indexed by the corpus.
func (c *Corpus) GoRoots() []string {
	roots := c.layout.goRoots()
	out := make([]string, len(roots))
	copy(out, roots)
	return out
}

// ResolvedGoRoots validates that every configured Layout.GoRoots directory
// exists under the module root and returns their normalized module-relative
// paths without trimming path bytes.
func (c *Corpus) ResolvedGoRoots() ([]string, error) {
	return resolveGoRoots(c.ModuleDir(), c.layout.goRoots())
}

func normalizeGoRoot(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("Layout.GoRoots entry %q is empty", raw)
	}
	if filepath.IsAbs(raw) {
		return "", fmt.Errorf("Layout.GoRoots entry %q must be module-relative", raw)
	}
	slash := filepath.ToSlash(raw)
	if strings.HasPrefix(slash, "/") {
		return "", fmt.Errorf("Layout.GoRoots entry %q must be module-relative", raw)
	}
	cleaned := cleanRel(slash)
	if cleaned == "" {
		cleaned = "."
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("Layout.GoRoots entry %q escapes module root", raw)
	}
	return cleaned, nil
}

func resolveGoRoots(moduleDir string, rawRoots []string) ([]string, error) {
	norm := make([]string, 0, len(rawRoots))
	for _, raw := range rawRoots {
		cleaned, err := normalizeGoRoot(raw)
		if err != nil {
			return nil, err
		}
		targetDir := moduleDir
		if cleaned != "." {
			targetDir = filepath.Join(moduleDir, filepath.FromSlash(cleaned))
		}
		var info os.FileInfo
		if cleaned == "." {
			info, err = os.Stat(targetDir)
		} else {
			info, err = os.Lstat(targetDir)
			if err == nil && info.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("Layout.GoRoots entry %q is a symlink; symlinked roots are not supported", raw)
			}
		}
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("Layout.GoRoots entry %q does not exist as a directory under module root", raw)
		}
		norm = append(norm, cleaned)
	}
	return norm, nil
}

// FindRoot walks upward from the current working directory until it finds a
// directory containing marker (a relative file path such as "go.mod" or
// "lycaon/go.mod").
func FindRoot(marker string) (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	rel := filepath.FromSlash(marker)
	for {
		if info, err := os.Stat(filepath.Join(dir, rel)); err == nil && !info.IsDir() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no repository root containing %s above the working directory", marker)
		}
		dir = parent
	}
}

// Root is the absolute repository root.
func (c *Corpus) Root() string { return c.root }

// ModuleDir returns the absolute Go module directory.
func (c *Corpus) ModuleDir() string { return c.layout.moduleDir(c.root) }

// corpusRel converts a module-relative file path to a corpus-root-relative path.
func (c *Corpus) corpusRel(modRel string) string {
	if modRel == "" || c == nil {
		return modRel
	}
	sub := cleanRel(c.layout.ModuleSubdir)
	if sub == "" || sub == "." {
		return modRel
	}
	return path.Join(sub, modRel)
}

// Stats reports the loads performed so far.
func (c *Corpus) Stats() Stats {
	return Stats{
		GoParses:       c.parses.Load(),
		TypeChecks:     c.typings.Load(),
		OnDemandUnits:  c.onDemandUnits.Load(),
		OnDemandChecks: c.onDemandChecks.Load(),
	}
}

// fileCoverage states whether f is covered by the type checker and why if it is
// not.
func (c *Corpus) fileCoverage(f *GoFile) fileCoverage {
	return c.Go().fileCoverage(f)
}

// OnClose registers a cleanup function invoked by Close.
func (c *Corpus) OnClose(fn func() error) {
	if fn == nil {
		return
	}
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	c.closers = append(c.closers, fn)
}

func (c *Corpus) scratchDir() (string, error) {
	return c.scratch.get(func() (string, error) { return os.MkdirTemp("", "snib-") })
}

// Scratch returns a directory loaders may write to. Close removes it.
func (c *Corpus) Scratch() string {
	dir, err := c.scratchDir()
	if err != nil {
		panic(abort{fmt.Errorf("create scratch directory: %w", err)})
	}
	return dir
}

// Close runs registered closers and removes the scratch directory if created.
func (c *Corpus) Close() error {
	c.closeMu.Lock()
	closers := append([]func() error(nil), c.closers...)
	c.closers = nil
	c.closeMu.Unlock()

	var errs []error
	for i := len(closers) - 1; i >= 0; i-- {
		if err := closers[i](); err != nil {
			errs = append(errs, err)
		}
	}
	if c.scratch.value != "" {
		errs = append(errs, os.RemoveAll(c.scratch.value))
	}
	return errors.Join(errs...)
}

// Path joins a repository-relative path onto the root.
func (c *Corpus) Path(rel string) string {
	return filepath.Join(c.root, filepath.FromSlash(rel))
}

type onceValue[T any] struct {
	once  sync.Once
	value T
	err   error
}

// get loads once. A load that ends its check through an accessor fails every
// later get with the same error.
func (o *onceValue[T]) get(load func() (T, error)) (T, error) {
	o.once.Do(func() {
		defer func() {
			if p := recover(); p != nil {
				failure, ok := p.(abort)
				if !ok {
					panic(p)
				}
				o.err = failure.err
			}
		}()
		o.value, o.err = load()
	})
	return o.value, o.err
}

// Part memoizes a derived input, such as a loaded catalog, under name. A load
// error ends the check.
func Part[T any](c *Corpus, name string, load func() (T, error)) T {
	raw, _ := c.parts.LoadOrStore(name, &onceValue[any]{})
	value, err := raw.(*onceValue[any]).get(func() (any, error) { return load() })
	if err != nil {
		panic(abort{fmt.Errorf("load %s: %w", name, err)})
	}
	return value.(T)
}

type runPartResult struct {
	targets        map[Identity]TargetFailure
	value          any
	unresolved     []Finding
	missingAnchors []Finding
	evidenceFailed bool
}

// RunPart memoizes a derived input under name like Part, executing load at most
// once with an internal Run and replaying any recorded unresolved references
// into every caller's Run. A shared part has no rule and cannot own violations
// or exemptions: calling Report, ReportAt, or Exempt on the part's
// Run ends the check with an error naming the part. A load error ends the check.
func RunPart[T any](r *Run, name string, load func(*Run) (T, error)) T {
	if name == "" {
		r.Fatalf("RunPart: empty part name")
	}
	raw, _ := r.Corpus.runParts.LoadOrStore(name, &onceValue[runPartResult]{})
	entry, err := raw.(*onceValue[runPartResult]).get(func() (runPartResult, error) {
		rec := &Run{Corpus: r.Corpus, partName: name, inPart: true}
		val, err := load(rec)
		if err != nil {
			return runPartResult{}, err
		}
		return runPartResult{
			value:          val,
			unresolved:     rec.unresolved,
			targets:        rec.targets,
			missingAnchors: rec.missingAnchors,
			evidenceFailed: rec.evidenceFailed,
		}, nil
	})
	if err != nil {
		panic(abort{fmt.Errorf("load %s: %w", name, err)})
	}
	for _, target := range entry.targets {
		r.recordTarget(target)
	}
	for _, f := range entry.unresolved {
		r.addUnresolved(f)
	}
	r.missingAnchors = append(r.missingAnchors, entry.missingAnchors...)
	if entry.evidenceFailed {
		r.evidenceFailed = true
	}
	if entry.value == nil {
		var zero T
		return zero
	}
	return entry.value.(T)
}

// ReadFile returns the cached raw bytes of a repository-relative file.
// Missing, empty, and unreadable files are cached distinctly so anchors,
// Corpus.Bytes/Text, and subpackages such as snib/data always observe a single
// consistent snapshot per Corpus.
func (c *Corpus) ReadFile(rel string) ([]byte, error) {
	rel = cleanRel(rel)
	raw, _ := c.texts.LoadOrStore(rel, &onceValue[[]byte]{})
	data, err := raw.(*onceValue[[]byte]).get(func() ([]byte, error) {
		return os.ReadFile(c.Path(rel))
	})
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), data...), nil
}

// readFile returns a non-empty repository file's bytes from the corpus snapshot.
func (c *Corpus) readFile(rel string) ([]byte, error) {
	rel = cleanRel(rel)
	data, err := c.ReadFile(rel)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("%s is empty", rel)
	}
	return data, nil
}

// Bytes returns a repository file; a missing or empty file ends the check.
func (c *Corpus) Bytes(rel string) []byte {
	data, err := c.readFile(rel)
	if err != nil {
		panic(abort{fmt.Errorf("read %s: %w", rel, err)})
	}
	return data
}

// Text returns a repository file as a string.
func (c *Corpus) Text(rel string) string { return string(c.Bytes(rel)) }

// Tree returns the files below a repository-relative directory with one of
// exts, in lexical path order. An empty selection ends the check.
func (c *Corpus) Tree(dir string, exts ...string) []TreeFile {
	normDir := cleanRel(dir)
	normExts := make([]string, 0, len(exts))
	extSet := make(map[string]bool, len(exts))
	for _, ext := range exts {
		e := strings.ToLower(strings.TrimSpace(ext))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		if !extSet[e] {
			extSet[e] = true
			normExts = append(normExts, e)
		}
	}
	sort.Strings(normExts)
	key := normDir + "\x00" + strings.Join(normExts, ",")

	raw, _ := c.trees.LoadOrStore(key, &onceValue[[]TreeFile]{})
	files, err := raw.(*onceValue[[]TreeFile]).get(func() ([]TreeFile, error) {
		return loadTree(c.Path(normDir), extSet)
	})
	if err != nil {
		panic(abort{fmt.Errorf("load %s: %w", dir, err)})
	}
	if len(files) == 0 {
		panic(abort{fmt.Errorf("empty selection: no %s files below %s", strings.Join(exts, ", "), dir)})
	}
	return files
}

func loadTree(root string, exts map[string]bool) ([]TreeFile, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", root)
	}
	var out []TreeFile
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root {
				switch d.Name() {
				case ".git", "node_modules", "vendor":
					return filepath.SkipDir
				}
			}
			return nil
		}
		if len(exts) > 0 && !exts[strings.ToLower(filepath.Ext(d.Name()))] {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out = append(out, TreeFile{
			path: p,
			Rel:  filepath.ToSlash(rel),
			data: data,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out, nil
}

// Glob returns repository-relative paths matching a slash pattern relative to
// the root. An empty match ends the check.
func (c *Corpus) Glob(pattern string) []string {
	matches, err := filepath.Glob(c.Path(pattern))
	if err != nil {
		panic(abort{fmt.Errorf("glob %s: %w", pattern, err)})
	}
	if len(matches) == 0 {
		panic(abort{fmt.Errorf("empty selection: nothing matches %s", pattern)})
	}
	out := make([]string, 0, len(matches))
	for _, match := range matches {
		rel, err := filepath.Rel(c.root, match)
		if err != nil {
			panic(abort{err})
		}
		out = append(out, filepath.ToSlash(rel))
	}
	sort.Strings(out)
	return out
}

func cleanRel(rel string) string {
	return strings.TrimPrefix(path.Clean(filepath.ToSlash(rel)), "./")
}
