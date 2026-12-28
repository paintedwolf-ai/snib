import fs from "node:fs";
import path from "node:path";
import ts from "typescript";
import { DataCache } from "./data-evidence.js";
import { isValidIdentifier, SnibAssertionError, sortFindings } from "./findings.js";
import { type CallbackOutcome, RunImpl } from "./run.js";
import { TsProject } from "./ts-evidence.js";
import type {
  Exemption,
  Finding,
  Invariant,
  Result,
  Session,
  SessionOptions,
} from "./types.js";
import { isBlank, normalizeCorpusRel } from "./utf8.js";

export function invariant(def: Invariant): Invariant {
  return def;
}

function isThenable(value: unknown): value is PromiseLike<unknown> {
  return (
    value != null &&
    (typeof value === "object" || typeof value === "function") &&
    typeof (value as { then?: unknown }).then === "function"
  );
}

function snapshotInvariant(rule: Invariant): Invariant {
  const anchors: readonly string[] = Array.isArray(rule.anchors)
    ? [...rule.anchors]
    : rule.anchors;
  const base: Invariant = {
    name: rule.name,
    claim: rule.claim,
    anchors,
    check: rule.check,
  };
  if (rule.exempt !== undefined) {
    const exempt: readonly Exemption[] = Array.isArray(rule.exempt)
      ? rule.exempt.map((ex) =>
          ex != null && typeof ex === "object"
            ? {
                call: ex.call,
                finding: ex.finding,
                key: ex.key,
                reason: ex.reason,
              }
            : ex,
        )
      : rule.exempt;
    return { ...base, exempt };
  }
  return base;
}

function validateRuleAndExemptions(rule: Invariant): Finding[] {
  const errors: Finding[] = [];
  const pushError = (call: string, finding: string, key: string, message: string): void => {
    errors.push({
      kind: "error",
      rule: rule.name ?? "",
      call,
      finding,
      key,
      file: "",
      line: 0,
      column: 0,
      message,
    });
  };

  if (typeof rule.name !== "string" || isBlank(rule.name)) {
    pushError("", "", "", "rule needs a nonblank name");
  }
  if (typeof rule.claim !== "string" || isBlank(rule.claim)) {
    pushError("", "", "", `rule "${rule.name}" needs a nonblank claim`);
  }
  if (!Array.isArray(rule.anchors) || rule.anchors.length === 0) {
    pushError("", "", "", `rule "${rule.name}" names no anchors`);
  }
  if (typeof rule.check !== "function") {
    pushError("", "", "", `rule "${rule.name}" has no check callback`);
  }

  const seenExemptions = new Set<string>();
  const exemptions: readonly Exemption[] = rule.exempt ?? [];
  for (const ex of exemptions) {
    if (!isValidIdentifier(ex.call)) {
      pushError(
        ex.call,
        ex.finding,
        ex.key,
        `exemption has invalid call ID "${ex.call}": must match ^[a-z][a-z0-9_]*$`,
      );
      continue;
    }
    if (!isValidIdentifier(ex.finding)) {
      pushError(
        ex.call,
        ex.finding,
        ex.key,
        `exemption has invalid finding name "${ex.finding}": must match ^[a-z][a-z0-9_]*$`,
      );
      continue;
    }
    if (typeof ex.key !== "string" || isBlank(ex.key)) {
      pushError(ex.call, ex.finding, "", "exemption requires a nonblank key");
      continue;
    }
    if (typeof ex.reason !== "string" || isBlank(ex.reason)) {
      pushError(ex.call, ex.finding, ex.key, "exemption requires a nonblank reason");
      continue;
    }
    const id = `${ex.call}\0${ex.finding}\0${ex.key}`;
    if (seenExemptions.has(id)) {
      pushError(
        ex.call,
        ex.finding,
        ex.key,
        `duplicate exemption for {call: "${ex.call}", finding: "${ex.finding}", key: "${ex.key}"}`,
      );
      continue;
    }
    seenExemptions.add(id);
  }

  return errors;
}

