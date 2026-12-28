# The same rules in two test suites

These examples use the v0.4.0 Go and TypeScript APIs.

## One rule over data

The inputs are the [tab fixtures](fixtures/): `tabs.yaml` declares the tabs and `menu.json` registers them.

```go
var tabs = snib.Invariant{
	Name:    "tabs-registered",
	Claim:   "Each declared tab appears exactly once in the menu, and the menu has no other entry.",
	Anchors: []snib.Anchor{snib.File("tabs.yaml"), snib.File("menu.json")},
	Check: func(r *snib.Run) {
		r.ExactCoverage("menu",
			snib.Side{Name: "tabs", Items: data.Values(r, "tabs.yaml", "tabs[*]")},
			snib.Side{Name: "menu", Items: data.Values(r, "menu.json", "ids[*]")})
	},
}
```

```ts
import { test } from "node:test";
import { invariant, open } from "@paintedwolf/snib";

const tabs = invariant({
  name: "tabs-registered",
  claim: "Each declared tab appears exactly once in the menu, and the menu has no other entry.",
  anchors: ["tabs.yaml", "menu.json"],
  async check(r) {
    r.exactCoverage("menu",
      { name: "tabs", items: await r.data.values("tabs.yaml", "tabs[*]") },
      { name: "menu", items: await r.data.values("menu.json", "ids[*]") });
  },
});

test("settings", async (t) => {
  const snib = await open({ root: "fixtures/complete" });
  t.after(() => snib.close());
  await snib.assert(tabs);
});
```

Expected findings, identical from both libraries:

| Fixture | Call | Finding | Key | Site |
|---|---|---|---|---|
| `complete` | | none | | |
| `missing` | `menu` | `only_in_declared` | `editor` | `tabs.yaml` 3:5 |
| `extra` | `menu` | `only_in_registered` | `search` | `menu.json` 5:5 |
| `repeated` | `menu` | `duplicate_in_registered` | `editor` | `menu.json` 5:5, with 4:5 as the supporting site |

## One rule across languages

A Go vocabulary and a TypeScript registry. Here `WaitTrigger` is derived from
`TRIGGERS`, so the rule checks the `TRIGGERS` registry directly (via
`arrayKeys`) to preserve multiplicity and catch duplicate entries — a
compiler-derived union merges duplicates and cannot show repetition.

```go
// server/internal/wait/trigger.go
package wait

type Trigger string

const (
	TriggerMessage Trigger = "message"
	TriggerTimer   Trigger = "timer"
	TriggerDone    Trigger = "done"
)
```

```ts
// web/src/wait/triggers.ts
export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "done", label: "Finished" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
```

Written in the Go suite, because the server owns the vocabulary (load the
corpus with `snib.Load(root, snib.Layout{ModuleSubdir: "server"})`):

```go
var corpus = snib.Load(root, snib.Layout{ModuleSubdir: "server"})

var web = tsfacts.Project{
	Dir:      "web",
	Tsconfig: "tsconfig.json",
	Queries: []tsfacts.Query{
		tsfacts.ArrayKeysQuery("web/src/wait/triggers.ts", "TRIGGERS", "id"),
	},
}

var triggers = snib.Invariant{
	Name:    "wait-triggers-presented",
	Claim:   "Each wait trigger has exactly one presentation entry in the web client, and the client lists no other.",
	Anchors: []snib.Anchor{snib.File("server/internal/wait/trigger.go"), snib.File("web/src/wait/triggers.ts")},
	Exempt: []snib.Exemption{{
		Call: "presentation", Finding: "only_in_declared", Key: "timer",
		Reason: "The timer is armed by the host. A user never subscribes to it.",
	}},
	Check: func(r *snib.Run) {
		r.ExactCoverage("presentation",
			snib.Side{Name: "triggers", Items: r.StringConstants("internal/wait", "Trigger", snib.Value)},
			snib.Side{Name: "presented", Items: tsfacts.ArrayKeys(r, web, "web/src/wait/triggers.ts", "TRIGGERS", "id")})
	},
}
```

Or in the web suite, if the client is the side that must keep up (open the
session with `go: { module: "server", queries }` — omitting `queries` binds the
session to a single Go query; pass `"value"` or `"identity"` as the projection):

```ts
import { invariant, open } from "@paintedwolf/snib";

const triggers = invariant({
  name: "wait-triggers-presented",
  claim: "Each wait trigger has exactly one presentation entry in the web client, and the client lists no other.",
  anchors: ["server/internal/wait/trigger.go", "web/src/wait/triggers.ts"],
  exempt: [{
    call: "presentation", finding: "only_in_declared", key: "timer",
    reason: "The timer is armed by the host. A user never subscribes to it.",
  }],
  async check(r) {
    r.exactCoverage("presentation",
      { name: "triggers", items: await r.go.stringConstants("internal/wait", "Trigger", "value") },
      { name: "presented", items: r.ts.arrayKeys("web/src/wait/triggers.ts", "TRIGGERS", "id") });
  },
});

const snib = await open({
  root: "..",
  tsconfig: "web/tsconfig.json",
  go: {
    module: "server",
    queries: [
      { kind: "string_constants", pkg: "internal/wait", type: "Trigger", projection: "value" },
    ],
  },
});
try {
  await snib.assert(triggers);
} finally {
  await snib.close();
}
```

The exemption allows a trigger with no entry. It does not allow an entry named `timer` with no trigger. That is `only_in_registered` and still fails, and the exemption then goes stale.

Write the rule in one suite, not both.

## Custom logic beside a built-in

Custom logic stays in the language of the code it reads. This rule adds a check no built-in has, under its own call ID.

```ts
async check(r) {
  // ...the exactCoverage call above...
  const source = r.program.getSourceFile(r.path("web/src/wait/triggers.ts"));
  for (const entry of labelEntries(source)) {
    if (entry.label.trim() === "") {
      r.report(
        {
          call: "labels",
          finding: "blank_label",
          key: entry.id,
          file: "web/src/wait/triggers.ts",
          line: entry.line,
          column: entry.column,
        },
        "presentation entry has no label",
      );
    }
  }
}
```

## A Go architecture rule

```go
var loaders = snib.Invariant{
	Name:    "policy-loaders-have-named-callers",
	Claim:   "Every reference to query.Load and docload.Load inside the analysis packages is in one of two functions.",
	Anchors: []snib.Anchor{snib.File("internal/query/load.go"), snib.File("internal/docload/load.go")},
	Check: func(r *snib.Run) {
		arch.ExclusiveOwner(r, "loaders",
			arch.Packages("internal/engine/...", "internal/query/..."),
			[]snib.Identity{
				{Pkg: "example.org/project/internal/query", Name: "Load"},
				{Pkg: "example.org/project/internal/docload", Name: "Load"},
			},
			arch.Func(snib.Identity{Pkg: "example.org/project/internal/query", Name: "LoadModules"}, "Delegates decoding to docload."),
			arch.Func(snib.Identity{Pkg: "example.org/project/internal/engine", Name: "Open"}, "A rules path may name one module."))
	},
}
```

The claim says what the check establishes. It does not say that scanned files cannot select policy, which is the reason the rule exists and not something a reference check proves.
