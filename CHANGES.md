# Changelog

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
- Findings, keyed reporting, and shared parts: `Finding`, `(Finding).String`, `Result.Unresolved`, `(*Run).ReportKey`, `RunPart`.
- Coverage and diagnostics: `FileCoverage` (`CoverageTypedUpFront`, `CoverageTypedOnDemand`, `CoverageBuildConstraint`, `CoverageExcludedLayout`, `CoverageNotListed`), `(*GoCorpus).FileCoverage`, `(*Program).TypeErrors`, `Stats.OnDemandUnits`, `Stats.OnDemandChecks`.

**Package `github.com/paintedwolf-ai/snib/snibtest`:**

- `Unresolved` outcome.
- `ExpectSite(t, findings, file, line, key)` and `ExpectSites(t, findings, want)`.
