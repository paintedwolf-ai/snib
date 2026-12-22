# snib

`snib` is a small Go library for cross-tree repository invariants: table rows evaluated over one fail-closed corpus per test binary.

## When to write a rule

A rule states a general fact about how a repository is built. Write that fact and why it matters in `Invariant.Claim`. Evaluation rejects a missing or blank claim, including in fixtures. Every failure shows the claim.

1. If a type or package visibility can enforce the boundary, use it.
2. For a general Go mistake, use a linter.
3. For a function's behavior or a product outcome, write a unit or behavior test.
4. If only specific places may use a target, report each reference by site and name the allowed sites in `Exempt` with reasons. An unused permission fails the rule.
5. If two sources must match, use `r.Agree` to compare keyed entries and report differences at the source.
6. For another repository property, write a custom `Check` and explain in review why the other approaches do not fit.

```go
exitBoundary := snib.Invariant{
	Name:    "exit-at-entry",
	Claim:   "Only the entry point may exit the process so callers can finish cleanup.",
	Anchors: []snib.Anchor{snib.Func("cmd/app", "main")},
	Exempt: []snib.Exemption{
		{Key: "cmd/app/main.go:main", Reason: "The entry point translates the final result into an exit status."},
	},
	Check: func(r *snib.Run) {
		for _, f := range r.GoFiles(snib.Production, ".") {
			r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
				r.ReportAt(ref.Pos, f.Site(ref.Pos), "return an error to the entry point")
			}, snib.Identity{Pkg: "os", Name: "Exit"})
		}
	},
}
```

## What snib does not do

Write rules in Go. snib provides no YAML or query language, rule packs, warnings, severities, baselines or analytics. A consumer that needs another language supplies its parser through `Part`.

## Six ways an invariant fails

