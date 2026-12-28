# Cross-language facts

Each Snib library can request located evidence facts from the other language's
toolchain. Only facts cross the process boundary — comparison, exemptions, and
reporting stay in the library running the rule.

Write a cross-language rule in **one** test suite: the side that depends on the
other.

## Directions and requirements

| Direction | API | Subprocess executed | Required on machine |
|---|---|---|---|
| Go reading TypeScript facts | `tsfacts.StringUnion`, `ArrayKeys`, `StringArray`, `ObjectKeys` | `node <scratch>/tsfacts-exporter.mjs` (bundled script embedded in `github.com/paintedwolf-ai/snib/tsfacts`) | Node.js 20 or later on `PATH`, and `typescript` 6.0 installed in the target project's `node_modules` |
| TypeScript reading Go facts | `r.go.stringConstants`, `arrayKeys`, `mapKeys`, `strings` | `go run github.com/paintedwolf-ai/snib/cmd/snib-facts` inside `go.module` | Go 1.23 or later on `PATH`, and `go.mod` requiring `github.com/paintedwolf-ai/snib` at the exact version of `@paintedwolf/snib` |

No shell is invoked and nothing is downloaded. TypeScript runs
`go run -mod=readonly github.com/paintedwolf-ai/snib/cmd/snib-facts` with
`GOTOOLCHAIN=local`, `GOPROXY=off`, `GONOPROXY=none`, and `GOSUMDB=off`
(ambient `GOFLAGS` is preserved when `buildContext` is omitted).

**Go module and workspace behavior:** `go.module` must contain its own `go.mod`
and `go.sum` explicitly requiring `github.com/paintedwolf-ai/snib` at the
matching release version:

```sh
go get github.com/paintedwolf-ai/snib/cmd/snib-facts@v0.4.0
```

Retain the requirement against `go mod tidy` using either a Go `tool` directive
in `go.mod` (Go 1.24+) or a blank import of a library package such as
`_ "github.com/paintedwolf-ai/snib"` in a Go test file (do not blank-import
`cmd/snib-facts`, which is `package main`). Commit `go.sum` and prime the
module cache with `go mod download` before running offline CI jobs. If an
active `go.work` file or explicit `GOWORK` environment variable is present,
the exporter fails clearly unless `GOWORK=off` is explicitly set for standalone
module mode.

A missing tool is always an `error`, never a skip. The cross-language seam
carries only the four TypeScript functions and four Go methods; a rule needing
custom logic for a language belongs in that language's suite.

**Process lifetime:** On timeout (120 s), Snib terminates the child process
group on Unix. If the parent test process itself is abruptly killed with
`SIGKILL`, the OS cannot run cleanup hooks and an in-flight exporter child may
continue briefly until it finishes or observes EOF on stdin.

## Version rule

Every request and response carries the Snib release version (for example
`"0.4.0"`).

- **Go -> TypeScript:** The embedded exporter and `tsfacts` ship in the same Go
  module release. If a mismatch ever occurs, evaluation fails with an `error`.
  The project's `node_modules/typescript` must be major version 6 (`typescript`
  6.0); it is resolved strictly inside the corpus (from `projectDir` up to the
  corpus root) and never falls through to parent directories outside the
  corpus.
- **TypeScript -> Go:** The Go module's `go.mod` must require
  `github.com/paintedwolf-ai/snib` at the exact release matching
  `@paintedwolf/snib`. Any version difference fails with an `error` telling you
  which version to install.

## Immutable batch rule

Cross-language fact loading runs **at most once per corpus (Go) or session
(TypeScript)** as a single immutable batch:

1. **Declare multi-query batches up front:**
   - In Go, pass `tsfacts.Project{Dir, Tsconfig, Queries}` using the typed
     constructors `StringUnionQuery`, `ArrayKeysQuery`, `StringArrayQuery`, and
     `ObjectKeysQuery`.
   - In TypeScript, pass `open({ root, go: { module, queries } })`.
2. **Omitting `Queries`/`queries`** implies a singleton batch for the first
   request made on that corpus or session.
3. **Configuration snapshotting and consistency:**
   - In **TypeScript**, `open({ root, go: { module, queries } })` snapshots
     `go.queries` at `open` time; mutating the array afterward neither adds nor
     removes queries from the session batch.
   - In **Go**, `tsfacts.Project` is passed on each query call. The first call
     snapshots `Project.Queries`, and every subsequent call on the same corpus
     must pass the same `Dir`, `Tsconfig`, and identical query set (otherwise
     it fails with `tsfacts: inconsistent Project.Queries batch for corpus`
     without spawning another process).
4. **Lazy, once-only execution:** The subprocess starts lazily on the first
   query (even under concurrent rules). Results and batch-level failures are
   cached for the corpus or session; repeated reads of a declared query reuse
   cached facts without spawning another process.
5. **Strict batch validation:** Asking for an undeclared query, a different
   `Project` (`Dir` or `Tsconfig`), or an inconsistent `Project.Queries` set
   fails immediately with an `error` without launching another process.
6. **Per-query isolation:** All response IDs, completeness, UTF-8 validity, and
   item/finding shapes are verified before exposing any facts. A valid
   per-query finding (`missing_anchor`, `unresolved`, `invalid_target`, or
   `error`) affects only the rules that requested that query.

