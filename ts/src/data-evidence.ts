import fs from "node:fs/promises";
import path from "node:path";
import {
  isAlias,
  isMap,
  isNode,
  isPair,
  isScalar,
  isSeq,
  parseAllDocuments,
  type Node,
} from "yaml";
import {
  DataSiteError,
  parseStrictJson,
  type DataMapEntry,
  type DataNode,
} from "./json-scanner.js";
import type { EvidenceResult } from "./ts-evidence.js";
import type { Item, Site } from "./types.js";
import { isValidCorpusRel } from "./utf8.js";

type SegKind = "field" | "wildcard" | "seq_only";

interface PathSeg {
  readonly kind: SegKind;
  readonly name: string;
  readonly optional: boolean;
  readonly expandSeq: boolean;
}

interface CstToken {
  readonly type?: string;
  readonly offset?: number;
  readonly start?: readonly CstToken[];
  readonly sep?: readonly CstToken[];
  readonly items?: readonly CstToken[];
}

export type FileSnapshot =
  | { readonly ok: true; readonly bytes: Buffer }
  | {
      readonly ok: false;
      readonly reason: "missing" | "not_file" | "error";
      readonly message: string;
    };

export type ParsedDocOutcome =
  | { readonly ok: true; readonly root: DataNode; readonly isYaml: boolean }
  | {
      readonly ok: false;
      readonly kind: "missing_anchor" | "error";
      readonly site: Site;
      readonly message: string;
    };

/**
 * Per-session cache of raw file snapshots and parsed YAML/JSON documents
 * (including cached failures) so anchors and data queries across paths and
 * rules always observe a single consistent snapshot.
 */
export class DataCache {
  private readonly files = new Map<string, Promise<FileSnapshot>>();
  private readonly docs = new Map<string, Promise<ParsedDocOutcome>>();

  readFile(root: string, file: string): Promise<FileSnapshot> {
    const existing = this.files.get(file);
    if (existing) return existing;
    const promise = readFileSnapshot(root, file);
    this.files.set(file, promise);
    return promise;
  }

  load(root: string, file: string): Promise<ParsedDocOutcome> {
    const existing = this.docs.get(file);
    if (existing) return existing;
    const promise = loadAndParseFile(this, root, file);
    this.docs.set(file, promise);
    return promise;
  }

  clear(): void {
    this.files.clear();
    this.docs.clear();
  }
}

async function readFileSnapshot(root: string, file: string): Promise<FileSnapshot> {
  const abs = path.resolve(root, file);
  let stat: Awaited<ReturnType<typeof fs.stat>>;
  try {
    stat = await fs.stat(abs);
  } catch (err) {
    const code = (err as NodeJS.ErrnoException)?.code;
    if (code === "ENOENT" || code === "ENOTDIR") {
      return { ok: false, reason: "missing", message: `file "${file}" does not exist` };
    }
    const msg = err instanceof Error ? err.message : String(err);
    return { ok: false, reason: "error", message: `stat "${file}": ${msg}` };
  }
  if (!stat.isFile()) {
    return { ok: false, reason: "not_file", message: `"${file}" is not a regular file` };
  }
  try {
    const bytes = await fs.readFile(abs);
    return { ok: true, bytes };
  } catch (err) {
    const code = (err as NodeJS.ErrnoException)?.code;
    if (code === "ENOENT") {
      return { ok: false, reason: "missing", message: `file "${file}" does not exist` };
    }
    const msg = err instanceof Error ? err.message : String(err);
    return { ok: false, reason: "error", message: `read "${file}": ${msg}` };
  }
}

const PATH_NAME_RE = /^[A-Za-z0-9_-]+$/;
const VALID_YAML_PLAIN_RE = /^[A-Za-z_][A-Za-z0-9_./:-]*$/;
const RESERVED_YAML_PLAIN = new Set([
  "null",
  "true",
  "false",
  "yes",
  "no",
  "on",
  "off",
  "~",
]);

