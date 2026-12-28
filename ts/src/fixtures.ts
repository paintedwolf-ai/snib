import fs from "node:fs";
import path from "node:path";
import { formatResult } from "./findings.js";
import { open } from "./session.js";
import type {
  ExpectViolationSpec,
  Finding,
  FixtureOptions,
  Invariant,
  Result,
} from "./types.js";
import { isBlank } from "./utf8.js";

const fixtureOriginByResult = new WeakMap<Result, Invariant>();

/**
 * Evaluates a rule against a fixture directory with all exemptions cleared.
 */
export async function fixture(
  rule: Invariant,
  dir: string,
  options?: FixtureOptions,
): Promise<Result> {
  const check = rule.check;
  const bareRule: Invariant = {
    name: rule.name,
    claim: rule.claim,
    anchors: Array.isArray(rule.anchors) ? [...rule.anchors] : rule.anchors,
    exempt: [],
    check:
      typeof check === "function"
        ? (run) => check.call(rule, run)
        : check,
  };
  const absDir = path.resolve(dir);
  const tsconfig =
    options?.tsconfig ??
    (fs.existsSync(path.join(absDir, "tsconfig.json")) ? "tsconfig.json" : undefined);
  const session = await open({
    root: absDir,
    ...(tsconfig !== undefined ? { tsconfig } : {}),
    ...(options?.go !== undefined ? { go: options.go } : {}),
  });
  try {
    const result = await session.evaluate(bareRule);
    fixtureOriginByResult.set(result, rule);
    return result;
  } finally {
    await session.close();
  }
}

/**
 * Asserts that `result` contains a violation matching `expected` and has no
 * non-violation failure findings (error, unresolved, missing_anchor, etc.).
 */
export function expectViolation(result: Result, expected: ExpectViolationSpec): Finding {
  const nonViolations = result.findings.filter((f) => f.kind !== "violation");
  if (nonViolations.length > 0) {
    throw new Error(
      `expected only violations, but rule "${result.rule}" produced non-violation findings:\n${formatResult(result)}`,
    );
  }

  const match = result.findings.find(
    (f) =>
      f.kind === "violation" &&
      f.call === expected.call &&
      f.finding === expected.finding &&
      f.key === expected.key &&
      f.file === expected.file &&
      f.line === expected.line &&
      (expected.column === undefined || f.column === expected.column),
  );
  if (!match) {
    const colPart = expected.column !== undefined ? `:${expected.column}` : "";
    throw new Error(
      `expected violation {call: "${expected.call}", finding: "${expected.finding}", key: "${expected.key}", site: "${expected.file}:${expected.line}${colPart}"}\nactual result:\n${formatResult(result)}`,
    );
  }
  return match;
}

/**
 * Asserts that every rule in `rules` has at least one fixture result in
 * `fixtures` that produces a sited violation (with no non-violation errors).
 */
export function enrolled(rules: readonly Invariant[], fixtures: readonly Result[]): void {
  if (rules.length === 0) {
    throw new Error("enrolled check requires at least one rule");
  }

  const seenNames = new Set<string>();
  const duplicates = new Set<string>();
  for (const r of rules) {
    if (typeof r.name !== "string" || isBlank(r.name)) {
      throw new Error("enrolled check requires every rule to have a nonblank name");
    }
    if (seenNames.has(r.name)) {
      duplicates.add(r.name);
    } else {
      seenNames.add(r.name);
    }
  }
  if (duplicates.size > 0) {
    throw new Error(
      `duplicate rule names in enrolled check: ${[...duplicates].join(", ")}`,
    );
  }

  const covered = new Set<Invariant>();
  for (const res of fixtures) {
    const origin = fixtureOriginByResult.get(res);
    if (!origin) continue;
    const hasNonViolation = res.findings.some((f) => f.kind !== "violation");
    if (hasNonViolation) continue;
    const hasSitedViolation = res.findings.some(
      (f) => f.kind === "violation" && f.file !== "" && f.line > 0,
    );
    if (hasSitedViolation) {
      covered.add(origin);
    }
  }

  const missing = rules.filter((r) => !covered.has(r)).map((r) => r.name);
  if (missing.length > 0) {
    throw new Error(
      `rules missing a violating fixture: ${missing.join(", ")}`,
    );
  }
}
