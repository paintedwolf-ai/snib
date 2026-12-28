import path from "node:path";
import type ts from "typescript";
import type { Site } from "./types.js";

/**
 * Compares two strings in UTF-8 byte order (matching Go's string `<` order).
 * JavaScript's `<` compares UTF-16 code units, which orders high-BMP code points
 * (U+E000..U+FFFF) after supplementary-plane code points (U+10000..U+10FFFF).
 */
export function compareUtf8(a: string, b: string): number {
  if (a === b) return 0;
  return Buffer.compare(Buffer.from(a, "utf8"), Buffer.from(b, "utf8"));
}

/**
 * Returns true if `s` is empty or consists solely of Unicode White_Space
 * code points (includes U+0085, excludes U+FEFF).
 */
export function isBlank(s: string): boolean {
  return /^\p{White_Space}*$/u.test(s);
}

/**
 * Trims leading and trailing Unicode White_Space code points (matching Go's
 * strings.TrimSpace, which uses unicode.IsSpace).
 */
export function trimUnicodeSpace(s: string): string {
  return s.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
}

/**
 * Converts a UTF-16 offset in a TypeScript SourceFile to a 1-based line and
 * 1-based UTF-8 byte column.
 */
export function offsetToSite(
  sourceFile: ts.SourceFile,
  corpusRelFile: string,
  offset: number,
  hasUtf8Bom = false,
): Site {
  const { line } = sourceFile.getLineAndCharacterOfPosition(offset);
  const lineStart = sourceFile.getPositionOfLineAndCharacter(line, 0);
  const prefix = sourceFile.text.slice(lineStart, offset);
  const bomOffset =
    hasUtf8Bom && line === 0 && sourceFile.text.charCodeAt(0) !== 0xfeff ? 3 : 0;
  const byteColumn = Buffer.byteLength(prefix, "utf8") + bomOffset + 1;
  return {
    file: corpusRelFile,
    line: line + 1,
    column: byteColumn,
  };
}

/**
 * Validates that a corpus-relative path uses forward slashes, is relative,
 * has no empty/dot/parent segments, and does not escape the corpus root.
 */
export function isValidCorpusRel(rel: string): boolean {
  if (rel === "" || rel === "." || rel.includes("\\") || rel.startsWith("/") || rel.endsWith("/")) {
    return false;
  }
  if (/^[A-Za-z]:/.test(rel)) {
    return false;
  }
  const parts = rel.split("/");
  for (const part of parts) {
    if (part === "" || part === "." || part === "..") {
      return false;
    }
  }
  return true;
}

/**
 * Normalizes a corpus-relative path to POSIX forward slashes after verifying it
 * stays within the corpus root. Returns null if invalid.
 */
export function normalizeCorpusRel(rel: string): string | null {
  if (rel === "" || rel.includes("\\")) {
    return null;
  }
  const normalized = path.posix.normalize(rel);
  if (!isValidCorpusRel(normalized)) {
    return null;
  }
  return normalized;
}
