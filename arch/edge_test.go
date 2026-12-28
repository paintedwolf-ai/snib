package arch_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/arch"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func TestNestedFuncLitBoundaries(t *testing.T) {
	t.Run("RequireCalls ignores calls inside nested FuncLit", func(t *testing.T) {
		files := map[string]string{
			"internal/shared/shared.go": "package shared\n\nfunc Capture() {}\n",
			"internal/gate/gate.go": `package gate

import "` + testMod + `/internal/shared"

func GateClosureOnly() {
	fn := func() {
		shared.Capture()
	}
	_ = fn
}

func GateDirect() {
	shared.Capture()
}
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "req-closure",
			Claim:   "Gates must call shared.Capture directly, not only inside a closure.",
			Anchors: []snib.Anchor{snib.Func("internal/gate", "GateClosureOnly")},
			Check: func(r *snib.Run) {
				arch.RequireCalls(r, "cap",
					[]snib.Identity{
						{Pkg: testMod + "/internal/gate", Name: "GateClosureOnly"},
						{Pkg: testMod + "/internal/gate", Name: "GateDirect"},
					},
					snib.Identity{Pkg: testMod + "/internal/shared", Name: "Capture"},
				)
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/gate/gate.go", 5, 1, snib.ID{
			Call:    "cap",
			Finding: "no_call",
			Key:     "internal/gate/gate.go:GateClosureOnly",
		})
	})

	t.Run("Precedes ignores calls inside nested FuncLit", func(t *testing.T) {
		files := map[string]string{
			"internal/admit/admit.go": `package admit

func Validate() {}
func Record()   {}

func ClosureOnly() {
	_ = func() {
		Validate()
	}
	Record()
}

func DirectOuter() {
	Validate()
	Record()
}
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "prec-closure",
			Claim:   "Validate must be called directly before Record, not only inside a closure.",
			Anchors: []snib.Anchor{snib.Func("internal/admit", "ClosureOnly")},
			Check: func(r *snib.Run) {
				arch.Precedes(r, "ord",
					[]snib.Identity{
						{Pkg: testMod + "/internal/admit", Name: "ClosureOnly"},
						{Pkg: testMod + "/internal/admit", Name: "DirectOuter"},
					},
					snib.Identity{Pkg: testMod + "/internal/admit", Name: "Validate"},
					snib.Identity{Pkg: testMod + "/internal/admit", Name: "Record"},
				)
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/admit/admit.go", 6, 1, snib.ID{
			Call:    "ord",
			Finding: "no_first",
			Key:     "internal/admit/admit.go:ClosureOnly",
		})
	})
}

func TestConstructionBoundaryLocalTypeShadow(t *testing.T) {
	t.Run("same-package local type shadowing package type is ignored outside owner", func(t *testing.T) {
		files := map[string]string{
			"internal/reg/reg.go": `package reg

type Registry struct{ ID int }

func NewRegistry() *Registry {
	return &Registry{ID: 1}
}

func ShadowLocal() {
	type Registry struct{ Local int }
	_ = Registry{Local: 1}
	_ = &Registry{}
	_ = new(Registry)
	var x Registry
	_ = x
}
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "local-shadow-ok",
			Claim:   "Local type shadowing Registry is not a construction of package Registry.",
			Anchors: []snib.Anchor{snib.Func("internal/reg", "NewRegistry")},
			Check: func(r *snib.Run) {
				arch.ConstructionBoundary(r, "ctor",
					arch.Packages("internal/reg"),
					snib.Identity{Pkg: testMod + "/internal/reg", Name: "Registry"},
					arch.Func(snib.Identity{Pkg: testMod + "/internal/reg", Name: "NewRegistry"}, "Owner."),
				)
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})

	t.Run("local type inside owner does not satisfy owner liveness", func(t *testing.T) {
		files := map[string]string{
			"internal/reg/reg.go": `package reg

type Registry struct{ ID int }

func NewRegistry() {
	type Registry struct{ Local int }
	_ = Registry{Local: 1}
}
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "local-shadow-stale-owner",
			Claim:   "Owner constructing only a local shadow type is stale.",
			Anchors: []snib.Anchor{snib.Func("internal/reg", "NewRegistry")},
			Check: func(r *snib.Run) {
				arch.ConstructionBoundary(r, "ctor",
					arch.Packages("internal/reg"),
					snib.Identity{Pkg: testMod + "/internal/reg", Name: "Registry"},
					arch.Func(snib.Identity{Pkg: testMod + "/internal/reg", Name: "NewRegistry"}, "Owner."),
				)
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.StaleExemption, 0)
	})
}

func TestExternalDoesNotMatchMainModule(t *testing.T) {
	files := map[string]string{
		"internal/dep/dep.go": "package dep\n\nfunc F() {}\n",
		"internal/app/app.go": "package app\n\nimport \"" + testMod + "/internal/dep\"\n\nfunc Run() { dep.F() }\n",
	}
	c := snibtest.Fixture(t, archLayout, modHeader(""), files)
	defer c.Close()

	forbidRule := snib.Invariant{
		Name:    "ext-no-main",
		Claim:   "arch.External does not match main-module imports.",
		Anchors: []snib.Anchor{snib.Package("internal/app")},
		Check: func(r *snib.Run) {
			arch.ForbidImports(r, "ext",
				arch.Packages("internal/app"),
				arch.External(testMod+"/..."))
		},
	}
	snibtest.Expect(t, snib.Evaluate(c, forbidRule), snibtest.Passes, 0)

	reqRule := snib.Invariant{
		Name:    "ext-req-no-main",
		Claim:   "RequireImports with arch.External rejects main-module-only targets.",
		Anchors: []snib.Anchor{snib.Package("internal/app")},
		Check: func(r *snib.Run) {
			arch.RequireImports(r, "req",
				arch.Packages("internal/app"),
				arch.External(testMod+"/internal/dep"))
		},
	}
	snibtest.Expect(t, snib.Evaluate(c, reqRule), snibtest.Fails, 0)
}

func TestIncompleteCgoEvidenceFailsClosed(t *testing.T) {
	files := map[string]string{
		"internal/reg/reg.go": "package reg\n\ntype Registry struct{}\n\nfunc New() *Registry { return &Registry{} }\n",
		"internal/cgopkg/c.go": `package cgopkg

/*
#include <stdlib.h>
*/
import "C"

import "` + testMod + `/internal/reg"

func Broken() {
	_ = C.int(0)
	_ = missingSymbol()
	var bad unresolvedType
	_ = bad
	_ = reg.New()
}
`,
	}
	layout := snib.Layout{
		GoRoots:     []string{"."},
		SourceRoots: []string{"."},
		Contexts:    []snib.BuildContext{{Cgo: true}},
	}
	c := snibtest.Fixture(t, layout, modHeader(""), files)
	defer c.Close()

	t.Run("ForbidReferences reports unresolved instead of passing", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "cgo-forbid-ref",
			Claim:   "Unresolved cgo references cannot silently pass a ban.",
			Anchors: []snib.Anchor{snib.Package("internal/cgopkg")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref",
					arch.Packages("internal/cgopkg"),
					snib.Identity{Pkg: "os", Name: "Remove"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Unresolved, 0)
	})

	t.Run("ExclusiveOwner reports unresolved instead of passing", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "cgo-owner",
			Claim:   "Unresolved cgo references cannot silently pass ExclusiveOwner.",
			Anchors: []snib.Anchor{snib.Package("internal/cgopkg")},
			Check: func(r *snib.Run) {
				arch.ExclusiveOwner(r, "own",
					arch.Packages("internal/cgopkg"),
					[]snib.Identity{{Pkg: testMod + "/internal/reg", Name: "New"}},
					arch.Func(snib.Identity{Pkg: testMod + "/internal/cgopkg", Name: "Broken"}, "Calls reg.New."),
				)
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Unresolved, 0)
	})

	t.Run("ConstructionBoundary reports unresolved instead of passing", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "cgo-ctor",
			Claim:   "Unresolved cgo constructions cannot silently pass ConstructionBoundary.",
			Anchors: []snib.Anchor{snib.Package("internal/cgopkg")},
			Check: func(r *snib.Run) {
				arch.ConstructionBoundary(r, "ctor",
					arch.Packages("internal/..."),
					snib.Identity{Pkg: testMod + "/internal/reg", Name: "Registry"},
					arch.Func(snib.Identity{Pkg: testMod + "/internal/reg", Name: "New"}, "Owner."),
				)
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Unresolved, 0)
	})
}

