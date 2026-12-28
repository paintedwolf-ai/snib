import type { Finding, FindingId, Result } from "./types.js";
import { compareUtf8 } from "./utf8.js";

const IDENTIFIER_RE = /^[a-z][a-z0-9_]*$/;

export function isValidIdentifier(value: string): boolean {
  return IDENTIFIER_RE.test(value);
}

/**
 * Sorts findings by rule, call, file, line, column, finding name, key
 * (using UTF-8 byte order for strings), with kind as a final tie-breaker.
 */
export function sortFindings(findings: Finding[]): Finding[] {
  return findings.sort((a, b) => {
    let cmp = compareUtf8(a.rule, b.rule);
    if (cmp !== 0) return cmp;
    cmp = compareUtf8(a.call, b.call);
    if (cmp !== 0) return cmp;
    cmp = compareUtf8(a.file, b.file);
    if (cmp !== 0) return cmp;
    if (a.line !== b.line) return a.line - b.line;
    if (a.column !== b.column) return a.column - b.column;
    cmp = compareUtf8(a.finding, b.finding);
    if (cmp !== 0) return cmp;
    cmp = compareUtf8(a.key, b.key);
    if (cmp !== 0) return cmp;
    return compareUtf8(a.kind, b.kind);
  });
}

export function sortFindingIds(ids: FindingId[]): FindingId[] {
  return ids.sort((a, b) => {
    let cmp = compareUtf8(a.call, b.call);
    if (cmp !== 0) return cmp;
    cmp = compareUtf8(a.finding, b.finding);
    if (cmp !== 0) return cmp;
    return compareUtf8(a.key, b.key);
  });
}

export function formatFinding(f: Finding): string {
  const loc =
    f.file !== ""
      ? f.line > 0
        ? f.column > 0
          ? `${f.file}:${f.line}:${f.column}`
          : `${f.file}:${f.line}`
        : f.file
      : "";
  const idParts: string[] = [];
  if (f.call !== "") idParts.push(f.call);
  if (f.finding !== "") idParts.push(f.finding);
  const idLabel = idParts.length > 0 ? `[${idParts.join("/")}]` : "";
  const keyLabel = f.key !== "" ? ` [key: ${f.key}]` : "";
  const parts: string[] = [f.kind];
  if (idLabel !== "") parts.push(idLabel);
  if (loc !== "") parts.push(loc);
  const header = parts.join(" ");
  let line = f.message !== "" ? `${header}: ${f.message}${keyLabel}` : `${header}${keyLabel}`;
  if (f.evidence && f.evidence.length > 0) {
    const sites = f.evidence
      .map((s) => (s.column > 0 ? `${s.file}:${s.line}:${s.column}` : `${s.file}:${s.line}`))
      .join(", ");
    line += ` (first seen at ${sites})`;
  }
  return line;
}

export function formatResult(result: Result): string {
  const lines: string[] = [];
  lines.push(`rule ${result.rule}: ${result.passed ? "passed" : "failed"}`);
  if (!result.passed && result.claim !== "") {
    lines.push(result.claim);
  }
  for (const f of result.findings) {
    lines.push(`  - ${formatFinding(f)}`);
  }
  return lines.join("\n");
}

export class SnibAssertionError extends Error {
  readonly result: Result;

  constructor(result: Result) {
    super(formatResult(result));
    this.name = "SnibAssertionError";
    this.result = result;
  }
}
