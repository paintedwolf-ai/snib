import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import type { GoOptions, GoProjection, GoQuery, Item, OutcomeKind, Site } from "./types.js";
import { isBlank, isValidCorpusRel } from "./utf8.js";

export const RELEASE_VERSION = "0.4.0";

const DEFAULT_TIMEOUT_MS = 120_000;

export interface GoQueryFailure {
  readonly kind: OutcomeKind;
  readonly site: Site | undefined;
  readonly message: string;
}

export type GoQueryResult =
  | { readonly ok: true; readonly items: readonly Item[] }
  | { readonly ok: false; readonly failure: GoQueryFailure };

interface GoFactsRequestQuery {
  readonly id: string;
  readonly kind: GoQuery["kind"];
  readonly pkg: string;
  readonly type?: string;
  readonly symbol?: string;
  readonly field?: string;
  readonly projection?: GoProjection;
}

interface GoFactsRequest {
  readonly release: string;
  readonly root: string;
  readonly module: string;
  readonly queries: readonly GoFactsRequestQuery[];
}

interface GoFactsResponseItem {
  readonly key: string;
  readonly file: string;
  readonly line: number;
  readonly column: number;
  readonly derived?: boolean;
}

interface GoFactsResponseFinding {
  readonly kind: string;
  readonly file: string;
  readonly line: number;
  readonly column: number;
  readonly message: string;
}

interface GoFactsResponseEntry {
  readonly id: string;
  readonly items?: readonly GoFactsResponseItem[];
  readonly finding?: GoFactsResponseFinding;
}

interface GoFactsResponse {
  readonly release?: unknown;
  readonly error?: unknown;
  readonly results?: unknown;
}

interface GoBatchOutcome {
  readonly ok: true;
  readonly byKey: ReadonlyMap<string, GoQueryResult>;
}

interface GoBatchError {
  readonly ok: false;
  readonly message: string;
}

type GoBatchResult = GoBatchOutcome | GoBatchError;

export interface GoRunnerOverride {
  readonly command?: string;
  readonly args?: readonly string[];
  readonly timeoutMs?: number;
  readonly env?: NodeJS.ProcessEnv;
  readonly onSpawn?: () => void;
}

let runnerOverride: GoRunnerOverride | undefined;

export function _setGoRunnerOverrideForTest(override: GoRunnerOverride | undefined): void {
  runnerOverride = override;
}

const VALID_FINDING_KINDS = new Set<OutcomeKind>([
  "unresolved",
  "missing_anchor",
  "invalid_target",
  "error",
]);

export function normalizeGoModule(mod: string): string | null {
  if (typeof mod !== "string") return null;
  if (mod === "" || mod === ".") return ".";
  if (mod.includes("\\") || mod.startsWith("/") || /^[A-Za-z]:/.test(mod)) {
    return null;
  }
  const normalized = path.posix.normalize(mod);
  if (normalized === ".") return ".";
  if (!isValidCorpusRel(normalized)) return null;
  return normalized;
}

export function validateGoQuery(q: GoQuery): string | null {
  if (!q || typeof q !== "object") {
    return "invalid Go query";
  }
  if (typeof q.pkg !== "string" || isBlank(q.pkg)) {
    return "Go query requires a nonblank pkg";
  }
  switch (q.kind) {
    case "string_constants":
      if (typeof q.type !== "string" || isBlank(q.type)) {
        return "go.stringConstants requires a nonblank type name";
      }
      if (q.projection !== "value" && q.projection !== "identity") {
        return `go.stringConstants invalid projection "${String(q.projection)}"`;
      }
      return null;
    case "array_keys":
      if (typeof q.symbol !== "string" || isBlank(q.symbol)) {
        return "go.arrayKeys requires a nonblank symbol name";
      }
      if (typeof q.field !== "string" || isBlank(q.field)) {
        return "go.arrayKeys requires a nonblank field name";
      }
      if (q.projection !== "value" && q.projection !== "identity") {
        return `go.arrayKeys invalid projection "${String(q.projection)}"`;
      }
      return null;
    case "map_keys":
      if (typeof q.symbol !== "string" || isBlank(q.symbol)) {
        return "go.mapKeys requires a nonblank symbol name";
      }
      if (q.projection !== "value" && q.projection !== "identity") {
        return `go.mapKeys invalid projection "${String(q.projection)}"`;
      }
      return null;
    case "strings":
      if (typeof q.symbol !== "string" || isBlank(q.symbol)) {
        return "go.strings requires a nonblank symbol name";
      }
      return null;
    default:
      return `unknown Go query kind "${String((q as { kind?: unknown }).kind)}"`;
  }
}

