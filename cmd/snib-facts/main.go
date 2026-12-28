// Command snib-facts exports located Go evidence facts as JSON for TypeScript
// Snib rules. It reads one JSON request on stdin and writes one JSON response
// on stdout.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"unicode/utf8"

	"github.com/paintedwolf-ai/snib"
	"golang.org/x/mod/modfile"
)

const releaseVersion = "0.4.0"

type buildContext struct {
	GOOS   string   `json:"goos,omitempty"`
	GOARCH string   `json:"goarch,omitempty"`
	Tags   []string `json:"tags,omitempty"`
	Cgo    bool     `json:"cgo,omitempty"`
}

type requestQuery struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Pkg        string `json:"pkg"`
	Type       string `json:"type,omitempty"`
	Symbol     string `json:"symbol,omitempty"`
	Field      string `json:"field,omitempty"`
	Projection string `json:"projection,omitempty"`
}

type request struct {
	Release      string         `json:"release"`
	Root         string         `json:"root"`
	Module       string         `json:"module"`
	BuildContext *buildContext  `json:"buildContext,omitempty"`
	Queries      []requestQuery `json:"queries"`
}

type exportedItem struct {
	Key     string `json:"key"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Derived bool   `json:"derived"`
}

type exportedFinding struct {
	Kind    string `json:"kind"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Message string `json:"message"`
}

type queryResult struct {
	ID      string           `json:"id"`
	Items   *[]exportedItem  `json:"items,omitempty"`
	Finding *exportedFinding `json:"finding,omitempty"`
}

type response struct {
	Release string        `json:"release"`
	Error   string        `json:"error,omitempty"`
	Results []queryResult `json:"results,omitempty"`
}

func writeResponse(resp response, exitCode int) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(resp)
	os.Exit(exitCode)
}

func parseProjection(p string) (snib.Projection, error) {
	switch p {
	case "value":
		return snib.Value, nil
	case "identity":
		return snib.ByIdentity, nil
	default:
		return 0, fmt.Errorf("invalid projection %q (want \"value\" or \"identity\")", p)
	}
}

func verifyGoModVersion(root, moduleSubdir string) error {
	modDir := root
	if moduleSubdir != "" {
		modDir = filepath.Join(root, filepath.FromSlash(moduleSubdir))
	}
	data, err := os.ReadFile(filepath.Join(modDir, "go.mod"))
	if err != nil {
		return fmt.Errorf("read go.mod: %w", err)
	}
	f, err := modfile.ParseLax("go.mod", data, nil)
	if err != nil {
		return fmt.Errorf("parse go.mod: %w", err)
	}
	if f.Module != nil && f.Module.Mod.Path == "github.com/paintedwolf-ai/snib" {
		return nil
	}
	wantVersion := "v" + releaseVersion
	var declared string
	for _, req := range f.Require {
		if req.Mod.Path == "github.com/paintedwolf-ai/snib" {
			declared = req.Mod.Version
			break
		}
	}
	if declared != wantVersion {
		if declared == "" {
			declared = "(none)"
		}
		return fmt.Errorf(
			"go.mod requires github.com/paintedwolf-ai/snib %s, expected %s to match @paintedwolf/snib@%s; update go.mod to require github.com/paintedwolf-ai/snib %s",
			declared, wantVersion, releaseVersion, wantVersion,
		)
	}
	return nil
}

