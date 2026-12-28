export type DataNodeKind = "mapping" | "sequence" | "scalar";

export interface DataMapEntry {
  readonly key: DataNode;
  readonly val: DataNode;
}

export interface DataNode {
  readonly kind: DataNodeKind;
  readonly line: number;
  readonly col: number;
  readonly value: string;
  readonly isString: boolean;
  readonly isNull: boolean;
  readonly plainScalar: boolean;
  readonly entries?: readonly DataMapEntry[];
  readonly elems?: readonly DataNode[];
}

export class DataSiteError extends Error {
  readonly file: string;
  readonly line: number;
  readonly column: number;

  constructor(file: string, line: number, column: number, message: string) {
    super(message);
    this.name = "DataSiteError";
    this.file = file;
    this.line = line;
    this.column = column;
  }
}

/**
 * Strict RFC 8259 JSON scanner over validated UTF-8 bytes.
 * Tracks exact 1-based line and 1-based UTF-8 byte column, rejects duplicate
 * keys anywhere in the document, rejects trailing content, decodes valid
 * surrogate pairs to one character, and rejects unpaired surrogate escapes.
 */
export function parseStrictJson(file: string, raw: Uint8Array): DataNode {
  const s = new JsonScanner(file, raw);
  s.skipWhitespace();
  if (s.pos >= s.len) {
    throw new DataSiteError(file, s.line, s.col, "empty JSON document");
  }
  const root = s.parseValue();
  s.skipWhitespace();
  if (s.pos < s.len) {
    throw new DataSiteError(file, s.line, s.col, "unexpected trailing content in JSON");
  }
  return root;
}

class JsonScanner {
  readonly file: string;
  readonly raw: Uint8Array;
  readonly len: number;
  pos = 0;
  line = 1;
  col = 1; // 1-based UTF-8 byte column

  constructor(file: string, raw: Uint8Array) {
    this.file = file;
    this.raw = raw;
    this.len = raw.length;
  }

  private peek(): number {
    return this.pos < this.len ? this.raw[this.pos]! : -1;
  }

  private advance(): number {
    const b = this.raw[this.pos]!;
    this.pos++;
    if (b === 0x0a) {
      this.line++;
      this.col = 1;
    } else {
      this.col++;
    }
    return b;
  }

  skipWhitespace(): void {
    while (this.pos < this.len) {
      const b = this.raw[this.pos]!;
      if (b === 0x20 || b === 0x09 || b === 0x0a || b === 0x0d) {
        this.advance();
      } else {
        break;
      }
    }
  }

  parseValue(): DataNode {
    this.skipWhitespace();
    const b = this.peek();
    if (b === -1) {
      throw new DataSiteError(this.file, this.line, this.col, "unexpected end of JSON input");
    }
    if (b === 0x7b) return this.parseObject(); // '{'
    if (b === 0x5b) return this.parseArray(); // '['
    if (b === 0x22) return this.parseString(); // '"'
    if (b === 0x74) return this.parseLiteral("true", false); // 't'
    if (b === 0x66) return this.parseLiteral("false", false); // 'f'
    if (b === 0x6e) return this.parseLiteral("null", true); // 'n'
    if (b === 0x2d || (b >= 0x30 && b <= 0x39)) return this.parseNumber();
    throw new DataSiteError(
      this.file,
      this.line,
      this.col,
      `unexpected character 0x${b.toString(16)} in JSON`,
    );
  }

