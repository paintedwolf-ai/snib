# Changelog

## v0.4.0

### Findings, exemptions, and reporting

Every finding now carries a four-part identity: rule name, call ID, finding
name, and key. `snib.ID{Call, Finding, Key}` is validated on use: `Call` and
`Finding` must match `^[a-z][a-z0-9_]*$`. Call IDs must be unique across
built-in checks in a rule and may not collide with custom call IDs in either
order.

| Previous call or type | Write instead |
|---|---|
| `r.Agree(left, right)` | `r.ExactCoverage(callID, declared, registered)` (or `EquivalentSets`, `Subset`, `Unique`) |
| Repeated key in a comparison side (was a usage error) | Reported as a `violation` (`duplicate_in_declared`, `duplicate_in_registered`, `duplicate`) with the first occurrence in `Finding.Evidence` |
| `snib.Exemption{Key, Reason}` | `snib.Exemption{Call: call, Finding: finding, Key: key, Reason: reason}` (all four required; matches only a `violation` with the same call, finding, and key) |
| `r.Exempt(key)` | `r.Exempt(snib.ID{Call: call, Finding: finding, Key: key})` |
| `r.ReportAt(pos, key, format, args...)` | `r.ReportAt(pos, snib.ID{Call: call, Finding: finding, Key: key}, format, args...)` |
| `r.ReportInput(site, format, args...)` | `r.ReportInput(site, snib.ID{Call: call, Finding: finding, Key: key}, format, args...)` |
| `r.Report(format, args...)` | `r.Report(snib.ID{Call: call, Finding: finding}, format, args...)` (siteless findings require an empty `Key` and cannot be exempted) |
| `r.CallsTo` / `r.StringValue` with `snib.ReportUse(...)` | Violations reported by `ReportUse` now carry `snib.ID{Call: "calls_to", Finding: "value_use", Key: f.Site(pos)}` for `CallsTo` and `snib.ID{Call: "string_value", Finding: "not_constant", Key: f.Site(pos)}` for `StringValue`; update `Exemption` and `snibtest.ExpectSite` calls accordingly |
| `Finding` (`File`, `Line`, `Key`, `Message`, `Reason`) | `Finding` gains `Call`, `Name`, `Column` (1-based byte column), and `Evidence []InputSite`. Because `Evidence` is a slice, `Finding` is no longer comparable (`==` or map key); compare with `reflect.DeepEqual`, explicit fields, or `snibtest.ExpectSite`/`ExpectSites` |
| `InputSite` (`File`, `Line`, `Key`) | `InputSite` gains `Column` (1-based byte column; `0` means unknown) |
| `Result.StaleExemptions []string` | `Result.StaleExemptions []snib.ID`; `Result` also gains `ConsumedExemptions []snib.ID` and `Unexamined []string` |
| `Result.MissingAnchors []string` | `Result.MissingAnchors []snib.Finding` (with `File`, `Line`, `Column`, `Message`); use `(*Run).ReportMissingAnchor` for located missing anchors |
| Located Go errors (previously unlocated `error`) | Located Go errors now expose `*snib.SiteError` (`Call`, `File`, `Line`, `Column`, `Message`) via `errors.As` |
| `Layout.GoEnv []string` | Replaced by `Layout.Contexts []snib.BuildContext` and `Layout.Unexamined []snib.UnexaminedFile`. Move `GOOS`, `GOARCH`, and build tags into `BuildContext{GOOS, GOARCH, Tags, Cgo}`; set `Cgo: true` explicitly if cgo is required (explicit contexts default to `CGO_ENABLED=0`). Other Go environment variables come from the process environment |
| `Finding.File` with `Layout.ModuleSubdir` set | Go finding `File` sites are now corpus-relative (prefixed with `ModuleSubdir` when set), while `GoFile.Site` and `arch` finding keys remain module-relative |
| `GoFile.Site(pos)` returning `file:Name` for methods | `GoFile.Site(pos)` now includes the receiver (`file:T.Name` or `file:(*T).Name`) and `file:<package>` for package-level sites; update method exemption keys accordingly |
| `snibtest.ExpectSite(t, findings, file, line, key)` | `snibtest.ExpectSite(t, findings, file, line, column, snib.ID{Call: call, Finding: finding, Key: key})` |
| `snibtest.ExpectSites(t, findings, want)` | Now asserts `Call`, `Name`, `File`, `Line`, `Column`, `Key`, and `Evidence` in order |
| Blank `Invariant.Name` | `Evaluate` now rejects empty or whitespace-only `Invariant.Name` with an `error` |

### New packages and cross-language support

