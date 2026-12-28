package arch_test

import (
	"os"
	"strings"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/arch"
	"github.com/paintedwolf-ai/snib/snibtest"
)

const testMod = "example.com/archfix"

var archLayout = snib.Layout{
	GoRoots:     []string{"."},
	SourceRoots: []string{"."},
}

var archFamily = snib.Family{
	Name: "arch",
	Invariants: []snib.Invariant{
		{
			Name:    "forbid-imports",
			Claim:   "Graph packages may only import syntax among internal packages and never net/http.",
			Anchors: []snib.Anchor{snib.Package("internal/graph")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "internal",
					arch.Packages("internal/graph/..."),
					arch.Packages("internal/...").Except("internal/syntax", "internal/graph/..."))
				arch.ForbidImports(r, "external",
					arch.Packages("internal/graph/..."),
					arch.External("net/...", "example.com/removed").Except("net/url"))
			},
		},
		{
			Name:    "forbid-references",
			Claim:   "Core packages do not reference forbidden functions, methods, variables, or constants.",
			Anchors: []snib.Anchor{snib.Package("internal/core")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "forbidden",
					arch.Packages("internal/core/..."),
					snib.Identity{Pkg: "os", Name: "Remove"},
					snib.Identity{Pkg: "net/http", Name: "DefaultClient"},
					snib.Identity{Pkg: "runtime", Name: "GOOS"},
					snib.Identity{Pkg: testMod + "/internal/fs", Recv: "Store", Name: "Delete"},
				)
			},
		},
		{
			Name:    "require-imports",
			Claim:   "Every plugin package imports the registration package.",
			Anchors: []snib.Anchor{snib.Package("internal/plugins/alpha")},
			Check: func(r *snib.Run) {
				arch.RequireImports(r, "register",
					arch.Packages("internal/plugins/..."),
					arch.Packages("internal/reg"))
			},
		},
		{
			Name:    "require-calls",
			Claim:   "Every debug gate directly calls the shared capture implementation.",
			Anchors: []snib.Anchor{snib.Func("internal/gate", "GateA"), snib.Func("internal/gate", "GateB")},
			Check: func(r *snib.Run) {
				arch.RequireCalls(r, "capture",
					[]snib.Identity{
						{Pkg: testMod + "/internal/gate", Name: "GateA"},
						{Pkg: testMod + "/internal/gate", Name: "GateB"},
					},
					snib.Identity{Pkg: testMod + "/internal/shared", Name: "Capture"},
				)
			},
		},
		{
			Name:    "exclusive-owner",
			Claim:   "Only the designated entry point function and package own exec.Command.",
			Anchors: []snib.Anchor{snib.Func("internal/runner", "Run")},
			Exempt: []snib.Exemption{{
				Call:    "exec",
				Finding: "reference",
				Key:     "internal/legacy/old.go:Old:os/exec.Command",
				Reason:  "Legacy shim kept for fixture Bare test.",
			}},
			Check: func(r *snib.Run) {
				arch.ExclusiveOwner(r, "exec",
					arch.Packages("internal/..."),
					[]snib.Identity{{Pkg: "os/exec", Name: "Command"}},
					arch.Func(snib.Identity{Pkg: testMod + "/internal/runner", Name: "Run"}, "Single process entry point."),
					arch.Pkg("internal/owned", "Owned wrapper package."),
				)
			},
		},
		{
			Name:    "construction-boundary",
			Claim:   "Registry values are constructed only inside NewRegistry.",
			Anchors: []snib.Anchor{snib.Func("internal/reg", "NewRegistry")},
			Exempt: []snib.Exemption{{
				Call:    "ctor",
				Finding: "construction",
				Key:     "internal/legacy/old.go:Old:" + testMod + "/internal/reg.Registry",
				Reason:  "Legacy construction kept for fixture Bare test.",
			}},
			Check: func(r *snib.Run) {
				arch.ConstructionBoundary(r, "ctor",
					arch.Packages("internal/..."),
					snib.Identity{Pkg: testMod + "/internal/reg", Name: "Registry"},
					arch.Func(snib.Identity{Pkg: testMod + "/internal/reg", Name: "NewRegistry"}, "Canonical registry constructor."),
				)
			},
		},
		{
			Name:    "precedes",
			Claim:   "Admission validates before recording in each handler.",
			Anchors: []snib.Anchor{snib.Func("internal/admit", "Admit")},
			Check: func(r *snib.Run) {
				arch.Precedes(r, "order",
					[]snib.Identity{
						{Pkg: testMod + "/internal/admit", Name: "Admit"},
						{Pkg: testMod + "/internal/admit", Recv: "Service", Name: "Handle"},
					},
					snib.Identity{Pkg: testMod + "/internal/admit", Name: "Validate"},
					snib.Identity{Pkg: testMod + "/internal/admit", Name: "Record"},
				)
			},
		},
	},
}

