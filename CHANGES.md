# Changelog

## v0.3.0

- Add a claim to each invariant, including test rules. For example, write
  `Claim: "Only the entry point may exit the process so callers can finish cleanup.",`
  beside `Name`. Evaluation rejects blank claims. Failures print `Result.Claim`.
- Replace `r.Diff(label, want, got)` with
  `r.Agree(snib.Side{Name: "wanted", Items: want}, snib.Side{Name: "actual", Items: got})`.
  Supply a `snib.GoItem(key, pos)` or `snib.InputItem(site)` for each entry.
  An empty side requires an explicit `AllowEmptyReason`. Duplicate keys fail.

### Smaller query API

Use `RefsTo` or `PackageRefs` for targeted references. For calls, use
`CallsTo` with an explicit policy for value uses, or `CallExprs` with
`ResolveCall` for a general walk. These replace `References`, `Selectors`
and `Calls`. File coverage and resolution kinds are
internal. Use the returned values directly and inspect `Result.Unresolved`
for unresolved sites. Use `Resolution.Builtin()` for builtin names, `IsNotReference()` for other non-references and `IsUnresolved()` for insufficient evidence.

### Reference targets

`RefsTo` and `PackageRefs` fail for missing targets under the main module’s Go roots. Declare each target in fixtures and use the declaring receiver for promoted methods. Inspect `Result.TargetFailures` for the rule, identity and reason. Tests can assert `snibtest.UndeclaredTarget`, `snibtest.UnknownTarget` or `snibtest.PromotedTarget`.

### Offline fixtures

`LoadFixture` and `snibtest.Fixture` now load offline with an empty module
cache and the local toolchain, overriding proxy settings in `Layout.GoEnv`.
For dependencies outside the standard library and fixture module, provide
a local module and add `require` and `replace` directives to the fixture's
`go.mod`. `Load` retains the repository's environment.
Use `errors.As` with `*snib.FixtureImportError` to read the missing import's
`ImportPath`. A fixture that requires a newer Go version fails with the
toolchain error. Run it with a sufficiently recent Go installation.

### Fixture coverage

- Enroll complete families with `os.Exit(snibtest.Run(m, family))` in TestMain.
  Select rules with `snibtest.Rule(t, family, name)` or `family.Rule(name)`.
  Use keyed struct literals for `Invariant` and `Result`. Evaluations carry
  `Result.Family` and `Result.Rule`, and `Finding.ViolationRule()` identifies
  an unchanged violation site.
- Add `snibtest.ExpectSite(t, res.Violations, file, line, key)` or
  `ExpectSites` to count-only fixtures. For data violations, use
  `r.ReportInput(snib.InputSite{File: file, Line: line, Key: key}, format, args...)`.

### Argument rules

- Replace `value, ok := r.ConstString(f, expr)` with `value, status := r.StringValue(f, expr, snib.ReportUse("use a constant string"))`. Replace `ok` with `status == snib.StringConstant`. A `snib.StringUnresolved` result fails the rule. For `snib.NotConstant`, choose `snib.AcceptUse(reason)` if the rule permits dynamic values.
- Replace a call-only filter inside `RefsTo` with `r.CallsTo(f, node, snib.ReportUse("call directly"), visit, targets...)`. The visitor takes `(*ast.CallExpr, snib.Identity)`. Use `snib.AcceptUse(reason)` to allow value references.
- Replace unchecked `call.Args[i]` with `r.Argument(call, i)` to fail the rule if the argument is missing.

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