function parseSegment(raw: string): PathSeg | string {
  if (raw === "") {
    return "empty path segment";
  }
  let s = raw;
  let expandSeq = false;
  if (s.endsWith("[*]")) {
    expandSeq = true;
    s = s.slice(0, -3);
  }
  if (s === "") {
    if (expandSeq) {
      return { kind: "seq_only", name: "", optional: false, expandSeq: true };
    }
    return "empty path segment";
  }
  if (s === "*") {
    return { kind: "wildcard", name: "", optional: false, expandSeq };
  }
  let optional = false;
  if (s.endsWith("?")) {
    optional = true;
    s = s.slice(0, -1);
  }
  if (s === "") {
    return `invalid path segment "${raw}"`;
  }
  if (!PATH_NAME_RE.test(s)) {
    return `invalid path segment "${raw}": pass an array of literal segments for keys outside [A-Za-z0-9_-]`;
  }
  return { kind: "field", name: s, optional, expandSeq };
}

function parsePath(pathSpec: string | readonly string[]): PathSeg[] | string {
  if (typeof pathSpec === "string") {
    if (pathSpec === "") {
      return "data path must not be empty";
    }
    const parts = pathSpec.split(".");
    const out: PathSeg[] = [];
    for (const part of parts) {
      const seg = parseSegment(part);
      if (typeof seg === "string") {
        return `invalid data path "${pathSpec}": ${seg}`;
      }
      out.push(seg);
    }
    return out;
  }
  if (!Array.isArray(pathSpec) || pathSpec.length === 0) {
    return "data path must contain at least one segment";
  }
  const out: PathSeg[] = [];
  for (const raw of pathSpec) {
    if (raw === "") {
      return `invalid data path segment "${raw}": empty path segment`;
    }
    out.push({ kind: "field", name: raw, optional: false, expandSeq: false });
  }
  return out;
}

/**
 * Validates raw bytes as strict UTF-8. Returns null if valid, or the 1-based
 * line and 1-based UTF-8 byte column of the first invalid byte.
 */
function validateUtf8Bytes(raw: Uint8Array): { line: number; col: number; message: string } | null {
  let line = 1;
  let col = 1;
  let i = 0;
  const len = raw.length;
  while (i < len) {
    const b0 = raw[i]!;
    if (b0 < 0x80) {
      if (b0 === 0x0a) {
        line++;
        col = 1;
      } else {
        col++;
      }
      i++;
      continue;
    }
    let size = 0;
    let cp = 0;
    if ((b0 & 0xe0) === 0xc0) {
      size = 2;
      cp = b0 & 0x1f;
    } else if ((b0 & 0xf0) === 0xe0) {
      size = 3;
      cp = b0 & 0x0f;
    } else if ((b0 & 0xf8) === 0xf0) {
      size = 4;
      cp = b0 & 0x07;
    } else {
      return { line, col, message: `invalid UTF-8 byte 0x${b0.toString(16).padStart(2, "0")}` };
    }
    if (i + size > len) {
      return {
        line,
        col,
        message: `truncated UTF-8 sequence starting with 0x${b0.toString(16).padStart(2, "0")}`,
      };
    }
    for (let j = 1; j < size; j++) {
      const bj = raw[i + j]!;
      if ((bj & 0xc0) !== 0x80) {
        return {
          line,
          col,
          message: `invalid UTF-8 continuation byte 0x${bj.toString(16).padStart(2, "0")}`,
        };
      }
      cp = (cp << 6) | (bj & 0x3f);
    }
    if (
      (size === 2 && cp < 0x80) ||
      (size === 3 && cp < 0x800) ||
      (size === 4 && cp < 0x10000) ||
      (cp >= 0xd800 && cp <= 0xdfff) ||
      cp > 0x10ffff
    ) {
      return {
        line,
        col,
        message: `invalid UTF-8 sequence starting with 0x${b0.toString(16).padStart(2, "0")}`,
      };
    }
    col += size;
    i += size;
  }
  return null;
}

class TextLineIndex {
  private readonly text: string;
  private readonly lineStarts: number[]; // 1-indexed UTF-16 offsets

  constructor(text: string) {
    this.text = text;
    const starts = [0, 0];
    for (let i = 0; i < text.length; i++) {
      if (text.charCodeAt(i) === 0x0a) {
        starts.push(i + 1);
      }
    }
    this.lineStarts = starts;
  }

