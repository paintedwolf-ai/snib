# snib agent policy

snib is a small Go library for repository invariants: named rows, evaluated
over one corpus that loads once, that fail closed. Other repositories hold
their own target state with it. Start with [README.md](README.md) and the
source. A wrong answer here is silent in every repository that imports it.

## Fail closed

An invariant fails on a violation, a missing anchor, a stale exemption, an
empty selection and a load error. It never passes because it found nothing to
look at.

- Every accessor ends the check when it cannot read what it was asked for or
  when a selection is empty. Do not add one that returns a zero value instead.
- A new way to fail is a named kind in `Result` with its own outcome in
  `snibtest`. Do not fold it into an existing kind.
- Nil, the empty string and an empty slice are not answers. When a helper
  cannot decide, it says so with a reason and a position.

## No heuristics

Heuristics are prohibited throughout snib. A deterministic guess is still a
heuristic.

Decide what a name refers to from evidence: a type-checked use, a parsed
declaration, an import whose package name is known, or the layout the caller
declared. A familiar spelling establishes nothing.

- Never derive a package name from an import path, a kind from a file name, or
  an identity from how an identifier is spelled.
- Check what binds an identifier before treating it as a package reference. A
  local, a parameter or a dot import can make the same spelling mean something
  else.
- Distinguish unresolved from absent. When evidence is short, report the site
  as unresolved. Never convert a limit or missing evidence into a pass.
- A helper that returns spelling, such as a bare callee name, says so in its
  documentation and makes no identity claim.
- Over-approximate toward unresolved. Saying unresolved too often costs a
  rule author a narrower selection. Resolving wrongly costs every consumer a
  false pass.

## One owner per decision

- One place decides each question: what a reference refers to, what a file's
  package is, whether a file is type-checked, what counts as a test file.
  Extend that owner. Do not add a second lookup beside it.
- The syntactic and typed views of the corpus agree wherever both can answer.
  Test that agreement directly.
- State coverage. A file the type checker does not reach says why, and a rule
  can read that.

## Mechanism only

snib holds the mechanism: family, invariant, anchor, exemption, result, the
corpus with memoized parts, the Go corpus and the fixture helper.

- Nothing here knows a consumer. Import nothing from one, name none in code
  and encode no repository layout: the layout is a parameter.
- Product knowledge belongs in the consumer's own families and corpus parts.
- Keep dependencies few. Adding a module is a design decision, not a
  convenience.
- The corpus parses once and type-checks once per test binary. Keep `Stats`
  able to show that.
- Read only. Never build, execute or modify the repository under evaluation
  beyond what the Go toolchain's listing needs.

## Greenfield, with versions

- Design the cleanest implementation of the current requirements. Change
  interfaces directly and remove what is superseded in the same change. No
  compatibility shim, deprecated alias or second path.
- The module is `v0`. A breaking change ships as a new minor version with each
  changed name listed and the line a consumer writes instead.
- A published version cannot be changed. Before tagging, run every known
  consumer's invariant suite against the exact commit and read each result
  that differs.
- Declare a Go version every consumer builds with.
- Keep comments short and explain non-obvious constraints. Keep history and
  task narration out of source.

## Verification

- Every exported helper that decides something has a fixture that shows the
  behavior, a near-identical one that defeats it and one that stays
  unresolved. Change names and formatting independently of behavior.
- Assert the kind of result and where it is: file, line and key. Never search
  rendered text.
- Avoid wording checks, tests that grep source, incident-only regressions and
  snapshots that freeze output. Fold a found defect into an existing table.
- Fix the cause of a failure. Never skip a failing case, weaken a check or add
  an exemption to get green.
- Build fixtures from original minimal source with `snibtest`. Keep private
  source and paths out of commits.
- Run `gofmt -l .`, `go vet ./...` and `go test -race -count=1 ./...` as
  [CI](.github/workflows/ci.yml) does. For prose-only edits inspect the diff,
  links and `git diff --check`.

## Preserve concurrent work

- Inspect status before editing. Work on an isolated, descriptively named
  branch and worktree. Base on current main unless a real dependency requires
  another base.
- Leave unrelated files, staged changes and processes alone. Never reset,
  discard, unstage or stash another person's work. Stage only authored paths
  and sign off commits.
- Push early to a draft pull request and keep its description current. Do not
  merge, force-push, tag, publish or change repository visibility without
  explicit authority.
- Report the result, verification and remaining limitations. Distinguish
  proposed behavior from implemented and verified behavior.