function cloneQuery(q: GoQuery): GoQuery {
  switch (q.kind) {
    case "string_constants":
      return Object.freeze({
        kind: "string_constants" as const,
        pkg: q.pkg,
        type: q.type,
        projection: q.projection,
      });
    case "array_keys":
      return Object.freeze({
        kind: "array_keys" as const,
        pkg: q.pkg,
        symbol: q.symbol,
        field: q.field,
        projection: q.projection,
      });
    case "map_keys":
      return Object.freeze({
        kind: "map_keys" as const,
        pkg: q.pkg,
        symbol: q.symbol,
        projection: q.projection,
      });
    case "strings":
      return Object.freeze({
        kind: "strings" as const,
        pkg: q.pkg,
        symbol: q.symbol,
      });
  }
}

function queryKey(q: GoQuery): string {
  switch (q.kind) {
    case "string_constants":
      return `string_constants\0${q.pkg}\0${q.type}\0${q.projection}`;
    case "array_keys":
      return `array_keys\0${q.pkg}\0${q.symbol}\0${q.field}\0${q.projection}`;
    case "map_keys":
      return `map_keys\0${q.pkg}\0${q.symbol}\0${q.projection}`;
    case "strings":
      return `strings\0${q.pkg}\0${q.symbol}`;
  }
}

function queryProjection(q: GoQuery): GoProjection {
  return q.kind === "strings" ? "value" : q.projection;
}

function describeQuery(q: GoQuery): string {
  switch (q.kind) {
    case "string_constants":
      return `stringConstants(${q.pkg}, ${q.type}, ${q.projection})`;
    case "array_keys":
      return `arrayKeys(${q.pkg}, ${q.symbol}, ${q.field}, ${q.projection})`;
    case "map_keys":
      return `mapKeys(${q.pkg}, ${q.symbol}, ${q.projection})`;
    case "strings":
      return `strings(${q.pkg}, ${q.symbol})`;
  }
}

function toRequestQuery(id: string, q: GoQuery): GoFactsRequestQuery {
  switch (q.kind) {
    case "string_constants":
      return { id, kind: q.kind, pkg: q.pkg, type: q.type, projection: q.projection };
    case "array_keys":
      return { id, kind: q.kind, pkg: q.pkg, symbol: q.symbol, field: q.field, projection: q.projection };
    case "map_keys":
      return { id, kind: q.kind, pkg: q.pkg, symbol: q.symbol, projection: q.projection };
    case "strings":
      return { id, kind: q.kind, pkg: q.pkg, symbol: q.symbol };
  }
}

