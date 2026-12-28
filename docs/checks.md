# Checks and evidence reference

This document specifies every built-in check, every evidence reader, the
limits of built-in checks, and how to write claims that state only what a check
establishes.

## Finding identity and sites

Every finding carries four identity fields:

- **rule**: the invariant's nonblank name.
- **call**: a lowercase identifier (`^[a-z][a-z0-9_]*$`) supplied as the first
  argument to a built-in check or custom report. Call IDs are unique across
  built-in checks in a rule and may not collide with custom call IDs in either
  order.
- **finding**: a lowercase identifier (`^[a-z][a-z0-9_]*$`) fixed by each
  built-in check or supplied by a custom finding.
- **key**: exact string key (blank keys are an `error`).

**Sites** use corpus-relative paths with forward slashes (including
`Layout.ModuleSubdir` when set in Go), 1-based line numbers, and 1-based UTF-8
byte columns (`0` means unknown). In Go, `GoFile.Site(pos)` and `snib/arch`
finding keys remain module-relative. Findings sort by rule, call, file, line,
column, finding name, and key using UTF-8 byte order.

**Exemptions** require all four fields `{Call, Finding, Key, Reason}` (or
`{call, finding, key, reason}` in TypeScript). One exemption matches every
`violation` in the rule with the exact `(call, finding, key)` triple. Repeated
exemptions are an `error`; unused exemptions are `stale_exemption`.

**Fixture enrollment** (`snibtest.Run` in Go, `enrolled` in TypeScript) tracks
coverage per rule by design: any matched violation site credits the rule. When
two checks need independent failing-fixture proof, place each check in its own
rule. In TypeScript, `enrolled(rules, fixtures)` matches by exact `Invariant`
object identity (pass the same rule object passed to `fixture()`).

**Run scoping:** Do not reuse evidence lists across rules. In TypeScript, await
complete async chains before returning from `check(r)`.

## Collection checks

Both libraries implement the same four collection checks over one or two sides.
A side has a nonblank label (`Name`/`name`) and a list of located items. Side
labels in a two-sided check must be distinct after Unicode whitespace trim.

| Go | TypeScript | Sides | Obligation |
|---|---|---|---|
| `r.ExactCoverage(id, declared, registered)` | `r.exactCoverage(id, declared, registered)` | `declared`, `registered` | Each key occurs exactly once on each side, and both sides hold the same keys |
| `r.EquivalentSets(id, left, right)` | `r.equivalentSets(id, left, right)` | `left`, `right` | Both sides hold the same distinct keys; repetition and order are ignored |
| `r.Subset(id, members, allowed)` | `r.subset(id, members, allowed)` | `members`, `allowed` | Every member key is among the allowed keys |
| `r.Unique(id, members)` | `r.unique(id, members)` | `members` | No key occurs twice |

### Collection check findings

| Check | Finding name | Reported at | Supporting site (`Evidence`) | Key |
|---|---|---|---|---|
| `ExactCoverage` | `only_in_declared` | First occurrence in `declared` | none | The key |
| `ExactCoverage` | `only_in_registered` | First occurrence in `registered` | none | The key |
| `ExactCoverage` | `duplicate_in_declared` | Each occurrence after the first | First occurrence | The key |
| `ExactCoverage` | `duplicate_in_registered` | Each occurrence after the first | First occurrence | The key |
| `EquivalentSets` | `only_in_left` | First occurrence in `left` | none | The key |
| `EquivalentSets` | `only_in_right` | First occurrence in `right` | none | The key |
| `Subset` | `not_allowed` | Each occurrence in `members` | none | The key |
| `Unique` | `duplicate` | Each occurrence after the first | First occurrence | The key |

### Collection check rules

- **Empty sides:** A side with zero items is an `error` unless it carries a
  nonblank `AllowEmptyReason` (`allowEmptyReason` in TypeScript).
- **Blank keys:** An empty key or a key composed solely of Unicode
  `White_Space` (including `U+0085`, excluding `U+FEFF`) is an `error` at its
  site. Keys are tested for blankness without trimming or modifying them.
- **Exact comparison:** Keys compare as exact strings. A rule that needs case
  folding or prefix stripping maps the items first and preserves their sites.
- **Projection mixing:** Items extracted with Go `snib.ByIdentity` (`"identity"`)
  may only be compared with other `ByIdentity` items. Mixing `Value` and
  `ByIdentity` in one check is an `error`.
- **Derived sides:** A side whose items come from a compiler-merged TypeScript
  type alias cannot show repetition; calling `Unique` on a derived side is an
  `error`.

## Go architecture checks (`snib/arch`)

Go only, in `github.com/paintedwolf-ai/snib/arch`. These checks read typed Go
packages across every configured build context in `Layout.Contexts`.