func TestMain(m *testing.M) {
	os.Exit(snibtest.Run(m, archFamily))
}

func modHeader(extra string) string {
	return "module " + testMod + "\n\ngo 1.23.0\n" + extra
}

func TestForbidImports(t *testing.T) {
	rule := snibtest.Rule(t, archFamily, "forbid-imports")

	base := map[string]string{
		"internal/syntax/syntax.go":    "package syntax\n\nimport _ \"" + testMod + "/internal/secret\"\n\nfunc Parse() {}\n",
		"internal/secret/secret.go":    "package secret\n\nfunc Hidden() {}\n",
		"internal/graph/graph.go":      "package graph\n\nimport (\n\t\"net/url\"\n\t\"" + testMod + "/internal/syntax\"\n)\n\nfunc Build() { _ = url.Values{}; syntax.Parse() }\n",
		"internal/graph/graph_test.go": "package graph\n\nimport _ \"net/http\"\n",
		"internal/graphics/draw.go":    "package graphics\n\nimport _ \"net/http\"\n\nfunc Draw() {}\n",
	}

	t.Run("control passes (allowed sibling, transitive, prefix package, external exception, absent external, test ignored)", func(t *testing.T) {
		c := snibtest.Fixture(t, archLayout, modHeader(""), base)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Passes, 0)
	})

	t.Run("forbidden subpackage and renamed import", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/graph/sub/sub.go": "package sub\n\nimport sec \"" + testMod + "/internal/secret\"\n\nfunc F() { sec.Hidden() }\n",
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/graph/sub/sub.go", 3, 8, snib.ID{
			Call:    "internal",
			Finding: "import",
			Key:     "internal/graph/sub/sub.go:" + testMod + "/internal/secret",
		})
	})

	t.Run("external subtree violation outside exception", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/graph/http.go": "package graph\n\nimport _ \"net/http\"\n",
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/graph/http.go", 3, 8, snib.ID{
			Call:    "external",
			Finding: "import",
			Key:     "internal/graph/http.go:net/http",
		})
	})

	t.Run("previously absent external path introduced via local module", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"local/removed/go.mod":  "module example.com/removed\n\ngo 1.23.0\n",
			"local/removed/r.go":    "package removed\n\nfunc Legacy() {}\n",
			"internal/graph/use.go": "package graph\n\nimport \"example.com/removed\"\n\nfunc U() { removed.Legacy() }\n",
		})
		mod := modHeader("require example.com/removed v1.0.0\nreplace example.com/removed => ./local/removed\n")
		layout := archLayout
		layout.ExcludeTypeCheck = []string{"test", "local"}
		c := snibtest.Fixture(t, layout, mod, files)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/graph/use.go", 3, 8, snib.ID{
			Call:    "external",
			Finding: "import",
			Key:     "internal/graph/use.go:example.com/removed",
		})
	})

	t.Run("root package scope", func(t *testing.T) {
		files := map[string]string{
			"root.go": "package root\n\nimport _ \"net/http\"\n",
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		rootRule := snib.Invariant{
			Name:    "root-no-http",
			Claim:   "Root package does not import net/http.",
			Anchors: []snib.Anchor{snib.File("root.go")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "root", arch.Packages("."), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rootRule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "root.go", 3, 8, snib.ID{
			Call:    "root",
			Finding: "import",
			Key:     "root.go:net/http",
		})
	})

	t.Run("empty scope before and after Except fails with error", func(t *testing.T) {
		c := snibtest.Fixture(t, archLayout, modHeader(""), base)
		defer c.Close()

		beforeEmpty := snib.Invariant{
			Name:    "empty-before",
			Claim:   "Empty scope before Except must fail.",
			Anchors: []snib.Anchor{snib.Package("internal/graph")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("internal/doesnotexist"), arch.External("net/http"))
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, beforeEmpty), snibtest.Fails, 0)

		afterEmpty := snib.Invariant{
			Name:    "empty-after",
			Claim:   "Empty scope after Except must fail.",
			Anchors: []snib.Anchor{snib.Package("internal/graph")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("internal/graph").Except("internal/graph"), arch.External("net/http"))
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, afterEmpty), snibtest.Fails, 0)
	})
}