function parseAndValidateResponse(
  stdout: string,
  orderedQueries: readonly { readonly id: string; readonly key: string; readonly query: GoQuery }[],
): GoBatchResult {
  let parsed: GoFactsResponse;
  try {
    parsed = JSON.parse(stdout) as GoFactsResponse;
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    return {
      ok: false,
      message: `snib-facts produced invalid JSON output: ${msg}`,
    };
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
    return {
      ok: false,
      message: "snib-facts output is not a JSON object",
    };
  }

  if (typeof parsed.release !== "string" || parsed.release !== RELEASE_VERSION) {
    return {
      ok: false,
      message: `snib-facts release mismatch: got "${String(parsed.release ?? "")}", expected "${RELEASE_VERSION}"; install github.com/paintedwolf-ai/snib v${RELEASE_VERSION} in go.mod to match @paintedwolf/snib@${RELEASE_VERSION}`,
    };
  }

  if (typeof parsed.error === "string" && parsed.error !== "") {
    return {
      ok: false,
      message: parsed.error,
    };
  }

  if (!Array.isArray(parsed.results)) {
    return {
      ok: false,
      message: "snib-facts response is missing results array",
    };
  }

  const expectedById = new Map<string, { readonly key: string; readonly query: GoQuery }>();
  for (const entry of orderedQueries) {
    expectedById.set(entry.id, { key: entry.key, query: entry.query });
  }

  const seenIds = new Set<string>();
  const byKey = new Map<string, GoQueryResult>();

  for (const rawEntry of parsed.results) {
    if (!rawEntry || typeof rawEntry !== "object" || Array.isArray(rawEntry)) {
      return { ok: false, message: "snib-facts response contains non-object result entry" };
    }
    const entry = rawEntry as GoFactsResponseEntry;
    if (typeof entry.id !== "string" || !expectedById.has(entry.id)) {
      return {
        ok: false,
        message: `snib-facts response contains unknown query id "${String(entry.id)}"`,
      };
    }
    if (seenIds.has(entry.id)) {
      return {
        ok: false,
        message: `snib-facts response contains duplicate query id "${entry.id}"`,
      };
    }
    seenIds.add(entry.id);

    const hasItems = entry.items !== undefined;
    const hasFinding = entry.finding !== undefined;
    if (hasItems === hasFinding) {
      return {
        ok: false,
        message: `snib-facts response for "${entry.id}" must contain exactly one of items or finding`,
      };
    }

    const expected = expectedById.get(entry.id)!;
    if (hasItems) {
      if (!Array.isArray(entry.items)) {
        return {
          ok: false,
          message: `snib-facts response for "${entry.id}" has non-array items`,
        };
      }
      const proj = queryProjection(expected.query);
      const items: Item[] = [];
      for (const rawItem of entry.items) {
        if (
          !rawItem ||
          typeof rawItem !== "object" ||
          typeof rawItem.key !== "string" ||
          typeof rawItem.file !== "string" ||
          typeof rawItem.line !== "number" ||
          !Number.isInteger(rawItem.line) ||
          rawItem.line < 0 ||
          typeof rawItem.column !== "number" ||
          !Number.isInteger(rawItem.column) ||
          rawItem.column < 0
        ) {
          return {
            ok: false,
            message: `snib-facts response for "${entry.id}" contains malformed item`,
          };
        }
        items.push({
          key: rawItem.key,
          file: rawItem.file,
          line: rawItem.line,
          column: rawItem.column,
          derived: rawItem.derived === true,
          projection: proj,
        });
      }
      byKey.set(expected.key, { ok: true, items });
    } else {
      const f = entry.finding!;
      if (
        !f ||
        typeof f !== "object" ||
        typeof f.kind !== "string" ||
        !VALID_FINDING_KINDS.has(f.kind as OutcomeKind) ||
        typeof f.file !== "string" ||
        typeof f.line !== "number" ||
        !Number.isInteger(f.line) ||
        f.line < 0 ||
        typeof f.column !== "number" ||
        !Number.isInteger(f.column) ||
        f.column < 0 ||
        typeof f.message !== "string"
      ) {
        return {
          ok: false,
          message: `snib-facts response for "${entry.id}" contains malformed finding`,
        };
      }
      const site: Site | undefined =
        f.file !== "" || f.line > 0 || f.column > 0
          ? { file: f.file, line: f.line, column: f.column }
          : undefined;
      byKey.set(expected.key, {
        ok: false,
        failure: {
          kind: f.kind as OutcomeKind,
          site,
          message: f.message,
        },
      });
    }
  }

  if (seenIds.size !== expectedById.size) {
    return {
      ok: false,
      message: `snib-facts response incomplete: got ${seenIds.size} of ${expectedById.size} queries`,
    };
  }

  return { ok: true, byKey };
}