| Check | Obligation | Finding names | Reported at | Key |
|---|---|---|---|---|
| `arch.ForbidImports(r, id, from, to)` | No package in `from` directly imports a path in `to` | `import` | The import line | `file:<import-path>` |
| `arch.ForbidReferences(r, id, from, targets...)` | No function in `from` references a target | `reference` | The reference | `file:Func:<target-identity>` |
| `arch.RequireImports(r, id, from, to)` | Every package in `from` directly imports a path in `to` | `no_import` | Package clause of its first file by name | Package directory |
| `arch.RequireCalls(r, id, sources, targets...)` | Every source function directly calls a target | `no_call` | Function declaration | `file:Func` |
| `arch.ExclusiveOwner(r, id, scope, targets, owners...)` | Every reference to a target in `scope` lies in an owner | `reference` | The reference | `file:Func:<target-identity>` |
| `arch.ConstructionBoundary(r, id, scope, typ, owners...)` | Every construction of `typ` in `scope` lies in an owner | `construction` | The construction | `file:Func:<type-identity>` |
| `arch.Precedes(r, id, within, first, second)` | In each function, both calls occur and the earliest `first` starts before the earliest `second` | `no_first`, `no_second`, `out_of_order` | Function declaration | `file:Func` |

`file:Func` is module-relative, includes the receiver for methods
(`file:(*T).Name` or `file:T.Name`), and uses `file:<package>` for
package-level sites. Finding `File` sites themselves are corpus-relative
(prefixed with `Layout.ModuleSubdir` when set).

### Scopes, paths, targets, owners, and build contexts

- **Scopes and paths:** `arch.Packages(patterns...)` selects main-module
  packages only (comparing `Module.Path` against the selected main module,
  including inside `go.work` workspaces) by module-relative directory (`.` for
  root, `/...` for subtrees, exact segment matching). `arch.External(paths...)`
  selects import paths outside the main module (including nested modules and
  workspace siblings) with the same `/...` form. Both support
  `.Except(patterns...)`. A scope that matches zero packages (before or after
  `Except`) is an `error`. `ForbidImports` matches import specs by path even if
  the forbidden path is not in `go.mod`; `RequireImports` targets must resolve.
- **Targets:** Canonical `snib.Identity{Pkg, Recv, Name}`. Main-module targets
  must be declared; external targets must exist in export data. Failures are
  `invalid_target`. `ForbidReferences` and `ExclusiveOwner` accept functions,
  methods, variables, and constants. `RequireCalls` and `Precedes` accept
  functions and methods only. `ConstructionBoundary` accepts a named type.
- **References vs. direct calls:** A reference includes direct calls and value
  uses (passing a function as a value, reading a variable). Forbidding and
  owning cover all references; requiring and ordering cover direct calls only.
  `RequireCalls` and `Precedes` inspect direct calls in the function body and
  ignore nested `FuncLit` closures, while `ExclusiveOwner` counts references
  inside nested closures. A call through an interface has the interface
  method's identity — Snib does not infer concrete types.
- **Constructions:** Composite literals of the type (with or without `&`,
  including elided element types), `new(T)`, or `var` declarations with no
  initializer. Type aliases resolve to their target type.
- **Owners:** `arch.Func(identity, reason)` or `arch.Pkg(dir, reason)` (exact
  package only, no subpackages). An owner unused across every build context is
  a `stale_exemption`. `snibtest.Bare` clears exemptions while leaving owners
  in force.
- **Build contexts, scope exclusions, and unexamined files:** Architecture
  checks evaluate every context in `Layout.Contexts` (default: host `go env`;
  explicit contexts have cgo off unless `Cgo: true`) and merge findings.
  Exemption identity (`{Call, Finding, Key}`) is shared across build contexts.
  `Layout.GoRoots` entries are validated without trimming whitespace and reject
  missing or symlinked roots. Architecture coverage examines non-test `.go`
  files under the configured `Layout.GoRoots` and `Layout.Contexts` only,
  excluding standard non-source directories (`.git`, `node_modules`, `vendor`,
  `testdata`) and test files. Any non-test Go file in scope compiled by no
  context fails the check with an `error` listing the files unless declared in
  `Layout.Unexamined` with a module-relative path and a nonblank reason. An
  entry in `Layout.Unexamined` for a file compiled by at least one context is a
  `stale_exemption`.

### Go argument and value-use policy findings

In custom Go rules using `r.CallsTo` or `r.StringValue` with
`snib.ReportUse(message)`:

