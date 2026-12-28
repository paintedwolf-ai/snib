// Package tsfacts reads located TypeScript evidence facts for Go Snib rules by
// running the bundled TypeScript exporter under Node once per corpus.
package tsfacts

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/paintedwolf-ai/snib"
)

//go:embed exporter.mjs
var embeddedExporter []byte

const (
	releaseVersion = "0.4.0"
	defaultTimeout = 120 * time.Second
)

// Query identifies one TypeScript evidence extraction in a Project batch.
type Query struct {
	kind   string
	file   string
	symbol string
	field  string
}

// StringUnionQuery declares a StringUnion query for Project.Queries.
func StringUnionQuery(file, symbol string) Query {
	return Query{kind: "string_union", file: file, symbol: symbol}
}

// ArrayKeysQuery declares an ArrayKeys query for Project.Queries.
func ArrayKeysQuery(file, symbol, field string) Query {
	return Query{kind: "array_keys", file: file, symbol: symbol, field: field}
}

// StringArrayQuery declares a StringArray query for Project.Queries.
func StringArrayQuery(file, symbol string) Query {
	return Query{kind: "string_array", file: file, symbol: symbol}
}

// ObjectKeysQuery declares an ObjectKeys query for Project.Queries.
func ObjectKeysQuery(file, symbol string) Query {
	return Query{kind: "object_keys", file: file, symbol: symbol}
}

func (q Query) String() string {
	switch q.kind {
	case "string_union":
		return fmt.Sprintf("StringUnion(%q, %q)", q.file, q.symbol)
	case "array_keys":
		return fmt.Sprintf("ArrayKeys(%q, %q, %q)", q.file, q.symbol, q.field)
	case "string_array":
		return fmt.Sprintf("StringArray(%q, %q)", q.file, q.symbol)
	case "object_keys":
		return fmt.Sprintf("ObjectKeys(%q, %q)", q.file, q.symbol)
	default:
		return fmt.Sprintf("Query(%q)", q.kind)
	}
}

func validateQuery(q Query) error {
	if !utf8.ValidString(q.file) || strings.TrimSpace(q.file) == "" {
		return fmt.Errorf("tsfacts: query %s requires a valid UTF-8 nonblank file path", q.kind)
	}
	if !utf8.ValidString(q.symbol) || strings.TrimSpace(q.symbol) == "" {
		return fmt.Errorf("tsfacts: query %s requires a valid UTF-8 nonblank symbol name", q.kind)
	}
	switch q.kind {
	case "string_union", "string_array", "object_keys":
		return nil
	case "array_keys":
		if !utf8.ValidString(q.field) || strings.TrimSpace(q.field) == "" {
			return errors.New("tsfacts: ArrayKeys requires a valid UTF-8 nonblank field name")
		}
		return nil
	default:
		return fmt.Errorf("tsfacts: invalid query kind %q", q.kind)
	}
}

// Project configures the TypeScript project and immutable query batch for a corpus.
// Dir and Tsconfig are relative to the corpus root (Tsconfig is relative to Dir
// and defaults to "tsconfig.json"). Omitting Queries implies a singleton batch
// for the first request.
type Project struct {
	Dir      string
	Tsconfig string
	Queries  []Query
}

// StringUnion extracts members of a TypeScript string literal union type alias.
func StringUnion(r *snib.Run, project Project, file, symbol string) []snib.Item {
	return fetch(r, project, StringUnionQuery(file, symbol))
}

// ArrayKeys extracts field values from elements of a TypeScript const array of object literals.
func ArrayKeys(r *snib.Run, project Project, file, symbol, field string) []snib.Item {
	return fetch(r, project, ArrayKeysQuery(file, symbol, field))
}

// StringArray extracts elements of a TypeScript const array of string literals.
func StringArray(r *snib.Run, project Project, file, symbol string) []snib.Item {
	return fetch(r, project, StringArrayQuery(file, symbol))
}

// ObjectKeys extracts property names of a TypeScript const object literal.
func ObjectKeys(r *snib.Run, project Project, file, symbol string) []snib.Item {
	return fetch(r, project, ObjectKeysQuery(file, symbol))
}

