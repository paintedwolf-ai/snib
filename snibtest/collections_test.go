package snibtest

import (
	"errors"
	"slices"
	"testing"

	"github.com/paintedwolf-ai/snib"
)

var collections = snib.Family{Name: "collections", Invariants: []snib.Invariant{
	{
		Name:    "exact-coverage",
		Claim:   "Every declared kind must be registered once so dispatch handles every case.",
		Anchors: []snib.Anchor{snib.Package("kinds")},
		Check: func(r *snib.Run) {
			r.ExactCoverage("kinds_cov",
				snib.Side{Name: "declared", Items: r.StringConstants("kinds", "Kind", snib.Value)},
				snib.Side{Name: "registered", Items: r.MapKeys("kinds", "handlers", snib.Value)},
			)
		},
	},
	{
		Name:    "equivalent-sets",
		Claim:   "Listed modes must match declared modes regardless of order or repetition.",
		Anchors: []snib.Anchor{snib.Package("modes")},
		Check: func(r *snib.Run) {
			r.EquivalentSets("modes_eq",
				snib.Side{Name: "declared", Items: r.StringConstants("modes", "Mode", snib.Value)},
				snib.Side{Name: "listed", Items: r.Strings("modes", "listed")},
			)
		},
	},
	{
		Name:    "subset",
		Claim:   "Every configured route must use a declared kind.",
		Anchors: []snib.Anchor{snib.Package("routes")},
		Check: func(r *snib.Run) {
			r.Subset("routes_sub",
				snib.Side{Name: "routes", Items: r.ArrayKeys("routes", "table", "Kind", snib.Value)},
				snib.Side{Name: "allowed", Items: r.StringConstants("routes", "Kind", snib.Value)},
			)
		},
	},
	{
		Name:    "unique",
		Claim:   "Declared kinds must have distinct string values so serialization is unambiguous.",
		Anchors: []snib.Anchor{snib.Package("kinds")},
		Check: func(r *snib.Run) {
			r.Unique("kinds_uniq",
				snib.Side{Name: "declared", Items: r.StringConstants("kinds", "Kind", snib.Value)},
			)
		},
	},
}}

func TestExactCoverageGoByValueAndIdentity(t *testing.T) {
	t.Parallel()

	t.Run("value projection pass and violations", func(t *testing.T) {
		t.Parallel()
		passSrc := `package kinds

type Kind string

const (
	Alpha Kind = "alpha"
	Beta  Kind = "beta"
)

var handlers = map[Kind]int{
	Alpha: 1,
	Beta:  2,
}
`
		cPass := Fixture(t, snib.Layout{}, "", map[string]string{"kinds/kinds.go": passSrc})
		defer cPass.Close()
		Expect(t, snib.Evaluate(cPass, Rule(t, collections, "exact-coverage")), Passes, 0)

		// Missing from registered (only_in_declared)
		missRegSrc := `package kinds

type Kind string

const (
	Alpha Kind = "alpha"
	Beta  Kind = "beta"
)

var handlers = map[Kind]int{
	Alpha: 1,
}
`
		cMissReg := Fixture(t, snib.Layout{}, "", map[string]string{"kinds/kinds.go": missRegSrc})
		defer cMissReg.Close()
		res := snib.Evaluate(cMissReg, Rule(t, collections, "exact-coverage"))
		Expect(t, res, Violates, 1)
		ExpectSite(t, res.Violations, "kinds/kinds.go", 7, 2, snib.ID{Call: "kinds_cov", Finding: "only_in_declared", Key: "beta"})

		// Extra in registered (only_in_registered)
		extraRegSrc := `package kinds

type Kind string

const (
	Alpha Kind = "alpha"
)

var handlers = map[Kind]int{
	Alpha:         1,
	Kind("gamma"): 2,
}
`
		cExtraReg := Fixture(t, snib.Layout{}, "", map[string]string{"kinds/kinds.go": extraRegSrc})
		defer cExtraReg.Close()
		res = snib.Evaluate(cExtraReg, Rule(t, collections, "exact-coverage"))
		Expect(t, res, Violates, 1)
		ExpectSite(t, res.Violations, "kinds/kinds.go", 11, 2, snib.ID{Call: "kinds_cov", Finding: "only_in_registered", Key: "gamma"})
	})

	t.Run("duplicates and missing key combined", func(t *testing.T) {
		t.Parallel()
		// Two constants share value "dup" and neither is in registered; also
		// registered has "regdup" twice and "regdup" is in declared once.
		src := `package kinds

type Kind string

const (
	Dup1   Kind = "dup"
	Dup2   Kind = "dup"
	Shared Kind = "shared"
)

type Entry struct{ Kind Kind }

var entries = []Entry{
	{Kind: Shared},
	{Kind: Shared},
}
`
		c := Fixture(t, snib.Layout{}, "", map[string]string{"kinds/kinds.go": src})
		defer c.Close()
		rule := snib.Invariant{
			Name:    "exact-dups",
			Claim:   "Declared kinds and table entries must correspond one-to-one.",
			Anchors: []snib.Anchor{snib.Package("kinds")},
			Check: func(r *snib.Run) {
				r.ExactCoverage("cov",
					snib.Side{Name: "declared", Items: r.StringConstants("kinds", "Kind", snib.Value)},
					snib.Side{Name: "registered", Items: r.ArrayKeys("kinds", "entries", "Kind", snib.Value)},
				)
			},
		}
		res := snib.Evaluate(c, rule)
		Expect(t, res, Violates, 3)
		ExpectSites(t, res.Violations, []snib.Finding{
			// First occurrence of "dup" reports only_in_declared once:
			{
				Call: "cov", Name: "only_in_declared",
				File: "kinds/kinds.go", Line: 6, Column: 2, Key: "dup",
			},
			// Second occurrence of "dup" reports duplicate_in_declared with first as Evidence:
			{
				Call: "cov", Name: "duplicate_in_declared",
				File: "kinds/kinds.go", Line: 7, Column: 2, Key: "dup",
				Evidence: []snib.InputSite{{File: "kinds/kinds.go", Line: 6, Column: 2, Key: "dup"}},
			},
			// Second occurrence of Shared in registered reports duplicate_in_registered with first as Evidence:
			{
				Call: "cov", Name: "duplicate_in_registered",
				File: "kinds/kinds.go", Line: 15, Column: 9, Key: "shared",
				Evidence: []snib.InputSite{{File: "kinds/kinds.go", Line: 14, Column: 9, Key: "shared"}},
			},
		})
	})

	t.Run("by identity projection", func(t *testing.T) {
		t.Parallel()
		// Two constants with identical string value are distinct by identity.
		src := `package kinds

type Kind string

const (
	First  Kind = "same"
	Second Kind = "same"
)

type Entry struct{ Kind Kind }

var entries = []Entry{
	{Kind: First},
	{Kind: Second},
}
`
		c := Fixture(t, snib.Layout{}, "", map[string]string{"kinds/kinds.go": src})
		defer c.Close()
		rule := snib.Invariant{
			Name:    "exact-id",
			Claim:   "Every declared constant must be registered by identity.",
			Anchors: []snib.Anchor{snib.Package("kinds")},
			Check: func(r *snib.Run) {
				r.ExactCoverage("cov",
					snib.Side{Name: "declared", Items: r.StringConstants("kinds", "Kind", snib.ByIdentity)},
					snib.Side{Name: "registered", Items: r.ArrayKeys("kinds", "entries", "Kind", snib.ByIdentity)},
				)
			},
		}
		Expect(t, snib.Evaluate(c, rule), Passes, 0)

		// Violating control: omit Second from entries
		missSrc := `package kinds

type Kind string

const (
	First  Kind = "same"
	Second Kind = "same"
)

type Entry struct{ Kind Kind }

var entries = []Entry{
	{Kind: First},
}
`
		cMiss := Fixture(t, snib.Layout{}, "", map[string]string{"kinds/kinds.go": missSrc})
		defer cMiss.Close()
		res := snib.Evaluate(cMiss, rule)
		Expect(t, res, Violates, 1)
		ExpectSite(t, res.Violations, "kinds/kinds.go", 7, 2, snib.ID{Call: "cov", Finding: "only_in_declared", Key: "kinds.Second"})
	})
}

