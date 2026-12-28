import fs from "node:fs";
import path from "node:path";
import ts from "typescript";
import { DataCache } from "./data-evidence.js";
import { isValidIdentifier, SnibAssertionError, sortFindings } from "./findings.js";
import { GoFactsSession } from "./go-evidence.js";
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
  private readonly goSession: GoFactsSession;
  private readonly dataCache = new DataCache();
  private tsProject: TsProject | undefined;
  private tsProjectError: Error | undefined;
  private closed = false;

  constructor(options: SessionOptions) {
    this.root = path.resolve(options.root);
    this.tsconfig = options.tsconfig;
    this.goSession = new GoFactsSession(this.root, options.go);
  }

  private getTsProject(): TsProject {
    if (this.closed) {
      throw new Error("session is closed");
    }
    if (this.tsProject) return this.tsProject;
    if (this.tsProjectError) throw this.tsProjectError;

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
      this.tsProject = new TsProject(this.root, tsconfigRel, ts);
      return this.tsProject;
    } catch (err) {
      this.tsProjectError = err instanceof Error ? err : new Error(String(err));
      throw this.tsProjectError;
    }
  }

  async evaluate(rule: Invariant): Promise<Result> {
    if (this.closed) {
      throw new Error("cannot evaluate rule on a closed session");
    }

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
      this.goSession,
    );
    let outcome: CallbackOutcome = { failed: false };
    try {
      await rule.check(run);
    } catch (err) {
      outcome = { failed: true, error: err };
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
    this.tsProject = undefined;
    this.dataCache.clear();
    await this.goSession.close();
  }
}

export async function open(options: SessionOptions): Promise<Session> {
  return new SessionImpl(options);
}