## Failure messages

### Go reading TypeScript facts (`snib/tsfacts`)

| Condition | Failure message |
|---|---|
| Invalid query argument | `tsfacts: query <kind> requires a nonblank file path` / `... requires a nonblank symbol name` / `tsfacts: ArrayKeys requires a nonblank field name` / `tsfacts: invalid query kind <kind>` |
| Invalid `Project.Dir` or `Project.Tsconfig` | `tsfacts: invalid project Dir <dir>` / `tsfacts: invalid project Tsconfig <tsconfig>` |
| Query not in `Project.Queries` | `tsfacts: undeclared query <query> (not listed in Project.Queries)` or `tsfacts: undeclared query <query> (declare all TypeScript queries in Project.Queries)` |
| Different project on same corpus | `tsfacts: different TypeScript project {Dir:<dir>, Tsconfig:<ts>} (corpus already bound to {Dir:<dir>, Tsconfig:<ts>})` |
| Mismatched batch declaration | `tsfacts: inconsistent Project.Queries batch for corpus` or `tsfacts: inconsistent Project.Queries batch (corpus already bound to implicit singleton batch)` |
| `node` missing from `PATH` | `tsfacts: node not found in PATH; install Node.js 20 or later to read TypeScript facts` |
| `typescript` missing from project `node_modules` | `tsfacts: typescript not found in project node_modules for "<dir>"; install typescript 6.0 in the project (npm install -D typescript@^6.0.0)` |
| Unsupported `typescript` major version | `tsfacts: typescript <version> is not supported; install typescript 6.0 in the project (npm install -D typescript@^6.0.0)` |
| Exporter timeout (120 s) | `tsfacts: TypeScript exporter timed out after 2m0s; ensure Node.js 20+ and typescript 6.0 are installed` |
| Release mismatch | `tsfacts: exporter release mismatch: got "<got>", expected "<want>"; update github.com/paintedwolf-ai/snib to v<want>` |
| Non-zero exporter exit | `tsfacts: TypeScript exporter failed (<stderr>); ensure Node.js 20+ and typescript 6.0 are installed in node_modules` |
| Malformed or incomplete response | `tsfacts: TypeScript exporter produced invalid JSON output` / `tsfacts: exporter response incomplete: got <n> of <m> queries` / `tsfacts: exporter response contains unknown\|duplicate query id ...` / `tsfacts: exporter response for "<id>" contains incomplete item\|invalid UTF-8\|invalid item path\|invalid item site\|incomplete finding\|invalid finding kind` |
| Unpaired UTF-16 surrogate in TypeScript string | Reported at extraction as `unresolved` (or, defensively at the exporter wire boundary, `error`: `extracted TypeScript string contains an unpaired UTF-16 surrogate`) |

### TypeScript reading Go facts (`r.go` / `cmd/snib-facts`)

| Condition | Failure message |
|---|---|
| Session opened without `go` options | `Go facts requested but session was opened without go options (pass go: { module: ... } to open())` |
| Invalid `go.module` or `go.queries` | `invalid go.module path "<mod>"` / `go.queries must be an array of GoQuery objects` |
| Invalid query argument | `Go query requires a nonblank pkg` / `go.<method> requires a nonblank type\|symbol\|field name` / `go.<method> invalid projection "<proj>"` |
| Query not in `go.queries` | `undeclared Go query <query>: declare all Go queries in open({ go: { module, queries } })` |
| Missing module directory | `Go module directory "<dir>" does not exist; configure go.module and ensure go.mod requires github.com/paintedwolf-ai/snib v<release>` |
| Active Go workspace (`go.work` or `GOWORK`) | Refused before launching `go` as an `error` when `GOWORK` is unset/`auto` with a `go.work` in scope or set to a workspace file; set `GOWORK=off` explicitly for standalone module mode |
| `go` missing from `PATH` | `go not found in PATH; install the Go toolchain (Go 1.23 or later) to read Go facts` |
| `snib-facts` timeout (120 s) | `snib-facts timed out after 120000ms; ensure the Go toolchain is installed and go.mod requires github.com/paintedwolf-ai/snib v<release>` |
| Release mismatch | `snib-facts release mismatch: got "<got>", expected "<want>"; install github.com/paintedwolf-ai/snib v<want> in go.mod to match @paintedwolf/snib@<want>` |
| `go.mod` missing `snib` dependency | `snib-facts failed (<stderr>); add github.com/paintedwolf-ai/snib v<release> to go.mod` |
| Other `go run` failure | `snib-facts failed (<stderr>); ensure the Go toolchain is installed and go.mod requires github.com/paintedwolf-ai/snib v<release>` |
| Malformed or incomplete response | `snib-facts produced invalid UTF-8 output` / `snib-facts output contains an unpaired UTF-16 surrogate escape` / `snib-facts produced invalid JSON output: ...` / `snib-facts response incomplete: got <n> of <m> queries` / `snib-facts response contains unknown\|duplicate query id ...` / `snib-facts response for "<id>" contains malformed item\|finding` |
| Invalid UTF-8 in Go string | Reported at extraction as `unresolved` (or, defensively at the exporter wire boundary, `error`: `extracted Go string contains invalid UTF-8 bytes`) |
