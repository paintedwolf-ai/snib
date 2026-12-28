import type ts from "typescript";
import {
  type CheckSink,
  type EvidenceListStatus,
  runEquivalentSets,
  runExactCoverage,
  runSubset,
  runUnique,
} from "./checks.js";
import { type DataCache, queryDataEvidence } from "./data-evidence.js";
import { isValidIdentifier, sortFindingIds, sortFindings } from "./findings.js";
import type { GoFactsSession } from "./go-evidence.js";
import type { EvidenceResult, TsProject } from "./ts-evidence.js";
import type {
  DataEvidence,
  Exemption,
  Finding,
  FindingId,
  GoEvidence,
  GoQuery,
  Item,
  OutcomeKind,
  ReportSite,
  Run,
  Side,
  Site,
  TsEvidence,
} from "./types.js";
import { isBlank, isValidCorpusRel } from "./utf8.js";

interface ExemptionState {
  readonly exemption: Exemption;
  consumed: boolean;
}

interface AsyncOpState {
  readonly label: string;
  observed: boolean;
  inFlight: boolean;
}

interface FailedEvidenceMeta {
  readonly owner: RunImpl;
  readonly message: string;
}

const failedEvidenceByList = new WeakMap<readonly Item[], FailedEvidenceMeta>();

export type CallbackOutcome =
  | { readonly failed: false }
  | { readonly failed: true; readonly error: unknown };

/**
 * Internal sentinel thrown when a data evidence call fails with a fatal `error`.
 * The error finding is recorded on the Run BEFORE throwing, so even if user code
 * catches the rejection and returns normally, evaluation still fails.
 */
class SnibAbortError extends Error {
  readonly owner: RunImpl;
  constructor(owner: RunImpl, message: string) {
    super(message);
    this.name = "SnibAbortError";
    this.owner = owner;
  }
}

function exemptionKey(call: string, finding: string, key: string): string {
  return `${call}\0${finding}\0${key}`;
}

export class RunImpl implements Run {
  private readonly ruleName: string;
  private readonly corpusRoot: string;
  private readonly dataCache: DataCache;
  private readonly getTsProject: () => TsProject;
  private readonly goSession: GoFactsSession;
  private readonly exemptions = new Map<string, ExemptionState>();
  private readonly builtInCalls = new Set<string>();
  private readonly customCalls = new Set<string>();
  private readonly findings: Finding[] = [];
  private readonly asyncOps = new Set<AsyncOpState>();
  private settled = false;

  readonly ts: TsEvidence;
  readonly data: DataEvidence;
  readonly go: GoEvidence;

  constructor(
    ruleName: string,
    corpusRoot: string,
    dataCache: DataCache,
    exemptions: readonly Exemption[],
    getTsProject: () => TsProject,
    goSession: GoFactsSession,
  ) {
    this.ruleName = ruleName;
    this.corpusRoot = corpusRoot;
    this.dataCache = dataCache;
    this.getTsProject = getTsProject;
    this.goSession = goSession;

    for (const ex of exemptions) {
      const k = exemptionKey(ex.call, ex.finding, ex.key);
      this.exemptions.set(k, { exemption: ex, consumed: false });
    }

    this.ts = {
      stringUnion: (file, symbol) => this.runTsEvidence((proj) => proj.stringUnion(file, symbol)),
      arrayKeys: (file, symbol, field) =>
        this.runTsEvidence((proj) => proj.arrayKeys(file, symbol, field)),
      stringArray: (file, symbol) => this.runTsEvidence((proj) => proj.stringArray(file, symbol)),
      objectKeys: (file, symbol) => this.runTsEvidence((proj) => proj.objectKeys(file, symbol)),
    };

    this.data = {
      values: (file, pathSpec) =>
        this.runDataEvidence("data.values", file, pathSpec, false),
      keys: (file, pathSpec) =>
        this.runDataEvidence("data.keys", file, pathSpec, true),
    };

    this.go = {
      stringConstants: (pkg, type, projection) =>
        this.runGoEvidence("go.stringConstants", {
          kind: "string_constants",
          pkg,
          type,
          projection,
        }),
      arrayKeys: (pkg, symbol, field, projection) =>
        this.runGoEvidence("go.arrayKeys", {
          kind: "array_keys",
          pkg,
          symbol,
          field,
          projection,
        }),
      mapKeys: (pkg, symbol, projection) =>
        this.runGoEvidence("go.mapKeys", {
          kind: "map_keys",
          pkg,
          symbol,
          projection,
        }),
      strings: (pkg, symbol) =>
        this.runGoEvidence("go.strings", {
          kind: "strings",
          pkg,
          symbol,
        }),
    };
  }