func main() {
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		writeResponse(response{
			Release: releaseVersion,
			Error:   fmt.Sprintf("read stdin: %v", err),
		}, 1)
	}

	var req request
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&req); err != nil {
		writeResponse(response{
			Release: releaseVersion,
			Error:   fmt.Sprintf("invalid JSON request: %v", err),
		}, 1)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		writeResponse(response{
			Release: releaseVersion,
			Error:   "invalid JSON request: trailing content",
		}, 1)
	}

	if req.Release != releaseVersion {
		writeResponse(response{
			Release: releaseVersion,
			Error: fmt.Sprintf(
				"snib-facts release mismatch: caller requested %q, binary is %q; install github.com/paintedwolf-ai/snib v%s",
				req.Release, releaseVersion, req.Release,
			),
		}, 1)
	}
	if req.Root == "" {
		writeResponse(response{
			Release: releaseVersion,
			Error:   "request requires a non-empty root path",
		}, 1)
	}

	moduleSubdir := req.Module
	if moduleSubdir == "." {
		moduleSubdir = ""
	}
	if err := verifyGoModVersion(req.Root, moduleSubdir); err != nil {
		writeResponse(response{
			Release: releaseVersion,
			Error:   err.Error(),
		}, 1)
	}
	goModRel := "go.mod"
	if moduleSubdir != "" {
		goModRel = path.Join(moduleSubdir, "go.mod")
	}

	layout := snib.Layout{ModuleSubdir: moduleSubdir}
	if bc := req.BuildContext; bc != nil {
		layout.Contexts = []snib.BuildContext{{
			GOOS:   bc.GOOS,
			GOARCH: bc.GOARCH,
			Tags:   bc.Tags,
			Cgo:    bc.Cgo,
		}}
	}

	corpus := snib.Load(req.Root, layout)
	defer corpus.Close()

	results := make([]queryResult, 0, len(req.Queries))
	for _, q := range req.Queries {
		results = append(results, evalQuery(corpus, goModRel, q))
	}

	writeResponse(response{
		Release: releaseVersion,
		Results: results,
	}, 0)
}

func evalQuery(corpus *snib.Corpus, goModRel string, q requestQuery) queryResult {
	var items []snib.Item
	rule := snib.Invariant{
		Name:    "snib_facts",
		Claim:   "Export Go evidence facts.",
		Anchors: []snib.Anchor{snib.File(goModRel)},
		Check: func(r *snib.Run) {
			switch q.Kind {
			case "string_constants":
				proj, err := parseProjection(q.Projection)
				if err != nil {
					r.Fatal(err)
				}
				items = r.StringConstants(q.Pkg, q.Type, proj)
			case "array_keys":
				proj, err := parseProjection(q.Projection)
				if err != nil {
					r.Fatal(err)
				}
				items = r.ArrayKeys(q.Pkg, q.Symbol, q.Field, proj)
			case "map_keys":
				proj, err := parseProjection(q.Projection)
				if err != nil {
					r.Fatal(err)
				}
				items = r.MapKeys(q.Pkg, q.Symbol, proj)
			case "strings":
				items = r.Strings(q.Pkg, q.Symbol)
			default:
				r.Fatalf("unknown Go query kind %q", q.Kind)
			}
		},
	}

	res := snib.Evaluate(corpus, rule)
	if res.Err != nil {
		var se *snib.SiteError
		if errors.As(res.Err, &se) {
			return queryResult{
				ID: q.ID,
				Finding: &exportedFinding{
					Kind:    "error",
					File:    se.File,
					Line:    se.Line,
					Column:  se.Column,
					Message: se.Message,
				},
			}
		}
		return queryResult{
			ID: q.ID,
			Finding: &exportedFinding{
				Kind:    "error",
				Message: res.Err.Error(),
			},
		}
	}
	if len(res.MissingAnchors) > 0 {
		f := res.MissingAnchors[0]
		return queryResult{
			ID: q.ID,
			Finding: &exportedFinding{
				Kind:    "missing_anchor",
				File:    f.File,
				Line:    f.Line,
				Column:  f.Column,
				Message: f.Message,
			},
		}
	}
	if len(res.Unresolved) > 0 {
		f := res.Unresolved[0]
		return queryResult{
			ID: q.ID,
			Finding: &exportedFinding{
				Kind:    "unresolved",
				File:    f.File,
				Line:    f.Line,
				Column:  f.Column,
				Message: f.Message,
			},
		}
	}
	if len(res.TargetFailures) > 0 {
		tf := res.TargetFailures[0]
		return queryResult{
			ID: q.ID,
			Finding: &exportedFinding{
				Kind:    "invalid_target",
				Message: tf.String(),
			},
		}
	}

	out := make([]exportedItem, 0, len(items))
	for _, it := range items {
		site := it.Site()
		if !utf8.ValidString(it.Key()) || !utf8.ValidString(site.File) {
			return queryResult{
				ID: q.ID,
				Finding: &exportedFinding{
					Kind:    "error",
					File:    site.File,
					Line:    site.Line,
					Column:  site.Column,
					Message: "extracted Go string contains invalid UTF-8 bytes",
				},
			}
		}
		out = append(out, exportedItem{
			Key:     it.Key(),
			File:    site.File,
			Line:    site.Line,
			Column:  site.Column,
			Derived: it.Derived(),
		})
	}
	return queryResult{
		ID:    q.ID,
		Items: &out,
	}
}
