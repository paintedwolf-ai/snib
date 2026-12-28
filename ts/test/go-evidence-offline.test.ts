import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";
import { _setGoRunnerOverrideForTest } from "../src/go-evidence.js";
import { invariant, open } from "../src/index.js";

function makeMinimalRepo(): { dir: string; cleanup: () => void } {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "snib-go-offline-"));
  fs.mkdirSync(path.join(dir, "pkg"), { recursive: true });
  fs.writeFileSync(path.join(dir, "go.mod"), "module example.org/app\n\ngo 1.23.0\n", "utf8");
  fs.writeFileSync(path.join(dir, "pkg", "vocab.go"), "package pkg\ntype Trigger string\n", "utf8");
  return {
    dir,
    cleanup: () => fs.rmSync(dir, { recursive: true, force: true }),
  };
}

describe("r.go failure, wire-identity, and close() cancellation cases (no go required)", () => {
  it("fails closed when go is absent from PATH and caches the failure", async () => {
    const repo = makeMinimalRepo();
    let spawns = 0;
    const emptyBin = fs.mkdtempSync(path.join(os.tmpdir(), "snib-empty-path-"));
    _setGoRunnerOverrideForTest({
      command: "go",
      env: { ...process.env, PATH: emptyBin },
      onSpawn: () => { spawns++; },
    });
    const snib = await open({
      root: repo.dir,
      go: {
        module: ".",
        queries: [
          { kind: "string_constants", pkg: "pkg", type: "Trigger", projection: "value" },
          { kind: "strings", pkg: "pkg", symbol: "Names" },
        ],
      },
    });
    try {
      const r1 = await snib.evaluate(invariant({
        name: "missing-go-1",
        claim: "Missing go fails closed.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      const r2 = await snib.evaluate(invariant({
        name: "missing-go-2",
        claim: "Missing go fails closed on second rule too.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.strings("pkg", "Names");
        },
      }));
      assert.equal(r1.passed, false);
      assert.equal(r2.passed, false);
      assert.ok(r1.findings.some((f) => f.kind === "error" && /Go toolchain/i.test(f.message)));
      assert.ok(r2.findings.some((f) => f.kind === "error" && /Go toolchain/i.test(f.message)));
      assert.equal(spawns, 1, "expected cached failure with 1 attempt");
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      fs.rmSync(emptyBin, { recursive: true, force: true });
      repo.cleanup();
    }
  });

  it("fails closed on release version mismatch", async () => {
    const repo = makeMinimalRepo();
    _setGoRunnerOverrideForTest({
      command: process.execPath,
      args: ["-e", `process.stdout.write(JSON.stringify({release:"0.3.0",results:[]})+"\\n");`],
    });
    const snib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const res = await snib.evaluate(invariant({
        name: "version-mismatch",
        claim: "Release mismatch fails closed.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      assert.equal(res.passed, false);
      assert.ok(
        res.findings.some(
          (f) => f.kind === "error" && f.message.includes("release mismatch") && f.message.includes("github.com/paintedwolf-ai/snib"),
        ),
      );
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      repo.cleanup();
    }
  });

  it("fails closed on nonzero exit", async () => {
    const repo = makeMinimalRepo();
    _setGoRunnerOverrideForTest({
      command: process.execPath,
      args: ["-e", `process.stderr.write("compile error\\n"); process.exit(2);`],
    });
    const snib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const res = await snib.evaluate(invariant({
        name: "nonzero-exit",
        claim: "Nonzero exit fails closed.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      assert.equal(res.passed, false);
      assert.ok(res.findings.some((f) => f.kind === "error" && f.message.includes("compile error")));
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      repo.cleanup();
    }
  });

  it("fails closed on garbage output", async () => {
    const repo = makeMinimalRepo();
    _setGoRunnerOverrideForTest({
      command: process.execPath,
      args: ["-e", `process.stdout.write("not json\\n");`],
    });
    const snib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const res = await snib.evaluate(invariant({
        name: "garbage-output",
        claim: "Garbage output fails closed.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      assert.equal(res.passed, false);
      assert.ok(res.findings.some((f) => f.kind === "error" && f.message.includes("invalid JSON")));
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      repo.cleanup();
    }
  });

  it("fails closed on timeout", async () => {
    const repo = makeMinimalRepo();
    _setGoRunnerOverrideForTest({
      command: process.execPath,
      args: ["-e", `setTimeout(() => {}, 60000);`],
      timeoutMs: 150,
    });
    const snib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const res = await snib.evaluate(invariant({
        name: "timeout",
        claim: "Timeout fails closed.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      assert.equal(res.passed, false);
      assert.ok(res.findings.some((f) => f.kind === "error" && f.message.includes("timed out")));
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      repo.cleanup();
    }
  });

  it("Session.close() cancels and awaits an active slow exporter", async () => {
    const repo = makeMinimalRepo();
    _setGoRunnerOverrideForTest({
      command: process.execPath,
      args: ["-e", `setTimeout(() => {}, 60000);`],
      timeoutMs: 30_000,
    });
    const snib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const evalPromise = snib.evaluate(invariant({
        name: "cancel-on-close",
        claim: "Closing session cancels active exporter.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      await new Promise((r) => setTimeout(r, 80));
      const startClose = Date.now();
      await snib.close();
      const closeElapsed = Date.now() - startClose;
      assert.ok(closeElapsed < 5000, `close() should cancel promptly, took ${closeElapsed}ms`);
      const res = await evalPromise;
      assert.equal(res.passed, false);
      assert.ok(res.findings.some((f) => f.kind === "error" && f.message.includes("closed")));
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      repo.cleanup();
    }
  });

  it("fails closed when r.go is not awaited (unobserved async op)", async () => {
    const repo = makeMinimalRepo();
    _setGoRunnerOverrideForTest({
      command: process.execPath,
      args: [
        "-e",
        `process.stdout.write(JSON.stringify({release:"0.4.0",results:[{id:"q0",items:[{key:"a",file:"pkg/vocab.go",line:1,column:1,derived:false}]}]})+"\\n");`,
      ],
    });
    const snib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const res = await snib.evaluate(invariant({
        name: "unawaited-go",
        claim: "Unobserved r.go call fails closed.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          void r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      assert.equal(res.passed, false);
      assert.ok(res.findings.some((f) => f.kind === "error" && f.message.includes("go.stringConstants")));
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      repo.cleanup();
    }
  });

  it("malformed sibling in batch poisons the entire batch", async () => {
    const repo = makeMinimalRepo();
    _setGoRunnerOverrideForTest({
      command: process.execPath,
      args: [
        "-e",
        `process.stdout.write(JSON.stringify({release:"0.4.0",results:[{id:"q0",items:[{key:"a",file:"pkg/vocab.go",line:1,column:1,derived:false}]},{id:"q1",items:[{key:"b",file:"pkg/vocab.go",line:1,column:1}]}]})+"\\n");`,
      ],
    });
    const snib = await open({
      root: repo.dir,
      go: {
        module: ".",
        queries: [
          { kind: "string_constants", pkg: "pkg", type: "Trigger", projection: "value" },
          { kind: "strings", pkg: "pkg", symbol: "Names" },
        ],
      },
    });
    try {
      const res0 = await snib.evaluate(invariant({
        name: "poisoned-q0",
        claim: "Malformed sibling poisons entire batch.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      assert.equal(res0.passed, false);
      assert.ok(res0.findings.some((f) => f.kind === "error" && f.message.includes("malformed item")));
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      repo.cleanup();
    }
  });

  it("rejects unpaired surrogate escapes, duplicate JSON keys, and case-alias keys", async () => {
    const badPayloads = [
      {
        name: "lone-surrogate-response",
        raw: `{"release":"0.4.0","results":[{"id":"q0","items":[{"key":"\\uD800","file":"pkg/vocab.go","line":1,"column":1,"derived":false}]}]}`,
      },
      {
        name: "dup-id-key",
        raw: `{"release":"0.4.0","results":[{"id":"q0","id":"q0","items":[{"key":"a","file":"pkg/vocab.go","line":1,"column":1,"derived":false}]}]}`,
      },
      {
        name: "dup-items-key",
        raw: `{"release":"0.4.0","results":[{"id":"q0","items":[],"items":[{"key":"a","file":"pkg/vocab.go","line":1,"column":1,"derived":false}]}]}`,
      },
      {
        name: "case-alias-ID",
        raw: `{"release":"0.4.0","results":[{"ID":"q0","items":[{"key":"a","file":"pkg/vocab.go","line":1,"column":1,"derived":false}]}]}`,
      },
      {
        name: "case-alias-Items",
        raw: `{"release":"0.4.0","results":[{"id":"q0","Items":[{"key":"a","file":"pkg/vocab.go","line":1,"column":1,"derived":false}]}]}`,
      },
    ];
    for (const tc of badPayloads) {
      const repo = makeMinimalRepo();
      _setGoRunnerOverrideForTest({
        command: process.execPath,
        args: ["-e", `process.stdout.write(${JSON.stringify(tc.raw + "\n")});`],
      });
      const snib = await open({ root: repo.dir, go: { module: "." } });
      try {
        const res = await snib.evaluate(invariant({
          name: tc.name,
          claim: "Malformed wire JSON fails closed.",
          anchors: ["pkg/vocab.go"],
          async check(r) {
            await r.go.stringConstants("pkg", "Trigger", "value");
          },
        }));
        assert.equal(res.passed, false, `${tc.name} must fail`);
        assert.ok(res.findings.some((f) => f.kind === "error"), `${tc.name} must produce error`);
      } finally {
        _setGoRunnerOverrideForTest(undefined);
        await snib.close();
        repo.cleanup();
      }
    }
  });

  it("rejects lone surrogate in query strings before launch while keeping literal U+FFFD distinct", async () => {
    const repo = makeMinimalRepo();
    let spawns = 0;
    _setGoRunnerOverrideForTest({
      command: process.execPath,
      args: [
        "-e",
        `process.stdout.write(JSON.stringify({release:"0.4.0",results:[{id:"q0",items:[{key:"ok",file:"pkg/vocab.go",line:1,column:1,derived:false}]}]})+"\\n");`,
      ],
      onSpawn: () => { spawns++; },
    });
    const badSnib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const badRes = await badSnib.evaluate(invariant({
        name: "lone-surrogate-query",
        claim: "Lone surrogate in query string fails before launch.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.arrayKeys("pkg", "Registry", "\uD800", "value");
        },
      }));
      assert.equal(badRes.passed, false);
      assert.equal(spawns, 0, "must fail before spawning process");
    } finally {
      await badSnib.close();
    }

    const okSnib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const okRes = await okSnib.evaluate(invariant({
        name: "ufffd-query-control",
        claim: "Literal U+FFFD in query string is distinct and allowed.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          const items = await r.go.arrayKeys("pkg", "Registry", "\uFFFD", "value");
          r.unique("u", { name: "items", items });
        },
      }));
      assert.equal(okRes.passed, true);
      assert.equal(spawns, 1);
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await okSnib.close();
      repo.cleanup();
    }
  });
});