- `r.CallsTo` reports value uses with `snib.ID{Call: "calls_to", Finding: "value_use", Key: f.Site(pos)}`.
- `r.StringValue` reports non-constant strings with `snib.ID{Call: "string_value", Finding: "not_constant", Key: f.Site(pos)}`.

## Evidence readers

Each evidence reader either returns the located items established from the
source it inspects or records a finding and returns nothing; none returns a
partial list. Evidence readers describe declared source/literal structure and
do not prove runtime values.

### Go evidence (`*snib.Run`)

`pkg` is a module-relative directory. `proj` is `snib.Value` or
`snib.ByIdentity`. Go collection evidence inspects the requested package in the
primary build context per `Types` (only `snib/arch` checks span all
`Layout.Contexts`).

| Method | Extracts | Refuses |
|---|---|---|
| `r.StringConstants(pkg, typeName, proj)` | Every package-level constant of that named string type | Missing package or type (`missing_anchor`), non-string named type, dynamic/non-constant value, invalid UTF-8 constant (`unresolved`) |
| `r.ArrayKeys(pkg, symbol, field, proj)` | One item per element of a package-level `var` initialized with a slice or array literal of keyed struct literals | Missing package or symbol (`missing_anchor`), unkeyed struct literal, missing or repeated field, address-taking (`&v`), direct/deref/`range`/inc-dec write, or mutating builtin (`append` unless provably capacity-limited `[:i:i]`, `copy`, `clear`) in any function of the declaring package, non-constant value or literal under `ByIdentity` (`unresolved`) |
| `r.MapKeys(pkg, symbol, proj)` | One item per key of a package-level `var` initialized with a map literal | Missing package or symbol (`missing_anchor`), non-literal initializer, address-taking (`&v`), direct/deref/`range`/inc-dec write, or mutating builtin (`delete`, `clear`) in any function of the declaring package, non-constant key or literal under `ByIdentity` (`unresolved`) |
| `r.Strings(pkg, symbol)` | One item per element of a package-level `var` initialized with a `[]string` or string array literal | Missing package or symbol (`missing_anchor`), non-literal initializer, non-constant element, address-taking (`&v`), direct/deref/`range`/inc-dec write, or mutating builtin (`append` unless provably capacity-limited `[:i:i]`, `copy`, `clear`) in any function of the declaring package (`unresolved`) |

- `snib.Value` reads the constant string value from the Go type checker
  (literals, named constants, and constant concatenations).
- `snib.ByIdentity` requires a named constant and produces `<pkg>.<Name>`; a
  bare string literal is `unresolved`.
- **Declaration-only and mutation detection limits:** Go collection evidence
  describes declarations and scans every function in the declaring package,
  rejecting address-taking (`&v`), direct/deref/`range`/inc-dec writes, and
  mutating builtins (`append` unless provably capacity-limited `[:i:i]`,
  `delete`, `copy`, `clear`) targeting the package-level variable as
  `unresolved`. It does **not** guarantee final runtime values: mutations
  through aliases (such as copied slice/map headers), writes from other
  packages, and interprocedural effects are out of scope.

### TypeScript evidence (`r.ts` and `tsfacts`)

`file` is a corpus-relative path with forward slashes. There is no project-wide
symbol search. TypeScript evidence reads declared literal evidence only: it
provides no runtime or later-mutation guarantee, and TypeScript project
references and generated declaration files must be up to date.

| Function | Extracts | Refuses |
|---|---|---|
| `stringUnion(file, symbol)` | Members of a top-level type alias resolving to a string literal or union of string literals | Missing symbol (`missing_anchor`); type parameters, non-string-literal members, `any`/error types, syntax errors in `file` (`unresolved`) |
| `arrayKeys(file, symbol, field)` | Value of `field` in each element of a top-level `const` array of object literals | `let`/`var`, spreads, holes, non-object elements, computed property names not reducible to one string, missing or repeated `field`, non-literal/non-singleton-string values, arrays wrapped in a call, arbitrary `as T` or `<const>` assertions (`unresolved`) |
| `stringArray(file, symbol)` | Each element of a top-level `const` array of strings | `let`/`var`, spreads, holes, elements whose type is not a single string literal, arrays wrapped in a call, arbitrary `as T` or `<const>` assertions (`unresolved`) |
| `objectKeys(file, symbol)` | Each property name of a top-level `const` object literal | `let`/`var`, spreads, computed property names not reducible to one string, objects wrapped in a call, arbitrary `as T` or `<const>` assertions (`unresolved`) |

- **Accepted wrappers:** `as const`, `satisfies`, parentheses, `export`, and
  `declare`. Arbitrary `as T` type assertions and angle-bracket `<const>`
  assertions are unsupported and rejected as `unresolved`.
