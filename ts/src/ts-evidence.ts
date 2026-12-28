import fs from "node:fs";
import path from "node:path";
import type ts from "typescript";
import type { Item, OutcomeKind, Site } from "./types.js";
import { normalizeCorpusRel, offsetToSite } from "./utf8.js";

export interface EvidenceFailure {
  readonly kind: OutcomeKind;
  readonly site: Site;
  readonly message: string;
}

export type EvidenceResult =
  | { readonly ok: true; readonly items: readonly Item[] }
  | { readonly ok: false; readonly failure: EvidenceFailure };

function fail(kind: OutcomeKind, site: Site, message: string): EvidenceResult {
  return { ok: false, failure: { kind, site, message } };
}

function fileSite(file: string): Site {
  return { file, line: 0, column: 0 };
}

function unwrapExpression(tsLib: typeof ts, expr: ts.Expression): ts.Expression {
  let cur = expr;
  for (;;) {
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

function extractLiteralUnionNodes(
  tsLib: typeof ts,
  typeNode: ts.TypeNode,
): readonly (ts.StringLiteral | ts.NoSubstitutionTemplateLiteral)[] | null {
  if (tsLib.isParenthesizedTypeNode(typeNode)) {
    return extractLiteralUnionNodes(tsLib, typeNode.type);
  }
  if (tsLib.isLiteralTypeNode(typeNode)) {
    if (
      tsLib.isStringLiteral(typeNode.literal) ||
      tsLib.isNoSubstitutionTemplateLiteral(typeNode.literal)
    ) {
      return [typeNode.literal];
    }
    return null;
  }
  if (tsLib.isUnionTypeNode(typeNode)) {
    const out: (ts.StringLiteral | ts.NoSubstitutionTemplateLiteral)[] = [];
    for (const member of typeNode.types) {
      const sub = extractLiteralUnionNodes(tsLib, member);
      if (sub === null) return null;
      out.push(...sub);
    }
    return out;
  }
  return null;
}

function resolvePropertyName(
  tsLib: typeof ts,
  checker: ts.TypeChecker,
  name: ts.PropertyName,
): { readonly ok: true; readonly key: string } | { readonly ok: false; readonly reason: string } {
  if (
    tsLib.isIdentifier(name) ||
    tsLib.isStringLiteral(name) ||
    tsLib.isNoSubstitutionTemplateLiteral(name)
  ) {
    return { ok: true, key: name.text };
  }
  if (tsLib.isComputedPropertyName(name)) {
    const type = checker.getTypeAtLocation(name.expression);
    if (type.isStringLiteral()) {
      return { ok: true, key: type.value };
    }
    return {
      ok: false,
      reason: `computed property name does not reduce to a single string literal (got ${checker.typeToString(type)})`,
    };
  }
  return {
    ok: false,
    reason: `property name is not a string literal or identifier`,
  };
}

function resolveSingleStringLiteral(
  checker: ts.TypeChecker,
  expr: ts.Expression,
): { readonly ok: true; readonly value: string } | { readonly ok: false; readonly reason: string } {
  const type = checker.getTypeAtLocation(expr);
  if (type.isStringLiteral()) {
    return { ok: true, value: type.value };
  }
  return {
    ok: false,
    reason: `expression does not resolve to a single string literal type (got ${checker.typeToString(type)})`,
  };
}

export class TsProject {
  readonly root: string;
  readonly compilerVersion: string;
  readonly program: ts.Program;
  readonly checker: ts.TypeChecker;
  private readonly tsLib: typeof ts;
  private readonly sourceByNormalizedPath = new Map<string, ts.SourceFile>();

  constructor(root: string, tsconfigRel: string, tsLib: typeof ts) {
    this.tsLib = tsLib;
    this.root = path.resolve(root);
    this.compilerVersion = tsLib.version;

    const configPath = path.resolve(this.root, tsconfigRel);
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
      path.dirname(configPath),
      undefined,
      configPath,
    );
    if (parsed.errors.length > 0) {
      const msg = parsed.errors
        .map((d) => tsLib.flattenDiagnosticMessageText(d.messageText, "\n"))
        .join("; ");
      throw new Error(`failed to parse tsconfig ${tsconfigRel}: ${msg}`);
    }

    this.program = tsLib.createProgram({
      rootNames: parsed.fileNames,
      options: parsed.options,
    });
    this.checker = this.program.getTypeChecker();

    for (const sf of this.program.getSourceFiles()) {
      const resolved = path.resolve(sf.fileName);
      this.sourceByNormalizedPath.set(resolved, sf);
      try {
        const real = fs.realpathSync(resolved);
        if (real !== resolved) {
          this.sourceByNormalizedPath.set(real, sf);
        }
      } catch {
        // Ignore virtual or non-existent paths.
      }
    }
  }

  path(file: string): string {
    const norm = normalizeCorpusRel(file);
    if (norm === null) {
      throw new Error(`invalid corpus-relative path: "${file}"`);
    }
    const abs = path.resolve(this.root, norm);
    const sf = this.lookupSourceFile(abs);
    return sf ? sf.fileName : abs;
  }

  private lookupSourceFile(absPath: string): ts.SourceFile | undefined {
    const direct = this.program.getSourceFile(absPath);
    if (direct) return direct;
    const byNorm = this.sourceByNormalizedPath.get(absPath);
    if (byNorm) return byNorm;
    try {
      const real = fs.realpathSync(absPath);
      return this.program.getSourceFile(real) ?? this.sourceByNormalizedPath.get(real);
    } catch {
      return undefined;
    }
  }

  private loadSourceFile(
    file: string,
  ):
    | { readonly ok: true; readonly normFile: string; readonly sourceFile: ts.SourceFile }
    | { readonly ok: false; readonly failure: EvidenceFailure } {
    const normFile = normalizeCorpusRel(file);
    if (normFile === null) {
      return {
        ok: false,
        failure: {
          kind: "error",
          site: fileSite(""),
          message: `invalid corpus-relative file path "${file}"`,
        },
      };
    }
    const absPath = path.resolve(this.root, normFile);
    if (!fs.existsSync(absPath)) {
      return {
        ok: false,
        failure: {
          kind: "missing_anchor",
          site: fileSite(normFile),
          message: `file "${normFile}" does not exist`,
        },
      };
    }
    const sourceFile = this.lookupSourceFile(absPath);
    if (!sourceFile) {
      return {
        ok: false,
        failure: {
          kind: "missing_anchor",
          site: fileSite(normFile),
          message: `file "${normFile}" is not part of the TypeScript program`,
        },
      };
    }
    const syntaxDiags = this.program.getSyntacticDiagnostics(sourceFile);
    if (syntaxDiags.length > 0) {
      const first = syntaxDiags[0]!;
      const site = offsetToSite(sourceFile, normFile, first.start);
      const msg = this.tsLib.flattenDiagnosticMessageText(first.messageText, " ");
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site,
          message: `syntax error in "${normFile}": ${msg}`,
        },
      };
    }
    return { ok: true, normFile, sourceFile };
  }

  private findTopLevelConstDecl(
    sourceFile: ts.SourceFile,
    normFile: string,
    symbol: string,
  ):
    | { readonly ok: true; readonly decl: ts.VariableDeclaration; readonly initializer: ts.Expression }
    | { readonly ok: false; readonly failure: EvidenceFailure } {
    type ValueMatch =
      | { readonly kind: "var"; readonly stmt: ts.VariableStatement; readonly decl: ts.VariableDeclaration; readonly nameNode: ts.Identifier }
      | { readonly kind: "other"; readonly nameNode: ts.Identifier };

    const tsLib = this.tsLib;
    const matches: ValueMatch[] = [];
    for (const stmt of sourceFile.statements) {
      if (tsLib.isVariableStatement(stmt)) {
        for (const decl of stmt.declarationList.declarations) {
          if (tsLib.isIdentifier(decl.name) && decl.name.text === symbol) {
            matches.push({ kind: "var", stmt, decl, nameNode: decl.name });
          }
        }
      } else if (
        (tsLib.isFunctionDeclaration(stmt) ||
          tsLib.isClassDeclaration(stmt) ||
          tsLib.isEnumDeclaration(stmt)) &&
        stmt.name &&
        stmt.name.text === symbol
      ) {
        matches.push({ kind: "other", nameNode: stmt.name });
      }
    }

    if (matches.length === 0) {
      return {
        ok: false,
        failure: {
          kind: "missing_anchor",
          site: fileSite(normFile),
          message: `top-level declaration "${symbol}" not found in "${normFile}"`,
        },
      };
    }

    if (matches.length > 1) {
      const second = matches[1]!;
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: offsetToSite(sourceFile, normFile, second.nameNode.getStart(sourceFile)),
          message: `ambiguous duplicate top-level declaration "${symbol}" in "${normFile}"`,
        },
      };
    }

    const only = matches[0]!;
    if (only.kind !== "var") {
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: offsetToSite(sourceFile, normFile, only.nameNode.getStart(sourceFile)),
          message: `"${symbol}" is not a const variable declaration`,
        },
      };
    }

    const isConst = (only.stmt.declarationList.flags & tsLib.NodeFlags.Const) !== 0;
    if (!isConst) {
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: offsetToSite(sourceFile, normFile, only.nameNode.getStart(sourceFile)),
          message: `"${symbol}" must be declared with const, not let or var`,
        },
      };
    }
    if (!only.decl.initializer) {
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: offsetToSite(sourceFile, normFile, only.nameNode.getStart(sourceFile)),
          message: `"${symbol}" has no initializer`,
        },
      };
    }
    return { ok: true, decl: only.decl, initializer: only.decl.initializer };
  }

  stringUnion(file: string, symbol: string): EvidenceResult {
    const loaded = this.loadSourceFile(file);
    if (!loaded.ok) return loaded;
    const { normFile, sourceFile } = loaded;

    const tsLib = this.tsLib;
    const typeMatches: (ts.TypeAliasDeclaration | ts.InterfaceDeclaration | ts.ClassDeclaration | ts.EnumDeclaration)[] = [];
    for (const stmt of sourceFile.statements) {
      if (
        (tsLib.isTypeAliasDeclaration(stmt) ||
          tsLib.isInterfaceDeclaration(stmt) ||
          tsLib.isClassDeclaration(stmt) ||
          tsLib.isEnumDeclaration(stmt)) &&
        stmt.name &&
        stmt.name.text === symbol
      ) {
        typeMatches.push(stmt);
      }
    }
    if (typeMatches.length === 0) {
      return fail(
        "missing_anchor",
        fileSite(normFile),
        `top-level type alias "${symbol}" not found in "${normFile}"`,
      );
    }
    if (typeMatches.length > 1) {
      const second = typeMatches[1]!;
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, second.name!.getStart(sourceFile)),
        `ambiguous duplicate top-level type declaration "${symbol}" in "${normFile}"`,
      );
    }
    const match = typeMatches[0]!;
    if (!tsLib.isTypeAliasDeclaration(match)) {
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, match.name!.getStart(sourceFile)),
        `top-level declaration "${symbol}" is not a type alias`,
      );
    }
    const alias = match;

    const aliasSite = offsetToSite(sourceFile, normFile, alias.name.getStart(sourceFile));
    if (alias.typeParameters && alias.typeParameters.length > 0) {
      return fail(
        "unresolved",
        aliasSite,
        `type alias "${symbol}" has type parameters`,
      );
    }

    const literalNodes = extractLiteralUnionNodes(tsLib, alias.type);
    if (literalNodes !== null) {
      const items: Item[] = literalNodes.map((lit) => ({
        key: lit.text,
        ...offsetToSite(sourceFile, normFile, lit.getStart(sourceFile)),
        derived: false,
      }));
      return { ok: true, items };
    }

    const resolvedType = this.checker.getTypeAtLocation(alias);
    if (resolvedType.isStringLiteral()) {
      return {
        ok: true,
        items: [{ key: resolvedType.value, ...aliasSite, derived: true }],
      };
    }
    if (resolvedType.isUnion()) {
      const items: Item[] = [];
      for (const member of resolvedType.types) {
        if (!member.isStringLiteral()) {
          return fail(
            "unresolved",
            aliasSite,
            `type alias "${symbol}" has non-string-literal member "${this.checker.typeToString(member)}"`,
          );
        }
        items.push({ key: member.value, ...aliasSite, derived: true });
      }
      return { ok: true, items };
    }

    return fail(
      "unresolved",
      aliasSite,
      `type alias "${symbol}" does not resolve to a union of string literals (got ${this.checker.typeToString(resolvedType)})`,
    );
  }

  arrayKeys(file: string, symbol: string, field: string): EvidenceResult {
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
        `"${symbol}" initializer is not an array literal`,
      );
    }

    const items: Item[] = [];
    for (const el of unwrapped.elements) {
      if (tsLib.isOmittedExpression(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
          `array "${symbol}" contains a hole`,
        );
      }
      if (tsLib.isSpreadElement(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
          `array "${symbol}" contains a spread element`,
        );
      }
      const elUnwrapped = unwrapExpression(tsLib, el);
      if (!tsLib.isObjectLiteralExpression(elUnwrapped)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, elUnwrapped.getStart(sourceFile)),
          `element of "${symbol}" is not an object literal`,
        );
      }

      let matchedExpr: ts.Expression | undefined;
      for (const prop of elUnwrapped.properties) {
        if (tsLib.isSpreadAssignment(prop)) {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.getStart(sourceFile)),
            `object literal in "${symbol}" contains a spread`,
          );
        }
        const propName = resolvePropertyName(tsLib, this.checker, prop.name);
        if (!propName.ok) {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile)),
            propName.reason,
          );
        }
        if (propName.key !== field) continue;

        if (matchedExpr !== undefined) {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile)),
            `field "${field}" is set more than once in "${symbol}"`,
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
            `field "${field}" in "${symbol}" is not a value property`,
          );
        }
      }

      if (matchedExpr === undefined) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, elUnwrapped.getStart(sourceFile)),
          `field "${field}" is not set on element of "${symbol}"`,
        );
      }

      const valueRes = resolveSingleStringLiteral(this.checker, matchedExpr);
      if (!valueRes.ok) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, matchedExpr.getStart(sourceFile)),
          `field "${field}" in "${symbol}": ${valueRes.reason}`,
        );
      }

      items.push({
        key: valueRes.value,
        ...offsetToSite(sourceFile, normFile, matchedExpr.getStart(sourceFile)),
      });
    }

    return { ok: true, items };
  }

  stringArray(file: string, symbol: string): EvidenceResult {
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
        `"${symbol}" initializer is not an array literal`,
      );
    }

    const items: Item[] = [];
    for (const el of unwrapped.elements) {
      if (tsLib.isOmittedExpression(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
          `array "${symbol}" contains a hole`,
        );
      }
      if (tsLib.isSpreadElement(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
          `array "${symbol}" contains a spread element`,
        );
      }
      const valueRes = resolveSingleStringLiteral(this.checker, el);
      if (!valueRes.ok) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
          `element of "${symbol}": ${valueRes.reason}`,
        );
      }
      items.push({
        key: valueRes.value,
        ...offsetToSite(sourceFile, normFile, el.getStart(sourceFile)),
      });
    }

    return { ok: true, items };
  }

  objectKeys(file: string, symbol: string): EvidenceResult {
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
        `"${symbol}" initializer is not an object literal`,
      );
    }

    const items: Item[] = [];
    for (const prop of unwrapped.properties) {
      if (tsLib.isSpreadAssignment(prop)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, prop.getStart(sourceFile)),
          `object literal "${symbol}" contains a spread`,
        );
      }
      const propName = resolvePropertyName(tsLib, this.checker, prop.name);
      if (!propName.ok) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile)),
          propName.reason,
        );
      }
      items.push({
        key: propName.key,
        ...offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile)),
      });
    }

    return { ok: true, items };
  }
}
