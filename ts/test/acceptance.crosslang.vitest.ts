import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { invariant, open, type Exemption, type GoQuery } from "../src/index.js";

const GO_SUM = `golang.org/x/mod v0.24.0 h1:ZfthKaKaT4NrhGVZHO1/WDTwGES4De8KtWO0SIbNJMU=
golang.org/x/mod v0.24.0/go.mod h1:IXM97Txy2VM4PJ3gI61r1YEk/gAj6zAHN3AdZt6S9Ww=
gopkg.in/check.v1 v0.0.0-20161208181325-20d25e280405 h1:yhCVgyC4o1eVCa2tZl7eS0r+SDo693bJlVdllGtEeKM=
gopkg.in/check.v1 v0.0.0-20161208181325-20d25e280405/go.mod h1:Co6ibVJAznAaIkqp8huTwlJQCZ016jof/cbN4VW5Yz0=
gopkg.in/yaml.v3 v3.0.1 h1:fxVm/GzAzEWqLHuvctI91KS9hhNmmWOoWu0XTYJS7CA=
gopkg.in/yaml.v3 v3.0.1/go.mod h1:K4uyk7z7BCEPqu6E+C64Yfv1cQ7kz7rIZviUmN+EgEM=
`;

const TSCONFIG = JSON.stringify(
  {
    compilerOptions: {
      target: "ES2022",
      module: "NodeNext",
      moduleResolution: "NodeNext",
      strict: true,
      noEmit: true,
    },
    include: ["src/**/*.ts"],
  },
  null,
  2,
);

const GO_COMPLETE = `package wait

type Trigger string

const (
\tTriggerMessage Trigger = "message"
\tTriggerTimer   Trigger = "timer"
\tTriggerDone    Trigger = "done"
)
`;

const GO_NO_TIMER = `package wait

type Trigger string

const (
\tTriggerMessage Trigger = "message"
\tTriggerDone    Trigger = "done"
)
`;

const TS_COMPLETE = `export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "timer", label: "Timer" },
  { id: "done", label: "Finished" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
`;

const TS_MISSING_TIMER = `export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "done", label: "Finished" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
`;

const TS_EXTRA_GHOST = `export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "timer", label: "Timer" },
  { id: "done", label: "Finished" },
  { id: "ghost", label: "Ghost" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
`;

const TS_REPEATED_TIMER = `export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "timer", label: "Timer" },
  { id: "done", label: "Finished" },
  { id: "timer", label: "Timer duplicate" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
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

function makeAcceptanceRepo(goSrc: string, tsSrc: string): { dir: string; cleanup: () => void } {
  const snibRoot = findSnibRoot();
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "snib-acceptance-vitest-"));
  const goMod = `module example.org/waitapp

go 1.23.0

require github.com/paintedwolf-ai/snib v0.4.0

require golang.org/x/mod v0.24.0 // indirect

