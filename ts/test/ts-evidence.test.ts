import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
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
      {
        name: "non-computed identifier __proto__ setter in arrayKeys",
        acceptedCode: `export const ROWS = [{ ["__proto__"]: "a" }] as const;\n`,
        unresolvedCode: `export const ROWS = [{ __proto__: "a" }] as const;\n`,
        extract: (r) => r.ts.arrayKeys("case.ts", "ROWS", "__proto__"),
      },
      {
        name: "non-computed string literal __proto__ setter in arrayKeys",
        acceptedCode: `export const ROWS = [{ ["__proto__"]: "a" }] as const;\n`,
        unresolvedCode: `export const ROWS = [{ "__proto__": "a" }] as const;\n`,
        extract: (r) => r.ts.arrayKeys("case.ts", "ROWS", "__proto__"),
      },
      {
        name: "non-computed identifier __proto__ setter in objectKeys",
        acceptedCode: `export const OBJ = { ["__proto__"]: "a" } as const;\n`,
        unresolvedCode: `export const OBJ = { __proto__: "a" } as const;\n`,
        extract: (r) => r.ts.objectKeys("case.ts", "OBJ"),
      },
      {
        name: "non-computed string literal __proto__ setter in objectKeys",
        acceptedCode: `export const OBJ = { ["__proto__"]: "a" } as const;\n`,
        unresolvedCode: `export const OBJ = { "__proto__": "a" } as const;\n`,
        extract: (r) => r.ts.objectKeys("case.ts", "OBJ"),
      },
      {
        name: "contradictory type assertion in stringArray",
        acceptedCode: `export const ARR = [(("expected" as const) satisfies string)] as const;\n`,
        unresolvedCode: `export const ARR = ["wrong" as unknown as "expected"] as const;\n`,
        extract: (r) => r.ts.stringArray("case.ts", "ARR"),
      },
      {
        name: "dynamic type assertion in arrayKeys field value",
        acceptedCode: `const TAB = { editor: "expected" } as const; export const ROWS = [{ id: (TAB.editor as const) satisfies string }] as const;\n`,
        unresolvedCode: `declare const dynamic: string; export const ROWS = [{ id: dynamic as "expected" }] as const;\n`,
        extract: (r) => r.ts.arrayKeys("case.ts", "ROWS", "id"),
      },
      {
        name: "contradictory type assertion in computed property key",
        acceptedCode: `export const OBJ = { [("expected" as const) satisfies string]: 1 } as const;\n`,
        unresolvedCode: `export const OBJ = { ["wrong" as unknown as "expected"]: 1 } as const;\n`,
        extract: (r) => r.ts.objectKeys("case.ts", "OBJ"),
      },
      {
        name: "dynamic type assertion in computed property key",
        acceptedCode: `const KEY = "expected" as const; export const OBJ = { [(KEY) satisfies string]: 1 } as const;\n`,
        unresolvedCode: `declare const dynamic: string; export const OBJ = { [dynamic as "expected"]: 1 } as const;\n`,
        extract: (r) => r.ts.objectKeys("case.ts", "OBJ"),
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

  it("rejects explicit null/undefined union constituents under strictNullChecks: false while preserving valid literal and derived unions", async () => {
    const looseTsconfig = JSON.stringify(
      {
        compilerOptions: {
          target: "ES2022",
          module: "NodeNext",
          moduleResolution: "NodeNext",
          strict: false,
          strictNullChecks: false,
          noEmit: true,
        },
        include: ["**/*.ts"],
      },
      null,
      2,
    );

    await withTempFixture(
      {
        "tsconfig.json": looseTsconfig,
        "types.ts": [
          `export type WithNull = "a" | null;`,
          `export type WithUndefined = "a" | undefined;`,
          `export type ValidLiteral = "a" | "b";`,
          `type Base = "a";`,
          `const ROWS = [{ id: "b" }] as const;`,
          `export type ValidDerived = Base | (typeof ROWS)[number]["id"];`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          for (const badSymbol of ["WithNull", "WithUndefined"]) {
            const badRule = invariant({
              name: `loose-${badSymbol}`,
              claim: `${badSymbol} must be unresolved even under strictNullChecks: false.`,
              anchors: ["types.ts"],
              check(r) {
                const items = r.ts.stringUnion("types.ts", badSymbol);
                r.equivalentSets("c", { name: "left", items }, { name: "right", items });
              },
            });
            const res = await snib.evaluate(badRule);
            assert.equal(res.passed, false, `expected ${badSymbol} to fail`);
            assert.equal(res.findings.length, 1);
            assert.equal(res.findings[0]!.kind, "unresolved");
          }

          const literalRule = invariant({
            name: "loose-valid-literal",
            claim: "Valid literal union passes under strictNullChecks: false.",
            anchors: ["types.ts"],
            check(r) {
              const items = r.ts.stringUnion("types.ts", "ValidLiteral");
              assert.deepEqual(
                items.map((i) => i.key),
                ["a", "b"],
              );
              r.equivalentSets("c", { name: "left", items }, { name: "right", items });
            },
          });
          assert.equal((await snib.evaluate(literalRule)).passed, true);

          const derivedRule = invariant({
            name: "loose-valid-derived",
            claim: "Valid derived union of string-literal constituents passes under strictNullChecks: false.",
            anchors: ["types.ts"],
            check(r) {
              const items = r.ts.stringUnion("types.ts", "ValidDerived");
              assert.deepEqual(
                items.map((i) => i.key).sort(),
                ["a", "b"],
              );
              r.equivalentSets("c", { name: "left", items }, { name: "right", items });
            },
          });
          assert.equal((await snib.evaluate(derivedRule)).passed, true);
        } finally {
          await snib.close();
        }
      },
    );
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

  it("rejects reachable erroneous type inputs, any, and broken local generic aliases without breaking unrelated queries", async () => {
    await withTempFixture(
      {
        "unrelated-broken.ts": `import { Missing } from "./nope.js";\nexport const X: Missing = 1;\n`,
        "broken-union.ts": [
          `import type { MissingImport } from "./does-not-exist.js";`,
          `type All = "a" | "b";`,
          `type Picked<X> = Extract<X, MissingImport>;`,
          `export type FromMissing = Extract<MissingImport, "a"> | "b";`,
          `export type FromAny = Extract<All, any>;`,
          `export type FromBrokenGeneric = Picked<"a"> | "b";`,
          ``,
        ].join("\n"),
        "valid.ts": `export type Good = "a" | "b";\n`,
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          for (const badSym of ["FromMissing", "FromAny", "FromBrokenGeneric"]) {
            const brokenRule = invariant({
              name: `reachable-error-${badSym}`,
              claim: `${badSym} must fail unresolved.`,
              anchors: ["broken-union.ts"],
              check(r) {
                const items = r.ts.stringUnion("broken-union.ts", badSym);
                r.equivalentSets("c", { name: "l", items }, { name: "r", items });
              },
            });
            const brokenRes = await snib.evaluate(brokenRule);
            assert.equal(brokenRes.passed, false, `expected ${badSym} to fail`);
            assert.equal(brokenRes.findings.length, 1);
            assert.equal(brokenRes.findings[0]!.kind, "unresolved");
          }

          const validRule = invariant({
            name: "unrelated-broken-file-ignored",
            claim: "Unrelated broken file in project does not break valid query.",
            anchors: ["valid.ts"],
            check(r) {
              const items = r.ts.stringUnion("valid.ts", "Good");
              r.equivalentSets("c", { name: "l", items }, { name: "r", items });
            },
          });
          const validRes = await snib.evaluate(validRule);
          assert.equal(validRes.passed, true);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("rejects invalid UTF-8 bytes in queried or imported contributing TS files while accepting real U+FFFD literals", async () => {
    await withTempFixture(
      {
        "bad-utf8.ts": `export const ARR = ["a"] as const;\n`,
        "bad-dep.ts": `export type BadDepType = "a";\nexport const BAD_DEP_VAL = "a" as const;\n`,
        "good-fffd-dep.ts": `export type GoodDepType = "\uFFFD";\nexport const GOOD_DEP_VAL = "\uFFFD" as const;\n`,
        "consumer.ts": [
          `import type { BadDepType } from "./bad-dep.js";`,
          `import { BAD_DEP_VAL } from "./bad-dep.js";`,
          `import type { GoodDepType } from "./good-fffd-dep.js";`,
          `import { GOOD_DEP_VAL } from "./good-fffd-dep.js";`,
          `export type ImportedBadType = BadDepType;`,
          `export const IMPORTED_BAD_ARR = [BAD_DEP_VAL] as const;`,
          `export type ImportedGoodType = GoodDepType;`,
          `export const IMPORTED_GOOD_ARR = [GOOD_DEP_VAL] as const;`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        // Overwrite bad-utf8.ts and bad-dep.ts with invalid UTF-8 byte sequence (0xff 0xfe).
        fs.writeFileSync(
          path.join(dir, "bad-utf8.ts"),
          Buffer.concat([
            Buffer.from("// ", "utf8"),
            Buffer.from([0xff, 0xfe]),
            Buffer.from('\nexport const ARR = ["a"] as const;\n', "utf8"),
          ]),
        );
        fs.writeFileSync(
          path.join(dir, "bad-dep.ts"),
          Buffer.concat([
            Buffer.from("// ", "utf8"),
            Buffer.from([0xff, 0xfe]),
            Buffer.from('\nexport type BadDepType = "a";\nexport const BAD_DEP_VAL = "a" as const;\n', "utf8"),
          ]),
        );

        const snib = await open({ root: dir });
        try {
          // 1. Directly queried file with invalid UTF-8 -> unresolved.
          const directRes = await snib.evaluate(
            invariant({
              name: "invalid-utf8-direct",
              claim: "Invalid UTF-8 in queried TS source must fail unresolved.",
              anchors: ["bad-utf8.ts"],
              check(r) {
                const items = r.ts.stringArray("bad-utf8.ts", "ARR");
                r.unique("u", { name: "arr", items });
              },
            }),
          );
          assert.equal(directRes.passed, false);
          assert.equal(directRes.findings.length, 1);
          assert.equal(directRes.findings[0]!.kind, "unresolved");

          // 2. Imported type from invalid-UTF-8 file -> unresolved.
          const importedTypeRes = await snib.evaluate(
            invariant({
              name: "invalid-utf8-imported-type",
              claim: "Imported type from invalid UTF-8 file must fail unresolved.",
              anchors: ["consumer.ts"],
              check(r) {
                const items = r.ts.stringUnion("consumer.ts", "ImportedBadType");
                r.equivalentSets("c", { name: "l", items }, { name: "r", items });
              },
            }),
          );
          assert.equal(importedTypeRes.passed, false);
          assert.equal(importedTypeRes.findings.length, 1);
          assert.equal(importedTypeRes.findings[0]!.kind, "unresolved");

          // 3. Imported const from invalid-UTF-8 file -> unresolved.
          const importedValRes = await snib.evaluate(
            invariant({
              name: "invalid-utf8-imported-const",
              claim: "Imported const from invalid UTF-8 file must fail unresolved.",
              anchors: ["consumer.ts"],
              check(r) {
                const items = r.ts.stringArray("consumer.ts", "IMPORTED_BAD_ARR");
                r.unique("u", { name: "arr", items });
              },
            }),
          );
          assert.equal(importedValRes.passed, false);
          assert.equal(importedValRes.findings.length, 1);
          assert.equal(importedValRes.findings[0]!.kind, "unresolved");

          // 4. Paired control: real U+FFFD literal in valid UTF-8 imported file succeeds!
          const goodRes = await snib.evaluate(
            invariant({
              name: "valid-utf8-fffd-imported",
              claim: "Valid UTF-8 file containing real U+FFFD literal succeeds.",
              anchors: ["consumer.ts"],
              check(r) {
                const typeItems = r.ts.stringUnion("consumer.ts", "ImportedGoodType");
                const arrItems = r.ts.stringArray("consumer.ts", "IMPORTED_GOOD_ARR");
                assert.equal(typeItems[0]!.key, "\uFFFD");
                assert.equal(arrItems[0]!.key, "\uFFFD");
                r.equivalentSets(
                  "c",
                  { name: "t", items: typeItems },
                  { name: "a", items: arrItems },
                );
              },
            }),
          );
          assert.equal(goodRes.passed, true);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("counts leading 3-byte UTF-8 BOM in line 1 byte columns", async () => {
    const line1 = `export const ARR = ["x", "x"] as const;\n`;
    const firstQuoteIdx = line1.indexOf(`"x"`);
    const secondQuoteIdx = line1.indexOf(`"x"`, firstQuoteIdx + 1);
    const expectedFirstCol = 3 + Buffer.byteLength(line1.slice(0, firstQuoteIdx), "utf8") + 1;
    const expectedSecondCol = 3 + Buffer.byteLength(line1.slice(0, secondQuoteIdx), "utf8") + 1;

    await withTempFixture(
      {
        "bom.ts": line1,
      },
      async (dir) => {
        const raw = Buffer.concat([
          Buffer.from([0xef, 0xbb, 0xbf]),
          Buffer.from(line1, "utf8"),
        ]);
        fs.writeFileSync(path.join(dir, "bom.ts"), raw);

        const snib = await open({ root: dir });
        try {
          const rule = invariant({
            name: "bom-byte-col",
            claim: "Line 1 byte columns include the 3-byte UTF-8 BOM.",
            anchors: ["bom.ts"],
            check(r) {
              r.unique("u", { name: "arr", items: r.ts.stringArray("bom.ts", "ARR") });
            },
          });
          const res = await snib.evaluate(rule);
          assert.equal(res.passed, false);
          assert.equal(res.findings.length, 1);
          assert.equal(res.findings[0]!.line, 1);
          assert.equal(res.findings[0]!.column, expectedSecondCol);
          assert.deepEqual(res.findings[0]!.evidence, [
            { file: "bom.ts", line: 1, column: expectedFirstCol },
          ]);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("scopes any rejection to contributing evidence for indexed access, local helpers, and never union members", async () => {
    await withTempFixture(
      {
        "cases.ts": [
          `type Row = { id: "a" | "b"; metadata: any };`,
          `export type GoodIndexed = Row["id"];`,
          `export type BadIndexed = Row["metadata"];`,
          `type BadFieldRow = { id: Extract<"a", import("./missing.js").X>; metadata: any };`,
          `export type BadIndexedSelected = BadFieldRow["id"];`,
          ``,
          `type Mixed = "a" | 1;`,
          `export type FilteredMixed = Extract<Mixed, string>;`,
          ``,
          `declare function on(name: "open" | "close", ...rest: unknown[]): void;`,
          `type FirstArg<F> = F extends (a: infer A, ...rest: any[]) => any ? A : never;`,
          `export type EventName = FirstArg<typeof on>;`,
          `type All = "a" | "b";`,
          `export type DirectAnyArg = Extract<All, any>;`,
          ``,
          `type Legacy = "old";`,
          `export type NonEmptyWithNever = "general" | Exclude<Legacy, "old">;`,
          `export type AllNever = Exclude<Legacy, "old">;`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          const passingCases: readonly { symbol: string; expected: readonly string[] }[] = [
            { symbol: "GoodIndexed", expected: ["a", "b"] },
            { symbol: "FilteredMixed", expected: ["a"] },
            { symbol: "EventName", expected: ["close", "open"] },
            { symbol: "NonEmptyWithNever", expected: ["general"] },
          ];
          for (const tc of passingCases) {
            const res = await snib.evaluate(
              invariant({
                name: `pass-${tc.symbol}`,
                claim: `${tc.symbol} must resolve cleanly.`,
                anchors: ["cases.ts"],
                check(r) {
                  const items = r.ts.stringUnion("cases.ts", tc.symbol);
                  assert.deepEqual(
                    items.map((i) => i.key).sort(),
                    [...tc.expected].sort(),
                  );
                  r.equivalentSets("c", { name: "l", items }, { name: "r", items });
                },
              }),
            );
            assert.equal(
              res.passed,
              true,
              `expected ${tc.symbol} to pass, got: ${JSON.stringify(res.findings)}`,
            );
          }

          for (const badSym of ["BadIndexed", "BadIndexedSelected", "DirectAnyArg", "AllNever"]) {
            const res = await snib.evaluate(
              invariant({
                name: `fail-${badSym}`,
                claim: `${badSym} must fail unresolved.`,
                anchors: ["cases.ts"],
                check(r) {
                  const items = r.ts.stringUnion("cases.ts", badSym);
                  r.equivalentSets("c", { name: "l", items }, { name: "r", items });
                },
              }),
            );
            assert.equal(res.passed, false, `expected ${badSym} to fail`);
            assert.equal(res.findings.length, 1);
            assert.equal(res.findings[0]!.kind, "unresolved");
          }
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("validates import() types for unresolved targets and invalid UTF-8 while accepting valid import() types", async () => {
    await withTempFixture(
      {
        "valid.ts": `export type X = "a";\n`,
        "bad-utf8-dep.ts": `export type X = "a";\n`,
        "consumer.ts": [
          `export type ValidImport = Extract<"a" | "b", import("./valid.js").X>;`,
          `export type MissingImport = Extract<"a" | "b", import("./missing.js").X>;`,
          `export type BadUtf8Import = Extract<"a" | "b", import("./bad-utf8-dep.js").X>;`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        fs.writeFileSync(
          path.join(dir, "bad-utf8-dep.ts"),
          Buffer.concat([
            Buffer.from("// ", "utf8"),
            Buffer.from([0xff, 0xfe]),
            Buffer.from('\nexport type X = "a";\n', "utf8"),
          ]),
        );

        const snib = await open({ root: dir });
        try {
          const validRes = await snib.evaluate(
            invariant({
              name: "valid-import-type",
              claim: "Valid import() type resolves cleanly.",
              anchors: ["consumer.ts"],
              check(r) {
                const items = r.ts.stringUnion("consumer.ts", "ValidImport");
                assert.deepEqual(
                  items.map((i) => i.key),
                  ["a"],
                );
                r.equivalentSets("c", { name: "l", items }, { name: "r", items });
              },
            }),
          );
          assert.equal(
            validRes.passed,
            true,
            `expected ValidImport to pass, got: ${JSON.stringify(validRes.findings)}`,
          );

          for (const badSym of ["MissingImport", "BadUtf8Import"]) {
            const res = await snib.evaluate(
              invariant({
                name: `bad-import-type-${badSym}`,
                claim: `${badSym} must fail unresolved.`,
                anchors: ["consumer.ts"],
                check(r) {
                  const items = r.ts.stringUnion("consumer.ts", badSym);
                  r.equivalentSets("c", { name: "l", items }, { name: "r", items });
                },
              }),
            );
            assert.equal(res.passed, false, `expected ${badSym} to fail`);
            assert.equal(res.findings.length, 1);
            assert.equal(res.findings[0]!.kind, "unresolved");
          }
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("rejects nested null/undefined local aliases under strictNullChecks: false while accepting clean local aliases", async () => {
    const looseTsconfig = JSON.stringify(
      {
        compilerOptions: {
          target: "ES2022",
          module: "NodeNext",
          moduleResolution: "NodeNext",
          strict: false,
          strictNullChecks: false,
          noEmit: true,
        },
        include: ["**/*.ts"],
      },
      null,
      2,
    );

    await withTempFixture(
      {
        "tsconfig.json": looseTsconfig,
        "types.ts": [
          `type WithNull = "a" | null;`,
          `export type NestedNull = WithNull;`,
          `type WithUndefined = "a" | undefined;`,
          `export type NestedUndefined = WithUndefined;`,
          `type Clean = "a" | "b";`,
          `export type NestedClean = Clean;`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        const snib = await open({ root: dir });
        try {
          for (const badSym of ["NestedNull", "NestedUndefined"]) {
            const res = await snib.evaluate(
              invariant({
                name: `loose-${badSym}`,
                claim: `${badSym} must fail unresolved under strictNullChecks: false.`,
                anchors: ["types.ts"],
                check(r) {
                  const items = r.ts.stringUnion("types.ts", badSym);
                  r.equivalentSets("c", { name: "l", items }, { name: "r", items });
                },
              }),
            );
            assert.equal(res.passed, false, `expected ${badSym} to fail`);
            assert.equal(res.findings.length, 1);
            assert.equal(res.findings[0]!.kind, "unresolved");
          }

          const cleanRes = await snib.evaluate(
            invariant({
              name: "loose-NestedClean",
              claim: "Clean local union alias passes under strictNullChecks: false.",
              anchors: ["types.ts"],
              check(r) {
                const items = r.ts.stringUnion("types.ts", "NestedClean");
                assert.deepEqual(
                  items.map((i) => i.key).sort(),
                  ["a", "b"],
                );
                r.equivalentSets("c", { name: "l", items }, { name: "r", items });
              },
            }),
          );
          assert.equal(cleanRes.passed, true);
        } finally {
          await snib.close();
        }
      },
    );
  });

  it("checks imported shorthand property { id } source files for invalid UTF-8", async () => {
    await withTempFixture(
      {
        "bad-shorthand-dep.ts": `export const id = "a" as const;\n`,
        "good-shorthand-dep.ts": `export const id = "a" as const;\n`,
        "bad-consumer.ts": [
          `import { id } from "./bad-shorthand-dep.js";`,
          `export const ROWS = [{ id }] as const;`,
          ``,
        ].join("\n"),
        "good-consumer.ts": [
          `import { id } from "./good-shorthand-dep.js";`,
          `export const ROWS = [{ id }] as const;`,
          ``,
        ].join("\n"),
      },
      async (dir) => {
        fs.writeFileSync(
          path.join(dir, "bad-shorthand-dep.ts"),
          Buffer.concat([
            Buffer.from("// ", "utf8"),
            Buffer.from([0xff, 0xfe]),
            Buffer.from('\nexport const id = "a" as const;\n', "utf8"),
          ]),
        );

        const snib = await open({ root: dir });
        try {
          const badRes = await snib.evaluate(
            invariant({
              name: "shorthand-invalid-utf8",
              claim: "Shorthand property imported from invalid UTF-8 file must fail unresolved.",
              anchors: ["bad-consumer.ts"],
              check(r) {
                const items = r.ts.arrayKeys("bad-consumer.ts", "ROWS", "id");
                r.unique("u", { name: "rows", items });
              },
            }),
          );
          assert.equal(badRes.passed, false);
          assert.equal(badRes.findings.length, 1);
          assert.equal(badRes.findings[0]!.kind, "unresolved");

          const goodRes = await snib.evaluate(
            invariant({
              name: "shorthand-valid-utf8",
              claim: "Shorthand property imported from valid UTF-8 file passes.",
              anchors: ["good-consumer.ts"],
              check(r) {
                const items = r.ts.arrayKeys("good-consumer.ts", "ROWS", "id");
                assert.deepEqual(
                  items.map((i) => i.key),
                  ["a"],
                );
                r.unique("u", { name: "rows", items });
              },
            }),
          );
          assert.equal(goodRes.passed, true);
        } finally {
          await snib.close();
        }
      },
    );
  });
});
