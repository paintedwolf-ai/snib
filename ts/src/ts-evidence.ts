import fs from "node:fs";
import path from "node:path";
import ts from "typescript";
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

function isConstAssertion(expr: ts.AsExpression): boolean {
  return (
    ts.isTypeReferenceNode(expr.type) &&
    ts.isIdentifier(expr.type.typeName) &&
    expr.type.typeName.text === "const" &&
    (!expr.type.typeArguments || expr.type.typeArguments.length === 0)
  );
}

function unwrapExpression(expr: ts.Expression): ts.Expression {
  let cur = expr;
  for (;;) {
    if (ts.isParenthesizedExpression(cur)) {
      cur = cur.expression;
    } else if (ts.isAsExpression(cur) && isConstAssertion(cur)) {
      cur = cur.expression;
    } else if (ts.isSatisfiesExpression(cur)) {
      cur = cur.expression;
    } else {
      return cur;
    }
  }
}

function unwrapTypeNode(typeNode: ts.TypeNode): ts.TypeNode {
  let cur = typeNode;
  while (ts.isParenthesizedTypeNode(cur)) {
    cur = cur.type;
  }
  return cur;
}

function isDirectAnyOperand(node: ts.Node): boolean {
  let child: ts.Node = node;
  let parent = node.parent;
  while (parent && ts.isParenthesizedTypeNode(parent)) {
    child = parent;
    parent = parent.parent;
  }
  if (!parent) return true;
  if (ts.isTypeAliasDeclaration(parent) && parent.type === child) {
    return true;
  }
  if (ts.isUnionTypeNode(parent) || ts.isIntersectionTypeNode(parent)) {
    return true;
  }
  if (ts.isTypeReferenceNode(parent) && parent.typeArguments?.includes(child as ts.TypeNode)) {
    return true;
  }
  if (
    ts.isConditionalTypeNode(parent) &&
    (parent.checkType === child ||
      parent.extendsType === child ||
      parent.trueType === child ||
      parent.falseType === child)
  ) {
    return true;
  }
  if (ts.isIndexedAccessTypeNode(parent)) {
    return true;
  }
  return false;
}

function isPrototypeSetterProperty(prop: ts.ObjectLiteralElementLike): boolean {
  if (!ts.isPropertyAssignment(prop)) return false;
  const { name } = prop;
  return (
    (ts.isIdentifier(name) || ts.isStringLiteral(name)) &&
    name.text === "__proto__"
  );
}

function extractLiteralUnionNodes(
  typeNode: ts.TypeNode,
): readonly (ts.StringLiteral | ts.NoSubstitutionTemplateLiteral)[] | null {
  if (ts.isParenthesizedTypeNode(typeNode)) {
    return extractLiteralUnionNodes(typeNode.type);
  }
  if (ts.isLiteralTypeNode(typeNode)) {
    if (ts.isStringLiteral(typeNode.literal) || ts.isNoSubstitutionTemplateLiteral(typeNode.literal)) {
      return [typeNode.literal];
    }
    return null;
  }
  if (ts.isUnionTypeNode(typeNode)) {
    const out: (ts.StringLiteral | ts.NoSubstitutionTemplateLiteral)[] = [];
    for (const member of typeNode.types) {
      const sub = extractLiteralUnionNodes(member);
      if (sub === null) return null;
      out.push(...sub);
    }
    return out;
  }
  return null;
}

