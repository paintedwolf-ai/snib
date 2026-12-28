package data_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/data"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func TestGoConstantsAgainstYAMLCatalogWithDirectionalExemptions(t *testing.T) {
	t.Parallel()

	rule := snib.Invariant{
		Name:    "events-match-catalog",
		Claim:   "Every Go Event constant has a matching YAML catalog row and vice versa.",
		Anchors: []snib.Anchor{snib.Package("internal/events"), snib.File("catalog.yaml")},
		Exempt: []snib.Exemption{
			{
				Call:    "catalog",
				Finding: "only_in_declared",
				Key:     "internal_tick",
				Reason:  "Internal event is emitted in Go only and intentionally omitted from the public catalog.",
			},
			{
				Call:    "catalog",
				Finding: "only_in_registered",
				Key:     "legacy_webhook",
				Reason:  "Deprecated catalog entry retained during client migration.",
			},
		},
		Check: func(r *snib.Run) {
			r.ExactCoverage("catalog",
				snib.Side{Name: "go_events", Items: r.StringConstants("internal/events", "Event", snib.Value)},
				snib.Side{Name: "yaml_catalog", Items: data.Values(r, "catalog.yaml", "events[*].id")},
			)
		},
	}

	t.Run("both directional exemptions consumed passes", func(t *testing.T) {
		t.Parallel()
		corpus := snibtest.Fixture(t, snib.Layout{}, "", map[string]string{
			"internal/events/events.go": `package events

type Event string

const (
	EventCreated      Event = "created"
	EventInternalTick Event = "internal_tick"
)
`,
			"catalog.yaml": `events:
  - id: created
  - id: legacy_webhook
`,
		})
		defer corpus.Close()

		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(res.ConsumedExemptions) != 2 {
			t.Fatalf("got %d consumed exemptions, want 2: %+v", len(res.ConsumedExemptions), res.ConsumedExemptions)
		}
	})

	t.Run("catalog row for only_in_declared exempted key with constant removed still fails", func(t *testing.T) {
		t.Parallel()
		// EventInternalTick constant is removed, and someone adds "internal_tick" to catalog.yaml.
		// The exemption is for only_in_declared, so only_in_registered MUST still fail
		// and the only_in_declared exemption goes stale.
		corpus := snibtest.Fixture(t, snib.Layout{}, "", map[string]string{
			"internal/events/events.go": `package events

type Event string

const (
	EventCreated Event = "created"
)
`,
			"catalog.yaml": `events:
  - id: created
  - id: internal_tick
  - id: legacy_webhook
`,
		})
		defer corpus.Close()

		res := snib.Evaluate(corpus, rule)
		if !res.Failed() {
			t.Fatal("expected failure when catalog has row for only_in_declared exempted key after constant removed")
		}
		snibtest.ExpectSites(t, res.Violations, []snib.Finding{
			{
				Call:   "catalog",
				Name:   "only_in_registered",
				File:   "catalog.yaml",
				Line:   3,
				Column: 9,
				Key:    "internal_tick",
			},
		})
		if len(res.StaleExemptions) != 1 || res.StaleExemptions[0] != (snib.ID{Call: "catalog", Finding: "only_in_declared", Key: "internal_tick"}) {
			t.Fatalf("StaleExemptions = %+v, want [catalog/only_in_declared:internal_tick]", res.StaleExemptions)
		}
	})
}

func TestCorpusSnapshotCachingAndFileStates(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "tabs.yaml")
	jsonPath := filepath.Join(dir, "menu.json")
	if err := os.WriteFile(yamlPath, []byte("tabs:\n  - home\n  - editor\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonPath, []byte(`{"ids": ["home", "editor"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rule := snib.Invariant{
		Name:    "cached-tabs",
		Claim:   "Repeated reads on one corpus observe the same snapshot.",
		Anchors: []snib.Anchor{snib.File("tabs.yaml"), snib.File("menu.json")},
		Check: func(r *snib.Run) {
			r.ExactCoverage("menu",
				snib.Side{Name: "tabs", Items: data.Values(r, "tabs.yaml", "tabs[*]")},
				snib.Side{Name: "menu", Items: data.Values(r, "menu.json", "ids[*]")},
			)
		},
	}

	corpus := snib.Load(dir, snib.Layout{})
	defer corpus.Close()

	// First evaluation populates the corpus cache.
	snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)

	// Mutate tabs.yaml on disk after first read.
	if err := os.WriteFile(yamlPath, []byte("tabs:\n  - home\n  - changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Same corpus MUST reuse the cached snapshot and still pass.
	snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)

	// A fresh corpus MUST observe the updated file on disk and report a violation.
	fresh := snib.Load(dir, snib.Layout{})
	defer fresh.Close()
	snibtest.Expect(t, snib.Evaluate(fresh, rule), snibtest.Violates, 2)

	// Distinct missing vs empty file states, both cached.
	emptyPath := filepath.Join(dir, "empty.yaml")
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	missingRule := snib.Invariant{
		Name:    "missing-file",
		Claim:   "Missing data file reports missing_anchor.",
		Anchors: []snib.Anchor{snib.File("menu.json")},
		Check: func(r *snib.Run) {
			r.ExactCoverage("menu",
				snib.Side{Name: "missing", Items: data.Values(r, "absent.yaml", "tabs[*]")},
				snib.Side{Name: "menu", Items: data.Values(r, "menu.json", "ids[*]")},
			)
		},
	}
	emptyRule := snib.Invariant{
		Name:    "empty-file",
		Claim:   "Empty data file reports error, not missing_anchor.",
		Anchors: []snib.Anchor{snib.File("menu.json")},
		Check: func(r *snib.Run) {
			r.ExactCoverage("menu",
				snib.Side{Name: "empty", Items: data.Values(r, "empty.yaml", "tabs[*]")},
				snib.Side{Name: "menu", Items: data.Values(r, "menu.json", "ids[*]")},
			)
		},
	}
	snibtest.Expect(t, snib.Evaluate(fresh, missingRule), snibtest.MissesAnchor, 0)
	snibtest.Expect(t, snib.Evaluate(fresh, emptyRule), snibtest.Fails, 0)
}