  private parseObject(): DataNode {
    const startLine = this.line;
    const startCol = this.col;
    this.advance(); // '{'
    this.skipWhitespace();

    const entries: DataMapEntry[] = [];
    const seen = new Set<string>();

    if (this.peek() === 0x7d) {
      this.advance(); // '}'
      return {
        kind: "mapping",
        line: startLine,
        col: startCol,
        value: "",
        isString: false,
        isNull: false,
        plainScalar: false,
        entries,
      };
    }

    for (;;) {
      this.skipWhitespace();
      if (this.peek() !== 0x22) {
        throw new DataSiteError(this.file, this.line, this.col, "expected string key in JSON object");
      }
      const keyNode = this.parseString();
      if (seen.has(keyNode.value)) {
        throw new DataSiteError(
          this.file,
          keyNode.line,
          keyNode.col,
          `duplicate JSON key "${keyNode.value}"`,
        );
      }
      seen.add(keyNode.value);

      this.skipWhitespace();
      if (this.peek() !== 0x3a) {
        throw new DataSiteError(this.file, this.line, this.col, "expected ':' after JSON object key");
      }
      this.advance(); // ':'

      const valNode = this.parseValue();
      entries.push({ key: keyNode, val: valNode });

      this.skipWhitespace();
      const next = this.peek();
      if (next === 0x2c) {
        this.advance(); // ','
        continue;
      }
      if (next === 0x7d) {
        this.advance(); // '}'
        break;
      }
      throw new DataSiteError(this.file, this.line, this.col, "expected ',' or '}' in JSON object");
    }

    return {
      kind: "mapping",
      line: startLine,
      col: startCol,
      value: "",
      isString: false,
      isNull: false,
      plainScalar: false,
      entries,
    };
  }

  private parseArray(): DataNode {
    const startLine = this.line;
    const startCol = this.col;
    this.advance(); // '['
    this.skipWhitespace();

    const elems: DataNode[] = [];

    if (this.peek() === 0x5d) {
      this.advance(); // ']'
      return {
        kind: "sequence",
        line: startLine,
        col: startCol,
        value: "",
        isString: false,
        isNull: false,
        plainScalar: false,
        elems,
      };
    }

    for (;;) {
      elems.push(this.parseValue());
      this.skipWhitespace();
      const next = this.peek();
      if (next === 0x2c) {
        this.advance(); // ','
        continue;
      }
      if (next === 0x5d) {
        this.advance(); // ']'
        break;
      }
      throw new DataSiteError(this.file, this.line, this.col, "expected ',' or ']' in JSON array");
    }

    return {
      kind: "sequence",
      line: startLine,
      col: startCol,
      value: "",
      isString: false,
      isNull: false,
      plainScalar: false,
      elems,
    };
  }

  private parseString(): DataNode {
    const startLine = this.line;
    const startCol = this.col;
    this.advance(); // opening '"'

    const chunks: string[] = [];
    let chunkStart = this.pos;

    while (this.pos < this.len) {
      const b = this.raw[this.pos]!;
      if (b === 0x22) {
        if (this.pos > chunkStart) {
          chunks.push(Buffer.from(this.raw.subarray(chunkStart, this.pos)).toString("utf8"));
        }
        this.advance(); // closing '"'
        return {
          kind: "scalar",
          line: startLine,
          col: startCol,
          value: chunks.join(""),
          isString: true,
          isNull: false,
          plainScalar: false,
        };
      }
      if (b < 0x20) {
        throw new DataSiteError(
          this.file,
          this.line,
          this.col,
          "unescaped control character in JSON string",
        );
      }
      if (b === 0x5c) {
        if (this.pos > chunkStart) {
          chunks.push(Buffer.from(this.raw.subarray(chunkStart, this.pos)).toString("utf8"));
        }
        this.advance(); // '\'
        const esc = this.peek();
        if (esc === -1) {
          throw new DataSiteError(this.file, startLine, startCol, "unterminated escape in JSON string");
        }
        this.advance();
        switch (esc) {
          case 0x22: chunks.push('"'); break;
          case 0x5c: chunks.push("\\"); break;
          case 0x2f: chunks.push("/"); break;
          case 0x62: chunks.push("\b"); break;
          case 0x66: chunks.push("\f"); break;
          case 0x6e: chunks.push("\n"); break;
          case 0x72: chunks.push("\r"); break;
          case 0x74: chunks.push("\t"); break;
          case 0x75: {
            const code = this.readHex4(startLine, startCol);
            if (code >= 0xd800 && code <= 0xdbff) {
              // High surrogate must be immediately followed by \uXXXX low surrogate.
              if (this.peek() !== 0x5c) {
                throw new DataSiteError(
                  this.file,
                  startLine,
                  startCol,
                  `unpaired high surrogate escape \\u${code.toString(16).toUpperCase().padStart(4, "0")}`,
                );
              }
              this.advance(); // '\'
              if (this.peek() !== 0x75) {
                throw new DataSiteError(
                  this.file,
                  startLine,
                  startCol,
                  `unpaired high surrogate escape \\u${code.toString(16).toUpperCase().padStart(4, "0")}`,
                );
              }
              this.advance(); // 'u'
              const low = this.readHex4(startLine, startCol);
              if (low < 0xdc00 || low > 0xdfff) {
                throw new DataSiteError(
                  this.file,
                  startLine,
                  startCol,
                  `unpaired high surrogate escape \\u${code.toString(16).toUpperCase().padStart(4, "0")}`,
                );
              }
              const cp = 0x10000 + ((code - 0xd800) << 10) + (low - 0xdc00);
              chunks.push(String.fromCodePoint(cp));
            } else if (code >= 0xdc00 && code <= 0xdfff) {
              throw new DataSiteError(
                this.file,
                startLine,
                startCol,
                `unpaired low surrogate escape \\u${code.toString(16).toUpperCase().padStart(4, "0")}`,
              );
            } else {
              chunks.push(String.fromCodePoint(code));
            }
            break;
          }
          default:
            throw new DataSiteError(
              this.file,
              startLine,
              startCol,
              `invalid escape sequence in JSON string`,
            );
        }
        chunkStart = this.pos;
        continue;
      }
      this.advance();
    }
    throw new DataSiteError(this.file, startLine, startCol, "unterminated JSON string");
  }