  offsetToLineCol(utf16Offset: number): { line: number; col: number } {
    const off = Math.max(0, Math.min(utf16Offset, this.text.length));
    let lo = 1;
    let hi = this.lineStarts.length - 1;
    while (lo < hi) {
      const mid = (lo + hi + 1) >>> 1;
      if (this.lineStarts[mid]! <= off) {
        lo = mid;
      } else {
        hi = mid - 1;
      }
    }
    const lineStart = this.lineStarts[lo]!;
    const byteCol = Buffer.byteLength(this.text.slice(lineStart, off), "utf8") + 1;
    return { line: lo, col: byteCol };
  }
}

function isYamlNull(raw: string): boolean {
  return raw === "" || raw === "~" || raw.toLowerCase() === "null";
}

function isValidYamlPlainString(raw: string): boolean {
  if (!VALID_YAML_PLAIN_RE.test(raw)) return false;
  return !RESERVED_YAML_PLAIN.has(raw.toLowerCase());
}

function checkYamlDoubleQuotedEscapes(
  rawToken: string,
): { message: string; offsetDelta: number } | null {
  if (rawToken.length < 2 || rawToken[0] !== '"') return null;
  for (let i = 1; i < rawToken.length; i++) {
    const ch = rawToken[i]!;
    if (ch === '"') return null;
    if (ch !== "\\") continue;
    const escStart = i;
    i++;
    if (i >= rawToken.length) return null;
    const esc = rawToken[i]!;
    if (esc === "/" || esc === "'") {
      return {
        message: `escape sequence \\${esc} is not allowed in YAML`,
        offsetDelta: escStart,
      };
    }
    if (esc === "u") {
      const hex = rawToken.slice(i + 1, i + 5);
      if (hex.length < 4 || !/^[0-9A-Fa-f]{4}$/.test(hex)) {
        return { message: "invalid unicode escape in YAML string", offsetDelta: 0 };
      }
      const code = Number.parseInt(hex, 16);
      i += 4;
      if (code >= 0xd800 && code <= 0xdbff) {
        if (rawToken[i + 1] !== "\\" || rawToken[i + 2] !== "u") {
          return {
            message: `unpaired high surrogate escape \\u${hex.toUpperCase()}`,
            offsetDelta: 0,
          };
        }
        const lowHex = rawToken.slice(i + 3, i + 7);
        if (lowHex.length < 4 || !/^[0-9A-Fa-f]{4}$/.test(lowHex)) {
          return {
            message: `unpaired high surrogate escape \\u${hex.toUpperCase()}`,
            offsetDelta: 0,
          };
        }
        const low = Number.parseInt(lowHex, 16);
        if (low < 0xdc00 || low > 0xdfff) {
          return {
            message: `unpaired high surrogate escape \\u${hex.toUpperCase()}`,
            offsetDelta: 0,
          };
        }
        i += 6;
      } else if (code >= 0xdc00 && code <= 0xdfff) {
        return {
          message: `unpaired low surrogate escape \\u${hex.toUpperCase()}`,
          offsetDelta: 0,
        };
      }
    } else if (esc === "U") {
      const hex = rawToken.slice(i + 1, i + 9);
      if (hex.length < 8 || !/^[0-9A-Fa-f]{8}$/.test(hex)) {
        return { message: "invalid unicode escape in YAML string", offsetDelta: 0 };
      }
      const code = Number.parseInt(hex, 16);
      i += 8;
      if (code >= 0xd800 && code <= 0xdfff) {
        return {
          message: `surrogate code point escape \\U${hex.toUpperCase()}`,
          offsetDelta: 0,
        };
      }
    }
  }
  return null;
}

function findPropTokenOffset(
  propTokens: readonly CstToken[] | undefined,
  kind: "anchor" | "tag" | "map-value-ind",
): number | undefined {
  if (!propTokens) return undefined;
  for (const tok of propTokens) {
    if (tok.type === kind && typeof tok.offset === "number") {
      return tok.offset;
    }
  }
  return undefined;
}

function formatCodePoint(cp: number): string {
  return `U+${cp.toString(16).toUpperCase().padStart(4, "0")}`;
}