func TestEquivalentSetsGo(t *testing.T) {
	t.Parallel()

	// Control: order and repetition are ignored.
	passSrc := `package modes

type Mode string

const (
	Fast Mode = "fast"
	Slow Mode = "slow"
)

var listed = []string{"slow", "fast", "slow"}
`
	cPass := Fixture(t, snib.Layout{}, "", map[string]string{"modes/modes.go": passSrc})
	defer cPass.Close()
	Expect(t, snib.Evaluate(cPass, Rule(t, collections, "equivalent-sets")), Passes, 0)

	// Violating: "slow" only in left, "turbo" repeated on right (reported at first occurrence only).
	failSrc := `package modes

type Mode string

const (
	Fast Mode = "fast"
	Slow Mode = "slow"
)

var listed = []string{
	"fast",
	"turbo",
	"turbo",
}
`
	cFail := Fixture(t, snib.Layout{}, "", map[string]string{"modes/modes.go": failSrc})
	defer cFail.Close()
	res := snib.Evaluate(cFail, Rule(t, collections, "equivalent-sets"))
	Expect(t, res, Violates, 2)
	ExpectSites(t, res.Violations, []snib.Finding{
		{Call: "modes_eq", Name: "only_in_left", File: "modes/modes.go", Line: 7, Column: 2, Key: "slow"},
		{Call: "modes_eq", Name: "only_in_right", File: "modes/modes.go", Line: 12, Column: 2, Key: "turbo"},
	})
}

func TestSubsetGo(t *testing.T) {
	t.Parallel()

	passSrc := `package routes

type Kind string

const (
	Read  Kind = "read"
	Write Kind = "write"
)

type Route struct{ Kind Kind }

var table = []Route{
	{Kind: Read},
	{Kind: Read},
}
`
	cPass := Fixture(t, snib.Layout{}, "", map[string]string{"routes/routes.go": passSrc})
	defer cPass.Close()
	Expect(t, snib.Evaluate(cPass, Rule(t, collections, "subset")), Passes, 0)

	// Violating: disallowed key appears twice -> reported at EACH occurrence.
	failSrc := `package routes

type Kind string

const (
	Read Kind = "read"
)

type Route struct{ Kind Kind }

var table = []Route{
	{Kind: Read},
	{Kind: "admin"},
	{Kind: "admin"},
}
`
	cFail := Fixture(t, snib.Layout{}, "", map[string]string{"routes/routes.go": failSrc})
	defer cFail.Close()
	res := snib.Evaluate(cFail, Rule(t, collections, "subset"))
	Expect(t, res, Violates, 2)
	ExpectSites(t, res.Violations, []snib.Finding{
		{Call: "routes_sub", Name: "not_allowed", File: "routes/routes.go", Line: 13, Column: 9, Key: "admin"},
		{Call: "routes_sub", Name: "not_allowed", File: "routes/routes.go", Line: 14, Column: 9, Key: "admin"},
	})
}

func TestUniqueValueVsIdentityAndDerived(t *testing.T) {
	t.Parallel()

	// Two constants sharing a value pass Unique by identity and fail Unique by value.
	sharedSrc := `package kinds

type Kind string

const (
	Alpha Kind = "same"
	Beta  Kind = "same"
)
`
	cShared := Fixture(t, snib.Layout{}, "", map[string]string{"kinds/kinds.go": sharedSrc})
	defer cShared.Close()

	// Enrolled Value rule fails with duplicate and first occurrence in Evidence.
	resVal := snib.Evaluate(cShared, Rule(t, collections, "unique"))
	Expect(t, resVal, Violates, 1)
	ExpectSites(t, resVal.Violations, []snib.Finding{
		{
			Call: "kinds_uniq", Name: "duplicate",
			File: "kinds/kinds.go", Line: 7, Column: 2, Key: "same",
			Evidence: []snib.InputSite{{File: "kinds/kinds.go", Line: 6, Column: 2, Key: "same"}},
		},
	})

	// Control: distinct values pass Unique by value.
	distinctSrc := `package kinds

type Kind string

const (
	Alpha Kind = "alpha"
	Beta  Kind = "beta"
)
`
	cDistinct := Fixture(t, snib.Layout{}, "", map[string]string{"kinds/kinds.go": distinctSrc})
	defer cDistinct.Close()
	Expect(t, snib.Evaluate(cDistinct, Rule(t, collections, "unique")), Passes, 0)

	// Same shared-value fixture passes Unique by ByIdentity.
	idRule := snib.Invariant{
		Name:    "unique-id",
		Claim:   "Declared constants must have unique identities.",
		Anchors: []snib.Anchor{snib.Package("kinds")},
		Check: func(r *snib.Run) {
			r.Unique("kinds_uniq", snib.Side{Name: "declared", Items: r.StringConstants("kinds", "Kind", snib.ByIdentity)})
		},
	}
	Expect(t, snib.Evaluate(cShared, idRule), Passes, 0)

	// Unique on a derived side is an error.
	derivedRule := snib.Invariant{
		Name:    "unique-derived",
		Claim:   "Derived sides cannot be checked for uniqueness.",
		Anchors: []snib.Anchor{snib.Package("kinds")},
		Check: func(r *snib.Run) {
			item := snib.InputItem(snib.InputSite{File: "kinds/kinds.go", Line: 1, Column: 1, Key: "alpha"}).AsDerived()
			r.Unique("uniq", snib.Side{Name: "derived", Items: []snib.Item{item}})
		},
	}
	Expect(t, snib.Evaluate(cShared, derivedRule), Fails, 0)
}

