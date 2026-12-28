//go:build crosslang

package tsfacts_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
	"github.com/paintedwolf-ai/snib/tsfacts"
)

const acceptanceTsconfig = `{
  "compilerOptions": {
    "target": "ES2022",
    "module": "NodeNext",
    "moduleResolution": "NodeNext",
    "strict": true,
    "noEmit": true
  },
  "include": ["src/**/*.ts"]
}
`

const acceptanceGoMod = `module example.org/waitapp

go 1.23.0
`

const acceptanceGoComplete = `package wait

type Trigger string

const (
	TriggerMessage Trigger = "message"
	TriggerTimer   Trigger = "timer"
	TriggerDone    Trigger = "done"
)
`

const acceptanceGoNoTimer = `package wait

type Trigger string

const (
	TriggerMessage Trigger = "message"
	TriggerDone    Trigger = "done"
)
`

const acceptanceTSComplete = `export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "timer", label: "Timer" },
  { id: "done", label: "Finished" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
`

const acceptanceTSMissingTimer = `export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "done", label: "Finished" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
`

const acceptanceTSExtraGhost = `export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "timer", label: "Timer" },
  { id: "done", label: "Finished" },
  { id: "ghost", label: "Ghost" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
`

const acceptanceTSRepeatedTimer = `export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "timer", label: "Timer" },
  { id: "done", label: "Finished" },
  { id: "timer", label: "Timer duplicate" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
`

func writeAcceptanceRepo(t *testing.T, goSrc, tsSrc string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"server/go.mod":                   acceptanceGoMod,
		"server/internal/wait/trigger.go": goSrc,
		"web/tsconfig.json":               acceptanceTsconfig,
		"web/src/wait/triggers.ts":        tsSrc,
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	tsNodeModules := filepath.Join(repoRoot(t), "ts", "node_modules")
	if err := os.Symlink(tsNodeModules, filepath.Join(dir, "web", "node_modules")); err != nil {
		t.Fatalf("symlink node_modules: %v", err)
	}
	return dir
}

func acceptanceProject() tsfacts.Project {
	return tsfacts.Project{
		Dir:      "web",
		Tsconfig: "tsconfig.json",
		Queries: []tsfacts.Query{
			tsfacts.StringUnionQuery("web/src/wait/triggers.ts", "WaitTrigger"),
			tsfacts.ArrayKeysQuery("web/src/wait/triggers.ts", "TRIGGERS", "id"),
		},
	}
}

func acceptanceUnionRule(proj tsfacts.Project) snib.Invariant {
	return snib.Invariant{
		Name:    "wait-triggers-union",
		Claim:   "The derived WaitTrigger union matches the Go Trigger constants.",
		Anchors: []snib.Anchor{snib.File("server/internal/wait/trigger.go"), snib.File("web/src/wait/triggers.ts")},
		Check: func(r *snib.Run) {
			r.EquivalentSets("union",
				snib.Side{Name: "triggers", Items: r.StringConstants("internal/wait", "Trigger", snib.Value)},
				snib.Side{Name: "web_union", Items: tsfacts.StringUnion(r, proj, "web/src/wait/triggers.ts", "WaitTrigger")})
		},
	}
}

func acceptanceRegistryRule(proj tsfacts.Project, exempt []snib.Exemption) snib.Invariant {
	return snib.Invariant{
		Name:    "wait-triggers-presented",
		Claim:   "Each wait trigger has exactly one presentation entry in the web client, and the client lists no other.",
		Anchors: []snib.Anchor{snib.File("server/internal/wait/trigger.go"), snib.File("web/src/wait/triggers.ts")},
		Exempt:  exempt,
		Check: func(r *snib.Run) {
			r.ExactCoverage("presentation",
				snib.Side{Name: "triggers", Items: r.StringConstants("internal/wait", "Trigger", snib.Value)},
				snib.Side{Name: "presented", Items: tsfacts.ArrayKeys(r, proj, "web/src/wait/triggers.ts", "TRIGGERS", "id")})
		},
	}
}