/**
 * Validates raw YAML text against snib's portable YAML subset before parsing:
 *  - Rejects leading UTF-8 BOM (U+FEFF) at 1:1 (matching JSON).
 *  - Rejects standalone CR (\r not followed by \n) and raw Unicode line
 *    separators U+0085 (NEL), U+2028 (LS), and U+2029 (PS) at their exact
 *    1-based (line, byteCol); escaped forms inside quoted strings are preserved.
 *  - Rejects raw C0 control characters (0x00-0x08, 0x0B, 0x0C, 0x0E-0x1F),
 *    DEL (0x7F), and raw C1 control characters (U+0080-U+009F) at their exact
 *    1-based (line, byteCol); escaped forms are preserved.
 *  - Rejects YAML directives (%YAML, %TAG, or unknown %... directives in the
 *    document prolog) at (line, 1).
 */
function checkPortableYamlPrologAndChars(file: string, text: string, li: TextLineIndex): void {
  if (text.length > 0 && text.charCodeAt(0) === 0xfeff) {
    throw new DataSiteError(file, 1, 1, "UTF-8 BOM is not allowed in YAML");
  }

  for (let i = 0; i < text.length; i++) {
    const ch = text.charCodeAt(i);
    if (ch === 0x0d) {
      if (text.charCodeAt(i + 1) !== 0x0a) {
        const { line, col } = li.offsetToLineCol(i);
        throw new DataSiteError(file, line, col, "standalone CR line break is not allowed in YAML");
      }
      continue;
    }
    if (ch === 0x0085 || ch === 0x2028 || ch === 0x2029) {
      const { line, col } = li.offsetToLineCol(i);
      throw new DataSiteError(
        file,
        line,
        col,
        `raw Unicode line separator ${formatCodePoint(ch)} is not allowed in YAML`,
      );
    }
    if (
      (ch < 0x20 && ch !== 0x09 && ch !== 0x0a) ||
      ch === 0x7f ||
      (ch >= 0x80 && ch <= 0x9f)
    ) {
      const { line, col } = li.offsetToLineCol(i);
      throw new DataSiteError(
        file,
        line,
        col,
        `raw control character ${formatCodePoint(ch)} is not allowed in YAML`,
      );
    }
  }

  // Reject any YAML directives (%YAML, %TAG, %...) in the document prolog.
  let lineNo = 1;
  for (let i = 0; i < text.length; ) {
    let lineEnd = text.indexOf("\n", i);
    if (lineEnd === -1) lineEnd = text.length;
    let line = text.slice(i, lineEnd);
    if (line.endsWith("\r")) line = line.slice(0, -1);
    if (line.startsWith("%")) {
      throw new DataSiteError(file, lineNo, 1, "YAML directives are not allowed");
    }
    let j = 0;
    while (j < line.length && (line[j] === " " || line[j] === "\t")) j++;
    if (j < line.length && line[j] !== "#") {
      break;
    }
    if (lineEnd >= text.length) break;
    i = lineEnd + 1;
    lineNo++;
  }
}

/**
 * Parses a single YAML document within snib's portable YAML subset.
 *
 * Portable YAML subset refusals (enforced identically in Go and TypeScript):
 *  - Leading UTF-8 BOM, standalone CR, raw Unicode line separators
 *    (U+0085, U+2028, U+2029), raw C0/DEL/C1 control characters, and YAML
 *    directives in the document prolog (see checkPortableYamlPrologAndChars).
 *  - Parser warnings (doc.warnings) are treated as errors.
 *  - Ambiguous flow plain scalars ending with ':' before ',', ']', or '}'
 *    (e.g. {a:, b: x} or [a:]) are rejected; spaced forms like {a: , b: x}
 *    are accepted.
 *  - Non-portable double-quoted escapes \/ and \' are rejected at the escape's
 *    1-based (line, byteCol).
 *  - Multiple documents, aliases, anchors, explicit or bare '!' tags, merge
 *    keys, duplicate keys, non-scalar mapping keys, and unpaired UTF-16
 *    surrogate escapes are rejected.
 *
 * Known limit: error sites for malformed YAML syntax can differ between Go
 * (yaml.v3 does not report column numbers and may omit line numbers) and
 * TypeScript (yaml).
 */
