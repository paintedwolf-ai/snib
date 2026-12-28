import { execFileSync } from "node:child_process";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { _setGoRunnerOverrideForTest } from "../src/go-evidence.js";
import { invariant, open, type GoQuery } from "../src/index.js";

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

function makeGoMod(snibVersion: string | null, snibRoot: string): string {
  if (snibVersion === null) {
    return "module example.org/app\n\ngo 1.23.0\n";
  }
  return `module example.org/app

go 1.23.0

require github.com/paintedwolf-ai/snib ${snibVersion}

require golang.org/x/mod v0.24.0 // indirect

replace github.com/paintedwolf-ai/snib => ${snibRoot}
`;
}

function makeGoRepo(snibVersion: string | null = "v0.4.0"): { dir: string; cleanup: () => void } {
  const snibRoot = findSnibRoot();
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "snib-go-crosslang-"));
  fs.mkdirSync(path.join(dir, "pkg"), { recursive: true });
  fs.writeFileSync(path.join(dir, "go.mod"), makeGoMod(snibVersion, snibRoot), "utf8");
  if (snibVersion !== null) {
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
var EmptyNames = []string{}

var Bad = []Entry{{"unkeyed"}}
`,
    "utf8",
  );
  return {
    dir,
    cleanup: () => fs.rmSync(dir, { recursive: true, force: true }),
  };
}

function makeCountingGoWrapper(origPath: string): {
  readonly binDir: string;
  readonly countFile: string;
  readonly readLaunches: () => readonly string[];
  readonly cleanup: () => void;
} {
  const realGo = execFileSync("which", ["go"], { encoding: "utf8" }).trim();
  const binDir = fs.mkdtempSync(path.join(os.tmpdir(), "snib-go-wrap-"));
  const countFile = path.join(binDir, "launches.log");
  // Log full argv and restore original PATH before exec so descendant `go list`
  // inside cmd/snib-facts invokes real go directly, while every top-level `go`
  // launch from TypeScript (including any preflight) is captured here.
  const script = [
    "#!/bin/sh",
    `echo "$@" >> ${JSON.stringify(countFile)}`,
    `PATH=${JSON.stringify(origPath)} exec ${JSON.stringify(realGo)} "$@"`,
    "",
  ].join("\n");
  const wrapperPath = path.join(binDir, "go");
  fs.writeFileSync(wrapperPath, script, { mode: 0o755 });
  return {
    binDir,
    countFile,
    readLaunches: () => {
      if (!fs.existsSync(countFile)) return [];
      return fs.readFileSync(countFile, "utf8").trim().split("\n").filter(Boolean);
    },
    cleanup: () => fs.rmSync(binDir, { recursive: true, force: true }),
  };
}

describe("r.go cross-language integration (requires Go toolchain)", () => {
  it("fails closed when go.mod does not require snib", async () => {
    const repo = makeGoRepo(null);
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

  it("rejects go.mod requiring v0.3.0 even when local replace points to v0.4.0", async () => {
    const repo = makeGoRepo("v0.3.0");
    const snib = await open({ root: repo.dir, go: { module: "." } });
    try {
      const res = await snib.evaluate(invariant({
        name: "wrong-required-version",
        claim: "Local replace cannot mask mismatched required snib version in go.mod.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          await r.go.stringConstants("pkg", "Trigger", "value");
        },
      }));
      assert.equal(res.passed, false);
      assert.ok(
        res.findings.some(
          (f) => f.kind === "error" && f.message.includes("v0.3.0") && f.message.includes("v0.4.0"),
        ),
        `expected version mismatch error naming v0.3.0 and v0.4.0, got: ${JSON.stringify(res.findings)}`,
      );
    } finally {
      await snib.close();
      repo.cleanup();
    }
  });

  it("rejects active Go workspace (unset/auto/explicit GOWORK) before launching go, and passes when GOWORK=off", async () => {
    const repo = makeGoRepo("v0.4.0");
    const workFile = path.join(repo.dir, "go.work");
    fs.writeFileSync(workFile, "go 1.23.0\n\nuse .\n", "utf8");
    const baseEnv = { ...process.env };
    delete baseEnv["GOWORK"];

    try {
      for (const [label, goworkVal] of [
        ["unset", undefined],
        ["auto", "auto"],
        ["explicit-file", workFile],
      ] as const) {
        const env: NodeJS.ProcessEnv =
          goworkVal === undefined ? { ...baseEnv } : { ...baseEnv, GOWORK: goworkVal };
        _setGoRunnerOverrideForTest({ env });
        const snib = await open({ root: repo.dir, go: { module: "." } });
        try {
          const res = await snib.evaluate(invariant({
            name: `workspace-active-${label}`,
            claim: "Active Go workspace fails with actionable GOWORK=off diagnostic.",
            anchors: ["pkg/vocab.go"],
            async check(r) {
              await r.go.stringConstants("pkg", "Trigger", "value");
            },
          }));
          assert.equal(res.passed, false, `${label}: expected failure`);
          assert.ok(
            res.findings.some(
              (f) => f.kind === "error" && f.message.includes("GOWORK=off") && f.message.includes("workspace"),
            ),
            `${label}: expected workspace/GOWORK=off diagnostic, got: ${JSON.stringify(res.findings)}`,
          );
        } finally {
          await snib.close();
        }
      }

      // When GOWORK=off is explicitly set, the exact same standalone module passes.
      _setGoRunnerOverrideForTest({ env: { ...baseEnv, GOWORK: "off" } });
      const okSnib = await open({ root: repo.dir, go: { module: "." } });
      try {
        await okSnib.assert(invariant({
          name: "workspace-gowork-off",
          claim: "Setting GOWORK=off allows standalone go.mod export to succeed.",
          anchors: ["pkg/vocab.go"],
          async check(r) {
            const items = await r.go.stringConstants("pkg", "Trigger", "value");
            r.unique("u", { name: "triggers", items });
          },
        }));
      } finally {
        await okSnib.close();
      }
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      repo.cleanup();
    }
  });

  it("honors buildContext (goos: linux vs darwin) over platform-tagged constants", async () => {
    const snibRoot = findSnibRoot();
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), "snib-go-buildctx-"));
    try {
      fs.mkdirSync(path.join(dir, "pkg"), { recursive: true });
      fs.writeFileSync(path.join(dir, "go.mod"), makeGoMod("v0.4.0", snibRoot), "utf8");
      fs.writeFileSync(path.join(dir, "go.sum"), GO_SUM, "utf8");
      fs.writeFileSync(path.join(dir, "pkg", "common.go"), "package pkg\n\ntype Target string\n", "utf8");
      fs.writeFileSync(
        path.join(dir, "pkg", "linux.go"),
        "//go:build linux\n\npackage pkg\n\nconst PlatformTarget Target = \"linux_only\"\n",
        "utf8",
      );
      fs.writeFileSync(
        path.join(dir, "pkg", "darwin.go"),
        "//go:build darwin\n\npackage pkg\n\nconst PlatformTarget Target = \"darwin_only\"\n",
        "utf8",
      );

      for (const [goos, wantKey] of [
        ["linux", "linux_only"],
        ["darwin", "darwin_only"],
      ] as const) {
        const snib = await open({
          root: dir,
          go: { module: ".", buildContext: { goos, goarch: "amd64" } },
        });
        try {
          await snib.assert(invariant({
            name: `buildctx-${goos}`,
            claim: `buildContext selects ${goos} constants.`,
            anchors: ["pkg/common.go"],
            async check(r) {
              const items = await r.go.stringConstants("pkg", "Target", "value");
              r.exactCoverage(
                "plat",
                { name: "got", items },
                { name: "want", items: [{ key: wantKey, file: "pkg/common.go", line: 1, column: 1 }] },
              );
            },
          }));
        } finally {
          await snib.close();
        }
      }
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });

  it("preserves ambient GOFLAGS=-tags=enterprise when buildContext is omitted, and overrides it when buildContext is explicit {}", async () => {
    const snibRoot = findSnibRoot();
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), "snib-go-goflags-"));
    try {
      fs.mkdirSync(path.join(dir, "pkg"), { recursive: true });
      fs.writeFileSync(path.join(dir, "go.mod"), makeGoMod("v0.4.0", snibRoot), "utf8");
      fs.writeFileSync(path.join(dir, "go.sum"), GO_SUM, "utf8");
      fs.writeFileSync(
        path.join(dir, "pkg", "base.go"),
        "package pkg\n\ntype Feature string\n\nconst FeatureBase Feature = \"base\"\n",
        "utf8",
      );
      fs.writeFileSync(
        path.join(dir, "pkg", "enterprise.go"),
        "//go:build enterprise\n\npackage pkg\n\nconst FeatureEnt Feature = \"enterprise\"\n",
        "utf8",
      );

      _setGoRunnerOverrideForTest({
        env: { ...process.env, GOFLAGS: "-tags=enterprise" },
      });
      // 1. Omitted buildContext inherits ambient GOFLAGS=-tags=enterprise.
      const snibDefault = await open({ root: dir, go: { module: "." } });
      try {
        await snibDefault.assert(invariant({
          name: "ambient-goflags",
          claim: "Ambient GOFLAGS=-tags=enterprise is preserved when buildContext is omitted.",
          anchors: ["pkg/base.go"],
          async check(r) {
            const items = await r.go.stringConstants("pkg", "Feature", "value");
            r.exactCoverage(
              "feat",
              { name: "got", items },
              {
                name: "want",
                items: [
                  { key: "base", file: "pkg/base.go", line: 1, column: 1 },
                  { key: "enterprise", file: "pkg/enterprise.go", line: 1, column: 1 },
                ],
              },
            );
          },
        }));
      } finally {
        await snibDefault.close();
      }

      // 2. Explicit buildContext: { tags: [] } (and {}) overrides ambient GOFLAGS.
      for (const explicitCtx of [{}, { tags: [] }] as const) {
        const snibExplicit = await open({
          root: dir,
          go: { module: ".", buildContext: explicitCtx },
        });
        try {
          await snibExplicit.assert(invariant({
            name: "explicit-empty-buildctx",
            claim: "Explicit buildContext overrides ambient GOFLAGS=-tags=enterprise.",
            anchors: ["pkg/base.go"],
            async check(r) {
              const items = await r.go.stringConstants("pkg", "Feature", "value");
              r.exactCoverage(
                "feat",
                { name: "got", items },
                {
                  name: "want",
                  items: [{ key: "base", file: "pkg/base.go", line: 1, column: 1 }],
                },
              );
            },
          }));
        } finally {
          await snibExplicit.close();
        }
      }
      _setGoRunnerOverrideForTest(undefined);
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });

  it("preserves exact module path without trimming leading spaces (adjacent ' app' vs 'app')", async () => {
    const snibRoot = findSnibRoot();
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), "snib-go-space-"));
    try {
      for (const [sub, val] of [
        ["app", "trimmed_app"],
        [" app", "spaced_app"],
      ] as const) {
        fs.mkdirSync(path.join(dir, sub, "pkg"), { recursive: true });
        fs.writeFileSync(path.join(dir, sub, "go.mod"), makeGoMod("v0.4.0", snibRoot), "utf8");
        fs.writeFileSync(path.join(dir, sub, "go.sum"), GO_SUM, "utf8");
        fs.writeFileSync(
          path.join(dir, sub, "pkg", "v.go"),
          `package pkg\n\ntype Name string\n\nconst N Name = "${val}"\n`,
          "utf8",
        );
      }

      const snib = await open({ root: dir, go: { module: " app" } });
      try {
        await snib.assert(invariant({
          name: "spaced-module",
          claim: "Module path ' app' reads from ' app', never silently from 'app'.",
          anchors: [" app/pkg/v.go"],
          async check(r) {
            const items = await r.go.stringConstants("pkg", "Name", "value");
            r.exactCoverage(
              "n",
              { name: "got", items },
              { name: "want", items: [{ key: "spaced_app", file: " app/pkg/v.go", line: 5, column: 7 }] },
            );
          },
        }));
      } finally {
        await snib.close();
      }
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });

  it("handles allowed-empty Go collection alongside populated sibling in one batch and launches exactly 1 OS go process", async () => {
    const repo = makeGoRepo("v0.4.0");
    const origPath = process.env["PATH"] ?? "";
    const wrapper = makeCountingGoWrapper(origPath);
    _setGoRunnerOverrideForTest({
      env: { ...process.env, PATH: `${wrapper.binDir}${path.delimiter}${origPath}` },
    });

    const queries: GoQuery[] = [
      { kind: "string_constants", pkg: "pkg", type: "Trigger", projection: "value" },
      { kind: "array_keys", pkg: "pkg", symbol: "Registry", field: "ID", projection: "value" },
      { kind: "map_keys", pkg: "pkg", symbol: "Handlers", projection: "value" },
      { kind: "strings", pkg: "pkg", symbol: "Names" },
      { kind: "strings", pkg: "pkg", symbol: "EmptyNames" },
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
        claim: "Strings are unique and empty slice is accepted with allowEmptyReason.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          const [names, empty] = await Promise.all([
            r.go.strings("pkg", "Names"),
            r.go.strings("pkg", "EmptyNames"),
          ]);
          r.unique("u", { name: "names", items: names });
          r.subset(
            "sub",
            { name: "empty", items: empty, allowEmptyReason: "no deprecated names" },
            { name: "names", items: names },
          );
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

      const launches = wrapper.readLaunches();
      assert.equal(
        launches.length,
        1,
        `expected exactly 1 top-level OS go launch, got ${launches.length}: ${JSON.stringify(launches)}`,
      );
      assert.ok(
        launches[0]!.startsWith("run "),
        `expected single launch to be 'go run ...', got: ${launches[0]}`,
      );
    } finally {
      _setGoRunnerOverrideForTest(undefined);
      await snib.close();
      wrapper.cleanup();
      repo.cleanup();
    }
  });

  it("protects cached Go evidence from caller array and item mutation across rules", async () => {
    const repo = makeGoRepo("v0.4.0");
    const snib = await open({ root: repo.dir, go: { module: "." } });
    try {
      await snib.assert(invariant({
        name: "mutator-rule",
        claim: "Rule A mutates its returned items copy.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          const items = (await r.go.stringConstants("pkg", "Trigger", "value")) as unknown as Array<{ key: string }>;
          Object.assign(items[0]!, { key: "corrupted" });
          items.push({ key: "injected" });
        },
      }));

      await snib.assert(invariant({
        name: "observer-rule",
        claim: "Rule B sees unmodified cached Go evidence.",
        anchors: ["pkg/vocab.go"],
        async check(r) {
          const items = await r.go.stringConstants("pkg", "Trigger", "value");
          r.exactCoverage(
            "orig",
            { name: "got", items },
            {
              name: "want",
              items: [
                { key: "message", file: "pkg/vocab.go", line: 1, column: 1 },
                { key: "done", file: "pkg/vocab.go", line: 1, column: 1 },
              ],
            },
          );
        },
      }));
    } finally {
      await snib.close();
      repo.cleanup();
    }
  });

  it("rejects invalid UTF-8 Go string constants as unresolved while accepting valid UTF-8", async () => {
    const snibRoot = findSnibRoot();
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), "snib-go-utf8-"));
    try {
      fs.mkdirSync(path.join(dir, "pkg"), { recursive: true });
      fs.writeFileSync(path.join(dir, "go.mod"), makeGoMod("v0.4.0", snibRoot), "utf8");
      fs.writeFileSync(path.join(dir, "go.sum"), GO_SUM, "utf8");
      fs.writeFileSync(
        path.join(dir, "pkg", "v.go"),
        `package pkg

type Bad string
const BadVal Bad = "\\xff"

type Good string
const GoodVal Good = "café"
`,
        "utf8",
      );

      const snib = await open({
        root: dir,
        go: {
          module: ".",
          queries: [
            { kind: "string_constants", pkg: "pkg", type: "Bad", projection: "value" },
            { kind: "string_constants", pkg: "pkg", type: "Good", projection: "value" },
          ],
        },
      });
      try {
        const badRes = await snib.evaluate(invariant({
          name: "bad-utf8",
          claim: "Invalid UTF-8 constant is unresolved.",
          anchors: ["pkg/v.go"],
          async check(r) {
            r.unique("u", { name: "bad", items: await r.go.stringConstants("pkg", "Bad", "value") });
          },
        }));
        assert.equal(badRes.passed, false);
        assert.equal(badRes.findings.length, 1);
        assert.equal(badRes.findings[0]!.kind, "unresolved");
        assert.equal(badRes.findings[0]!.file, "pkg/v.go");
        assert.equal(badRes.findings[0]!.line, 4);

        await snib.assert(invariant({
          name: "good-utf8",
          claim: "Valid UTF-8 constant passes.",
          anchors: ["pkg/v.go"],
          async check(r) {
            const items = await r.go.stringConstants("pkg", "Good", "value");
            r.exactCoverage(
              "g",
              { name: "got", items },
              { name: "want", items: [{ key: "café", file: "pkg/v.go", line: 7, column: 7 }] },
            );
          },
        }));
      } finally {
        await snib.close();
      }
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });
});