func TestContextSpecificAliasesAndArchSizes(t *testing.T) {
	t.Run("alias resolving to different named types across contexts", func(t *testing.T) {
		files := map[string]string{
			"internal/plat/types.go": `package plat

type TargetA struct{}
type TargetB struct{}
`,
			"internal/plat/plat_linux.go": `//go:build linux

package plat

type PlatformAlias = TargetA

func Owner() {
	_ = TargetA{}
}

func BadLinux() {
	_ = TargetA{}
}
`,
			"internal/plat/plat_darwin.go": `//go:build darwin

package plat

type PlatformAlias = TargetB

func Owner() {
	_ = TargetB{}
}

func BadDarwin() {
	_ = TargetB{}
}
`,
		}
		layout := snib.Layout{
			GoRoots:     []string{"."},
			SourceRoots: []string{"."},
			Contexts: []snib.BuildContext{
				{GOOS: "linux", GOARCH: "amd64"},
				{GOOS: "darwin", GOARCH: "arm64"},
			},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "plat-alias-ctor",
			Claim:   "PlatformAlias constructions resolve per context.",
			Anchors: []snib.Anchor{snib.Package("internal/plat")},
			Check: func(r *snib.Run) {
				arch.ConstructionBoundary(r, "ctor",
					arch.Packages("internal/plat"),
					snib.Identity{Pkg: testMod + "/internal/plat", Name: "PlatformAlias"},
					arch.Func(snib.Identity{Pkg: testMod + "/internal/plat", Name: "Owner"}, "Platform owner."),
				)
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 2)
		snibtest.ExpectSite(t, res.Violations, "internal/plat/plat_linux.go", 12, 6, snib.ID{
			Call:    "ctor",
			Finding: "construction",
			Key:     "internal/plat/plat_linux.go:BadLinux:" + testMod + "/internal/plat.TargetA",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/plat/plat_darwin.go", 12, 6, snib.ID{
			Call:    "ctor",
			Finding: "construction",
			Key:     "internal/plat/plat_darwin.go:BadDarwin:" + testMod + "/internal/plat.TargetB",
		})
	})

	t.Run("GOARCH sizes match context architecture (386 vs amd64)", func(t *testing.T) {
		files := map[string]string{
			"internal/sz/sz_386.go": `//go:build 386

package sz

import "unsafe"

var _ [4 - unsafe.Sizeof(int(0))]byte
var _ [unsafe.Sizeof(int(0)) - 4]byte

func Arch386() {}
`,
			"internal/sz/sz_amd64.go": `//go:build amd64

package sz

import "unsafe"

var _ [8 - unsafe.Sizeof(int(0))]byte
var _ [unsafe.Sizeof(int(0)) - 8]byte

func ArchAMD64() {}
`,
		}
		layout := snib.Layout{
			GoRoots:     []string{"."},
			SourceRoots: []string{"."},
			Contexts: []snib.BuildContext{
				{GOOS: "linux", GOARCH: "386"},
				{GOOS: "linux", GOARCH: "amd64"},
			},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "arch-sizes",
			Claim:   "Type checker uses context GOARCH sizes.",
			Anchors: []snib.Anchor{snib.Package("internal/sz")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("internal/sz"), arch.External("net/http"))
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})
}

func TestTargetValidationAcrossAllContexts(t *testing.T) {
	ctxOrders := []struct {
		name string
		ctxs []snib.BuildContext
	}{
		{"linux-then-darwin", []snib.BuildContext{{GOOS: "linux", GOARCH: "amd64"}, {GOOS: "darwin", GOARCH: "arm64"}}},
		{"darwin-then-linux", []snib.BuildContext{{GOOS: "darwin", GOARCH: "arm64"}, {GOOS: "linux", GOARCH: "amd64"}}},
	}

	t.Run("declared in one context and promoted in another fails in both orders", func(t *testing.T) {
		files := map[string]string{
			"internal/p/p_linux.go": `//go:build linux

package p

type T struct{}

func (T) M() {}
`,
			"internal/p/p_darwin.go": `//go:build darwin

package p

type Base struct{}

func (Base) M() {}

type T struct{ Base }
`,
		}
		for _, ord := range ctxOrders {
			t.Run(ord.name, func(t *testing.T) {
				layout := snib.Layout{
					GoRoots:     []string{"."},
					SourceRoots: []string{"."},
					Contexts:    ord.ctxs,
				}
				c := snibtest.Fixture(t, layout, modHeader(""), files)
				defer c.Close()

				rule := snib.Invariant{
					Name:    "promoted-in-one-ctx",
					Claim:   "Promoted method in any context must fail invalid_target.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.ForbidReferences(r, "ref",
							arch.Packages("internal/p"),
							snib.Identity{Pkg: testMod + "/internal/p", Recv: "T", Name: "M"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.PromotedTarget, 1)
			})
		}
	})

	t.Run("func in one context and var in another fails RequireCalls in both orders", func(t *testing.T) {
		files := map[string]string{
			"internal/p/common.go": `package p

func Gate() { Op() }
`,
			"internal/p/p_linux.go": `//go:build linux

package p

func Op() {}
`,
			"internal/p/p_darwin.go": `//go:build darwin

package p

var Op = func() {}
`,
		}
		for _, ord := range ctxOrders {
			t.Run(ord.name, func(t *testing.T) {
				layout := snib.Layout{
					GoRoots:     []string{"."},
					SourceRoots: []string{"."},
					Contexts:    ord.ctxs,
				}
				c := snibtest.Fixture(t, layout, modHeader(""), files)
				defer c.Close()

				rule := snib.Invariant{
					Name:    "wrong-kind-in-one-ctx",
					Claim:   "Wrong-kind target in any context must fail invalid_target.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.RequireCalls(r, "call",
							[]snib.Identity{{Pkg: testMod + "/internal/p", Name: "Gate"}},
							snib.Identity{Pkg: testMod + "/internal/p", Name: "Op"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.UndeclaredTarget, 1)
			})
		}
	})

	t.Run("platform-specific owner absent in other context passes in both orders", func(t *testing.T) {
		files := map[string]string{
			"internal/p/p_linux.go": `//go:build linux

package p

import "os"

func LinuxOnly() { _ = os.Remove("x") }
`,
			"internal/p/p_darwin.go": `//go:build darwin

package p

func DarwinOther() {}
`,
		}
		for _, ord := range ctxOrders {
			t.Run(ord.name, func(t *testing.T) {
				layout := snib.Layout{
					GoRoots:     []string{"."},
					SourceRoots: []string{"."},
					Contexts:    ord.ctxs,
				}
				c := snibtest.Fixture(t, layout, modHeader(""), files)
				defer c.Close()

				rule := snib.Invariant{
					Name:    "absent-in-other-ctx-ok",
					Claim:   "Genuinely absent platform-specific owner stays valid across context orders.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.ExclusiveOwner(r, "rm",
							arch.Packages("internal/p"),
							[]snib.Identity{{Pkg: "os", Name: "Remove"}},
							arch.Func(snib.Identity{Pkg: testMod + "/internal/p", Name: "LinuxOnly"}, "Linux cleanup."),
						)
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
			})
		}
	})

	t.Run("broken external dependency export quoting absent-looking text fails UnknownTarget in both orders", func(t *testing.T) {
		files := map[string]string{
			"internal/app/app.go": "package app\n\nfunc Run() {}\n",
			"local/extdep/go.mod": "module example.com/extdep\n\ngo 1.23.0\n",
			"local/extdep/dep_linux.go": `//go:build linux

package extdep

func Call() {}
`,
			"local/extdep/dep_darwin.go": `//go:build darwin

package extdep

func Call() {
	var broken int = "cannot find package: build constraints exclude all Go files"
	_ = broken
}
`,
		}
		mod := modHeader("require example.com/extdep v1.0.0\nreplace example.com/extdep => ./local/extdep\n")
		for _, ord := range ctxOrders {
			t.Run(ord.name, func(t *testing.T) {
				layout := snib.Layout{
					GoRoots:          []string{"internal"},
					SourceRoots:      []string{"internal"},
					ExcludeTypeCheck: []string{"test", "local"},
					Contexts:         ord.ctxs,
				}
				c := snibtest.Fixture(t, layout, mod, files)
				defer c.Close()

				rule := snib.Invariant{
					Name:    "broken-ext-in-one-ctx",
					Claim:   "Broken external package export in any context must fail UnknownTarget even if diagnostic text mentions absence.",
					Anchors: []snib.Anchor{snib.Package("internal/app")},
					Check: func(r *snib.Run) {
						arch.ForbidReferences(r, "ref",
							arch.Packages("internal/app"),
							snib.Identity{Pkg: "example.com/extdep", Name: "Call"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.UnknownTarget, 1)
			})
		}
	})

	t.Run("platform-excluded external package passes in both orders", func(t *testing.T) {
		files := map[string]string{
			"internal/app/app.go":    "package app\n\nfunc Run() {}\n",
			"local/platdep/go.mod":   "module example.com/platdep\n\ngo 1.23.0\n",
			"local/platdep/linux.go": "//go:build linux\n\npackage platdep\n\nfunc OnlyLinux() {}\n",
		}
		mod := modHeader("require example.com/platdep v1.0.0\nreplace example.com/platdep => ./local/platdep\n")
		for _, ord := range ctxOrders {
			t.Run(ord.name, func(t *testing.T) {
				layout := snib.Layout{
					GoRoots:          []string{"internal"},
					SourceRoots:      []string{"internal"},
					ExcludeTypeCheck: []string{"test", "local"},
					Contexts:         ord.ctxs,
				}
				c := snibtest.Fixture(t, layout, mod, files)
				defer c.Close()

				rule := snib.Invariant{
					Name:    "plat-excluded-ext-ok",
					Claim:   "Platform-excluded external package is genuinely absent in the other context.",
					Anchors: []snib.Anchor{snib.Package("internal/app")},
					Check: func(r *snib.Run) {
						arch.ForbidReferences(r, "ref",
							arch.Packages("internal/app"),
							snib.Identity{Pkg: "example.com/platdep", Name: "OnlyLinux"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
			})
		}
	})

	t.Run("ambiguous embedded method in one context fails UnknownTarget in both orders", func(t *testing.T) {
		files := map[string]string{
			"internal/p/p_linux.go": `//go:build linux

package p

type T struct{}

func (T) M() {}
`,
			"internal/p/p_darwin.go": `//go:build darwin

package p

type A struct{}

func (A) M() {}

type B struct{}

func (B) M() {}

type T struct {
	A
	B
}
`,
		}
		for _, ord := range ctxOrders {
			t.Run(ord.name, func(t *testing.T) {
				layout := snib.Layout{
					GoRoots:     []string{"."},
					SourceRoots: []string{"."},
					Contexts:    ord.ctxs,
				}
				c := snibtest.Fixture(t, layout, modHeader(""), files)
				defer c.Close()

				rule := snib.Invariant{
					Name:    "ambiguous-embed-in-one-ctx",
					Claim:   "Ambiguous embedded method in any context must fail UnknownTarget.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.ForbidReferences(r, "ref",
							arch.Packages("internal/p"),
							snib.Identity{Pkg: testMod + "/internal/p", Recv: "T", Name: "M"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.UnknownTarget, 1)
			})
		}
	})
}

func TestExcludeTypeCheckNonTestFilesReportedUnexamined(t *testing.T) {
	files := map[string]string{
		"internal/app/app.go":        "package app\n\nfunc Run() {}\n",
		"test/onlytests/app_test.go": "package onlytests\n\nimport \"testing\"\n\nfunc TestOnly(t *testing.T) { _ = t }\n",
		"test/helper/helper.go":      "package helper\n\nimport _ \"net/http\"\n\nfunc Help() {}\n",
	}

	t.Run("Packages(./...) fails closed reporting excluded non-test file as unexamined", func(t *testing.T) {
		// Default Layout excludes "test" from up-front type-checking.
		c := snibtest.Fixture(t, snib.Layout{}, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "whole-mod-unexamined",
			Claim:   "Whole-module ban cannot silently skip excluded non-test Go files.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("./..."), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Fails, 0)
		if !strings.Contains(res.Err.Error(), "test/helper/helper.go") {
			t.Fatalf("Err = %q, want mention of test/helper/helper.go", res.Err)
		}
		if len(res.Unexamined) != 1 || res.Unexamined[0] != "test/helper/helper.go" {
			t.Fatalf("Unexamined = %v, want [test/helper/helper.go]", res.Unexamined)
		}
	})

	t.Run("Packages(./...).Except(test/...) passes", func(t *testing.T) {
		c := snibtest.Fixture(t, snib.Layout{}, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "whole-mod-except-test",
			Claim:   "Explicitly excluding test/... narrows the scope cleanly.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("./...").Except("test/..."), arch.External("net/http"))
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})

	t.Run("Packages(./...) with Layout.Unexamined passes", func(t *testing.T) {
		layout := snib.Layout{
			Unexamined: []snib.UnexaminedFile{{
				File:   "test/helper/helper.go",
				Reason: "Test helper package excluded from production type-checking.",
			}},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "whole-mod-listed-unexamined",
			Claim:   "Listing excluded non-test file in Layout.Unexamined passes and records it.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("./..."), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(res.Unexamined) != 1 || res.Unexamined[0] != "test/helper/helper.go" {
			t.Fatalf("Unexamined = %v, want [test/helper/helper.go]", res.Unexamined)
		}
	})
}

func writeTestRepo(t *testing.T, goMod string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return dir
}

func TestExplicitUntaggedContextOverridesAmbientGOFLAGS(t *testing.T) {
	files := map[string]string{
		"internal/hook/hook.go":  "package hook\n\nfunc Init() {}\n",
		"internal/p/p.go":        "package p\n\nfunc Run() {}\n",
		"internal/p/register.go": "//go:build reg\n\npackage p\n\nimport _ \"" + testMod + "/internal/hook\"\n",
	}
	rule := snib.Invariant{
		Name:    "req-hook-import",
		Claim:   "Package p imports internal/hook in every evaluated build context.",
		Anchors: []snib.Anchor{snib.Package("internal/p")},
		Check: func(r *snib.Run) {
			arch.RequireImports(r, "reg",
				arch.Packages("internal/p"),
				arch.Packages("internal/hook"))
		},
	}

	explicitLayout := snib.Layout{
		GoRoots:     []string{"."},
		SourceRoots: []string{"."},
		Contexts: []snib.BuildContext{
			{GOOS: "linux", GOARCH: "amd64"},
			{GOOS: "linux", GOARCH: "amd64", Tags: []string{"reg"}},
		},
	}

	t.Run("explicit untagged context reports no_import despite ambient GOFLAGS=-tags=reg", func(t *testing.T) {
		t.Setenv("GOFLAGS", "-tags=reg")
		dir := writeTestRepo(t, modHeader(""), files)
		c := snib.Load(dir, explicitLayout)
		defer c.Close()

		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		if len(res.Unexamined) != 0 {
			t.Fatalf("Unexamined = %v, want empty", res.Unexamined)
		}
		snibtest.ExpectSite(t, res.Violations, "internal/p/p.go", 1, 1, snib.ID{
			Call:    "reg",
			Finding: "no_import",
			Key:     "internal/p",
		})
	})

	t.Run("cleared GOFLAGS control reports the same no_import", func(t *testing.T) {
		t.Setenv("GOFLAGS", "")
		dir := writeTestRepo(t, modHeader(""), files)
		c := snib.Load(dir, explicitLayout)
		defer c.Close()

		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/p/p.go", 1, 1, snib.ID{
			Call:    "reg",
			Finding: "no_import",
			Key:     "internal/p",
		})
	})

	t.Run("default context inherits ambient GOFLAGS=-tags=reg when Layout.Contexts is omitted", func(t *testing.T) {
		t.Setenv("GOFLAGS", "-tags=reg")
		dir := writeTestRepo(t, modHeader(""), files)
		c := snib.Load(dir, archLayout)
		defer c.Close()

		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(res.Unexamined) != 0 {
			t.Fatalf("Unexamined = %v, want empty", res.Unexamined)
		}
	})
}

func TestMixedConcreteAndInterfaceSources(t *testing.T) {
	ctxOrders := []struct {
		name string
		ctxs []snib.BuildContext
	}{
		{"linux-then-darwin", []snib.BuildContext{{GOOS: "linux", GOARCH: "amd64"}, {GOOS: "darwin", GOARCH: "arm64"}}},
		{"darwin-then-linux", []snib.BuildContext{{GOOS: "darwin", GOARCH: "arm64"}, {GOOS: "linux", GOARCH: "amd64"}}},
	}

	mixedFiles := map[string]string{
		"internal/p/common.go": `package p

func First()  {}
func Second() {}
`,
		"internal/p/p_linux.go": `//go:build linux

package p

type T struct{}

func (T) Gate() {
	First()
	Second()
}
`,
		"internal/p/p_darwin.go": `//go:build darwin

package p

type T interface {
	Gate()
}
`,
	}

	t.Run("RequireCalls rejects mixed concrete and interface source in both context orders", func(t *testing.T) {
		for _, ord := range ctxOrders {
			t.Run(ord.name, func(t *testing.T) {
				layout := snib.Layout{
					GoRoots:     []string{"."},
					SourceRoots: []string{"."},
					Contexts:    ord.ctxs,
				}
				c := snibtest.Fixture(t, layout, modHeader(""), mixedFiles)
				defer c.Close()

				rule := snib.Invariant{
					Name:    "mixed-req-calls",
					Claim:   "Concrete method in one context and interface method in another must fail invalid_target.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.RequireCalls(r, "call",
							[]snib.Identity{{Pkg: testMod + "/internal/p", Recv: "T", Name: "Gate"}},
							snib.Identity{Pkg: testMod + "/internal/p", Name: "First"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.UndeclaredTarget, 1)
			})
		}
	})

	t.Run("Precedes rejects mixed concrete and interface source in both context orders", func(t *testing.T) {
		for _, ord := range ctxOrders {
			t.Run(ord.name, func(t *testing.T) {
				layout := snib.Layout{
					GoRoots:     []string{"."},
					SourceRoots: []string{"."},
					Contexts:    ord.ctxs,
				}
				c := snibtest.Fixture(t, layout, modHeader(""), mixedFiles)
				defer c.Close()

				rule := snib.Invariant{
					Name:    "mixed-precedes",
					Claim:   "Concrete method in one context and interface method in another must fail invalid_target.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.Precedes(r, "ord",
							[]snib.Identity{{Pkg: testMod + "/internal/p", Recv: "T", Name: "Gate"}},
							snib.Identity{Pkg: testMod + "/internal/p", Name: "First"},
							snib.Identity{Pkg: testMod + "/internal/p", Name: "Second"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.UndeclaredTarget, 1)
			})
		}
	})

	t.Run("interface methods remain valid callees in RequireCalls and Precedes", func(t *testing.T) {
		files := map[string]string{
			"internal/p/p.go": `package p

type Runner interface {
	First()
	Second()
}

func Gate(r Runner) {
	r.First()
	r.Second()
}
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		reqRule := snib.Invariant{
			Name:    "iface-callee-req",
			Claim:   "Interface methods stay valid callees in RequireCalls.",
			Anchors: []snib.Anchor{snib.Package("internal/p")},
			Check: func(r *snib.Run) {
				arch.RequireCalls(r, "call",
					[]snib.Identity{{Pkg: testMod + "/internal/p", Name: "Gate"}},
					snib.Identity{Pkg: testMod + "/internal/p", Recv: "Runner", Name: "First"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, reqRule), snibtest.Passes, 0)

		precRule := snib.Invariant{
			Name:    "iface-callee-prec",
			Claim:   "Interface methods stay valid callees in Precedes.",
			Anchors: []snib.Anchor{snib.Package("internal/p")},
			Check: func(r *snib.Run) {
				arch.Precedes(r, "ord",
					[]snib.Identity{{Pkg: testMod + "/internal/p", Name: "Gate"}},
					snib.Identity{Pkg: testMod + "/internal/p", Recv: "Runner", Name: "First"},
					snib.Identity{Pkg: testMod + "/internal/p", Recv: "Runner", Name: "Second"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, precRule), snibtest.Passes, 0)
	})

	t.Run("genuinely absent platform-specific source stays valid in both context orders", func(t *testing.T) {
		absentFiles := map[string]string{
			"internal/p/common.go": `package p

func First()  {}
func Second() {}
`,
			"internal/p/p_linux.go": `//go:build linux

package p

type T struct{}

func (T) Gate() {
	First()
	Second()
}
`,
			"internal/p/p_darwin.go": `//go:build darwin

package p

func DarwinOther() {}
`,
		}
		for _, ord := range ctxOrders {
			t.Run(ord.name, func(t *testing.T) {
				layout := snib.Layout{
					GoRoots:     []string{"."},
					SourceRoots: []string{"."},
					Contexts:    ord.ctxs,
				}
				c := snibtest.Fixture(t, layout, modHeader(""), absentFiles)
				defer c.Close()

				reqRule := snib.Invariant{
					Name:    "absent-src-req",
					Claim:   "Genuinely absent platform-specific source passes RequireCalls.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.RequireCalls(r, "call",
							[]snib.Identity{{Pkg: testMod + "/internal/p", Recv: "T", Name: "Gate"}},
							snib.Identity{Pkg: testMod + "/internal/p", Name: "First"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, reqRule), snibtest.Passes, 0)

				precRule := snib.Invariant{
					Name:    "absent-src-prec",
					Claim:   "Genuinely absent platform-specific source passes Precedes.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.Precedes(r, "ord",
							[]snib.Identity{{Pkg: testMod + "/internal/p", Recv: "T", Name: "Gate"}},
							snib.Identity{Pkg: testMod + "/internal/p", Name: "First"},
							snib.Identity{Pkg: testMod + "/internal/p", Name: "Second"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, precRule), snibtest.Passes, 0)
			})
		}
	})
}

func TestAmbiguousEmbeddedInterfaceOrigins(t *testing.T) {
	orders := []struct {
		name  string
		embed string
	}{
		{"reader-then-writer", "Reader\n\tWriter"},
		{"writer-then-reader", "Writer\n\tReader"},
	}

	makeFiles := func(embed string) map[string]string {
		return map[string]string{
			"internal/p/p.go": `package p

type Reader interface{ Close() }
type Writer interface{ Close() }
type Both interface {
	` + embed + `
}

func Use(b Both) {
	b.Close()
}
`,
		}
	}

	t.Run("ForbidReferences fails unresolved in both embedding orders", func(t *testing.T) {
		for _, ord := range orders {
			t.Run(ord.name, func(t *testing.T) {
				c := snibtest.Fixture(t, archLayout, modHeader(""), makeFiles(ord.embed))
				defer c.Close()

				rule := snib.Invariant{
					Name:    "ambig-forbid-ref",
					Claim:   "Ambiguous embedded interface method must fail unresolved regardless of embedding order.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.ForbidReferences(r, "ref",
							arch.Packages("internal/p"),
							snib.Identity{Pkg: testMod + "/internal/p", Recv: "Writer", Name: "Close"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Unresolved, 0)
			})
		}
	})

	t.Run("RequireCalls and Precedes fail unresolved on ambiguous embedded interface call", func(t *testing.T) {
		for _, ord := range orders {
			t.Run(ord.name, func(t *testing.T) {
				c := snibtest.Fixture(t, archLayout, modHeader(""), makeFiles(ord.embed))
				defer c.Close()

				reqRule := snib.Invariant{
					Name:    "ambig-req-calls",
					Claim:   "Ambiguous embedded interface call fails unresolved in RequireCalls.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.RequireCalls(r, "call",
							[]snib.Identity{{Pkg: testMod + "/internal/p", Name: "Use"}},
							snib.Identity{Pkg: testMod + "/internal/p", Recv: "Writer", Name: "Close"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, reqRule), snibtest.Unresolved, 0)

				precRule := snib.Invariant{
					Name:    "ambig-precedes",
					Claim:   "Ambiguous embedded interface call fails unresolved in Precedes.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.Precedes(r, "ord",
							[]snib.Identity{{Pkg: testMod + "/internal/p", Name: "Use"}},
							snib.Identity{Pkg: testMod + "/internal/p", Recv: "Reader", Name: "Close"},
							snib.Identity{Pkg: testMod + "/internal/p", Recv: "Writer", Name: "Close"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, precRule), snibtest.Unresolved, 0)
			})
		}
	})

	t.Run("targeting Both.Close fails UnknownTarget in both embedding orders", func(t *testing.T) {
		for _, ord := range orders {
			t.Run(ord.name, func(t *testing.T) {
				c := snibtest.Fixture(t, archLayout, modHeader(""), makeFiles(ord.embed))
				defer c.Close()

				rule := snib.Invariant{
					Name:    "ambig-target-both",
					Claim:   "Targeting an ambiguously promoted interface method fails UnknownTarget.",
					Anchors: []snib.Anchor{snib.Package("internal/p")},
					Check: func(r *snib.Run) {
						arch.ForbidReferences(r, "ref",
							arch.Packages("internal/p"),
							snib.Identity{Pkg: testMod + "/internal/p", Recv: "Both", Name: "Close"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.UnknownTarget, 1)
			})
		}
	})

	t.Run("same-origin diamond resolves cleanly to Base.Close and promotes Both.Close to Base.Close", func(t *testing.T) {
		files := map[string]string{
			"internal/p/p.go": `package p

type Base interface{ Close() }
type A interface{ Base }
type B interface{ Base }
type Both interface {
	A
	B
}

func Use(b Both) {
	b.Close()
}
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		forbidRule := snib.Invariant{
			Name:    "diamond-forbid-base",
			Claim:   "Diamond embedding with a single origin resolves to Base.Close.",
			Anchors: []snib.Anchor{snib.Package("internal/p")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref",
					arch.Packages("internal/p"),
					snib.Identity{Pkg: testMod + "/internal/p", Recv: "Base", Name: "Close"})
			},
		}
		res := snib.Evaluate(c, forbidRule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/p/p.go", 12, 4, snib.ID{
			Call:    "ref",
			Finding: "reference",
			Key:     "internal/p/p.go:Use:(" + testMod + "/internal/p.Base).Close",
		})

		promotedRule := snib.Invariant{
			Name:    "diamond-target-both",
			Claim:   "Targeting Both.Close on a diamond reports PromotedTarget with Base.Close.",
			Anchors: []snib.Anchor{snib.Package("internal/p")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref",
					arch.Packages("internal/p"),
					snib.Identity{Pkg: testMod + "/internal/p", Recv: "Both", Name: "Close"})
			},
		}
		promRes := snib.Evaluate(c, promotedRule)
		snibtest.Expect(t, promRes, snibtest.PromotedTarget, 1)
		wantDecl := snib.Identity{Pkg: testMod + "/internal/p", Recv: "Base", Name: "Close"}
		if promRes.TargetFailures[0].Declaring != wantDecl {
			t.Fatalf("Declaring = %v, want %v", promRes.TargetFailures[0].Declaring, wantDecl)
		}
	})

	t.Run("explicit method on interface resolves to that interface", func(t *testing.T) {
		files := map[string]string{
			"internal/p/p.go": `package p

type Both interface {
	Close()
}

func Use(b Both) {
	b.Close()
}
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "explicit-iface-close",
			Claim:   "Explicit method on Both resolves to Both.Close.",
			Anchors: []snib.Anchor{snib.Package("internal/p")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref",
					arch.Packages("internal/p"),
					snib.Identity{Pkg: testMod + "/internal/p", Recv: "Both", Name: "Close"})
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
	})

	t.Run("unexported cross-package methods with same spelling do not collide", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": `package a

type A interface {
	secret()
}
`,
			"internal/b/b.go": `package b

import "` + testMod + `/internal/a"

type B interface {
	secret()
}

type Both interface {
	a.A
	B
}

type Outer interface {
	a.A
	secret()
}

func UseBoth(x Both) {
	x.secret()
}

func UseOuter(x Outer) {
	x.secret()
}
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		refRule := snib.Invariant{
			Name:    "unexported-cross-pkg-ref",
			Claim:   "Embedded a.A.secret does not collide with b.B.secret.",
			Anchors: []snib.Anchor{snib.Package("internal/b")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref",
					arch.Packages("internal/b"),
					snib.Identity{Pkg: testMod + "/internal/b", Recv: "B", Name: "secret"})
			},
		}
		refRes := snib.Evaluate(c, refRule)
		snibtest.Expect(t, refRes, snibtest.Violates, 1)
		snibtest.ExpectSite(t, refRes.Violations, "internal/b/b.go", 20, 4, snib.ID{
			Call:    "ref",
			Finding: "reference",
			Key:     "internal/b/b.go:UseBoth:(" + testMod + "/internal/b.B).secret",
		})

		targetRule := snib.Invariant{
			Name:    "unexported-cross-pkg-target",
			Claim:   "Targeting Both.secret reports PromotedTarget with B.secret, not UnknownTarget.",
			Anchors: []snib.Anchor{snib.Package("internal/b")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref",
					arch.Packages("internal/b"),
					snib.Identity{Pkg: testMod + "/internal/b", Recv: "Both", Name: "secret"})
			},
		}
		targetRes := snib.Evaluate(c, targetRule)
		snibtest.Expect(t, targetRes, snibtest.PromotedTarget, 1)
		wantDecl := snib.Identity{Pkg: testMod + "/internal/b", Recv: "B", Name: "secret"}
		if targetRes.TargetFailures[0].Declaring != wantDecl {
			t.Fatalf("Declaring = %v, want %v", targetRes.TargetFailures[0].Declaring, wantDecl)
		}

		outerRule := snib.Invariant{
			Name:    "unexported-outer-explicit",
			Claim:   "Explicit Outer.secret resolves to Outer.secret despite embedded a.A.secret.",
			Anchors: []snib.Anchor{snib.Package("internal/b")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref",
					arch.Packages("internal/b"),
					snib.Identity{Pkg: testMod + "/internal/b", Recv: "Outer", Name: "secret"})
			},
		}
		outerRes := snib.Evaluate(c, outerRule)
		snibtest.Expect(t, outerRes, snibtest.Violates, 1)
		snibtest.ExpectSite(t, outerRes.Violations, "internal/b/b.go", 24, 4, snib.ID{
			Call:    "ref",
			Finding: "reference",
			Key:     "internal/b/b.go:UseOuter:(" + testMod + "/internal/b.Outer).secret",
		})
	})
}

func TestExternalNestedModule(t *testing.T) {
	nestedMod := testMod + "/other"
	files := map[string]string{
		"local/other/go.mod":   "module " + nestedMod + "\n\ngo 1.23.0\n",
		"local/other/other.go": "package other\n\nfunc Helper() {}\n",
		"internal/app/app.go":  "package app\n\nimport \"" + nestedMod + "\"\n\nfunc Run() { other.Helper() }\n",
		"internal/clean/c.go":  "package clean\n\nfunc Clean() {}\n",
	}
	mod := modHeader("require " + nestedMod + " v1.0.0\nreplace " + nestedMod + " => ./local/other\n")
	layout := snib.Layout{
		GoRoots:          []string{"internal"},
		SourceRoots:      []string{"internal"},
		ExcludeTypeCheck: []string{"test", "local"},
	}
	c := snibtest.Fixture(t, layout, mod, files)
	defer c.Close()

	t.Run("ForbidImports with arch.Packages does NOT match nested external module", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "forbid-internal-ignores-nested-ext",
			Claim:   "arch.Packages must not classify nested external module as internal.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "int",
					arch.Packages("internal/app"),
					arch.Packages("./..."))
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})

	t.Run("ForbidImports catches nested external module with arch.External", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "forbid-nested-ext",
			Claim:   "Nested external module is matched by arch.External.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "ext",
					arch.Packages("internal/app"),
					arch.External(nestedMod+"/..."))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/app/app.go", 3, 8, snib.ID{
			Call:    "ext",
			Finding: "import",
			Key:     "internal/app/app.go:" + nestedMod,
		})
	})

	t.Run("ForbidReferences and ExclusiveOwner resolve named target in nested external module", func(t *testing.T) {
		forbidRule := snib.Invariant{
			Name:    "forbid-ref-nested-ext",
			Claim:   "Named symbol in nested external module resolves and reports forbidden reference.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref",
					arch.Packages("internal/..."),
					snib.Identity{Pkg: nestedMod, Name: "Helper"})
			},
		}
		res := snib.Evaluate(c, forbidRule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/app/app.go", 5, 20, snib.ID{
			Call:    "ref",
			Finding: "reference",
			Key:     "internal/app/app.go:Run:" + nestedMod + ".Helper",
		})

		ownerRule := snib.Invariant{
			Name:    "owner-nested-ext",
			Claim:   "ExclusiveOwner resolves named symbol in nested external module.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ExclusiveOwner(r, "own",
					arch.Packages("internal/..."),
					[]snib.Identity{{Pkg: nestedMod, Name: "Helper"}},
					arch.Func(snib.Identity{Pkg: testMod + "/internal/app", Name: "Run"}, "Sole caller of nested module helper."),
				)
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, ownerRule), snibtest.Passes, 0)
	})

	t.Run("platform-excluded nested external module retains platform-only absence behavior", func(t *testing.T) {
		platMod := testMod + "/platother"
		platFiles := map[string]string{
			"local/platother/go.mod":   "module " + platMod + "\n\ngo 1.23.0\n",
			"local/platother/linux.go": "//go:build linux\n\npackage platother\n\nfunc OnlyLinux() {}\n",
			"internal/app/app.go":      "package app\n\nfunc Run() {}\n",
		}
		platGoMod := modHeader("require " + platMod + " v1.0.0\nreplace " + platMod + " => ./local/platother\n")
		ctxOrders := []struct {
			name string
			ctxs []snib.BuildContext
		}{
			{"linux-then-darwin", []snib.BuildContext{{GOOS: "linux", GOARCH: "amd64"}, {GOOS: "darwin", GOARCH: "arm64"}}},
			{"darwin-then-linux", []snib.BuildContext{{GOOS: "darwin", GOARCH: "arm64"}, {GOOS: "linux", GOARCH: "amd64"}}},
		}
		for _, ord := range ctxOrders {
			t.Run(ord.name, func(t *testing.T) {
				platLayout := snib.Layout{
					GoRoots:          []string{"internal"},
					SourceRoots:      []string{"internal"},
					ExcludeTypeCheck: []string{"test", "local"},
					Contexts:         ord.ctxs,
				}
				pc := snibtest.Fixture(t, platLayout, platGoMod, platFiles)
				defer pc.Close()

				rule := snib.Invariant{
					Name:    "plat-nested-ext-ok",
					Claim:   "Platform-excluded nested external module is absent on Darwin and valid on Linux.",
					Anchors: []snib.Anchor{snib.Package("internal/app")},
					Check: func(r *snib.Run) {
						arch.ForbidReferences(r, "ref",
							arch.Packages("internal/app"),
							snib.Identity{Pkg: platMod, Name: "OnlyLinux"})
					},
				}
				snibtest.Expect(t, snib.Evaluate(pc, rule), snibtest.Passes, 0)
			})
		}
	})

	t.Run("RequireImports resolves nested external module with arch.External", func(t *testing.T) {
		passRule := snib.Invariant{
			Name:    "req-nested-ext-pass",
			Claim:   "RequireImports with arch.External resolves nested external module.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.RequireImports(r, "req",
					arch.Packages("internal/app"),
					arch.External(nestedMod))
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, passRule), snibtest.Passes, 0)

		violRule := snib.Invariant{
			Name:    "req-nested-ext-viol",
			Claim:   "Package without nested external module reports no_import.",
			Anchors: []snib.Anchor{snib.Package("internal/clean")},
			Check: func(r *snib.Run) {
				arch.RequireImports(r, "req",
					arch.Packages("internal/clean"),
					arch.External(nestedMod))
			},
		}
		res := snib.Evaluate(c, violRule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/clean/c.go", 1, 1, snib.ID{
			Call:    "req",
			Finding: "no_import",
			Key:     "internal/clean",
		})
	})
}

