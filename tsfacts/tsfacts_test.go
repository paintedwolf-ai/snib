package tsfacts_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
    "noEmit": true,
    "noLib": true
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

// Note: tests that install SetRunnerOverrideForTest run sequentially (no t.Parallel)
// because the override hook is process-wide.
func TestTSFactsFailureCases(t *testing.T) {
	t.Run("node absent from PATH", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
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

	t.Run("missing typescript in node_modules", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, false)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		proj := tsfacts.Project{
			Queries: []tsfacts.Query{tsfacts.StringUnionQuery("vocab.ts", "Tab")},
		}
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "missing-ts",
			Claim:   "Missing typescript fails closed.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, proj, "vocab.ts", "Tab") },
		})
		if res.Err == nil {
			t.Fatal("expected error when typescript is missing")
		}
		if !strings.Contains(strings.ToLower(res.Err.Error()), "typescript") {
			t.Fatalf("error %q should name typescript to install", res.Err.Error())
		}
	})

	t.Run("wrong typescript major version", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, false)
		fakeTSDir := filepath.Join(dir, "node_modules", "typescript")
		if err := os.MkdirAll(fakeTSDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fakeTSDir, "package.json"), []byte(`{"name":"typescript","version":"5.8.0","main":"index.js"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fakeTSDir, "index.js"), []byte(`module.exports = { version: "5.8.0" };`), 0o644); err != nil {
			t.Fatal(err)
		}

		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "wrong-ts-version",
			Claim:   "Wrong typescript version fails closed.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{}, "vocab.ts", "Tab") },
		})
		if res.Err == nil || !strings.Contains(res.Err.Error(), "typescript 6.0") {
			t.Fatalf("expected error naming typescript 6.0, got %v", res.Err)
		}
	})

	t.Run("release version mismatch", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			ScriptBytes: []byte(`process.stdout.write(JSON.stringify({release:"0.3.0",results:[]})+"\n");`),
		})
		defer restore()

		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "release-mismatch",
			Claim:   "Release mismatch fails closed.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{}, "vocab.ts", "Tab") },
		})
		if res.Err == nil || !strings.Contains(res.Err.Error(), "release mismatch") {
			t.Fatalf("expected release mismatch error, got %v", res.Err)
		}
	})

	t.Run("nonzero exit", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			ScriptBytes: []byte(`process.stderr.write("boom\n"); process.exit(2);`),
		})
		defer restore()

		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "nonzero-exit",
			Claim:   "Nonzero exit fails closed.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{}, "vocab.ts", "Tab") },
		})
		if res.Err == nil || !strings.Contains(res.Err.Error(), "boom") {
			t.Fatalf("expected nonzero exit error containing stderr, got %v", res.Err)
		}
	})

	t.Run("garbage output", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			ScriptBytes: []byte(`process.stdout.write("not json at all\n");`),
		})
		defer restore()

		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "garbage-output",
			Claim:   "Garbage output fails closed.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{}, "vocab.ts", "Tab") },
		})
		if res.Err == nil || !strings.Contains(res.Err.Error(), "invalid JSON") {
			t.Fatalf("expected invalid JSON error, got %v", res.Err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			ScriptBytes: []byte(`setTimeout(() => {}, 60000);`),
			Timeout:     150 * time.Millisecond,
		})
		defer restore()

		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "timeout",
			Claim:   "Exporter timeout fails closed.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{}, "vocab.ts", "Tab") },
		})
		if res.Err == nil || !strings.Contains(res.Err.Error(), "timed out") {
			t.Fatalf("expected timeout error, got %v", res.Err)
		}
	})

	t.Run("malformed sibling poisons entire batch (including empty item object)", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		// q0 is valid, q1 has an incomplete {} item. Both requesters must fail with error.
		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			ScriptBytes: []byte(`process.stdout.write(JSON.stringify({release:"0.4.0",results:[{id:"q0",items:[{key:"a",file:"vocab.ts",line:1,column:1,derived:false}]},{id:"q1",items:[{}]}]})+"\n");`),
		})
		defer restore()

		proj := tsfacts.Project{
			Queries: []tsfacts.Query{
				tsfacts.StringUnionQuery("vocab.ts", "Tab"),
				tsfacts.StringArrayQuery("vocab.ts", "NAMES"),
			},
		}
		res0 := snib.Evaluate(corpus, snib.Invariant{
			Name:    "valid-requester-poisoned",
			Claim:   "Malformed sibling poisons the whole batch.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, proj, "vocab.ts", "Tab") },
		})
		if res0.Err == nil || !strings.Contains(res0.Err.Error(), "incomplete item") {
			t.Fatalf("expected batch-wide incomplete item error for q0, got %v", res0.Err)
		}
	})

	t.Run("unpaired surrogate escape in response is rejected", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			ScriptBytes: []byte(`process.stdout.write('{"release":"0.4.0","results":[{"id":"q0","items":[{"key":"\\uD800","file":"vocab.ts","line":1,"column":1,"derived":false}]}]}\n');`),
		})
		defer restore()

		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "lone-surrogate",
			Claim:   "Unpaired surrogate escape fails closed.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{}, "vocab.ts", "Tab") },
		})
		if res.Err == nil {
			t.Fatal("expected error for unpaired surrogate escape")
		}
	})

	t.Run("cannot fall through to parent directory node_modules outside corpus", func(t *testing.T) {
		outer := t.TempDir()
		tsNodeModules := filepath.Join(repoRoot(t), "ts", "node_modules")
		if err := os.Symlink(tsNodeModules, filepath.Join(outer, "node_modules")); err != nil {
			t.Fatalf("symlink outer node_modules: %v", err)
		}
		inner := filepath.Join(outer, "project")
		if err := os.MkdirAll(inner, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inner, "tsconfig.json"), []byte(`{"compilerOptions":{"noEmit":true,"noLib":true},"include":["*.ts"]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inner, "vocab.ts"), []byte(`export type Tab = "a";`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		corpus := snib.Load(inner, snib.Layout{})
		defer corpus.Close()

		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "no-parent-fallthrough",
			Claim:   "Project without typescript in its own node_modules cannot fall through to parent.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{}, "vocab.ts", "Tab") },
		})
		if res.Err == nil || !strings.Contains(strings.ToLower(res.Err.Error()), "typescript") {
			t.Fatalf("expected error rejecting parent node_modules fallthrough, got %v", res.Err)
		}
	})
}

