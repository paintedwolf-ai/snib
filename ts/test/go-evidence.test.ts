import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { _setGoRunnerOverrideForTest } from "../src/go-evidence.js";
import { invariant, open, type GoQuery } from "../src/index.js";

const expectNoGo = process.env["SNIB_EXPECT_NO_GO"] === "1";

const GO_SUM = `golang.org/x/mod v0.24.0 h1:ZfthKaKaT4NrhGVZHO1/WDTwGES4De8KtWO0SIbNJMU=
golang.org/x/mod v0.24.0/go.mod h1:IXM97Txy2VM4PJ3gI61r1YEk/gAj6zAHN3AdZt6S9Ww=
gopkg.in/check.v1 v0.0.0-20161208181325-20d25e280405 h1:yhCVgyC4o1eVCa2tZl7eS0r+SDo693bJlVdllGtEeKM=
gopkg.in/check.v1 v0.0.0-20161208181325-20d25e280405/go.mod h1:Co6ibVJAznAaIkqp8huTwlJQCZ016jof/cbN4VW5Yz0=
gopkg.in/yaml.v3 v3.0.1 h1:fxVm/GzAzEWqLHuvctI91KS9hhNmmWOoWu0XTYJS7CA=
gopkg.in/yaml.v3 v3.0.1/go.mod h1:K4uyk7z7BCEPqu6E+C64Yfv1cQ7kz7rIZviUmN+EgEM=
`;

function findSnibRoot(): string {
  let dir = path.dirname(fileURLToPath(import.meta.url));
  for (let i = 0; i < 6; i++) {
    if (fs.existsSync(path.join(dir, "go.mod")) && fs.existsSync(path.join(dir, "cmd", "snib-facts"))) {
      return dir;
    }
    dir = path.dirname(dir);
  }
  throw new Error("could not locate snib repository root");
}

function makeGoRepo(withSnibDep: boolean): { dir: string; cleanup: () => void } {
  const snibRoot = findSnibRoot();
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "snib-go-ev-"));
  const goMod = withSnibDep
    ? `module example.org/app

go 1.23.0

require github.com/paintedwolf-ai/snib v0.4.0

require golang.org/x/mod v0.24.0 // indirect

replace github.com/paintedwolf-ai/snib => ${snibRoot}
`
    : `module example.org/app

go 1.23.0
`;

  fs.mkdirSync(path.join(dir, "pkg"), { recursive: true });
  fs.writeFileSync(path.join(dir, "go.mod"), goMod, "utf8");
  if (withSnibDep) {
    fs.writeFileSync(path.join(dir, "go.sum"), GO_SUM, "utf8");
  }
  fs.writeFileSync(
    path.join(dir, "pkg", "vocab.go"),
    `package pkg

type Trigger string

const (
\tTriggerMessage Trigger = "message"
\tTriggerDone    Trigger = "done"
)

type Entry struct{ ID Trigger }

var Registry = []Entry{
\t{ID: TriggerMessage},
\t{ID: TriggerDone},
}

var Handlers = map[Trigger]int{
\tTriggerMessage: 1,
\tTriggerDone:    2,
}

var Names = []string{"alpha", "beta"}

var Bad = []Entry{{"unkeyed"}}
`,
    "utf8",
  );
  return {
    dir,
    cleanup: () => fs.rmSync(dir, { recursive: true, force: true }),
  };
}