  private readHex4(strLine: number, strCol: number): number {
    let val = 0;
    for (let i = 0; i < 4; i++) {
      const b = this.peek();
      let d = -1;
      if (b >= 0x30 && b <= 0x39) d = b - 0x30;
      else if (b >= 0x41 && b <= 0x46) d = b - 0x41 + 10;
      else if (b >= 0x61 && b <= 0x66) d = b - 0x61 + 10;
      if (d === -1) {
        throw new DataSiteError(this.file, strLine, strCol, "invalid \\uXXXX escape in JSON string");
      }
      this.advance();
      val = (val << 4) | d;
    }
    return val;
  }

  private parseLiteral(expected: string, isNull: boolean): DataNode {
    const startLine = this.line;
    const startCol = this.col;
    for (let i = 0; i < expected.length; i++) {
      if (this.peek() !== expected.charCodeAt(i)) {
        throw new DataSiteError(this.file, startLine, startCol, `invalid JSON literal`);
      }
      this.advance();
    }
    return {
      kind: "scalar",
      line: startLine,
      col: startCol,
      value: isNull ? "" : expected,
      isString: false,
      isNull,
      plainScalar: false,
    };
  }

  private parseNumber(): DataNode {
    const startLine = this.line;
    const startCol = this.col;
    const startPos = this.pos;

    if (this.peek() === 0x2d) this.advance(); // '-'
    const first = this.peek();
    if (first === 0x30) {
      this.advance();
    } else if (first >= 0x31 && first <= 0x39) {
      this.advance();
      while (this.peek() >= 0x30 && this.peek() <= 0x39) this.advance();
    } else {
      throw new DataSiteError(this.file, startLine, startCol, "invalid JSON number");
    }

    if (this.peek() === 0x2e) {
      this.advance();
      if (!(this.peek() >= 0x30 && this.peek() <= 0x39)) {
        throw new DataSiteError(this.file, startLine, startCol, "invalid JSON number fraction");
      }
      while (this.peek() >= 0x30 && this.peek() <= 0x39) this.advance();
    }

    if (this.peek() === 0x65 || this.peek() === 0x45) {
      this.advance();
      if (this.peek() === 0x2b || this.peek() === 0x2d) this.advance();
      if (!(this.peek() >= 0x30 && this.peek() <= 0x39)) {
        throw new DataSiteError(this.file, startLine, startCol, "invalid JSON number exponent");
      }
      while (this.peek() >= 0x30 && this.peek() <= 0x39) this.advance();
    }

    const numText = Buffer.from(this.raw.subarray(startPos, this.pos)).toString("utf8");
    return {
      kind: "scalar",
      line: startLine,
      col: startCol,
      value: numText,
      isString: false,
      isNull: false,
      plainScalar: false,
    };
  }
}
