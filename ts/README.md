# @paintedwolf/snib

Repository invariant checks for TypeScript projects.

Plain TypeScript, ESM, strict types, and a peer dependency on `typescript` 6.0. Works with `node:test`, Vitest, or any test runner without runner-specific code.

## Usage

```ts
import { invariant, open } from "@paintedwolf/snib";

const tabs = invariant({
  name: "tabs-registered",
  claim: "Each declared tab appears exactly once in the menu, and the menu has no other entry.",
  anchors: ["tabs.ts", "menu.ts"],
  check(r) {
    r.exactCoverage(
      "menu",
      { name: "tabs", items: r.ts.stringUnion("tabs.ts", "Tab") },
      { name: "menu", items: r.ts.arrayKeys("menu.ts", "MENU", "id") },
    );
  },
});

const snib = await open({ root: ".", tsconfig: "tsconfig.json" });
try {
  await snib.assert(tabs);
} finally {
  await snib.close();
}
```

## Fail-closed execution

- A rule passes only when its callback completes without throwing or rejecting and produces zero findings of any kind (`violation`, `stale_exemption`, `missing_anchor`, `unresolved`, `invalid_target`, `error`).
- Tracked asynchronous `Run` operations must be observed and completed before the callback settles; unobserved or still-in-flight operations fail the rule with an `error`.
- Any call to `Run` after the callback has settled throws an `Error` immediately without mutating the published `Result`.
- Arbitrary detached JavaScript started outside `Run` (such as an unawaited timer that never touches `Run`) cannot be observed until it attempts to access `Run`.
