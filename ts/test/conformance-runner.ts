import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import {
  invariant,
  open,
  type Finding,
  type GoProjection,
  type GoQuery,
  type Item,
  type Side,
} from "../src/index.js";

export type TsConformanceMode = "ts_alone" | "ts_with_go";

interface ConformanceExemption {
  readonly call: string;
  readonly finding: string;
  readonly key: string;
  readonly reason: string;
}

interface ConformanceQuery {
  readonly kind: string;
  readonly file?: string;
  readonly path?: string;
  readonly segments?: readonly string[];
  readonly pkg?: string;
  readonly type?: string;
  readonly symbol?: string;
  readonly field?: string;
  readonly projection?: GoProjection;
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
  readonly go_module?: string;
  readonly ts_project_dir?: string;
  readonly tsconfig?: string;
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

const VALID_QUERIES = new Set([
  "data_values",
  "data_keys",
  "go_string_constants",
  "go_array_keys",
  "go_map_keys",
  "go_strings",
  "ts_string_union",
  "ts_array_keys",
  "ts_string_array",
  "ts_object_keys",
]);

function validateConformanceCase(
  caseName: string,
  tc: ConformanceCase,
  want: ConformanceExpect,
): readonly ConformanceFinding[] {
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

function findRepoRoot(): string {
  let dir = path.dirname(fileURLToPath(import.meta.url));
  for (let i = 0; i < 6; i++) {
    const candidate = path.join(dir, "conformance");
    if (fs.existsSync(candidate) && fs.statSync(candidate).isDirectory()) {
      return dir;
    }
    dir = path.dirname(dir);
  }
  throw new Error("could not locate repository root containing conformance/");
}

function isGoQuery(kind: string): boolean {
  return kind.startsWith("go_");
}

function toGoQuery(q: ConformanceQuery): GoQuery {
  switch (q.kind) {
    case "go_string_constants":
      return {
        kind: "string_constants",
        pkg: q.pkg ?? "",
        type: q.type ?? "",
        projection: q.projection ?? "value",
      };
    case "go_array_keys":
      return {
        kind: "array_keys",
        pkg: q.pkg ?? "",
        symbol: q.symbol ?? "",
        field: q.field ?? "",
        projection: q.projection ?? "value",
      };
    case "go_map_keys":
      return {
        kind: "map_keys",
        pkg: q.pkg ?? "",
        symbol: q.symbol ?? "",
        projection: q.projection ?? "value",
      };
    case "go_strings":
      return {
        kind: "strings",
        pkg: q.pkg ?? "",
        symbol: q.symbol ?? "",
      };
    default:
      throw new Error(`unexpected Go query kind: ${q.kind}`);
  }
}

function copyFixtureWithSnibReplace(
  srcRepo: string,
  goModuleRel: string,
  snibRoot: string,
): { readonly dir: string; readonly cleanup: () => void } {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "snib-conf-go-"));
  fs.cpSync(srcRepo, tmp, { recursive: true });
  const modDir = goModuleRel && goModuleRel !== "." ? path.join(tmp, goModuleRel) : tmp;
  const goModPath = path.join(modDir, "go.mod");
  if (fs.existsSync(goModPath)) {
    const original = fs.readFileSync(goModPath, "utf8");
    const rewritten = original.replace(
      /replace github\.com\/paintedwolf-ai\/snib => [^\r\n]+/,
      `replace github.com/paintedwolf-ai/snib => ${snibRoot}`,
    );
    fs.writeFileSync(goModPath, rewritten, "utf8");
  }
  return {
    dir: tmp,
    cleanup: () => fs.rmSync(tmp, { recursive: true, force: true }),
  };
}

/**
 * Single authoritative TypeScript conformance runner for Mode 2 (TS alone) and
 * Mode 4 (TS with Go facts). Every case in conformance/ is parsed and schema-
 * validated before mode selection.
 */