replace github.com/paintedwolf-ai/snib => ${snibRoot}
`;

  const files: Record<string, string> = {
    "server/go.mod": goMod,
    "server/go.sum": GO_SUM,
    "server/internal/wait/trigger.go": goSrc,
    "web/tsconfig.json": TSCONFIG,
    "web/src/wait/triggers.ts": tsSrc,
  };
  for (const [rel, content] of Object.entries(files)) {
    const abs = path.join(dir, rel);
    fs.mkdirSync(path.dirname(abs), { recursive: true });
    fs.writeFileSync(abs, content, "utf8");
  }
  return {
    dir,
    cleanup: () => fs.rmSync(dir, { recursive: true, force: true }),
  };
}

const goQueries: readonly GoQuery[] = [
  { kind: "string_constants", pkg: "internal/wait", type: "Trigger", projection: "value" },
];

const unionRule = invariant({
  name: "wait-triggers-union",
  claim: "The derived WaitTrigger union matches the Go Trigger constants.",
  anchors: ["server/internal/wait/trigger.go", "web/src/wait/triggers.ts"],
  async check(r) {
    r.equivalentSets(
      "union",
      { name: "triggers", items: await r.go.stringConstants("internal/wait", "Trigger", "value") },
      { name: "web_union", items: r.ts.stringUnion("web/src/wait/triggers.ts", "WaitTrigger") },
    );
  },
});

function makeRegistryRule(exempt?: readonly Exemption[]) {
  return invariant({
    name: "wait-triggers-presented",
    claim: "Each wait trigger has exactly one presentation entry in the web client, and the client lists no other.",
    anchors: ["server/internal/wait/trigger.go", "web/src/wait/triggers.ts"],
    ...(exempt ? { exempt } : {}),
    async check(r) {
      r.exactCoverage(
        "presentation",
        { name: "triggers", items: await r.go.stringConstants("internal/wait", "Trigger", "value") },
        { name: "presented", items: r.ts.arrayKeys("web/src/wait/triggers.ts", "TRIGGERS", "id") },
      );
    },
  });
}

describe("cross-language acceptance case in Vitest", () => {
  it("passes both claims on complete repository", async () => {
    const repo = makeAcceptanceRepo(GO_COMPLETE, TS_COMPLETE);
    const snib = await open({
      root: repo.dir,
      tsconfig: "web/tsconfig.json",
      go: { module: "server", queries: goQueries },
    });
    try {
      await snib.assert(unionRule);
      await snib.assert(makeRegistryRule());
    } finally {
      await snib.close();
      repo.cleanup();
    }
  });

  it("reports only_in_left / only_in_declared at Go constant when an array element is removed", async () => {
    const repo = makeAcceptanceRepo(GO_COMPLETE, TS_MISSING_TIMER);
    const snib = await open({
      root: repo.dir,
      tsconfig: "web/tsconfig.json",
      go: { module: "server", queries: goQueries },
    });
    try {
      const unionRes = await snib.evaluate(unionRule);
      expect(unionRes.passed).toBe(false);
      expect(unionRes.findings).toHaveLength(1);
      expect(unionRes.findings[0]).toMatchObject({
        kind: "violation",
        call: "union",
        finding: "only_in_left",
        key: "timer",
        file: "server/internal/wait/trigger.go",
        line: 7,
        column: 2,
      });

      const regRes = await snib.evaluate(makeRegistryRule());
      expect(regRes.passed).toBe(false);
      expect(regRes.findings).toHaveLength(1);
      expect(regRes.findings[0]).toMatchObject({
        kind: "violation",
        call: "presentation",
        finding: "only_in_declared",
        key: "timer",
        file: "server/internal/wait/trigger.go",
        line: 7,
        column: 2,
      });
    } finally {
      await snib.close();
      repo.cleanup();
    }
  });

  it("reports only_in_right at alias and only_in_registered at TS element when an element is added", async () => {
    const repo = makeAcceptanceRepo(GO_COMPLETE, TS_EXTRA_GHOST);
    const snib = await open({
      root: repo.dir,
      tsconfig: "web/tsconfig.json",
      go: { module: "server", queries: goQueries },
    });
    try {
      const unionRes = await snib.evaluate(unionRule);
      expect(unionRes.passed).toBe(false);
      expect(unionRes.findings).toHaveLength(1);
      expect(unionRes.findings[0]).toMatchObject({
        kind: "violation",
        call: "union",
        finding: "only_in_right",
        key: "ghost",
        file: "web/src/wait/triggers.ts",
        line: 8,
        column: 13,
      });

      const regRes = await snib.evaluate(makeRegistryRule());
      expect(regRes.passed).toBe(false);
      expect(regRes.findings).toHaveLength(1);
      expect(regRes.findings[0]).toMatchObject({
        kind: "violation",
        call: "presentation",
        finding: "only_in_registered",
        key: "ghost",
        file: "web/src/wait/triggers.ts",
        line: 5,
        column: 9,
      });
    } finally {
      await snib.close();
      repo.cleanup();
    }
  });

  it("repeated registry row passes derived union and fails ExactCoverage with duplicate_in_registered", async () => {
    const repo = makeAcceptanceRepo(GO_COMPLETE, TS_REPEATED_TIMER);
    const snib = await open({
      root: repo.dir,
      tsconfig: "web/tsconfig.json",
      go: { module: "server", queries: goQueries },
    });
    try {
      // Derived typeof union merges duplicates so EquivalentSets passes.
      await snib.assert(unionRule);

      // Registry ArrayKeys preserves multiplicity so ExactCoverage reports duplicate_in_registered
      // at the second occurrence with the first occurrence as supporting evidence.
      const regRes = await snib.evaluate(makeRegistryRule());
      expect(regRes.passed).toBe(false);
      expect(regRes.findings).toHaveLength(1);
      expect(regRes.findings[0]).toMatchObject({
        kind: "violation",
        call: "presentation",
        finding: "duplicate_in_registered",
        key: "timer",
        file: "web/src/wait/triggers.ts",
        line: 5,
        column: 9,
        evidence: [{ file: "web/src/wait/triggers.ts", line: 3, column: 9 }],
      });
    } finally {
      await snib.close();
      repo.cleanup();
    }
  });

  it("exempting one direction passes forward discrepancy and still fails reverse discrepancy", async () => {
    const exempt: readonly Exemption[] = [
      {
        call: "presentation",
        finding: "only_in_declared",
        key: "timer",
        reason: "Timer is host-only.",
      },
    ];

    const forward = makeAcceptanceRepo(GO_COMPLETE, TS_MISSING_TIMER);
    const forwardSnib = await open({
      root: forward.dir,
      tsconfig: "web/tsconfig.json",
      go: { module: "server", queries: goQueries },
    });
    try {
      await forwardSnib.assert(makeRegistryRule(exempt));
    } finally {
      await forwardSnib.close();
      forward.cleanup();
    }

    const reverse = makeAcceptanceRepo(GO_NO_TIMER, TS_COMPLETE);
    const reverseSnib = await open({
      root: reverse.dir,
      tsconfig: "web/tsconfig.json",
      go: { module: "server", queries: goQueries },
    });
    try {
      const res = await reverseSnib.evaluate(makeRegistryRule(exempt));
      expect(res.passed).toBe(false);
      expect(res.findings.some((f) =>
        f.kind === "violation" &&
        f.call === "presentation" &&
        f.finding === "only_in_registered" &&
        f.key === "timer" &&
        f.file === "web/src/wait/triggers.ts" &&
        f.line === 3 &&
        f.column === 9,
      )).toBe(true);
      expect(res.findings.some((f) =>
        f.kind === "stale_exemption" &&
        f.call === "presentation" &&
        f.finding === "only_in_declared" &&
        f.key === "timer",
      )).toBe(true);
    } finally {
      await reverseSnib.close();
      reverse.cleanup();
    }
  });
});
