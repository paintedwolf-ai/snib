package data_test

import (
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
