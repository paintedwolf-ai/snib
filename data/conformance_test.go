package data_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/data"
)

type conformanceCase struct {
	Name    string                 `json:"name"`
	Claim   string                 `json:"claim"`
	Anchors []string               `json:"anchors"`
	Exempt  []conformanceExemption `json:"exempt"`
	Check   conformanceCheck       `json:"check"`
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
	Kind     string   `json:"kind"`
	File     string   `json:"file"`
	Path     string   `json:"path"`
	Segments []string `json:"segments"`
}

type conformanceItem struct {
	Key    string `json:"key"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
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

func validateConformanceCase(t *testing.T, tc conformanceCase, want conformanceExpect) {
	t.Helper()
	if want.Findings == nil {
		t.Fatalf("expect.json missing required 'findings' array")
	}
	var wantSides int
	switch tc.Check.Kind {
	case "exact_coverage", "equivalent_sets", "subset":
		wantSides = 2
	case "unique":
		wantSides = 1
	default:
		t.Fatalf("case.json has unknown check kind %q", tc.Check.Kind)
	}
	if len(tc.Check.Sides) != wantSides {
		t.Fatalf("case.json check %q requires %d side(s), got %d", tc.Check.Kind, wantSides, len(tc.Check.Sides))
	}
	for i, s := range tc.Check.Sides {
		if s.Query != nil && len(s.Items) > 0 {
			t.Fatalf("case.json side[%d] sets both query and items", i)
		}
		if s.Query == nil && s.Items == nil {
			t.Fatalf("case.json side[%d] must set either query or items", i)
		}
		if s.Query != nil {
			switch s.Query.Kind {
			case "data_values", "data_keys":
			default:
				t.Fatalf("case.json side[%d] has unknown query kind %q", i, s.Query.Kind)
			}
		}
	}
}

func TestConformance(t *testing.T) {
	t.Parallel()

	confRoot := filepath.Join("..", "conformance")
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
			for _, s := range tc.Check.Sides {
				if s.Query != nil && s.Query.Kind != "data_values" && s.Query.Kind != "data_keys" {
					return
				}
			}

			expectBytes, err := os.ReadFile(filepath.Join(caseDir, "expect.json"))
			if err != nil {
				t.Fatalf("read expect.json: %v", err)
			}
			var want conformanceExpect
			if err := json.Unmarshal(expectBytes, &want); err != nil {
				t.Fatalf("parse expect.json: %v", err)
			}

			validateConformanceCase(t, tc, want)

			corpus := snib.Load(filepath.Join(caseDir, "repo"), snib.Layout{})
			defer corpus.Close()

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
							items = runConformanceQuery(r, s.Query)
						} else {
							items = make([]snib.Item, 0, len(s.Items))
							for _, it := range s.Items {
								items = append(items, snib.InputItem(snib.InputSite{
									File:   it.File,
									Line:   it.Line,
									Column: it.Column,
									Key:    it.Key,
								}))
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
					}
				},
			}

			res := snib.Evaluate(corpus, rule)
			wantFailed := len(want.Findings) > 0
			if res.Failed() != wantFailed {
				t.Fatalf("case %s: res.Failed() = %v, want %v\nraw result:\n%s",
					caseName, res.Failed(), wantFailed, res)
			}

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

func runConformanceQuery(r *snib.Run, q *conformanceQuery) []snib.Item {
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

	// Merge distinct typed slices in canonical order without reordering elements
	// within any single slice.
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