type exporterQuery struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	File   string `json:"file"`
	Symbol string `json:"symbol"`
	Field  string `json:"field,omitempty"`
}

type exporterRequest struct {
	Release    string          `json:"release"`
	Root       string          `json:"root"`
	ProjectDir string          `json:"projectDir"`
	Tsconfig   string          `json:"tsconfig"`
	Queries    []exporterQuery `json:"queries"`
}

type exportedItem struct {
	Key     *string `json:"key"`
	File    *string `json:"file"`
	Line    *int    `json:"line"`
	Column  *int    `json:"column"`
	Derived *bool   `json:"derived"`
}

type exportedFinding struct {
	Kind    *string `json:"kind"`
	File    *string `json:"file"`
	Line    *int    `json:"line"`
	Column  *int    `json:"column"`
	Message *string `json:"message"`
}

type validatedFinding struct {
	Kind    string
	File    string
	Line    int
	Column  int
	Message string
}

type exporterQueryResult struct {
	ID      *string          `json:"id"`
	Items   []exportedItem   `json:"items"`
	Finding *exportedFinding `json:"finding"`
}

type exporterResponse struct {
	Release         string                `json:"release"`
	CompilerVersion string                `json:"compilerVersion"`
	Error           string                `json:"error"`
	Results         []exporterQueryResult `json:"results"`
}

type cachedQueryResult struct {
	items   []snib.Item
	finding *validatedFinding
}

type corpusBatch struct {
	mu              sync.Mutex
	initialized     bool
	dir             string
	tsconfig        string
	explicitQueries bool
	declaredSet     map[Query]bool
	orderedQueries  []Query

	once  sync.Once
	byKey map[Query]cachedQueryResult
	err   error
}

type runnerOverride struct {
	nodeBinary  string
	scriptBytes []byte
	timeout     time.Duration
	env         []string
	onSpawn     func()
}

var (
	overrideMu      sync.RWMutex
	currentOverride *runnerOverride
)

func getRunnerOverride() *runnerOverride {
	overrideMu.RLock()
	defer overrideMu.RUnlock()
	return currentOverride
}

