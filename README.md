# snib

`snib` is a small Go library for cross-tree repository invariants: table rows evaluated over one fail-closed corpus per test binary.

## Five ways an invariant fails

1. **Violation.** The check reports one or more violations (`r.Report`, `r.ReportAt`, or `r.ReportKey`) that are not exempted.
2. **Unresolved reference.** Resolution cannot establish what a reference refers to from evidence. `Exempt` never hides an unresolved site. Direct readers of `TypedPackage.Info` stay public without automatic unresolved protection.
3. **Missing anchor.** An anchor declared on the invariant (`File`, `Dir`, `GoPath`, `Package`, `Decl`, `Func`, `Named`, or `AnchorFunc`) cannot be found in the corpus, so renaming what an invariant guards cannot silence it.
4. **Stale exemption.** A declared `Exemption` is never consumed by `r.Exempt(key)` during evaluation.
5. **Load error or empty selection.** Reading a file, parsing or type-checking the Go corpus, loading a memoized `Part` or `RunPart`, or selecting files/packages/declarations fails or matches nothing.

## Packages

- `github.com/paintedwolf-ai/snib`: `Family`, `Invariant`, `Anchor`, `Exemption`, `Finding`, `Result`, `Evaluate`, `Corpus` with memoized `Part`/`RunPart` and fail-closed accessors, and the typed Go corpus (`GoCorpus`, `Program`, AST and selector helpers).
- `github.com/paintedwolf-ai/snib/snibtest`: fixture builder (`Fixture`, `With`, `Rule`, `Bare`) and outcome and site assertions (`Passes`, `Violates`, `Unresolved`, `MissesAnchor`, `StaleExemption`, `Fails`, `Expect`, `ExpectSite`, `ExpectSites`).

## License

Apache License, Version 2.0. See [LICENSE](LICENSE).
