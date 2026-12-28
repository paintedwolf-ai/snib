import assert from "node:assert/strict";
import { describe, it } from "node:test";
import {
  enrolled,
  expectViolation,
  fixture,
  invariant,
  open,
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
});