1. **Violation.** The check reports one or more violations (`r.Report`, `r.ReportAt`, or `r.ReportInput`) that are not exempted.
2. **Unresolved reference.** Resolution cannot establish what a reference refers to from evidence. `Exempt` never hides an unresolved site. A check that reads `TypedPackage.Info` directly gets no such protection.
3. **Missing anchor.** An anchor declared on the invariant (`File`, `Dir`, `GoPath`, `Package`, `Decl`, `Func`, `Named`, or `AnchorFunc`) cannot be found in the corpus, so renaming what an invariant guards cannot silence it.
4. **Stale exemption.** A declared `Exemption` is never consumed by `r.Exempt(key)` during evaluation.
5. **Usage error, load error or empty selection.** An invalid rule fails before its check runs. Reading a file, parsing or type-checking the Go corpus, loading a memoized `Part` or `RunPart`, or selecting files/packages/declarations fails or matches nothing.
6. **Invalid target.** A query names a missing, indeterminate or promoted target under a main-module Go root. See `Result.TargetFailures`.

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
		r.ReportAt(ref.Pos, f.Site(ref.Pos), "forbidden %s (%s)", ref.Object, ref.Use)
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
			r.ReportAt(c.Pos(), f.Site(c.Pos()), "use the resolved path")
		}
	}, getenv)
}
```

`Argument` takes a zero-based index into the written arguments. An out-of-range index fails the rule. `StringValue` accepts any expression and returns a `StringStatus`. A literal, a named constant and a constant concatenation all yield `StringConstant`. A variable yields `NotConstant` and applies the second policy. Insufficient evidence yields `StringUnresolved` and fails the rule regardless of policy.

Each `UsePolicy` requires a reason to accept or a message to report. For a closed list of keys, use `snib.ReportUse("read the key directly")` in `CallsTo` to report the value reference and `snib.ReportUse("use a constant key")` in `StringValue` to report a dynamic key at the expression. Check each constant against the list in the visitor.

### Whole-package and general queries

- `r.PackageRefs(f, node, pkg, visit)` visits every reference to a package-level declaration in `pkg`, skipping files that neither belong to nor import `pkg`.
- Use `r.ResolveCall(f, call)`, `r.ResolveSelector(f, sel)` and `r.ResolveIdent(f, id)` for individual expressions. Read `result.Object` when `result.IsResolved()` is true. Use `IsNotReference` for conversions, locals or builtins. `Builtin()` identifies a predeclared function and `IsDynamicCall` identifies calls through function values. A failed resolution adds an unresolved site to the rule.
- For a general call walk, pass each call from `snib.CallExprs` to `r.ResolveCall`. Use `r.Qualified(f, expr)` to check a qualified name.
- `snib.CallExprs(node, visit)`, `snib.CalleeName(call)`, and `snib.SelectorName(sel)` inspect AST spelling only (including builtins, conversions, and calls through function variables, struct fields, or closures) and make no identity claim.

### Shared derived inputs (`RunPart`)

When multiple invariants share a memoized scan that resolves references, load it with `snib.RunPart` instead of `snib.Part` so any unresolved sites recorded during loading are replayed into every invariant that reads the part:

```go
index := snib.RunPart(r, "call-index", func(r *snib.Run) (*myIndex, error) {
	return buildIndex(r)
})
```

A `RunPart` loader has no rule of its own and may not call `Report`, `ReportAt`, or `Exempt`.

## Proving a family can fail

Enroll complete families in the package that holds their fixtures. In its
`TestMain(m *testing.M)`, call `os.Exit(snibtest.Run(m, family))`. Pass more
families as additional arguments. The check runs after parallel tests finish.
A full run fails with a sorted list of uncovered rules. Fixtures in another
package run in a separate process and cannot contribute. A nonempty `-run`,
`-skip`, `-list` or `-fuzz` filter reports coverage unchecked and preserves
the test exit status. Run the package without filters in CI.

Use `snibtest.Check(t, corpus, families...)` for the real tree. It validates the family tables and runs each rule as a subtest on the supplied corpus.

In each fixture or matrix row, use `rule := snibtest.Rule(t, family, name)`.
Evaluate that rule as declared or use `snibtest.Bare(rule)` to remove repository
exemptions. Pair a passing control with a fixture that asserts `Violates` and
checks the actual violations with `ExpectSite` or `ExpectSites`. Match file,
line and key exactly. Go positions require a nonblank key. Only a matched
violation site credits the named rule. An outcome count, an unresolved site
or an invariant taken directly from a slice cannot supply that evidence.
A misspelled external target can pass shape validation but leaves its rule
uncovered when no fixture can make it match.

For data, use `r.ReportInput(snib.InputSite{File: "config/list", Line: 2, Key: "beta"}, "invalid entry")`.
Supply a clean slash-separated repository-relative path and a nonempty key.
The key consumes an exemption just as in `ReportAt`. Use a one-based line
where the input has lines. Zero asserts that the input has no lines, including
a missing file. The caller supplies this fact because reporting need not read
the input. Use `Report` for summaries beside specific findings.
A rule reporting only summaries remains uncovered.

## Comparing declared sets

Use `r.Agree(snib.Side{Name: "constants", Items: constants}, snib.Side{Name: "schema", Items: schema})`.
Build items with `snib.GoItem(key, pos)` or `snib.InputItem(site)`.
Each side needs a distinct name, unique nonblank keys and valid sites, even
for keys that agree. An empty side fails unless it states an
`AllowEmptyReason`. Two empty sides with reasons agree.

Each difference names the missing side and is reported where the item exists.
The item key is the exemption key. A single exemption for that key covers
either direction.

## Packages

- `github.com/paintedwolf-ai/snib`: `Family`, `Invariant`, `Anchor`, `Exemption`, `Finding`, `Result`, `Evaluate`, `Corpus` with memoized `Part`/`RunPart` and fail-closed accessors, evidence-backed reference resolution (`Identity`, `Reference`, `RefsTo`, `PackageRefs`), and the typed Go corpus (`GoCorpus`, `Program`, AST and selector helpers).
- `github.com/paintedwolf-ai/snib/snibtest`: fixture builder (`Fixture`, `With`, `Rule`, `Bare`) and outcome and site assertions (`Passes`, `Violates`, `Unresolved`, `MissesAnchor`, `StaleExemption`, `Fails`, `Expect`, `ExpectSite`, `ExpectSites`).

## Upgrading

See [CHANGES.md](CHANGES.md) for the full list of added, changed, and removed names with replacements.

## License

Apache License, Version 2.0. See [LICENSE](LICENSE).