func TestExemptionDirection(t *testing.T) {
	t.Parallel()

	c := Fixture(t, snib.Layout{}, "", map[string]string{"data": "ok\n"})
	defer c.Close()

	makeRule := func(declKeys, regKeys []string) snib.Invariant {
		var declItems, regItems []snib.Item
		for i, k := range declKeys {
			declItems = append(declItems, snib.InputItem(snib.InputSite{File: "data", Line: i + 1, Column: 1, Key: k}))
		}
		for i, k := range regKeys {
			regItems = append(regItems, snib.InputItem(snib.InputSite{File: "data", Line: i + 1, Column: 5, Key: k}))
		}
		return snib.Invariant{
			Name:    "direction",
			Claim:   "Direction-specific exemptions must not mask the opposite breach.",
			Anchors: []snib.Anchor{snib.File("data")},
			Exempt: []snib.Exemption{
				{Call: "cov", Finding: "only_in_declared", Key: "x", Reason: "pending registration"},
			},
			Check: func(r *snib.Run) {
				r.ExactCoverage("cov",
					snib.Side{Name: "declared", Items: declItems},
					snib.Side{Name: "registered", Items: regItems},
				)
			},
		}
	}

	// 1. Key "x" on declared side alone -> passes and exemption is consumed.
	res := snib.Evaluate(c, makeRule([]string{"a", "x"}, []string{"a"}))
	Expect(t, res, Passes, 0)
	wantID := snib.ID{Call: "cov", Finding: "only_in_declared", Key: "x"}
	if !slices.Equal(res.ConsumedExemptions, []snib.ID{wantID}) {
		t.Fatalf("ConsumedExemptions = %+v, want [%v]", res.ConsumedExemptions, wantID)
	}

	// 2. Key "x" on registered side alone -> fails with only_in_registered AND stale exemption.
	res = snib.Evaluate(c, makeRule([]string{"a"}, []string{"a", "x"}))
	if len(res.Violations) != 1 || res.Violations[0].Name != "only_in_registered" || res.Violations[0].Key != "x" {
		t.Fatalf("expected only_in_registered violation for x, got %+v", res.Violations)
	}
	if !slices.Equal(res.StaleExemptions, []snib.ID{wantID}) {
		t.Fatalf("StaleExemptions = %+v, want [%v]", res.StaleExemptions, wantID)
	}

	// 3. Key "x" on both sides -> stale exemption.
	res = snib.Evaluate(c, makeRule([]string{"a", "x"}, []string{"a", "x"}))
	Expect(t, res, StaleExemption, 0)
	if !slices.Equal(res.StaleExemptions, []snib.ID{wantID}) {
		t.Fatalf("StaleExemptions = %+v, want [%v]", res.StaleExemptions, wantID)
	}

	// 4. Key "x" on neither side -> stale exemption.
	res = snib.Evaluate(c, makeRule([]string{"a"}, []string{"a"}))
	Expect(t, res, StaleExemption, 0)
	if !slices.Equal(res.StaleExemptions, []snib.ID{wantID}) {
		t.Fatalf("StaleExemptions = %+v, want [%v]", res.StaleExemptions, wantID)
	}
}

