import type { Finding, Item, Side, Site } from "./types.js";
import { isBlank, isValidCorpusRel, trimUnicodeSpace } from "./utf8.js";

export type EvidenceListStatus = "ok" | "skip_same_run" | "foreign_failure";

export interface CheckSink {
  registerBuiltInCall(call: string): boolean;
  checkEvidenceList(call: string, items: readonly Item[]): EvidenceListStatus;
  recordError(call: string, site: Site | undefined, message: string): void;
  recordViolation(
    call: string,
    finding: string,
    key: string,
    site: Site,
    message: string,
    evidence?: readonly Site[],
  ): void;
}

function siteOf(item: Item): Site {
  return { file: item.file, line: item.line, column: item.column };
}

function isValidItemSite(item: Item): boolean {
  return (
    isValidCorpusRel(item.file) &&
    Number.isInteger(item.line) &&
    item.line >= 0 &&
    Number.isInteger(item.column) &&
    item.column >= 0
  );
}

function validateSides(
  sink: CheckSink,
  call: string,
  sides: readonly Side[],
): "ok" | "skip" | "error" {
  let hasForeignFailure = false;
  let hasSameRunFailure = false;
  for (const side of sides) {
    const status = sink.checkEvidenceList(call, side.items);
    if (status === "foreign_failure") {
      hasForeignFailure = true;
    } else if (status === "skip_same_run") {
      hasSameRunFailure = true;
    }
  }
  if (hasForeignFailure) {
    return "error";
  }
  if (hasSameRunFailure) {
    return "skip";
  }

  let hasError = false;
  const seenLabels = new Set<string>();
  for (const side of sides) {
    if (typeof side.name !== "string" || isBlank(side.name)) {
      sink.recordError(call, undefined, `side label must be nonblank`);
      hasError = true;
    } else {
      const normalizedLabel = trimUnicodeSpace(side.name);
      if (seenLabels.has(normalizedLabel)) {
        sink.recordError(
          call,
          undefined,
          `duplicate side label "${normalizedLabel}"`,
        );
        hasError = true;
      } else {
        seenLabels.add(normalizedLabel);
      }
    }

    if (side.items.length === 0) {
      if (side.allowEmptyReason === undefined || isBlank(side.allowEmptyReason)) {
        sink.recordError(
          call,
          undefined,
          `side "${side.name}" has no items (supply a nonblank allowEmptyReason to accept an empty side)`,
        );
        hasError = true;
      }
      continue;
    }
    for (const item of side.items) {
      const validSite = isValidItemSite(item);
      if (!validSite) {
        sink.recordError(
          call,
          undefined,
          `invalid item site in side "${side.name}": file="${item.file}" line=${item.line} column=${item.column}`,
        );
        hasError = true;
      }
      if (isBlank(item.key)) {
        sink.recordError(
          call,
          validSite ? siteOf(item) : undefined,
          `blank key in side "${side.name}"`,
        );
        hasError = true;
      }
    }
  }
  let expectedProj: "value" | "identity" | undefined;
  let mixedProj = false;
  for (const side of sides) {
    if (side.items.length === 0) continue;
    for (const item of side.items) {
      const proj = item.projection ?? "value";
      if (expectedProj === undefined) {
        expectedProj = proj;
      } else if (proj !== expectedProj) {
        mixedProj = true;
        break;
      }
    }
    if (mixedProj) break;
  }
  if (mixedProj) {
    sink.recordError(
      call,
      undefined,
      `mixed projections in "${call}": cannot compare value and identity items`,
    );
    hasError = true;
  }
  return hasError ? "error" : "ok";
}

function groupByKey(items: readonly Item[]): Map<string, Item[]> {
  const map = new Map<string, Item[]>();
  for (const item of items) {
    const existing = map.get(item.key);
    if (existing) {
      existing.push(item);
    } else {
      map.set(item.key, [item]);
    }
  }
  return map;
}