- **Type-checker resolution:** Imported aliases, indexed access (`T["k"]`),
  `typeof` derivations, and `const` object lookups (`id: TAB.editor`) resolve
  through the TypeScript type checker.
- **Sites:** A written union of string literals places each item at its literal
  (exposing duplicates). Derived unions place every item at the alias
  declaration and mark the item `derived`.

### YAML and JSON evidence (`snib/data` and `r.data`)

Go: `data.Values(r, file, path)`, `data.Keys(r, file, path)`,
`data.ValuesAt(r, file, segments...)`, `data.KeysAt(r, file, segments...)`.
TypeScript: `await r.data.values(file, path)`, `await r.data.keys(file, path)`
(where `path` is a dot-separated string or an array of segments).

| Path segment | Meaning |
|---|---|
| `name` | Required mapping field; absent is `missing_anchor` at the parent |
| `name?` | Optional mapping field; absent skips that branch; present with `null` is an `error` |
| `*` | Every value of a mapping |
| `<segment>[*]` | Every item of the sequence yielded by `<segment>` |

What both readers refuse:

- **Path syntax:** Dot-separated string paths (`Values`/`Keys` or a TS `string`)
  support the operators above (`name?`, `*`, `[*]`) and restrict field names to
  `[A-Za-z0-9_-]`. List-of-segments paths (`ValuesAt`/`KeysAt` in Go or
  `string[]` in TypeScript) match **literal mapping keys without operators**
  (for example `[]string{"$defs", "a.b"}` looks up the literal keys `"$defs"`
  and `"a.b"`).
- **Wrong node type:** Applying a field or `*` to a sequence/scalar, or `[*]`
  to a mapping/scalar, is an `error` at that node.
- **All-absent optional segment:** An optional segment absent in every branch
  is an `error` so a renamed field cannot silently empty the selection.
- **Node kind:** `Keys` requires mappings; `Values` requires string scalars.
- **String scalar rule (YAML):** Quoted scalars are strings. Plain scalars are
  strings only if they match `^[A-Za-z_][A-Za-z0-9_./:-]*$` and are not `null`,
  `true`, `false`, `yes`, `no`, `on`, `off`, or `~` in any case. Anything else
  is an `error` asking to quote it. JSON values must be JSON strings.
- **YAML portable subset restrictions:** Exactly one document. Duplicate keys
  anywhere in the file, anchors, aliases, merge keys (`<<`), explicit tags,
  leading UTF-8 BOM, standalone carriage returns (`\r` not followed by `\n`; LF
  and CRLF are supported), raw `U+0085`/`U+2028`/`U+2029` line separators, raw
  C0/DEL/C1 control characters, prolog `%` directives, ambiguous flow plain
  scalars ending with `:`, and non-portable double-quoted `\/` and `\'` escapes
  are all `error`. For malformed YAML syntax errors, `yaml.v3` may report site
  `0:0`.
- **JSON restrictions:** Duplicate keys anywhere in the file and trailing
  content are `error`.
- **Text encoding:** Files must be valid UTF-8. Unpaired UTF-16 surrogate
  escapes are an `error`.

Sites point at the key for `Keys` and at the scalar for `Values`.

## Limits

Built-in checks intentionally do not cover the following; write a custom rule
in the language of the code (or a unit test / compiler type) instead:

- Call arguments, string contents, signatures, struct tags, and local dataflow
  in Go (use `CallsTo`, `Argument`, `StringValue`, and AST/types in a custom
  Go rule).
- Behavior, control flow, reachability, nil safety, and concurrency.
  `arch.Precedes` checks source order within one function, not control flow.
- Any property of a rendered or executed result — write a unit or behavior
  test.
- Any property the TypeScript compiler can enforce by deriving a type — derive
  the type.
- Collections spread over many files (such as one entry per file in a
  directory) — gather the items in a custom rule.
- Markdown, SQL, shell, and other formats — parse them in a custom rule.
- TypeScript enums and class members.

## Writing an honest claim

A claim must state **only what the check actually establishes**, not the wider
goal that motivated it. Overstating a claim gives reviewers false confidence
about what the test suite enforces.

| Overstated claim (avoid) | Honest claim (write this) |
|---|---|
| "Configuration never reaches the network." | "The `internal/config` package does not directly import `net/http`." |
| "Scanned files cannot select policy." | "Every reference to `query.Load` and `docload.Load` inside `internal/engine/...` and `internal/query/...` is in `query.LoadModules` or `engine.Open`." |
| "`Validate` always runs before `Save`." | "In `(*Store).Apply`, the earliest direct call to `Validate` appears in source order before the earliest direct call to `Save`." |
| "All UI tabs work end to end." | "Each declared `Tab` member appears exactly once in `MENU`, and `MENU` lists no other tab." |
