//go:build crosslang

package tsfacts_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/tsfacts"
)

func makeCountingNodeWrapper(t *testing.T) (wrapperBin string, readCount func() int) {
	t.Helper()
	realNode, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node not found in PATH: %v", err)
	}
	dir := t.TempDir()
	countFile := filepath.Join(dir, "node-launches.log")
	wrapperBin = filepath.Join(dir, "node")
	script := fmt.Sprintf("#!/bin/sh\necho 1 >> %q\nexec %q \"$@\"\n", countFile, realNode)
	if err := os.WriteFile(wrapperBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write node wrapper: %v", err)
	}
	return wrapperBin, func() int {
		data, err := os.ReadFile(countFile)
		if err != nil {
			return 0
		}
		trimmed := strings.TrimSpace(string(data))
		if trimmed == "" {
			return 0
		}
		return len(strings.Split(trimmed, "\n"))
	}
}

func TestTSFactsFailureAndWireIdentityCases(t *testing.T) {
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
		if res.Err == nil || !strings.Contains(strings.ToLower(res.Err.Error()), "typescript") {
			t.Fatalf("expected error naming typescript, got %v", res.Err)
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

	t.Run("paired UTF-8 control: invalid byte fails while literal U+FFFD field succeeds", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		if err := os.WriteFile(filepath.Join(dir, "rows.ts"), []byte("export const rows = [{ \"\uFFFD\": \"ok\" }] as const;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		// Invalid UTF-8 byte in field name must fail with error (never alias U+FFFD).
		badRes := snib.Evaluate(corpus, snib.Invariant{
			Name:    "invalid-utf8-field",
			Claim:   "Invalid UTF-8 byte in field name fails.",
			Anchors: []snib.Anchor{snib.File("rows.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.ArrayKeys(r, tsfacts.Project{}, "rows.ts", "rows", "\xff") },
		})
		if badRes.Err == nil {
			t.Fatal("expected error for invalid UTF-8 byte \\xff")
		}

		// Valid literal U+FFFD field name succeeds cleanly.
		okRes := snib.Evaluate(corpus, snib.Invariant{
			Name:    "literal-ufffd-field",
			Claim:   "Literal U+FFFD field succeeds.",
			Anchors: []snib.Anchor{snib.File("rows.ts")},
			Check: func(r *snib.Run) {
				items := tsfacts.ArrayKeys(r, tsfacts.Project{}, "rows.ts", "rows", "\uFFFD")
				r.ExactCoverage("c",
					snib.Side{Name: "got", Items: items},
					snib.Side{Name: "want", Items: []snib.Item{snib.InputItem(snib.InputSite{File: "rows.ts", Line: 1, Column: 1, Key: "ok"})}},
				)
			},
		})
		if okRes.Failed() {
			t.Fatalf("expected literal U+FFFD field to succeed, got: %s", okRes)
		}
	})

	t.Run("mismatched item file poisons entire batch", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		if err := os.WriteFile(filepath.Join(dir, "a.ts"), []byte(`export type A = "a";`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "b.ts"), []byte(`export type B = "b";`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		// q1 requested b.ts but exporter returns an item citing a.ts -> must poison whole batch!
		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			ScriptBytes: []byte(`process.stdout.write(JSON.stringify({release:"0.4.0",results:[{id:"q0",items:[{key:"a",file:"a.ts",line:1,column:1,derived:false}]},{id:"q1",items:[{key:"b",file:"a.ts",line:1,column:1,derived:false}]}]})+"\n");`),
		})
		defer restore()

		proj := tsfacts.Project{
			Queries: []tsfacts.Query{
				tsfacts.StringUnionQuery("a.ts", "A"),
				tsfacts.StringUnionQuery("b.ts", "B"),
			},
		}
		res0 := snib.Evaluate(corpus, snib.Invariant{
			Name:    "file-mismatch-poison",
			Claim:   "Item citing wrong file poisons entire batch.",
			Anchors: []snib.Anchor{snib.File("a.ts"), snib.File("b.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, proj, "a.ts", "A") },
		})
		if res0.Err == nil || !strings.Contains(res0.Err.Error(), "cites file") {
			t.Fatalf("expected file mismatch error poisoning q0, got %v", res0.Err)
		}
	})

	t.Run("duplicate JSON keys and case-alias keys are rejected", func(t *testing.T) {
		payloads := []struct {
			name string
			json string
		}{
			{"duplicate id", `{"release":"0.4.0","results":[{"id":"q0","id":"q0","items":[{"key":"a","file":"vocab.ts","line":1,"column":1,"derived":false}]}]}`},
			{"duplicate items", `{"release":"0.4.0","results":[{"id":"q0","items":[],"items":[{"key":"a","file":"vocab.ts","line":1,"column":1,"derived":false}]}]}`},
			{"case-alias ID", `{"release":"0.4.0","results":[{"ID":"q0","items":[{"key":"a","file":"vocab.ts","line":1,"column":1,"derived":false}]}]}`},
			{"case-alias Items", `{"release":"0.4.0","results":[{"id":"q0","Items":[{"key":"a","file":"vocab.ts","line":1,"column":1,"derived":false}]}]}`},
		}
		for _, tc := range payloads {
			dir := setupSimpleTSRepo(t, true)
			corpus := snib.Load(dir, snib.Layout{})
			restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
				ScriptBytes: []byte(`process.stdout.write(` + "`" + tc.json + "\\n`" + `);`),
			})
			res := snib.Evaluate(corpus, snib.Invariant{
				Name:    tc.name,
				Claim:   "Duplicate or case-aliased JSON keys fail closed.",
				Anchors: []snib.Anchor{snib.File("vocab.ts")},
				Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, tsfacts.Project{}, "vocab.ts", "Tab") },
			})
			restore()
			corpus.Close()
			if res.Err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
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
		if err := os.WriteFile(filepath.Join(inner, "tsconfig.json"), []byte(`{"compilerOptions":{"noEmit":true},"include":["*.ts"]}`), 0o644); err != nil {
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
	t.Run("single OS node process across many concurrent rules and all 4 extractors", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		wrapperNode, readCount := makeCountingNodeWrapper(t)
		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			NodeBinary: wrapperNode,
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

		undeclaredRes := snib.Evaluate(corpus, snib.Invariant{
			Name:    "undeclared",
			Claim:   "Undeclared query fails without launching another process.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringUnion(r, proj, "vocab.ts", "NotDeclared") },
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

		if got := readCount(); got != 1 {
			t.Fatalf("expected exactly 1 OS node process launch across all rules, got %d", got)
		}
	})

	t.Run("omitted Queries implies singleton batch", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		wrapperNode, readCount := makeCountingNodeWrapper(t)
		restore := tsfacts.SetRunnerOverrideForTest(&tsfacts.RunnerOverrideForTest{
			NodeBinary: wrapperNode,
		})
		defer restore()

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

		res2 := snib.Evaluate(corpus, snib.Invariant{
			Name:    "singleton-second",
			Claim:   "Second distinct query on singleton batch fails.",
			Anchors: []snib.Anchor{snib.File("vocab.ts")},
			Check:   func(r *snib.Run) { _ = tsfacts.StringArray(r, tsfacts.Project{}, "vocab.ts", "NAMES") },
		})
		if res2.Err == nil {
			t.Fatal("expected error for second distinct query on singleton batch")
		}
		if got := readCount(); got != 1 {
			t.Fatalf("expected 1 OS node launch for singleton batch, got %d", got)
		}
	})

	t.Run("large >1 MiB exporter response drains stdout without truncation", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		var b strings.Builder
		b.WriteString("export const BIG = [\n")
		const count = 15000
		for i := 0; i < count; i++ {
			fmt.Fprintf(&b, "  \"item_%05d_payload_padding_for_large_pipe_output\",\n", i)
		}
		b.WriteString("] as const;\n")
		if err := os.WriteFile(filepath.Join(dir, "big.ts"), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}

		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		var gotCount int
		res := snib.Evaluate(corpus, snib.Invariant{
			Name:    "large-response",
			Claim:   "Bundled exporter drains >1 MiB stdout cleanly without pipe truncation.",
			Anchors: []snib.Anchor{snib.File("big.ts")},
			Check: func(r *snib.Run) {
				items := tsfacts.StringArray(r, tsfacts.Project{}, "big.ts", "BIG")
				gotCount = len(items)
				r.Unique("u", snib.Side{Name: "big", Items: items})
			},
		})
		if res.Failed() {
			t.Fatalf("large response failed: %s", res)
		}
		if gotCount != count {
			t.Fatalf("got %d items, want %d", gotCount, count)
		}
	})

	t.Run("paired TS surrogate control: lone surrogate is unresolved while valid surrogate pair succeeds", func(t *testing.T) {
		dir := setupSimpleTSRepo(t, true)
		src := "export const BAD = [\"\\uD800\"] as const;\nexport const GOOD = [\"\\uD83D\\uDE00\"] as const;\n"
		if err := os.WriteFile(filepath.Join(dir, "surrogates.ts"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		corpus := snib.Load(dir, snib.Layout{})
		defer corpus.Close()

		proj := tsfacts.Project{
			Queries: []tsfacts.Query{
				tsfacts.StringArrayQuery("surrogates.ts", "BAD"),
				tsfacts.StringArrayQuery("surrogates.ts", "GOOD"),
			},
		}

		badRes := snib.Evaluate(corpus, snib.Invariant{
			Name:    "ts-lone-surrogate-source",
			Claim:   "Lone UTF-16 surrogate in TS literal is unresolved.",
			Anchors: []snib.Anchor{snib.File("surrogates.ts")},
			Check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "bad", Items: tsfacts.StringArray(r, proj, "surrogates.ts", "BAD")})
			},
		})
		if badRes.Err != nil || len(badRes.Unresolved) != 1 || badRes.Unresolved[0].File != "surrogates.ts" || badRes.Unresolved[0].Line != 1 {
			t.Fatalf("expected 1 unresolved at surrogates.ts:1 and nil Err, got err=%v unresolved=%+v", badRes.Err, badRes.Unresolved)
		}

		goodRes := snib.Evaluate(corpus, snib.Invariant{
			Name:    "ts-valid-surrogate-pair",
			Claim:   "Valid surrogate pair succeeds.",
			Anchors: []snib.Anchor{snib.File("surrogates.ts")},
			Check: func(r *snib.Run) {
				items := tsfacts.StringArray(r, proj, "surrogates.ts", "GOOD")
				r.ExactCoverage("g",
					snib.Side{Name: "got", Items: items},
					snib.Side{Name: "want", Items: []snib.Item{snib.InputItem(snib.InputSite{File: "surrogates.ts", Line: 2, Column: 22, Key: "\U0001F600"})}},
				)
			},
		})
		if goodRes.Failed() {
			t.Fatalf("expected valid surrogate pair to pass, got: %s", goodRes)
		}
	})
}