export function runExactCoverage(
  sink: CheckSink,
  call: string,
  declared: Side,
  registered: Side,
): void {
  if (!sink.registerBuiltInCall(call)) return;
  if (validateSides(sink, call, [declared, registered]) !== "ok") return;

  const declaredMap = groupByKey(declared.items);
  const registeredMap = groupByKey(registered.items);

  for (const [key, items] of declaredMap) {
    const first = items[0]!;
    if (!registeredMap.has(key)) {
      sink.recordViolation(
        call,
        "only_in_declared",
        key,
        siteOf(first),
        `"${key}" is in ${declared.name} but missing from ${registered.name}`,
      );
    }
    for (let i = 1; i < items.length; i++) {
      sink.recordViolation(
        call,
        "duplicate_in_declared",
        key,
        siteOf(items[i]!),
        `duplicate "${key}" in ${declared.name}`,
        [siteOf(first)],
      );
    }
  }

  for (const [key, items] of registeredMap) {
    const first = items[0]!;
    if (!declaredMap.has(key)) {
      sink.recordViolation(
        call,
        "only_in_registered",
        key,
        siteOf(first),
        `"${key}" is in ${registered.name} but missing from ${declared.name}`,
      );
    }
    for (let i = 1; i < items.length; i++) {
      sink.recordViolation(
        call,
        "duplicate_in_registered",
        key,
        siteOf(items[i]!),
        `duplicate "${key}" in ${registered.name}`,
        [siteOf(first)],
      );
    }
  }
}

export function runEquivalentSets(
  sink: CheckSink,
  call: string,
  left: Side,
  right: Side,
): void {
  if (!sink.registerBuiltInCall(call)) return;
  if (validateSides(sink, call, [left, right]) !== "ok") return;

  const leftFirst = new Map<string, Item>();
  for (const item of left.items) {
    if (!leftFirst.has(item.key)) leftFirst.set(item.key, item);
  }
  const rightFirst = new Map<string, Item>();
  for (const item of right.items) {
    if (!rightFirst.has(item.key)) rightFirst.set(item.key, item);
  }

  for (const [key, item] of leftFirst) {
    if (!rightFirst.has(key)) {
      sink.recordViolation(
        call,
        "only_in_left",
        key,
        siteOf(item),
        `"${key}" is in ${left.name} but missing from ${right.name}`,
      );
    }
  }
  for (const [key, item] of rightFirst) {
    if (!leftFirst.has(key)) {
      sink.recordViolation(
        call,
        "only_in_right",
        key,
        siteOf(item),
        `"${key}" is in ${right.name} but missing from ${left.name}`,
      );
    }
  }
}

export function runSubset(
  sink: CheckSink,
  call: string,
  members: Side,
  allowed: Side,
): void {
  if (!sink.registerBuiltInCall(call)) return;
  if (validateSides(sink, call, [members, allowed]) !== "ok") return;

  const allowedSet = new Set<string>();
  for (const item of allowed.items) {
    allowedSet.add(item.key);
  }

  for (const item of members.items) {
    if (!allowedSet.has(item.key)) {
      sink.recordViolation(
        call,
        "not_allowed",
        item.key,
        siteOf(item),
        `"${item.key}" in ${members.name} is not in ${allowed.name}`,
      );
    }
  }
}

export function runUnique(sink: CheckSink, call: string, members: Side): void {
  if (!sink.registerBuiltInCall(call)) return;
  if (validateSides(sink, call, [members]) !== "ok") return;

  for (const item of members.items) {
    if (item.derived === true) {
      sink.recordError(
        call,
        siteOf(item),
        `unique cannot check derived side "${members.name}" because the compiler has already merged duplicates`,
      );
      return;
    }
  }

  const firstSeen = new Map<string, Item>();
  for (const item of members.items) {
    const first = firstSeen.get(item.key);
    if (first) {
      sink.recordViolation(
        call,
        "duplicate",
        item.key,
        siteOf(item),
        `duplicate "${item.key}" in ${members.name}`,
        [siteOf(first)],
      );
    } else {
      firstSeen.set(item.key, item);
    }
  }
}

export type _UnusedFindingType = Finding;