function executeGoFacts(
  corpusRoot: string,
  moduleRel: string,
  queries: readonly GoQuery[],
): Promise<GoBatchResult> {
  const ordered: { readonly id: string; readonly key: string; readonly query: GoQuery }[] = [];
  const seenKeys = new Set<string>();
  for (const q of queries) {
    const k = queryKey(q);
    if (seenKeys.has(k)) continue;
    seenKeys.add(k);
    ordered.push({ id: `q${ordered.length}`, key: k, query: q });
  }

  const moduleAbs = path.resolve(corpusRoot, moduleRel);
  if (!fs.existsSync(moduleAbs) || !fs.statSync(moduleAbs).isDirectory()) {
    return Promise.resolve({
      ok: false,
      message: `Go module directory "${moduleRel}" does not exist; configure go.module and ensure go.mod requires github.com/paintedwolf-ai/snib v${RELEASE_VERSION}`,
    });
  }

  const req: GoFactsRequest = {
    release: RELEASE_VERSION,
    root: corpusRoot,
    module: moduleRel === "." ? "" : moduleRel,
    queries: ordered.map((e) => toRequestQuery(e.id, e.query)),
  };
  const payload = JSON.stringify(req);

  const override = runnerOverride;
  const cmd = override?.command ?? "go";
  const args = override?.args ?? ["run", "github.com/paintedwolf-ai/snib/cmd/snib-facts"];
  const timeoutMs = override?.timeoutMs ?? DEFAULT_TIMEOUT_MS;
  const env = override?.env ?? process.env;

  return new Promise<GoBatchResult>((resolve) => {
    let settled = false;
    const finish = (res: GoBatchResult): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(res);
    };

    override?.onSpawn?.();

    const child = spawn(cmd, args, {
      cwd: moduleAbs,
      env,
      shell: false,
      stdio: ["pipe", "pipe", "pipe"],
    });

    const stdoutChunks: Buffer[] = [];
    const stderrChunks: Buffer[] = [];

    child.stdout.on("data", (chunk: Buffer) => stdoutChunks.push(chunk));
    child.stderr.on("data", (chunk: Buffer) => stderrChunks.push(chunk));

    const timer = setTimeout(() => {
      try {
        child.kill("SIGKILL");
      } catch {
        // Ignore kill race.
      }
      finish({
        ok: false,
        message: `snib-facts timed out after ${timeoutMs}ms; ensure the Go toolchain is installed and go.mod requires github.com/paintedwolf-ai/snib v${RELEASE_VERSION}`,
      });
    }, timeoutMs);
    timer.unref?.();

    child.on("error", (err: NodeJS.ErrnoException) => {
      if (err.code === "ENOENT") {
        finish({
          ok: false,
          message: `go not found in PATH; install the Go toolchain (Go 1.23 or later) to read Go facts`,
        });
        return;
      }
      finish({
        ok: false,
        message: `failed to launch snib-facts: ${err.message}; install the Go toolchain and require github.com/paintedwolf-ai/snib v${RELEASE_VERSION} in go.mod`,
      });
    });

    child.on("close", (code, signal) => {
      const stdout = Buffer.concat(stdoutChunks).toString("utf8");
      const stderr = Buffer.concat(stderrChunks).toString("utf8").trim();

      if (code !== 0) {
        // Check if stdout still contains a structured JSON error or release mismatch.
        if (stdout.trim() !== "") {
          try {
            const parsed = JSON.parse(stdout) as GoFactsResponse;
            if (parsed && typeof parsed === "object") {
              if (typeof parsed.release === "string" && parsed.release !== RELEASE_VERSION) {
                finish({
                  ok: false,
                  message: `snib-facts release mismatch: got "${parsed.release}", expected "${RELEASE_VERSION}"; install github.com/paintedwolf-ai/snib v${RELEASE_VERSION} in go.mod to match @paintedwolf/snib@${RELEASE_VERSION}`,
                });
                return;
              }
              if (typeof parsed.error === "string" && parsed.error !== "") {
                finish({ ok: false, message: parsed.error });
                return;
              }
            }
          } catch {
            // Fall through to stderr-based error.
          }
        }
        const detail = stderr || (signal ? `killed by signal ${signal}` : `exit code ${String(code)}`);
        const needsSnibHint =
          detail.includes("no required module provides package") ||
          detail.includes("cannot find package") ||
          detail.includes("go.mod file not found");
        const installHint = needsSnibHint
          ? `; add github.com/paintedwolf-ai/snib v${RELEASE_VERSION} to go.mod`
          : `; ensure the Go toolchain is installed and go.mod requires github.com/paintedwolf-ai/snib v${RELEASE_VERSION}`;
        finish({
          ok: false,
          message: `snib-facts failed (${detail})${installHint}`,
        });
        return;
      }

      finish(parseAndValidateResponse(stdout, ordered));
    });

    child.stdin.on("error", () => {
      // Ignore EPIPE if child exited early; close handler will report the error.
    });
    child.stdin.end(payload, "utf8");
  });
}

