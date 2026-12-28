package tsfacts_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/tsfacts"
)

func setupSimpleTSRepo(t *testing.T, withNodeModules bool) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"tsconfig.json": `{
  "compilerOptions": {
    "target": "ES2022",
    "module": "NodeNext",
    "moduleResolution": "NodeNext",
    "strict": true,
    "noEmit": true
  },
  "include": ["*.ts"]
}
`,
		"vocab.ts": `export type Tab = "general" | "editor";
export const MENU = [{ id: "general" }, { id: "editor" }] as const;
export const NAMES = ["alpha", "beta"] as const;
export const MAP = { one: 1, two: 2 } as const;
export let BAD = ["mutable"];
`,
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	if withNodeModules {
		tsNodeModules := filepath.Join(repoRoot(t), "ts", "node_modules")
		if err := os.Symlink(tsNodeModules, filepath.Join(dir, "node_modules")); err != nil {
			t.Fatalf("symlink node_modules: %v", err)
		}
	}
	return dir
}

// TestTSFactsWithoutNode verifies fail-closed behavior that requires no Node
// binary in PATH (missing node, cached failure, and pre-launch UTF-8/query checks).
func TestTSFactsWithoutNode(t *testing.T) {
	t.Run("node absent from PATH fails closed and caches failure", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, false)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		var spawns atomic.Int64
		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			NodeBinary: "node",
			Env:        []string{"PATH=" + t.TempDir()},
			OnSpawn:    func() { spawns.Add(1) },
		})
		defer restore()

		proj := tsfacts.Project{
			Queries: []tsfacts.Query{
				tsfacts.StringUnionQuery("vocab.ts", "Tab"),
				tsfacts.StringArrayQuery("vocab.ts", "NAMES"),
			},
		}
		for i, q := range []func(*snib.Run){
			func(r *snib.Run) { _ = tsfacts.StringUnion(r, proj, "vocab.ts", "Tab") },
			func(r *snib.Run) { _ = tsfacts.StringArray(r, proj, "vocab.ts", "NAMES") },
		} {
			res := snib.Evaluate(corpus, snib.Invariant{
				Name:    "missing-node",
				Claim:   "Missing node fails closed.",
				Anchors: []snib.Anchor{snib.File("vocab.ts")},
				Check:   q,
			})
			if res.Err == nil {
				t.Fatalf("rule %d: expected error when node is missing, got nil", i)
			}
			if !strings.Contains(res.Err.Error(), "Node.js") {
				t.Fatalf("rule %d: error %q should name Node.js to install", i, res.Err.Error())
			}
		}
		if spawns.Load() != 1 {
			t.Fatalf("expected failure to be cached after 1 attempt, got %d spawns", spawns.Load())
		}
	})

	t.Run("invalid UTF-8 in query or project fields rejected before launch", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, false)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		var spawns atomic.Int64
		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			OnSpawn: func() { spawns.Add(1) },
		})
		defer restore()

		cases := []struct {
			name  string
			check func(*snib.Run)
		}{
			{"invalid Dir", func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{Dir: "bad\xff"}, "vocab.ts", "Tab") }},
			{"invalid Tsconfig", func(r *snib.Run) {
				_ = tsfacts.StringUnion(r, tsfacts.Project{Tsconfig: "bad\xff.json"}, "vocab.ts", "Tab")
			}},
			{"invalid File", func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{}, "bad\xff.ts", "Tab") }},
			{"invalid Symbol", func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{}, "vocab.ts", "Tab\xff") }},
			{"invalid Field", func(r *snib.Run) { _ = tsfacts.ArrayKeys(r, tsfacts.Project{}, "vocab.ts", "MENU", "\xff") }},
		}
		for _, tc := range cases {
			res := snib.Evaluate(corpus, snib.Invariant{
				Name:    tc.name,
				Claim:   "Invalid UTF-8 in query/project fails before launching node.",
				Anchors: []snib.Anchor{snib.File("vocab.ts")},
				Check:   tc.check,
			})
			if res.Err == nil {
				t.Fatalf("%s: expected error for invalid UTF-8", tc.name)
			}
		}
		if spawns.Load() != 0 {
			t.Fatalf("expected 0 spawns on pre-launch UTF-8 validation errors, got %d", spawns.Load())
		}
	})
}