function parseStrictYaml(file: string, text: string): DataNode {
  const li = new TextLineIndex(text);
  checkPortableYamlPrologAndChars(file, text, li);

  const docs = parseAllDocuments(text, {
    strict: true,
    uniqueKeys: false,
    merge: false,
    keepSourceTokens: true,
  });

  if (docs.length === 0) {
    throw new DataSiteError(file, 0, 0, "empty YAML document");
  }
  if (docs.length > 1) {
    throw new DataSiteError(file, 0, 0, "multiple YAML documents are not allowed");
  }

  const doc = docs[0]!;

  if (doc.errors.length > 0) {
    const err = doc.errors[0]!;
    if (err.pos && err.pos.length > 0) {
      const { line, col } = li.offsetToLineCol(err.pos[0]!);
      throw new DataSiteError(file, line, col, `invalid YAML: ${err.message}`);
    }
    throw new DataSiteError(file, 0, 0, `invalid YAML: ${err.message}`);
  }

  if (doc.warnings.length > 0) {
    const warn = doc.warnings[0]!;
    if (warn.pos && warn.pos.length > 0) {
      const { line, col } = li.offsetToLineCol(warn.pos[0]!);
      throw new DataSiteError(file, line, col, `invalid YAML: ${warn.message}`);
    }
    throw new DataSiteError(file, 0, 0, `invalid YAML: ${warn.message}`);
  }

  if (!doc.contents || !isNode(doc.contents)) {
    throw new DataSiteError(file, 0, 0, "empty YAML document");
  }

  checkNoYamlAliases(file, li, doc.contents);
  const docSrc = (doc as { srcToken?: CstToken }).srcToken;
  return convertYamlNode(file, text, li, doc.contents, docSrc?.start, false);
}

function checkNoYamlAliases(file: string, li: TextLineIndex, node: Node): void {
  if (isAlias(node)) {
    const startOff = node.range ? node.range[0] : 0;
    const { line, col } = li.offsetToLineCol(startOff);
    throw new DataSiteError(file, line, col, "YAML aliases are not allowed");
  }
  if (isMap(node)) {
    for (const item of node.items) {
      if (isPair(item)) {
        if (isNode(item.key)) checkNoYamlAliases(file, li, item.key);
        if (isNode(item.value)) checkNoYamlAliases(file, li, item.value);
      }
    }
  } else if (isSeq(node)) {
    for (const elem of node.items) {
      if (isNode(elem)) checkNoYamlAliases(file, li, elem);
    }
  }
}

