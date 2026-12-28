import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { test } from "node:test";
import {
  enrolled,
  expectViolation,
  fixture,
  invariant,
  open,
} from "../src/index.js";
import { withTempFixture } from "./helpers.js";

if (process.env["SNIB_EXPECT_NO_GO"] === "1") {
  test("go binary is absent inside test process", () => {
    const res = spawnSync("go", ["version"]);
    const err = res.error as NodeJS.ErrnoException | undefined;
    assert.ok(err && err.code === "ENOENT", `expected go to be absent (ENOENT), got status=${res.status} error=${err?.code}`);
  });
}

const tabs = invariant({
  name: "tabs-registered",
  claim: "Each declared tab appears exactly once in the menu, and the menu has no other entry.",
  anchors: ["tabs.ts", "menu.ts"],
  check(r) {
    r.exactCoverage(
      "menu",
      { name: "tabs", items: r.ts.stringUnion("tabs.ts", "Tab") },
      { name: "menu", items: r.ts.arrayKeys("menu.ts", "MENU", "id") },
    );
  },
});

test("public example under node:test", async () => {
  await withTempFixture(
    {
      "tabs.ts": `export type Tab = "general" | "editor";\n`,
      "menu.ts": [
        `export const MENU = [`,
        `  { id: "general", label: "General" },`,
        `  { id: "editor", label: "Editor" },`,
        `] as const;`,
        ``,
      ].join("\n"),
    },
    async (dir) => {
      const snib = await open({ root: dir });
      try {
        await snib.assert(tabs);
      } finally {
        await snib.close();
      }
    },
  );

  await withTempFixture(
    {
      "tabs.ts": [
        `export type Tab =`,
        `  | "general"`,
        `  | "editor";`,
        ``,
      ].join("\n"),
      "menu.ts": [
        `export const MENU = [`,
        `  { id: "general", label: "General" },`,
        `] as const;`,
        ``,
      ].join("\n"),
    },
    async (dir) => {
      const res = await fixture(tabs, dir);
      expectViolation(res, {
        call: "menu",
        finding: "only_in_declared",
        key: "editor",
        file: "tabs.ts",
        line: 3,
        column: 5,
      });
      enrolled([tabs], [res]);
      assert.equal(res.passed, false);
    },
  );
});