func TestAcceptanceGoSide(t *testing.T) {
	t.Parallel()
	proj := acceptanceProject()

	t.Run("complete passes both claims", func(t *testing.T) {
		t.Parallel()
		dir := writeAcceptanceRepo(t, acceptanceGoComplete, acceptanceTSComplete)
		corpus := snib.Load(dir, snib.Layout{ModuleSubdir: "server"})
		defer corpus.Close()

		snibtest.Expect(t, snib.Evaluate(corpus, acceptanceUnionRule(proj)), snibtest.Passes, 0)
		snibtest.Expect(t, snib.Evaluate(corpus, acceptanceRegistryRule(proj, nil)), snibtest.Passes, 0)
	})

	t.Run("remove array element", func(t *testing.T) {
		t.Parallel()
		dir := writeAcceptanceRepo(t, acceptanceGoComplete, acceptanceTSMissingTimer)
		corpus := snib.Load(dir, snib.Layout{ModuleSubdir: "server"})
		defer corpus.Close()

		unionRes := snib.Evaluate(corpus, acceptanceUnionRule(proj))
		snibtest.Expect(t, unionRes, snibtest.Violates, 1)
		snibtest.ExpectSite(t, unionRes.Violations, "server/internal/wait/trigger.go", 7, 2, snib.ID{
			Call: "union", Finding: "only_in_left", Key: "timer",
		})

		regRes := snib.Evaluate(corpus, acceptanceRegistryRule(proj, nil))
		snibtest.Expect(t, regRes, snibtest.Violates, 1)
		snibtest.ExpectSite(t, regRes.Violations, "server/internal/wait/trigger.go", 7, 2, snib.ID{
			Call: "presentation", Finding: "only_in_declared", Key: "timer",
		})
	})

	t.Run("add array element", func(t *testing.T) {
		t.Parallel()
		dir := writeAcceptanceRepo(t, acceptanceGoComplete, acceptanceTSExtraGhost)
		corpus := snib.Load(dir, snib.Layout{ModuleSubdir: "server"})
		defer corpus.Close()

		unionRes := snib.Evaluate(corpus, acceptanceUnionRule(proj))
		snibtest.Expect(t, unionRes, snibtest.Violates, 1)
		snibtest.ExpectSite(t, unionRes.Violations, "web/src/wait/triggers.ts", 8, 13, snib.ID{
			Call: "union", Finding: "only_in_right", Key: "ghost",
		})

		regRes := snib.Evaluate(corpus, acceptanceRegistryRule(proj, nil))
		snibtest.Expect(t, regRes, snibtest.Violates, 1)
		snibtest.ExpectSite(t, regRes.Violations, "web/src/wait/triggers.ts", 5, 9, snib.ID{
			Call: "presentation", Finding: "only_in_registered", Key: "ghost",
		})
	})

	t.Run("repeated registry row passes derived union and fails ExactCoverage with duplicate_in_registered", func(t *testing.T) {
		t.Parallel()
		dir := writeAcceptanceRepo(t, acceptanceGoComplete, acceptanceTSRepeatedTimer)
		corpus := snib.Load(dir, snib.Layout{ModuleSubdir: "server"})
		defer corpus.Close()

		// Derived typeof union merges duplicates so EquivalentSets passes.
		snibtest.Expect(t, snib.Evaluate(corpus, acceptanceUnionRule(proj)), snibtest.Passes, 0)

		// Registry ArrayKeys preserves multiplicity so ExactCoverage reports duplicate_in_registered
		// at the second occurrence with the first occurrence as supporting evidence.
		regRes := snib.Evaluate(corpus, acceptanceRegistryRule(proj, nil))
		snibtest.Expect(t, regRes, snibtest.Violates, 1)
		snibtest.ExpectSite(t, regRes.Violations, "web/src/wait/triggers.ts", 5, 9, snib.ID{
			Call: "presentation", Finding: "duplicate_in_registered", Key: "timer",
		})
		if len(regRes.Violations[0].Evidence) != 1 ||
			regRes.Violations[0].Evidence[0] != (snib.InputSite{File: "web/src/wait/triggers.ts", Line: 3, Column: 9, Key: "timer"}) {
			t.Fatalf("expected supporting evidence at web/src/wait/triggers.ts:3:9, got %+v", regRes.Violations[0].Evidence)
		}
	})

	t.Run("directional exemption does not mask reverse discrepancy", func(t *testing.T) {
		t.Parallel()
		exempt := []snib.Exemption{{
			Call:    "presentation",
			Finding: "only_in_declared",
			Key:     "timer",
			Reason:  "Timer is host-only.",
		}}

		// Forward direction (missing from TS) passes with exemption.
		dirForward := writeAcceptanceRepo(t, acceptanceGoComplete, acceptanceTSMissingTimer)
		corpusForward := snib.Load(dirForward, snib.Layout{ModuleSubdir: "server"})
		defer corpusForward.Close()
		resForward := snib.Evaluate(corpusForward, acceptanceRegistryRule(proj, exempt))
		snibtest.Expect(t, resForward, snibtest.Passes, 0)

		// Reverse direction (removed from Go, still in TS) MUST still fail with
		// only_in_registered AND stale_exemption.
		dirReverse := writeAcceptanceRepo(t, acceptanceGoNoTimer, acceptanceTSComplete)
		corpusReverse := snib.Load(dirReverse, snib.Layout{ModuleSubdir: "server"})
		defer corpusReverse.Close()
		resReverse := snib.Evaluate(corpusReverse, acceptanceRegistryRule(proj, exempt))
		if !resReverse.Failed() {
			t.Fatal("expected reverse discrepancy to fail despite only_in_declared exemption")
		}
		snibtest.ExpectSite(t, resReverse.Violations, "web/src/wait/triggers.ts", 3, 9, snib.ID{
			Call: "presentation", Finding: "only_in_registered", Key: "timer",
		})
		if len(resReverse.StaleExemptions) != 1 || resReverse.StaleExemptions[0] != (snib.ID{
			Call: "presentation", Finding: "only_in_declared", Key: "timer",
		}) {
			t.Fatalf("expected stale exemption for only_in_declared:timer, got %+v", resReverse.StaleExemptions)
		}
	})
}