  private runGoEvidence(label: string, query: GoQuery): PromiseLike<readonly Item[]> {
    this.assertActive(label);
    const work = this.goSession.query(query).then((res) => {
      if (this.settled) {
        return this.makeScopedFailedEvidence("check callback already settled");
      }
      if (!res.ok) {
        this.recordFinding(
          res.failure.kind,
          "",
          "",
          "",
          res.failure.site,
          res.failure.message,
        );
        return this.makeScopedFailedEvidence(res.failure.message);
      }
      return res.items;
    });
    return this.trackAsync(label, work);
  }

  private runDataEvidence(
    label: string,
    file: string,
    pathSpec: string | readonly string[],
    wantKeys: boolean,
  ): PromiseLike<readonly Item[]> {
    this.assertActive(label);
    const work = queryDataEvidence(this.dataCache, this.corpusRoot, file, pathSpec, wantKeys).then(
      (res) => {
        if (this.settled) {
          return this.makeScopedFailedEvidence("check callback already settled");
        }
        if (!res.ok) {
          // Record the finding BEFORE rejecting so swallowing the rejection
          // in user try/catch can never turn an error into a pass.
          this.recordFinding(
            res.failure.kind,
            "",
            "",
            "",
            res.failure.site,
            res.failure.message,
          );
          if (res.failure.kind === "error") {
            throw new SnibAbortError(this, res.failure.message);
          }
          return this.makeScopedFailedEvidence(res.failure.message);
        }
        return res.items;
      },
    );
    return this.trackAsync(label, work);
  }

  private assertActive(action: string): void {
    if (this.settled) {
      throw new Error(
        `rule "${this.ruleName}": cannot call ${action} after check callback has settled`,
      );
    }
  }

  private makeScopedFailedEvidence(message: string): readonly Item[] {
    const list: Item[] = [];
    failedEvidenceByList.set(list, { owner: this, message });
    return list;
  }

  private runTsEvidence(fn: (project: TsProject) => EvidenceResult): readonly Item[] {
    this.assertActive("ts evidence");
    let project: TsProject;
    try {
      project = this.getTsProject();
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      this.recordFinding("error", "", "", "", undefined, msg);
      return this.makeScopedFailedEvidence(msg);
    }
    const res = fn(project);
    if (!res.ok) {
      this.recordFinding(
        res.failure.kind,
        "",
        "",
        "",
        res.failure.site,
        res.failure.message,
      );
      return this.makeScopedFailedEvidence(res.failure.message);
    }
    return res.items;
  }

  private requireTsProject(): TsProject {
    try {
      return this.getTsProject();
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      this.recordFinding("error", "", "", "", undefined, msg);
      throw new SnibAbortError(this, msg);
    }
  }

  get program(): ts.Program {
    this.assertActive("program");
    return this.requireTsProject().program;
  }

  get checker(): ts.TypeChecker {
    this.assertActive("checker");
    return this.requireTsProject().checker;
  }

  path(file: string): string {
    this.assertActive("path");
    const project = this.requireTsProject();
    try {
      return project.path(file);
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      this.recordFinding("error", "", "", "", undefined, msg);
      throw new SnibAbortError(this, msg);
    }
  }

  /**
   * Wraps an asynchronous evidence operation in a plain PromiseLike (not an
   * instanceof Promise, so V8's await fast-path cannot bypass `.then`).
   * Unobserved or still-in-flight operations fail the rule at settle time.
   */
  trackAsync<T>(label: string, work: Promise<T>): PromiseLike<T> {
    this.assertActive(label);
    const op: AsyncOpState = { label, observed: false, inFlight: true };
    this.asyncOps.add(op);
    // Prevent Node from emitting UnhandledPromiseRejection if the caller forgets to await.
    work.catch(() => {});

    return {
      then: <TResult1 = T, TResult2 = never>(
        onFulfilled?: ((value: T) => TResult1 | PromiseLike<TResult1>) | null,
        onRejected?: ((reason: unknown) => TResult2 | PromiseLike<TResult2>) | null,
      ): PromiseLike<TResult1 | TResult2> => {
        op.observed = true;
        return work.then(
          (value) => {
            op.inFlight = false;
            return onFulfilled ? onFulfilled(value) : (value as unknown as TResult1);
          },
          (reason) => {
            op.inFlight = false;
            if (onRejected) {
              return onRejected(reason);
            }
            throw reason;
          },
        );
      },
    };
  }

