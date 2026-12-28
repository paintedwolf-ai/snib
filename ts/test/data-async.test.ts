import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";
import { invariant, open } from "../src/index.js";

describe("r.data async tracking, fail-fast, and snapshot caching", () => {
  it("fails closed when r.data.values is not awaited", async () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "snib-data-async-"));
    try {
      fs.writeFileSync(path.join(tmp, "tabs.yaml"), "tabs:\n  - home\n", "utf8");
      const rule = invariant({
        name: "unawaited-data",
        claim: "Forgetting await on r.data.values must fail closed.",
        anchors: ["tabs.yaml"],
        async check(r) {
          void r.data.values("tabs.yaml", "tabs[*]");
        },
      });
      const session = await open({ root: tmp });
      try {
        const res = await session.evaluate(rule);
        assert.equal(res.passed, false);
        assert.ok(
          res.findings.some((f) => f.kind === "error" && f.message.includes("data.values")),
          `expected unobserved data.values error, got: ${JSON.stringify(res.findings)}`,
        );
      } finally {
        await session.close();
      }
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });

  it("still fails evaluation if callback catches a data error and returns normally", async () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "snib-data-catch-"));
    try {
      fs.writeFileSync(path.join(tmp, "bad.yaml"), "vals:\n  - 8080\n", "utf8");
      const rule = invariant({
        name: "caught-data-error",
        claim: "Swallowing a data error in try/catch must never produce a pass.",
        anchors: ["bad.yaml"],
        async check(r) {
          try {
            await r.data.values("bad.yaml", "vals[*]");
          } catch {
            // Intentionally swallowed.
          }
        },
      });
      const session = await open({ root: tmp });
      try {
        const res = await session.evaluate(rule);
        assert.equal(res.passed, false);
        assert.equal(res.findings.length, 1);
        assert.equal(res.findings[0]?.kind, "error");
        assert.equal(res.findings[0]?.file, "bad.yaml");
        assert.equal(res.findings[0]?.line, 2);
        assert.equal(res.findings[0]?.column, 5);
      } finally {
        await session.close();
      }
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });

  it("handles concurrent Promise.all data errors without unhandled rejections", async () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "snib-data-all-"));
    try {
      fs.writeFileSync(path.join(tmp, "a.yaml"), "vals:\n  - 8080\n", "utf8");
      fs.writeFileSync(path.join(tmp, "b.yaml"), "vals:\n  - no\n", "utf8");
      const rule = invariant({
        name: "concurrent-bad-data",
        claim: "Concurrent failing data queries fail cleanly without unhandled rejections.",
        anchors: ["a.yaml", "b.yaml"],
        async check(r) {
          const [a, b] = await Promise.all([
            r.data.values("a.yaml", "vals[*]"),
            r.data.values("b.yaml", "vals[*]"),
          ]);
          r.exactCoverage("vals", { name: "a", items: a }, { name: "b", items: b });
        },
      });
      const session = await open({ root: tmp });
      try {
        const res = await session.evaluate(rule);
        assert.equal(res.passed, false);
        assert.ok(res.findings.length >= 1);
        assert.ok(res.findings.every((f) => f.kind === "error"));
        assert.ok(
          res.findings.every((f) => !f.message.includes("still in flight")),
          `unexpected in-flight error noise: ${JSON.stringify(res.findings)}`,
        );
      } finally {
        await session.close();
      }
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });

  it("caches file snapshots per Session and distinguishes missing vs empty files", async () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "snib-data-cache-"));
    try {
      const yamlPath = path.join(tmp, "tabs.yaml");
      const jsonPath = path.join(tmp, "menu.json");
      fs.writeFileSync(yamlPath, "tabs:\n  - home\n  - editor\n", "utf8");
      fs.writeFileSync(jsonPath, '{"ids": ["home", "editor"]}\n', "utf8");
      fs.writeFileSync(path.join(tmp, "empty.yaml"), "", "utf8");

      const rule = invariant({
        name: "cached-tabs",
        claim: "Repeated reads on one session reuse the same snapshot.",
        anchors: ["tabs.yaml", "menu.json"],
        async check(r) {
          const tabs = await r.data.values("tabs.yaml", "tabs[*]");
          const menu = await r.data.values("menu.json", "ids[*]");
          r.exactCoverage("menu", { name: "tabs", items: tabs }, { name: "menu", items: menu });
        },
      });

      const session = await open({ root: tmp });
      try {
        const first = await session.evaluate(rule);
        assert.equal(first.passed, true);

        // Mutate tabs.yaml on disk after first read.
        fs.writeFileSync(yamlPath, "tabs:\n  - home\n  - changed\n", "utf8");

        // Same session MUST still see the cached snapshot and pass.
        const second = await session.evaluate(rule);
        assert.equal(second.passed, true);

        // Even removing tabs.yaml from disk must still pass on the same session
        // because anchors and r.data share one session file snapshot cache.
        fs.unlinkSync(yamlPath);
        const third = await session.evaluate(rule);
        assert.equal(third.passed, true);
      } finally {
        await session.close();
      }

      // Fresh session sees the deleted file as missing_anchor.
      const afterDelete = await open({ root: tmp });
      try {
        const missingAnchorRes = await afterDelete.evaluate(rule);
        assert.equal(missingAnchorRes.passed, false);
        assert.equal(missingAnchorRes.findings[0]?.kind, "missing_anchor");
        assert.equal(missingAnchorRes.findings[0]?.file, "tabs.yaml");
      } finally {
        await afterDelete.close();
      }

      // Rewrite tabs.yaml with mutated contents; fresh session MUST see the new file.
      fs.writeFileSync(yamlPath, "tabs:\n  - home\n  - changed\n", "utf8");
      const fresh = await open({ root: tmp });
      try {
        const mutated = await fresh.evaluate(rule);
        assert.equal(mutated.passed, false);
        assert.equal(mutated.findings.length, 2);

        const missingRule = invariant({
          name: "missing-file",
          claim: "Missing data file reports missing_anchor.",
          anchors: ["menu.json"],
          async check(r) {
            const a = await r.data.values("absent.yaml", "tabs[*]");
            const b = await r.data.values("menu.json", "ids[*]");
            r.exactCoverage("menu", { name: "a", items: a }, { name: "b", items: b });
          },
        });
        const emptyRule = invariant({
          name: "empty-file",
          claim: "Empty data file reports error, not missing_anchor.",
          anchors: ["menu.json"],
          async check(r) {
            const a = await r.data.values("empty.yaml", "tabs[*]");
            const b = await r.data.values("menu.json", "ids[*]");
            r.exactCoverage("menu", { name: "a", items: a }, { name: "b", items: b });
          },
        });

        const missingRes = await fresh.evaluate(missingRule);
        assert.equal(missingRes.passed, false);
        assert.equal(missingRes.findings[0]?.kind, "missing_anchor");

        const emptyRes = await fresh.evaluate(emptyRule);
        assert.equal(emptyRes.passed, false);
        assert.equal(emptyRes.findings[0]?.kind, "error");

        // Whitespace-only anchor file fails with missing_anchor (matching Go snib.File).
        fs.writeFileSync(path.join(tmp, "blank-anchor.yaml"), "   \n\t\u0085\n", "utf8");
        const blankAnchorRule = invariant({
          name: "blank-anchor",
          claim: "Whitespace-only anchor file must fail as missing_anchor.",
          anchors: ["blank-anchor.yaml"],
          async check() {},
        });
        const blankAnchorRes = await fresh.evaluate(blankAnchorRule);
        assert.equal(blankAnchorRes.passed, false);
        assert.equal(blankAnchorRes.findings[0]?.kind, "missing_anchor");
        assert.equal(blankAnchorRes.findings[0]?.file, "blank-anchor.yaml");
      } finally {
        await fresh.close();
      }
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });
});