func TestUnifiedSnapshotCacheAcrossAnchorsTextAndData(t *testing.T) {
	t.Parallel()

	t.Run("anchor or Corpus.Text first then disk updated then data.Values still sees A", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		yamlPath := filepath.Join(dir, "tabs.yaml")
		jsonPath := filepath.Join(dir, "menu.json")
		if err := os.WriteFile(yamlPath, []byte("tabs:\n  - home\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(jsonPath, []byte(`{"ids": ["home"]}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		// Read via Corpus.Text (same cache as snib.File anchor) first.
		if got := corpus.Text("tabs.yaml"); got != "tabs:\n  - home\n" {
			t.Fatalf("Text = %q", got)
		}
		// Mutate on disk to B.
		if err := os.WriteFile(yamlPath, []byte("tabs:\n  - mutated\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		rule := snib.Invariant{
			Name:    "text-then-data",
			Claim:   "data.Values reuses the snapshot populated by Corpus.Text/anchor.",
			Anchors: []snib.Anchor{snib.File("tabs.yaml"), snib.File("menu.json")},
			Check: func(r *snib.Run) {
				r.ExactCoverage("menu",
					snib.Side{Name: "tabs", Items: data.Values(r, "tabs.yaml", "tabs[*]")},
					snib.Side{Name: "menu", Items: data.Values(r, "menu.json", "ids[*]")},
				)
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)

		// Fresh corpus observes B.
		fresh := snib.Load(dir, snib.Layout{})
		defer fresh.Close()
		snibtest.Expect(t, snib.Evaluate(fresh, rule), snibtest.Violates, 2)
	})

	t.Run("data.Values first then disk deleted then anchor and Corpus.Text still see A", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		yamlPath := filepath.Join(dir, "tabs.yaml")
		jsonPath := filepath.Join(dir, "menu.json")
		if err := os.WriteFile(yamlPath, []byte("tabs:\n  - home\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(jsonPath, []byte(`{"ids": ["home"]}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		noAnchorRule := snib.Invariant{
			Name:    "data-first",
			Claim:   "data.Values populates the shared corpus file snapshot.",
			Anchors: []snib.Anchor{snib.File("menu.json")},
			Check: func(r *snib.Run) {
				r.ExactCoverage("menu",
					snib.Side{Name: "tabs", Items: data.Values(r, "tabs.yaml", "tabs[*]")},
					snib.Side{Name: "menu", Items: data.Values(r, "menu.json", "ids[*]")},
				)
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, noAnchorRule), snibtest.Passes, 0)

		// Remove tabs.yaml from disk.
		if err := os.Remove(yamlPath); err != nil {
			t.Fatal(err)
		}

		// Anchor and Corpus.Text on the same corpus still see snapshot A.
		if got := corpus.Text("tabs.yaml"); got != "tabs:\n  - home\n" {
			t.Fatalf("Text after delete = %q", got)
		}
		anchoredRule := snib.Invariant{
			Name:    "anchor-after-delete",
			Claim:   "Anchor reuses the snapshot populated by data.Values.",
			Anchors: []snib.Anchor{snib.File("tabs.yaml"), snib.File("menu.json")},
			Check: func(r *snib.Run) {
				r.ExactCoverage("menu",
					snib.Side{Name: "tabs", Items: data.Values(r, "tabs.yaml", "tabs[*]")},
					snib.Side{Name: "menu", Items: data.Values(r, "menu.json", "ids[*]")},
				)
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, anchoredRule), snibtest.Passes, 0)

		// Fresh corpus fails with missing_anchor.
		fresh := snib.Load(dir, snib.Layout{})
		defer fresh.Close()
		snibtest.Expect(t, snib.Evaluate(fresh, anchoredRule), snibtest.MissesAnchor, 0)
	})
}