  private readonly checkSink: CheckSink = {
    registerBuiltInCall: (call: string): boolean => {
      if (!isValidIdentifier(call)) {
        this.recordFinding(
          "error",
          call,
          "",
          "",
          undefined,
          `invalid call ID "${call}": must match ^[a-z][a-z0-9_]*$`,
        );
        return false;
      }
      if (this.builtInCalls.has(call)) {
        this.recordFinding(
          "error",
          call,
          "",
          "",
          undefined,
          `duplicate call ID "${call}"`,
        );
        return false;
      }
      if (this.customCalls.has(call)) {
        this.recordFinding(
          "error",
          call,
          "",
          "",
          undefined,
          `call ID "${call}" collides with a custom finding call ID`,
        );
        return false;
      }
      this.builtInCalls.add(call);
      return true;
    },

    checkEvidenceList: (call: string, items: readonly Item[]): EvidenceListStatus => {
      const meta = failedEvidenceByList.get(items);
      if (!meta) return "ok";
      if (meta.owner === this) return "skip_same_run";
      this.recordFinding(
        "error",
        call,
        "",
        "",
        undefined,
        `reused failed evidence from another rule evaluation: ${meta.message}`,
      );
      return "foreign_failure";
    },

    recordError: (call: string, site: Site | undefined, message: string): void => {
      this.recordFinding("error", call, "", "", site, message);
    },

    recordViolation: (
      call: string,
      finding: string,
      key: string,
      site: Site,
      message: string,
      evidence?: readonly Site[],
    ): void => {
      if (this.tryConsumeExemption(call, finding, key)) {
        return;
      }
      this.recordFinding("violation", call, finding, key, site, message, evidence);
    },
  };

  exactCoverage(call: string, declared: Side, registered: Side): void {
    this.assertActive("exactCoverage");
    runExactCoverage(this.checkSink, call, declared, registered);
  }

  equivalentSets(call: string, left: Side, right: Side): void {
    this.assertActive("equivalentSets");
    runEquivalentSets(this.checkSink, call, left, right);
  }

  subset(call: string, members: Side, allowed: Side): void {
    this.assertActive("subset");
    runSubset(this.checkSink, call, members, allowed);
  }

  unique(call: string, members: Side): void {
    this.assertActive("unique");
    runUnique(this.checkSink, call, members);
  }

  report(site: ReportSite, message: string): void {
    this.assertActive("report");

    if (!isValidIdentifier(site.call)) {
      this.recordFinding(
        "error",
        site.call,
        site.finding,
        site.key ?? "",
        undefined,
        `invalid call ID "${site.call}": must match ^[a-z][a-z0-9_]*$`,
      );
      return;
    }
    if (!isValidIdentifier(site.finding)) {
      this.recordFinding(
        "error",
        site.call,
        site.finding,
        site.key ?? "",
        undefined,
        `invalid finding name "${site.finding}": must match ^[a-z][a-z0-9_]*$`,
      );
      return;
    }
    if (this.builtInCalls.has(site.call)) {
      this.recordFinding(
        "error",
        site.call,
        site.finding,
        site.key ?? "",
        undefined,
        `custom call ID "${site.call}" collides with a built-in check call ID`,
      );
      return;
    }
    this.customCalls.add(site.call);

    const hasFile = site.file !== undefined && site.file !== "";
    if (hasFile) {
      if (!isValidCorpusRel(site.file!)) {
        this.recordFinding(
          "error",
          site.call,
          site.finding,
          site.key ?? "",
          undefined,
          `invalid report file path "${site.file}"`,
        );
        return;
      }
      const line = site.line ?? 0;
      const column = site.column ?? 0;
      if (!Number.isInteger(line) || line < 1) {
        this.recordFinding(
          "error",
          site.call,
          site.finding,
          site.key ?? "",
          undefined,
          `invalid report line ${line}: must be a positive integer`,
        );
        return;
      }
      if (!Number.isInteger(column) || column < 0) {
        this.recordFinding(
          "error",
          site.call,
          site.finding,
          site.key ?? "",
          undefined,
          `invalid report column ${column}: must be a non-negative integer`,
        );
        return;
      }
      const key = site.key ?? "";
      if (isBlank(key)) {
        this.recordFinding(
          "error",
          site.call,
          site.finding,
          "",
          { file: site.file!, line, column },
          `sited custom finding requires a nonblank key`,
        );
        return;
      }
      if (this.tryConsumeExemption(site.call, site.finding, key)) {
        return;
      }
      this.recordFinding(
        "violation",
        site.call,
        site.finding,
        key,
        { file: site.file!, line, column },
        message,
      );
      return;
    }

    // Siteless custom finding: cannot be exempted.
    if (site.key !== undefined && site.key !== "") {
      this.recordFinding(
        "error",
        site.call,
        site.finding,
        site.key,
        undefined,
        `siteless custom finding cannot carry a key`,
      );
      return;
    }
    this.recordFinding("violation", site.call, site.finding, "", undefined, message);
  }

