# snib

`snib` is a small Go library for cross-tree repository invariants: table rows evaluated over one fail-closed corpus per test binary.

## Five ways an invariant fails

1. **Violation.** The check reports one or more violations (`r.Report`, `r.ReportAt`, or `r.ReportKey`) that are not exempted.
2. **Unresolved reference.** Resolution cannot establish what a reference refers to from evidence. `Exempt` never hides an unresolved site. A check that reads `TypedPackage.Info` directly gets no such protection.
3. **Missing anchor.** An anchor declared on the invariant (`File`, `Dir`, `GoPath`, `Package`, `Decl`, `Func`, `Named`, or `AnchorFunc`) cannot be found in the corpus, so renaming what an invariant guards cannot silence it.
4. **Stale exemption.** A declared `Exemption` is never consumed by `r.Exempt(key)` during evaluation.
5. **Load error or empty selection.** Reading a file, parsing or type-checking the Go corpus, loading a memoized `Part` or `RunPart`, or selecting files/packages/declarations fails or matches nothing.

## Resolving references

Every public identity query lives on `*Run`, resolves by evidence (up-front types for production packages, syntactic evidence first with on-demand unit type-checking for tests and other Go roots), and records any unresolved reference on the run's `Result.Unresolved`.

### Targeted references (`RefsTo`)

Use `r.RefsTo` to find calls and value references (function values, method values, variables, constants, types) to specific canonical `Identity` targets:

```go
targets := []snib.Identity{
	{Pkg: "os", Name: "Exit"},
	{Pkg: "os", Recv: "File", Name: "Write"},
}
for _, f := range r.GoFiles(snib.AnyGo, "internal") {
	r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
		r.ReportKey(f.Site(ref.Pos), ref.Pos, "forbidden %s (%s)", ref.Object, ref.Use)
	}, targets...)
}
```

`RefsTo` filters by target name before resolving on both typed and untyped files, so unrelated expressions in cgo packages or test files do not trigger on-demand type-checking or record unresolved sites. A call through an interface has the identity of the interface's method, not of the concrete type behind it.

On real and fixture corpora, `RefsTo` and `PackageRefs` check declarations in the main module under `Layout.GoRoots` before walking, even with a nil node. Main-module paths outside those roots, other modules and the standard library receive shape validation only. A misspelled external target cannot trigger a violation on its own, so require a failing fixture for the rule.

Generated, build-constrained and test declarations count. An external test package uses the import path with `_test` appended. A file outside the directory’s package and a struct field cannot supply an identity. Use the interface name for an explicit interface method and the declaring receiver for a promoted method.

`Result.TargetFailures` identifies the rule and target. Assert `snibtest.UndeclaredTarget` for missing declarations, `snibtest.UnknownTarget` when the available types cannot settle a target, and `snibtest.PromotedTarget` for a promotion. In the last case `TargetFailure.Declaring` gives the identity to write instead.

### Checking arguments

Use `CallsTo` for rules about call arguments. Use `RefsTo` when the rule inspects references themselves, including values. Both resolve the same identities. A function taken as a value may be called later through a variable. Choose what happens at the reference, where its identity is still known.

```go
getenv := snib.Identity{Pkg: "os", Name: "Getenv"}
for _, f := range r.GoFiles(snib.AnyGo, "internal") {
	r.CallsTo(f, f.Syntax(), snib.AcceptUse("only direct reads name a key here"), func(c *ast.CallExpr, id snib.Identity) {
		key, status := r.StringValue(f, r.Argument(c, 0), snib.AcceptUse("dynamic keys are selected by the caller"))
		if status == snib.StringConstant && key == "PATH" {
			r.ReportKey(f.Site(c.Pos()), c.Pos(), "use the resolved path")
		}
	}, getenv)
}
```

`Argument` takes a zero-based index into the written arguments. An out-of-range index fails the rule. `StringValue` accepts any expression and returns a `StringStatus`. A literal, a named constant and a constant concatenation all yield `StringConstant`. A variable yields `NotConstant` and applies the second policy. Insufficient evidence yields `StringUnresolved` and fails the rule regardless of policy.

Each `UsePolicy` requires a reason to accept or a message to report. For a closed list of keys, use `snib.ReportUse("read the key directly")` in `CallsTo` to report the value reference and `snib.ReportUse("use a constant key")` in `StringValue` to report a dynamic key at the expression. Check each constant against the list in the visitor.

### Whole-package and general queries

- `r.PackageRefs(f, node, pkg, visit)` visits every reference to a package-level declaration in `pkg`, skipping files that neither belong to nor import `pkg`.
- `r.References(f, node, visit)` visits every resolved reference to a package-level declaration or method below `node`, tagged `snib.RefCall` or `snib.RefValue`.
- `r.ResolveCall(f, call)`, `r.ResolveSelector(f, sel)`, and `r.ResolveIdent(f, id)` return a three-state `Resolution` (`Resolved`, `NotAReference`, or `Unresolved`).
- `r.Calls(f, node, visit)`, `r.Selectors(f, node, visit)`, and `r.Qualified(f, expr)` provide resolved convenience walks.
- `snib.CallExprs(node, visit)`, `snib.CalleeName(call)`, and `snib.SelectorName(sel)` inspect AST spelling only (including builtins, conversions, and calls through function variables, struct fields, or closures) and make no identity claim.

### Shared derived inputs (`RunPart`)

When multiple invariants share a memoized scan that resolves references, load it with `snib.RunPart` instead of `snib.Part` so any unresolved sites recorded during loading are replayed into every invariant that reads the part:

```go
index := snib.RunPart(r, "call-index", func(r *snib.Run) (*myIndex, error) {
	return buildIndex(r)
})
```

A `RunPart` loader has no rule of its own and may not call `Report`, `ReportAt`, `ReportKey`, or `Exempt`.

## Packages

- `github.com/paintedwolf-ai/snib`: `Family`, `Invariant`, `Anchor`, `Exemption`, `Finding`, `Result`, `Evaluate`, `Corpus` with memoized `Part`/`RunPart` and fail-closed accessors, evidence-backed reference resolution (`Identity`, `Resolution`, `Reference`, `RefsTo`, `PackageRefs`, `References`), and the typed Go corpus (`GoCorpus`, `Program`, AST and selector helpers).
- `github.com/paintedwolf-ai/snib/snibtest`: fixture builder (`Fixture`, `With`, `Rule`, `Bare`) and outcome and site assertions (`Passes`, `Violates`, `Unresolved`, `MissesAnchor`, `StaleExemption`, `Fails`, `Expect`, `ExpectSite`, `ExpectSites`).

## Upgrading from v0.1.0

See [CHANGES.md](CHANGES.md) for the full list of added, changed, and removed names with replacements.

## License

Apache License, Version 2.0. See [LICENSE](LICENSE).
