import assert from "node:assert/strict";
import { describe, it } from "node:test";
import {
  SnibAssertionError,
  invariant,
  open,
  type Item,
} from "../src/index.js";
import { withTempFixture } from "./helpers.js";

function item(key: string, file = "a.ts", line = 1, column = 1, derived?: boolean): Item {
  return derived !== undefined
    ? { key, file, line, column, derived }
    : { key, file, line, column };
}

describe("collection checks, exemptions, call IDs, blankness, and sorting", () => {
  it("exactCoverage passes when both sides match 1-to-1", async () => {
    await withTempFixture(
      {
        "declared.ts": `export type Tab = "editor" | "search";\n`,
        "registered.ts": `export const TABS = ["search", "editor"] as const;\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "tabs-exact",
            claim: "Declared tabs match registered tabs.",
            anchors: ["declared.ts", "registered.ts"],
            check(r) {
              r.exactCoverage(
                "menu",
                { name: "declared", items: r.ts.stringUnion("declared.ts", "Tab") },
                { name: "registered", items: r.ts.stringArray("registered.ts", "TABS") },
              );
            },
          });
          const res = await snib.assert(rule);
          assert.equal(res.passed, true);
          assert.equal(res.findings.length, 0);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("exactCoverage reports missing once at first occurrence and duplicates at later occurrences with supporting sites", async () => {
    await withTempFixture(
      {
        "declared.ts": [
          `export type Tab =`,
          `  | "editor"`,
          `  | "missing"`,
          `  | "missing";`,
          ``,
        ].join("\n"),
        "registered.ts": [
          `export const TABS = [`,
          `  "editor",`,
          `  "extra",`,
          `  "extra",`,
          `  "editor",`,
          `] as const;`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "tabs-exact",
            claim: "Declared tabs match registered tabs.",
            anchors: ["declared.ts", "registered.ts"],
            check(r) {
              r.exactCoverage(
                "menu",
                { name: "declared", items: r.ts.stringUnion("declared.ts", "Tab") },
                { name: "registered", items: r.ts.stringArray("registered.ts", "TABS") },
              );
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false);

          const simplified = res.findings.map((f) => ({
            kind: f.kind,
            call: f.call,
            finding: f.finding,
            key: f.key,
            file: f.file,
            line: f.line,
            column: f.column,
            evidence: f.evidence,
          }));

          assert.deepEqual(simplified, [
            {
              kind: "violation",
              call: "menu",
              finding: "only_in_declared",
              key: "missing",
              file: "declared.ts",
              line: 3,
              column: 5,
              evidence: undefined,
            },
            {
              kind: "violation",
              call: "menu",
              finding: "duplicate_in_declared",
              key: "missing",
              file: "declared.ts",
              line: 4,
              column: 5,
              evidence: [{ file: "declared.ts", line: 3, column: 5 }],
            },
            {
              kind: "violation",
              call: "menu",
              finding: "only_in_registered",
              key: "extra",
              file: "registered.ts",
              line: 3,
              column: 3,
              evidence: undefined,
            },
            {
              kind: "violation",
              call: "menu",
              finding: "duplicate_in_registered",
              key: "extra",
              file: "registered.ts",
              line: 4,
              column: 3,
              evidence: [{ file: "registered.ts", line: 3, column: 3 }],
            },
            {
              kind: "violation",
              call: "menu",
              finding: "duplicate_in_registered",
              key: "editor",
              file: "registered.ts",
              line: 5,
              column: 3,
              evidence: [{ file: "registered.ts", line: 2, column: 3 }],
            },
          ]);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("equivalentSets ignores repetition and order, reporting missing at first occurrence", async () => {
    await withTempFixture(
      {
        "a.ts": `export const LEFT = ["a", "b", "a", "only_l", "only_l"] as const;\n`,
        "b.ts": `export const RIGHT = ["b", "only_r", "a", "only_r"] as const;\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "equiv",
            claim: "Sets are equivalent.",
            anchors: ["a.ts", "b.ts"],
            check(r) {
              r.equivalentSets(
                "sets",
                { name: "left", items: r.ts.stringArray("a.ts", "LEFT") },
                { name: "right", items: r.ts.stringArray("b.ts", "RIGHT") },
              );
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false);
          assert.deepEqual(
            res.findings.map((f) => [f.finding, f.key, f.file, f.line, f.column]),
            [
              ["only_in_left", "only_l", "a.ts", 1, 37],
              ["only_in_right", "only_r", "b.ts", 1, 28],
            ],
          );
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("subset reports not_allowed at each occurrence", async () => {
    await withTempFixture(
      {
        "a.ts": `export const MEMBERS = ["ok", "bad", "bad"] as const;\n`,
        "b.ts": `export const ALLOWED = ["ok", "other"] as const;\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "sub",
            claim: "Members are a subset of allowed.",
            anchors: ["a.ts", "b.ts"],
            check(r) {
              r.subset(
                "check",
                { name: "members", items: r.ts.stringArray("a.ts", "MEMBERS") },
                { name: "allowed", items: r.ts.stringArray("b.ts", "ALLOWED") },
              );
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false);
          assert.deepEqual(
            res.findings.map((f) => [f.finding, f.key, f.line, f.column]),
            [
              ["not_allowed", "bad", 1, 31],
              ["not_allowed", "bad", 1, 38],
            ],
          );
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("unique reports duplicates with supporting site", async () => {
    await withTempFixture(
      {
        "a.ts": `export const ITEMS = ["x", "y", "x", "x"] as const;\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "uniq",
            claim: "Items are unique.",
            anchors: ["a.ts"],
            check(r) {
              r.unique("ids", { name: "items", items: r.ts.stringArray("a.ts", "ITEMS") });
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false);
          assert.equal(res.findings.length, 2);
          assert.equal(res.findings[0]!.finding, "duplicate");
          assert.equal(res.findings[0]!.key, "x");
          assert.deepEqual(res.findings[0]!.evidence, [{ file: "a.ts", line: 1, column: 23 }]);
          assert.equal(res.findings[1]!.finding, "duplicate");
          assert.equal(res.findings[1]!.key, "x");
          assert.deepEqual(res.findings[1]!.evidence, [{ file: "a.ts", line: 1, column: 23 }]);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("exemptions match exact {call, finding, key}, detect direction mismatch, stale, and duplicates", async () => {
    await withTempFixture(
      {
        "a.ts": `export const A = ["keep", "missing_in_b"] as const;\n`,
        "b.ts": `export const B = ["keep", "extra_in_b"] as const;\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          // Exact match consumes exemption.
          const passing = invariant({
            name: "ex-ok",
            claim: "Exemptions suppress matching violations.",
            anchors: ["a.ts", "b.ts"],
            exempt: [
              { call: "cov", finding: "only_in_declared", key: "missing_in_b", reason: "planned" },
              { call: "cov", finding: "only_in_registered", key: "extra_in_b", reason: "legacy" },
            ],
            check(r) {
              r.exactCoverage(
                "cov",
                { name: "a", items: r.ts.stringArray("a.ts", "A") },
                { name: "b", items: r.ts.stringArray("b.ts", "B") },
              );
            },
          });
          const okRes = await snib.evaluate(passing);
          assert.equal(okRes.passed, true);
          assert.equal(okRes.consumedExemptions.length, 2);

          // Wrong direction does not match and goes stale.
          const wrongDir = invariant({
            name: "ex-wrong-dir",
            claim: "Exemption for one direction never hides the other.",
            anchors: ["a.ts", "b.ts"],
            exempt: [
              { call: "cov", finding: "only_in_registered", key: "missing_in_b", reason: "wrong dir" },
            ],
            check(r) {
              r.exactCoverage(
                "cov",
                { name: "a", items: r.ts.stringArray("a.ts", "A") },
                { name: "b", items: r.ts.stringArray("b.ts", "B") },
              );
            },
          });
          const wrongRes = await snib.evaluate(wrongDir);
          assert.equal(wrongRes.passed, false);
          assert.ok(wrongRes.findings.some((f) => f.kind === "stale_exemption" && f.key === "missing_in_b"));
          assert.ok(wrongRes.findings.some((f) => f.kind === "violation" && f.finding === "only_in_declared" && f.key === "missing_in_b"));

          // Duplicate exemption is an error.
          const dupEx = invariant({
            name: "ex-dup",
            claim: "Duplicate exemptions are errors.",
            anchors: ["a.ts"],
            exempt: [
              { call: "cov", finding: "only_in_declared", key: "x", reason: "one" },
              { call: "cov", finding: "only_in_declared", key: "x", reason: "two" },
            ],
            check() {},
          });
          const dupRes = await snib.evaluate(dupEx);
          assert.equal(dupRes.passed, false);
          assert.equal(dupRes.findings[0]!.kind, "error");
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("enforces Unicode White_Space blankness (U+0085 blank, U+FEFF not blank) and exact keys without trimming", async () => {
    await withTempFixture({ "a.ts": `export const X = 1;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        // U+0085 (NEL) is Unicode White_Space -> blank key error.
        const nelRule = invariant({
          name: "blank-nel",
          claim: "U+0085 is blank.",
          anchors: ["a.ts"],
          check(r) {
            r.unique("u", { name: "m", items: [item("\u0085", "a.ts", 1, 1)] });
          },
        });
        const nelRes = await snib.evaluate(nelRule);
        assert.equal(nelRes.passed, false);
        assert.equal(nelRes.findings[0]!.kind, "error");
        assert.equal(nelRes.findings[0]!.file, "a.ts");

        // U+FEFF (BOM) is NOT Unicode White_Space -> valid key.
        const bomRule = invariant({
          name: "nonblank-bom",
          claim: "U+FEFF is not blank.",
          anchors: ["a.ts"],
          check(r) {
            r.exactCoverage(
              "c",
              { name: "d", items: [item("\uFEFF", "a.ts", 1, 1)] },
              { name: "r", items: [item("\uFEFF", "a.ts", 1, 1)] },
            );
          },
        });
        const bomRes = await snib.evaluate(bomRule);
        assert.equal(bomRes.passed, true);

        // Non-blank keys with leading/trailing spaces are NOT trimmed.
        const untrimmedRule = invariant({
          name: "untrimmed",
          claim: "Keys compare verbatim without trimming.",
          anchors: ["a.ts"],
          check(r) {
            r.exactCoverage(
              "c",
              { name: "d", items: [item(" a ", "a.ts", 1, 1)] },
              { name: "r", items: [item("a", "a.ts", 1, 1)] },
            );
          },
        });
        const untrimmedRes = await snib.evaluate(untrimmedRule);
        assert.equal(untrimmedRes.passed, false);
        assert.deepEqual(
          untrimmedRes.findings.map((f) => [f.finding, f.key]),
          [
            ["only_in_declared", " a "],
            ["only_in_registered", "a"],
          ],
        );
      } finally {
        await snib.close();
      }
    });
  });

  it("rejects empty sides unless allowEmptyReason is nonblank", async () => {
    await withTempFixture({ "a.ts": `export const X = 1;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        const emptyNoReason = invariant({
          name: "empty-err",
          claim: "Empty side fails.",
          anchors: ["a.ts"],
          check(r) {
            r.unique("u", { name: "m", items: [] });
          },
        });
        const r1 = await snib.evaluate(emptyNoReason);
        assert.equal(r1.passed, false);
        assert.equal(r1.findings[0]!.kind, "error");

        const emptyBlankReason = invariant({
          name: "empty-blank-reason",
          claim: "Blank reason fails.",
          anchors: ["a.ts"],
          check(r) {
            r.unique("u", { name: "m", items: [], allowEmptyReason: "\u0085" });
          },
        });
        const r2 = await snib.evaluate(emptyBlankReason);
        assert.equal(r2.passed, false);
        assert.equal(r2.findings[0]!.kind, "error");

        const emptyAllowed = invariant({
          name: "empty-ok",
          claim: "Nonblank allowEmptyReason passes.",
          anchors: ["a.ts"],
          check(r) {
            r.unique("u", { name: "m", items: [], allowEmptyReason: "no items yet" });
          },
        });
        const r3 = await snib.evaluate(emptyAllowed);
        assert.equal(r3.passed, true);
      } finally {
        await snib.close();
      }
    });
  });

  it("rejects call ID collisions between built-in and custom findings in BOTH orders", async () => {
    await withTempFixture({ "a.ts": `export const X = 1;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        // Order A: built-in first, then custom report with same call ID.
        const builtinThenCustom = invariant({
          name: "collide-a",
          claim: "Call IDs cannot collide.",
          anchors: ["a.ts"],
          check(r) {
            r.unique("shared", { name: "m", items: [item("k")] });
            r.report(
              { call: "shared", finding: "bad", key: "k", file: "a.ts", line: 1, column: 1 },
              "custom",
            );
          },
        });
        const resA = await snib.evaluate(builtinThenCustom);
        assert.equal(resA.passed, false);
        assert.equal(resA.findings[0]!.kind, "error");

        // Order B: custom report first, then built-in with same call ID.
        const customThenBuiltin = invariant({
          name: "collide-b",
          claim: "Call IDs cannot collide.",
          anchors: ["a.ts"],
          check(r) {
            r.report(
              { call: "shared", finding: "bad", key: "k", file: "a.ts", line: 1, column: 1 },
              "custom",
            );
            r.unique("shared", { name: "m", items: [item("k")] });
          },
        });
        const resB = await snib.evaluate(customThenBuiltin);
        assert.equal(resB.passed, false);
        assert.ok(resB.findings.some((f) => f.kind === "error" && f.call === "shared"));

        // Multiple custom reports with the same call ID are allowed.
        const multiCustom = invariant({
          name: "multi-custom",
          claim: "Custom call ID may report multiple findings.",
          anchors: ["a.ts"],
          check(r) {
            r.report(
              { call: "labels", finding: "blank_label", key: "k1", file: "a.ts", line: 1, column: 1 },
              "first",
            );
            r.report(
              { call: "labels", finding: "blank_label", key: "k2", file: "a.ts", line: 1, column: 1 },
              "second",
            );
          },
        });
        const resC = await snib.evaluate(multiCustom);
        assert.equal(resC.passed, false);
        assert.equal(resC.findings.length, 2);
        assert.ok(resC.findings.every((f) => f.kind === "violation"));
      } finally {
        await snib.close();
      }
    });
  });

  it("sorts findings by UTF-8 byte order (high BMP U+E000 before non-BMP U+10000)", async () => {
    await withTempFixture({ "a.ts": `export const X = 1;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        const highBmp = "\uE000"; // UTF-8: EE 80 80; UTF-16: 0xE000
        const nonBmp = "\u{1F600}"; // UTF-8: F0 9F 98 80; UTF-16: 0xD83D 0xDE00
        // Confirm JS UTF-16 `<` orders them in the opposite order!
        assert.equal(nonBmp < highBmp, true);

        const rule = invariant({
          name: "utf8-sort",
          claim: "Findings sort by UTF-8 bytes.",
          anchors: ["a.ts"],
          check(r) {
            r.report(
              { call: "c", finding: "f", key: nonBmp, file: "a.ts", line: 1, column: 1 },
              "non-bmp",
            );
            r.report(
              { call: "c", finding: "f", key: highBmp, file: "a.ts", line: 1, column: 1 },
              "high-bmp",
            );
          },
        });
        const res = await snib.evaluate(rule);
        assert.deepEqual(
          res.findings.map((f) => f.key),
          [highBmp, nonBmp],
        );
      } finally {
        await snib.close();
      }
    });
  });

  it("rejects blank or duplicate side labels and invalid item sites", async () => {
    await withTempFixture({ "a.ts": `export const X = 1;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        // Blank side labels (empty, ASCII space, Unicode U+0085).
        for (const badLabel of ["", "   ", "\u0085"]) {
          const rule = invariant({
            name: "blank-label",
            claim: "Side labels must be nonblank.",
            anchors: ["a.ts"],
            check(r) {
              r.unique("u", { name: badLabel, items: [item("k")] });
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false);
          assert.equal(res.findings[0]!.kind, "error");
        }

        // Duplicate side labels (exact and differing only by Unicode whitespace).
        for (const [leftLabel, rightLabel] of [
          ["tabs", "tabs"],
          ["tabs", "\u0085tabs "],
        ] as const) {
          const rule = invariant({
            name: "dup-label",
            claim: "Two-side checks require distinct labels.",
            anchors: ["a.ts"],
            check(r) {
              r.exactCoverage(
                "c",
                { name: leftLabel, items: [item("k")] },
                { name: rightLabel, items: [item("k")] },
              );
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false);
          assert.equal(res.findings[0]!.kind, "error");
        }

        // Invalid item sites: absolute path, traversal, backslash, dot, empty, bad line/column.
        const badItems: readonly Item[] = [
          item("k", "/etc/passwd", 1, 1),
          item("k", "../a.ts", 1, 1),
          item("k", "a\\b.ts", 1, 1),
          item("k", ".", 1, 1),
          item("k", "", 1, 1),
          item("k", "a.ts", -1, 1),
          item("k", "a.ts", 1.5, 1),
          item("k", "a.ts", Number.NaN, 1),
          item("k", "a.ts", 1, -1),
          item("k", "a.ts", 1, Number.POSITIVE_INFINITY),
        ];
        for (const bad of badItems) {
          const rule = invariant({
            name: "bad-site",
            claim: "Item sites must be valid.",
            anchors: ["a.ts"],
            check(r) {
              r.unique("u", { name: "members", items: [bad] });
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false, `expected error for invalid item site ${JSON.stringify(bad)}`);
          assert.equal(res.findings[0]!.kind, "error");
        }
      } finally {
        await snib.close();
      }
    });
  });

  it("scopes failed evidence to its originating Run and fails closed on cross-rule reuse", async () => {
    await withTempFixture(
      {
        "bad.ts": `export let ARR = ["a"] as const;\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          let leakedItems: readonly Item[] = [];

          // Same-rule usage: reports unresolved once and skips spurious empty-side error.
          const rule1 = invariant({
            name: "origin-rule",
            claim: "Fails with unresolved.",
            anchors: ["bad.ts"],
            check(r) {
              leakedItems = r.ts.stringArray("bad.ts", "ARR");
              r.unique("u", { name: "arr", items: leakedItems });
            },
          });
          const r1 = await snib.evaluate(rule1);
          assert.equal(r1.passed, false);
          assert.equal(r1.findings.length, 1);
          assert.equal(r1.findings[0]!.kind, "unresolved");

          // Cross-rule reuse without allowEmptyReason -> fails closed with error.
          const rule2 = invariant({
            name: "reuse-rule-no-reason",
            claim: "Reusing failed evidence across rules fails closed.",
            anchors: ["bad.ts"],
            check(r) {
              r.unique("u", { name: "leaked", items: leakedItems });
            },
          });
          const r2 = await snib.evaluate(rule2);
          assert.equal(r2.passed, false);
          assert.equal(r2.findings[0]!.kind, "error");

          // Cross-rule reuse WITH allowEmptyReason -> STILL fails closed with error!
          const rule3 = invariant({
            name: "reuse-rule-with-reason",
            claim: "allowEmptyReason cannot mask failed evidence from another rule.",
            anchors: ["bad.ts"],
            check(r) {
              r.unique("u", {
                name: "leaked",
                items: leakedItems,
                allowEmptyReason: "empty is allowed",
              });
            },
          });
          const r3 = await snib.evaluate(rule3);
          assert.equal(r3.passed, false);
          assert.equal(r3.findings[0]!.kind, "error");
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("session.assert throws SnibAssertionError on failure", async () => {
    await withTempFixture({ "a.ts": `export const X = 1;\n` }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        const rule = invariant({
          name: "assert-fail",
          claim: "Fails intentionally.",
          anchors: ["a.ts"],
          check(r) {
            r.report({ call: "c", finding: "f" }, "siteless violation");
          },
        });
        await assert.rejects(() => snib.assert(rule), (err: unknown) => {
          assert.ok(err instanceof SnibAssertionError);
          assert.equal(err.result.passed, false);
          assert.equal(err.result.findings[0]!.kind, "violation");
          return true;
        });
      } finally {
        await snib.close();
      }
    });
  });
});
