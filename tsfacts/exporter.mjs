// src/exporter.ts
import fs2 from "node:fs";
import { createRequire } from "node:module";
import path3 from "node:path";
import process from "node:process";

// src/ts-evidence.ts
import fs from "node:fs";
import path2 from "node:path";

// src/utf8.ts
import path from "node:path";
function offsetToSite(sourceFile, corpusRelFile, offset) {
  const { line } = sourceFile.getLineAndCharacterOfPosition(offset);
  const lineStart = sourceFile.getPositionOfLineAndCharacter(line, 0);
  const prefix = sourceFile.text.slice(lineStart, offset);
  const byteColumn = Buffer.byteLength(prefix, "utf8") + 1;
  return {
    file: corpusRelFile,
    line: line + 1,
    column: byteColumn
  };
}
function isValidCorpusRel(rel) {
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
function normalizeCorpusRel(rel) {
  if (rel === "" || rel.includes("\\")) {
    return null;
  }
  const normalized = path.posix.normalize(rel);
  if (!isValidCorpusRel(normalized)) {
    return null;
  }
  return normalized;
}

// src/ts-evidence.ts
function fail(kind, site, message) {
  return { ok: false, failure: { kind, site, message } };
}
function fileSite(file) {
  return { file, line: 0, column: 0 };
}
function unwrapExpression(tsLib, expr) {
  let cur = expr;
  for (; ; ) {
    if (tsLib.isParenthesizedExpression(cur)) {
      cur = cur.expression;
    } else if (tsLib.isAsExpression(cur)) {
      cur = cur.expression;
    } else if (tsLib.isSatisfiesExpression(cur)) {
      cur = cur.expression;
    } else {
      return cur;
    }
  }
}
function extractLiteralUnionNodes(tsLib, typeNode) {
  if (tsLib.isParenthesizedTypeNode(typeNode)) {
    return extractLiteralUnionNodes(tsLib, typeNode.type);
  }
  if (tsLib.isLiteralTypeNode(typeNode)) {
    if (tsLib.isStringLiteral(typeNode.literal) || tsLib.isNoSubstitutionTemplateLiteral(typeNode.literal)) {
      return [typeNode.literal];
    }
    return null;
  }
  if (tsLib.isUnionTypeNode(typeNode)) {
    const out = [];
    for (const member of typeNode.types) {
      const sub = extractLiteralUnionNodes(tsLib, member);
      if (sub === null) return null;
      out.push(...sub);
    }
    return out;
  }
  return null;
}
function resolvePropertyName(tsLib, checker, name) {
  if (tsLib.isIdentifier(name) || tsLib.isStringLiteral(name) || tsLib.isNoSubstitutionTemplateLiteral(name)) {
    return { ok: true, key: name.text };
  }
  if (tsLib.isComputedPropertyName(name)) {
    const type = checker.getTypeAtLocation(name.expression);
    if (type.isStringLiteral()) {
      return { ok: true, key: type.value };
    }
    return {
      ok: false,
      reason: `computed property name does not reduce to a single string literal (got ${checker.typeToString(type)})`
    };
  }
  return {
    ok: false,
    reason: `property name is not a string literal or identifier`
  };
}
function resolveSingleStringLiteral(checker, expr) {
  const type = checker.getTypeAtLocation(expr);
  if (type.isStringLiteral()) {
    return { ok: true, value: type.value };
  }
  return {
    ok: false,
    reason: `expression does not resolve to a single string literal type (got ${checker.typeToString(type)})`
  };
}
var TsProject = class {
  root;
  compilerVersion;
  program;
  checker;
  tsLib;
  sourceByNormalizedPath = /* @__PURE__ */ new Map();
  constructor(root, tsconfigRel, tsLib) {
    this.tsLib = tsLib;
    this.root = path2.resolve(root);
    this.compilerVersion = tsLib.version;
    const configPath = path2.resolve(this.root, tsconfigRel);
    if (!fs.existsSync(configPath)) {
      throw new Error(`tsconfig not found: ${tsconfigRel}`);
    }
    const configFile = tsLib.readConfigFile(configPath, tsLib.sys.readFile);
    if (configFile.error) {
      const msg = tsLib.flattenDiagnosticMessageText(configFile.error.messageText, "\n");
      throw new Error(`failed to read tsconfig ${tsconfigRel}: ${msg}`);
    }
    const parsed = tsLib.parseJsonConfigFileContent(
      configFile.config,
      tsLib.sys,
      path2.dirname(configPath),
      void 0,
      configPath
    );
    if (parsed.errors.length > 0) {
      const msg = parsed.errors.map((d) => tsLib.flattenDiagnosticMessageText(d.messageText, "\n")).join("; ");
      throw new Error(`failed to parse tsconfig ${tsconfigRel}: ${msg}`);
    }
    this.program = tsLib.createProgram({
      rootNames: parsed.fileNames,
      options: parsed.options
    });
    this.checker = this.program.getTypeChecker();
    for (const sf of this.program.getSourceFiles()) {
      const resolved = path2.resolve(sf.fileName);
      this.sourceByNormalizedPath.set(resolved, sf);
      try {
        const real = fs.realpathSync(resolved);
        if (real !== resolved) {
          this.sourceByNormalizedPath.set(real, sf);
        }
      } catch {
      }
    }
  }
  path(file) {
    const norm = normalizeCorpusRel(file);
    if (norm === null) {
      throw new Error(`invalid corpus-relative path: "${file}"`);
    }
    const abs = path2.resolve(this.root, norm);
    const sf = this.lookupSourceFile(abs);
    return sf ? sf.fileName : abs;
  }
  lookupSourceFile(absPath) {
    const direct = this.program.getSourceFile(absPath);
    if (direct) return direct;
    const byNorm = this.sourceByNormalizedPath.get(absPath);
    if (byNorm) return byNorm;
    try {
      const real = fs.realpathSync(absPath);
      return this.program.getSourceFile(real) ?? this.sourceByNormalizedPath.get(real);
    } catch {
      return void 0;
    }
  }
  loadSourceFile(file) {
    const normFile = normalizeCorpusRel(file);
    if (normFile === null) {
      return {
        ok: false,
        failure: {
          kind: "error",
          site: fileSite(""),
          message: `invalid corpus-relative file path "${file}"`
        }
      };
    }
    const absPath = path2.resolve(this.root, normFile);
    if (!fs.existsSync(absPath)) {
      return {
        ok: false,
        failure: {
          kind: "missing_anchor",
          site: fileSite(normFile),
          message: `file "${normFile}" does not exist`
        }
      };
    }
    const sourceFile = this.lookupSourceFile(absPath);
    if (!sourceFile) {
      return {
        ok: false,
        failure: {
          kind: "missing_anchor",
          site: fileSite(normFile),
          message: `file "${normFile}" is not part of the TypeScript program`
        }
      };
    }
    const syntaxDiags = this.program.getSyntacticDiagnostics(sourceFile);
    if (syntaxDiags.length > 0) {
      const first = syntaxDiags[0];
      const site = offsetToSite(sourceFile, normFile, first.start);
      const msg = this.tsLib.flattenDiagnosticMessageText(first.messageText, " ");
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site,
          message: `syntax error in "${normFile}": ${msg}`
        }
      };
    }
    return { ok: true, normFile, sourceFile };
  }
  findTopLevelConstDecl(sourceFile, normFile, symbol) {
    const tsLib = this.tsLib;
    const matches = [];
    for (const stmt of sourceFile.statements) {
      if (tsLib.isVariableStatement(stmt)) {
        for (const decl of stmt.declarationList.declarations) {
          if (tsLib.isIdentifier(decl.name) && decl.name.text === symbol) {
            matches.push({ kind: "var", stmt, decl, nameNode: decl.name });
          }
        }
      } else if ((tsLib.isFunctionDeclaration(stmt) || tsLib.isClassDeclaration(stmt) || tsLib.isEnumDeclaration(stmt)) && stmt.name && stmt.name.text === symbol) {
        matches.push({ kind: "other", nameNode: stmt.name });
      }
    }
    if (matches.length === 0) {
      return {
        ok: false,
        failure: {
          kind: "missing_anchor",
          site: fileSite(normFile),
          message: `top-level declaration "${symbol}" not found in "${normFile}"`
        }
      };
    }
    if (matches.length > 1) {
      const second = matches[1];
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: offsetToSite(sourceFile, normFile, second.nameNode.getStart(sourceFile)),
          message: `ambiguous duplicate top-level declaration "${symbol}" in "${normFile}"`
        }
      };
    }
    const only = matches[0];
    if (only.kind !== "var") {
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: offsetToSite(sourceFile, normFile, only.nameNode.getStart(sourceFile)),
          message: `"${symbol}" is not a const variable declaration`
        }
      };
    }
    const isConst = (only.stmt.declarationList.flags & tsLib.NodeFlags.Const) !== 0;
    if (!isConst) {
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: offsetToSite(sourceFile, normFile, only.nameNode.getStart(sourceFile)),
          message: `"${symbol}" must be declared with const, not let or var`
        }
      };
    }
    if (!only.decl.initializer) {
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: offsetToSite(sourceFile, normFile, only.nameNode.getStart(sourceFile)),
          message: `"${symbol}" has no initializer`
        }
      };
    }
    return { ok: true, decl: only.decl, initializer: only.decl.initializer };
  }
  stringUnion(file, symbol) {
    const loaded = this.loadSourceFile(file);
    if (!loaded.ok) return loaded;
    const { normFile, sourceFile } = loaded;
    const tsLib = this.tsLib;
    const typeMatches = [];
    for (const stmt of sourceFile.statements) {
      if ((tsLib.isTypeAliasDeclaration(stmt) || tsLib.isInterfaceDeclaration(stmt) || tsLib.isClassDeclaration(stmt) || tsLib.isEnumDeclaration(stmt)) && stmt.name && stmt.name.text === symbol) {
        typeMatches.push(stmt);
      }
    }
    if (typeMatches.length === 0) {
      return fail(
        "missing_anchor",
        fileSite(normFile),
        `top-level type alias "${symbol}" not found in "${normFile}"`
      );
    }
    if (typeMatches.length > 1) {
      const second = typeMatches[1];
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, second.name.getStart(sourceFile)),
        `ambiguous duplicate top-level type declaration "${symbol}" in "${normFile}"`
      );
    }
    const match = typeMatches[0];
    if (!tsLib.isTypeAliasDeclaration(match)) {
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, match.name.getStart(sourceFile)),
        `top-level declaration "${symbol}" is not a type alias`
      );
    }
    const alias = match;
    const aliasSite = offsetToSite(sourceFile, normFile, alias.name.getStart(sourceFile));
    if (alias.typeParameters && alias.typeParameters.length > 0) {
      return fail(
        "unresolved",
        aliasSite,
        `type alias "${symbol}" has type parameters`
      );
    }
    const literalNodes = extractLiteralUnionNodes(tsLib, alias.type);
    if (literalNodes !== null) {
      const items = literalNodes.map((lit) => ({
        key: lit.text,
        ...offsetToSite(sourceFile, normFile, lit.getStart(sourceFile)),
        derived: false
      }));
      return { ok: true, items };
    }
    const resolvedType = this.checker.getTypeAtLocation(alias);
    if (resolvedType.isStringLiteral()) {
      return {
        ok: true,
        items: [{ key: resolvedType.value, ...aliasSite, derived: true }]
      };
    }
    if (resolvedType.isUnion()) {
      const items = [];
      for (const member of resolvedType.types) {
        if (!member.isStringLiteral()) {
          return fail(
            "unresolved",
            aliasSite,
            `type alias "${symbol}" has non-string-literal member "${this.checker.typeToString(member)}"`
          );
        }
        items.push({ key: member.value, ...aliasSite, derived: true });
      }
      return { ok: true, items };
    }
    return fail(
      "unresolved",
      aliasSite,
      `type alias "${symbol}" does not resolve to a union of string literals (got ${this.checker.typeToString(resolvedType)})`
    );
  }
  arrayKeys(file, symbol, field) {
    const loaded = this.loadSourceFile(file);
    if (!loaded.ok) return loaded;
    const { normFile, sourceFile } = loaded;
    const found = this.findTopLevelConstDecl(sourceFile, normFile, symbol);
    if (!found.ok) return found;
    const tsLib = this.tsLib;
    const unwrapped = unwrapExpression(tsLib, found.initializer);
    if (!tsLib.isArrayLiteralExpression(unwrapped)) {
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, unwrapped.getStart(sourceFile)),
        `"${symbol}" initializer is not an array literal`
      );
    }
    const items = [];
    for (const el of unwrapped.elements) {
      if (tsLib.isOmittedExpression(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
          `array "${symbol}" contains a hole`
        );
      }
      if (tsLib.isSpreadElement(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
          `array "${symbol}" contains a spread element`
        );
      }
      const elUnwrapped = unwrapExpression(tsLib, el);
      if (!tsLib.isObjectLiteralExpression(elUnwrapped)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, elUnwrapped.getStart(sourceFile)),
          `element of "${symbol}" is not an object literal`
        );
      }
      let matchedExpr;
      for (const prop of elUnwrapped.properties) {
        if (tsLib.isSpreadAssignment(prop)) {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.getStart(sourceFile)),
            `object literal in "${symbol}" contains a spread`
          );
        }
        const propName = resolvePropertyName(tsLib, this.checker, prop.name);
        if (!propName.ok) {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile)),
            propName.reason
          );
        }
        if (propName.key !== field) continue;
        if (matchedExpr !== void 0) {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile)),
            `field "${field}" is set more than once in "${symbol}"`
          );
        }
        if (tsLib.isPropertyAssignment(prop)) {
          matchedExpr = prop.initializer;
        } else if (tsLib.isShorthandPropertyAssignment(prop)) {
          matchedExpr = prop.name;
        } else {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile)),
            `field "${field}" in "${symbol}" is not a value property`
          );
        }
      }
      if (matchedExpr === void 0) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, elUnwrapped.getStart(sourceFile)),
          `field "${field}" is not set on element of "${symbol}"`
        );
      }
      const valueRes = resolveSingleStringLiteral(this.checker, matchedExpr);
      if (!valueRes.ok) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, matchedExpr.getStart(sourceFile)),
          `field "${field}" in "${symbol}": ${valueRes.reason}`
        );
      }
      items.push({
        key: valueRes.value,
        ...offsetToSite(sourceFile, normFile, matchedExpr.getStart(sourceFile))
      });
    }
    return { ok: true, items };
  }
  stringArray(file, symbol) {
    const loaded = this.loadSourceFile(file);
    if (!loaded.ok) return loaded;
    const { normFile, sourceFile } = loaded;
    const found = this.findTopLevelConstDecl(sourceFile, normFile, symbol);
    if (!found.ok) return found;
    const tsLib = this.tsLib;
    const unwrapped = unwrapExpression(tsLib, found.initializer);
    if (!tsLib.isArrayLiteralExpression(unwrapped)) {
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, unwrapped.getStart(sourceFile)),
        `"${symbol}" initializer is not an array literal`
      );
    }
    const items = [];
    for (const el of unwrapped.elements) {
      if (tsLib.isOmittedExpression(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
          `array "${symbol}" contains a hole`
        );
      }
      if (tsLib.isSpreadElement(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
          `array "${symbol}" contains a spread element`
        );
      }
      const valueRes = resolveSingleStringLiteral(this.checker, el);
      if (!valueRes.ok) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
          `element of "${symbol}": ${valueRes.reason}`
        );
      }
      items.push({
        key: valueRes.value,
        ...offsetToSite(sourceFile, normFile, el.getStart(sourceFile))
      });
    }
    return { ok: true, items };
  }
  objectKeys(file, symbol) {
    const loaded = this.loadSourceFile(file);
    if (!loaded.ok) return loaded;
    const { normFile, sourceFile } = loaded;
    const found = this.findTopLevelConstDecl(sourceFile, normFile, symbol);
    if (!found.ok) return found;
    const tsLib = this.tsLib;
    const unwrapped = unwrapExpression(tsLib, found.initializer);
    if (!tsLib.isObjectLiteralExpression(unwrapped)) {
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, unwrapped.getStart(sourceFile)),
        `"${symbol}" initializer is not an object literal`
      );
    }
    const items = [];
    for (const prop of unwrapped.properties) {
      if (tsLib.isSpreadAssignment(prop)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, prop.getStart(sourceFile)),
          `object literal "${symbol}" contains a spread`
        );
      }
      const propName = resolvePropertyName(tsLib, this.checker, prop.name);
      if (!propName.ok) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile)),
          propName.reason
        );
      }
      items.push({
        key: propName.key,
        ...offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile))
      });
    }
    return { ok: true, items };
  }
};