- Added `(*Run).ExactCoverage`, `(*Run).EquivalentSets`, `(*Run).Subset`, and
  `(*Run).Unique`, plus `Projection` (`Value`, `ByIdentity`), `Item.AsDerived`,
  and Go evidence methods `(*Run).StringConstants`, `(*Run).ArrayKeys`,
  `(*Run).MapKeys`, and `(*Run).Strings`.
- Added `Layout.Contexts` (`BuildContext{GOOS, GOARCH, Tags, Cgo}`),
  `Layout.Unexamined` (`UnexaminedFile{File, Reason}`), `Result.Unexamined`,
  `(*Corpus).Programs`, and package `github.com/paintedwolf-ai/snib/arch`
  (`ForbidImports`, `ForbidReferences`, `RequireImports`, `RequireCalls`,
  `ExclusiveOwner`, `ConstructionBoundary`, and `Precedes`).
- Added package `github.com/paintedwolf-ai/snib/data` (`Keys`, `KeysAt`,
  `Values`, `ValuesAt`) for YAML and JSON evidence.
- Added package `github.com/paintedwolf-ai/snib/tsfacts` (`Project`, `Query`,
  `StringUnion`, `ArrayKeys`, `StringArray`, `ObjectKeys`, and `*Query`
  constructors) for reading TypeScript facts from Go rules via an embedded
  exporter under Node 20+.
- Added `github.com/paintedwolf-ai/snib/cmd/snib-facts` for exporting Go facts
  to TypeScript rules.
- Added the TypeScript library `@paintedwolf/snib` in `ts/` with TypeScript
  compiler evidence, YAML/JSON evidence, Go fact loading, collection checks,
  and fixture helpers, held to the Go library by the shared `conformance/`
  suite.

## v0.3.0

### Update the rules and runner

Give each invariant a claim, including rules built in tests. Put
`Claim: "Only the entry point may exit the process so callers can finish cleanup.",`
beside `Name`. A blank claim fails before the check runs. Use keyed literals
for `Invariant`, `Result` and findings. Read `result.Family`, `result.Rule` and
`result.Claim` when formatting failures.

Replace the loop over families with `snibtest.Check(t, corpus, families...)`.
The runner checks the tables and runs the rules as subtests.

| Previous call | Write instead |
|---|---|
| `r.ReportAt(pos, format, args...)` | `r.ReportAt(pos, f.Site(pos), format, args...)` or supply a key specific to the property |
| `r.ReportKey(key, pos, format, args...)` | `r.ReportAt(pos, key, format, args...)` |
| `r.Report(format, args...)` for a data violation | `r.ReportInput(snib.InputSite{File: file, Line: line, Key: key}, format, args...)` |
| `r.Diff(label, want, got)` | `r.Agree(snib.Side{Name: "wanted", Items: want}, snib.Side{Name: "actual", Items: got})` |

Supply a `snib.GoItem(key, pos)` or `snib.InputItem(site)` per entry.
Keys must be unique on each side. Explain an empty side with
`AllowEmptyReason`. A difference points to the item that exists.
Use `r.Report` for summaries. A summary alone cannot prove a rule caught
the right site.

### Update reference and argument queries

| Previous call | Write instead |
|---|---|
| `snib.StringLit(expr)` | `snib.LiteralString(expr)` for a literal |
| `value, ok := r.ConstString(f, expr)` | `value, status := r.StringValue(f, expr, snib.ReportUse("use a constant string"))` and check `status == snib.StringConstant` |
| `r.Calls(f, node, visit)` | `r.CallsTo(f, node, snib.ReportUse("call directly"), visit, targets...)` for named targets. For every call, use `snib.CallExprs(node, func(c *ast.CallExpr) { res := r.ResolveCall(f, c); if res.IsResolved() { visit(c, res.Object) } })` |
| `r.References(f, node, visit)` | `r.RefsTo(f, node, visit, targets...)` or `r.PackageRefs(f, node, pkg, visit)` |
| `r.Selectors(f, node, visit)` | Walk the syntax with `ast.Inspect` and call `res := r.ResolveSelector(f, sel)` on each selector |
| `ref.File` | Keep the file passed to the query in the callback's enclosing scope |

`CallsTo` visits direct calls with `func(*ast.CallExpr, snib.Identity)`.
Its policy covers value references. Read arguments with `r.Argument(call, i)`
using a zero-based index. A missing argument fails the rule.
`StringValue` accepts named constants and constant expressions. Its policy
covers `snib.NotConstant`. Use `snib.AcceptUse(reason)` where the rule
allows the use. Neither policy can suppress `snib.StringUnresolved`.