function convertYamlNode(
  file: string,
  text: string,
  li: TextLineIndex,
  node: Node,
  propTokens: readonly CstToken[] | undefined,
  inFlow: boolean,
): DataNode {
  const startOff = node.range ? node.range[0] : 0;
  const { line, col } = li.offsetToLineCol(startOff);

  if (isAlias(node)) {
    throw new DataSiteError(file, line, col, "YAML aliases are not allowed");
  }

  const maybeAnchor = (node as { anchor?: string }).anchor;
  const hasAnchor = maybeAnchor !== undefined && maybeAnchor !== "";
  const maybeTag = (node as { tag?: string }).tag;
  const hasTag = maybeTag !== undefined && maybeTag !== "";
  if (hasAnchor || hasTag) {
    const anchorOff = hasAnchor ? (findPropTokenOffset(propTokens, "anchor") ?? startOff) : Infinity;
    const tagOff = hasTag ? (findPropTokenOffset(propTokens, "tag") ?? startOff) : Infinity;
    if (tagOff < anchorOff) {
      const pos = li.offsetToLineCol(tagOff);
      throw new DataSiteError(file, pos.line, pos.col, "YAML explicit tags are not allowed");
    }
    if (hasAnchor) {
      const pos = li.offsetToLineCol(anchorOff);
      throw new DataSiteError(file, pos.line, pos.col, "YAML anchors are not allowed");
    }
    const pos = li.offsetToLineCol(tagOff);
    throw new DataSiteError(file, pos.line, pos.col, "YAML explicit tags are not allowed");
  }

  if (isMap(node)) {
    const nodeFlow = inFlow || Boolean((node as { flow?: boolean }).flow);
    const entries: DataMapEntry[] = [];
    const seen = new Set<string>();
    for (const item of node.items) {
      if (!isPair(item) || !isNode(item.key)) {
        throw new DataSiteError(file, line, col, "invalid YAML mapping entry");
      }
      const pairSrc = (item as { srcToken?: CstToken }).srcToken;
      const kOff = item.key.range ? item.key.range[0] : startOff;
      const kPos = li.offsetToLineCol(kOff);
      const colonOff = findPropTokenOffset(pairSrc?.sep, "map-value-ind");
      if (isScalar(item.key) && (item.key.type === "PLAIN" || item.key.type === undefined)) {
        const rawKey = item.key.source ?? String(item.key.value ?? "");
        if (rawKey === "<<") {
          throw new DataSiteError(file, kPos.line, kPos.col, "YAML merge keys are not allowed");
        }
        if (nodeFlow && colonOff !== undefined) {
          const nextCh = text[colonOff + 1];
          if (nextCh === "," || nextCh === "]" || nextCh === "}") {
            throw new DataSiteError(
              file,
              kPos.line,
              kPos.col,
              `ambiguous flow plain scalar "${rawKey}:" ending with ':' is not allowed`,
            );
          }
        }
      }
      const kNode = convertYamlNode(file, text, li, item.key, pairSrc?.start, nodeFlow);
      if (kNode.kind !== "scalar") {
        throw new DataSiteError(file, kPos.line, kPos.col, "non-scalar YAML mapping key is not allowed");
      }
      if (seen.has(kNode.value)) {
        throw new DataSiteError(file, kPos.line, kPos.col, `duplicate YAML key "${kNode.value}"`);
      }
      seen.add(kNode.value);

      let vNode: DataNode;
      if (item.value === null || item.value === undefined) {
        vNode = {
          kind: "scalar",
          line: kPos.line,
          col: kPos.col,
          value: "",
          isString: false,
          isNull: true,
          plainScalar: true,
        };
      } else if (isNode(item.value)) {
        vNode = convertYamlNode(file, text, li, item.value, pairSrc?.sep, nodeFlow);
        if (
          colonOff !== undefined &&
          vNode.kind === "scalar" &&
          vNode.plainScalar &&
          vNode.value === ""
        ) {
          const emptyPos = li.offsetToLineCol(colonOff + 1);
          vNode = { ...vNode, line: emptyPos.line, col: emptyPos.col };
        }
      } else {
        throw new DataSiteError(file, kPos.line, kPos.col, "unsupported YAML mapping value");
      }
      entries.push({ key: kNode, val: vNode });
    }
    return {
      kind: "mapping",
      line,
      col,
      value: "",
      isString: false,
      isNull: false,
      plainScalar: false,
      entries,
    };
  }

  if (isSeq(node)) {
    const nodeFlow = inFlow || Boolean((node as { flow?: boolean }).flow);
    const seqSrc = (node as { srcToken?: CstToken }).srcToken;
    const elems: DataNode[] = [];
    for (let i = 0; i < node.items.length; i++) {
      const elem = node.items[i];
      const elemProps = seqSrc?.items?.[i]?.start;
      if (elem === null || elem === undefined) {
        elems.push({
          kind: "scalar",
          line,
          col,
          value: "",
          isString: false,
          isNull: true,
          plainScalar: true,
        });
      } else if (isNode(elem)) {
        elems.push(convertYamlNode(file, text, li, elem, elemProps, nodeFlow));
      } else {
        throw new DataSiteError(file, line, col, "unsupported YAML sequence element");
      }
    }
    return {
      kind: "sequence",
      line,
      col,
      value: "",
      isString: false,
      isNull: false,
      plainScalar: false,
      elems,
    };
  }

  if (isScalar(node)) {
    const isDoubleQuoted = node.type === "QUOTE_DOUBLE";
    const isSingleQuoted = node.type === "QUOTE_SINGLE";
    const isPlain = node.type === "PLAIN" || node.type === undefined;

    if (isDoubleQuoted) {
      const endOff = node.range ? node.range[1] : text.length;
      const rawTok = text.slice(startOff, endOff);
      const escErr = checkYamlDoubleQuotedEscapes(rawTok);
      if (escErr !== null) {
        const pos = li.offsetToLineCol(startOff + escErr.offsetDelta);
        throw new DataSiteError(file, pos.line, pos.col, escErr.message);
      }
    }

    if (isDoubleQuoted || isSingleQuoted) {
      return {
        kind: "scalar",
        line,
        col,
        value: typeof node.value === "string" ? node.value : String(node.value ?? ""),
        isString: true,
        isNull: false,
        plainScalar: false,
      };
    }

    if (isPlain) {
      const rawText =
        node.source ??
        (node.value === null || node.value === undefined ? "" : String(node.value));
      if (inFlow && rawText.endsWith(":")) {
        throw new DataSiteError(
          file,
          line,
          col,
          `ambiguous flow plain scalar "${rawText}" ending with ':' is not allowed`,
        );
      }
      const isNull = isYamlNull(rawText);
      const isString = isValidYamlPlainString(rawText);
      return {
        kind: "scalar",
        line,
        col,
        value: rawText,
        isString,
        isNull,
        plainScalar: true,
      };
    }

    return {
      kind: "scalar",
      line,
      col,
      value: typeof node.value === "string" ? node.value : String(node.value ?? ""),
      isString: false,
      isNull: false,
      plainScalar: false,
    };
  }

  throw new DataSiteError(file, line, col, "unsupported YAML node");
}

