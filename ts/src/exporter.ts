import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import process from "node:process";
import type ts from "typescript";
import { type EvidenceResult, TsProject } from "./ts-evidence.js";

export const RELEASE_VERSION = "0.4.0";

interface ExporterQuery {
  readonly id: string;
  readonly kind: "string_union" | "array_keys" | "string_array" | "object_keys";
  readonly file: string;
  readonly symbol: string;
  readonly field?: string;
}

interface ExporterRequest {
  readonly release: string;
  readonly root: string;
  readonly projectDir?: string;
  readonly tsconfig?: string;
  readonly queries: readonly ExporterQuery[];
}

interface ExportedItem {
  readonly key: string;
  readonly file: string;
  readonly line: number;
  readonly column: number;
  readonly derived: boolean;
}

interface ExportedFinding {
  readonly kind: string;
  readonly file: string;
  readonly line: number;
  readonly column: number;
  readonly message: string;
}

interface ExporterQueryResult {
  readonly id: string;
  readonly items?: readonly ExportedItem[];
  readonly finding?: ExportedFinding;
}

interface ExporterResponse {
  readonly release: string;
  readonly compilerVersion?: string;
  readonly error?: string;
  readonly results?: readonly ExporterQueryResult[];
}

async function writeResponse(resp: ExporterResponse, exitCode = 0): Promise<void> {
  const payload = JSON.stringify(resp) + "\n";
  await new Promise<void>((resolve, reject) => {
    process.stdout.write(payload, "utf8", (err) => {
      if (err) reject(err);
      else resolve();
    });
  });
  process.exitCode = exitCode;
}

async function readStdin(): Promise<string> {
  const chunks: Buffer[] = [];
  for await (const chunk of process.stdin) {
    chunks.push(typeof chunk === "string" ? Buffer.from(chunk, "utf8") : chunk);
  }
  return Buffer.concat(chunks).toString("utf8");
}

const LONE_SURROGATE_RE = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/;

function hasLoneSurrogate(s: string): boolean {
  return LONE_SURROGATE_RE.test(s);
}

function loadProjectTypeScript(
  root: string,
  projectDir: string,
): { readonly ok: true; readonly tsLib: typeof ts } | { readonly ok: false; readonly message: string } {
  const absRoot = path.resolve(root);
  const resolveDir = path.resolve(absRoot, projectDir || ".");
  let foundDir: string | undefined;
  let cur = resolveDir;
  for (;;) {
    const candidatePkg = path.join(cur, "node_modules", "typescript", "package.json");
    if (fs.existsSync(candidatePkg)) {
      foundDir = cur;
      break;
    }
    if (cur === absRoot) {
      break;
    }
    const parent = path.dirname(cur);
    if (parent === cur) {
      break;
    }
    const relParent = path.relative(absRoot, parent);
    if (relParent.startsWith("..") || path.isAbsolute(relParent)) {
      break;
    }
    cur = parent;
  }
  if (foundDir === undefined) {
    return {
      ok: false,
      message: `typescript not found in project node_modules for "${projectDir || "."}"; install typescript 6.0 in the project (npm install -D typescript@^6.0.0)`,
    };
  }
  const req = createRequire(path.join(foundDir, "_snib_resolve_.js"));
  let tsLib: typeof ts;
  try {
    tsLib = req("typescript") as typeof ts;
  } catch {
    return {
      ok: false,
      message: `failed to load typescript from node_modules for "${projectDir || "."}"; install typescript 6.0 in the project (npm install -D typescript@^6.0.0)`,
    };
  }
  if (!tsLib || typeof tsLib.version !== "string") {
    return {
      ok: false,
      message: `invalid typescript package in node_modules for "${projectDir || "."}"; install typescript 6.0 (npm install -D typescript@^6.0.0)`,
    };
  }
  const major = Number.parseInt(tsLib.version.split(".")[0] ?? "", 10);
  if (major !== 6) {
    return {
      ok: false,
      message: `typescript ${tsLib.version} is not supported; install typescript 6.0 in the project (npm install -D typescript@^6.0.0)`,
    };
  }
  return { ok: true, tsLib };
}