| Removed resolution detail | Replacement |
|---|---|
| `Resolution.Kind`, `ResolutionKind`, its `String` method, `Resolved`, `NotAReference`, `Unresolved` | Check `res.IsResolved()`, `res.IsNotReference()` or `res.IsUnresolved()`. The fixture outcome `snibtest.Unresolved` remains public. |
| `Resolution.NotRef`, `NotRefKind`, its `String` method, `NotRefBuiltin`, `NotRefDynamicCall` | `name, ok := res.Builtin()` or `res.IsDynamicCall()` |
| `NotRefOther`, `NotRefConversion`, `NotRefLocal` | `res.IsNotReference()` groups these cases. Use typed syntax if the distinction matters. |
| `Resolution.ObjKind` | Use `ref.ObjKind` in a reference query |
| `Resolution.Reason`, `Resolution.Detail`, `Resolution.Pos` | Inspect `result.Unresolved` for each finding's `Reason`, `Message`, `File` and `Line`. For the expression position use `expr.Pos()`. |

### Read inputs through the rule

| Removed access | Replacement |
|---|---|
| `Corpus.Layout()` | Retain the layout passed to `snib.Load(root, layout)` |
| `GoCorpus.File`, `GoCorpus.Decl` | `r.GoFile(rel)` and `r.Declaration(dir, name)` require the input |
| `GoCorpus.HasDecl`, `GoCorpus.HasFunc` | Declare `snib.Decl(dir, name)` or `snib.Func(dir, name)` in `Anchors` |
| `GoFile.ImportPath` | Use `id, ok := r.Qualified(f, expr)` and read `id.Pkg` for a resolved qualified name |
| `GoFile.Path`, `TreeFile.Path` | Use `f.Rel` within the module or selected tree, respectively |
| `Program.PackageForFile` | Use `r.TypedPackage(f.Dir)` for production packages. Use resolution queries for test files. |
| `Program.TypeErrors`, `TypedPackage.TypeErrors` | Read `result.Err` and `result.Unresolved` after evaluation |
| `Corpus.FileCoverage`, `GoCorpus.FileCoverage`, `GoFile.Coverage`, `FileCoverage` and its `String` method | Issue the query directly and check `result.Failed()`. File coverage is internal. |

The file classifications `CoverageTypedUpFront`, `CoverageTypedOnDemand`,
`CoverageBuildConstraint`, `CoverageExcludedLayout` and `CoverageNotListed`
are private. No public classification replaces them.

### Repair fixtures and enroll families

`RefsTo` and `PackageRefs` fail for missing targets under the main module’s Go roots. Declare each target in fixtures and use the declaring receiver for promoted methods. Inspect `Result.TargetFailures` for the rule, identity and reason. Tests can assert `snibtest.UndeclaredTarget`, `snibtest.UnknownTarget` or `snibtest.PromotedTarget`.

`LoadFixture` and `snibtest.Fixture` now load offline with an empty module
cache and the local toolchain, overriding proxy settings in `Layout.GoEnv`.
For dependencies outside the standard library and fixture module, provide
a local module and add `require` and `replace` directives to the fixture's
`go.mod`. `Load` retains the repository's environment.
Use `errors.As` with `*snib.FixtureImportError` to read the missing import's
`ImportPath`. A fixture that requires a newer Go version fails with the
toolchain error. Run it with a sufficiently recent Go installation.

Pass `""` as the module header to `snibtest.Fixture` in place of
`snibtest.DefaultModule`. Use a local replacement for every dependency
the fixture needs to load.

Select the production rule with `snibtest.Rule(t, family, name)` or
`rule, ok := family.Rule(name)`. For each rule, assert the violation
and use `snibtest.ExpectSite(t, result.Violations, file, line, key)`
or `snibtest.ExpectSites` on the actual findings. Pair it with a passing
control. `finding.ViolationRule()` identifies the rule behind an unchanged
violation. Enroll a complete family with
`os.Exit(snibtest.Run(m, family))` in `TestMain`. Run the full package
without filters to check coverage.

## v0.2.0

`v0.2.0` replaces spelling-based call/selector matching with evidence-backed identity resolution, adds on-demand per-unit type-checking for test files and non-`SourceRoots` packages, fails closed on unresolved references, and represents violations and unresolved sites as structured `Finding` values.

### Removed names and replacements

