# snib

`snib` is a small Go library for cross-tree repository invariants: table rows evaluated over one fail-closed corpus per test binary.

## Four ways an invariant fails

1. **Violation.** The check reports one or more violations (`r.Report` or `r.ReportAt`) that are not exempted.
2. **Missing anchor.** An anchor declared on the invariant (`File`, `Dir`, `GoPath`, `Package`, `Decl`, `Func`, `Named`, or `AnchorFunc`) cannot be found in the corpus, so renaming what an invariant guards cannot silence it.
3. **Stale exemption.** A declared `Exemption` is never consumed by `r.Exempt(key)` during evaluation.
4. **Load error or empty selection.** Reading a file, parsing or type-checking the Go corpus, loading a memoized `Part`, or selecting files/packages/declarations fails or matches nothing.

## Packages

- `github.com/paintedwolf-ai/snib`: `Family`, `Invariant`, `Anchor`, `Exemption`, `Result`, `Evaluate`, `Corpus` with memoized `Part`s and fail-closed accessors, and the typed Go corpus (`GoCorpus`, `Program`, AST and selector helpers).
- `github.com/paintedwolf-ai/snib/snibtest`: fixture builder (`Fixture`, `With`, `Rule`, `Bare`) and outcome assertions (`Passes`, `Violates`, `MissesAnchor`, `StaleExemption`, `Fails`, `Expect`).

## License

Apache License, Version 2.0. See [LICENSE](LICENSE).
