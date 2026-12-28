import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { invariant, open, type Item } from "../src/index.js";
import { withTempFixture } from "./helpers.js";

describe("TypeScript evidence", () => {
  it("builds one ts.Program per session and records compilerVersion", async () => {
    await withTempFixture(
      {
        "a.ts": `export type A = "x" | "y";\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          assert.ok(snib.compilerVersion && snib.compilerVersion.startsWith("6."));
          let prog1: unknown;
          let prog2: unknown;

          const r1 = invariant({
            name: "p1",
            claim: "Reads program once.",
            anchors: ["a.ts"],
            check(r) {
              prog1 = r.program;
              assert.ok(r.program.getSourceFile(r.path("a.ts")));
              r.unique("u", { name: "a", items: r.ts.stringUnion("a.ts", "A") });
            },
          });
          const r2 = invariant({
            name: "p2",
            claim: "Reuses same program.",
            anchors: ["a.ts"],
            check(r) {
              prog2 = r.program;
              r.unique("u", { name: "a", items: r.ts.stringUnion("a.ts", "A") });
            },
          });

          const res1 = await snib.evaluate(r1);
          const res2 = await snib.evaluate(r2);
          assert.equal(res1.passed, true);
          assert.equal(res2.passed, true);
          assert.equal(prog1, prog2);
          assert.equal(res1.compilerVersion, snib.compilerVersion);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("reads literal union with leading |, parentheses, and repeated member at each literal site", async () => {
    await withTempFixture(
      {
        "tabs.ts": [
          `export type Tab =`,
          `  | "editor"`,
          `  | ("search")`,
          `  | "editor";`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          let items: readonly Item[] = [];
          const rule = invariant({
            name: "literal-union",
            claim: "Literal union members are unique.",
            anchors: ["tabs.ts"],
            check(r) {
              items = r.ts.stringUnion("tabs.ts", "Tab");
              r.unique("u", { name: "tabs", items });
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false);
          assert.deepEqual(
            items.map((i) => ({ key: i.key, line: i.line, column: i.column, derived: i.derived })),
            [
              { key: "editor", line: 2, column: 5, derived: false },
              { key: "search", line: 3, column: 6, derived: false },
              { key: "editor", line: 4, column: 5, derived: false },
            ],
          );
          assert.equal(res.findings[0]!.kind, "violation");
          assert.equal(res.findings[0]!.finding, "duplicate");
          assert.equal(res.findings[0]!.line, 4);
          assert.deepEqual(res.findings[0]!.evidence, [{ file: "tabs.ts", line: 2, column: 5 }]);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("reads derived unions (imported, indexed, typeof, generated) at alias site with derived=true and rejects unique", async () => {
    await withTempFixture(
      {
        "base.ts": [
          `export type Base = "alpha" | "beta";`,
          `export interface MapObj { k: "alpha" | "beta"; }`,
          `export const ITEMS = [{ id: "alpha" }, { id: "beta" }] as const;`,
          ``,
        ].join("\n"),
        "derived.ts": [
          `import type { Base, MapObj } from "./base.js";`,
          `import { ITEMS } from "./base.js";`,
          `export type Imported = Base;`,
          `export type Indexed = MapObj["k"];`,
          `export type FromTypeof = (typeof ITEMS)[number]["id"];`,
          `export type Generated = \`item_\${Base}\`;`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const cases: Array<{ symbol: string; line: number; expected: string[] }> = [
            { symbol: "Imported", line: 3, expected: ["alpha", "beta"] },
            { symbol: "Indexed", line: 4, expected: ["alpha", "beta"] },
            { symbol: "FromTypeof", line: 5, expected: ["alpha", "beta"] },
            { symbol: "Generated", line: 6, expected: ["item_alpha", "item_beta"] },
          ];

          for (const tc of cases) {
            const rule = invariant({
              name: `derived-${tc.symbol}`,
              claim: `Derived union ${tc.symbol} resolves and cannot be checked with unique.`,
              anchors: ["derived.ts"],
              check(r) {
                const items = r.ts.stringUnion("derived.ts", tc.symbol);
                assert.deepEqual(
                  items.map((i) => i.key).sort(),
                  tc.expected,
                );
                for (const it of items) {
                  assert.equal(it.derived, true);
                  assert.equal(it.file, "derived.ts");
                  assert.equal(it.line, tc.line);
                }
                r.unique("u", { name: tc.symbol, items });
              },
            });
            const res = await snib.evaluate(rule);
            assert.equal(res.passed, false);
            assert.equal(res.findings[0]!.kind, "error");
          }
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("reads arrayKeys with constant field (TAB.editor), as const, satisfies, and parentheses", async () => {
    await withTempFixture(
      {
        "tabs.ts": [
          `const TAB = { editor: "editor", search: "search" } as const;`,
          `interface Entry { readonly id: string; readonly label: string; }`,
          `export const ENTRIES = ([`,
          `  { id: TAB.editor, label: "Editor" },`,
          `  { id: TAB.search, label: "Search" },`,
          `] as const) satisfies readonly Entry[];`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "array-keys-const",
            claim: "Entries match expected keys.",
            anchors: ["tabs.ts"],
            check(r) {
              const items = r.ts.arrayKeys("tabs.ts", "ENTRIES", "id");
              assert.deepEqual(
                items.map((i) => ({ key: i.key, line: i.line })),
                [
                  { key: "editor", line: 4 },
                  { key: "search", line: 5 },
                ],
              );
              r.unique("u", { name: "entries", items });
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, true);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("reads objectKeys with identifiers, string literals, and constant computed keys", async () => {
    await withTempFixture(
      {
        "obj.ts": [
          `const KEY = "computed_key" as const;`,
          `export const REGISTRY = ({`,
          `  alpha: 1,`,
          `  "beta-two": 2,`,
          `  [KEY]: 3,`,
          `} as const) satisfies Record<string, number>;`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "obj-keys",
            claim: "Object keys resolve.",
            anchors: ["obj.ts"],
            check(r) {
              const items = r.ts.objectKeys("obj.ts", "REGISTRY");
              assert.deepEqual(
                items.map((i) => i.key),
                ["alpha", "beta-two", "computed_key"],
              );
              r.unique("u", { name: "reg", items });
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, true);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("pairs every unresolved form with its accepted control", async () => {
    const pairs: Array<{
      readonly name: string;
      readonly acceptedCode: string;
      readonly unresolvedCode: string;
      readonly extract: (r: Parameters<Parameters<typeof invariant>[0]["check"]>[0]) => unknown;
    }> = [
      {
        name: "non-string-literal member in union",
        acceptedCode: `export type T = "a" | "b";\n`,
        unresolvedCode: `export type T = "a" | 42;\n`,
        extract: (r) => r.ts.stringUnion("case.ts", "T"),
      },
      {
        name: "error / any type in union",
        acceptedCode: `type Good = "a"; export type T = Good;\n`,
        unresolvedCode: `export type T = any;\n`,
        extract: (r) => r.ts.stringUnion("case.ts", "T"),
      },
      {
        name: "unresolved type reference (error type)",
        acceptedCode: `type Good = "a"; export type T = Good;\n`,
        unresolvedCode: `export type T = DoesNotExist;\n`,
        extract: (r) => r.ts.stringUnion("case.ts", "T"),
      },
      {
        name: "type alias with type parameters",
        acceptedCode: `export type T = "a" | "b";\n`,
        unresolvedCode: `export type T<X> = "a" | "b";\n`,
        extract: (r) => r.ts.stringUnion("case.ts", "T"),
      },
      {
        name: "let declaration instead of const",
        acceptedCode: `export const ARR = ["a", "b"] as const;\n`,
        unresolvedCode: `export let ARR = ["a", "b"] as const;\n`,
        extract: (r) => r.ts.stringArray("case.ts", "ARR"),
      },
      {
        name: "var declaration instead of const",
        acceptedCode: `export const OBJ = { a: 1 } as const;\n`,
        unresolvedCode: `export var OBJ = { a: 1 } as const;\n`,
        extract: (r) => r.ts.objectKeys("case.ts", "OBJ"),
      },
      {
        name: "spread in array",
        acceptedCode: `export const ARR = ["a", "b"] as const;\n`,
        unresolvedCode: `const BASE = ["a"] as const; export const ARR = [...BASE, "b"] as const;\n`,
        extract: (r) => r.ts.stringArray("case.ts", "ARR"),
      },
      {
        name: "spread in object",
        acceptedCode: `export const OBJ = { a: 1, b: 2 } as const;\n`,
        unresolvedCode: `const BASE = { a: 1 } as const; export const OBJ = { ...BASE, b: 2 } as const;\n`,
        extract: (r) => r.ts.objectKeys("case.ts", "OBJ"),
      },
      {
        name: "hole in array",
        acceptedCode: `export const ARR = ["a", "b"] as const;\n`,
        unresolvedCode: `export const ARR = ["a", , "b"] as const;\n`,
        extract: (r) => r.ts.stringArray("case.ts", "ARR"),
      },
      {
        name: "computed property name not reducing to one string",
        acceptedCode: `const K = "ok" as const; export const OBJ = { [K]: 1 } as const;\n`,
        unresolvedCode: `let k = "dyn"; export const OBJ = { [k]: 1 } as const;\n`,
        extract: (r) => r.ts.objectKeys("case.ts", "OBJ"),
      },
      {
        name: "field set twice in arrayKeys",
        acceptedCode: `export const ARR = [{ id: "a", label: "A" }] as const;\n`,
        unresolvedCode: `export const ARR = [{ id: "a", id: "b" }] as const;\n`,
        extract: (r) => r.ts.arrayKeys("case.ts", "ARR", "id"),
      },
      {
        name: "field not set in arrayKeys",
        acceptedCode: `export const ARR = [{ id: "a", label: "A" }] as const;\n`,
        unresolvedCode: `export const ARR = [{ label: "A" }] as const;\n`,
        extract: (r) => r.ts.arrayKeys("case.ts", "ARR", "id"),
      },
      {
        name: "array wrapped in a call",
        acceptedCode: `export const ARR = (["a", "b"] as const);\n`,
        unresolvedCode: `export const ARR = Object.freeze(["a", "b"] as const);\n`,
        extract: (r) => r.ts.stringArray("case.ts", "ARR"),
      },
      {
        name: "syntax error in named file",
        acceptedCode: `export const ARR = ["a"] as const;\n`,
        unresolvedCode: `export const ARR = ["a",\n`,
        extract: (r) => r.ts.stringArray("case.ts", "ARR"),
      },
      {
        name: "duplicate top-level type alias",
        acceptedCode: `export type T = "a" | "b";\n`,
        unresolvedCode: `export type T = "a";\ntype T = "b";\n`,
        extract: (r) => r.ts.stringUnion("case.ts", "T"),
      },
      {
        name: "duplicate top-level const declaration",
        acceptedCode: `export const ARR = ["a"] as const;\n`,
        unresolvedCode: `export const ARR = ["a"] as const;\nconst ARR = ["b"] as const;\n`,
        extract: (r) => r.ts.stringArray("case.ts", "ARR"),
      },
      {
        name: "duplicate top-level const and var declaration",
        acceptedCode: `export const ARR = ["a"] as const;\n`,
        unresolvedCode: `export const ARR = ["a"] as const;\nvar ARR = ["b"];\n`,
        extract: (r) => r.ts.stringArray("case.ts", "ARR"),
      },
    ];

    for (const pair of pairs) {
      await withTempFixture({ "case.ts": pair.acceptedCode }, async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "accepted-control",
            claim: `Accepted control for ${pair.name}`,
            anchors: ["case.ts"],
            check(r) {
              const items = pair.extract(r) as readonly Item[];
              r.equivalentSets(
                "c",
                { name: "items", items },
                { name: "copy", items },
              );
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, true, `accepted control failed for ${pair.name}: ${JSON.stringify(res.findings)}`);
        } finally {
          await snib.close();
        }
      });

      await withTempFixture({ "case.ts": pair.unresolvedCode }, async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "unresolved-case",
            claim: `Unresolved case for ${pair.name}`,
            anchors: ["case.ts"],
            check(r) {
              const items = pair.extract(r) as readonly Item[];
              r.equivalentSets(
                "c",
                { name: "items", items },
                { name: "copy", items },
              );
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false, `expected unresolved for ${pair.name}`);
          assert.equal(
            res.findings.length,
            1,
            `expected exactly 1 unresolved finding (no spurious empty-side error) for ${pair.name}, got: ${JSON.stringify(res.findings)}`,
          );
          assert.equal(res.findings[0]!.kind, "unresolved", `wrong kind for ${pair.name}`);
        } finally {
          await snib.close();
        }
      });
    }
  });

  it("reports missing_anchor when top-level symbol is absent", async () => {
    await withTempFixture(
      {
        "a.ts": `export function f() { const INNER = ["x"] as const; return INNER; }\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "missing-sym",
            claim: "Missing top-level symbol is missing_anchor.",
            anchors: ["a.ts"],
            check(r) {
              const items = r.ts.stringArray("a.ts", "INNER");
              r.unique("u", { name: "inner", items });
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false);
          assert.equal(res.findings.length, 1);
          assert.equal(res.findings[0]!.kind, "missing_anchor");
          assert.equal(res.findings[0]!.file, "a.ts");
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("reads .tsx files cleanly", async () => {
    await withTempFixture(
      {
        "panel.tsx": [
          `export type PanelTab = "overview" | "logs";`,
          `export const PANEL_TABS = [`,
          `  { id: "overview", render: () => <div /> },`,
          `  { id: "logs", render: () => <span /> },`,
          `] as const;`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "tsx-tabs",
            claim: "TSX panel tabs match PanelTab.",
            anchors: ["panel.tsx"],
            check(r) {
              r.exactCoverage(
                "tabs",
                { name: "declared", items: r.ts.stringUnion("panel.tsx", "PanelTab") },
                { name: "registered", items: r.ts.arrayKeys("panel.tsx", "PANEL_TABS", "id") },
              );
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, true);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("computes 1-based UTF-8 byte columns when multi-byte characters precede an item", async () => {
    // Line 1: `/* é 😀 */ export const ARR = ["x", "x"] as const;`
    // Prefix before `"x"` (first): `/* é 😀 */ export const ARR = [`
    // UTF-16 length: 3 (`/* `) + 1 (`é`) + 1 (` `) + 2 (`😀`) + 24 (` */ export const ARR = [`) = 31
    // UTF-8 byte length: 3 + 2 (`é`) + 1 + 4 (`😀`) + 24 = 34 -> 1-based byte column = 35!
    const line1 = `/* é 😀 */ export const ARR = ["x", "x"] as const;\n`;
    const firstQuoteIdx = line1.indexOf(`"x"`);
    const secondQuoteIdx = line1.indexOf(`"x"`, firstQuoteIdx + 1);
    const expectedFirstCol = Buffer.byteLength(line1.slice(0, firstQuoteIdx), "utf8") + 1;
    const expectedSecondCol = Buffer.byteLength(line1.slice(0, secondQuoteIdx), "utf8") + 1;
    // Verify byte column differs from UTF-16 column.
    assert.notEqual(expectedFirstCol, firstQuoteIdx + 1);

    await withTempFixture({ "utf8.ts": line1 }, async (dir) => {
      const snib = await open({ root: dir });
      try {
        const rule = invariant({
          name: "byte-col",
          claim: "Columns are 1-based UTF-8 byte offsets.",
          anchors: ["utf8.ts"],
          check(r) {
            r.unique("u", { name: "arr", items: r.ts.stringArray("utf8.ts", "ARR") });
          },
        });
        const res = await snib.evaluate(rule);
        assert.equal(res.passed, false);
        assert.equal(res.findings[0]!.line, 1);
        assert.equal(res.findings[0]!.column, expectedSecondCol);
        assert.deepEqual(res.findings[0]!.evidence, [
          { file: "utf8.ts", line: 1, column: expectedFirstCol },
        ]);
      } finally {
        await snib.close();
      }
    });
  });
});