func TestTwoCallsAndCallIDCollisions(t *testing.T) {
	t.Parallel()

	c := Fixture(t, snib.Layout{}, "", map[string]string{
		"a.go": "package a\nconst X = \"x\"\n",
	})
	defer c.Close()

	item := func(line int, k string) snib.Item {
		return snib.InputItem(snib.InputSite{File: "a.go", Line: line, Column: 1, Key: k})
	}

	t.Run("exemption for one call never covers another call with same key", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "two-calls",
			Claim:   "Exemptions are scoped to one call ID.",
			Anchors: []snib.Anchor{snib.GoPath("a.go")},
			Exempt:  []snib.Exemption{{Call: "first", Finding: "only_in_declared", Key: "k", Reason: "only first"}},
			Check: func(r *snib.Run) {
				r.ExactCoverage("first",
					snib.Side{Name: "d", Items: []snib.Item{item(1, "k"), item(2, "ok")}},
					snib.Side{Name: "r", Items: []snib.Item{item(2, "ok")}},
				)
				r.ExactCoverage("second",
					snib.Side{Name: "d", Items: []snib.Item{item(1, "k"), item(2, "ok")}},
					snib.Side{Name: "r", Items: []snib.Item{item(2, "ok")}},
				)
			},
		}
		res := snib.Evaluate(c, rule)
		Expect(t, res, Violates, 1)
		ExpectSite(t, res.Violations, "a.go", 1, 1, snib.ID{Call: "second", Finding: "only_in_declared", Key: "k"})
	})

	t.Run("two built-in calls with same ID is an error", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "dup-call-id",
			Claim:   "Call IDs must be unique per rule.",
			Anchors: []snib.Anchor{snib.GoPath("a.go")},
			Check: func(r *snib.Run) {
				r.Unique("same", snib.Side{Name: "a", Items: []snib.Item{item(1, "k")}})
				r.Unique("same", snib.Side{Name: "b", Items: []snib.Item{item(2, "m")}})
			},
		}
		Expect(t, snib.Evaluate(c, rule), Fails, 0)
	})

	t.Run("custom finding beside built-in with distinct IDs succeeds", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "custom-beside-builtin",
			Claim:   "Custom and built-in checks can coexist with distinct call IDs.",
			Anchors: []snib.Anchor{snib.GoPath("a.go")},
			Check: func(r *snib.Run) {
				r.Unique("uniq", snib.Side{Name: "a", Items: []snib.Item{item(1, "k"), item(2, "k")}})
				r.ReportInput(snib.InputSite{File: "a.go", Line: 2, Column: 3}, snib.ID{Call: "custom", Finding: "extra", Key: "e"}, "custom finding")
			},
		}
		res := snib.Evaluate(c, rule)
		Expect(t, res, Violates, 2)
		ExpectSites(t, res.Violations, []snib.Finding{
			{Call: "custom", Name: "extra", File: "a.go", Line: 2, Column: 3, Key: "e"},
			{
				Call: "uniq", Name: "duplicate", File: "a.go", Line: 2, Column: 1, Key: "k",
				Evidence: []snib.InputSite{{File: "a.go", Line: 1, Column: 1, Key: "k"}},
			},
		})
	})

	t.Run("custom and built-in call ID collision in both orders", func(t *testing.T) {
		t.Parallel()
		customOps := map[string]func(r *snib.Run){
			"Report": func(r *snib.Run) { r.Report(snib.ID{Call: "shared", Finding: "f"}, "msg") },
			"ReportAt": func(r *snib.Run) {
				r.ReportAt(r.GoFile("a.go").Syntax().Package, snib.ID{Call: "shared", Finding: "f", Key: "k"}, "msg")
			},
			"ReportInput": func(r *snib.Run) {
				r.ReportInput(snib.InputSite{File: "a.go", Line: 1, Column: 1}, snib.ID{Call: "shared", Finding: "f", Key: "k"}, "msg")
			},
			"Exempt": func(r *snib.Run) { _ = r.Exempt(snib.ID{Call: "shared", Finding: "f", Key: "k"}) },
		}
		for opName, op := range customOps {
			opName, op := opName, op
			t.Run("builtin-then-"+opName, func(t *testing.T) {
				t.Parallel()
				rule := snib.Invariant{
					Name:    "collide-1",
					Claim:   "Custom and built-in call IDs cannot collide.",
					Anchors: []snib.Anchor{snib.GoPath("a.go")},
					Check: func(r *snib.Run) {
						r.Unique("shared", snib.Side{Name: "a", Items: []snib.Item{item(1, "k")}})
						op(r)
					},
				}
				Expect(t, snib.Evaluate(c, rule), Fails, 0)
			})
			t.Run(opName+"-then-builtin", func(t *testing.T) {
				t.Parallel()
				rule := snib.Invariant{
					Name:    "collide-2",
					Claim:   "Custom and built-in call IDs cannot collide.",
					Anchors: []snib.Anchor{snib.GoPath("a.go")},
					Check: func(r *snib.Run) {
						op(r)
						r.Unique("shared", snib.Side{Name: "a", Items: []snib.Item{item(1, "k")}})
					},
				}
				Expect(t, snib.Evaluate(c, rule), Fails, 0)
			})
		}
	})

	t.Run("invalid snib.ID is an error", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []snib.ID{
			{Call: "", Finding: "ok", Key: "k"},
			{Call: "Bad", Finding: "ok", Key: "k"},
			{Call: "1bad", Finding: "ok", Key: "k"},
			{Call: "bad-id", Finding: "ok", Key: "k"},
			{Call: "ok", Finding: "", Key: "k"},
			{Call: "ok", Finding: "Bad", Key: "k"},
			{Call: "ok", Finding: "bad-name", Key: "k"},
		} {
			bad := bad
			rule := snib.Invariant{
				Name:    "invalid-id",
				Claim:   "Invalid IDs must be rejected.",
				Anchors: []snib.Anchor{snib.GoPath("a.go")},
				Check: func(r *snib.Run) {
					r.ReportInput(snib.InputSite{File: "a.go", Line: 1, Column: 1}, bad, "msg")
				},
			}
			Expect(t, snib.Evaluate(c, rule), Fails, 0)
		}
		// Invalid built-in callID:
		rule := snib.Invariant{
			Name:    "invalid-builtin-id",
			Claim:   "Invalid built-in call IDs must be rejected.",
			Anchors: []snib.Anchor{snib.GoPath("a.go")},
			Check: func(r *snib.Run) {
				r.Unique("BadCall", snib.Side{Name: "a", Items: []snib.Item{item(1, "k")}})
			},
		}
		Expect(t, snib.Evaluate(c, rule), Fails, 0)
	})
}

func TestBlankKeysWhitespaceSortAndMixedProjections(t *testing.T) {
	t.Parallel()

	src := `package kinds

type Kind string

const (
	Alpha Kind = "alpha"
)

var names = []string{"alpha"}
`
	c := Fixture(t, snib.Layout{}, "", map[string]string{"kinds/kinds.go": src})
	defer c.Close()

	t.Run("blank keys U+0085 vs U+FEFF and exact non-trimmed keys", func(t *testing.T) {
		t.Parallel()
		// Empty, ASCII whitespace, and U+0085 (Unicode White_Space) are blank -> SiteError.
		for _, blank := range []string{"", " ", "\t\n", "\u0085"} {
			blank := blank
			rule := snib.Invariant{
				Name:    "blank-key",
				Claim:   "Blank keys are never valid vocabulary members.",
				Anchors: []snib.Anchor{snib.Package("kinds")},
				Check: func(r *snib.Run) {
					r.Unique("uniq_call", snib.Side{Name: "m", Items: []snib.Item{
						snib.InputItem(snib.InputSite{File: "kinds/kinds.go", Line: 4, Column: 7, Key: blank}),
					}})
				},
			}
			res := snib.Evaluate(c, rule)
			Expect(t, res, Fails, 0)
			var se *snib.SiteError
			if !errors.As(res.Err, &se) {
				t.Fatalf("blank %q: expected *snib.SiteError, got %T (%v)", blank, res.Err, res.Err)
			}
			if se.Call != "uniq_call" || se.File != "kinds/kinds.go" || se.Line != 4 || se.Column != 7 {
				t.Fatalf("blank %q: SiteError = %+v, want uniq_call at kinds/kinds.go:4:7", blank, se)
			}
		}

		// U+FEFF (BOM) is NOT Unicode White_Space -> accepted as non-blank key.
		bomRule := snib.Invariant{
			Name:    "bom-key",
			Claim:   "U+FEFF is not Unicode White_Space.",
			Anchors: []snib.Anchor{snib.Package("kinds")},
			Check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "m", Items: []snib.Item{
					snib.InputItem(snib.InputSite{File: "kinds/kinds.go", Line: 1, Column: 1, Key: "\ufeff"}),
				}})
			},
		}
		Expect(t, snib.Evaluate(c, bomRule), Passes, 0)

		// Leading/trailing whitespace is preserved verbatim without trimming.
		exactRule := snib.Invariant{
			Name:    "exact-whitespace-key",
			Claim:   "Keys compare verbatim without trimming.",
			Anchors: []snib.Anchor{snib.Package("kinds")},
			Check: func(r *snib.Run) {
				r.ExactCoverage("cov",
					snib.Side{Name: "a", Items: []snib.Item{snib.InputItem(snib.InputSite{File: "kinds/kinds.go", Line: 1, Column: 1, Key: " alpha "})}},
					snib.Side{Name: "b", Items: []snib.Item{snib.InputItem(snib.InputSite{File: "kinds/kinds.go", Line: 2, Column: 1, Key: "alpha"})}},
				)
			},
		}
		res := snib.Evaluate(c, exactRule)
		Expect(t, res, Violates, 2)
		ExpectSites(t, res.Violations, []snib.Finding{
			{Call: "cov", Name: "only_in_declared", File: "kinds/kinds.go", Line: 1, Column: 1, Key: " alpha "},
			{Call: "cov", Name: "only_in_registered", File: "kinds/kinds.go", Line: 2, Column: 1, Key: "alpha"},
		})
	})

	t.Run("mixed projections is an error", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "mixed-proj",
			Claim:   "Value and ByIdentity projections cannot be mixed.",
			Anchors: []snib.Anchor{snib.Package("kinds")},
			Check: func(r *snib.Run) {
				r.ExactCoverage("cov",
					snib.Side{Name: "declared", Items: r.StringConstants("kinds", "Kind", snib.ByIdentity)},
					snib.Side{Name: "names", Items: r.Strings("kinds", "names")},
				)
			},
		}
		Expect(t, snib.Evaluate(c, rule), Fails, 0)
	})

	t.Run("byte-wise UTF-8 finding sort order", func(t *testing.T) {
		t.Parallel()
		// All three findings share the same call, file, line, column, and name
		// so Key breaks the tie:
		//   "\uE000"     -> UTF-8: EE 80 80
		//   "\uFF00"     -> UTF-8: EF BC 80
		//   "\U0001F600" -> UTF-8: F0 9F 98 80
		// Under UTF-16 code units, U+1F600 (0xD83D 0xDE00) would sort first.
		// Under UTF-8 bytes, U+E000 < U+FF00 < U+1F600.
		rule := snib.Invariant{
			Name:    "utf8-sort",
			Claim:   "Findings sort by UTF-8 byte order.",
			Anchors: []snib.Anchor{snib.Package("kinds")},
			Check: func(r *snib.Run) {
				site := snib.InputSite{File: "kinds/kinds.go", Line: 1, Column: 1}
				r.ReportInput(site, snib.ID{Call: "c", Finding: "f", Key: "\U0001F600"}, "emoji")
				r.ReportInput(site, snib.ID{Call: "c", Finding: "f", Key: "\uFF00"}, "ff00")
				r.ReportInput(site, snib.ID{Call: "c", Finding: "f", Key: "\uE000"}, "e000")
			},
		}
		res := snib.Evaluate(c, rule)
		Expect(t, res, Violates, 3)
		ExpectSites(t, res.Violations, []snib.Finding{
			{Call: "c", Name: "f", File: "kinds/kinds.go", Line: 1, Column: 1, Key: "\uE000"},
			{Call: "c", Name: "f", File: "kinds/kinds.go", Line: 1, Column: 1, Key: "\uFF00"},
			{Call: "c", Name: "f", File: "kinds/kinds.go", Line: 1, Column: 1, Key: "\U0001F600"},
		})
	})
}