func normalizeDir(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("tsfacts: invalid UTF-8 in project Dir")
	}
	if raw == "" || raw == "." {
		return ".", nil
	}
	if strings.Contains(raw, `\`) || strings.HasPrefix(raw, "/") || filepath.IsAbs(raw) {
		return "", fmt.Errorf("tsfacts: invalid project Dir %q", raw)
	}
	cleaned := path.Clean(raw)
	if cleaned == "." {
		return ".", nil
	}
	if !fs.ValidPath(cleaned) || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("tsfacts: invalid project Dir %q", raw)
	}
	return cleaned, nil
}

func normalizeTsconfig(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("tsfacts: invalid UTF-8 in project Tsconfig")
	}
	if raw == "" {
		return "tsconfig.json", nil
	}
	if strings.Contains(raw, `\`) || strings.HasPrefix(raw, "/") || filepath.IsAbs(raw) {
		return "", fmt.Errorf("tsfacts: invalid project Tsconfig %q", raw)
	}
	cleaned := path.Clean(raw)
	if !fs.ValidPath(cleaned) || cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("tsfacts: invalid project Tsconfig %q", raw)
	}
	return cleaned, nil
}

func equalQuerySets(a, b map[Query]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func fetch(r *snib.Run, project Project, q Query) []snib.Item {
	if r == nil || r.Corpus == nil {
		panic("tsfacts: nil Run or Corpus")
	}
	if err := validateQuery(q); err != nil {
		r.Fatal(err)
	}
	dir, err := normalizeDir(project.Dir)
	if err != nil {
		r.Fatal(err)
	}
	tsconfig, err := normalizeTsconfig(project.Tsconfig)
	if err != nil {
		r.Fatal(err)
	}

	// Snapshot Project.Queries so later caller mutation cannot affect the batch.
	hasExplicit := len(project.Queries) > 0
	var snapOrdered []Query
	var snapSet map[Query]bool
	if hasExplicit {
		snapSet = make(map[Query]bool, len(project.Queries))
		snapOrdered = make([]Query, 0, len(project.Queries))
		for _, dq := range project.Queries {
			if err := validateQuery(dq); err != nil {
				r.Fatal(err)
			}
			if !snapSet[dq] {
				snapSet[dq] = true
				snapOrdered = append(snapOrdered, dq)
			}
		}
	}

	batch := snib.Part(r.Corpus, "snib/tsfacts", func() (*corpusBatch, error) {
		return &corpusBatch{}, nil
	})

	batch.mu.Lock()
	if !batch.initialized {
		if hasExplicit {
			if !snapSet[q] {
				batch.mu.Unlock()
				r.Fatalf("tsfacts: undeclared query %s (not listed in Project.Queries)", q)
			}
			batch.dir = dir
			batch.tsconfig = tsconfig
			batch.explicitQueries = true
			batch.declaredSet = snapSet
			batch.orderedQueries = snapOrdered
		} else {
			batch.dir = dir
			batch.tsconfig = tsconfig
			batch.explicitQueries = false
			batch.declaredSet = map[Query]bool{q: true}
			batch.orderedQueries = []Query{q}
		}
		batch.initialized = true
	} else {
		if dir != batch.dir || tsconfig != batch.tsconfig {
			batchDir, batchTsconfig := batch.dir, batch.tsconfig
			batch.mu.Unlock()
			r.Fatalf("tsfacts: different TypeScript project {Dir:%q, Tsconfig:%q} (corpus already bound to {Dir:%q, Tsconfig:%q})",
				dir, tsconfig, batchDir, batchTsconfig)
		}
		if batch.explicitQueries {
			if !hasExplicit || !equalQuerySets(snapSet, batch.declaredSet) {
				batch.mu.Unlock()
				r.Fatalf("tsfacts: inconsistent Project.Queries batch for corpus")
			}
		} else if hasExplicit {
			if !equalQuerySets(snapSet, batch.declaredSet) {
				batch.mu.Unlock()
				r.Fatalf("tsfacts: inconsistent Project.Queries batch (corpus already bound to implicit singleton batch)")
			}
		}
		if !batch.declaredSet[q] {
			batch.mu.Unlock()
			r.Fatalf("tsfacts: undeclared query %s (declare all TypeScript queries in Project.Queries)", q)
		}
	}
	runDir := batch.dir
	runTsconfig := batch.tsconfig
	runQueries := batch.orderedQueries
	batch.mu.Unlock()

	batch.once.Do(func() {
		batch.byKey, batch.err = executeExporter(r.Corpus, runDir, runTsconfig, runQueries)
	})

	if batch.err != nil {
		r.Fatal(batch.err)
	}

	res, ok := batch.byKey[q]
	if !ok {
		r.Fatalf("tsfacts: missing result for query %s", q)
	}
	if res.finding != nil {
		f := res.finding
		site := snib.InputSite{File: f.File, Line: f.Line, Column: f.Column}
		switch f.Kind {
		case "missing_anchor":
			r.ReportMissingAnchor(site, "%s", f.Message)
			return nil
		case "unresolved":
			r.RecordUnresolved(site, "%s", f.Message)
			return nil
		case "invalid_target", "error":
			r.Fatal(&snib.SiteError{
				File:    site.File,
				Line:    site.Line,
				Column:  site.Column,
				Message: f.Message,
			})
		default:
			r.Fatalf("tsfacts: unexpected finding kind %q: %s", f.Kind, f.Message)
		}
	}

	out := make([]snib.Item, len(res.items))
	copy(out, res.items)
	return out
}

func executeExporter(
	c *snib.Corpus,
	projectDir string,
	tsconfig string,
	queries []Query,
) (map[Query]cachedQueryResult, error) {
	ov := getRunnerOverride()
	nodeBin := "node"
	script := embeddedExporter
	timeout := defaultTimeout
	var env []string
	if ov != nil {
		if ov.nodeBinary != "" {
			nodeBin = ov.nodeBinary
		}
		if ov.scriptBytes != nil {
			script = ov.scriptBytes
		}
		if ov.timeout > 0 {
			timeout = ov.timeout
		}
		env = ov.env
		if ov.onSpawn != nil {
			ov.onSpawn()
		}
	}

	// Resolve node binary cleanly so missing PATH produces a clear install message.
	var resolvedNode string
	if env != nil {
		resolvedNode = lookPathInEnv(nodeBin, env)
		if resolvedNode == "" {
			return nil, fmt.Errorf("tsfacts: %s not found in PATH; install Node.js 20 or later to read TypeScript facts", nodeBin)
		}
	} else {
		var err error
		resolvedNode, err = exec.LookPath(nodeBin)
		if err != nil {
			return nil, fmt.Errorf("tsfacts: %s not found in PATH; install Node.js 20 or later to read TypeScript facts", nodeBin)
		}
	}

	scriptPath := filepath.Join(c.Scratch(), "tsfacts-exporter.mjs")
	if err := os.WriteFile(scriptPath, script, 0o600); err != nil {
		return nil, fmt.Errorf("tsfacts: write exporter script: %w", err)
	}

	reqQueries := make([]exporterQuery, len(queries))
	byID := make(map[string]Query, len(queries))
	for i, q := range queries {
		id := fmt.Sprintf("q%d", i)
		byID[id] = q
		reqQueries[i] = exporterQuery{
			ID:     id,
			Kind:   q.kind,
			File:   q.file,
			Symbol: q.symbol,
			Field:  q.field,
		}
	}

	req := exporterRequest{
		Release:    releaseVersion,
		Root:       c.Root(),
		ProjectDir: projectDir,
		Tsconfig:   tsconfig,
		Queries:    reqQueries,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("tsfacts: marshal exporter request: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, resolvedNode, scriptPath)
	configureProcessGroup(cmd)
	cmd.Dir = c.Root()
	if env != nil {
		cmd.Env = env
	} else {
		cmd.Env = os.Environ()
	}
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("tsfacts: TypeScript exporter timed out after %s; ensure Node.js 20+ and typescript 6.0 are installed", timeout)
	}
	if runErr != nil {
		// Check whether stdout contains a structured JSON error or version mismatch.
		if resp, ok := decodeSingleResponse(stdout.Bytes()); ok {
			if resp.Release != "" && resp.Release != releaseVersion {
				return nil, fmt.Errorf("tsfacts: exporter release mismatch: got %q, expected %q; update github.com/paintedwolf-ai/snib to v%s",
					resp.Release, releaseVersion, releaseVersion)
			}
			if resp.Error != "" {
				return nil, fmt.Errorf("tsfacts: %s", resp.Error)
			}
		}
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = runErr.Error()
		}
		return nil, fmt.Errorf("tsfacts: TypeScript exporter failed (%s); ensure Node.js 20+ and typescript 6.0 are installed in node_modules", errMsg)
	}

	resp, ok := decodeSingleResponse(stdout.Bytes())
	if !ok {
		return nil, fmt.Errorf("tsfacts: TypeScript exporter produced invalid JSON output")
	}
	if resp.Release != releaseVersion {
		return nil, fmt.Errorf("tsfacts: exporter release mismatch: got %q, expected %q; update github.com/paintedwolf-ai/snib to v%s",
			resp.Release, releaseVersion, releaseVersion)
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("tsfacts: %s", resp.Error)
	}

	return validateAndConvertResults(resp.Results, byID)
}

func lookPathInEnv(bin string, env []string) string {
	if strings.ContainsRune(bin, os.PathSeparator) {
		if info, err := os.Stat(bin); err == nil && !info.IsDir() {
			return bin
		}
		return ""
	}
	var pathVal string
	for _, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			pathVal = strings.TrimPrefix(e, "PATH=")
			break
		}
	}
	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, bin)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

func hasUnpairedSurrogateEscape(data []byte) bool {
	isHex := func(b byte) bool {
		return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
	}
	hexVal := func(b byte) uint16 {
		switch {
		case b >= '0' && b <= '9':
			return uint16(b - '0')
		case b >= 'a' && b <= 'f':
			return uint16(b-'a') + 10
		default:
			return uint16(b-'A') + 10
		}
	}
	parseHex4 := func(s []byte) (uint16, bool) {
		if len(s) < 4 || !isHex(s[0]) || !isHex(s[1]) || !isHex(s[2]) || !isHex(s[3]) {
			return 0, false
		}
		return (hexVal(s[0]) << 12) | (hexVal(s[1]) << 8) | (hexVal(s[2]) << 4) | hexVal(s[3]), true
	}
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' || i+1 >= len(data) {
			continue
		}
		if data[i+1] == '\\' {
			i++
			continue
		}
		if data[i+1] == 'u' && i+5 < len(data) {
			code, ok := parseHex4(data[i+2 : i+6])
			if !ok {
				continue
			}
			if code >= 0xD800 && code <= 0xDBFF {
				if i+11 < len(data) && data[i+6] == '\\' && data[i+7] == 'u' {
					if low, ok2 := parseHex4(data[i+8 : i+12]); ok2 && low >= 0xDC00 && low <= 0xDFFF {
						i += 11
						continue
					}
				}
				return true
			}
			if code >= 0xDC00 && code <= 0xDFFF {
				return true
			}
			i += 5
		}
	}
	return false
}

func isValidCorpusRel(rel string) bool {
	if rel == "" || rel == "." || strings.Contains(rel, `\`) || strings.HasPrefix(rel, "/") || !fs.ValidPath(rel) || !filepath.IsLocal(rel) {
		return false
	}
	return true
}

// validateStrictJSONTokens enforces recursive unique JSON object member names
// and exact-case schema keys (preventing encoding/json from silently keeping
// duplicate keys or matching keys case-insensitively).
func validateStrictJSONTokens(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("expected JSON object")
	}
	if err := walkStrictJSONObject(dec, "root"); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON content")
	}
	return nil
}

var allowedKeysBySchema = map[string]map[string]string{
	"root": {
		"release":         "",
		"compilerVersion": "",
		"error":           "",
		"results":         "results_array",
	},
	"result_entry": {
		"id":      "",
		"items":   "items_array",
		"finding": "finding_obj",
	},
	"item_obj": {
		"key":     "",
		"file":    "",
		"line":    "",
		"column":  "",
		"derived": "",
	},
	"finding_obj": {
		"kind":    "",
		"file":    "",
		"line":    "",
		"column":  "",
		"message": "",
	},
}

func walkStrictJSONObject(dec *json.Decoder, schema string) error {
	allowed := allowedKeysBySchema[schema]
	seen := make(map[string]bool)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := keyTok.(string)
		if !ok {
			return errors.New("expected object key string")
		}
		if seen[key] {
			return fmt.Errorf("duplicate JSON object key %q", key)
		}
		seen[key] = true
		var childSchema string
		if allowed != nil {
			cs, ok := allowed[key]
			if !ok {
				return fmt.Errorf("unexpected JSON key %q in %s", key, schema)
			}
			childSchema = cs
		}
		if err := walkStrictJSONValue(dec, childSchema); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := endTok.(json.Delim); !ok || d != '}' {
		return errors.New("expected closing '}'")
	}
	return nil
}

func walkStrictJSONValue(dec *json.Decoder, schema string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return walkStrictJSONObject(dec, schema)
	case '[':
		elemSchema := ""
		switch schema {
		case "results_array":
			elemSchema = "result_entry"
		case "items_array":
			elemSchema = "item_obj"
		}
		for dec.More() {
			if err := walkStrictJSONValue(dec, elemSchema); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := endTok.(json.Delim); !ok || d != ']' {
			return errors.New("expected closing ']'")
		}
		return nil
	default:
		return fmt.Errorf("unexpected delimiter %q", delim)
	}
}

func decodeSingleResponse(data []byte) (exporterResponse, bool) {
	if len(bytes.TrimSpace(data)) == 0 {
		return exporterResponse{}, false
	}
	if !utf8.Valid(data) || hasUnpairedSurrogateEscape(data) {
		return exporterResponse{}, false
	}
	if err := validateStrictJSONTokens(data); err != nil {
		return exporterResponse{}, false
	}
	var resp exporterResponse
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&resp); err != nil {
		return exporterResponse{}, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return exporterResponse{}, false
	}
	return resp, true
}

func validateAndConvertResults(
	raw []exporterQueryResult,
	byID map[string]Query,
) (map[Query]cachedQueryResult, error) {
	seen := make(map[string]bool, len(byID))
	out := make(map[Query]cachedQueryResult, len(byID))

	for _, entry := range raw {
		if entry.ID == nil {
			return nil, fmt.Errorf("tsfacts: exporter response entry is missing id")
		}
		id := *entry.ID
		q, known := byID[id]
		if !known {
			return nil, fmt.Errorf("tsfacts: exporter response contains unknown query id %q", id)
		}
		if seen[id] {
			return nil, fmt.Errorf("tsfacts: exporter response contains duplicate query id %q", id)
		}
		seen[id] = true

		expectedFile := path.Clean(q.file)

		hasItems := entry.Items != nil
		hasFinding := entry.Finding != nil
		if hasItems == hasFinding {
			return nil, fmt.Errorf("tsfacts: exporter response for %q must contain exactly one of items or finding", id)
		}

		if hasItems {
			items := make([]snib.Item, 0, len(entry.Items))
			for _, it := range entry.Items {
				if it.Key == nil || it.File == nil || it.Line == nil || it.Column == nil || it.Derived == nil {
					return nil, fmt.Errorf("tsfacts: exporter response for %q contains incomplete item", id)
				}
				if !utf8.ValidString(*it.Key) || !utf8.ValidString(*it.File) {
					return nil, fmt.Errorf("tsfacts: exporter response for %q contains invalid UTF-8", id)
				}
				if !isValidCorpusRel(*it.File) {
					return nil, fmt.Errorf("tsfacts: exporter response for %q contains invalid item path %q", id, *it.File)
				}
				if *it.File != expectedFile {
					return nil, fmt.Errorf("tsfacts: exporter response for %q cites file %q, expected %q", id, *it.File, expectedFile)
				}
				if *it.Line < 1 || *it.Column < 1 {
					return nil, fmt.Errorf("tsfacts: exporter response for %q contains invalid item site %d:%d", id, *it.Line, *it.Column)
				}
				item := snib.InputItem(snib.InputSite{
					File:   *it.File,
					Line:   *it.Line,
					Column: *it.Column,
					Key:    *it.Key,
				})
				if *it.Derived {
					item = item.AsDerived()
				}
				items = append(items, item)
			}
			out[q] = cachedQueryResult{items: items}
		} else {
			f := entry.Finding
			if f.Kind == nil || f.File == nil || f.Line == nil || f.Column == nil || f.Message == nil {
				return nil, fmt.Errorf("tsfacts: exporter response for %q contains incomplete finding", id)
			}
			switch *f.Kind {
			case "unresolved", "missing_anchor", "invalid_target", "error":
			default:
				return nil, fmt.Errorf("tsfacts: exporter response for %q contains invalid finding kind %q", id, *f.Kind)
			}
			if *f.File != "" {
				if !isValidCorpusRel(*f.File) {
					return nil, fmt.Errorf("tsfacts: exporter response for %q contains invalid finding path %q", id, *f.File)
				}
				if *f.File != expectedFile {
					return nil, fmt.Errorf("tsfacts: exporter response for %q finding cites file %q, expected %q", id, *f.File, expectedFile)
				}
			}
			if *f.Line < 0 || *f.Column < 0 {
				return nil, fmt.Errorf("tsfacts: exporter response for %q contains negative finding line/column", id)
			}
			out[q] = cachedQueryResult{
				finding: &validatedFinding{
					Kind:    *f.Kind,
					File:    *f.File,
					Line:    *f.Line,
					Column:  *f.Column,
					Message: *f.Message,
				},
			}
		}
	}

	if len(seen) != len(byID) {
		return nil, fmt.Errorf("tsfacts: exporter response incomplete: got %d of %d queries", len(seen), len(byID))
	}
	return out, nil
}