function runQuery(project: TsProject, q: ExporterQuery): EvidenceResult {
  switch (q.kind) {
    case "string_union":
      return project.stringUnion(q.file, q.symbol);
    case "array_keys":
      if (typeof q.field !== "string" || q.field === "") {
        return {
          ok: false,
          failure: {
            kind: "error",
            site: { file: "", line: 0, column: 0 },
            message: `array_keys query "${q.id}" requires a non-empty field`,
          },
        };
      }
      return project.arrayKeys(q.file, q.symbol, q.field);
    case "string_array":
      return project.stringArray(q.file, q.symbol);
    case "object_keys":
      return project.objectKeys(q.file, q.symbol);
    default:
      return {
        ok: false,
        failure: {
          kind: "error",
          site: { file: "", line: 0, column: 0 },
          message: `unknown query kind "${String((q as { kind?: unknown }).kind)}"`,
        },
      };
  }
}

async function main(): Promise<void> {
  const raw = await readStdin();
  let req: ExporterRequest;
  try {
    req = JSON.parse(raw) as ExporterRequest;
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    await writeResponse({ release: RELEASE_VERSION, error: `invalid JSON request: ${msg}` }, 1);
    return;
  }

  if (!req || typeof req !== "object" || typeof req.root !== "string" || !Array.isArray(req.queries)) {
    await writeResponse({ release: RELEASE_VERSION, error: "invalid exporter request payload" }, 1);
    return;
  }

  if (req.release !== RELEASE_VERSION) {
    await writeResponse(
      {
        release: RELEASE_VERSION,
        error: `snib exporter release mismatch: caller requested ${req.release}, exporter is ${RELEASE_VERSION}`,
      },
      1,
    );
    return;
  }

  const projectDir = req.projectDir && req.projectDir !== "." ? req.projectDir : "";
  const tsconfigName = req.tsconfig && req.tsconfig !== "" ? req.tsconfig : "tsconfig.json";
  const tsconfigRel = projectDir ? path.posix.join(projectDir, tsconfigName) : tsconfigName;

  const loadedTs = loadProjectTypeScript(req.root, projectDir);
  if (!loadedTs.ok) {
    await writeResponse({ release: RELEASE_VERSION, error: loadedTs.message }, 1);
    return;
  }

  let project: TsProject;
  try {
    project = new TsProject(req.root, tsconfigRel, loadedTs.tsLib);
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    await writeResponse({ release: RELEASE_VERSION, error: msg }, 1);
    return;
  }

  const results: ExporterQueryResult[] = [];
  for (const q of req.queries) {
    const res = runQuery(project, q);
    if (res.ok) {
      let surrogateErr: ExportedFinding | undefined;
      for (const it of res.items) {
        if (hasLoneSurrogate(it.key) || hasLoneSurrogate(it.file)) {
          surrogateErr = {
            kind: "error",
            file: hasLoneSurrogate(it.file) ? "" : it.file,
            line: it.line,
            column: it.column,
            message: "extracted TypeScript string contains an unpaired UTF-16 surrogate",
          };
          break;
        }
      }
      if (surrogateErr) {
        results.push({ id: q.id, finding: surrogateErr });
        continue;
      }
      results.push({
        id: q.id,
        items: res.items.map((it) => ({
          key: it.key,
          file: it.file,
          line: it.line,
          column: it.column,
          derived: it.derived === true,
        })),
      });
    } else {
      results.push({
        id: q.id,
        finding: {
          kind: res.failure.kind,
          file: res.failure.site.file,
          line: res.failure.site.line,
          column: res.failure.site.column,
          message: res.failure.message,
        },
      });
    }
  }

  await writeResponse({
    release: RELEASE_VERSION,
    compilerVersion: project.compilerVersion,
    results,
  });
}

void main();