export class GoFactsSession {
  private readonly corpusRoot: string;
  private readonly moduleRel: string | null;
  private readonly configError: string | null;
  private readonly explicitQueries: readonly GoQuery[] | undefined;
  private readonly declaredKeys: ReadonlySet<string> | undefined;
  private activeQueries: readonly GoQuery[] | undefined;
  private activeKeys: ReadonlySet<string> | undefined;
  private batchPromise: Promise<GoBatchResult> | undefined;

  constructor(corpusRoot: string, options: GoOptions | undefined) {
    this.corpusRoot = corpusRoot;
    if (options === undefined) {
      this.moduleRel = null;
      this.configError =
        "Go facts requested but session was opened without go options (pass go: { module: ... } to open())";
      return;
    }
    const normMod = normalizeGoModule(options.module);
    if (normMod === null) {
      this.moduleRel = null;
      this.configError = `invalid go.module path "${String(options.module)}"`;
      return;
    }
    this.moduleRel = normMod;

    if (options.queries !== undefined) {
      if (!Array.isArray(options.queries)) {
        this.configError = "go.queries must be an array of GoQuery objects";
        return;
      }
      const cloned: GoQuery[] = [];
      const keys = new Set<string>();
      for (const q of options.queries) {
        const err = validateGoQuery(q);
        if (err !== null) {
          this.configError = err;
          return;
        }
        const c = cloneQuery(q);
        cloned.push(c);
        keys.add(queryKey(c));
      }
      this.explicitQueries = Object.freeze(cloned);
      this.declaredKeys = keys;
      this.activeQueries = this.explicitQueries;
      this.activeKeys = keys;
    }

    this.configError = null;
  }

  query(q: GoQuery): Promise<GoQueryResult> {
    if (this.configError !== null) {
      return Promise.resolve({
        ok: false,
        failure: { kind: "error", site: undefined, message: this.configError },
      });
    }

    const validationErr = validateGoQuery(q);
    if (validationErr !== null) {
      return Promise.resolve({
        ok: false,
        failure: { kind: "error", site: undefined, message: validationErr },
      });
    }

    const cloned = cloneQuery(q);
    const key = queryKey(cloned);

    if (this.activeKeys !== undefined) {
      if (!this.activeKeys.has(key)) {
        return Promise.resolve({
          ok: false,
          failure: {
            kind: "error",
            site: undefined,
            message: `undeclared Go query ${describeQuery(cloned)}: declare all Go queries in open({ go: { module, queries } })`,
          },
        });
      }
    } else {
      // Omitting go.queries implies a singleton batch for the first request.
      this.activeQueries = Object.freeze([cloned]);
      this.activeKeys = new Set([key]);
    }

    if (this.batchPromise === undefined) {
      this.batchPromise = executeGoFacts(
        this.corpusRoot,
        this.moduleRel!,
        this.activeQueries!,
      );
    }

    return this.batchPromise.then((batch) => {
      if (!batch.ok) {
        return {
          ok: false,
          failure: { kind: "error", site: undefined, message: batch.message },
        };
      }
      const entry = batch.byKey.get(key);
      if (!entry) {
        return {
          ok: false,
          failure: {
            kind: "error",
            site: undefined,
            message: `missing Go fact result for ${describeQuery(cloned)}`,
          },
        };
      }
      return entry;
    });
  }
}
