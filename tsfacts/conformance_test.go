package tsfacts_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/data"
	"github.com/paintedwolf-ai/snib/tsfacts"
)

type conformanceMode int

const (
	modeGoAlone conformanceMode = iota
	modeGoWithTS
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

type conformanceID struct {
	Call    string `json:"call"`
	Finding string `json:"finding"`
	Key     string `json:"key"`
}

type conformanceExpect struct {
	Findings           []conformanceFinding `json:"findings"`
	ConsumedExemptions []conformanceID      `json:"consumed_exemptions,omitempty"`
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

func decodeStrictJSON(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("trailing JSON content")
	}
	return nil
}

// validateConformanceCase strictly validates case.json and expect.json BEFORE
// mode selection so malformed cases can never be silently bypassed.
func validateConformanceCase(t *testing.T, caseName string, tc conformanceCase, want conformanceExpect) {
	t.Helper()
	if want.Findings == nil {
		t.Fatalf("%s: expect.json missing required 'findings' array", caseName)
	}
	var wantSides int
	switch tc.Check.Kind {
	case "exact_coverage", "equivalent_sets", "subset":
		wantSides = 2
	case "unique":
		wantSides = 1
	default:
		t.Fatalf("%s: case.json has unknown check kind %q", caseName, tc.Check.Kind)
	}
	if len(tc.Check.Sides) != wantSides {
		t.Fatalf("%s: case.json check %q requires %d side(s), got %d", caseName, tc.Check.Kind, wantSides, len(tc.Check.Sides))
	}
	for i, s := range tc.Check.Sides {
		hasQuery := s.Query != nil
		hasItems := s.Items != nil
		if hasQuery == hasItems {
			t.Fatalf("%s: case.json side[%d] must specify exactly one of query or items", caseName, i)
		}
		if s.Query != nil {
			switch s.Query.Kind {
			case "data_values", "data_keys",
				"go_string_constants", "go_array_keys", "go_map_keys", "go_strings",
				"ts_string_union", "ts_array_keys", "ts_string_array", "ts_object_keys":
			default:
				t.Fatalf("%s: case.json side[%d] has unknown query kind %q", caseName, i, s.Query.Kind)
			}
			switch s.Query.Projection {
			case "", "value", "identity":
			default:
				t.Fatalf("%s: case.json side[%d] has unknown projection %q", caseName, i, s.Query.Projection)
			}
		}
	}
}

// TestConformanceMode1GoAlone is the single authoritative Go conformance runner
// for Mode 1 (Go alone: data + Go evidence). It requires no Node toolchain.
func TestConformanceMode1GoAlone(t *testing.T) {
	t.Parallel()
	runConformanceMode(t, modeGoAlone)
}

func runConformanceMode(t *testing.T, mode conformanceMode) {
	t.Helper()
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

	ranCount := 0
	excludedCount := 0

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		caseName := entry.Name()
		caseDir := filepath.Join(confRoot, caseName)
		caseBytes, err := os.ReadFile(filepath.Join(caseDir, "case.json"))
		if err != nil {
			t.Fatalf("%s: read case.json: %v", caseName, err)
		}
		var tc conformanceCase
		if err := decodeStrictJSON(caseBytes, &tc); err != nil {
			t.Fatalf("%s: parse case.json: %v", caseName, err)
		}
		expectBytes, err := os.ReadFile(filepath.Join(caseDir, "expect.json"))
		if err != nil {
			t.Fatalf("%s: read expect.json: %v", caseName, err)
		}
		var want conformanceExpect
		if err := decodeStrictJSON(expectBytes, &want); err != nil {
			t.Fatalf("%s: parse expect.json: %v", caseName, err)
		}

		// Validate schema and expect.json for EVERY case before mode routing.
		validateConformanceCase(t, caseName, tc, want)

		var tsQueries []tsfacts.Query
		hasTS := false
		for _, s := range tc.Check.Sides {
			if s.Query != nil && isTSQuery(s.Query.Kind) {
				hasTS = true
				tsQueries = append(tsQueries, toTSQuery(s.Query))
			}
		}

		if mode == modeGoAlone && hasTS {
			excludedCount++
			continue
		}
		if mode == modeGoWithTS && !hasTS {
			excludedCount++
			continue
		}
		ranCount++

		tcCopy := tc
		wantCopy := want
		tsQueriesCopy := tsQueries
		hasTSCopy := hasTS

		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			workRepo := filepath.Join(caseDir, "repo")
			if hasTSCopy {
				tmp := t.TempDir()
				copyDir(t, workRepo, tmp)
				if err := os.Symlink(tsNodeModules, filepath.Join(tmp, "node_modules")); err != nil {
					t.Fatalf("symlink node_modules: %v", err)
				}
				workRepo = tmp
			}

			layout := snib.Layout{ModuleSubdir: tcCopy.GoModule}
			corpus := snib.Load(workRepo, layout)
			defer corpus.Close()

			tsProj := tsfacts.Project{
				Dir:      tcCopy.TSProjectDir,
				Tsconfig: tcCopy.Tsconfig,
				Queries:  tsQueriesCopy,
			}

			anchors := make([]snib.Anchor, 0, len(tcCopy.Anchors))
			for _, a := range tcCopy.Anchors {
				anchors = append(anchors, snib.File(a))
			}
			exempts := make([]snib.Exemption, 0, len(tcCopy.Exempt))
			for _, ex := range tcCopy.Exempt {
				exempts = append(exempts, snib.Exemption{
					Call:    ex.Call,
					Finding: ex.Finding,
					Key:     ex.Key,
					Reason:  ex.Reason,
				})
			}

			rule := snib.Invariant{
				Name:    tcCopy.Name,
				Claim:   tcCopy.Claim,
				Anchors: anchors,
				Exempt:  exempts,
				Check: func(r *snib.Run) {
					sides := make([]snib.Side, 0, len(tcCopy.Check.Sides))
					for _, s := range tcCopy.Check.Sides {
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
					switch tcCopy.Check.Kind {
					case "exact_coverage":
						r.ExactCoverage(tcCopy.Check.Call, sides[0], sides[1])
					case "equivalent_sets":
						r.EquivalentSets(tcCopy.Check.Call, sides[0], sides[1])
					case "subset":
						r.Subset(tcCopy.Check.Call, sides[0], sides[1])
					case "unique":
						r.Unique(tcCopy.Check.Call, sides[0])
					}
				},
			}

			res := snib.Evaluate(corpus, rule)
			wantFailed := len(wantCopy.Findings) > 0
			if res.Failed() != wantFailed {
				t.Fatalf("case %s: res.Failed() = %v, want %v\nraw result:\n%s",
					caseName, res.Failed(), wantFailed, res)
			}

			got := normalizeGoResult(res)
			wantFindings := normalizeWant(wantCopy.Findings)
			if !reflect.DeepEqual(got, wantFindings) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				wantJSON, _ := json.MarshalIndent(wantFindings, "", "  ")
				t.Fatalf("conformance mismatch for %s:\ngot:\n%s\nwant:\n%s\nraw result:\n%s",
					caseName, gotJSON, wantJSON, res)
			}
			if wantCopy.ConsumedExemptions != nil {
				gotConsumed := make([]conformanceID, 0, len(res.ConsumedExemptions))
				for _, id := range res.ConsumedExemptions {
					gotConsumed = append(gotConsumed, conformanceID{
						Call:    id.Call,
						Finding: id.Finding,
						Key:     id.Key,
					})
				}
				if !reflect.DeepEqual(gotConsumed, wantCopy.ConsumedExemptions) {
					t.Fatalf("consumed_exemptions mismatch for %s:\ngot:  %+v\nwant: %+v",
						caseName, gotConsumed, wantCopy.ConsumedExemptions)
				}
			}
		})
	}

	if ranCount == 0 {
		t.Fatalf("no conformance cases ran for mode %d", mode)
	}
	modeLabel := "Mode 1 (Go alone)"
	if mode == modeGoWithTS {
		modeLabel = "Mode 3 (Go with TS facts)"
	}
	t.Logf("%s: ran %d cases, excluded %d non-applicable cases (total %d)",
		modeLabel, ranCount, excludedCount, ranCount+excludedCount)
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
	}
	return nil
}

