import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";
import { invariant, open } from "../src/index.js";

describe("r.data async tracking", () => {
  it("fails closed when r.data.values is not awaited", async () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "snib-data-async-"));
    try {
      fs.writeFileSync(path.join(tmp, "tabs.yaml"), "tabs:\n  - home\n", "utf8");
      const rule = invariant({
        name: "unawaited-data",
        claim: "Forgetting await on r.data.values must fail closed.",
        anchors: ["tabs.yaml"],
        async check(r) {
          // Intentionally omit await:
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
});
