# snib agent policy

snib is two native libraries in one repository — Go
(`github.com/paintedwolf-ai/snib`) and TypeScript (`@paintedwolf/snib`, in
`ts/`) — for repository invariants that fail closed. Other repositories hold
their own target state with them. Start with [README.md](README.md) and the
source. A wrong answer here is silent in every repository that imports it.

## Architecture invariants

- The Go core package (`snib`) imports no parser and no YAML library. YAML and
  JSON reading live in `snib/data`; Go architecture checks live in `snib/arch`;
  TypeScript fact loading lives in `snib/tsfacts`.
- The two evaluators (Go and TypeScript) are independent. Each compares,
  exempts, and reports by itself. Neither library is the oracle for the other.
- The embedded exporter (`tsfacts/exporter.mjs`) reuses the TypeScript evidence
  reader (`ts/src/ts-evidence.ts`), bundled to one file and committed. CI
  rebuilds it (`npm --prefix ts run build:exporter`) and fails on any diff.
- The conformance suite (`conformance/`) is what keeps both libraries equal.
- A change to a collection check or to a YAML/JSON data rule changes both
  libraries and a conformance case in one commit.

## Fail closed

An invariant fails on a violation, a missing anchor, a stale exemption, an
unresolved site, an invalid target, an empty selection, an unexamined file in
scope, or a load/tool error. It never passes because it found nothing to look
at.

- Every accessor ends or fails the check when it cannot read what it was asked
  for or when a selection is empty. Do not add one that returns a zero value
  instead.
- A new way to fail is a named kind in `Result` with its own outcome in
  `snibtest` and TypeScript `OutcomeKind`. Do not fold it into an existing
  kind.
- Nil, the empty string, and an empty slice/array are not answers. When a
  helper cannot decide, it says so with a reason and a position.
- Missing external toolchains (`node`, `typescript`, `go`) are always an
  `error`, never a skip.

## No heuristics

Heuristics are prohibited throughout snib. A deterministic guess is still a
heuristic.

Decide what a name refers to from evidence: a type-checked use, a parsed
declaration, an import whose package name is known, the TypeScript type
checker, or the layout the caller declared. A familiar spelling establishes
nothing.

- Never derive a package name from an import path, a kind from a file name, or
  an identity from how an identifier is spelled.
- Check what binds an identifier before treating it as a package reference. A
  local, a parameter, or a dot import can make the same spelling mean something
  else.
- Distinguish unresolved from absent. When evidence is short, report the site
  as unresolved. Never convert a limit or missing evidence into a pass.
- A helper that returns spelling, such as a bare callee name, says so in its
  documentation and makes no identity claim.
- Over-approximate toward unresolved. Saying unresolved too often costs a rule
  author a narrower selection. Resolving wrongly costs every consumer a false
  pass.

## One owner per decision

- One place decides each question: what a reference refers to, what a file's
  package is, whether a file is type-checked, what counts as a test file, how
  TypeScript symbols are extracted. Extend that owner. Do not add a second
  lookup beside it.
- The syntactic and typed views of the Go corpus agree wherever both can
  answer. Test that agreement directly.
- State coverage. A file the Go type checker does not reach says why, and a
  non-test Go file in an architecture check's scope that no build context
  compiles fails unless explicitly listed in `Layout.Unexamined`.

## Mechanism only

snib holds the mechanism: family, invariant, anchor, exemption, result, the
corpus/session with memoized parts, the Go/TypeScript/data evidence readers,
the collection and architecture checks, and the fixture helpers.

- Nothing here knows a consumer. Import nothing from one, name none in code or
  public documents, and encode no repository layout: the layout is a parameter.
- Product knowledge belongs in the consumer's own rules and corpus parts.
- Keep dependencies few. Adding a module or npm package is a design decision,
  not a convenience.
- The Go corpus parses once and type-checks once per context per test binary;
  the TypeScript session builds one `Program` per session; cross-language fact
  exporters run at most once per corpus or session as one immutable batch.
- Read only. Never modify the repository under evaluation or download packages
  during evaluation (`GOPROXY=off`, `GOSUMDB=off`, no shell invocation).

## Greenfield, with versions

- Design the cleanest implementation of the current requirements. Change
  interfaces directly and remove what is superseded in the same change. No
  compatibility shim, deprecated alias, or second path.
- The release is `v0`. A breaking change ships as a new minor version with each
  changed name listed in [CHANGES.md](CHANGES.md) and the line a consumer
  writes instead.
- A published version cannot be changed. Before tagging, run every known
  consumer's invariant suite against the exact commit and read each result that
  differs.
- Declare Go and Node/TypeScript versions every consumer builds with.
- Keep comments short and explain non-obvious constraints. Keep history and
  task narration out of source.

## Verification

- Every exported helper that decides something has a fixture that shows the
  behavior, a near-identical one that defeats it, and one that stays
  unresolved. Change names and formatting independently of behavior.
- Assert the kind of result and where it is: call, finding name, file, line,
  byte column, and key. Never search rendered text.
- Avoid wording checks, tests that grep source, incident-only regressions, and
  snapshots that freeze output. Fold a found defect into an existing table.
- Fix the cause of a failure. Never skip a failing case, weaken a check, or add
  an exemption to get green.
- Build fixtures from original minimal source with generic synthetic names.
  Keep private source, repository names, host addresses, and paths out of
  commits.
- Verify through `./task`, which shares verification definitions with
  [CI](.github/workflows/ci.yml) and coordinates admission across checkouts on
  shared hosts:
  - Inspect queue state first: `./task test:status`. Cancel a stuck or
    unneeded ticket with `./task test:cancel -- <ticket> --reason "<why>"`.
  - Prime dependencies online before offline verification: `./task setup`
    (or `./task setup:go` / `./task setup:ts`).
  - Go isolated (Node absent, offline): `./task go:isolated` (or focused
    `./task go:fmt`, `./task go:vet`, `./task go:test`).
  - TypeScript isolated (Go absent, offline + packed consumer check):
    `./task ts:isolated` (or focused `./task ts:typecheck`, `./task ts:test`,
    `./task ts:vitest`, `./task ts:pack`).
  - Exporter bundle and cross-language (both toolchains, offline):
    `./task exporter:check`, `./task crosslang:go`, `./task crosslang:ts`, or
    `./task crosslang`.
  - Task runner self-test and DCO: `./task task:test`, `./task dco`.
  - Full local verification: `./task verify`.
- For prose-only edits inspect the diff, links, and `git diff --check`.

## Preserve concurrent work

- Inspect status before editing. Work on an isolated, descriptively named
  branch and worktree. Base on current `main` unless a real dependency
  requires another base.
- Leave unrelated files, staged changes, and processes alone. Never reset,
  discard, unstage, or stash another person's work. Stage only authored paths
  and sign off commits (`git commit -s`).
- Push early to a draft pull request and keep its description current. Do not
  merge, force-push, tag, publish, or change repository visibility without
  explicit authority.
- Report the result, verification, and remaining limitations. Distinguish
  proposed behavior from implemented and verified behavior.