func normalizeWant(in []conformanceFinding) []conformanceFinding {
	out := make([]conformanceFinding, len(in))
	copy(out, in)
	for i := range out {
		if len(out[i].Evidence) == 0 {
			out[i].Evidence = nil
		}
	}
	return out
}

// normalizeGoResult converts Go's typed Result slices into the shared finding
// sequence without re-sorting within any Result slice, preserving the library's
// own ordering while merging across distinct outcome slices.
func normalizeGoResult(res snib.Result) []conformanceFinding {
	var streams [][]conformanceFinding

	if len(res.Violations) > 0 {
		s := make([]conformanceFinding, 0, len(res.Violations))
		for _, f := range res.Violations {
			var ev []conformanceSite
			for _, site := range f.Evidence {
				ev = append(ev, conformanceSite{File: site.File, Line: site.Line, Column: site.Column})
			}
			s = append(s, conformanceFinding{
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
		streams = append(streams, s)
	}
	if len(res.Unresolved) > 0 {
		s := make([]conformanceFinding, 0, len(res.Unresolved))
		for _, f := range res.Unresolved {
			s = append(s, conformanceFinding{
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
		streams = append(streams, s)
	}
	if len(res.MissingAnchors) > 0 {
		s := make([]conformanceFinding, 0, len(res.MissingAnchors))
		for _, f := range res.MissingAnchors {
			s = append(s, conformanceFinding{
				Kind:   "missing_anchor",
				Rule:   res.Rule,
				File:   f.File,
				Line:   f.Line,
				Column: f.Column,
			})
		}
		streams = append(streams, s)
	}
	if len(res.StaleExemptions) > 0 {
		s := make([]conformanceFinding, 0, len(res.StaleExemptions))
		for _, id := range res.StaleExemptions {
			s = append(s, conformanceFinding{
				Kind:    "stale_exemption",
				Rule:    res.Rule,
				Call:    id.Call,
				Finding: id.Finding,
				Key:     id.Key,
			})
		}
		streams = append(streams, s)
	}
	if len(res.TargetFailures) > 0 {
		s := make([]conformanceFinding, 0, len(res.TargetFailures))
		for _, tf := range res.TargetFailures {
			s = append(s, conformanceFinding{
				Kind: "invalid_target",
				Rule: res.Rule,
				Key:  tf.Target.String(),
			})
		}
		streams = append(streams, s)
	}
	if res.Err != nil {
		var se *snib.SiteError
		if errors.As(res.Err, &se) {
			streams = append(streams, []conformanceFinding{{
				Kind:   "error",
				Rule:   res.Rule,
				Call:   se.Call,
				File:   se.File,
				Line:   se.Line,
				Column: se.Column,
			}})
		} else {
			streams = append(streams, []conformanceFinding{{
				Kind: "error",
				Rule: res.Rule,
			}})
		}
	}

	if len(streams) == 0 {
		return []conformanceFinding{}
	}
	if len(streams) == 1 {
		return streams[0]
	}

	idx := make([]int, len(streams))
	total := 0
	for _, s := range streams {
		total += len(s)
	}
	out := make([]conformanceFinding, 0, total)
	for len(out) < total {
		best := -1
		for i, s := range streams {
			if idx[i] >= len(s) {
				continue
			}
			if best == -1 || findingLess(s[idx[i]], streams[best][idx[best]]) {
				best = i
			}
		}
		out = append(out, streams[best][idx[best]])
		idx[best]++
	}
	return out
}

func findingLess(a, b conformanceFinding) bool {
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
}
