import assert from "node:assert/strict";
import { describe, it } from "node:test";
import {
  enrolled,
  expectViolation,
  fixture,
  invariant,
  open,
  type Invariant,
  type Item,
  type Run,
} from "../src/index.js";
import { RunImpl } from "../src/run.js";
import { withTempFixture } from "./helpers.js";

describe("async fail-closed and fixtures API", () => {
  it("records error when callback throws synchronously", async () => {
    await withTempFixture({ "a.ts": `export const X = 1;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        const rule = invariant({
          name: "sync-throw",
          claim: "Throwing callback fails with error.",
          anchors: ["a.ts"],
          check() {
            throw new Error("boom sync");
          },
        });
        const res = await snib.evaluate(rule);
        assert.equal(res.passed, false);
        assert.equal(res.findings[0]!.kind, "error");
      } finally {
        await snib.close();
      }
    });
  });

  it("records error when callback rejects asynchronously", async () => {
    await withTempFixture({ "a.ts": `export const X = 1;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        const rule = invariant({
          name: "async-reject",
          claim: "Rejecting callback fails with error.",
          anchors: ["a.ts"],
          async check() {
            await Promise.resolve();
            throw new Error("boom async");
          },
        });
        const res = await snib.evaluate(rule);
        assert.equal(res.passed, false);
        assert.equal(res.findings[0]!.kind, "error");
      } finally {
        await snib.close();
      }
    });
  });

  it("records error when callback throws undefined or rejects with undefined, and passes on ordinary resolution", async () => {
    await withTempFixture({ "a.ts": `export const X = 1;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        const throwUndef = invariant({
          name: "throw-undefined",
          claim: "Throwing undefined fails with error.",
          anchors: ["a.ts"],
          check() {
            throw undefined;
          },
        });
        const r1 = await snib.evaluate(throwUndef);
        assert.equal(r1.passed, false);
        assert.equal(r1.findings.length, 1);
        assert.equal(r1.findings[0]!.kind, "error");

        const rejectUndef = invariant({
          name: "reject-undefined",
          claim: "Promise.reject() without argument fails with error.",
          anchors: ["a.ts"],
          check() {
            return Promise.reject();
          },
        });
        const r2 = await snib.evaluate(rejectUndef);
        assert.equal(r2.passed, false);
        assert.equal(r2.findings.length, 1);
        assert.equal(r2.findings[0]!.kind, "error");

        const ordinaryResolve = invariant({
          name: "ordinary-resolve",
          claim: "Ordinary async resolution passes.",
          anchors: ["a.ts"],
          async check() {
            await Promise.resolve();
          },
        });
        const r3 = await snib.evaluate(ordinaryResolve);
        assert.equal(r3.passed, true);
        assert.equal(r3.findings.length, 0);
      } finally {
        await snib.close();
      }
    });
  });

  it("throws on post-settle check/report calls without mutating published Result", async () => {
    await withTempFixture({ "a.ts": `export const A = ["x"] as const;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        let lateError: unknown;
        let doneLate!: () => void;
        const latePromise = new Promise<void>((resolve) => {
          doneLate = resolve;
        });

        const rule = invariant({
          name: "forgotten-await",
          claim: "Post-settle call throws and cannot mutate result.",
          anchors: ["a.ts"],
          async check(r) {
            // Forgotten await: fires after check(r) settles.
            setTimeout(() => {
              try {
                r.exactCoverage(
                  "late",
                  { name: "a", items: [{ key: "x", file: "a.ts", line: 1, column: 1 }] },
                  { name: "b", items: [{ key: "y", file: "a.ts", line: 1, column: 1 }] },
                );
              } catch (err) {
                lateError = err;
              } finally {
                doneLate();
              }
            }, 15);
          },
        });

        const res = await snib.evaluate(rule);
        const countAtSettle = res.findings.length;
        await latePromise;

        assert.ok(lateError instanceof Error, "expected post-settle call to throw Error");
        assert.equal(res.findings.length, countAtSettle, "published Result must not be mutated");
      } finally {
        await snib.close();
      }
    });
  });

  it("tracks PromiseLike async operations for fast/cached, slow, Promise.all, unobserved, and in-flight", async () => {
    await withTempFixture({ "a.ts": `export const A = ["x"] as const;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        // 1. Fast / cached operation correctly awaited -> passes.
        const fastAwaited = invariant({
          name: "fast-awaited",
          claim: "Awaited fast tracked op passes.",
          anchors: ["a.ts"],
          async check(r) {
            const impl = r as RunImpl;
            const op = impl.trackAsync("fast", Promise.resolve("ok"));
            assert.equal(op instanceof Promise, false, "must be plain PromiseLike, not native Promise");
            const v = await op;
            assert.equal(v, "ok");
          },
        });
        assert.equal((await snib.evaluate(fastAwaited)).passed, true);

        // 2. Slow operation correctly awaited -> passes.
        const slowAwaited = invariant({
          name: "slow-awaited",
          claim: "Awaited slow tracked op passes.",
          anchors: ["a.ts"],
          async check(r) {
            const impl = r as RunImpl;
            const v = await impl.trackAsync(
              "slow",
              new Promise<string>((resolve) => setTimeout(() => resolve("done"), 15)),
            );
            assert.equal(v, "done");
          },
        });
        assert.equal((await snib.evaluate(slowAwaited)).passed, true);

        // 3. Promise.all over tracked ops -> passes.
        const allAwaited = invariant({
          name: "promise-all",
          claim: "Promise.all observes all tracked ops.",
          anchors: ["a.ts"],
          async check(r) {
            const impl = r as RunImpl;
            const [a, b] = await Promise.all([
              impl.trackAsync("op1", Promise.resolve(1)),
              impl.trackAsync("op2", new Promise<number>((res) => setTimeout(() => res(2), 10))),
            ]);
            assert.deepEqual([a, b], [1, 2]);
          },
        });
        assert.equal((await snib.evaluate(allAwaited)).passed, true);

        // 4. Fast / cached operation NOT awaited (unobserved!) -> error.
        const fastUnobserved = invariant({
          name: "fast-unobserved",
          claim: "Unobserved fast op fails closed.",
          anchors: ["a.ts"],
          async check(r) {
            const impl = r as RunImpl;
            void impl.trackAsync("cached", Promise.resolve("ignored"));
          },
        });
        const r4 = await snib.evaluate(fastUnobserved);
        assert.equal(r4.passed, false);
        assert.equal(r4.findings[0]!.kind, "error");

        // 5. Slow operation observed via .then but NOT awaited (still in flight at settle) -> error.
        let finishSlow!: () => void;
        const slowUnawaited = invariant({
          name: "slow-inflight",
          claim: "In-flight op at settle fails closed.",
          anchors: ["a.ts"],
          async check(r) {
            const impl = r as RunImpl;
            const p = new Promise<string>((resolve) => {
              finishSlow = () => resolve("late");
            });
            impl.trackAsync("slow-op", p).then(() => {});
          },
        });
        const r5 = await snib.evaluate(slowUnawaited);
        finishSlow();
        assert.equal(r5.passed, false);
        assert.equal(r5.findings[0]!.kind, "error");
      } finally {
        await snib.close();
      }
    });
  });

  it("fixture clears exemptions, expectViolation verifies site, and enrolled catches unenrolled rules", async () => {
    const ruleWithExemption = invariant({
      name: "tabs-covered",
      claim: "Declared tabs match registered tabs.",
      anchors: ["tabs.ts", "menu.ts"],
      exempt: [
        { call: "menu", finding: "only_in_declared", key: "editor", reason: "exempt in prod" },
      ],
      check(r) {
        r.exactCoverage(
          "menu",
          { name: "tabs", items: r.ts.stringUnion("tabs.ts", "Tab") },
          { name: "menu", items: r.ts.stringArray("menu.ts", "MENU") },
        );
      },
    });

    const otherRule = invariant({
      name: "unenrolled-rule",
      claim: "Another rule with no violating fixture.",
      anchors: ["tabs.ts"],
      check(r) {
        r.unique("u", { name: "tabs", items: r.ts.stringUnion("tabs.ts", "Tab") });
      },
    });

    await withTempFixture(
      {
        "tabs.ts": `export type Tab = "general" | "editor";\n`,
        "menu.ts": `export const MENU = ["general"] as const;\n`,
      },
      async (dir) => {
        // Under normal session.evaluate, the exemption makes it pass.
        const snib = await open({ root: dir });
        try {
          assert.equal((await snib.evaluate(ruleWithExemption)).passed, true);
        } finally {
          await snib.close();
        }

        // Under fixture(), exemptions are cleared so it produces a violation!
        const res = await fixture(ruleWithExemption, dir);
        assert.equal(res.passed, false);
        const matched = expectViolation(res, {
          call: "menu",
          finding: "only_in_declared",
          key: "editor",
          file: "tabs.ts",
          line: 1,
        });
        assert.equal(matched.key, "editor");

        // enrolled passes for [ruleWithExemption].
        enrolled([ruleWithExemption], [res]);

        // enrolled fails when otherRule has no violating fixture.
        assert.throws(
          () => enrolled([ruleWithExemption, otherRule], [res]),
          /unenrolled-rule/,
        );

        // enrolled rejects duplicate rule names so two rules cannot share one fixture.
        const duplicateNameRule = invariant({
          name: ruleWithExemption.name,
          claim: "Second rule with duplicate name.",
          anchors: ["tabs.ts"],
          check() {},
        });
        assert.throws(
          () => enrolled([ruleWithExemption, duplicateNameRule], [res]),
          /duplicate rule names/i,
        );
      },
    );
  });

  it("scopes SnibAbortError suppression to the Run that recorded it", async () => {
    await withTempFixture(
      {
        "bad.yaml": `vals: [8080]\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          let cached: Promise<readonly Item[]> | undefined;
          const rule = invariant({
            name: "reused-abort",
            claim: "Cached data evidence rejection must fail every evaluation.",
            anchors: ["bad.yaml"],
            async check(r) {
              cached ??= Promise.resolve(r.data.values("bad.yaml", "vals[*]"));
              await cached;
            },
          });

          const r1 = await snib.evaluate(rule);
          const r2 = await snib.evaluate(rule);
          assert.equal(r1.passed, false, "first evaluation must fail");
          assert.equal(r1.findings.some((f) => f.kind === "error"), true);
          assert.equal(r2.passed, false, "second evaluation with foreign cached SnibAbortError must fail");
          assert.equal(r2.findings.some((f) => f.kind === "error"), true);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("settles synchronous callbacks inline so microtasks cannot consume stale exemptions, while preserving async callbacks", async () => {
    await withTempFixture(
      {
        "a.ts": `export const A = ["x"] as const;\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const ex = { call: "c", finding: "f", key: "k" };
          let lateError: unknown;
          let microtaskDone!: () => void;
          const microtaskPromise = new Promise<void>((resolve) => {
            microtaskDone = resolve;
          });

          const syncRule = invariant({
            name: "sync-microtask-exempt",
            claim: "Sync callback settles before queued microtasks run.",
            anchors: ["a.ts"],
            exempt: [{ ...ex, reason: "stale unless consumed" }],
            check(r) {
              queueMicrotask(() => {
                try {
                  r.exempt(ex);
                } catch (err) {
                  lateError = err;
                } finally {
                  microtaskDone();
                }
              });
            },
          });

          const syncRes = await snib.evaluate(syncRule);
          await microtaskPromise;
          assert.equal(syncRes.passed, false);
          assert.equal(syncRes.findings.length, 1);
          assert.equal(syncRes.findings[0]!.kind, "stale_exemption");
          assert.ok(lateError instanceof Error, "expected post-settle exempt() in microtask to throw");

          // Paired control: legitimate async callback awaiting a Promise works normally.
          const asyncRule = invariant({
            name: "async-exempt",
            claim: "Legitimate async callback can consume exemption after await.",
            anchors: ["a.ts"],
            exempt: [{ ...ex, reason: "consumed after await" }],
            async check(r) {
              await Promise.resolve();
              assert.equal(r.exempt(ex), true);
            },
          });
          const asyncRes = await snib.evaluate(asyncRule);
          assert.equal(asyncRes.passed, true);
          assert.equal(asyncRes.findings.length, 0);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("binds enrolled provenance to the fixture rule object and rejects empty rules, blank names, and session.evaluate results", async () => {
    await withTempFixture(
      {
        "tabs.ts": `export type Tab = "general" | "editor";\n`,
        "menu.ts": `export const MENU = ["general"] as const;\n`,
      },
      async (dir) => {
        const settingsRule = invariant({
          name: "registered",
          claim: "Settings tabs are registered.",
          anchors: ["tabs.ts", "menu.ts"],
          check(r) {
            r.exactCoverage(
              "menu",
              { name: "tabs", items: r.ts.stringUnion("tabs.ts", "Tab") },
              { name: "menu", items: r.ts.stringArray("menu.ts", "MENU") },
            );
          },
        });

        const menuRule = invariant({
          name: "registered",
          claim: "Menu tabs are registered (never violates).",
          anchors: ["tabs.ts"],
          check() {},
        });

        const settingsFixRes = await fixture(settingsRule, dir);
        assert.equal(settingsFixRes.passed, false);

        // Same-name different rule in a separate enrolled call must NOT be credited.
        enrolled([settingsRule], [settingsFixRes]);
        assert.throws(
          () => enrolled([menuRule], [settingsFixRes]),
          /missing a violating fixture/i,
        );

        // Spread copy with a different check cannot credit the original rule.
        const forgedCopy = invariant({
          ...menuRule,
          check: settingsRule.check,
        });
        const forgedRes = await fixture(forgedCopy, dir);
        assert.throws(
          () => enrolled([menuRule], [forgedRes]),
          /missing a violating fixture/i,
        );

        // Ordinary session.evaluate result cannot credit enrolled.
        const snib = await open({ root: dir });
        try {
          const evalRes = await snib.evaluate(settingsRule);
          assert.equal(evalRes.passed, false);
          assert.throws(
            () => enrolled([settingsRule], [evalRes]),
            /missing a violating fixture/i,
          );
        } finally {
          await snib.close();
        }

        // Empty rules list must throw.
        assert.throws(
          () => enrolled([], [settingsFixRes]),
          /at least one rule/i,
        );

        // Blank rule name must throw.
        const blankRule = invariant({
          name: "   ",
          claim: "Blank name.",
          anchors: ["tabs.ts"],
          check() {},
        });
        assert.throws(
          () => enrolled([blankRule], [settingsFixRes]),
          /nonblank name/i,
        );
      },
    );
  });

  it("snapshots rule metadata, anchors, and exemptions before validation and across await", async () => {
    await withTempFixture(
      {
        "tabs.ts": `export type Tab = "general" | "editor";\n`,
        "menu.ts": `export const MENU = ["general"] as const;\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const mutableAnchors = ["tabs.ts", "menu.ts"];
          const mutableExempt = [
            {
              call: "menu",
              finding: "only_in_declared",
              key: "editor",
              reason: "original valid reason",
            },
          ];
          const mutableRule = {
            name: "original-name",
            claim: "Original claim.",
            anchors: mutableAnchors,
            exempt: mutableExempt,
            async check(r: Parameters<Parameters<typeof invariant>[0]["check"]>[0]) {
              await Promise.resolve();
              // Mutate after await as well.
              mutableRule.name = "mutated-name";
              mutableAnchors.splice(0, mutableAnchors.length, "nonexistent.ts");
              mutableExempt[0]!.key = "mutated-key";
              mutableExempt[0]!.finding = "only_in_registered";
              r.exactCoverage(
                "menu",
                { name: "tabs", items: r.ts.stringUnion("tabs.ts", "Tab") },
                { name: "menu", items: r.ts.stringArray("menu.ts", "MENU") },
              );
            },
          };

          const evalPromise = snib.evaluate(mutableRule);
          // Mutate immediately after evaluate starts (before anchor read settles).
          mutableRule.name = "mutated-early";
          mutableAnchors.push("missing-anchor.ts");
          mutableExempt[0]!.key = "mutated-early-key";
          mutableExempt[0]!.reason = "   ";

          const res = await evalPromise;
          assert.equal(res.passed, true, `expected pass using snapshot, got: ${JSON.stringify(res.findings)}`);
          assert.equal(res.rule, "original-name");
          assert.equal(res.claim, "Original claim.");
          assert.deepEqual(res.consumedExemptions, [
            { call: "menu", finding: "only_in_declared", key: "editor" },
          ]);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("records error before throwing when program/checker/path fails to load, even if caught", async () => {
    await withTempFixture(
      {
        "a.ts": `export const A = ["x"] as const;\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir, tsconfig: "missing-tsconfig.json" });
        try {
          const swallowedProgram = invariant({
            name: "swallowed-program-error",
            claim: "Catching r.program load error must still fail evaluation.",
            anchors: ["a.ts"],
            check(r) {
              try {
                void r.program;
              } catch {
                // Swallow load failure.
              }
            },
          });
          const r1 = await snib.evaluate(swallowedProgram);
          assert.equal(r1.passed, false);
          assert.equal(r1.findings.length, 1);
          assert.equal(r1.findings[0]!.kind, "error");

          const swallowedChecker = invariant({
            name: "swallowed-checker-error",
            claim: "Catching r.checker load error must still fail evaluation.",
            anchors: ["a.ts"],
            check(r) {
              try {
                void r.checker;
              } catch {
                // Swallow load failure.
              }
            },
          });
          const r2 = await snib.evaluate(swallowedChecker);
          assert.equal(r2.passed, false);
          assert.equal(r2.findings.length, 1);
          assert.equal(r2.findings[0]!.kind, "error");

          const swallowedPath = invariant({
            name: "swallowed-path-error",
            claim: "Catching r.path load error must still fail evaluation.",
            anchors: ["a.ts"],
            check(r) {
              try {
                void r.path("a.ts");
              } catch {
                // Swallow load failure.
              }
            },
          });
          const r3 = await snib.evaluate(swallowedPath);
          assert.equal(r3.passed, false);
          assert.equal(r3.findings.length, 1);
          assert.equal(r3.findings[0]!.kind, "error");
        } finally {
          await snib.close();
        }
      },
      { includeTsconfig: false },
    );
  });

  it("rejects evaluate/assert after close and defers cache clearing while an evaluation is active", async () => {
    await withTempFixture(
      {
        "a.ts": `export type A = "x" | "y";\n`,
        "data.yaml": `vals: ["x", "y"]\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        let releaseCheck!: () => void;
        const gate = new Promise<void>((resolve) => {
          releaseCheck = resolve;
        });
        let enteredCheck!: () => void;
        const entered = new Promise<void>((resolve) => {
          enteredCheck = resolve;
        });

        const rule = invariant({
          name: "in-flight-close",
          claim: "Closing during active evaluation does not corrupt or repopulate caches.",
          anchors: ["a.ts", "data.yaml"],
          async check(r) {
            const progBefore = r.program;
            const beforeItems = await r.data.values("data.yaml", "vals[*]");
            enteredCheck();
            await gate;
            const progAfter = r.program;
            const afterItems = await r.data.values("data.yaml", "vals[*]");
            assert.equal(progBefore, progAfter, "in-flight evaluation must keep same Program");
            r.equivalentSets(
              "eq",
              { name: "before", items: beforeItems },
              { name: "after", items: afterItems },
            );
          },
        });

        const evalPromise = snib.evaluate(rule);
        await entered;

        // Close while evaluation is active.
        await snib.close();

        // New evaluate/assert calls must reject immediately.
        await assert.rejects(() => snib.evaluate(rule), /closed session/i);
        await assert.rejects(() => snib.assert(rule), /closed session/i);

        // Let in-flight evaluation finish cleanly.
        releaseCheck();
        const res = await evalPromise;
        assert.equal(res.passed, true);

        // Still closed after in-flight finishes.
        await assert.rejects(() => snib.evaluate(rule), /closed session/i);
      },
    );
  });

  it("preserves the original rule receiver for method-based Invariant instances in evaluate and fixture", async () => {
    class MethodRule implements Invariant {
      readonly name = "method-rule";
      readonly claim = "Class-based invariant preserves its receiver in evaluate and fixture.";
      readonly anchors = ["a.ts"] as const;
      enabled = true;

      check(r: Run): void {
        if (this.enabled) {
          r.report(
            {
              call: "a",
              finding: "bad",
              key: "k",
              file: "a.ts",
              line: 1,
              column: 1,
            },
            "bad",
          );
        }
      }
    }

    await withTempFixture({ "a.ts": `export const X = 1;\n` }, async (dir) => {
      const rule = new MethodRule();

      const snib = await open({ root: dir });
      try {
        const evalRes = await snib.evaluate(rule);
        assert.equal(evalRes.passed, false);
        assert.equal(evalRes.findings.length, 1);
        assert.equal(evalRes.findings[0]!.kind, "violation");
        assert.equal(evalRes.findings[0]!.call, "a");
        assert.equal(evalRes.findings[0]!.finding, "bad");
      } finally {
        await snib.close();
      }

      const fixRes = await fixture(rule, dir);
      assert.equal(fixRes.passed, false);
      expectViolation(fixRes, {
        call: "a",
        finding: "bad",
        key: "k",
        file: "a.ts",
        line: 1,
        column: 1,
      });
      enrolled([rule], [fixRes]);
    });
  });
});