func TestGoRootsScopeCoverage(t *testing.T) {
	files := map[string]string{
		"internal/app/app.go": "package app\n\nfunc Run() {}\n",
		"cmd/app/main.go":     "package main\n\nimport _ \"net/http\"\n\nfunc main() {}\n",
	}

	t.Run("Packages(./...) fails closed when GoRoots is narrowed to internal", func(t *testing.T) {
		layout := snib.Layout{
			GoRoots:     []string{"internal"},
			SourceRoots: []string{"internal"},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "narrow-roots-all",
			Claim:   "Packages(./...) must not claim coverage outside Layout.GoRoots.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("./..."), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Fails, 0)
		if !strings.Contains(res.Err.Error(), "Layout.GoRoots") {
			t.Fatalf("Err = %q, want mention of Layout.GoRoots", res.Err)
		}
	})

	t.Run("Packages(internal/...) passes when GoRoots is narrowed to internal", func(t *testing.T) {
		layout := snib.Layout{
			GoRoots:     []string{"internal"},
			SourceRoots: []string{"internal"},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "narrow-roots-internal",
			Claim:   "Packages(internal/...) is covered by GoRoots=[internal].",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("internal/..."), arch.External("net/http"))
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})

	t.Run("missing or misspelled Layout.GoRoots entry fails closed", func(t *testing.T) {
		layout := snib.Layout{
			GoRoots:     []string{"internal", "misspelled"},
			SourceRoots: []string{"internal"},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "missing-goroot",
			Claim:   "Missing GoRoots entry must fail closed.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("internal/..."), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Fails, 0)
		if !strings.Contains(res.Err.Error(), "misspelled") {
			t.Fatalf("Err = %q, want mention of misspelled", res.Err)
		}
	})

	t.Run("space-dot GoRoots entry does not trim to dot and fails closed", func(t *testing.T) {
		layout := snib.Layout{
			GoRoots:     []string{"internal", " ."},
			SourceRoots: []string{"internal"},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "space-dot-goroot",
			Claim:   "GoRoots must not trim leading whitespace into '.' coverage.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("./..."), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Fails, 0)
		if !strings.Contains(res.Err.Error(), `" ."`) {
			t.Fatalf("Err = %q, want mention of \" .\"", res.Err)
		}
	})

	t.Run("dot GoRoots catches forbidden import under cmd", func(t *testing.T) {
		layout := snib.Layout{
			GoRoots:     []string{"."},
			SourceRoots: []string{"."},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "dot-goroot-catches-cmd",
			Claim:   "GoRoots=[\".\"] indexes cmd and catches its forbidden import.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("./..."), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "cmd/app/main.go", 3, 8, snib.ID{
			Call:    "imp",
			Finding: "import",
			Key:     "cmd/app/main.go:net/http",
		})
	})

	t.Run("symlinked GoRoots entry fails closed instead of silently skipping", func(t *testing.T) {
		dir := writeTestRepo(t, modHeader(""), map[string]string{
			"internal/app/app.go": "package app\n\nfunc Run() {}\n",
			"real/pkg/pkg.go":     "package pkg\n\nimport _ \"net/http\"\n\nfunc Bad() {}\n",
		})
		if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "linked")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Setenv("GOWORK", "off")
		layout := snib.Layout{
			GoRoots:     []string{"internal", "linked"},
			SourceRoots: []string{"internal", "linked"},
		}
		c := snib.Load(dir, layout)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "symlink-goroot",
			Claim:   "Symlinked GoRoots entry must fail closed.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("internal/...", "linked/..."), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Fails, 0)
		if !strings.Contains(res.Err.Error(), "linked") || !strings.Contains(res.Err.Error(), "symlink") {
			t.Fatalf("Err = %q, want mention of linked and symlink", res.Err)
		}
	})
}

func TestWorkspaceSiblingModuleIsExternal(t *testing.T) {
	rule := snib.Invariant{
		Name:    "forbid-workspace-dep",
		Claim:   "Sibling workspace module is external and caught by arch.External.",
		Anchors: []snib.Anchor{snib.Package("internal/app")},
		Check: func(r *snib.Run) {
			arch.ForbidImports(r, "imp",
				arch.Packages("internal/app"),
				arch.External("example.org/dep"))
		},
	}
	layout := snib.Layout{
		GoRoots:          []string{"internal"},
		SourceRoots:      []string{"internal"},
		ExcludeTypeCheck: []string{"local"},
	}

	t.Run("go.work workspace with ordinary snib.Load catches sibling module import", func(t *testing.T) {
		dir := writeTestRepo(t, "module example.org/app\n\ngo 1.23.0\n", map[string]string{
			"go.work":             "go 1.23.0\n\nuse (\n\t.\n\t./local/dep\n)\n",
			"local/dep/go.mod":    "module example.org/dep\n\ngo 1.23.0\n",
			"local/dep/dep.go":    "package dep\n\nfunc F() {}\n",
			"internal/app/app.go": "package app\n\nimport _ \"example.org/dep\"\n\nfunc Run() {}\n",
		})
		t.Setenv("GOWORK", "")

		c := snib.Load(dir, layout)
		defer c.Close()

		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/app/app.go", 3, 8, snib.ID{
			Call:    "imp",
			Finding: "import",
			Key:     "internal/app/app.go:example.org/dep",
		})
	})

	t.Run("standalone require and replace with GOWORK=off catches external import", func(t *testing.T) {
		goMod := "module example.org/app\n\ngo 1.23.0\n\nrequire example.org/dep v1.0.0\nreplace example.org/dep => ./local/dep\n"
		dir := writeTestRepo(t, goMod, map[string]string{
			"local/dep/go.mod":    "module example.org/dep\n\ngo 1.23.0\n",
			"local/dep/dep.go":    "package dep\n\nfunc F() {}\n",
			"internal/app/app.go": "package app\n\nimport _ \"example.org/dep\"\n\nfunc Run() {}\n",
		})
		t.Setenv("GOWORK", "off")

		c := snib.Load(dir, layout)
		defer c.Close()

		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/app/app.go", 3, 8, snib.ID{
			Call:    "imp",
			Finding: "import",
			Key:     "internal/app/app.go:example.org/dep",
		})
	})

	t.Run("nested workspace module files are reported unexamined under Packages(./...) instead of silently passing", func(t *testing.T) {
		dir := writeTestRepo(t, "module example.org/app\n\ngo 1.23.0\n", map[string]string{
			"go.work":               "go 1.23.0\n\nuse (\n\t.\n\t./libs/shared\n)\n",
			"libs/shared/go.mod":    "module example.org/shared\n\ngo 1.23.0\n",
			"libs/shared/shared.go": "package shared\n\nimport _ \"net/http\"\n\nfunc F() {}\n",
			"internal/app/app.go":   "package app\n\nfunc Run() {}\n",
		})
		t.Setenv("GOWORK", "")

		c := snib.Load(dir, snib.Layout{})
		defer c.Close()

		wholeModRule := snib.Invariant{
			Name:    "whole-mod-workspace-unexamined",
			Claim:   "Nested workspace module files cannot count as examined without being checked.",
			Anchors: []snib.Anchor{snib.Package("internal/app")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("./..."), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, wholeModRule)
		snibtest.Expect(t, res, snibtest.Fails, 0)
		if !strings.Contains(res.Err.Error(), "libs/shared/shared.go") {
			t.Fatalf("Err = %q, want mention of libs/shared/shared.go", res.Err)
		}
		if len(res.Unexamined) != 1 || res.Unexamined[0] != "libs/shared/shared.go" {
			t.Fatalf("Unexamined = %v, want [libs/shared/shared.go]", res.Unexamined)
		}
	})
}