describe("r.go failure cases (always run, no go required)", () => {
  it("fails closed when go is absent from PATH and caches the failure", async () => {
    const repo = makeGoRepo(true);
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
      assert.equal(spawns, 1, "expected cached failure with 1 spawn");
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      fs.rmSync(emptyBin, { recursive: true, force: true });
      repo.cleanup();
    }
  });

  it("fails closed on release version mismatch", async () => {
    const repo = makeGoRepo(true);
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
        `unexpected findings: ${JSON.stringify(res.findings)}`,
      );
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      repo.cleanup();
    }
  });

  it("fails closed on nonzero exit", async () => {
    const repo = makeGoRepo(true);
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
    const repo = makeGoRepo(true);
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
    const repo = makeGoRepo(true);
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

  it("fails closed when r.go is not awaited (unobserved async op)", async () => {
    const repo = makeGoRepo(true);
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

  it("malformed sibling in batch poisons the entire batch (including bad derived or empty item)", async () => {
    const repo = makeGoRepo(true);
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

  it("rejects unpaired surrogate escapes in snib-facts output", async () => {
    const repo = makeGoRepo(true);
    _setGoRunnerOverrideForTest({
      command: process.execPath,
      args: [
        "-e",
        `process.stdout.write('{"release":"0.4.0","results":[{"id":"q0","items":[{"key":"\\\\uD800","file":"pkg/vocab.go","line":1,"column":1,"derived":false}]}]}\\n');`,
      ],
    });
    const snib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const res = await snib.evaluate(invariant({
        name: "lone-surrogate",
        claim: "Unpaired surrogate fails closed.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      assert.equal(res.passed, false);
      assert.ok(res.findings.some((f) => f.kind === "error" && f.message.includes("surrogate")));
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      repo.cleanup();
    }
  });
});

describe("r.go integration, missing snib dep, immutable batch, and single-process proof", () => {
  if (expectNoGo) {
    return;
  }

  it("fails closed when go.mod does not require snib", async () => {
    const repo = makeGoRepo(false);
    const snib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const res = await snib.evaluate(invariant({
        name: "missing-snib-dep",
        claim: "Missing snib dependency in go.mod fails closed.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      assert.equal(res.passed, false);
      assert.ok(
        res.findings.some(
          (f) => f.kind === "error" && f.message.includes("github.com/paintedwolf-ai/snib"),
        ),
        `expected install guidance naming snib, got: ${JSON.stringify(res.findings)}`,
      );
    } finally {
      await snib.close();
      repo.cleanup();
    }
  });

  it("runs exactly 1 snib-facts process across concurrent rules, isolates per-query findings, and rejects undeclared queries", async () => {
    const repo = makeGoRepo(true);
    let spawns = 0;
    _setGoRunnerOverrideForTest({
      onSpawn: () => { spawns++; },
    });

    const queries: GoQuery[] = [
      { kind: "string_constants", pkg: "pkg", type: "Trigger", projection: "value" },
      { kind: "array_keys", pkg: "pkg", symbol: "Registry", field: "ID", projection: "value" },
      { kind: "map_keys", pkg: "pkg", symbol: "Handlers", projection: "value" },
      { kind: "strings", pkg: "pkg", symbol: "Names" },
      { kind: "array_keys", pkg: "pkg", symbol: "Bad", field: "ID", projection: "value" },
    ];
    const snib = await open({ root: repo.dir, go: { module: ".", queries } });
    // Mutate caller's array after open() to verify snapshot immutability.
    queries.push({ kind: "strings", pkg: "pkg", symbol: "MutatedLater" });

    try {
      const rule1 = invariant({
        name: "concurrent-1",
        claim: "StringConstants matches ArrayKeys.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          const [a, b] = await Promise.all([
            r.go.stringConstants("pkg", "Trigger", "value"),
            r.go.arrayKeys("pkg", "Registry", "ID", "value"),
          ]);
          r.exactCoverage("c", { name: "a", items: a }, { name: "b", items: b });
        },
      });
      const rule2 = invariant({
        name: "concurrent-2",
        claim: "StringConstants matches MapKeys.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          const [a, b] = await Promise.all([
            r.go.stringConstants("pkg", "Trigger", "value"),
            r.go.mapKeys("pkg", "Handlers", "value"),
          ]);
          r.exactCoverage("c", { name: "a", items: a }, { name: "b", items: b });
        },
      });
      const rule3 = invariant({
        name: "concurrent-3",
        claim: "Strings are unique.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          r.unique("u", { name: "names", items: await r.go.strings("pkg", "Names") });
        },
      });

      const results = await Promise.all([
        snib.evaluate(rule1),
        snib.evaluate(rule2),
        snib.evaluate(rule3),
        snib.evaluate(rule1),
      ]);
      for (const r of results) {
        assert.equal(r.passed, true, `expected pass, got ${JSON.stringify(r.findings)}`);
      }

      // Per-query unresolved finding only affects its requester.
      const badRes = await snib.evaluate(invariant({
        name: "bad-query",
        claim: "Unresolved Go query only affects its requester.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          r.unique("u", { name: "bad", items: await r.go.arrayKeys("pkg", "Bad", "ID", "value") });
        },
      }));
      assert.equal(badRes.passed, false);
      assert.equal(badRes.findings.length, 1);
      assert.equal(badRes.findings[0]!.kind, "unresolved");

      // Undeclared query (including the one pushed after open()) fails without spawning.
      const undeclaredRes = await snib.evaluate(invariant({
        name: "undeclared",
        claim: "Undeclared Go query fails without launching another process.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.strings("pkg", "MutatedLater");
        },
      }));
      assert.equal(undeclaredRes.passed, false);
      assert.ok(undeclaredRes.findings.some((f) => f.kind === "error" && f.message.includes("undeclared")));

      assert.equal(spawns, 1, `expected exactly 1 snib-facts spawn, got ${spawns}`);
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      repo.cleanup();
    }
  });
});
