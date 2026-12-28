package tsfacts_test

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/data"
	"github.com/paintedwolf-ai/snib/tsfacts"
)

type conformanceCase struct {
	Name         string                 `json:"name"`
	Claim        string                 `json:"claim"`
	Anchors      []string               `json:"anchors"`
	GoModule     string                 `json:"go_module"`
	TSProjectDir string                 `json:"ts_project_dir"`
	Tsconfig     string                 `json:"tsconfig"`
	Exempt       []conformanceExemption `json:"exempt"`
	Check        conformanceCheck       `json:"check"`
}

type conformanceExemption struct {
	Call    string `json:"call"`
	Finding string `json:"finding"`
	Key     string `json:"key"`
	Reason  string `json:"reason"`
}

type conformanceCheck struct {
	Kind  string            `json:"kind"`
	Call  string            `json:"call"`
	Sides []conformanceSide `json:"sides"`
}

type conformanceSide struct {
	Name             string            `json:"name"`
	AllowEmptyReason string            `json:"allow_empty_reason"`
	Query            *conformanceQuery `json:"query"`
	Items            []conformanceItem `json:"items"`
}

type conformanceQuery struct {
	Kind       string   `json:"kind"`
	File       string   `json:"file"`
	Path       string   `json:"path"`
	Segments   []string `json:"segments"`
	Pkg        string   `json:"pkg"`
	Type       string   `json:"type"`
	Symbol     string   `json:"symbol"`
	Field      string   `json:"field"`
	Projection string   `json:"projection"`
}

