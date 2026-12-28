# snib

`snib` checks repository invariants across code and data. It ships two native
libraries from one repository:

- **Go** (`github.com/paintedwolf-ai/snib`): rules are Go tests backed by the
  Go type checker, with collection checks, Go architecture checks
  (`snib/arch`), YAML/JSON readers (`snib/data`), TypeScript fact loading
  (`snib/tsfacts`), and test fixtures (`snib/snibtest`).
- **TypeScript** (`@paintedwolf/snib`, in [ts/](ts/)): rules are ordinary
  tests in `node:test` or Vitest backed by the project's own TypeScript
  compiler, with the same collection checks, YAML/JSON readers, Go fact
  loading, and fixtures.

A rule lives in the test suite of the code it protects. A rule about agreement
across Go and TypeScript lives in the suite that depends on the other side —
write it in one suite, not both. The two libraries share evidence across a
process boundary when needed, not an evaluator: each library compares, exempts,
and reports independently, and a shared [conformance suite](conformance/) holds
both to the same findings on the same inputs.

See [docs/checks.md](docs/checks.md) for the check and evidence reference,
[docs/cross-language.md](docs/cross-language.md) for cross-language setup and
failure modes, [ts/README.md](ts/README.md) for the TypeScript package guide,
and [examples/README.md](examples/README.md) for worked examples.

## When to write a rule

A rule states a general fact about how a repository is built. Write that fact
and why it matters in `Invariant.Claim` (or `claim` in TypeScript). Evaluation
rejects a missing or blank name or claim, including in fixtures. Every failure
shows the claim.

1. If a type or package visibility can enforce the boundary, use it.
2. A property the TypeScript compiler can enforce by deriving a type belongs to
   the compiler.
3. For a general language mistake or TypeScript import boundary, use a linter.
4. For a function's behavior or a product outcome, write a unit or behavior
   test.
5. If two sources must match, use a collection check (`ExactCoverage`,
   `EquivalentSets`, `Subset`, or `Unique`) to compare keyed items and report
   differences at the source.
6. Agreement across languages is a rule in the suite that depends on the other
   side, using `snib/tsfacts` from Go or `r.go` from TypeScript.
7. For Go package boundaries, ownership, construction boundaries, or call
   order, use `snib/arch`.
8. For another repository property, write a custom `Check` in the language of
   the code it reads and explain in review why the other approaches do not fit.

```go
exitBoundary := snib.Invariant{
	Name:    "exit-at-entry",
	Claim:   "Only the entry point references os.Exit.",
	Anchors: []snib.Anchor{snib.Func("cmd/app", "main")},
	Check: func(r *snib.Run) {
		arch.ExclusiveOwner(r, "exit",
			arch.Packages("./..."),
			[]snib.Identity{{Pkg: "os", Name: "Exit"}},
			arch.Func(
				snib.Identity{Pkg: "example.org/app/cmd/app", Name: "main"},
				"The entry point translates the final result into an exit status.",
			),
		)
	},
}
```

Put Go rules in a named `snib.Family` and run `snibtest.Check(t, corpus, family)`
against the repository. It validates the tables and runs each rule as a
subtest. Use `snib.Evaluate(corpus, rule)` to inspect an individual result. For
TypeScript rules, see [ts/README.md](ts/README.md).

## What snib does not do

Write rules in Go or TypeScript. `snib` provides no rule language, command-line
workflow, service, rule packs, warnings, severities, baselines, or analytics.
YAML and JSON are inputs only.

## Six ways an invariant fails

Both libraries use the same six outcome kinds. A rule passes only when its
callback finishes without error and records zero findings of any kind. Partial
evidence never passes.

1. **Violation (`violation`).** The repository breaks the rule and no declared
   exemption matches the finding's `(call, finding, key)` identity.
2. **Stale exemption (`stale_exemption`).** A declared exemption, architecture
   owner, or `Layout.Unexamined` entry matched nothing.
3. **Missing anchor (`missing_anchor`).** A file or declaration named by the
   rule does not exist, so renaming what a rule guards cannot silence it.
4. **Unresolved (`unresolved`).** Evidence could not be established completely
   from types or syntax. Exemptions never hide an unresolved site.
5. **Invalid target (`invalid_target`).** A named Go identity is undeclared,
   indeterminate, or promoted.
6. **Error (`error`).** Anything else: a missing tool, an invalid argument, a
   load failure, an empty selection, an unexamined Go file in scope, a thrown
   callback, or an unobserved async operation in TypeScript.

## Findings, sites, and exemptions

Every finding is identified by four fields: rule name, call ID, finding name,
and key.

- Every built-in check takes a **call ID** (`^[a-z][a-z0-9_]*$`) as its first
  argument, unique within the rule. Custom findings supply their own call ID
  and finding name; custom and built-in call IDs may not collide.
- **Exemptions** name `{Call, Finding, Key, Reason}` (all four required). One
  exemption matches every `violation` in the rule with the same call ID,
  finding name, and key. Two checks in one rule cannot share an exemption, and
  an exemption for one direction (`only_in_declared`) never hides the other
  (`only_in_registered`).
