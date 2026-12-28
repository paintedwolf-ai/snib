import type ts from "typescript";

export type OutcomeKind =
  | "violation"
  | "stale_exemption"
  | "missing_anchor"
  | "unresolved"
  | "invalid_target"
  | "error";

export interface Site {
  readonly file: string;
  readonly line: number;
  readonly column: number;
}

export interface FindingId {
  readonly call: string;
  readonly finding: string;
  readonly key: string;
}

export interface Finding {
  readonly kind: OutcomeKind;
  readonly rule: string;
  readonly call: string;
  readonly finding: string;
  readonly key: string;
  readonly file: string;
  readonly line: number;
  readonly column: number;
  readonly message: string;
  readonly evidence?: readonly Site[];
}

export interface Item {
  readonly key: string;
  readonly file: string;
  readonly line: number;
  readonly column: number;
  readonly derived?: boolean;
}

export interface Side {
  readonly name: string;
  readonly items: readonly Item[];
  readonly allowEmptyReason?: string;
}

export interface Exemption {
  readonly call: string;
  readonly finding: string;
  readonly key: string;
  readonly reason: string;
}

export interface ReportSite {
  readonly call: string;
  readonly finding: string;
  readonly key?: string;
  readonly file?: string;
  readonly line?: number;
  readonly column?: number;
}

export interface TsEvidence {
  stringUnion(file: string, symbol: string): readonly Item[];
  arrayKeys(file: string, symbol: string, field: string): readonly Item[];
  stringArray(file: string, symbol: string): readonly Item[];
  objectKeys(file: string, symbol: string): readonly Item[];
}

export interface DataEvidence {
  /**
   * Selects string scalar values from `file`.
   *
   * - A string `path` is parsed as a dot-separated path supporting `[A-Za-z0-9_-]`
   *   field names and `.`, `?`, `*`, and `[*]` operators.
   * - A string array treats every element as a literal required mapping key with
   *   no operator parsing (`?`, `*`, `[*]`, `.`, and `$defs` are all literal keys).
   */
  values(file: string, path: string | readonly string[]): PromiseLike<readonly Item[]>;
  /**
   * Selects mapping keys from `file`.
   *
   * - A string `path` is parsed as a dot-separated path supporting `[A-Za-z0-9_-]`
   *   field names and `.`, `?`, `*`, and `[*]` operators.
   * - A string array treats every element as a literal required mapping key with
   *   no operator parsing (`?`, `*`, `[*]`, `.`, and `$defs` are all literal keys).
   */
  keys(file: string, path: string | readonly string[]): PromiseLike<readonly Item[]>;
}

export interface Run {
  readonly ts: TsEvidence;
  readonly data: DataEvidence;
  readonly program: ts.Program;
  readonly checker: ts.TypeChecker;
  path(file: string): string;
  exactCoverage(call: string, declared: Side, registered: Side): void;
  equivalentSets(call: string, left: Side, right: Side): void;
  subset(call: string, members: Side, allowed: Side): void;
  unique(call: string, members: Side): void;
  report(site: ReportSite, message: string): void;
  exempt(id: FindingId): boolean;
}

export interface Invariant {
  readonly name: string;
  readonly claim: string;
  readonly anchors: readonly string[];
  readonly exempt?: readonly Exemption[];
  readonly check: (r: Run) => void | Promise<void>;
}

export interface Result {
  readonly rule: string;
  readonly claim: string;
  readonly findings: readonly Finding[];
  readonly passed: boolean;
  readonly compilerVersion?: string;
  readonly consumedExemptions: readonly FindingId[];
}

export interface SessionOptions {
  readonly root: string;
  readonly tsconfig?: string;
}

export interface Session {
  readonly root: string;
  readonly compilerVersion?: string;
  evaluate(rule: Invariant): Promise<Result>;
  assert(rule: Invariant): Promise<Result>;
  close(): Promise<void>;
}

export interface FixtureOptions {
  readonly tsconfig?: string;
}

export interface ExpectViolationSpec {
  readonly call: string;
  readonly finding: string;
  readonly key: string;
  readonly file: string;
  readonly line: number;
  readonly column?: number;
}