func TestGoEvidenceUnresolvedForms(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		src   string
		check func(r *snib.Run)
		line  int
		col   int
	}{
		{
			name: "computed value in ArrayKeys",
			src: `package p
type Entry struct{ Key string }
func compute() string { return "a" }
var table = []Entry{{Key: compute()}}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "table", "Key", snib.Value)})
			},
			line: 4, col: 27,
		},
		{
			name: "computed value in MapKeys",
			src: `package p
var dyn = "a"
var table = map[string]int{dyn: 1}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.MapKeys("p", "table", snib.Value)})
			},
			line: 3, col: 28,
		},
		{
			name: "computed value in Strings",
			src: `package p
var dyn = "a"
var list = []string{dyn}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.Strings("p", "list")})
			},
			line: 3, col: 21,
		},
		{
			name: "literal in ByIdentity mode",
			src: `package p
var table = map[string]int{"a": 1}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.MapKeys("p", "table", snib.ByIdentity)})
			},
			line: 2, col: 28,
		},
		{
			name: "unkeyed struct literal",
			src: `package p
type Entry struct{ Key string }
var table = []Entry{{"a"}}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "table", "Key", snib.Value)})
			},
			line: 3, col: 22,
		},
		{
			name: "append initializer",
			src: `package p
type Entry struct{ Key string }
var table = append([]Entry{}, Entry{Key: "a"})
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "table", "Key", snib.Value)})
			},
			line: 3, col: 13,
		},
		{
			name: "append in init",
			src: `package p
type Entry struct{ Key string }
var table = []Entry{{Key: "a"}}
func init() { table = append(table, Entry{Key: "b"}) }
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "table", "Key", snib.Value)})
			},
			line: 4, col: 15,
		},
		{
			name: "map mutated in init",
			src: `package p
var table = map[string]int{"a": 1}
func init() { table["b"] = 2 }
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.MapKeys("p", "table", snib.Value)})
			},
			line: 3, col: 15,
		},
		{
			name: "field set twice",
			src: `package p
type Entry struct{ Key string }
var table = []Entry{{Key: "a", Key: "b"}}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "table", "Key", snib.Value)})
			},
			line: 3, col: 32,
		},
		{
			name: "field not set",
			src: `package p
type Entry struct{ Key, Other string }
var table = []Entry{{Other: "x"}}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "table", "Key", snib.Value)})
			},
			line: 3, col: 21,
		},
		{
			name: "incomplete fixed array in Strings",
			src: `package p
var list = [2]string{"ok"}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.Strings("p", "list")})
			},
			line: 2, col: 12,
		},
		{
			name: "sparse slice literal in ArrayKeys",
			src: `package p
type Row struct{ ID string }
var rows = []Row{1: {ID: "ok"}}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "rows", "ID", snib.Value)})
			},
			line: 3, col: 12,
		},
		{
			name: "direct range key assignment mutates var",
			src: `package p
var names = []string{"a"}
var byName = map[string]int{"b": 1}
func init() {
	for names[0] = range byName {
	}
}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.Strings("p", "names")})
			},
			line: 5, col: 6,
		},
		{
			name: "direct range value assignment mutates var",
			src: `package p
var names = []string{"a"}
var src = []string{"b"}
func init() {
	for _, names[0] = range src {
	}
}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.Strings("p", "names")})
			},
			line: 5, col: 9,
		},
		{
			name: "discarded reslice append mutates Strings",
			src: `package p
var names = []string{"a"}
func init() {
	_ = append(names[:0], "b")
}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.Strings("p", "names")})
			},
			line: 4, col: 6,
		},
		{
			name: "rebound reslice append mutates Strings",
			src: `package p
var names = []string{"a"}
func init() {
	other := append(names[:0], "b")
	_ = other
}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.Strings("p", "names")})
			},
			line: 4, col: 11,
		},
		{
			name: "discarded reslice append mutates ArrayKeys",
			src: `package p
type Entry struct{ Key string }
var table = []Entry{{Key: "a"}}
func init() {
	_ = append(table[:0], Entry{Key: "b"})
}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "table", "Key", snib.Value)})
			},
			line: 5, col: 6,
		},
		{
			name: "rebound reslice append mutates ArrayKeys",
			src: `package p
type Entry struct{ Key string }
var table = []Entry{{Key: "a"}}
func init() {
	other := append((table[:0]), Entry{Key: "b"})
	_ = other
}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "table", "Key", snib.Value)})
			},
			line: 5, col: 11,
		},
		{
			name: "direct dereference assignment mutates ArrayKeys",
			src: `package p
type Row struct{ ID string }
var tabs = []*Row{{ID: "a"}}
func init() {
	*tabs[0] = Row{ID: "b"}
}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "tabs", "ID", snib.Value)})
			},
			line: 5, col: 2,
		},
		{
			name: "parenthesized dereference field assignment mutates ArrayKeys",
			src: `package p
type Row struct{ ID string }
var tabs = []*Row{{ID: "a"}}
func init() {
	(*tabs[0]).ID = "b"
}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "tabs", "ID", snib.Value)})
			},
			line: 5, col: 2,
		},
		{
			name: "pointer element field assignment mutates ArrayKeys",
			src: `package p
type Row struct{ ID string }
var tabs = []*Row{{ID: "a"}}
func init() {
	tabs[0].ID = "b"
}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "tabs", "ID", snib.Value)})
			},
			line: 5, col: 2,
		},
		{
			name: "direct dereference range assignment mutates ArrayKeys",
			src: `package p
type Row struct{ ID string }
var tabs = []*Row{{ID: "a"}}
var src = []Row{{ID: "b"}}
func init() {
	for _, *tabs[0] = range src {
	}
}
`,
			check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "t", Items: r.ArrayKeys("p", "tabs", "ID", snib.Value)})
			},
			line: 6, col: 9,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := Fixture(t, snib.Layout{}, "", map[string]string{"p/p.go": tc.src})
			defer c.Close()
			rule := snib.Invariant{
				Name:    "unresolved-go",
				Claim:   "Incomplete Go evidence must fail as unresolved.",
				Anchors: []snib.Anchor{snib.Package("p")},
				Check:   tc.check,
			}
			res := snib.Evaluate(c, rule)
			Expect(t, res, Unresolved, 1)
			ExpectSite(t, res.Unresolved, "p/p.go", tc.line, tc.col, snib.ID{})
		})
	}

	t.Run("dense keyed constant indices accepted in Strings and ArrayKeys", func(t *testing.T) {
		t.Parallel()
		src := `package p
type Row struct{ ID string }
const idx1 = 1
var list = [2]string{idx1: "b", 0: "a"}
var rows = []Row{0: {ID: "a"}, 1: {ID: "b"}}
`
		c := Fixture(t, snib.Layout{}, "", map[string]string{"p/p.go": src})
		defer c.Close()
		var gotStrings, gotRows []string
		rule := snib.Invariant{
			Name:    "dense-keyed",
			Claim:   "Dense keyed constant indices resolve in index order.",
			Anchors: []snib.Anchor{snib.Package("p")},
			Check: func(r *snib.Run) {
				for _, item := range r.Strings("p", "list") {
					gotStrings = append(gotStrings, item.Key())
				}
				for _, item := range r.ArrayKeys("p", "rows", "ID", snib.Value) {
					gotRows = append(gotRows, item.Key())
				}
			},
		}
		Expect(t, snib.Evaluate(c, rule), Passes, 0)
		if !slices.Equal(gotStrings, []string{"a", "b"}) {
			t.Fatalf("Strings = %v, want [a b]", gotStrings)
		}
		if !slices.Equal(gotRows, []string{"a", "b"}) {
			t.Fatalf("ArrayKeys = %v, want [a b]", gotRows)
		}
	})

	t.Run("constant concatenation accepted in Value mode", func(t *testing.T) {
		t.Parallel()
		src := `package p
const prefix = "pre:"
var list = []string{prefix + "a", "b"}
`
		c := Fixture(t, snib.Layout{}, "", map[string]string{"p/p.go": src})
		defer c.Close()
		var got []string
		rule := snib.Invariant{
			Name:    "concat-val",
			Claim:   "Constant concatenation resolves in Value mode.",
			Anchors: []snib.Anchor{snib.Package("p")},
			Check: func(r *snib.Run) {
				for _, item := range r.Strings("p", "list") {
					got = append(got, item.Key())
				}
			},
		}
		Expect(t, snib.Evaluate(c, rule), Passes, 0)
		if !slices.Equal(got, []string{"pre:a", "b"}) {
			t.Fatalf("Strings = %v, want [pre:a b]", got)
		}
	})

	t.Run("capacity-limited append and shadowed append controls pass for Strings and ArrayKeys", func(t *testing.T) {
		t.Parallel()
		src := `package p

type Entry struct{ Key string }

var names = []string{"a"}
var table = []Entry{{Key: "a"}}

func init() {
	_ = append(names[:0:0], "b")
	i, j := 0, 0
	_ = append(names[i:j:j], "b")
	_ = append(table[:0:0], Entry{Key: "b"})
	_ = append(table[i:j:j], Entry{Key: "b"})
}

func shadowed() {
	append := func(s []string, x ...string) []string { return s }
	_ = append(names[:0], "b")
}

func shadowedTable() {
	append := func(s []Entry, x ...Entry) []Entry { return s }
	_ = append(table[:0], Entry{Key: "b"})
}
`
		c := Fixture(t, snib.Layout{}, "", map[string]string{"p/p.go": src})
		defer c.Close()
		var gotStrings, gotRows []string
		rule := snib.Invariant{
			Name:    "append-controls",
			Claim:   "Capacity-limited and shadowed append do not mutate evidence.",
			Anchors: []snib.Anchor{snib.Package("p")},
			Check: func(r *snib.Run) {
				for _, item := range r.Strings("p", "names") {
					gotStrings = append(gotStrings, item.Key())
				}
				for _, item := range r.ArrayKeys("p", "table", "Key", snib.Value) {
					gotRows = append(gotRows, item.Key())
				}
			},
		}
		Expect(t, snib.Evaluate(c, rule), Passes, 0)
		if !slices.Equal(gotStrings, []string{"a"}) {
			t.Fatalf("Strings = %v, want [a]", gotStrings)
		}
		if !slices.Equal(gotRows, []string{"a"}) {
			t.Fatalf("ArrayKeys = %v, want [a]", gotRows)
		}
	})

	t.Run("explicit pointer elements pass ArrayKeys when only read", func(t *testing.T) {
		t.Parallel()
		src := `package p

type Row struct{ ID string }

var tabs = []*Row{
	{ID: "a"},
	&Row{ID: "b"},
}

func readOnly() string {
	copyRow := *tabs[0]
	return copyRow.ID + (*tabs[0]).ID + tabs[1].ID
}
`
		c := Fixture(t, snib.Layout{}, "", map[string]string{"p/p.go": src})
		defer c.Close()
		var got []string
		rule := snib.Invariant{
			Name:    "ptr-elements-control",
			Claim:   "Read-only dereferences of pointer elements do not mark ArrayKeys unresolved.",
			Anchors: []snib.Anchor{snib.Package("p")},
			Check: func(r *snib.Run) {
				for _, item := range r.ArrayKeys("p", "tabs", "ID", snib.Value) {
					got = append(got, item.Key())
				}
			},
		}
		Expect(t, snib.Evaluate(c, rule), Passes, 0)
		if !slices.Equal(got, []string{"a", "b"}) {
			t.Fatalf("ArrayKeys = %v, want [a b]", got)
		}
	})

	t.Run("invalid cgo constant types fail StringConstants as unresolved", func(t *testing.T) {
		t.Parallel()
		cgoCases := []struct {
			name string
			src  string
			line int
			col  int
		}{
			{
				name: "conversion of C selector",
				src: `package p

/*
#include <stdlib.h>
*/
import "C"

type Kind string

const (
	Alpha Kind = "alpha"
	Bad        = Kind(C.NAME)
)

var handlers = map[Kind]int{
	Alpha: 1,
}
`,
				line: 12, col: 2,
			},
			{
				name: "untyped C selector constant",
				src: `package p

/*
#include <stdlib.h>
*/
import "C"

type Kind string

const (
	Alpha Kind = "alpha"
	Bad        = C.NAME
)

var handlers = map[Kind]int{
	Alpha: 1,
}
`,
				line: 12, col: 2,
			},
			{
				name: "typed C selector constant",
				src: `package p

/*
#include <stdlib.h>
*/
import "C"

type Kind string

const (
	Alpha Kind = "alpha"
	Bad   Kind = C.NAME
)

var handlers = map[Kind]int{
	Alpha: 1,
}
`,
				line: 12, col: 2,
			},
		}

		for _, tc := range cgoCases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				c := Fixture(t, snib.Layout{}, "", map[string]string{"p/p.go": tc.src})
				defer c.Close()
				rule := snib.Invariant{
					Name:    "cgo-invalid-const",
					Claim:   "Invalid cgo constant types must not silently disappear from StringConstants.",
					Anchors: []snib.Anchor{snib.Package("p")},
					Check: func(r *snib.Run) {
						r.ExactCoverage("cov",
							snib.Side{Name: "declared", Items: r.StringConstants("p", "Kind", snib.Value)},
							snib.Side{Name: "registered", Items: r.MapKeys("p", "handlers", snib.Value)},
						)
					},
				}
				res := snib.Evaluate(c, rule)
				Expect(t, res, Unresolved, 1)
				ExpectSite(t, res.Unresolved, "p/p.go", tc.line, tc.col, snib.ID{})
			})
		}

		// Control: cgo package with valid constants resolves cleanly.
		controlSrc := `package p

/*
#include <stdlib.h>
*/
import "C"

type Kind string

const (
	Alpha Kind = "alpha"
	Other      = 42
)

var handlers = map[Kind]int{
	Alpha: 1,
}

func useCgo() {
	_ = C.malloc(1)
}
`
		cControl := Fixture(t, snib.Layout{}, "", map[string]string{"p/p.go": controlSrc})
		defer cControl.Close()
		controlRule := snib.Invariant{
			Name:    "cgo-valid-const",
			Claim:   "Valid constants in a cgo package resolve cleanly.",
			Anchors: []snib.Anchor{snib.Package("p")},
			Check: func(r *snib.Run) {
				r.ExactCoverage("cov",
					snib.Side{Name: "declared", Items: r.StringConstants("p", "Kind", snib.Value)},
					snib.Side{Name: "registered", Items: r.MapKeys("p", "handlers", snib.Value)},
				)
			},
		}
		Expect(t, snib.Evaluate(cControl, controlRule), Passes, 0)
	})

	t.Run("ByIdentity rejects external constants while accepting local module constants and Value mode", func(t *testing.T) {
		t.Parallel()
		const mod = "module example.org/m\n\ngo 1.23.0\n"
		localRuntime := `package runtime

type OS string

const GOOS OS = "local"
`
		stdlibUse := `package use

import "runtime"

var m = map[string]int{
	runtime.GOOS: 1,
}
`
		localUse := `package use

import "example.org/m/runtime"

var m = map[runtime.OS]int{
	runtime.GOOS: 1,
}
`
		valueUse := `package use

import "runtime"

var m = map[string]int{
	runtime.GOOS: 1,
}

var list = []string{runtime.GOOS}
`
		idRule := snib.Invariant{
			Name:    "by-identity-module-boundary",
			Claim:   "ByIdentity must not conflate external constants with local module packages.",
			Anchors: []snib.Anchor{snib.Package("runtime"), snib.Package("use")},
			Check: func(r *snib.Run) {
				r.EquivalentSets("eq",
					snib.Side{Name: "declared", Items: r.StringConstants("runtime", "OS", snib.ByIdentity)},
					snib.Side{Name: "registered", Items: r.MapKeys("use", "m", snib.ByIdentity)},
				)
			},
		}

		// Stdlib runtime.GOOS must be unresolved under ByIdentity, not conflated with example.org/m/runtime.GOOS.
		cExt := Fixture(t, snib.Layout{}, mod, map[string]string{
			"runtime/runtime.go": localRuntime,
			"use/use.go":         stdlibUse,
		})
		defer cExt.Close()
		resExt := snib.Evaluate(cExt, idRule)
		Expect(t, resExt, Unresolved, 1)
		ExpectSite(t, resExt.Unresolved, "use/use.go", 6, 2, snib.ID{})

		// Local example.org/m/runtime.GOOS passes under ByIdentity.
		cLocal := Fixture(t, snib.Layout{}, mod, map[string]string{
			"runtime/runtime.go": localRuntime,
			"use/use.go":         localUse,
		})
		defer cLocal.Close()
		Expect(t, snib.Evaluate(cLocal, idRule), Passes, 0)

		// Value projection still resolves external constants.
		cVal := Fixture(t, snib.Layout{}, mod, map[string]string{
			"use/use.go": valueUse,
		})
		defer cVal.Close()
		valRule := snib.Invariant{
			Name:    "value-external-const",
			Claim:   "Value projection resolves external string constants.",
			Anchors: []snib.Anchor{snib.Package("use")},
			Check: func(r *snib.Run) {
				r.EquivalentSets("eq",
					snib.Side{Name: "map", Items: r.MapKeys("use", "m", snib.Value)},
					snib.Side{Name: "list", Items: r.Strings("use", "list")},
				)
			},
		}
		Expect(t, snib.Evaluate(cVal, valRule), Passes, 0)
	})

	t.Run("ByIdentity rejects external nested module with same prefix while Value accepts it", func(t *testing.T) {
		t.Parallel()
		const nestedMod = `module example.org/m

go 1.23.0

require example.org/m/other v1.0.0

replace example.org/m/other => ./other
`
		const otherMod = "module example.org/m/other\n\ngo 1.23.0\n"
		const otherSrc = `package other

const Key = "nested"
`
		const useSrc = `package use

import "example.org/m/other"

var m = map[string]int{
	other.Key: 1,
}

var list = []string{other.Key}
`
		c := Fixture(t, snib.Layout{}, nestedMod, map[string]string{
			"other/go.mod":   otherMod,
			"other/other.go": otherSrc,
			"use/use.go":     useSrc,
		})
		defer c.Close()

		idRule := snib.Invariant{
			Name:    "by-identity-nested-module",
			Claim:   "ByIdentity must reject constants from an external nested module.",
			Anchors: []snib.Anchor{snib.Package("use")},
			Check: func(r *snib.Run) {
				r.Unique("u", snib.Side{Name: "registered", Items: r.MapKeys("use", "m", snib.ByIdentity)})
			},
		}
		resID := snib.Evaluate(c, idRule)
		Expect(t, resID, Unresolved, 1)
		ExpectSite(t, resID.Unresolved, "use/use.go", 6, 2, snib.ID{})

		valRule := snib.Invariant{
			Name:    "value-nested-module",
			Claim:   "Value projection resolves constants from an external nested module.",
			Anchors: []snib.Anchor{snib.Package("use")},
			Check: func(r *snib.Run) {
				r.EquivalentSets("eq",
					snib.Side{Name: "map", Items: r.MapKeys("use", "m", snib.Value)},
					snib.Side{Name: "list", Items: r.Strings("use", "list")},
				)
			},
		}
		Expect(t, snib.Evaluate(c, valRule), Passes, 0)
	})
}

func TestGoFileSiteIncludesReceiver(t *testing.T) {
	t.Parallel()

	src := `package p

import "os"

var _ = func() int { os.Exit(0); return 0 }()

type A struct{}
type B struct{}
type G[T any] struct{}

func Run()         { os.Exit(1) }
func (A) Run()     { os.Exit(2) }
func (*A) RunPtr() { os.Exit(3) }
func (B) Run()     { os.Exit(4) }
func (*G[T]) Run() { os.Exit(5) }
`
	c := Fixture(t, snib.Layout{}, "", map[string]string{"p/p.go": src})
	defer c.Close()

	rule := snib.Invariant{
		Name:    "method-sites",
		Claim:   "Two methods named alike in one file must produce distinct site keys.",
		Anchors: []snib.Anchor{snib.GoPath("p/p.go")},
		Check: func(r *snib.Run) {
			f := r.GoFile("p/p.go")
			r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
				r.ReportAt(ref.Pos, snib.ID{Call: "no_exit", Finding: "exit", Key: f.Site(ref.Pos)}, "exit")
			}, snib.Identity{Pkg: "os", Name: "Exit"})
		},
	}
	res := snib.Evaluate(c, rule)
	Expect(t, res, Violates, 6)
	ExpectSites(t, res.Violations, []snib.Finding{
		{Call: "no_exit", Name: "exit", File: "p/p.go", Line: 5, Column: 25, Key: "p/p.go:<package>"},
		{Call: "no_exit", Name: "exit", File: "p/p.go", Line: 11, Column: 25, Key: "p/p.go:Run"},
		{Call: "no_exit", Name: "exit", File: "p/p.go", Line: 12, Column: 25, Key: "p/p.go:A.Run"},
		{Call: "no_exit", Name: "exit", File: "p/p.go", Line: 13, Column: 25, Key: "p/p.go:(*A).RunPtr"},
		{Call: "no_exit", Name: "exit", File: "p/p.go", Line: 14, Column: 25, Key: "p/p.go:B.Run"},
		{Call: "no_exit", Name: "exit", File: "p/p.go", Line: 15, Column: 25, Key: "p/p.go:(*G).Run"},
	})
}

func TestReportMissingAnchorAndRecordUnresolved(t *testing.T) {
	t.Parallel()

	c := Fixture(t, snib.Layout{}, "", map[string]string{
		"data.yaml": "items: []\n",
	})
	defer c.Close()

	t.Run("ReportMissingAnchor populates MissingAnchors with site and suppresses empty-side error", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "missing-anchor-site",
			Claim:   "Located missing anchors report their exact site.",
			Anchors: []snib.Anchor{snib.File("data.yaml")},
			Check: func(r *snib.Run) {
				r.ReportMissingAnchor(snib.InputSite{File: "data.yaml", Line: 1, Column: 1}, "missing key %q", "kinds")
				r.Unique("u", snib.Side{Name: "items", Items: nil})
			},
		}
		res := snib.Evaluate(c, rule)
		Expect(t, res, MissesAnchor, 0)
		ExpectSites(t, res.MissingAnchors, []snib.Finding{
			{File: "data.yaml", Line: 1, Column: 1},
		})
	})

	t.Run("RecordUnresolved populates Unresolved with site and suppresses empty-side error", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "unresolved-site",
			Claim:   "Located unresolved evidence reports its exact site.",
			Anchors: []snib.Anchor{snib.File("data.yaml")},
			Check: func(r *snib.Run) {
				r.RecordUnresolved(snib.InputSite{File: "data.yaml", Line: 1, Column: 8}, "non-string scalar")
				r.Unique("u", snib.Side{Name: "items", Items: nil})
			},
		}
		res := snib.Evaluate(c, rule)
		Expect(t, res, Unresolved, 1)
		ExpectSite(t, res.Unresolved, "data.yaml", 1, 8, snib.ID{})
	})
}

func TestFamilyRuleRenameRejectedAndBarePreserved(t *testing.T) {
	t.Parallel()

	src := `package kinds

type Kind string

const (
	Alpha Kind = "alpha"
)

var handlers = map[Kind]int{
	Alpha: 1,
}
`
	c := Fixture(t, snib.Layout{}, "", map[string]string{"kinds/kinds.go": src})
	defer c.Close()

	selected := Rule(t, collections, "exact-coverage")

	// Control: Bare preserves family/boundName and evaluates cleanly.
	bare := Bare(selected)
	Expect(t, snib.Evaluate(c, bare), Passes, 0)

	// Renaming a Family.Rule-selected invariant before Evaluate must fail with Err != nil.
	renamed := selected
	renamed.Name = "unique"
	res := snib.Evaluate(c, renamed)
	Expect(t, res, Fails, 0)
	if res.Err == nil {
		t.Fatalf("expected non-nil Err for renamed family rule")
	}
}
