import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { parseStrictJson } from "./json-scanner.js";
import type {
  GoBuildContext,
  GoOptions,
  GoProjection,
  GoQuery,
  Item,
  OutcomeKind,
  Site,
} from "./types.js";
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

interface GoFactsBuildContext {
  readonly goos?: string;
  readonly goarch?: string;
  readonly tags?: readonly string[];
  readonly cgo?: boolean;
}

interface GoFactsRequest {
  readonly release: string;
  readonly root: string;
  readonly module: string;
  readonly buildContext?: GoFactsBuildContext;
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
  if (typeof mod !== "string" || LONE_SURROGATE_RE.test(mod)) return null;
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
  if (typeof q.pkg !== "string" || isBlank(q.pkg) || LONE_SURROGATE_RE.test(q.pkg)) {
    return "Go query requires a valid nonblank pkg";
  }
  switch (q.kind) {
    case "string_constants":
      if (typeof q.type !== "string" || isBlank(q.type) || LONE_SURROGATE_RE.test(q.type)) {
        return "go.stringConstants requires a valid nonblank type name";
      }
      if (q.projection !== "value" && q.projection !== "identity") {
        return `go.stringConstants invalid projection "${String(q.projection)}"`;
      }
      return null;
    case "array_keys":
      if (typeof q.symbol !== "string" || isBlank(q.symbol) || LONE_SURROGATE_RE.test(q.symbol)) {
        return "go.arrayKeys requires a valid nonblank symbol name";
      }
      if (typeof q.field !== "string" || isBlank(q.field) || LONE_SURROGATE_RE.test(q.field)) {
        return "go.arrayKeys requires a valid nonblank field name";
      }
      if (q.projection !== "value" && q.projection !== "identity") {
        return `go.arrayKeys invalid projection "${String(q.projection)}"`;
      }
      return null;
    case "map_keys":
      if (typeof q.symbol !== "string" || isBlank(q.symbol) || LONE_SURROGATE_RE.test(q.symbol)) {
        return "go.mapKeys requires a valid nonblank symbol name";
      }
      if (q.projection !== "value" && q.projection !== "identity") {
        return `go.mapKeys invalid projection "${String(q.projection)}"`;
      }
      return null;
    case "strings":
      if (typeof q.symbol !== "string" || isBlank(q.symbol) || LONE_SURROGATE_RE.test(q.symbol)) {
        return "go.strings requires a valid nonblank symbol name";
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

const LONE_SURROGATE_RE = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/;

function hasUnpairedSurrogateEscape(rawJson: string): boolean {
  for (let i = 0; i < rawJson.length; i++) {
    if (rawJson[i] !== "\\") continue;
    const next = rawJson[i + 1];
    if (next === "\\") {
      i++;
      continue;
    }
    if (next === "u" && i + 5 < rawJson.length) {
      const hex = rawJson.slice(i + 2, i + 6);
      if (/^[0-9a-fA-F]{4}$/.test(hex)) {
        const code = Number.parseInt(hex, 16);
        if (code >= 0xd800 && code <= 0xdbff) {
          // High surrogate: must be immediately followed by \uDC00..\uDFFF.
          if (
            rawJson[i + 6] === "\\" &&
            rawJson[i + 7] === "u" &&
            i + 11 < rawJson.length &&
            /^[0-9a-fA-F]{4}$/.test(rawJson.slice(i + 8, i + 12))
          ) {
            const low = Number.parseInt(rawJson.slice(i + 8, i + 12), 16);
            if (low >= 0xdc00 && low <= 0xdfff) {
              i += 11;
              continue;
            }
          }
          return true;
        }
        if (code >= 0xdc00 && code <= 0xdfff) {
          return true;
        }
        i += 5;
      }
    }
  }
  return false;
}

function decodeUtf8Strict(buf: Buffer): string | null {
  try {
    return new TextDecoder("utf-8", { fatal: true }).decode(buf);
  } catch {
    return null;
  }
}

const ROOT_KEYS = new Set(["release", "error", "results"]);
const ENTRY_KEYS = new Set(["id", "items", "finding"]);
const ITEM_KEYS = new Set(["key", "file", "line", "column", "derived"]);
const FINDING_KEYS = new Set(["kind", "file", "line", "column", "message"]);

function hasOnlyKeys(obj: object, allowed: ReadonlySet<string>): boolean {
  for (const k of Object.keys(obj)) {
    if (!allowed.has(k)) return false;
  }
  return true;
}

function parseAndValidateResponse(
  stdoutBuf: Buffer,
  orderedQueries: readonly { readonly id: string; readonly key: string; readonly query: GoQuery }[],
): GoBatchResult {
  const stdout = decodeUtf8Strict(stdoutBuf);
  if (stdout === null) {
    return {
      ok: false,
      message: "snib-facts produced invalid UTF-8 output",
    };
  }
  if (hasUnpairedSurrogateEscape(stdout)) {
    return {
      ok: false,
      message: "snib-facts output contains an unpaired UTF-16 surrogate escape",
    };
  }
  try {
    // Rejects duplicate object keys recursively, trailing content, and malformed RFC 8259 JSON.
    parseStrictJson("snib-facts", stdoutBuf);
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    return {
      ok: false,
      message: `snib-facts produced invalid JSON output: ${msg}`,
    };
  }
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
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed) || !hasOnlyKeys(parsed, ROOT_KEYS)) {
    return {
      ok: false,
      message: "snib-facts output is not a valid response object",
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
    if (!rawEntry || typeof rawEntry !== "object" || Array.isArray(rawEntry) || !hasOnlyKeys(rawEntry, ENTRY_KEYS)) {
      return { ok: false, message: "snib-facts response contains malformed result entry" };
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
          Array.isArray(rawItem) ||
          !hasOnlyKeys(rawItem, ITEM_KEYS) ||
          typeof rawItem.key !== "string" ||
          LONE_SURROGATE_RE.test(rawItem.key) ||
          typeof rawItem.file !== "string" ||
          !isValidCorpusRel(rawItem.file) ||
          typeof rawItem.line !== "number" ||
          !Number.isInteger(rawItem.line) ||
          rawItem.line < 1 ||
          typeof rawItem.column !== "number" ||
          !Number.isInteger(rawItem.column) ||
          rawItem.column < 1 ||
          typeof rawItem.derived !== "boolean"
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
          derived: rawItem.derived,
          projection: proj,
        });
      }
      byKey.set(expected.key, { ok: true, items });
    } else {
      const f = entry.finding!;
      if (
        !f ||
        typeof f !== "object" ||
        Array.isArray(f) ||
        !hasOnlyKeys(f, FINDING_KEYS) ||
        typeof f.kind !== "string" ||
        !VALID_FINDING_KINDS.has(f.kind as OutcomeKind) ||
        typeof f.file !== "string" ||
        (f.file !== "" && !isValidCorpusRel(f.file)) ||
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

interface GoListModuleInfo {
  readonly Path?: string;
  readonly Version?: string;
  readonly Main?: boolean;
}

interface ActiveProcess {
  readonly cancel: () => void;
  readonly exited: Promise<void>;
}

function hasGoWork(moduleAbs: string, corpusRoot: string): boolean {
  const absRoot = path.resolve(corpusRoot);
  let cur = path.resolve(moduleAbs);
  for (;;) {
    if (fs.existsSync(path.join(cur, "go.work"))) {
      return true;
    }
    if (cur === absRoot) break;
    const parent = path.dirname(cur);
    if (parent === cur) break;
    const rel = path.relative(absRoot, parent);
    if (rel.startsWith("..") || path.isAbsolute(rel)) break;
    cur = parent;
  }
  return false;
}

function layoutDiagnosticSuffix(moduleAbs: string, corpusRoot: string): string {
  const hints: string[] = [];
  if (hasGoWork(moduleAbs, corpusRoot)) {
    hints.push(
      `detected go.work: Go workspaces are not supported (GOWORK=off); use a standalone go.mod requiring github.com/paintedwolf-ai/snib v${RELEASE_VERSION}`,
    );
  }
  if (fs.existsSync(path.join(moduleAbs, "vendor"))) {
    hints.push(
      `detected vendor/: vendor-only layouts are not supported (-mod=readonly); use a standalone go.mod with github.com/paintedwolf-ai/snib v${RELEASE_VERSION} available in the module cache or via replace`,
    );
  }
  return hints.length > 0 ? ` (${hints.join("; ")})` : "";
}

function killProcessGroup(pid: number | undefined, child: ReturnType<typeof spawn>, useProcessGroup: boolean): void {
  if (useProcessGroup && pid !== undefined) {
    try {
      process.kill(-pid, "SIGKILL");
    } catch {
      // Ignore kill race.
    }
  }
  try {
    child.kill("SIGKILL");
  } catch {
    // Ignore kill race.
  }
}

function verifySnibModuleVersion(
  goBin: string,
  moduleAbs: string,
  corpusRoot: string,
  env: NodeJS.ProcessEnv,
  timeoutMs: number,
  activeProcs: Set<ActiveProcess>,
  isClosed: () => boolean,
): Promise<string | null> {
  if (isClosed()) {
    return Promise.resolve("session closed while verifying Go module");
  }
  return new Promise<string | null>((resolve) => {
    let settled = false;
    let resolveExited!: () => void;
    const exited = new Promise<void>((r) => {
      resolveExited = r;
    });

    const finish = (errMsg: string | null): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(errMsg);
    };

    const useProcessGroup = process.platform !== "win32";
    const child = spawn(goBin, ["list", "-mod=readonly", "-m", "-json", "github.com/paintedwolf-ai/snib"], {
      cwd: moduleAbs,
      env,
      shell: false,
      detached: useProcessGroup,
      stdio: ["ignore", "pipe", "pipe"],
    });

    const handle: ActiveProcess = {
      cancel: () => {
        killProcessGroup(child.pid, child, useProcessGroup);
        finish("session closed while verifying Go module");
      },
      exited,
    };
    activeProcs.add(handle);

    const stdoutChunks: Buffer[] = [];
    const stderrChunks: Buffer[] = [];
    child.stdout.on("data", (chunk: Buffer) => stdoutChunks.push(chunk));
    child.stderr.on("data", (chunk: Buffer) => stderrChunks.push(chunk));

    const timer = setTimeout(() => {
      killProcessGroup(child.pid, child, useProcessGroup);
      finish(
        `go list timed out after ${timeoutMs}ms; ensure the Go toolchain is installed and go.mod requires github.com/paintedwolf-ai/snib v${RELEASE_VERSION}`,
      );
    }, timeoutMs);
    timer.unref?.();

    child.on("error", (err: NodeJS.ErrnoException) => {
      activeProcs.delete(handle);
      resolveExited();
      if (err.code === "ENOENT") {
        finish(`go not found in PATH; install the Go toolchain (Go 1.23 or later) to read Go facts`);
        return;
      }
      finish(
        `failed to run go list: ${err.message}; install the Go toolchain and require github.com/paintedwolf-ai/snib v${RELEASE_VERSION} in go.mod`,
      );
    });

    child.on("close", (code, signal) => {
      activeProcs.delete(handle);
      resolveExited();
      const stderr = Buffer.concat(stderrChunks).toString("utf8").trim();
      if (code !== 0) {
        const detail = stderr || (signal ? `killed by signal ${signal}` : `exit code ${String(code)}`);
        const layoutHint = layoutDiagnosticSuffix(moduleAbs, corpusRoot);
        finish(
          `failed to verify github.com/paintedwolf-ai/snib requirement (${detail})${layoutHint}; add github.com/paintedwolf-ai/snib v${RELEASE_VERSION} to a standalone go.mod`,
        );
        return;
      }
      const stdout = Buffer.concat(stdoutChunks).toString("utf8").trim();
      let mod: GoListModuleInfo;
      try {
        mod = JSON.parse(stdout) as GoListModuleInfo;
      } catch {
        finish(
          `failed to parse go list output for github.com/paintedwolf-ai/snib; ensure go.mod requires github.com/paintedwolf-ai/snib v${RELEASE_VERSION}`,
        );
        return;
      }
      if (mod.Main === true) {
        finish(null);
        return;
      }
      const wantVersion = `v${RELEASE_VERSION}`;
      if (mod.Version !== wantVersion) {
        finish(
          `go.mod requires github.com/paintedwolf-ai/snib ${mod.Version || "(none)"}, expected ${wantVersion} to match @paintedwolf/snib@${RELEASE_VERSION}; update go.mod to require github.com/paintedwolf-ai/snib ${wantVersion}`,
        );
        return;
      }
      finish(null);
    });
  });
}

async function executeGoFacts(
  corpusRoot: string,
  moduleRel: string,
  buildContext: GoBuildContext | undefined,
  queries: readonly GoQuery[],
  activeProcs: Set<ActiveProcess>,
  isClosed: () => boolean,
): Promise<GoBatchResult> {
  if (isClosed()) {
    return { ok: false, message: "session closed before Go facts exporter started" };
  }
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
    return {
      ok: false,
      message: `Go module directory "${moduleRel}" does not exist; configure go.module and ensure go.mod requires github.com/paintedwolf-ai/snib v${RELEASE_VERSION}`,
    };
  }

  const req: GoFactsRequest = {
    release: RELEASE_VERSION,
    root: corpusRoot,
    module: moduleRel === "." ? "" : moduleRel,
    ...(buildContext !== undefined ? { buildContext } : {}),
    queries: ordered.map((e) => toRequestQuery(e.id, e.query)),
  };
  const payload = JSON.stringify(req);

  const override = runnerOverride;
  const cmd = override?.command ?? "go";
  // Pass -mod=readonly as a CLI flag so ambient GOFLAGS (e.g. -tags=...) is preserved
  // when buildContext is omitted. Standalone go.mod is required (GOWORK=off).
  const args = override?.args ?? ["run", "-mod=readonly", "github.com/paintedwolf-ai/snib/cmd/snib-facts"];
  const timeoutMs = override?.timeoutMs ?? DEFAULT_TIMEOUT_MS;
  const env: NodeJS.ProcessEnv = {
    ...(override?.env ?? process.env),
    GOWORK: "off",
    GOTOOLCHAIN: "local",
    GOPROXY: "off",
    GONOPROXY: "none",
    GOSUMDB: "off",
  };

  if (cmd === "go" && override?.args === undefined) {
    const modErr = await verifySnibModuleVersion(
      cmd,
      moduleAbs,
      corpusRoot,
      env,
      timeoutMs,
      activeProcs,
      isClosed,
    );
    if (modErr !== null) {
      override?.onSpawn?.();
      return { ok: false, message: modErr };
    }
  }

  if (isClosed()) {
    return { ok: false, message: "session closed while starting Go facts exporter" };
  }

  return new Promise<GoBatchResult>((resolve) => {
    let settled = false;
    let resolveExited!: () => void;
    const exited = new Promise<void>((r) => {
      resolveExited = r;
    });

    const finish = (res: GoBatchResult): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(res);
    };

    override?.onSpawn?.();

    const useProcessGroup = process.platform !== "win32";
    const child = spawn(cmd, args, {
      cwd: moduleAbs,
      env,
      shell: false,
      detached: useProcessGroup,
      stdio: ["pipe", "pipe", "pipe"],
    });

    const handle: ActiveProcess = {
      cancel: () => {
        killProcessGroup(child.pid, child, useProcessGroup);
        finish({ ok: false, message: "session closed while Go facts exporter was running" });
      },
      exited,
    };
    activeProcs.add(handle);

    const stdoutChunks: Buffer[] = [];
    const stderrChunks: Buffer[] = [];

    child.stdout.on("data", (chunk: Buffer) => stdoutChunks.push(chunk));
    child.stderr.on("data", (chunk: Buffer) => stderrChunks.push(chunk));

    const timer = setTimeout(() => {
      killProcessGroup(child.pid, child, useProcessGroup);
      finish({
        ok: false,
        message: `snib-facts timed out after ${timeoutMs}ms; ensure the Go toolchain is installed and go.mod requires github.com/paintedwolf-ai/snib v${RELEASE_VERSION}`,
      });
    }, timeoutMs);
    timer.unref?.();

    child.on("error", (err: NodeJS.ErrnoException) => {
      activeProcs.delete(handle);
      resolveExited();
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
      activeProcs.delete(handle);
      resolveExited();
      const stdoutBuf = Buffer.concat(stdoutChunks);
      const stderr = Buffer.concat(stderrChunks).toString("utf8").trim();

      if (code !== 0) {
        // Check if stdout still contains a structured JSON error or release mismatch.
        const stdoutText = decodeUtf8Strict(stdoutBuf);
        if (stdoutText !== null && stdoutText.trim() !== "") {
          try {
            const parsed = JSON.parse(stdoutText) as GoFactsResponse;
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
        const layoutHint = layoutDiagnosticSuffix(moduleAbs, corpusRoot);
        const needsSnibHint =
          detail.includes("no required module provides package") ||
          detail.includes("cannot find package") ||
          detail.includes("go.mod file not found");
        const installHint = needsSnibHint
          ? `; add github.com/paintedwolf-ai/snib v${RELEASE_VERSION} to a standalone go.mod`
          : `; ensure the Go toolchain is installed and a standalone go.mod requires github.com/paintedwolf-ai/snib v${RELEASE_VERSION}`;
        finish({
          ok: false,
          message: `snib-facts failed (${detail})${layoutHint}${installHint}`,
        });
        return;
      }

      finish(parseAndValidateResponse(stdoutBuf, ordered));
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
  private readonly buildContext: GoBuildContext | undefined;
  private readonly configError: string | null;
  private readonly explicitQueries: readonly GoQuery[] | undefined;
  private readonly declaredKeys: ReadonlySet<string> | undefined;
  private readonly activeProcs = new Set<ActiveProcess>();
  private activeQueries: readonly GoQuery[] | undefined;
  private activeKeys: ReadonlySet<string> | undefined;
  private batchPromise: Promise<GoBatchResult> | undefined;
  private closed = false;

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

    if (options.buildContext !== undefined) {
      const bc = options.buildContext;
      if (
        (bc.goos !== undefined && (typeof bc.goos !== "string" || LONE_SURROGATE_RE.test(bc.goos))) ||
        (bc.goarch !== undefined && (typeof bc.goarch !== "string" || LONE_SURROGATE_RE.test(bc.goarch)))
      ) {
        this.configError = "go.buildContext contains invalid string";
        return;
      }
      if (bc.tags !== undefined) {
        if (!Array.isArray(bc.tags)) {
          this.configError = "go.buildContext.tags must be an array of strings";
          return;
        }
        for (const tag of bc.tags) {
          if (typeof tag !== "string" || LONE_SURROGATE_RE.test(tag)) {
            this.configError = "go.buildContext.tags contains invalid string";
            return;
          }
        }
      }
      this.buildContext = Object.freeze({
        ...(bc.goos !== undefined ? { goos: bc.goos } : {}),
        ...(bc.goarch !== undefined ? { goarch: bc.goarch } : {}),
        ...(bc.tags !== undefined ? { tags: Object.freeze([...bc.tags]) } : {}),
        ...(bc.cgo !== undefined ? { cgo: bc.cgo } : {}),
      });
    }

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
        this.buildContext,
        this.activeQueries!,
        this.activeProcs,
        () => this.closed,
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

  /**
   * Cancels any active Go exporter process group and awaits child exit.
   * Note: if the parent Node process is terminated abruptly (e.g. SIGKILL),
   * close() cannot run and child cleanup is left to the OS.
   */
  async close(): Promise<void> {
    this.closed = true;
    const procs = [...this.activeProcs];
    for (const p of procs) {
      p.cancel();
    }
    await Promise.all(procs.map((p) => p.exited));
  }
}