type conformanceItem struct {
	Key     string `json:"key"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Derived bool   `json:"derived"`
}

type conformanceExpect struct {
	Findings []conformanceFinding `json:"findings"`
}

type conformanceSite struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

type conformanceFinding struct {
	Kind     string            `json:"kind"`
	Rule     string            `json:"rule"`
	Call     string            `json:"call"`
	Finding  string            `json:"finding"`
	Key      string            `json:"key"`
	File     string            `json:"file"`
	Line     int               `json:"line"`
	Column   int               `json:"column"`
	Evidence []conformanceSite `json:"evidence,omitempty"`
}

func isTSQuery(kind string) bool {
	return strings.HasPrefix(kind, "ts_")
}

func toTSQuery(q *conformanceQuery) tsfacts.Query {
	switch q.Kind {
	case "ts_string_union":
		return tsfacts.StringUnionQuery(q.File, q.Symbol)
	case "ts_array_keys":
		return tsfacts.ArrayKeysQuery(q.File, q.Symbol, q.Field)
	case "ts_string_array":
		return tsfacts.StringArrayQuery(q.File, q.Symbol)
	case "ts_object_keys":
		return tsfacts.ObjectKeysQuery(q.File, q.Symbol)
	default:
		panic("unexpected TS query kind: " + q.Kind)
	}
}

func parseGoProjection(p string) snib.Projection {
	switch p {
	case "identity":
		return snib.ByIdentity
	default:
		return snib.Value
	}
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
	if err != nil {
		t.Fatalf("copyDir %s -> %s: %v", src, dst, err)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	return abs
}

// TestConformanceModes1And3 runs every conformance case applicable to:
//   - Mode 1: Go alone (data + Go evidence)
//   - Mode 3: Go with TypeScript facts via tsfacts
func TestConformanceModes1And3(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	confRoot := filepath.Join(root, "conformance")
	tsNodeModules := filepath.Join(root, "ts", "node_modules")

	entries, err := os.ReadDir(confRoot)
	if err != nil {
		t.Fatalf("read conformance dir: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("conformance directory is empty")
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		caseName := entry.Name()
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			caseDir := filepath.Join(confRoot, caseName)
			caseBytes, err := os.ReadFile(filepath.Join(caseDir, "case.json"))
			if err != nil {
				t.Fatalf("read case.json: %v", err)
			}
			var tc conformanceCase
			if err := json.Unmarshal(caseBytes, &tc); err != nil {
				t.Fatalf("parse case.json: %v", err)
			}

			expectBytes, err := os.ReadFile(filepath.Join(caseDir, "expect.json"))
			if err != nil {
				t.Fatalf("read expect.json: %v", err)
			}
			var want conformanceExpect
			if err := json.Unmarshal(expectBytes, &want); err != nil {
				t.Fatalf("parse expect.json: %v", err)
			}

			var tsQueries []tsfacts.Query
			hasTS := false
			for _, s := range tc.Check.Sides {
				if s.Query != nil && isTSQuery(s.Query.Kind) {
					hasTS = true
					tsQueries = append(tsQueries, toTSQuery(s.Query))
				}
			}

			workRepo := filepath.Join(caseDir, "repo")
			if hasTS {
				tmp := t.TempDir()
				copyDir(t, workRepo, tmp)
				if err := os.Symlink(tsNodeModules, filepath.Join(tmp, "node_modules")); err != nil {
					t.Fatalf("symlink node_modules: %v", err)
				}
				workRepo = tmp
			}

			layout := snib.Layout{ModuleSubdir: tc.GoModule}
			corpus := snib.Load(workRepo, layout)
			defer corpus.Close()

			tsProj := tsfacts.Project{
				Dir:      tc.TSProjectDir,
				Tsconfig: tc.Tsconfig,
				Queries:  tsQueries,
			}

			anchors := make([]snib.Anchor, 0, len(tc.Anchors))
			for _, a := range tc.Anchors {
				anchors = append(anchors, snib.File(a))
			}
			exempts := make([]snib.Exemption, 0, len(tc.Exempt))
			for _, ex := range tc.Exempt {
				exempts = append(exempts, snib.Exemption{
					Call:    ex.Call,
					Finding: ex.Finding,
					Key:     ex.Key,
					Reason:  ex.Reason,
				})
			}

			rule := snib.Invariant{
				Name:    tc.Name,
				Claim:   tc.Claim,
				Anchors: anchors,
				Exempt:  exempts,
				Check: func(r *snib.Run) {
					sides := make([]snib.Side, 0, len(tc.Check.Sides))
					for _, s := range tc.Check.Sides {
						var items []snib.Item
						if s.Query != nil {
							items = runConformanceQuery(r, tsProj, s.Query)
						} else {
							items = make([]snib.Item, 0, len(s.Items))
							for _, it := range s.Items {
								item := snib.InputItem(snib.InputSite{
									File:   it.File,
									Line:   it.Line,
									Column: it.Column,
									Key:    it.Key,
								})
								if it.Derived {
									item = item.AsDerived()
								}
								items = append(items, item)
							}
						}
						sides = append(sides, snib.Side{
							Name:             s.Name,
							Items:            items,
							AllowEmptyReason: s.AllowEmptyReason,
						})
					}
					switch tc.Check.Kind {
					case "exact_coverage":
						r.ExactCoverage(tc.Check.Call, sides[0], sides[1])
					case "equivalent_sets":
						r.EquivalentSets(tc.Check.Call, sides[0], sides[1])
					case "subset":
						r.Subset(tc.Check.Call, sides[0], sides[1])
					case "unique":
						r.Unique(tc.Check.Call, sides[0])
					default:
						r.Fatalf("unknown check kind %q", tc.Check.Kind)
					}
				},
			}

			res := snib.Evaluate(corpus, rule)
			got := normalizeGoResult(res)
			wantFindings := normalizeWant(want.Findings)
			if !reflect.DeepEqual(got, wantFindings) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				wantJSON, _ := json.MarshalIndent(wantFindings, "", "  ")
				t.Fatalf("conformance mismatch for %s:\ngot:\n%s\nwant:\n%s\nraw result:\n%s",
					caseName, gotJSON, wantJSON, res)
			}
		})
	}
}

func runConformanceQuery(r *snib.Run, tsProj tsfacts.Project, q *conformanceQuery) []snib.Item {
	switch q.Kind {
	case "data_values":
		if len(q.Segments) > 0 {
			return data.ValuesAt(r, q.File, q.Segments...)
		}
		return data.Values(r, q.File, q.Path)
	case "data_keys":
		if len(q.Segments) > 0 {
			return data.KeysAt(r, q.File, q.Segments...)
		}
		return data.Keys(r, q.File, q.Path)
	case "go_string_constants":
		return r.StringConstants(q.Pkg, q.Type, parseGoProjection(q.Projection))
	case "go_array_keys":
		return r.ArrayKeys(q.Pkg, q.Symbol, q.Field, parseGoProjection(q.Projection))
	case "go_map_keys":
		return r.MapKeys(q.Pkg, q.Symbol, parseGoProjection(q.Projection))
	case "go_strings":
		return r.Strings(q.Pkg, q.Symbol)
	case "ts_string_union":
		return tsfacts.StringUnion(r, tsProj, q.File, q.Symbol)
	case "ts_array_keys":
		return tsfacts.ArrayKeys(r, tsProj, q.File, q.Symbol, q.Field)
	case "ts_string_array":
		return tsfacts.StringArray(r, tsProj, q.File, q.Symbol)
	case "ts_object_keys":
		return tsfacts.ObjectKeys(r, tsProj, q.File, q.Symbol)
	default:
		r.Fatalf("unknown query kind %q", q.Kind)
		return nil
	}
}

func normalizeWant(in []conformanceFinding) []conformanceFinding {
	out := make([]conformanceFinding, len(in))
	copy(out, in)
	for i := range out {
		if len(out[i].Evidence) == 0 {
			out[i].Evidence = nil
		}
	}
	sortConformanceFindings(out)
	return out
}

func normalizeGoResult(res snib.Result) []conformanceFinding {
	out := []conformanceFinding{}
	for _, f := range res.Violations {
		var ev []conformanceSite
		for _, s := range f.Evidence {
			ev = append(ev, conformanceSite{File: s.File, Line: s.Line, Column: s.Column})
		}
		out = append(out, conformanceFinding{
			Kind:     "violation",
			Rule:     res.Rule,
			Call:     f.Call,
			Finding:  f.Name,
			Key:      f.Key,
			File:     f.File,
			Line:     f.Line,
			Column:   f.Column,
			Evidence: ev,
		})
	}
	for _, f := range res.Unresolved {
		out = append(out, conformanceFinding{
			Kind:    "unresolved",
			Rule:    res.Rule,
			Call:    f.Call,
			Finding: f.Name,
			Key:     f.Key,
			File:    f.File,
			Line:    f.Line,
			Column:  f.Column,
		})
	}
	for _, f := range res.MissingAnchors {
		out = append(out, conformanceFinding{
			Kind:   "missing_anchor",
			Rule:   res.Rule,
			File:   f.File,
			Line:   f.Line,
			Column: f.Column,
		})
	}
	for _, id := range res.StaleExemptions {
		out = append(out, conformanceFinding{
			Kind:    "stale_exemption",
			Rule:    res.Rule,
			Call:    id.Call,
			Finding: id.Finding,
			Key:     id.Key,
		})
	}
	if res.Err != nil {
		var se *snib.SiteError
		if errors.As(res.Err, &se) {
			out = append(out, conformanceFinding{
				Kind:   "error",
				Rule:   res.Rule,
				Call:   se.Call,
				File:   se.File,
				Line:   se.Line,
				Column: se.Column,
			})
		} else {
			out = append(out, conformanceFinding{
				Kind: "error",
				Rule: res.Rule,
			})
		}
	}
	sortConformanceFindings(out)
	return out
}

func sortConformanceFindings(items []conformanceFinding) {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		if a.Call != b.Call {
			return a.Call < b.Call
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		if a.Finding != b.Finding {
			return a.Finding < b.Finding
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Kind < b.Kind
	})
}
