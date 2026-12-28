import { spawnSync } from "node:child_process";
import { describe, expect, it } from "vitest";
import {
  enrolled,
  expectViolation,
  fixture,
  invariant,
  open,
} from "../src/index.js";
import { withTempFixture } from "./helpers.js";

if (process.env["SNIB_EXPECT_NO_GO"] === "1") {
  describe("environment", () => {
    it("runs with go absent inside test process", () => {
      const res = spawnSync("go", ["version"]);
      const err = res.error as NodeJS.ErrnoException | undefined;
      expect(err?.code).toBe("ENOENT");
    });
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

describe("public example under Vitest", () => {
  it("passes on complete fixture and catches missing tab on violating fixture", async () => {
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
          const res = await snib.assert(tabs);
          expect(res.passed).toBe(true);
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
        expect(res.passed).toBe(false);
      },
    );
  });
});