function lookupEntry(node: DataNode, name: string): DataNode | undefined {
  if (!node.entries) return undefined;
  for (const e of node.entries) {
    if (e.key.value === name) return e.val;
  }
  return undefined;
}

function checkStringScalar(file: string, n: DataNode, isYaml: boolean): DataSiteError | null {
  if (n.kind !== "scalar") {
    return new DataSiteError(file, n.line, n.col, "expected a string scalar");
  }
  if (n.isString) {
    return null;
  }
  if (isYaml) {
    if (n.plainScalar) {
      return new DataSiteError(
        file,
        n.line,
        n.col,
        `plain scalar "${n.value}" is not an unambiguous string; quote it`,
      );
    }
    return new DataSiteError(
      file,
      n.line,
      n.col,
      "scalar is not a quoted or valid plain string; quote it",
    );
  }
  return new DataSiteError(file, n.line, n.col, "expected a JSON string");
}

async function loadAndParseFile(
  cache: DataCache,
  root: string,
  file: string,
): Promise<ParsedDocOutcome> {
  const ext = path.posix.extname(file).toLowerCase();
  const isYaml = ext === ".yaml" || ext === ".yml";
  const isJson = ext === ".json";
  if (!isYaml && !isJson) {
    return {
      ok: false,
      kind: "error",
      site: { file, line: 0, column: 0 },
      message: `unsupported data file extension "${ext}" (expected .yaml, .yml, or .json)`,
    };
  }

  const snap = await cache.readFile(root, file);
  if (!snap.ok) {
    return {
      ok: false,
      kind: snap.reason === "missing" || snap.reason === "not_file" ? "missing_anchor" : "error",
      site: { file, line: 0, column: 0 },
      message: snap.message,
    };
  }
  const raw = snap.bytes;

  if (raw.length === 0) {
    return {
      ok: false,
      kind: "error",
      site: { file, line: 0, column: 0 },
      message: isYaml ? "empty YAML document" : "empty JSON document",
    };
  }

  const utf8Err = validateUtf8Bytes(raw);
  if (utf8Err !== null) {
    return {
      ok: false,
      kind: "error",
      site: { file, line: utf8Err.line, column: utf8Err.col },
      message: utf8Err.message,
    };
  }

  try {
    const rootNode = isYaml ? parseStrictYaml(file, raw.toString("utf8")) : parseStrictJson(file, raw);
    return { ok: true, root: rootNode, isYaml };
  } catch (err) {
    if (err instanceof DataSiteError) {
      return {
        ok: false,
        kind: "error",
        site: { file: err.file, line: err.line, column: err.column },
        message: err.message,
      };
    }
    const msg = err instanceof Error ? err.message : String(err);
    return {
      ok: false,
      kind: "error",
      site: { file, line: 0, column: 0 },
      message: msg,
    };
  }
}