// src/exporter.ts
var RELEASE_VERSION = "0.4.0";
async function writeResponse(resp, exitCode = 0) {
  const payload = JSON.stringify(resp) + "\n";
  await new Promise((resolve, reject) => {
    process.stdout.write(payload, "utf8", (err) => {
      if (err) reject(err);
      else resolve();
    });
  });
  process.exitCode = exitCode;
}
async function readStdin() {
  const chunks = [];
  for await (const chunk of process.stdin) {
    chunks.push(typeof chunk === "string" ? Buffer.from(chunk, "utf8") : chunk);
  }
  return Buffer.concat(chunks).toString("utf8");
}
var LONE_SURROGATE_RE = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/;
function hasLoneSurrogate(s) {
  return LONE_SURROGATE_RE.test(s);
}
function loadProjectTypeScript(root, projectDir) {
  const absRoot = path3.resolve(root);
  const resolveDir = path3.resolve(absRoot, projectDir || ".");
  let foundDir;
  let cur = resolveDir;
  for (; ; ) {
    const candidatePkg = path3.join(cur, "node_modules", "typescript", "package.json");
    if (fs2.existsSync(candidatePkg)) {
      foundDir = cur;
      break;
    }
    if (cur === absRoot) {
      break;
    }
    const parent = path3.dirname(cur);
    if (parent === cur) {
      break;
    }
    const relParent = path3.relative(absRoot, parent);
    if (relParent.startsWith("..") || path3.isAbsolute(relParent)) {
      break;
    }
    cur = parent;
  }
  if (foundDir === void 0) {
    return {
      ok: false,
      message: `typescript not found in project node_modules for "${projectDir || "."}"; install typescript 6.0 in the project (npm install -D typescript@^6.0.0)`
    };
  }
  const req = createRequire(path3.join(foundDir, "_snib_resolve_.js"));
  let tsLib;
  try {
    tsLib = req("typescript");
  } catch {
    return {
      ok: false,
      message: `failed to load typescript from node_modules for "${projectDir || "."}"; install typescript 6.0 in the project (npm install -D typescript@^6.0.0)`
    };
  }
  if (!tsLib || typeof tsLib.version !== "string") {
    return {
      ok: false,
      message: `invalid typescript package in node_modules for "${projectDir || "."}"; install typescript 6.0 (npm install -D typescript@^6.0.0)`
    };
  }
  const major = Number.parseInt(tsLib.version.split(".")[0] ?? "", 10);
  if (major !== 6) {
    return {
      ok: false,
      message: `typescript ${tsLib.version} is not supported; install typescript 6.0 in the project (npm install -D typescript@^6.0.0)`
    };
  }
  return { ok: true, tsLib };
}
function runQuery(project, q) {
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
            message: `array_keys query "${q.id}" requires a non-empty field`
          }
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
          message: `unknown query kind "${String(q.kind)}"`
        }
      };
  }
}
async function main() {
  const raw = await readStdin();
  let req;
  try {
    req = JSON.parse(raw);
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
        error: `snib exporter release mismatch: caller requested ${req.release}, exporter is ${RELEASE_VERSION}`
      },
      1
    );
    return;
  }
  const projectDir = req.projectDir && req.projectDir !== "." ? req.projectDir : "";
  const tsconfigName = req.tsconfig && req.tsconfig !== "" ? req.tsconfig : "tsconfig.json";
  const tsconfigRel = projectDir ? path3.posix.join(projectDir, tsconfigName) : tsconfigName;
  const loadedTs = loadProjectTypeScript(req.root, projectDir);
  if (!loadedTs.ok) {
    await writeResponse({ release: RELEASE_VERSION, error: loadedTs.message }, 1);
    return;
  }
  let project;
  try {
    project = new TsProject(req.root, tsconfigRel, loadedTs.tsLib);
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    await writeResponse({ release: RELEASE_VERSION, error: msg }, 1);
    return;
  }
  const results = [];
  for (const q of req.queries) {
    const res = runQuery(project, q);
    if (res.ok) {
      let surrogateErr;
      for (const it of res.items) {
        if (hasLoneSurrogate(it.key) || hasLoneSurrogate(it.file)) {
          surrogateErr = {
            kind: "error",
            file: hasLoneSurrogate(it.file) ? "" : it.file,
            line: it.line,
            column: it.column,
            message: "extracted TypeScript string contains an unpaired UTF-16 surrogate"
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
          derived: it.derived === true
        }))
      });
    } else {
      results.push({
        id: q.id,
        finding: {
          kind: res.failure.kind,
          file: res.failure.site.file,
          line: res.failure.site.line,
          column: res.failure.site.column,
          message: res.failure.message
        }
      });
    }
  }
  await writeResponse({
    release: RELEASE_VERSION,
    compilerVersion: project.compilerVersion,
    results
  });
}
void main();
export {
  RELEASE_VERSION
};