export function runConformanceSuite(mode: TsConformanceMode): void {
  const repoRoot = findRepoRoot();
  const confRoot = path.join(repoRoot, "conformance");
  const caseDirs = fs
    .readdirSync(confRoot, { withFileTypes: true })
    .filter((d) => d.isDirectory())
    .map((d) => d.name)
    .sort();

  const label =
    mode === "ts_alone"
      ? "conformance suite (Mode 2: TypeScript alone)"
      : "conformance suite (Mode 4: TypeScript with Go facts)";

  describe(label, () => {
    const loadedCases = caseDirs.map((caseName) => {
      const caseDir = path.join(confRoot, caseName);
      const tc = JSON.parse(
        fs.readFileSync(path.join(caseDir, "case.json"), "utf8"),
      ) as ConformanceCase;
      const wantRaw = JSON.parse(
        fs.readFileSync(path.join(caseDir, "expect.json"), "utf8"),
      ) as ConformanceExpect;
      const wantFindings = validateConformanceCase(caseName, tc, wantRaw);
      const hasGo = tc.check.sides.some((s) => s.query && isGoQuery(s.query.kind));
      return { caseName, caseDir, tc, wantFindings, hasGo };
    });

    const selected = loadedCases.filter((c) => (mode === "ts_alone" ? !c.hasGo : c.hasGo));
    const excluded = loadedCases.length - selected.length;

    it(`loads and validates all ${loadedCases.length} cases (runs ${selected.length}, excludes ${excluded})`, () => {
      assert.ok(loadedCases.length > 0, "conformance directory must not be empty");
      assert.ok(selected.length > 0, `no conformance cases selected for ${mode}`);
    });

    for (const { caseName, caseDir, tc, wantFindings, hasGo } of selected) {
      it(caseName, async () => {
        const goQueries: GoQuery[] = [];
        for (const s of tc.check.sides) {
          if (s.query && isGoQuery(s.query.kind)) {
            goQueries.push(toGoQuery(s.query));
          }
        }

        const goModule = tc.go_module ?? ".";
        let repoDir = path.join(caseDir, "repo");
        let cleanup: (() => void) | undefined;
        if (hasGo) {
          const staged = copyFixtureWithSnibReplace(repoDir, goModule, repoRoot);
          repoDir = staged.dir;
          cleanup = staged.cleanup;
        }

        const tsDir = tc.ts_project_dir && tc.ts_project_dir !== "." ? tc.ts_project_dir : "";
        const tsconfigName = tc.tsconfig ?? "tsconfig.json";
        const tsconfigRel = tsDir ? path.posix.join(tsDir, tsconfigName) : tsconfigName;
        const hasTsconfig = fs.existsSync(path.join(repoDir, tsconfigRel));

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
                const q = s.query;
                switch (q.kind) {
                  case "data_values":
                    items = await r.data.values(
                      q.file ?? "",
                      q.segments && q.segments.length > 0 ? q.segments : (q.path ?? ""),
                    );
                    break;
                  case "data_keys":
                    items = await r.data.keys(
                      q.file ?? "",
                      q.segments && q.segments.length > 0 ? q.segments : (q.path ?? ""),
                    );
                    break;
                  case "go_string_constants":
                    items = await r.go.stringConstants(
                      q.pkg ?? "",
                      q.type ?? "",
                      q.projection ?? "value",
                    );
                    break;
                  case "go_array_keys":
                    items = await r.go.arrayKeys(
                      q.pkg ?? "",
                      q.symbol ?? "",
                      q.field ?? "",
                      q.projection ?? "value",
                    );
                    break;
                  case "go_map_keys":
                    items = await r.go.mapKeys(
                      q.pkg ?? "",
                      q.symbol ?? "",
                      q.projection ?? "value",
                    );
                    break;
                  case "go_strings":
                    items = await r.go.strings(q.pkg ?? "", q.symbol ?? "");
                    break;
                  case "ts_string_union":
                    items = r.ts.stringUnion(q.file ?? "", q.symbol ?? "");
                    break;
                  case "ts_array_keys":
                    items = r.ts.arrayKeys(q.file ?? "", q.symbol ?? "", q.field ?? "");
                    break;
                  case "ts_string_array":
                    items = r.ts.stringArray(q.file ?? "", q.symbol ?? "");
                    break;
                  case "ts_object_keys":
                    items = r.ts.objectKeys(q.file ?? "", q.symbol ?? "");
                    break;
                  default:
                    throw new Error(`unexpected query kind "${q.kind}"`);
                }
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

        const session = await open({
          root: repoDir,
          ...(hasTsconfig ? { tsconfig: tsconfigRel } : {}),
          ...(hasGo ? { go: { module: goModule, queries: goQueries } } : {}),
        });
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
          cleanup?.();
        }
      });
    }
  });
}