function resolvePropertyName(
  checker: ts.TypeChecker,
  name: ts.PropertyName,
): { readonly ok: true; readonly key: string } | { readonly ok: false; readonly reason: string } {
  if (ts.isIdentifier(name) || ts.isStringLiteral(name) || ts.isNoSubstitutionTemplateLiteral(name)) {
    return { ok: true, key: name.text };
  }
  if (ts.isComputedPropertyName(name)) {
    const res = resolveSingleStringLiteral(checker, name.expression);
    if (res.ok) {
      return { ok: true, key: res.value };
    }
    return {
      ok: false,
      reason: `computed property name: ${res.reason}`,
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
  const unwrapped = unwrapExpression(expr);
  if (ts.isAsExpression(unwrapped) || ts.isTypeAssertionExpression(unwrapped)) {
    return {
      ok: false,
      reason: `type assertion is not supported as string literal evidence (use "as const" or "satisfies")`,
    };
  }
  if (ts.isStringLiteral(unwrapped) || ts.isNoSubstitutionTemplateLiteral(unwrapped)) {
    return { ok: true, value: unwrapped.text };
  }
  const type = checker.getTypeAtLocation(unwrapped);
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
  private readonly sourceByNormalizedPath = new Map<string, ts.SourceFile>();
  private readonly utf8MetaByPath = new Map<
    string,
    { readonly invalidUtf8: boolean; readonly hasBom: boolean }
  >();

  constructor(root: string, tsconfigRel: string) {
    this.root = path.resolve(root);
    this.compilerVersion = ts.version;

    const configPath = path.resolve(this.root, tsconfigRel);
    if (!fs.existsSync(configPath)) {
      throw new Error(`tsconfig not found: ${tsconfigRel}`);
    }
    const configFile = ts.readConfigFile(configPath, ts.sys.readFile);
    if (configFile.error) {
      const msg = ts.flattenDiagnosticMessageText(configFile.error.messageText, "\n");
      throw new Error(`failed to read tsconfig ${tsconfigRel}: ${msg}`);
    }
    const parsed = ts.parseJsonConfigFileContent(
      configFile.config,
      ts.sys,
      path.dirname(configPath),
      undefined,
      configPath,
    );
    if (parsed.errors.length > 0) {
      const msg = parsed.errors
        .map((d) => ts.flattenDiagnosticMessageText(d.messageText, "\n"))
        .join("; ");
      throw new Error(`failed to parse tsconfig ${tsconfigRel}: ${msg}`);
    }

    const recordUtf8Meta = (
      fileName: string,
      meta: { readonly invalidUtf8: boolean; readonly hasBom: boolean },
    ): void => {
      const resolved = path.resolve(fileName);
      this.utf8MetaByPath.set(resolved, meta);
      try {
        const real = fs.realpathSync(resolved);
        if (real !== resolved) {
          this.utf8MetaByPath.set(real, meta);
        }
      } catch {
        // Ignore virtual or non-existent paths.
      }
    };

    const host = ts.createCompilerHost(parsed.options, true);
    const origReadFile = host.readFile.bind(host);
    host.readFile = (fileName: string): string | undefined => {
      let raw: Buffer;
      try {
        raw = fs.readFileSync(fileName);
      } catch {
        return origReadFile(fileName);
      }
      const hasBom =
        raw.length >= 3 && raw[0] === 0xef && raw[1] === 0xbb && raw[2] === 0xbf;
      let text: string;
      let invalidUtf8 = false;
      try {
        text = new TextDecoder("utf-8", { fatal: true }).decode(raw);
      } catch {
        invalidUtf8 = true;
        text = new TextDecoder("utf-8", { fatal: false }).decode(raw);
      }
      recordUtf8Meta(fileName, { invalidUtf8, hasBom });
      return text;
    };

    this.program = ts.createProgram({
      rootNames: parsed.fileNames,
      options: parsed.options,
      host,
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

  private getUtf8Meta(
    sourceFile: ts.SourceFile,
  ): { readonly invalidUtf8: boolean; readonly hasBom: boolean } {
    const resolved = path.resolve(sourceFile.fileName);
    const direct = this.utf8MetaByPath.get(resolved);
    if (direct) return direct;
    try {
      const real = fs.realpathSync(resolved);
      const byReal = this.utf8MetaByPath.get(real);
      if (byReal) return byReal;
    } catch {
      // Ignore virtual or non-existent paths.
    }
    return { invalidUtf8: false, hasBom: false };
  }

  private displaySourcePath(sourceFile: ts.SourceFile): string {
    const rel = path.relative(this.root, path.resolve(sourceFile.fileName));
    return rel.split(path.sep).join("/");
  }

  private resolveTargetSymbol(sym: ts.Symbol | undefined): ts.Symbol | undefined {
    if (!sym) return undefined;
    if ((sym.flags & ts.SymbolFlags.Alias) !== 0) {
      const aliased = this.checker.getAliasedSymbol(sym);
      if (!aliased || !aliased.declarations || aliased.declarations.length === 0) {
        return undefined;
      }
      return aliased;
    }
    return sym;
  }

  private checkSymbolContributingUtf8(
    sym: ts.Symbol,
    site: Site,
    visitedDecls: Set<ts.Node>,
  ): EvidenceFailure | null {
    if (!sym.declarations) return null;
    for (const decl of sym.declarations) {
      const declSf = decl.getSourceFile();
      if (this.getUtf8Meta(declSf).invalidUtf8) {
        return {
          kind: "unresolved",
          site,
          message: `contributing source file "${this.displaySourcePath(declSf)}" contains invalid UTF-8 bytes`,
        };
      }
      if (!visitedDecls.has(decl)) {
        visitedDecls.add(decl);
        if (ts.isVariableDeclaration(decl) && decl.initializer) {
          const sub = this.findInvalidUtf8InExpression(decl.initializer, site, visitedDecls);
          if (sub) return sub;
        }
      }
    }
    return null;
  }

  private findInvalidUtf8InExpression(
    expr: ts.Expression,
    site: Site,
    visitedDecls: Set<ts.Node> = new Set(),
  ): EvidenceFailure | null {
    let failure: EvidenceFailure | null = null;
    const checkSelectedIndexedProperties = (node: ts.IndexedAccessTypeNode): void => {
      const indexType = this.checker.getTypeFromTypeNode(node.indexType);
      const keyNames: string[] = [];
      if (indexType.isStringLiteral()) {
        keyNames.push(indexType.value);
      } else if (indexType.isUnion() && indexType.types.every((m) => m.isStringLiteral())) {
        for (const m of indexType.types) {
          if (m.isStringLiteral()) {
            keyNames.push(m.value);
          }
        }
      }
      if (keyNames.length === 0) return;

      const objType = this.checker.getTypeFromTypeNode(node.objectType);
      const objMembers = objType.isUnion() ? objType.types : [objType];
      for (const objMember of objMembers) {
        for (const keyName of keyNames) {
          const propSym = this.checker.getPropertyOfType(objMember, keyName);
          if (!propSym) continue;
          const utf8Failure = this.checkSymbolContributingUtf8(propSym, site, visitedDecls);
          if (utf8Failure) {
            failure = utf8Failure;
            return;
          }
          if (!propSym.declarations) continue;
          for (const decl of propSym.declarations) {
            if (visitedDecls.has(decl)) continue;
            visitedDecls.add(decl);
            if (
              (ts.isPropertySignature(decl) || ts.isPropertyDeclaration(decl)) &&
              decl.type
            ) {
              visit(decl.type);
              if (failure) return;
            } else if (ts.isPropertyAssignment(decl)) {
              const sub = this.findInvalidUtf8InExpression(decl.initializer, site, visitedDecls);
              if (sub) {
                failure = sub;
                return;
              }
            } else if (ts.isShorthandPropertyAssignment(decl)) {
              const sub = this.findInvalidUtf8InExpression(decl.name, site, visitedDecls);
              if (sub) {
                failure = sub;
                return;
              }
            }
          }
        }
      }
    };

    const visit = (node: ts.Node): void => {
      if (failure) return;
      if (ts.isIdentifier(node) || ts.isPropertyAccessExpression(node)) {
        const rawSym =
          ts.isIdentifier(node) &&
          node.parent &&
          ts.isShorthandPropertyAssignment(node.parent) &&
          node.parent.name === node
            ? this.checker.getShorthandAssignmentValueSymbol(node.parent)
            : this.checker.getSymbolAtLocation(node);
        const resolved = this.resolveTargetSymbol(rawSym);
        if (resolved) {
          const sub = this.checkSymbolContributingUtf8(resolved, site, visitedDecls);
          if (sub) {
            failure = sub;
            return;
          }
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(expr);
    return failure;
  }

  private loadSourceFile(
    file: string,
  ):
    | {
        readonly ok: true;
        readonly normFile: string;
        readonly sourceFile: ts.SourceFile;
        readonly hasUtf8Bom: boolean;
      }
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
    const utf8Meta = this.getUtf8Meta(sourceFile);
    if (utf8Meta.invalidUtf8) {
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: fileSite(normFile),
          message: `file "${normFile}" contains invalid UTF-8 bytes`,
        },
      };
    }
    const syntaxDiags = this.program.getSyntacticDiagnostics(sourceFile);
    if (syntaxDiags.length > 0) {
      const first = syntaxDiags[0]!;
      const site = offsetToSite(sourceFile, normFile, first.start, utf8Meta.hasBom);
      const msg = ts.flattenDiagnosticMessageText(first.messageText, " ");
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site,
          message: `syntax error in "${normFile}": ${msg}`,
        },
      };
    }
    return { ok: true, normFile, sourceFile, hasUtf8Bom: utf8Meta.hasBom };
  }

  private findTopLevelConstDecl(
    sourceFile: ts.SourceFile,
    normFile: string,
    symbol: string,
    hasUtf8Bom: boolean,
  ):
    | { readonly ok: true; readonly decl: ts.VariableDeclaration; readonly initializer: ts.Expression }
    | { readonly ok: false; readonly failure: EvidenceFailure } {
    type ValueMatch =
      | { readonly kind: "var"; readonly stmt: ts.VariableStatement; readonly decl: ts.VariableDeclaration; readonly nameNode: ts.Identifier }
      | { readonly kind: "other"; readonly nameNode: ts.Identifier };

    const matches: ValueMatch[] = [];
    for (const stmt of sourceFile.statements) {
      if (ts.isVariableStatement(stmt)) {
        for (const decl of stmt.declarationList.declarations) {
          if (ts.isIdentifier(decl.name) && decl.name.text === symbol) {
            matches.push({ kind: "var", stmt, decl, nameNode: decl.name });
          }
        }
      } else if (
        (ts.isFunctionDeclaration(stmt) || ts.isClassDeclaration(stmt) || ts.isEnumDeclaration(stmt)) &&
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
          site: offsetToSite(sourceFile, normFile, second.nameNode.getStart(sourceFile), hasUtf8Bom),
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
          site: offsetToSite(sourceFile, normFile, only.nameNode.getStart(sourceFile), hasUtf8Bom),
          message: `"${symbol}" is not a const variable declaration`,
        },
      };
    }

    const isConst = (only.stmt.declarationList.flags & ts.NodeFlags.Const) !== 0;
    if (!isConst) {
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: offsetToSite(sourceFile, normFile, only.nameNode.getStart(sourceFile), hasUtf8Bom),
          message: `"${symbol}" must be declared with const, not let or var`,
        },
      };
    }
    if (!only.decl.initializer) {
      return {
        ok: false,
        failure: {
          kind: "unresolved",
          site: offsetToSite(sourceFile, normFile, only.nameNode.getStart(sourceFile), hasUtf8Bom),
          message: `"${symbol}" has no initializer`,
        },
      };
    }
    return { ok: true, decl: only.decl, initializer: only.decl.initializer };
  }

  stringUnion(file: string, symbol: string): EvidenceResult {
    const loaded = this.loadSourceFile(file);
    if (!loaded.ok) return loaded;
    const { normFile, sourceFile, hasUtf8Bom } = loaded;

    const typeMatches: (ts.TypeAliasDeclaration | ts.InterfaceDeclaration | ts.ClassDeclaration | ts.EnumDeclaration)[] = [];
    for (const stmt of sourceFile.statements) {
      if (
        (ts.isTypeAliasDeclaration(stmt) ||
          ts.isInterfaceDeclaration(stmt) ||
          ts.isClassDeclaration(stmt) ||
          ts.isEnumDeclaration(stmt)) &&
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
        offsetToSite(sourceFile, normFile, second.name!.getStart(sourceFile), hasUtf8Bom),
        `ambiguous duplicate top-level type declaration "${symbol}" in "${normFile}"`,
      );
    }
    const match = typeMatches[0]!;
    if (!ts.isTypeAliasDeclaration(match)) {
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, match.name!.getStart(sourceFile), hasUtf8Bom),
        `top-level declaration "${symbol}" is not a type alias`,
      );
    }
    const alias = match;

    const aliasSite = offsetToSite(sourceFile, normFile, alias.name.getStart(sourceFile), hasUtf8Bom);
    if (alias.typeParameters && alias.typeParameters.length > 0) {
      return fail(
        "unresolved",
        aliasSite,
        `type alias "${symbol}" has type parameters`,
      );
    }

    const literalNodes = extractLiteralUnionNodes(alias.type);
    if (literalNodes !== null) {
      const items: Item[] = literalNodes.map((lit) => ({
        key: lit.text,
        ...offsetToSite(sourceFile, normFile, lit.getStart(sourceFile), hasUtf8Bom),
        derived: false,
      }));
      return { ok: true, items };
    }

    const reachableError = this.findReachableTypeError(
      alias.type,
      symbol,
      aliasSite,
      new Set([alias]),
    );
    if (reachableError) {
      return { ok: false, failure: reachableError };
    }

    const unwrappedAliasType = unwrapTypeNode(alias.type);
    if (
      ts.isUnionTypeNode(unwrappedAliasType) ||
      (ts.isTypeReferenceNode(unwrappedAliasType) &&
        (!unwrappedAliasType.typeArguments || unwrappedAliasType.typeArguments.length === 0)) ||
      (ts.isImportTypeNode(unwrappedAliasType) &&
        (!unwrappedAliasType.typeArguments || unwrappedAliasType.typeArguments.length === 0))
    ) {
      const unionFailure = this.validateExplicitUnionNode(
        unwrappedAliasType,
        sourceFile,
        normFile,
        symbol,
        hasUtf8Bom,
        undefined,
        new Set([alias]),
      );
      if (unionFailure) {
        return { ok: false, failure: unionFailure };
      }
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

  private findReachableTypeError(
    typeNode: ts.TypeNode,
    symbol: string,
    site: Site,
    visited: Set<ts.TypeAliasDeclaration>,
    visitedDecls: Set<ts.Node> = new Set(),
  ): EvidenceFailure | null {
    let failure: EvidenceFailure | null = null;

    const visitReachedTypeAlias = (decl: ts.TypeAliasDeclaration): void => {
      if (
        this.program.isSourceFileDefaultLibrary(decl.getSourceFile()) ||
        visited.has(decl)
      ) {
        return;
      }
      visited.add(decl);
      const sub = this.findReachableTypeError(
        decl.type,
        symbol,
        site,
        visited,
        visitedDecls,
      );
      if (sub) {
        failure = sub;
      }
    };

    const checkImportType = (node: ts.ImportTypeNode, descendAliases: boolean): void => {
      const t = this.checker.getTypeFromTypeNode(node);
      if ((t.flags & ts.TypeFlags.Any) !== 0) {
        failure = {
          kind: "unresolved",
          site,
          message: `type alias "${symbol}" references an unresolved or "any" import type "${node.getText()}"`,
        };
        return;
      }
      if (ts.isLiteralTypeNode(node.argument) && ts.isStringLiteral(node.argument.literal)) {
        const modSym = this.resolveTargetSymbol(
          this.checker.getSymbolAtLocation(node.argument.literal),
        );
        if (modSym) {
          const modUtf8 = this.checkSymbolContributingUtf8(modSym, site, visitedDecls);
          if (modUtf8) {
            failure = modUtf8;
            return;
          }
        }
      }
      const rawSym =
        (node.qualifier ? this.checker.getSymbolAtLocation(node.qualifier) : undefined) ??
        t.aliasSymbol ??
        t.getSymbol();
      const resolvedSym = this.resolveTargetSymbol(rawSym);
      if (resolvedSym) {
        const utf8Failure = this.checkSymbolContributingUtf8(resolvedSym, site, visitedDecls);
        if (utf8Failure) {
          failure = utf8Failure;
          return;
        }
        if (descendAliases && resolvedSym.declarations) {
          for (const decl of resolvedSym.declarations) {
            if (ts.isTypeAliasDeclaration(decl)) {
              visitReachedTypeAlias(decl);
              if (failure) return;
            }
          }
        }
      }
    };

    const checkIndexedObjectBase = (objectType: ts.TypeNode): void => {
      if (failure) return;
      const unwrapped = unwrapTypeNode(objectType);
      if (ts.isIndexedAccessTypeNode(unwrapped)) {
        const t = this.checker.getTypeFromTypeNode(unwrapped);
        if ((t.flags & ts.TypeFlags.Any) !== 0) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" contains an erroneous or "any" indexed access type`,
          };
          return;
        }
        visit(unwrapped.indexType);
        if (failure) return;
        checkIndexedObjectBase(unwrapped.objectType);
        return;
      }
      if (ts.isTypeReferenceNode(unwrapped)) {
        const rawSym = this.checker.getSymbolAtLocation(unwrapped.typeName);
        const resolvedSym = this.resolveTargetSymbol(rawSym);
        if (!resolvedSym) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" references an unresolved type "${unwrapped.typeName.getText()}"`,
          };
          return;
        }
        const utf8Failure = this.checkSymbolContributingUtf8(resolvedSym, site, visitedDecls);
        if (utf8Failure) {
          failure = utf8Failure;
          return;
        }
        const t = this.checker.getTypeFromTypeNode(unwrapped);
        if ((t.flags & ts.TypeFlags.Any) !== 0) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" references an "any" or erroneous type "${unwrapped.typeName.getText()}"`,
          };
          return;
        }
        return;
      }
      if (ts.isTypeQueryNode(unwrapped)) {
        const rawSym = this.checker.getSymbolAtLocation(unwrapped.exprName);
        const resolvedSym = this.resolveTargetSymbol(rawSym);
        if (!resolvedSym) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" references an unresolved typeof target "${unwrapped.exprName.getText()}"`,
          };
          return;
        }
        const utf8Failure = this.checkSymbolContributingUtf8(resolvedSym, site, visitedDecls);
        if (utf8Failure) {
          failure = utf8Failure;
          return;
        }
        const t = this.checker.getTypeFromTypeNode(unwrapped);
        if ((t.flags & ts.TypeFlags.Any) !== 0) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" references an "any" or erroneous typeof target "${unwrapped.exprName.getText()}"`,
          };
          return;
        }
        return;
      }
      if (ts.isImportTypeNode(unwrapped)) {
        checkImportType(unwrapped, false);
        return;
      }
      if (unwrapped.kind === ts.SyntaxKind.AnyKeyword) {
        failure = {
          kind: "unresolved",
          site,
          message: `type alias "${symbol}" references "any"`,
        };
      }
    };

    const checkSelectedIndexedProperties = (node: ts.IndexedAccessTypeNode): void => {
      const indexType = this.checker.getTypeFromTypeNode(node.indexType);
      const keyNames: string[] = [];
      if (indexType.isStringLiteral()) {
        keyNames.push(indexType.value);
      } else if (indexType.isUnion() && indexType.types.every((m) => m.isStringLiteral())) {
        for (const m of indexType.types) {
          if (m.isStringLiteral()) {
            keyNames.push(m.value);
          }
        }
      }
      if (keyNames.length === 0) return;

      const objType = this.checker.getTypeFromTypeNode(node.objectType);
      const objMembers = objType.isUnion() ? objType.types : [objType];
      for (const objMember of objMembers) {
        for (const keyName of keyNames) {
          const propSym = this.checker.getPropertyOfType(objMember, keyName);
          if (!propSym) continue;
          const utf8Failure = this.checkSymbolContributingUtf8(propSym, site, visitedDecls);
          if (utf8Failure) {
            failure = utf8Failure;
            return;
          }
          if (!propSym.declarations) continue;
          for (const decl of propSym.declarations) {
            if (visitedDecls.has(decl)) continue;
            visitedDecls.add(decl);
            if (
              (ts.isPropertySignature(decl) || ts.isPropertyDeclaration(decl)) &&
              decl.type
            ) {
              visit(decl.type);
              if (failure) return;
            } else if (ts.isPropertyAssignment(decl)) {
              const sub = this.findInvalidUtf8InExpression(decl.initializer, site, visitedDecls);
              if (sub) {
                failure = sub;
                return;
              }
            } else if (ts.isShorthandPropertyAssignment(decl)) {
              const sub = this.findInvalidUtf8InExpression(decl.name, site, visitedDecls);
              if (sub) {
                failure = sub;
                return;
              }
            }
          }
        }
      }
    };

    const visit = (node: ts.Node): void => {
      if (failure) return;

      if (node.kind === ts.SyntaxKind.AnyKeyword) {
        if (isDirectAnyOperand(node)) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" references "any"`,
          };
        }
        return;
      }

      if (ts.isTypeReferenceNode(node)) {
        const rawSym = this.checker.getSymbolAtLocation(node.typeName);
        const resolvedSym = this.resolveTargetSymbol(rawSym);
        if (!resolvedSym) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" references an unresolved type "${node.typeName.getText()}"`,
          };
          return;
        }
        const utf8Failure = this.checkSymbolContributingUtf8(resolvedSym, site, visitedDecls);
        if (utf8Failure) {
          failure = utf8Failure;
          return;
        }
        const t = this.checker.getTypeFromTypeNode(node);
        if ((t.flags & ts.TypeFlags.Any) !== 0) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" references an "any" or erroneous type "${node.typeName.getText()}"`,
          };
          return;
        }
        if (resolvedSym.declarations) {
          for (const decl of resolvedSym.declarations) {
            if (ts.isTypeAliasDeclaration(decl)) {
              visitReachedTypeAlias(decl);
              if (failure) return;
            }
          }
        }
      } else if (ts.isTypeQueryNode(node)) {
        const rawSym = this.checker.getSymbolAtLocation(node.exprName);
        const resolvedSym = this.resolveTargetSymbol(rawSym);
        if (!resolvedSym) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" references an unresolved typeof target "${node.exprName.getText()}"`,
          };
          return;
        }
        const utf8Failure = this.checkSymbolContributingUtf8(resolvedSym, site, visitedDecls);
        if (utf8Failure) {
          failure = utf8Failure;
          return;
        }
        const t = this.checker.getTypeFromTypeNode(node);
        if ((t.flags & ts.TypeFlags.Any) !== 0) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" references an "any" or erroneous typeof target "${node.exprName.getText()}"`,
          };
          return;
        }
      } else if (ts.isImportTypeNode(node)) {
        checkImportType(node, true);
        if (failure) return;
        if (node.typeArguments) {
          for (const arg of node.typeArguments) {
            visit(arg);
            if (failure) return;
          }
        }
        return;
      } else if (ts.isIndexedAccessTypeNode(node)) {
        const t = this.checker.getTypeFromTypeNode(node);
        if ((t.flags & ts.TypeFlags.Any) !== 0) {
          failure = {
            kind: "unresolved",
            site,
            message: `type alias "${symbol}" contains an erroneous or "any" indexed access type`,
          };
          return;
        }
        visit(node.indexType);
        if (failure) return;
        checkIndexedObjectBase(node.objectType);
        if (failure) return;
        checkSelectedIndexedProperties(node);
        return;
      }

      ts.forEachChild(node, visit);
    };

    visit(typeNode);
    return failure;
  }

  private validateExplicitUnionNode(
    typeNode: ts.TypeNode,
    sourceFile: ts.SourceFile,
    normFile: string,
    symbol: string,
    hasUtf8Bom: boolean,
    overrideSite?: Site,
    visitedAliases: Set<ts.TypeAliasDeclaration> = new Set(),
  ): EvidenceFailure | null {
    const unwrapped = unwrapTypeNode(typeNode);
    if (ts.isUnionTypeNode(unwrapped)) {
      for (const member of unwrapped.types) {
        const failure = this.validateExplicitUnionNode(
          member,
          sourceFile,
          normFile,
          symbol,
          hasUtf8Bom,
          overrideSite,
          visitedAliases,
        );
        if (failure) return failure;
      }
      return null;
    }

    const memberSite =
      overrideSite ??
      offsetToSite(
        sourceFile,
        normFile,
        unwrapped.getStart(sourceFile),
        hasUtf8Bom,
      );

    if (
      (ts.isTypeReferenceNode(unwrapped) &&
        (!unwrapped.typeArguments || unwrapped.typeArguments.length === 0)) ||
      (ts.isImportTypeNode(unwrapped) &&
        (!unwrapped.typeArguments || unwrapped.typeArguments.length === 0))
    ) {
      const rawSym = ts.isTypeReferenceNode(unwrapped)
        ? this.checker.getSymbolAtLocation(unwrapped.typeName)
        : unwrapped.qualifier
          ? this.checker.getSymbolAtLocation(unwrapped.qualifier)
          : undefined;
      const resolvedSym = this.resolveTargetSymbol(rawSym);
      if (resolvedSym?.declarations) {
        for (const decl of resolvedSym.declarations) {
          if (
            ts.isTypeAliasDeclaration(decl) &&
            (!decl.typeParameters || decl.typeParameters.length === 0) &&
            !this.program.isSourceFileDefaultLibrary(decl.getSourceFile()) &&
            !visitedAliases.has(decl)
          ) {
            visitedAliases.add(decl);
            const declSf = decl.getSourceFile();
            const sub = this.validateExplicitUnionNode(
              decl.type,
              declSf,
              this.displaySourcePath(declSf),
              symbol,
              this.getUtf8Meta(declSf).hasBom,
              memberSite,
              visitedAliases,
            );
            if (sub) return sub;
          }
        }
      }
    }
    if (
      unwrapped.kind === ts.SyntaxKind.NullKeyword ||
      unwrapped.kind === ts.SyntaxKind.UndefinedKeyword
    ) {
      return {
        kind: "unresolved",
        site: memberSite,
        message: `type alias "${symbol}" has non-string-literal member "${unwrapped.getText(sourceFile)}"`,
      };
    }
    if (ts.isLiteralTypeNode(unwrapped)) {
      if (
        ts.isStringLiteral(unwrapped.literal) ||
        ts.isNoSubstitutionTemplateLiteral(unwrapped.literal)
      ) {
        return null;
      }
      return {
        kind: "unresolved",
        site: memberSite,
        message: `type alias "${symbol}" has non-string-literal member "${unwrapped.getText(sourceFile)}"`,
      };
    }

    const memberType = this.checker.getTypeFromTypeNode(unwrapped);
    if ((memberType.flags & ts.TypeFlags.Never) !== 0) {
      return null;
    }
    if (memberType.isStringLiteral()) {
      return null;
    }
    if (memberType.isUnion()) {
      for (const member of memberType.types) {
        if (!member.isStringLiteral()) {
          return {
            kind: "unresolved",
            site: memberSite,
            message: `type alias "${symbol}" has non-string-literal member "${this.checker.typeToString(member)}"`,
          };
        }
      }
      return null;
    }
    return {
      kind: "unresolved",
      site: memberSite,
      message: `type alias "${symbol}" has non-string-literal member "${this.checker.typeToString(memberType)}"`,
    };
  }

  arrayKeys(file: string, symbol: string, field: string): EvidenceResult {
    const loaded = this.loadSourceFile(file);
    if (!loaded.ok) return loaded;
    const { normFile, sourceFile, hasUtf8Bom } = loaded;

    const found = this.findTopLevelConstDecl(sourceFile, normFile, symbol, hasUtf8Bom);
    if (!found.ok) return found;

    const unwrapped = unwrapExpression(found.initializer);
    if (!ts.isArrayLiteralExpression(unwrapped)) {
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, unwrapped.getStart(sourceFile), hasUtf8Bom),
        `"${symbol}" initializer is not an array literal`,
      );
    }

    const items: Item[] = [];
    for (const el of unwrapped.elements) {
      if (ts.isOmittedExpression(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile), hasUtf8Bom),
          `array "${symbol}" contains a hole`,
        );
      }
      if (ts.isSpreadElement(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile), hasUtf8Bom),
          `array "${symbol}" contains a spread element`,
        );
      }
      const elUnwrapped = unwrapExpression(el);
      if (!ts.isObjectLiteralExpression(elUnwrapped)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, elUnwrapped.getStart(sourceFile), hasUtf8Bom),
          `element of "${symbol}" is not an object literal`,
        );
      }

      let matchedExpr: ts.Expression | undefined;
      for (const prop of elUnwrapped.properties) {
        if (ts.isSpreadAssignment(prop)) {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.getStart(sourceFile), hasUtf8Bom),
            `object literal in "${symbol}" contains a spread`,
          );
        }
        if (isPrototypeSetterProperty(prop)) {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile), hasUtf8Bom),
            `object literal in "${symbol}" contains a non-computed "__proto__" prototype setter`,
          );
        }
        if (ts.isComputedPropertyName(prop.name)) {
          const propSite = offsetToSite(
            sourceFile,
            normFile,
            prop.name.getStart(sourceFile),
            hasUtf8Bom,
          );
          const utf8Failure = this.findInvalidUtf8InExpression(prop.name.expression, propSite);
          if (utf8Failure) return { ok: false, failure: utf8Failure };
        }
        const propName = resolvePropertyName(this.checker, prop.name);
        if (!propName.ok) {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile), hasUtf8Bom),
            propName.reason,
          );
        }
        if (propName.key !== field) continue;

        if (matchedExpr !== undefined) {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile), hasUtf8Bom),
            `field "${field}" is set more than once in "${symbol}"`,
          );
        }
        if (ts.isPropertyAssignment(prop)) {
          matchedExpr = prop.initializer;
        } else if (ts.isShorthandPropertyAssignment(prop)) {
          matchedExpr = prop.name;
        } else {
          return fail(
            "unresolved",
            offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile), hasUtf8Bom),
            `field "${field}" in "${symbol}" is not a value property`,
          );
        }
      }

      if (matchedExpr === undefined) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, elUnwrapped.getStart(sourceFile), hasUtf8Bom),
          `field "${field}" is not set on element of "${symbol}"`,
        );
      }

      const matchedSite = offsetToSite(
        sourceFile,
        normFile,
        matchedExpr.getStart(sourceFile),
        hasUtf8Bom,
      );
      const utf8Failure = this.findInvalidUtf8InExpression(matchedExpr, matchedSite);
      if (utf8Failure) return { ok: false, failure: utf8Failure };

      const valueRes = resolveSingleStringLiteral(this.checker, matchedExpr);
      if (!valueRes.ok) {
        return fail(
          "unresolved",
          matchedSite,
          `field "${field}" in "${symbol}": ${valueRes.reason}`,
        );
      }

      items.push({
        key: valueRes.value,
        ...matchedSite,
      });
    }

    return { ok: true, items };
  }

  stringArray(file: string, symbol: string): EvidenceResult {
    const loaded = this.loadSourceFile(file);
    if (!loaded.ok) return loaded;
    const { normFile, sourceFile, hasUtf8Bom } = loaded;

    const found = this.findTopLevelConstDecl(sourceFile, normFile, symbol, hasUtf8Bom);
    if (!found.ok) return found;

    const unwrapped = unwrapExpression(found.initializer);
    if (!ts.isArrayLiteralExpression(unwrapped)) {
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, unwrapped.getStart(sourceFile), hasUtf8Bom),
        `"${symbol}" initializer is not an array literal`,
      );
    }

    const items: Item[] = [];
    for (const el of unwrapped.elements) {
      if (ts.isOmittedExpression(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile), hasUtf8Bom),
          `array "${symbol}" contains a hole`,
        );
      }
      if (ts.isSpreadElement(el)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, el.getStart(sourceFile), hasUtf8Bom),
          `array "${symbol}" contains a spread element`,
        );
      }
      const elSite = offsetToSite(sourceFile, normFile, el.getStart(sourceFile), hasUtf8Bom);
      const utf8Failure = this.findInvalidUtf8InExpression(el, elSite);
      if (utf8Failure) return { ok: false, failure: utf8Failure };

      const valueRes = resolveSingleStringLiteral(this.checker, el);
      if (!valueRes.ok) {
        return fail(
          "unresolved",
          elSite,
          `element of "${symbol}": ${valueRes.reason}`,
        );
      }
      items.push({
        key: valueRes.value,
        ...elSite,
      });
    }

    return { ok: true, items };
  }

  objectKeys(file: string, symbol: string): EvidenceResult {
    const loaded = this.loadSourceFile(file);
    if (!loaded.ok) return loaded;
    const { normFile, sourceFile, hasUtf8Bom } = loaded;

    const found = this.findTopLevelConstDecl(sourceFile, normFile, symbol, hasUtf8Bom);
    if (!found.ok) return found;

    const unwrapped = unwrapExpression(found.initializer);
    if (!ts.isObjectLiteralExpression(unwrapped)) {
      return fail(
        "unresolved",
        offsetToSite(sourceFile, normFile, unwrapped.getStart(sourceFile), hasUtf8Bom),
        `"${symbol}" initializer is not an object literal`,
      );
    }

    const items: Item[] = [];
    for (const prop of unwrapped.properties) {
      if (ts.isSpreadAssignment(prop)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, prop.getStart(sourceFile), hasUtf8Bom),
          `object literal "${symbol}" contains a spread`,
        );
      }
      if (isPrototypeSetterProperty(prop)) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile), hasUtf8Bom),
          `object literal "${symbol}" contains a non-computed "__proto__" prototype setter`,
        );
      }
      if (ts.isComputedPropertyName(prop.name)) {
        const propSite = offsetToSite(
          sourceFile,
          normFile,
          prop.name.getStart(sourceFile),
          hasUtf8Bom,
        );
        const utf8Failure = this.findInvalidUtf8InExpression(prop.name.expression, propSite);
        if (utf8Failure) return { ok: false, failure: utf8Failure };
      }
      const propName = resolvePropertyName(this.checker, prop.name);
      if (!propName.ok) {
        return fail(
          "unresolved",
          offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile), hasUtf8Bom),
          propName.reason,
        );
      }
      items.push({
        key: propName.key,
        ...offsetToSite(sourceFile, normFile, prop.name.getStart(sourceFile), hasUtf8Bom),
      });
    }

    return { ok: true, items };
  }
}