func TestConstructionBoundaryDefinedPointerElidedLiteral(t *testing.T) {
	files := map[string]string{
		"internal/reg/reg.go": `package reg

type Registry struct{ ID int }

func NewRegistry() *Registry { return &Registry{} }
`,
		"internal/bad/bad.go": `package bad

import "` + testMod + `/internal/reg"

type Ref *reg.Registry
type Other reg.Registry

func Bad() {
	_ = []Ref{{}}
	_ = map[int]Ref{1: {}}
	_ = map[Ref]int{{}: 1}
	_ = []Other{{}}
}
`,
	}
	c := snibtest.Fixture(t, archLayout, modHeader(""), files)
	defer c.Close()

	rule := snib.Invariant{
		Name:    "defined-ptr-elided",
		Claim:   "Elided literals through a defined pointer type are constructions of Registry.",
		Anchors: []snib.Anchor{snib.Func("internal/reg", "NewRegistry")},
		Check: func(r *snib.Run) {
			arch.ConstructionBoundary(r, "ctor",
				arch.Packages("internal/..."),
				snib.Identity{Pkg: testMod + "/internal/reg", Name: "Registry"},
				arch.Func(snib.Identity{Pkg: testMod + "/internal/reg", Name: "NewRegistry"}, "Canonical constructor."),
			)
		},
	}
	res := snib.Evaluate(c, rule)
	snibtest.Expect(t, res, snibtest.Violates, 3)
	wantID := snib.ID{
		Call:    "ctor",
		Finding: "construction",
		Key:     "internal/bad/bad.go:Bad:" + testMod + "/internal/reg.Registry",
	}
	snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 9, 12, wantID)
	snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 10, 21, wantID)
	snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 11, 18, wantID)
}

