import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { invariant, open, type Finding, type Item, type Side } from "../src/index.js";

interface ConformanceExemption {
  readonly call: string;
  readonly finding: string;
  readonly key: string;
  readonly reason: string;
}

interface ConformanceQuery {
  readonly kind: string;
  readonly file: string;
  readonly path?: string;
  readonly segments?: readonly string[];
}

interface ConformanceSide {
  readonly name: string;
  readonly allow_empty_reason?: string;
  readonly query?: ConformanceQuery;
  readonly items?: readonly Item[];
}

interface ConformanceCase {
  readonly name: string;
  readonly claim: string;
  readonly anchors: readonly string[];
  readonly exempt?: readonly ConformanceExemption[];
  readonly check: {
    readonly kind: string;
    readonly call: string;
    readonly sides: readonly ConformanceSide[];
  };
}

interface ConformanceSite {
  readonly file: string;
  readonly line: number;
  readonly column: number;
}

interface ConformanceFinding {
  readonly kind: string;
  readonly rule: string;
  readonly call: string;
  readonly finding: string;
  readonly key: string;
  readonly file: string;
  readonly line: number;
  readonly column: number;
  readonly evidence?: readonly ConformanceSite[];
}

interface ConformanceExpect {
  readonly findings?: readonly ConformanceFinding[];
}

const VALID_CHECKS: Record<string, number> = {
  exact_coverage: 2,
  equivalent_sets: 2,
  subset: 2,
  unique: 1,
};

const VALID_QUERIES = new Set(["data_values", "data_keys"]);

function validateConformanceCase(caseName: string, tc: ConformanceCase, want: ConformanceExpect): readonly ConformanceFinding[] {
  assert.ok(
    Array.isArray(want.findings),
    `${caseName}: expect.json missing required "findings" array`,
  );
  const wantSides = VALID_CHECKS[tc.check?.kind];
  assert.ok(
    wantSides !== undefined,
    `${caseName}: case.json has unknown check kind "${tc.check?.kind}"`,
  );
  assert.equal(
    tc.check.sides.length,
    wantSides,
    `${caseName}: check "${tc.check.kind}" requires ${wantSides} side(s), got ${tc.check.sides.length}`,
  );
  for (let i = 0; i < tc.check.sides.length; i++) {
    const s = tc.check.sides[i]!;
    const hasQuery = s.query !== undefined;
    const hasItems = s.items !== undefined;
    assert.ok(
      hasQuery !== hasItems,
      `${caseName}: side[${i}] must specify exactly one of query or items`,
    );
    if (s.query) {
      assert.ok(
        VALID_QUERIES.has(s.query.kind),
        `${caseName}: side[${i}] has unknown query kind "${s.query.kind}"`,
      );
    }
  }
  return want.findings;
}

function stripMessage(f: Finding): ConformanceFinding {
  const base: ConformanceFinding = {
    kind: f.kind,
    rule: f.rule,
    call: f.call,
    finding: f.finding,
    key: f.key,
    file: f.file,
    line: f.line,
    column: f.column,
  };
  if (f.evidence && f.evidence.length > 0) {
    return {
      ...base,
      evidence: f.evidence.map((s) => ({ file: s.file, line: s.line, column: s.column })),
    };
  }
  return base;
}

function findConformanceRoot(): string {
  // Works from both ts/test/ (vitest) and ts/dist-test/test/ (node:test).
  let dir = path.dirname(fileURLToPath(import.meta.url));
  for (let i = 0; i < 6; i++) {
    const candidate = path.join(dir, "conformance");
    if (fs.existsSync(candidate) && fs.statSync(candidate).isDirectory()) {
      return candidate;
    }
    dir = path.dirname(dir);
  }
  throw new Error("could not locate conformance/ directory");
}

const confRoot = findConformanceRoot();
const caseDirs = fs
  .readdirSync(confRoot, { withFileTypes: true })
  .filter((d) => d.isDirectory())
  .map((d) => d.name)
  .sort();

describe("conformance suite", () => {
  it("loads conformance cases", () => {
    assert.ok(caseDirs.length > 0, "conformance directory must not be empty");
  });

  for (const caseName of caseDirs) {
    it(caseName, async () => {
      const caseDir = path.join(confRoot, caseName);
      const tc = JSON.parse(
        fs.readFileSync(path.join(caseDir, "case.json"), "utf8"),
      ) as ConformanceCase;
      if (
        tc.check.sides.some(
          (s) => s.query && s.query.kind !== "data_values" && s.query.kind !== "data_keys",
        )
      ) {
        return;
      }
      const wantRaw = JSON.parse(
        fs.readFileSync(path.join(caseDir, "expect.json"), "utf8"),
      ) as ConformanceExpect;

      const wantFindings = validateConformanceCase(caseName, tc, wantRaw);

      const rule = invariant({
        name: tc.name,
        claim: tc.claim,
        anchors: tc.anchors,
        ...(tc.exempt ? { exempt: tc.exempt } : {}),
        async check(r) {
          const sides: Side[] = [];
          for (const s of tc.check.sides) {
            let items: readonly Item[];
            if (s.query) {
              const pathArg =
                s.query.segments && s.query.segments.length > 0
                  ? s.query.segments
                  : (s.query.path ?? "");
              items =
                s.query.kind === "data_values"
                  ? await r.data.values(s.query.file, pathArg)
                  : await r.data.keys(s.query.file, pathArg);
            } else {
              items = s.items ?? [];
            }
            sides.push({
              name: s.name,
              items,
              ...(s.allow_empty_reason !== undefined
                ? { allowEmptyReason: s.allow_empty_reason }
                : {}),
            });
          }

          switch (tc.check.kind) {
            case "exact_coverage":
              r.exactCoverage(tc.check.call, sides[0]!, sides[1]!);
              break;
            case "equivalent_sets":
              r.equivalentSets(tc.check.call, sides[0]!, sides[1]!);
              break;
            case "subset":
              r.subset(tc.check.call, sides[0]!, sides[1]!);
              break;
            case "unique":
              r.unique(tc.check.call, sides[0]!);
              break;
          }
        },
      });

      const session = await open({ root: path.join(caseDir, "repo") });
      try {
        const res = await session.evaluate(rule);
        assert.equal(
          res.passed,
          wantFindings.length === 0,
          `${caseName}: res.passed=${res.passed}, want ${wantFindings.length === 0}`,
        );
        const got = res.findings.map(stripMessage);
        assert.deepEqual(got, wantFindings);
      } finally {
        await session.close();
      }
    });
  }
});