  exempt(id: FindingId): boolean {
    this.assertActive("exempt");
    if (!isValidIdentifier(id.call)) {
      this.recordFinding(
        "error",
        id.call,
        id.finding,
        id.key,
        undefined,
        `invalid call ID "${id.call}": must match ^[a-z][a-z0-9_]*$`,
      );
      return false;
    }
    if (!isValidIdentifier(id.finding)) {
      this.recordFinding(
        "error",
        id.call,
        id.finding,
        id.key,
        undefined,
        `invalid finding name "${id.finding}": must match ^[a-z][a-z0-9_]*$`,
      );
      return false;
    }
    if (isBlank(id.key)) {
      this.recordFinding(
        "error",
        id.call,
        id.finding,
        "",
        undefined,
        `exemption lookup requires a nonblank key`,
      );
      return false;
    }
    if (this.builtInCalls.has(id.call)) {
      this.recordFinding(
        "error",
        id.call,
        id.finding,
        id.key,
        undefined,
        `custom call ID "${id.call}" collides with a built-in check call ID`,
      );
      return false;
    }
    this.customCalls.add(id.call);
    return this.tryConsumeExemption(id.call, id.finding, id.key);
  }

  private tryConsumeExemption(call: string, finding: string, key: string): boolean {
    const state = this.exemptions.get(exemptionKey(call, finding, key));
    if (!state) return false;
    state.consumed = true;
    return true;
  }

  recordFinding(
    kind: OutcomeKind,
    call: string,
    finding: string,
    key: string,
    site: Site | undefined,
    message: string,
    evidence?: readonly Site[],
  ): void {
    const entry: Finding =
      evidence && evidence.length > 0
        ? {
            kind,
            rule: this.ruleName,
            call,
            finding,
            key,
            file: site?.file ?? "",
            line: site?.line ?? 0,
            column: site?.column ?? 0,
            message,
            evidence,
          }
        : {
            kind,
            rule: this.ruleName,
            call,
            finding,
            key,
            file: site?.file ?? "",
            line: site?.line ?? 0,
            column: site?.column ?? 0,
            message,
          };
    this.findings.push(entry);
  }

  settle(outcome: CallbackOutcome): {
    readonly findings: readonly Finding[];
    readonly consumedExemptions: readonly FindingId[];
  } {
    this.settled = true;

    const ownAbort =
      outcome.failed &&
      outcome.error instanceof SnibAbortError &&
      outcome.error.owner === this &&
      this.findings.some((f) => f.kind === "error");

    if (outcome.failed && !ownAbort) {
      const msg =
        outcome.error instanceof Error
          ? outcome.error.message
          : String(outcome.error);
      this.recordFinding("error", "", "", "", undefined, `check callback failed: ${msg}`);
    }

    for (const op of this.asyncOps) {
      if (!op.observed) {
        this.recordFinding(
          "error",
          "",
          "",
          "",
          undefined,
          `unobserved async operation "${op.label}" (missing await)`,
        );
      } else if (op.inFlight && !ownAbort) {
        this.recordFinding(
          "error",
          "",
          "",
          "",
          undefined,
          `async operation "${op.label}" was still in flight when check callback settled`,
        );
      }
    }

    const hasError = outcome.failed || this.findings.some((f) => f.kind === "error");
    const consumed: FindingId[] = [];
    for (const state of this.exemptions.values()) {
      if (state.consumed) {
        consumed.push({
          call: state.exemption.call,
          finding: state.exemption.finding,
          key: state.exemption.key,
        });
      } else if (!hasError) {
        this.recordFinding(
          "stale_exemption",
          state.exemption.call,
          state.exemption.finding,
          state.exemption.key,
          undefined,
          `exemption matches nothing (reason: ${state.exemption.reason})`,
        );
      }
    }

    return {
      findings: sortFindings([...this.findings]),
      consumedExemptions: sortFindingIds(consumed),
    };
  }
}