export async function queryDataEvidence(
  cache: DataCache,
  root: string,
  file: string,
  pathSpec: string | readonly string[],
  wantKeys: boolean,
): Promise<EvidenceResult> {
  if (!isValidCorpusRel(file)) {
    return {
      ok: false,
      failure: {
        kind: "error",
        site: { file: "", line: 0, column: 0 },
        message: `invalid corpus-relative file path "${file}"`,
      },
    };
  }

  const segs = parsePath(pathSpec);
  if (typeof segs === "string") {
    return {
      ok: false,
      failure: { kind: "error", site: { file, line: 0, column: 0 }, message: segs },
    };
  }

  const doc = await cache.load(root, file);
  if (!doc.ok) {
    return {
      ok: false,
      failure: { kind: doc.kind, site: doc.site, message: doc.message },
    };
  }

  let nodes: DataNode[] = [doc.root];
  for (const seg of segs) {
    const next: DataNode[] = [];
    if (seg.kind === "seq_only") {
      next.push(...nodes);
    } else if (seg.kind === "field") {
      if (!seg.optional) {
        for (const n of nodes) {
          if (n.kind !== "mapping") {
            return {
              ok: false,
              failure: {
                kind: "error",
                site: { file, line: n.line, column: n.col },
                message: `field "${seg.name}" requires a mapping`,
              },
            };
          }
          const child = lookupEntry(n, seg.name);
          if (child === undefined) {
            return {
              ok: false,
              failure: {
                kind: "missing_anchor",
                site: { file, line: n.line, column: n.col },
                message: `required field "${seg.name}" not found`,
              },
            };
          }
          next.push(child);
        }
      } else {
        let matched = 0;
        for (const n of nodes) {
          if (n.kind !== "mapping") {
            return {
              ok: false,
              failure: {
                kind: "error",
                site: { file, line: n.line, column: n.col },
                message: `optional field "${seg.name}" requires a mapping`,
              },
            };
          }
          const child = lookupEntry(n, seg.name);
          if (child === undefined) {
            continue;
          }
          if (child.kind === "scalar" && child.isNull) {
            return {
              ok: false,
              failure: {
                kind: "error",
                site: { file, line: child.line, column: child.col },
                message: `optional field "${seg.name}" is null`,
              },
            };
          }
          matched++;
          next.push(child);
        }
        if (nodes.length > 0 && matched === 0) {
          return {
            ok: false,
            failure: {
              kind: "error",
              site: { file, line: 0, column: 0 },
              message: `optional field "${seg.name}" absent in every branch`,
            },
          };
        }
      }
    } else {
      for (const n of nodes) {
        if (n.kind !== "mapping") {
          return {
            ok: false,
            failure: {
              kind: "error",
              site: { file, line: n.line, column: n.col },
              message: `wildcard '*' requires a mapping`,
            },
          };
        }
        for (const entry of n.entries ?? []) {
          next.push(entry.val);
        }
      }
    }

    if (seg.expandSeq) {
      const expanded: DataNode[] = [];
      for (const n of next) {
        if (n.kind !== "sequence") {
          return {
            ok: false,
            failure: {
              kind: "error",
              site: { file, line: n.line, column: n.col },
              message: `sequence selector '[*]' requires a sequence`,
            },
          };
        }
        for (const elem of n.elems ?? []) {
          expanded.push(elem);
        }
      }
      nodes = expanded;
    } else {
      nodes = next;
    }
  }

  const items: Item[] = [];
  if (wantKeys) {
    for (const n of nodes) {
      if (n.kind !== "mapping") {
        return {
          ok: false,
          failure: {
            kind: "error",
            site: { file, line: n.line, column: n.col },
            message: "keys requires a mapping",
          },
        };
      }
      for (const entry of n.entries ?? []) {
        const err = checkStringScalar(file, entry.key, doc.isYaml);
        if (err !== null) {
          const site: Site = { file: err.file, line: err.line, column: err.column };
          return { ok: false, failure: { kind: "error", site, message: err.message } };
        }
        items.push({
          key: entry.key.value,
          file,
          line: entry.key.line,
          column: entry.key.col,
        });
      }
    }
  } else {
    for (const n of nodes) {
      const err = checkStringScalar(file, n, doc.isYaml);
      if (err !== null) {
        const site: Site = { file: err.file, line: err.line, column: err.column };
        return { ok: false, failure: { kind: "error", site, message: err.message } };
      }
      items.push({
        key: n.value,
        file,
        line: n.line,
        column: n.col,
      });
    }
  }

  return { ok: true, items };
}