func TestForbidReferences(t *testing.T) {
	rule := snibtest.Rule(t, archFamily, "forbid-references")

	base := map[string]string{
		"internal/fs/store.go": "package fs\n\ntype Store struct{}\n\nfunc (*Store) Delete(string) {}\n",
		"internal/core/ok.go": `package core

type fakeOS struct{}

func (fakeOS) Remove(string) {}

func Remove(string) {}

func Safe() {
	os := fakeOS{}
	os.Remove("x")
	Remove("y")
}
`,
		"internal/core/ok_test.go": `package core

import (
	"os"
	"testing"
)

func TestAllowedInTest(t *testing.T) {
	_ = t
	_ = os.Remove("x")
}
`,
	}

	t.Run("control passes (shadowed package, local namesake, test file ignored)", func(t *testing.T) {
		c := snibtest.Fixture(t, archLayout, modHeader(""), base)
		defer c.Close()
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})

	t.Run("direct call, func value, method value, var, const", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/core/bad.go": `package core

import (
	"net/http"
	"os"
	"runtime"

	"` + testMod + `/internal/fs"
)

var pkgClient = http.DefaultClient

type Worker struct{}

func (w *Worker) Run(s *fs.Store) {
	_ = os.Remove("a")
	fn := os.Remove
	_ = fn
	mv := s.Delete
	_ = mv
	_ = runtime.GOOS
}
`,
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 5)
		snibtest.ExpectSite(t, res.Violations, "internal/core/bad.go", 11, 22, snib.ID{
			Call:    "forbidden",
			Finding: "reference",
			Key:     "internal/core/bad.go:<package>:net/http.DefaultClient",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/core/bad.go", 16, 9, snib.ID{
			Call:    "forbidden",
			Finding: "reference",
			Key:     "internal/core/bad.go:(*Worker).Run:os.Remove",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/core/bad.go", 17, 11, snib.ID{
			Call:    "forbidden",
			Finding: "reference",
			Key:     "internal/core/bad.go:(*Worker).Run:os.Remove",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/core/bad.go", 19, 10, snib.ID{
			Call:    "forbidden",
			Finding: "reference",
			Key:     "internal/core/bad.go:(*Worker).Run:(" + testMod + "/internal/fs.Store).Delete",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/core/bad.go", 21, 14, snib.ID{
			Call:    "forbidden",
			Finding: "reference",
			Key:     "internal/core/bad.go:(*Worker).Run:runtime.GOOS",
		})
	})

	t.Run("interface call matches interface method only, not concrete method", func(t *testing.T) {
		files := map[string]string{
			"internal/api/api.go": `package api

type Deleter interface {
	Delete(string)
}

type Concrete struct{}

func (*Concrete) Delete(string) {}
`,
			"internal/use/use.go": `package use

import "` + testMod + `/internal/api"

func ViaInterface(d api.Deleter) {
	d.Delete("x")
}
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		concreteRule := snib.Invariant{
			Name:    "forbid-concrete",
			Claim:   "Concrete Delete is not called directly.",
			Anchors: []snib.Anchor{snib.Package("internal/use")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref",
					arch.Packages("internal/use"),
					snib.Identity{Pkg: testMod + "/internal/api", Recv: "Concrete", Name: "Delete"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, concreteRule), snibtest.Passes, 0)

		ifaceRule := snib.Invariant{
			Name:    "forbid-iface",
			Claim:   "Interface Delete is not called.",
			Anchors: []snib.Anchor{snib.Package("internal/use")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref",
					arch.Packages("internal/use"),
					snib.Identity{Pkg: testMod + "/internal/api", Recv: "Deleter", Name: "Delete"})
			},
		}
		res := snib.Evaluate(c, ifaceRule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/use/use.go", 6, 4, snib.ID{
			Call:    "ref",
			Finding: "reference",
			Key:     "internal/use/use.go:ViaInterface:(" + testMod + "/internal/api.Deleter).Delete",
		})
	})

	t.Run("undeclared external and promoted method targets rejected as invalid_target", func(t *testing.T) {
		files := map[string]string{
			"internal/emb/emb.go": `package emb

type Base struct{}

func (Base) Ping() {}

type Outer struct{ Base }
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		undeclaredExt := snib.Invariant{
			Name:    "undeclared-ext",
			Claim:   "Undeclared external symbol fails target validation.",
			Anchors: []snib.Anchor{snib.Package("internal/emb")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref", arch.Packages("internal/emb"),
					snib.Identity{Pkg: "os", Name: "NoSuchFunction"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, undeclaredExt), snibtest.UndeclaredTarget, 1)

		promoted := snib.Invariant{
			Name:    "promoted-method",
			Claim:   "Promoted method target is rejected.",
			Anchors: []snib.Anchor{snib.Package("internal/emb")},
			Check: func(r *snib.Run) {
				arch.ForbidReferences(r, "ref", arch.Packages("internal/emb"),
					snib.Identity{Pkg: testMod + "/internal/emb", Recv: "Outer", Name: "Ping"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, promoted), snibtest.PromotedTarget, 1)
	})
}

func TestRequireImports(t *testing.T) {
	rule := snibtest.Rule(t, archFamily, "require-imports")

	base := map[string]string{
		"internal/reg/reg.go":         "package reg\n",
		"internal/plugins/alpha/a.go": "package alpha\n\nimport _ \"" + testMod + "/internal/reg\"\n",
		"internal/plugins/alpha/z.go": "package alpha\n",
	}

	t.Run("control passes", func(t *testing.T) {
		c := snibtest.Fixture(t, archLayout, modHeader(""), base)
		defer c.Close()
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})

	t.Run("missing import reported at package clause of first file by name", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/plugins/beta/z.go": "package beta\n",
			"internal/plugins/beta/a.go": "package beta\n",
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/plugins/beta/a.go", 1, 1, snib.ID{
			Call:    "register",
			Finding: "no_import",
			Key:     "internal/plugins/beta",
		})
	})

	t.Run("unresolvable target fails with error", func(t *testing.T) {
		c := snibtest.Fixture(t, archLayout, modHeader(""), base)
		defer c.Close()
		bad := snib.Invariant{
			Name:    "bad-req",
			Claim:   "Missing target fails.",
			Anchors: []snib.Anchor{snib.Package("internal/plugins/alpha")},
			Check: func(r *snib.Run) {
				arch.RequireImports(r, "req", arch.Packages("internal/plugins/..."), arch.External("example.com/no/such/pkg"))
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, bad), snibtest.Fails, 0)
	})
}

func TestRequireCalls(t *testing.T) {
	rule := snibtest.Rule(t, archFamily, "require-calls")

	base := map[string]string{
		"internal/shared/shared.go": "package shared\n\nfunc Capture() int { return 1 }\n",
		"internal/gate/gates.go": `package gate

import "` + testMod + `/internal/shared"

func GateA() {
	shared.Capture()
}

func GateB() {
	_ = shared.Capture()
}
`,
	}

	t.Run("control passes (including ignored return value)", func(t *testing.T) {
		c := snibtest.Fixture(t, archLayout, modHeader(""), base)
		defer c.Close()
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})

	t.Run("missing call in one gate", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/gate/gates.go": `package gate

import "` + testMod + `/internal/shared"

func GateA() {
	shared.Capture()
}

func GateB() {
}
`,
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/gate/gates.go", 9, 1, snib.ID{
			Call:    "capture",
			Finding: "no_call",
			Key:     "internal/gate/gates.go:GateB",
		})
	})

	t.Run("shadowed namesake and value use alone fail", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/gate/gates.go": `package gate

import "` + testMod + `/internal/shared"

type fake struct{}

func (fake) Capture() {}

func GateA() {
	shared := fake{}
	shared.Capture()
}

func GateB() {
	fn := shared.Capture
	_ = fn
}
`,
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 2)
		snibtest.ExpectSite(t, res.Violations, "internal/gate/gates.go", 9, 1, snib.ID{
			Call:    "capture",
			Finding: "no_call",
			Key:     "internal/gate/gates.go:GateA",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/gate/gates.go", 14, 1, snib.ID{
			Call:    "capture",
			Finding: "no_call",
			Key:     "internal/gate/gates.go:GateB",
		})
	})

	t.Run("non-func target rejected as invalid_target", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/shared/shared.go": "package shared\n\nvar Capture = func() int { return 1 }\n",
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.UndeclaredTarget, 1)
	})

	t.Run("interface call matches interface method only, not concrete method", func(t *testing.T) {
		files := map[string]string{
			"internal/api/api.go": `package api

type Runner interface {
	Run()
}

type Impl struct{}

func (*Impl) Run() {}

func CallViaIface(r Runner) {
	r.Run()
}
`,
		}
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()

		ifaceRule := snib.Invariant{
			Name:    "req-iface",
			Claim:   "CallViaIface calls Runner.Run.",
			Anchors: []snib.Anchor{snib.Func("internal/api", "CallViaIface")},
			Check: func(r *snib.Run) {
				arch.RequireCalls(r, "call",
					[]snib.Identity{{Pkg: testMod + "/internal/api", Name: "CallViaIface"}},
					snib.Identity{Pkg: testMod + "/internal/api", Recv: "Runner", Name: "Run"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, ifaceRule), snibtest.Passes, 0)

		concreteRule := snib.Invariant{
			Name:    "req-concrete",
			Claim:   "CallViaIface calls Impl.Run.",
			Anchors: []snib.Anchor{snib.Func("internal/api", "CallViaIface")},
			Check: func(r *snib.Run) {
				arch.RequireCalls(r, "call",
					[]snib.Identity{{Pkg: testMod + "/internal/api", Name: "CallViaIface"}},
					snib.Identity{Pkg: testMod + "/internal/api", Recv: "Impl", Name: "Run"})
			},
		}
		res := snib.Evaluate(c, concreteRule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/api/api.go", 11, 1, snib.ID{
			Call:    "call",
			Finding: "no_call",
			Key:     "internal/api/api.go:CallViaIface",
		})
	})
}

func TestExclusiveOwner(t *testing.T) {
	rule := snibtest.Rule(t, archFamily, "exclusive-owner")

	base := map[string]string{
		"internal/runner/run.go": `package runner

import cmd "os/exec"

func Run() {
	_ = cmd.Command("true")
}

type fakeExec struct{}

func (fakeExec) Command(string) {}

func Shadow() {
	exec := fakeExec{}
	exec.Command("x")
}
`,
		"internal/owned/owned.go": `package owned

import "os/exec"

func Wrap() {
	_ = exec.Command("true")
}
`,
	}

	t.Run("control passes with Bare leaving owners in force", func(t *testing.T) {
		c := snibtest.Fixture(t, archLayout, modHeader(""), base)
		defer c.Close()
		// Bare clears rule.Exempt (which referenced internal/legacy/old.go)
		// while keeping Func and Pkg owners in force!
		res := snib.Evaluate(c, snibtest.Bare(rule))
		snibtest.Expect(t, res, snibtest.Passes, 0)
	})

	t.Run("helper in same package, alias, value use, and subpackage of Pkg owner violate", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/runner/helper.go": `package runner

import ex "os/exec"

func helper() {
	_ = ex.Command("ls")
	fn := ex.Command
	_ = fn
}
`,
			"internal/owned/sub/sub.go": `package sub

import "os/exec"

func Escape() {
	_ = exec.Command("ls")
}
`,
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, snibtest.Bare(rule))
		snibtest.Expect(t, res, snibtest.Violates, 3)
		snibtest.ExpectSite(t, res.Violations, "internal/runner/helper.go", 6, 9, snib.ID{
			Call:    "exec",
			Finding: "reference",
			Key:     "internal/runner/helper.go:helper:os/exec.Command",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/runner/helper.go", 7, 11, snib.ID{
			Call:    "exec",
			Finding: "reference",
			Key:     "internal/runner/helper.go:helper:os/exec.Command",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/owned/sub/sub.go", 6, 11, snib.ID{
			Call:    "exec",
			Finding: "reference",
			Key:     "internal/owned/sub/sub.go:Escape:os/exec.Command",
		})
	})

	t.Run("unused owner is stale_exemption", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/owned/owned.go": "package owned\n\nfunc Wrap() {}\n",
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, snibtest.Bare(rule))
		snibtest.Expect(t, res, snibtest.StaleExemption, 0)
		if len(res.StaleExemptions) != 1 || res.StaleExemptions[0] != (snib.ID{Call: "exec", Finding: "owner", Key: "internal/owned"}) {
			t.Fatalf("StaleExemptions = %+v, want [exec/owner:internal/owned]", res.StaleExemptions)
		}
	})
}

func TestConstructionBoundary(t *testing.T) {
	rule := snibtest.Rule(t, archFamily, "construction-boundary")

	base := map[string]string{
		"internal/reg/reg.go": `package reg

type Registry struct{ ID int }

type Alias = Registry

func NewRegistry() *Registry {
	a := Registry{}
	b := &Registry{}
	c := []Registry{{}}
	d := new(Registry)
	var e Registry
	_, _, _, _, _ = a, b, c, d, e
	return &Registry{ID: 1}
}
`,
		"internal/other/other.go": `package other

import "` + testMod + `/internal/reg"

type Registry struct{}

func new(int) int { return 0 }

func Safe(existing reg.Registry) {
	_ = Registry{}
	_ = new(1)
	var p *reg.Registry
	var copy reg.Registry = existing
	var empty []reg.Registry = []reg.Registry{}
	_, _, _ = p, copy, empty
}
`,
	}

	t.Run("control passes (all forms inside owner; shadowed new, unrelated namesake, pointer var, initialized var outside)", func(t *testing.T) {
		c := snibtest.Fixture(t, archLayout, modHeader(""), base)
		defer c.Close()
		snibtest.Expect(t, snib.Evaluate(c, snibtest.Bare(rule)), snibtest.Passes, 0)
	})

	t.Run("all construction forms outside owner including type alias", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/bad/bad.go": `package bad

import "` + testMod + `/internal/reg"

var pkgReg reg.Registry

func Bad() {
	_ = reg.Registry{}
	_ = &reg.Registry{}
	_ = []reg.Registry{{}}
	_ = []*reg.Registry{{}}
	_ = map[string]reg.Registry{"k": {}}
	_ = new(reg.Registry)
	var x reg.Registry
	_ = reg.Alias{}
	_ = new(reg.Alias)
	var y reg.Alias
	_, _ = x, y
}
`,
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, snibtest.Bare(rule))
		snibtest.Expect(t, res, snibtest.Violates, 11)
		pkgID := snib.ID{
			Call:    "ctor",
			Finding: "construction",
			Key:     "internal/bad/bad.go:<package>:" + testMod + "/internal/reg.Registry",
		}
		wantID := snib.ID{
			Call:    "ctor",
			Finding: "construction",
			Key:     "internal/bad/bad.go:Bad:" + testMod + "/internal/reg.Registry",
		}
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 5, 5, pkgID)
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 8, 6, wantID)
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 9, 7, wantID)
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 10, 21, wantID)
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 11, 22, wantID)
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 12, 35, wantID)
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 13, 6, wantID)
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 14, 6, wantID)
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 15, 6, wantID)
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 16, 6, wantID)
		snibtest.ExpectSite(t, res.Violations, "internal/bad/bad.go", 17, 6, wantID)
	})

	t.Run("unused construction owner is stale_exemption", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/reg/reg.go": `package reg

type Registry struct{ ID int }

func NewRegistry() *Registry { return nil }
`,
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, snibtest.Bare(rule))
		snibtest.Expect(t, res, snibtest.StaleExemption, 0)
	})
}

func TestPrecedes(t *testing.T) {
	rule := snibtest.Rule(t, archFamily, "precedes")

	base := map[string]string{
		"internal/admit/admit.go": `package admit

func Validate() {}
func Record()   {}

func Admit() {
	Validate()
	Record()
	Validate()
}

type Service struct{}

func (s *Service) Handle() {
	Validate()
	Record()
}
`,
	}

	t.Run("control passes (including repeated call and method context)", func(t *testing.T) {
		c := snibtest.Fixture(t, archLayout, modHeader(""), base)
		defer c.Close()
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
	})

	t.Run("reversed calls report out_of_order", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/admit/admit.go": `package admit

func Validate() {}
func Record()   {}

func Admit() {
	Record()
	Validate()
}

type Service struct{}

func (s *Service) Handle() {
	Record()
	Validate()
}
`,
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 2)
		snibtest.ExpectSite(t, res.Violations, "internal/admit/admit.go", 6, 1, snib.ID{
			Call:    "order",
			Finding: "out_of_order",
			Key:     "internal/admit/admit.go:Admit",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/admit/admit.go", 13, 1, snib.ID{
			Call:    "order",
			Finding: "out_of_order",
			Key:     "internal/admit/admit.go:(*Service).Handle",
		})
	})

	t.Run("omitted calls and split across two functions", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/admit/admit.go": `package admit

func Validate() {}
func Record()   {}

func Admit() {
	Validate()
}

type Service struct{}

func (s *Service) Handle() {
	Record()
}
`,
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 2)
		snibtest.ExpectSite(t, res.Violations, "internal/admit/admit.go", 6, 1, snib.ID{
			Call:    "order",
			Finding: "no_second",
			Key:     "internal/admit/admit.go:Admit",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/admit/admit.go", 12, 1, snib.ID{
			Call:    "order",
			Finding: "no_first",
			Key:     "internal/admit/admit.go:(*Service).Handle",
		})
	})

	t.Run("missing both reports no_first and no_second", func(t *testing.T) {
		files := snibtest.With(base, map[string]string{
			"internal/admit/admit.go": `package admit

func Validate() {}
func Record()   {}

func Admit() {}

type Service struct{}

func (s *Service) Handle() {
	Validate()
	Record()
}
`,
		})
		c := snibtest.Fixture(t, archLayout, modHeader(""), files)
		defer c.Close()
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 2)
		snibtest.ExpectSite(t, res.Violations, "internal/admit/admit.go", 6, 1, snib.ID{
			Call:    "order",
			Finding: "no_first",
			Key:     "internal/admit/admit.go:Admit",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/admit/admit.go", 6, 1, snib.ID{
			Call:    "order",
			Finding: "no_second",
			Key:     "internal/admit/admit.go:Admit",
		})
	})
}

func TestBuildContextsAndUnexamined(t *testing.T) {
	platformFiles := map[string]string{
		"internal/plat/common.go": `package plat

import "os"

func Common() {
	_ = os.Getenv("X")
}
`,
		"internal/plat/plat_linux.go": `//go:build linux

package plat

import "os"

func LinuxOwned() {
	_ = os.Remove("linux-owned")
}

func LinuxBad() {
	_ = os.Remove("linux-bad")
}
`,
		"internal/plat/plat_darwin.go": `//go:build darwin

package plat

import "os"

func DarwinBad() {
	_ = os.Remove("darwin-bad")
}
`,
	}

	t.Run("linux and darwin contexts report violations in each and owner used in one context is not stale", func(t *testing.T) {
		layout := snib.Layout{
			GoRoots:     []string{"."},
			SourceRoots: []string{"."},
			Contexts: []snib.BuildContext{
				{GOOS: "linux", GOARCH: "amd64"},
				{GOOS: "darwin", GOARCH: "arm64"},
			},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), platformFiles)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "plat-owner",
			Claim:   "Only LinuxOwned may call os.Remove across Linux and Darwin.",
			Anchors: []snib.Anchor{snib.Package("internal/plat")},
			Check: func(r *snib.Run) {
				arch.ExclusiveOwner(r, "rm",
					arch.Packages("internal/plat"),
					[]snib.Identity{{Pkg: "os", Name: "Remove"}},
					arch.Func(snib.Identity{Pkg: testMod + "/internal/plat", Name: "LinuxOwned"}, "Linux-only cleanup."),
				)
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Violates, 2)
		if len(res.StaleExemptions) != 0 {
			t.Fatalf("expected LinuxOwned not to be stale, got %+v", res.StaleExemptions)
		}
		if len(res.Unexamined) != 0 {
			t.Fatalf("expected no unexamined files, got %v", res.Unexamined)
		}
		snibtest.ExpectSite(t, res.Violations, "internal/plat/plat_linux.go", 12, 9, snib.ID{
			Call:    "rm",
			Finding: "reference",
			Key:     "internal/plat/plat_linux.go:LinuxBad:os.Remove",
		})
		snibtest.ExpectSite(t, res.Violations, "internal/plat/plat_darwin.go", 8, 9, snib.ID{
			Call:    "rm",
			Finding: "reference",
			Key:     "internal/plat/plat_darwin.go:DarwinBad:os.Remove",
		})
	})

	t.Run("single context fails with error naming unexamined file", func(t *testing.T) {
		layout := snib.Layout{
			GoRoots:     []string{"."},
			SourceRoots: []string{"."},
			Contexts:    []snib.BuildContext{{GOOS: "linux", GOARCH: "amd64"}},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), platformFiles)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "plat-single",
			Claim:   "Unexamined files fail closed.",
			Anchors: []snib.Anchor{snib.Package("internal/plat")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("internal/plat"), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Fails, 0)
		if !strings.Contains(res.Err.Error(), "internal/plat/plat_darwin.go") {
			t.Fatalf("Err = %q, want mention of internal/plat/plat_darwin.go", res.Err)
		}
		if len(res.Unexamined) != 1 || res.Unexamined[0] != "internal/plat/plat_darwin.go" {
			t.Fatalf("Unexamined = %v, want [internal/plat/plat_darwin.go]", res.Unexamined)
		}
	})

	t.Run("unexamined file listed in Layout.Unexamined passes", func(t *testing.T) {
		layout := snib.Layout{
			GoRoots:     []string{"."},
			SourceRoots: []string{"."},
			Contexts:    []snib.BuildContext{{GOOS: "linux", GOARCH: "amd64"}},
			Unexamined: []snib.UnexaminedFile{{
				File:   "internal/plat/plat_darwin.go",
				Reason: "Checked only under Linux in this fixture.",
			}},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), platformFiles)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "plat-unexamined-ok",
			Claim:   "Listed unexamined file passes.",
			Anchors: []snib.Anchor{snib.Package("internal/plat")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("internal/plat"), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Passes, 0)
		if len(res.Unexamined) != 1 || res.Unexamined[0] != "internal/plat/plat_darwin.go" {
			t.Fatalf("Unexamined = %v, want [internal/plat/plat_darwin.go]", res.Unexamined)
		}
	})

	t.Run("Layout.Unexamined entry for compiled file is stale_exemption", func(t *testing.T) {
		layout := snib.Layout{
			GoRoots:     []string{"."},
			SourceRoots: []string{"."},
			Contexts: []snib.BuildContext{
				{GOOS: "linux", GOARCH: "amd64"},
				{GOOS: "darwin", GOARCH: "arm64"},
			},
			Unexamined: []snib.UnexaminedFile{{
				File:   "internal/plat/plat_darwin.go",
				Reason: "Now compiled by darwin context.",
			}},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), platformFiles)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "plat-unexamined-stale",
			Claim:   "Compiled file in Layout.Unexamined is stale.",
			Anchors: []snib.Anchor{snib.Package("internal/plat")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("internal/plat"), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.StaleExemption, 0)
		if len(res.StaleExemptions) != 1 || res.StaleExemptions[0] != (snib.ID{Call: "imp", Finding: "unexamined", Key: "internal/plat/plat_darwin.go"}) {
			t.Fatalf("StaleExemptions = %+v, want [imp/unexamined:internal/plat/plat_darwin.go]", res.StaleExemptions)
		}
	})

	t.Run("cgo-tagged file with explicit context (cgo off) is unexamined on every host", func(t *testing.T) {
		files := map[string]string{
			"internal/c/base.go": "package c\n\nfunc Base() {}\n",
			"internal/c/cgo.go":  "//go:build cgo\n\npackage c\n\nfunc WithCgo() {}\n",
		}
		layout := snib.Layout{
			GoRoots:     []string{"."},
			SourceRoots: []string{"."},
			// Explicit context defaults to Cgo: false on every host.
			Contexts: []snib.BuildContext{{}},
		}
		c := snibtest.Fixture(t, layout, modHeader(""), files)
		defer c.Close()

		rule := snib.Invariant{
			Name:    "cgo-unexamined",
			Claim:   "Cgo-tagged file is unexamined when explicit context has cgo off.",
			Anchors: []snib.Anchor{snib.Package("internal/c")},
			Check: func(r *snib.Run) {
				arch.ForbidImports(r, "imp", arch.Packages("internal/c"), arch.External("net/http"))
			},
		}
		res := snib.Evaluate(c, rule)
		snibtest.Expect(t, res, snibtest.Fails, 0)
		if !strings.Contains(res.Err.Error(), "internal/c/cgo.go") {
			t.Fatalf("Err = %q, want mention of internal/c/cgo.go", res.Err)
		}
		if len(res.Unexamined) != 1 || res.Unexamined[0] != "internal/c/cgo.go" {
			t.Fatalf("Unexamined = %v, want [internal/c/cgo.go]", res.Unexamined)
		}
	})
}
