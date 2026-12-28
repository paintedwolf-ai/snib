# @paintedwolf/snib

Repository invariant checks for TypeScript projects.

Plain TypeScript, ESM, strict types, and a peer dependency on `typescript` 6.0.
Works with `node:test`, Vitest, or any test runner without runner-specific
code. Requires Node.js 20 or later.

## Install

```sh
npm install -D @paintedwolf/snib typescript@^6.0.0
```

## Public example under `node:test`

Using a `fixtures/complete/` directory containing `tabs.yaml` and `menu.json`:

```ts
import { test } from "node:test";
import { invariant, open } from "@paintedwolf/snib";

const tabs = invariant({
  name: "tabs-registered",
  claim: "Each declared tab appears exactly once in the menu, and the menu has no other entry.",
  anchors: ["tabs.yaml", "menu.json"],
  async check(r) {
    r.exactCoverage(
      "menu",
      { name: "tabs", items: await r.data.values("tabs.yaml", "tabs[*]") },
      { name: "menu", items: await r.data.values("menu.json", "ids[*]") },
    );
  },
});

test("tabs are registered", async (t) => {
  const snib = await open({ root: "fixtures/complete" });
  t.after(() => snib.close());
  await snib.assert(tabs);
});
```

## Public example under Vitest

```ts
import { describe, it } from "vitest";
import { invariant, open } from "@paintedwolf/snib";

const tabs = invariant({
  name: "tabs-registered",
  claim: "Each declared tab appears exactly once in the menu, and the menu has no other entry.",
  anchors: ["tabs.yaml", "menu.json"],
  async check(r) {
    r.exactCoverage(
      "menu",
      { name: "tabs", items: await r.data.values("tabs.yaml", "tabs[*]") },
      { name: "menu", items: await r.data.values("menu.json", "ids[*]") },
    );
  },
});

describe("settings", () => {
  it("registers every declared tab", async () => {
    const snib = await open({ root: "fixtures/complete" });
    try {
      await snib.assert(tabs);
    } finally {
      await snib.close();
    }
  });
});
```

## API overview

- `open({ root, tsconfig?, go? })` creates a session. It builds one TypeScript
  `Program` on first use and caches any Go fact batch for the session. Call
  `await snib.close()` when done.
- `invariant({ name, claim, anchors, exempt?, check })` defines a rule.
  `anchors` are corpus-relative paths. `exempt` entries require
  `{ call, finding, key, reason }`.
- **TypeScript evidence** (synchronous, compiler-backed):
  `r.ts.stringUnion(file, symbol)`, `r.ts.arrayKeys(file, symbol, field)`,
  `r.ts.stringArray(file, symbol)`, `r.ts.objectKeys(file, symbol)`.
- **YAML and JSON evidence** (async):
  `await r.data.values(file, path)`, `await r.data.keys(file, path)`.
- **Go evidence** (async, requires Go 1.23+ and `github.com/paintedwolf-ai/snib`
  at the matching version in `go.mod`):
  open the session with `open({ root, tsconfig, go: { module, queries } })`
  (omitting `queries` binds the session to a singleton batch for the first Go
  query only; declare `queries` up front whenever a session makes more than one
  Go query).
  - `await r.go.stringConstants(pkg, type, proj)`
  - `await r.go.arrayKeys(pkg, symbol, field, proj)`
  - `await r.go.mapKeys(pkg, symbol, proj)`
  - `await r.go.strings(pkg, symbol)`
  - `proj` is `"value"` (constant string value) or `"identity"` (named constant
    identity `<pkg>.<Name>`).
- **Collection checks** (synchronous):
  `r.exactCoverage(call, declared, registered)`,
  `r.equivalentSets(call, left, right)`,
  `r.subset(call, members, allowed)`,
  `r.unique(call, members)`.
- **Custom checks:** `r.program`, `r.checker`, `r.path(file)`,
  `r.report({ call, finding, key?, file?, line?, column? }, message)`
  (requires a nonblank `key` whenever `file` is set), and
  `r.exempt({ call, finding, key })`.
- **Fixtures:** `fixture(rule, dir, options?)` evaluates `rule` against a
  fixture directory with exemptions cleared. `expectViolation(result, spec)`
  asserts a sited violation. `enrolled(rules, fixtures)` verifies that every
  rule in `rules` has a failing fixture, matching by exact `Invariant` object
  identity (pass the same rule object passed to `fixture()`).

## Fail-closed execution

- A rule passes only when its callback completes without throwing or rejecting
  and produces zero findings of any kind (`violation`, `stale_exemption`,
  `missing_anchor`, `unresolved`, `invalid_target`, `error`).
- Do not reuse evidence lists across rules.
- Tracked asynchronous `Run` operations (`r.data.*`, `r.go.*`) must be observed
  and completed before the callback settles; await complete async chains before
  returning from `check(r)`. Unobserved or still-in-flight operations fail the
  rule with an `error`.
- Any call to `Run` after the callback has settled throws an `Error`
  immediately without mutating the published `Result`.
- Arbitrary detached JavaScript started outside `Run` (such as an unawaited
  timer that never touches `Run`) cannot be observed until it attempts to
  access `Run`.