func TestTSFactsImmutableBatchAndSingleProcess(t *testing.T) {
	t.Run("single process across many concurrent rules and all 4 extractors", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		var spawns atomic.Int64
		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			OnSpawn: func() { spawns.Add(1) },
		})
		defer restore()

		queries := []tsfacts.Query{
			tsfacts.StringUnionQuery("vocab.ts", "Tab"),
			tsfacts.ArrayKeysQuery("vocab.ts", "MENU", "id"),
			tsfacts.StringArrayQuery("vocab.ts", "NAMES"),
			tsfacts.ObjectKeysQuery("vocab.ts", "MAP"),
			tsfacts.StringArrayQuery("vocab.ts", "BAD"),
		}
		proj := tsfacts.Project{Queries: queries}

		var wg sync.WaitGroup
		errs := make(chan string, 20)
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				res := snib.Evaluate(corpus, snib.Invariant{
					Name:    "concurrent-rule",
					Claim:   "All valid queries succeed concurrently from one exporter run.",
					Anchors: []snib.Anchor{snib.File("vocab.ts")},
					Check: func(r *snib.Run) {
						switch idx % 4 {
						case 0:
							r.Unique("u", snib.Side{Name: "tabs", Items: tsfacts.StringUnion(r, proj, "vocab.ts", "Tab")})
						case 1:
							r.Unique("u", snib.Side{Name: "menu", Items: tsfacts.ArrayKeys(r, proj, "vocab.ts", "MENU", "id")})
						case 2:
							r.Unique("u", snib.Side{Name: "names", Items: tsfacts.StringArray(r, proj, "vocab.ts", "NAMES")})
						case 3:
							r.Unique("u", snib.Side{Name: "map", Items: tsfacts.ObjectKeys(r, proj, "vocab.ts", "MAP")})
						}
					},
				})
				if res.Failed() {
					errs <- res.String()
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for msg := range errs {
			t.Fatalf("concurrent rule failed: %s", msg)
		}

		// Per-query finding isolation: BAD is unresolved, only affects its requester.
		badRes := snib.Evaluate(corpus, snib.Invariant{
			Name:    "bad-query",
			Claim:   "Per-query unresolved affects only its requester.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "bad", Items: tsfacts.StringArray(r, proj, "vocab.ts", "BAD")})
			},
		})
		if badRes.Err != nil || len(badRes.Unresolved) != 1 {
			t.Fatalf("expected 1 unresolved finding and nil Err, got err=%v unresolved=%+v", badRes.Err, badRes.Unresolved)
		}

		// Undeclared query, different project, inconsistent batch -> errors without another process!
		undeclaredRes := snib.Evaluate(corpus, snib.Invariant{
			Name:    "undeclared",
			Claim:   "Undeclared query fails without launching another process.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check: func(r *snib.Run) {
				_ = tsfacts.StringUnion(r, proj, "vocab.ts", "NotDeclared")
			},
		})
		if undeclaredRes.Err == nil {
			t.Fatal("expected error for undeclared query")
		}

		diffProjRes := snib.Evaluate(corpus, snib.Invariant{
			Name:    "diff-proj",
			Claim:   "Different project fails without launching another process.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check: func(r *snib.Run) {
				other := tsfacts.Project{Dir: "other", Queries: queries}
				_ = tsfacts.StringUnion(r, other, "vocab.ts", "Tab")
			},
		})
		if diffProjRes.Err == nil {
			t.Fatal("expected error for different project")
		}

		inconsistentRes := snib.Evaluate(corpus, snib.Invariant{
			Name:    "inconsistent",
			Claim:   "Inconsistent batch fails without launching another process.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check: func(r *snib.Run) {
				other := tsfacts.Project{Queries: []tsfacts.Query{tsfacts.StringUnionQuery("vocab.ts", "Tab")}}
				_ = tsfacts.StringUnion(r, other, "vocab.ts", "Tab")
			},
		})
		if inconsistentRes.Err == nil {
			t.Fatal("expected error for inconsistent batch")
		}

		if spawns.Load() != 1 {
			t.Fatalf("expected exactly 1 exporter process across all rules, got %d", spawns.Load())
		}
	})

	t.Run("omitted Queries implies singleton batch", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		var spawns atomic.Int64
		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			OnSpawn: func() { spawns.Add(1) },
		})
		defer restore()

		// First and repeated request succeed with 1 spawn.
		for i := 0; i < 3; i++ {
			res := snib.Evaluate(corpus, snib.Invariant{
				Name:    "singleton",
				Claim:   "Omitted Queries implies singleton batch.",
				Anchors: []snib.Anchor{snib.File("vocab.ts")},
				Check: func(r *snib.Run) {
					r.Unique("u", snib.Side{Name: "tabs", Items: tsfacts.StringUnion(r, tsfacts.Project{}, "vocab.ts", "Tab")})
				},
			})
			if res.Failed() {
				t.Fatalf("iteration %d failed: %s", i, res)
			}
		}

		// Different second query fails without launching another process.
		res2 := snib.Evaluate(corpus, snib.Invariant{
			Name:    "singleton-second",
			Claim:   "Second distinct query on singleton batch fails.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check: func(r *snib.Run) {
				_ = tsfacts.StringArray(r, tsfacts.Project{}, "vocab.ts", "NAMES")
			},
		})
		if res2.Err == nil {
			t.Fatal("expected error for second distinct query on singleton batch")
		}
		if spawns.Load() != 1 {
			t.Fatalf("expected 1 spawn for singleton batch, got %d", spawns.Load())
		}
	})
}