async function checkAnchors(
  root: string,
  rule: Invariant,
  dataCache: DataCache,
): Promise<Finding[]> {
  const findings: Finding[] = [];
  for (const anchor of rule.anchors) {
    const norm = normalizeCorpusRel(anchor);
    if (norm === null) {
      findings.push({
        kind: "error",
        rule: rule.name,
        call: "",
        finding: "",
        key: "",
        file: "",
        line: 0,
        column: 0,
        message: `invalid anchor path "${anchor}"`,
      });
      continue;
    }
    const snap = await dataCache.readFile(root, norm);
    if (!snap.ok) {
      findings.push({
        kind: snap.reason === "missing" || snap.reason === "not_file" ? "missing_anchor" : "error",
        rule: rule.name,
        call: "",
        finding: "",
        key: "",
        file: norm,
        line: 0,
        column: 0,
        message:
          snap.reason === "missing"
            ? `anchor file "${norm}" does not exist`
            : snap.reason === "not_file"
              ? `anchor "${norm}" is not a regular file`
              : snap.message,
      });
      continue;
    }
    if (snap.bytes.length === 0 || isBlank(snap.bytes.toString("utf8"))) {
      findings.push({
        kind: "missing_anchor",
        rule: rule.name,
        call: "",
        finding: "",
        key: "",
        file: norm,
        line: 0,
        column: 0,
        message: `anchor file "${norm}" is empty`,
      });
    }
  }
  return findings;
}

class SessionImpl implements Session {
  readonly root: string;
  readonly compilerVersion: string = ts.version;
  private readonly tsconfig: string | undefined;
  private readonly dataCache = new DataCache();
  private tsProject: TsProject | undefined;
  private tsProjectError: Error | undefined;
  private closed = false;
  private activeEvaluations = 0;

  constructor(options: SessionOptions) {
    this.root = path.resolve(options.root);
    this.tsconfig = options.tsconfig;
  }

  private clearCaches(): void {
    this.tsProject = undefined;
    this.tsProjectError = undefined;
    this.dataCache.clear();
  }

  private getTsProject(): TsProject {
    if (this.closed && this.activeEvaluations === 0) {
      throw new Error("session is closed");
    }
    if (this.tsProject) return this.tsProject;
    if (this.tsProjectError) throw this.tsProjectError;
    if (this.closed) {
      throw new Error("session is closed");
    }

    const tsconfigRel =
      this.tsconfig ??
      (fs.existsSync(path.join(this.root, "tsconfig.json")) ? "tsconfig.json" : undefined);
    if (tsconfigRel === undefined) {
      this.tsProjectError = new Error(
        "no tsconfig specified and no tsconfig.json found at corpus root",
      );
      throw this.tsProjectError;
    }
    try {
      this.tsProject = new TsProject(this.root, tsconfigRel);
      return this.tsProject;
    } catch (err) {
      this.tsProjectError = err instanceof Error ? err : new Error(String(err));
      throw this.tsProjectError;
    }
  }

  async evaluate(rawRule: Invariant): Promise<Result> {
    if (this.closed) {
      throw new Error("cannot evaluate rule on a closed session");
    }

    this.activeEvaluations++;
    try {
      const rule = snapshotInvariant(rawRule);

      const validationErrors = validateRuleAndExemptions(rule);
      if (validationErrors.length > 0) {
        const sorted = sortFindings(validationErrors);
        return {
          rule: rule.name ?? "",
          claim: rule.claim ?? "",
          findings: sorted,
          passed: false,
          compilerVersion: this.compilerVersion,
          consumedExemptions: [],
        };
      }

      const anchorFindings = await checkAnchors(this.root, rule, this.dataCache);
      if (anchorFindings.length > 0) {
        const sorted = sortFindings(anchorFindings);
        return {
          rule: rule.name,
          claim: rule.claim,
          findings: sorted,
          passed: false,
          compilerVersion: this.compilerVersion,
          consumedExemptions: [],
        };
      }

      const run = new RunImpl(
        rule.name,
        this.root,
        this.dataCache,
        rule.exempt ?? [],
        () => this.getTsProject(),
      );
      let outcome: CallbackOutcome = { failed: false };
      let thenable: PromiseLike<unknown> | undefined;
      try {
        const ret: unknown = rule.check.call(rawRule, run);
        if (isThenable(ret)) {
          thenable = ret;
        }
      } catch (err) {
        outcome = { failed: true, error: err };
      }

      if (thenable !== undefined) {
        try {
          await thenable;
        } catch (err) {
          outcome = { failed: true, error: err };
        }
      }

      const settled = run.settle(outcome);
      return {
        rule: rule.name,
        claim: rule.claim,
        findings: settled.findings,
        passed: settled.findings.length === 0,
        compilerVersion: this.compilerVersion,
        consumedExemptions: settled.consumedExemptions,
      };
    } finally {
      this.activeEvaluations--;
      if (this.closed && this.activeEvaluations === 0) {
        this.clearCaches();
      }
    }
  }

  async assert(rule: Invariant): Promise<Result> {
    const result = await this.evaluate(rule);
    if (!result.passed) {
      throw new SnibAssertionError(result);
    }
    return result;
  }

  async close(): Promise<void> {
    this.closed = true;
    if (this.activeEvaluations === 0) {
      this.clearCaches();
    }
  }
}

export async function open(options: SessionOptions): Promise<Session> {
  return new SessionImpl(options);
}