- **Sites** use corpus-relative paths with forward slashes, 1-based lines, and
  1-based UTF-8 byte columns. A finding may carry supporting sites (such as the
  first occurrence of a duplicate key).

For custom Go findings, pass a keyed `snib.ID{Call: call, Finding: finding, Key: key}`
to `r.ReportAt` (for Go positions) or `r.ReportInput` (for other inputs). Use
`r.Report(snib.ID{Call: call, Finding: finding}, format, args...)` for a
siteless summary (which has an empty key and cannot be exempted). Use
`r.Exempt(snib.ID{Call: call, Finding: finding, Key: key})` to consume an
exemption manually.

## Collection checks and evidence

Both libraries provide the four collection checks — `ExactCoverage`,
`EquivalentSets`, `Subset`, and `Unique` — and YAML/JSON readers. Go adds typed
Go evidence (`StringConstants`, `ArrayKeys`, `MapKeys`, `Strings`) and
architecture checks (`snib/arch`). TypeScript adds compiler-backed evidence
(`stringUnion`, `arrayKeys`, `stringArray`, `objectKeys`).

See [docs/checks.md](docs/checks.md) for the complete tables of finding names,
sites, keys, accepted and refused forms, and limits.

## Resolving Go references in custom rules

Every public Go identity query lives on `*snib.Run`, resolves by evidence
(up-front types for production packages, syntactic evidence first with
on-demand unit type-checking for tests and other Go roots), and records any
unresolved reference on `Result.Unresolved`.

- `r.RefsTo(f, node, visit, targets...)` visits calls and value references to
  specific canonical `snib.Identity` targets.
- `r.CallsTo(f, node, usePolicy, visit, targets...)` visits direct calls to
  named targets; pair with `r.Argument(call, i)` and
  `r.StringValue(f, expr, policy)` to inspect constant string arguments.
- `r.PackageRefs(f, node, pkg, visit)` visits every reference to a
  package-level declaration in `pkg`.
- `r.ResolveCall`, `r.ResolveSelector`, `r.ResolveIdent`, and `r.Qualified`
  resolve individual expressions.
- `snib.CallExprs`, `snib.CalleeName`, and `snib.SelectorName` inspect AST
  spelling only and make no identity claim.
- `snib.RunPart(r, name, load)` shares a derived scan that resolves references
  across rules while propagating unresolved sites and target failures.

A call through an interface has the identity of the interface's method, not of
the concrete type behind it. `Result.TargetFailures` identifies undeclared,
unknown, or promoted targets (`snibtest.UndeclaredTarget`,
`snibtest.UnknownTarget`, `snibtest.PromotedTarget`).

## Fixtures and proving a family can fail

In Go, `snibtest.Fixture(t, layout, "", files)` builds a temporary repository
offline with an empty module cache and local toolchain. Enroll complete
families in `TestMain` with `os.Exit(snibtest.Run(m, family))`. Select each
rule with `snibtest.Rule(t, family, name)` (and `snibtest.Bare(rule)` to clear
repository exemptions while keeping `arch` owners in force), pair a passing
control with a failing fixture, and assert the exact site with
`snibtest.ExpectSite(t, res.Violations, file, line, column, id)` or
`snibtest.ExpectSites`.

In TypeScript, use `fixture(rule, dir)`, `expectViolation(result, spec)`, and
`enrolled(rules, fixtures)` to verify that every rule has a failing fixture.

Enrollment (`snibtest.Run` and `enrolled`) tracks coverage per rule by design:
a single matched violation site credits the rule. When independent proof of two
separate checks matters, put each check in its own rule.

## Verification

Repository verification runs through `./task` (shared with
[.github/workflows/ci.yml](.github/workflows/ci.yml)). Run `./task --help` to
list all commands and environment variables.

- **Dependency priming (online, separate from offline tests):**
  `./task setup` (or `./task setup:go` / `./task setup:ts`).
- **Focused Go checks (Node absent, offline):**
  `./task go:fmt`, `./task go:vet`, `./task go:test`, or `./task go:isolated`.
- **Focused TypeScript checks (Go absent, offline):**
  `./task ts:typecheck`, `./task ts:test`, `./task ts:vitest`, `./task ts:pack`,
  or `./task ts:isolated`.
- **Cross-language checks (both toolchains, offline):**
  `./task exporter:check`, `./task crosslang:go`, `./task crosslang:ts`, or
  `./task crosslang`.
- **Full local verification:** `./task verify` (runs `go:isolated`,
  `ts:isolated`, `crosslang`, and `task:test`).
- **Shared-host queue controls:** `./task test:status` inspects host capacity,
  active/waiting tickets, and recent receipts across checkouts;
  `./task test:cancel -- <ticket> --reason "<why>"` withdraws one ticket.

## Upgrading

See [CHANGES.md](CHANGES.md) for breaking changes and migration instructions
for v0.4.0 and earlier releases.

## License

Apache License, Version 2.0. See [LICENSE](LICENSE).