| Removed in v0.2.0 | Replacement |
|---|---|
| `(*TypedPackage).Callee(call)` | `r.ResolveCall(f, call)` or `r.RefsTo(f, node, visit, targets...)` |
| `(*GoFile).Calls(node, visit)` | `r.RefsTo(f, node, visit, targets...)` for targeted identity checks; `r.Calls(f, node, visit)` for all resolved package-level function and method calls; `snib.CallExprs(node, visit)` for a plain AST walk by spelling (including builtins, conversions, and calls through function variables, struct fields, or closures) |
| `(*GoFile).Selectors(node, visit)` | `r.RefsTo(f, node, visit, targets...)`, `r.PackageRefs(f, node, pkg, visit)`, or `r.Selectors(f, node, visit)` |
| `(*GoFile).Qualified(expr)` | `r.Qualified(f, expr)` (returns `(Identity, bool)`) |
| `(*GoCorpus).ConstString(f, expr)` | `r.ConstString(f, expr)` |

Note when moving `f.Calls` to `r.RefsTo`: `RefsTo` also reports uses as a value (such as function or method values), also reports unqualified uses inside the declaring package, and does not match a call through an interface, a function-typed struct field, or another type with a method of the same name. In a test file or an untyped file, `r.Calls` and `RefCall` also visit a conversion to a type declared in another package and a call through another module's function variable. For a rule that intentionally means "anything called `X`" across receivers or function fields, use `snib.CallExprs` with `snib.CalleeName`.

### Changed behavior and types

| Changed in v0.2.0 | Details and migration |
|---|---|
| `Result.Violations` | Changed from `[]string` to `[]Finding`. Read `f.File`, `f.Line`, `f.Key`, `f.Message`, or `f.String()`; in fixture tests, assert sites with `snibtest.ExpectSite` / `snibtest.ExpectSites`. |
| `Layout.ExcludeTypeCheck` | When empty and `SourceRoots` contains `.`, defaults to `[]string{"test"}` so repository-root layouts do not type-check `test/...` up front. Set `ExcludeTypeCheck` explicitly to override. |
| `snibtest.Expect(t, res, want, count)` | Classifies evaluations with `len(res.Unresolved) > 0` as `snibtest.Unresolved` and enforces `count > 0` for both `snibtest.Violates` and `snibtest.Unresolved`. |
| `CalleeName` and `SelectorName` | Retained as AST spelling-only helpers making no identity claim. |

### Added names

**Package `github.com/paintedwolf-ai/snib`:**

- Identity and resolution: `Identity`, `(Identity).Is`, `(Identity).IsMethod`, `(Identity).String`, `IdentityOf`, `ObjectKind` (`ObjUnknown`, `ObjFunc`, `ObjMethod`, `ObjVar`, `ObjConst`, `ObjType`), `Resolution`, `ResolutionKind` (`Resolved`, `NotAReference`, `Unresolved`), `(Resolution).IsResolved`, `(Resolution).IsUnresolved`, `(Resolution).IsDynamicCall`, `NotRefKind` (`NotRefOther`, `NotRefLocal`, `NotRefBuiltin`, `NotRefConversion`, `NotRefDynamicCall`), `UnresolvedReason` (`ReasonNone`, `ReasonShadowedQualifier`, `ReasonUnknownImportName`, `ReasonDotImport`, `ReasonCgoTypeError`, `ReasonMissingTypeInfo`, `ReasonTypesRequired`).
- Run-level queries and helpers: `(*Run).ResolveIdent`, `(*Run).ResolveSelector`, `(*Run).ResolveCall`, `RefUse` (`RefCall`, `RefValue`), `Reference`, `(*Run).References`, `(*Run).RefsTo`, `(*Run).PackageRefs`, `(*Run).Calls`, `(*Run).Selectors`, `(*Run).Qualified`, `(*Run).ConstString`, `CallExprs`.
- Findings, keyed reporting, and shared parts: `Finding` (fields `File`, `Line`, `Key`, `Message`, `Reason`), `Result.Unresolved`, `(*Run).ReportKey`, `RunPart`.
- Coverage and diagnostics: `FileCoverage` (`CoverageTypedUpFront`, `CoverageTypedOnDemand`, `CoverageBuildConstraint`, `CoverageExcludedLayout`, `CoverageNotListed`), `(*Corpus).FileCoverage`, `(*GoCorpus).FileCoverage`, `(*GoFile).Coverage`, `(*Program).PackageForFile`, `(*Program).TypeErrors`, `(*TypedPackage).TypeErrors`, `Stats.OnDemandUnits`, `Stats.OnDemandChecks`.
- Formatting methods: `String()` on `Identity`, `ResolutionKind`, `NotRefKind`, `UnresolvedReason`, `ObjectKind`, `FileCoverage`, `RefUse`, `Finding`, and `snibtest.Outcome`.

**Package `github.com/paintedwolf-ai/snib/snibtest`:**

- `Unresolved` outcome.
- `ExpectSite(t, findings, file, line, key)` and `ExpectSites(t, findings, want)`.