func TestPrecedesMethodChainOrder(t *testing.T) {
	files := map[string]string{
		"internal/chain/chain.go": `package chain

type Tx struct{}

func (t *Tx) Begin() *Tx  { return t }
func (t *Tx) Commit() *Tx { return t }

type Client struct{}

func (c *Client) Open() {}
func Prepare() int      { return 1 }
func connect(int) *Client {
	return &Client{}
}

func First(int)  {}
func Second() int { return 1 }

func GoodChain(tx *Tx) {
	tx.Begin().Commit()
}

func ReversedChain(tx *Tx) {
	tx.Commit().Begin()
}

func BadArgBeforeChainedMethod() {
	connect(Prepare()).Open()
}

func SourceOrderNested() {
	First(Second())
}
`,
	}
	c := snibtest.Fixture(t, archLayout, modHeader(""), files)
	defer c.Close()

	t.Run("tx.Begin().Commit() passes", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "chain-good",
			Claim:   "Begin precedes Commit in a method chain.",
			Anchors: []snib.Anchor{snib.Func("internal/chain", "GoodChain")},
			Check: func(r *snib.Run) {
				arch.Precedes(r, "ord",
					[]snib.Identity{{Pkg: testMod + "/internal/chain", Name: "GoodChain"}},
					snib.Identity{Pkg: testMod + "/internal/chain", Recv: "Tx", Name: "Begin"},
					snib.Identity{Pkg: testMod + "/internal/chain", Recv: "Tx", Name: "Commit"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})

	t.Run("tx.Commit().Begin() reports out_of_order", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "chain-reversed",
			Claim:   "Reversed method chain reports out_of_order.",
			Anchors: []snib.Anchor{snib.Func("internal/chain", "ReversedChain")},
			Check: func(r *snib.Run) {
				arch.Precedes(r, "ord",
					[]snib.Identity{{Pkg: testMod + "/internal/chain", Name: "ReversedChain"}},
					snib.Identity{Pkg: testMod + "/internal/chain", Recv: "Tx", Name: "Begin"},
					snib.Identity{Pkg: testMod + "/internal/chain", Recv: "Tx", Name: "Commit"})
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/chain/chain.go", 23, 1, snib.ID{
			Call:    "ord",
			Finding: "out_of_order",
			Key:     "internal/chain/chain.go:ReversedChain",
		})
	})

	t.Run("connect(Prepare()).Open() reports out_of_order when Open is required before Prepare", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "chain-arg-before-open",
			Claim:   "Prepare before chained Open fails out_of_order when Open must precede Prepare.",
			Anchors: []snib.Anchor{snib.Func("internal/chain", "BadArgBeforeChainedMethod")},
			Check: func(r *snib.Run) {
				arch.Precedes(r, "ord",
					[]snib.Identity{{Pkg: testMod + "/internal/chain", Name: "BadArgBeforeChainedMethod"}},
					snib.Identity{Pkg: testMod + "/internal/chain", Recv: "Client", Name: "Open"},
					snib.Identity{Pkg: testMod + "/internal/chain", Name: "Prepare"})
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/chain/chain.go", 27, 1, snib.ID{
			Call:    "ord",
			Finding: "out_of_order",
			Key:     "internal/chain/chain.go:BadArgBeforeChainedMethod",
		})
	})

	t.Run("First(Second()) retains source order and passes", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "source-order-nested",
			Claim:   "Nested call First(Second()) retains source order.",
			Anchors: []snib.Anchor{snib.Func("internal/chain", "SourceOrderNested")},
			Check: func(r *snib.Run) {
				arch.Precedes(r, "ord",
					[]snib.Identity{{Pkg: testMod + "/internal/chain", Name: "SourceOrderNested"}},
					snib.Identity{Pkg: testMod + "/internal/chain", Name: "First"},
					snib.Identity{Pkg: testMod + "/internal/chain", Name: "Second"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})
}
