package snib_test

import (
	"go/ast"
	"strings"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func TestProbeShapesOnReferences(t *testing.T) {
	t.Parallel()

	yamlPkg := "package yaml\n\nfunc Load() {}\n"
	osExit := snib.Identity{Pkg: "os", Name: "Exit"}
	yamlLoad := snib.Identity{Pkg: "example.com/fixture/internal/yaml.v3", Name: "Load"}

	cases := map[string]struct {
		files   map[string]string
		want    snibtest.Outcome
		sites   []snib.Finding
		wantUse snib.RefUse
	}{
		"direct qualified call": {
			files: map[string]string{
				"internal/a/real.go": "package a\n\nimport \"os\"\n\nfunc real() { os.Exit(1) }\n",
			},
			want: snibtest.Violates,
			sites: []snib.Finding{
				{Call: "refs", Name: "forbidden", File: "internal/a/real.go", Line: 5, Column: 18, Key: "internal/a/real.go:real"},
			},
			wantUse: snib.RefCall,
		},
		"shadowed import qualifier": {
			files: map[string]string{
				"internal/a/shadow.go": "package a\n\nimport \"os\"\n\nvar _ = os.Args\n\ntype fake struct{}\n\nfunc (fake) Exit(int) {}\n\nfunc shadow() { os := fake{}; os.Exit(1) }\n",
			},
			want: snibtest.Passes,
		},
		"dot-imported call": {
			files: map[string]string{
				"internal/a/dot.go": "package a\n\nimport . \"os\"\n\nfunc dot() { Exit(1) }\n",
			},
			want: snibtest.Violates,
			sites: []snib.Finding{
				{Call: "refs", Name: "forbidden", File: "internal/a/dot.go", Line: 5, Column: 14, Key: "internal/a/dot.go:dot"},
			},
			wantUse: snib.RefCall,
		},
		"versioned import path": {
			files: map[string]string{
				"internal/yaml.v3/y.go": yamlPkg,
				"internal/a/ver.go":     "package a\n\nimport \"example.com/fixture/internal/yaml.v3\"\n\nfunc ver() { yaml.Load() }\n",
			},
			want: snibtest.Violates,
			sites: []snib.Finding{
				{Call: "refs", Name: "forbidden", File: "internal/a/ver.go", Line: 5, Column: 19, Key: "internal/a/ver.go:ver"},
			},
			wantUse: snib.RefCall,
		},
		"function value": {
			files: map[string]string{
				"internal/a/val.go": "package a\n\nimport \"os\"\n\nfunc val() { f := os.Exit; f(1) }\n",
			},
			want: snibtest.Violates,
			sites: []snib.Finding{
				{Call: "refs", Name: "forbidden", File: "internal/a/val.go", Line: 5, Column: 22, Key: "internal/a/val.go:val"},
			},
			wantUse: snib.RefValue,
		},
		"aliased import": {
			files: map[string]string{
				"internal/a/alias.go": "package a\n\nimport quit \"os\"\n\nfunc alias() { quit.Exit(1) }\n",
			},
			want: snibtest.Violates,
			sites: []snib.Finding{
				{Call: "refs", Name: "forbidden", File: "internal/a/alias.go", Line: 5, Column: 21, Key: "internal/a/alias.go:alias"},
			},
			wantUse: snib.RefCall,
		},
	}

	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			corpus := snibtest.Fixture(t, rootLayout, "", tc.files)
			defer corpus.Close()

			for _, mode := range []string{"RefsTo", "References"} {
				mode := mode
				t.Run(mode, func(t *testing.T) {
					var gotUses []snib.RefUse
					rule := snib.Invariant{
						Name:    "probe-refs-" + mode,
						Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
						Anchors: []snib.Anchor{snib.Package("internal/a")},
						Check: func(r *snib.Run) {
							for _, f := range r.GoFiles(snib.Production, "internal/a") {
								report := func(ref snib.Reference) {
									if ref.Object == osExit || ref.Object == yamlLoad {
										gotUses = append(gotUses, ref.Use)
										r.ReportAt(ref.Pos, snib.ID{Call: "refs", Finding: "forbidden", Key: f.Site(ref.Pos)}, "forbidden reference %s (%s)", ref.Object, ref.Use)
									}
								}
								if mode == "RefsTo" {
									target := osExit
									if _, ok := tc.files["internal/yaml.v3/y.go"]; ok {
										target = yamlLoad
									}
									r.RefsTo(f, f.Syntax(), report, target)
								} else {
									r.ReferencesForTest(f, f.Syntax(), report)
								}
							}
						},
					}
					res := snib.Evaluate(corpus, rule)
					snibtest.Expect(t, res, tc.want, len(tc.sites))
					if len(tc.sites) > 0 {
						snibtest.ExpectSites(t, res.Violations, tc.sites)
						if len(gotUses) != 1 || gotUses[0] != tc.wantUse {
							t.Fatalf("got uses %v, want [%v]", gotUses, tc.wantUse)
						}
					}
				})
			}
		})
	}
}

func TestRefsToKindsAndValidation(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"internal/dep/dep.go": `package dep

const Tag = "v1"

var Hook = func(int) {}

type Thing int

func (Thing) Ping() {}

func Generic[T any](v T) T { return v }
`,
		"internal/use/use.go": `package use

import d "example.com/fixture/internal/dep"

func run() {
	_ = d.Tag
	d.Hook(1)
	x := d.Thing(2)
	x.Ping()
	mv := x.Ping
	mv()
	me := d.Thing.Ping
	me(x)
	_ = d.Generic[d.Thing](x)
	gf := d.Generic[d.Thing]
	_ = gf(x)
}
`,
	}

	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()

	depPkg := "example.com/fixture/internal/dep"
	idTag := snib.Identity{Pkg: depPkg, Name: "Tag"}
	idHook := snib.Identity{Pkg: depPkg, Name: "Hook"}
	idThing := snib.Identity{Pkg: depPkg, Name: "Thing"}
	idPing := snib.Identity{Pkg: depPkg, Recv: "Thing", Name: "Ping"}
	idGeneric := snib.Identity{Pkg: depPkg, Name: "Generic"}

	t.Run("all declaration kinds and uses", func(t *testing.T) {
		type seenRef struct {
			obj  snib.Identity
			kind snib.ObjectKind
			use  snib.RefUse
		}
		var got []seenRef
		rule := snib.Invariant{
			Name:    "refs-to-kinds",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/use", "run")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/use/use.go")
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					got = append(got, seenRef{obj: ref.Object, kind: ref.ObjKind, use: ref.Use})
				}, idTag, idHook, idThing, idPing, idGeneric)
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)

		want := []seenRef{
			{idTag, snib.ObjConst, snib.RefValue},
			{idHook, snib.ObjVar, snib.RefValue},
			{idThing, snib.ObjType, snib.RefValue},
			{idPing, snib.ObjMethod, snib.RefCall},
			{idPing, snib.ObjMethod, snib.RefValue},
			{idPing, snib.ObjMethod, snib.RefValue},
			{idThing, snib.ObjType, snib.RefValue},
			{idGeneric, snib.ObjFunc, snib.RefCall},
			{idThing, snib.ObjType, snib.RefValue},
			{idGeneric, snib.ObjFunc, snib.RefValue},
			{idThing, snib.ObjType, snib.RefValue},
		}
		if len(got) != len(want) {
			t.Fatalf("got %d refs:\n%+v\nwant %d:\n%+v", len(got), got, len(want), want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("ref[%d] = %+v, want %+v", i, got[i], want[i])
			}
		}
	})

	t.Run("empty target list aborts", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "empty-targets",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/use", "run")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/use/use.go")
				r.RefsTo(f, f.Syntax(), func(snib.Reference) {})
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Fails, 0)
	})

	t.Run("target with empty name aborts", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "empty-target-name",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/use", "run")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/use/use.go")
				r.RefsTo(f, f.Syntax(), func(snib.Reference) {}, snib.Identity{Pkg: "os"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Fails, 0)
	})
}

func TestRefsToNameFilterOnCgoTypedFile(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"internal/other/t.go": "package other\n\ntype T struct{}\nfunc (T) G() {}\n",
		"internal/cgoerr/c.go": `package cgoerr

/*
#include <stdlib.h>
*/
import "C"

import "os"

func use() {
	v := C.malloc(1)
	v.G()
	_ = os.Args
}
`,
	}

	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()

	t.Run("unrelated cgo error does not fail rule asking for os.Exit", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "cgo-no-exit",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/cgoerr", "use")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/cgoerr/c.go")
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					r.ReportAt(ref.Pos, snib.ID{Call: "refs", Finding: "os_exit", Key: f.Site(ref.Pos)}, "os.Exit")
				}, snib.Identity{Pkg: "os", Name: "Exit"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)
	})

	t.Run("cgo error with matching name fails as unresolved", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "cgo-matching-name",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/cgoerr", "use")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/cgoerr/c.go")
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					r.ReportAt(ref.Pos, snib.ID{Call: "refs", Finding: "g_call", Key: f.Site(ref.Pos)}, "G")
				}, snib.Identity{Pkg: "example.com/fixture/internal/other", Recv: "T", Name: "G"})
			},
		}
		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.Unresolved, 1)
		snibtest.ExpectSite(t, res.Unresolved, "internal/cgoerr/c.go", 12, 4, snib.ID{})
		if res.Unresolved[0].Reason != snib.ReasonCgoTypeError {
			t.Fatalf("reason = %v, want ReasonCgoTypeError", res.Unresolved[0].Reason)
		}
	})
}

func TestRefsToEvidenceFirstOnUntypedFiles(t *testing.T) {
	t.Parallel()

	t.Run("non-matching names and non-target selectors do not escalate", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"internal/a/a_test.go": `package a

import (
	"fmt"
	"testing"
)

type local struct{}

func (local) Exit(int) {}

func TestClean(t *testing.T) {
	t.Helper()
	_ = fmt.Sprint("hi")
	var l local
	l.Exit(1)
}
`,
		}
		corpus := snibtest.Fixture(t, rootLayout, "", files)
		defer corpus.Close()

		rule := snib.Invariant{
			Name:    "test-no-exit",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/a", "Ok")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/a/a_test.go")
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					r.ReportAt(ref.Pos, snib.ID{Call: "refs", Finding: "os_exit", Key: f.Site(ref.Pos)}, "os.Exit")
				}, snib.Identity{Pkg: "os", Name: "Exit"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)
		if stats := corpus.Stats(); stats.TypeChecks != 0 || stats.OnDemandUnits != 0 || stats.OnDemandChecks != 0 {
			t.Fatalf("expected zero type-checking, got stats = %+v", stats)
		}
	})

	t.Run("shadowed qualifier in test file escalates on demand and resolves accurately", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"internal/a/a_test.go": `package a

import (
	"os"
	"testing"
)

type fake struct{}

func (fake) Exit(int) {}

var _ = os.Args

func TestShadowed(t *testing.T) {
	_ = t
	os := fake{}
	os.Exit(1)
}
`,
		}
		corpus := snibtest.Fixture(t, rootLayout, "", files)
		defer corpus.Close()

		rule := snib.Invariant{
			Name:    "test-shadowed-exit",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/a", "Ok")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/a/a_test.go")
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					r.ReportAt(ref.Pos, snib.ID{Call: "refs", Finding: "os_exit", Key: f.Site(ref.Pos)}, "os.Exit")
				}, snib.Identity{Pkg: "os", Name: "Exit"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)
		if stats := corpus.Stats(); stats.TypeChecks != 1 || stats.OnDemandUnits != 1 || stats.OnDemandChecks != 1 {
			t.Fatalf("expected one on-demand check, got stats = %+v", stats)
		}
	})

	t.Run("method target in test file escalates on demand and finds method call", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"internal/a/a_test.go": `package a

import (
	"os"
	"testing"
)

func TestSync(t *testing.T) {
	_ = t
	var f *os.File
	_ = f.Sync()
}
`,
		}
		corpus := snibtest.Fixture(t, rootLayout, "", files)
		defer corpus.Close()

		fileSync := snib.Identity{Pkg: "os", Recv: "File", Name: "Sync"}
		rule := snib.Invariant{
			Name:    "test-file-sync",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/a", "Ok")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/a/a_test.go")
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					r.ReportAt(ref.Pos, snib.ID{Call: "refs", Finding: "file_sync", Key: f.Site(ref.Pos)}, "file.Sync")
				}, fileSync)
			},
		}
		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/a/a_test.go", 11, 8, snib.ID{Call: "refs", Finding: "file_sync", Key: "internal/a/a_test.go:TestSync"})
		if stats := corpus.Stats(); stats.OnDemandUnits != 1 {
			t.Fatalf("expected OnDemandUnits=1, got stats = %+v", stats)
		}
	})

	t.Run("excluded file with shadowed qualifier fails unresolved and exemption does not hide it", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": "package a\n\nfunc Ok() {}\n",
			"test/ex/ex.go": `package ex

import "os"

type fake struct{}

func (fake) Exit(int) {}

var _ = os.Args

func shadowed() {
	os := fake{}
	os.Exit(1)
}
`,
		}
		corpus := snibtest.Fixture(t, rootLayout, "", files)
		defer corpus.Close()

		rule := snib.Invariant{
			Name:    "excluded-shadowed",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/a", "Ok")},
			Exempt:  []snib.Exemption{{Call: "refs", Finding: "os_exit", Key: "test/ex/ex.go:shadowed", Reason: "must not hide unresolved"}},
			Check: func(r *snib.Run) {
				f := r.GoFile("test/ex/ex.go")
				_ = r.Exempt(snib.ID{Call: "refs", Finding: "os_exit", Key: "test/ex/ex.go:shadowed"})
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					r.ReportAt(ref.Pos, snib.ID{Call: "refs", Finding: "os_exit", Key: f.Site(ref.Pos)}, "os.Exit")
				}, snib.Identity{Pkg: "os", Name: "Exit"})
			},
		}
		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.Unresolved, 1)
		snibtest.ExpectSite(t, res.Unresolved, "test/ex/ex.go", 13, 5, snib.ID{})
		if res.Unresolved[0].Reason != snib.ReasonShadowedQualifier {
			t.Fatalf("reason = %v, want ReasonShadowedQualifier", res.Unresolved[0].Reason)
		}
		if stats := corpus.Stats(); stats.TypeChecks != 0 || stats.OnDemandUnits != 0 {
			t.Fatalf("excluded file must not escalate, got stats = %+v", stats)
		}
	})
}

func TestPackageRefs(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"internal/a/a.go": `package a

import (
	quit "os"
)

func useAlias() {
	_ = quit.Args
	quit.Exit(1)
}
`,
		"internal/a/dot.go": `package a

import . "os"

func useDot() {
	Exit(2)
}
`,
		"internal/a/a_test.go": `package a

import "testing"

func TestNoOS(t *testing.T) {
	t.Helper()
}
`,
		"internal/cgo/c.go": `package cgo

/*
#include <stdlib.h>
*/
import "C"

import "os"

func useCgo() {
	v := C.malloc(1)
	v.G()
	os.Exit(1)
}
`,
	}

	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()

	t.Run("empty pkg aborts", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "empty-pkg",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Package("internal/a")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/a/a.go")
				r.PackageRefs(f, f.Syntax(), "", func(snib.Reference) {})
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Fails, 0)
	})

	t.Run("non-importing untyped test file skips without escalating", func(t *testing.T) {
		c := snibtest.Fixture(t, rootLayout, "", map[string]string{
			"internal/a/a.go":      "package a\n\nfunc Ok() {}\n",
			"internal/a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestNoOS(t *testing.T) { t.Helper() }\n",
		})
		defer c.Close()

		rule := snib.Invariant{
			Name:    "pkg-refs-skip-untyped",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/a", "Ok")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/a/a_test.go")
				r.PackageRefs(f, f.Syntax(), "os", func(ref snib.Reference) {
					r.ReportAt(ref.Pos, snib.ID{Call: "pkg_refs", Finding: "os_ref", Key: f.Site(ref.Pos)}, "os ref %s", ref.Object)
				})
			},
		}
		snibtest.Expect(t, snib.Evaluate(c, rule), snibtest.Passes, 0)
		if stats := c.Stats(); stats.TypeChecks != 0 || stats.OnDemandUnits != 0 {
			t.Fatalf("non-importing test file should not escalate, got stats = %+v", stats)
		}
	})

	t.Run("finds aliased and dot-imported package references", func(t *testing.T) {
		var got []snib.Identity
		rule := snib.Invariant{
			Name:    "pkg-refs-os",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Package("internal/a")},
			Check: func(r *snib.Run) {
				for _, f := range r.GoFiles(snib.Production, "internal/a") {
					r.PackageRefs(f, f.Syntax(), "os", func(ref snib.Reference) {
						got = append(got, ref.Object)
						r.ReportAt(ref.Pos, snib.ID{Call: "pkg_refs", Finding: "os_ref", Key: f.Site(ref.Pos)}, "os ref %s", ref.Object)
					})
				}
			},
		}
		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.Violates, 3)
		snibtest.ExpectSites(t, res.Violations, []snib.Finding{
			{Call: "pkg_refs", Name: "os_ref", File: "internal/a/a.go", Line: 8, Column: 11, Key: "internal/a/a.go:useAlias"},
			{Call: "pkg_refs", Name: "os_ref", File: "internal/a/a.go", Line: 9, Column: 7, Key: "internal/a/a.go:useAlias"},
			{Call: "pkg_refs", Name: "os_ref", File: "internal/a/dot.go", Line: 6, Column: 2, Key: "internal/a/dot.go:useDot"},
		})
		if len(got) != 3 {
			t.Fatalf("got %v, want 3 refs", got)
		}
	})

	t.Run("cgo file importing os ignores unrelated v.G() error", func(t *testing.T) {
		rule := snib.Invariant{
			Name:    "pkg-refs-cgo",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/cgo", "useCgo")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/cgo/c.go")
				r.PackageRefs(f, f.Syntax(), "os", func(ref snib.Reference) {
					r.ReportAt(ref.Pos, snib.ID{Call: "pkg_refs", Finding: "os_ref", Key: f.Site(ref.Pos)}, "os ref %s", ref.Object)
				})
			},
		}
		res := snib.Evaluate(corpus, rule)
		snibtest.Expect(t, res, snibtest.Violates, 1)
		snibtest.ExpectSite(t, res.Violations, "internal/cgo/c.go", 13, 5, snib.ID{Call: "pkg_refs", Finding: "os_ref", Key: "internal/cgo/c.go:useCgo"})
	})
}

func TestRunASTHelpers(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"internal/cfg/cfg.go": `package cfg

const Endpoint = "/api/v1"

var Mutable = "not-const"
`,
		"internal/app/app.go": `package app

import (
	"os"
	c "example.com/fixture/internal/cfg"
)

const localConst = "local"

type S struct{}

func (S) M() {}

func use() {
	var s S
	s.M()
	_ = os.Args
	_ = c.Endpoint
	_ = c.Mutable
	_ = localConst
	_ = "lit"
	_ = localConst + "/x"
	_ = os.DevNull
}
`,
		"test/ex/ex.go": `package ex

import c "example.com/fixture/internal/cfg"

var _ = c.Endpoint

func shadowed() {
	c := struct{ Endpoint string }{Endpoint: "x"}
	_ = c.Endpoint
}
`,
	}

	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()

	cfgPkg := "example.com/fixture/internal/cfg"
	appPkg := "example.com/fixture/internal/app"

	t.Run("Calls, Selectors, Qualified, and StringValue on typed file", func(t *testing.T) {
		var calls []snib.Identity
		var sels []snib.Identity
		var quals []snib.Identity
		var consts []string
		var mutableOK bool

		rule := snib.Invariant{
			Name:    "helpers-typed",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/app", "use")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/app/app.go")
				snib.CallExprs(f.Syntax(), func(call *ast.CallExpr) {
					result := r.ResolveCall(f, call)
					if !result.IsResolved() {
						return
					}
					id := result.Object
					calls = append(calls, id)
				})
				r.SelectorsForTest(f, f.Syntax(), func(_ *ast.SelectorExpr, id snib.Identity) {
					sels = append(sels, id)
				})
				ast.Inspect(f.Syntax(), func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok {
						if id, ok := r.Qualified(f, sel); ok {
							quals = append(quals, id)
						}
					}
					if assign, ok := n.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 {
						rhs := assign.Rhs[0]
						if val, ok := r.StringValue(f, rhs, snib.AcceptUse("only constant values are collected")); ok == snib.StringConstant {
							consts = append(consts, val)
						}
						if sel, ok := rhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Mutable" {
							var status snib.StringStatus
							_, status = r.StringValue(f, rhs, snib.AcceptUse("only constant values are collected"))
							mutableOK = status == snib.StringConstant
						}
					}
					return true
				})
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)

		wantMethod := snib.Identity{Pkg: appPkg, Recv: "S", Name: "M"}
		if len(calls) != 1 || calls[0] != wantMethod {
			t.Fatalf("Calls = %+v, want [%v]", calls, wantMethod)
		}
		if len(sels) != 5 {
			t.Fatalf("Selectors = %+v, want 5", sels)
		}
		// Qualified excludes s.M (method) and includes os.Args, c.Endpoint, c.Mutable, os.DevNull.
		wantQuals := []snib.Identity{
			{Pkg: "os", Name: "Args"},
			{Pkg: cfgPkg, Name: "Endpoint"},
			{Pkg: cfgPkg, Name: "Mutable"},
			{Pkg: "os", Name: "DevNull"},
		}
		if len(quals) != len(wantQuals) {
			t.Fatalf("Qualified = %+v, want %+v", quals, wantQuals)
		}
		for i := range wantQuals {
			if quals[i] != wantQuals[i] {
				t.Errorf("Qualified[%d] = %v, want %v", i, quals[i], wantQuals[i])
			}
		}
		if mutableOK {
			t.Fatal("StringValue returned true for mutable var c.Mutable")
		}
		// Expect "/api/v1", "local", "lit", "local/x", and os.DevNull.
		if len(consts) != 5 || consts[0] != "/api/v1" || consts[1] != "local" || consts[2] != "lit" || consts[3] != "local/x" || consts[4] == "" {
			t.Fatalf("StringValue values = %q, want [/api/v1 local lit local/x <DevNull>]", consts)
		}
	})

	t.Run("Qualified and StringValue record unresolved on excluded shadowed selector", func(t *testing.T) {
		for _, helper := range []string{"Qualified", "StringValue"} {
			helper := helper
			t.Run(helper, func(t *testing.T) {
				rule := snib.Invariant{
					Name:    "helper-unresolved-" + helper,
					Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
					Anchors: []snib.Anchor{snib.Func("internal/app", "use")},
					Check: func(r *snib.Run) {
						f := r.GoFile("test/ex/ex.go")
						for _, decl := range f.Syntax().Decls {
							fn, ok := decl.(*ast.FuncDecl)
							if !ok || fn.Name.Name != "shadowed" {
								continue
							}
							ast.Inspect(fn.Body, func(n ast.Node) bool {
								sel, ok := n.(*ast.SelectorExpr)
								if !ok {
									return true
								}
								if helper == "Qualified" {
									_, _ = r.Qualified(f, sel)
								} else {
									_, _ = r.StringValue(f, sel, snib.AcceptUse("only constant values are collected"))
								}
								return true
							})
						}
					},
				}
				res := snib.Evaluate(corpus, rule)
				snibtest.Expect(t, res, snibtest.Unresolved, 1)
				snibtest.ExpectSite(t, res.Unresolved, "test/ex/ex.go", 9, 8, snib.ID{})
			})
		}
	})
}

func TestReferencesNoDoubleVisit(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"internal/chain/chain.go": `package chain

type B struct{}

func (b B) X() B { return b }
func (b B) Y() B { return b }

func run(b B) {
	b.X().Y()
}
`,
	}

	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()

	var refs []snib.Reference
	rule := snib.Invariant{
		Name:    "no-double-visit",
		Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
		Anchors: []snib.Anchor{snib.Func("internal/chain", "run")},
		Check: func(r *snib.Run) {
			f := r.GoFile("internal/chain/chain.go")
			for _, decl := range f.Syntax().Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name.Name != "run" {
					continue
				}
				r.ReferencesForTest(f, fn.Body, func(ref snib.Reference) {
					refs = append(refs, ref)
				})
			}
		},
	}
	snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)

	pkg := "example.com/fixture/internal/chain"
	want := []struct {
		obj snib.Identity
		use snib.RefUse
	}{
		{snib.Identity{Pkg: pkg, Recv: "B", Name: "Y"}, snib.RefCall},
		{snib.Identity{Pkg: pkg, Recv: "B", Name: "X"}, snib.RefCall},
	}
	if len(refs) != len(want) {
		t.Fatalf("got %d refs (%+v), want %d", len(refs), refs, len(want))
	}
	for i := range want {
		if refs[i].Object != want[i].obj || refs[i].Use != want[i].use {
			t.Errorf("refs[%d] = (%v, %v), want (%v, %v)", i, refs[i].Object, refs[i].Use, want[i].obj, want[i].use)
		}
	}
}

func TestRefsToTargetValidation(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"internal/a/a.go": `package a

import "os"

func run(f *os.File, err error) {
	_ = f.Sync()
	_ = err.Error()
	panic("boom")
}
`,
	}

	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()

	invalidCases := map[string]struct {
		target      snib.Identity
		wantContain string
	}{
		"pointer receiver": {
			target:      snib.Identity{Pkg: "os", Recv: "*File", Name: "Sync"},
			wantContain: "Recv",
		},
		"dotted name": {
			target:      snib.Identity{Pkg: "os", Name: "File.Sync"},
			wantContain: "Name",
		},
		"builtin panic": {
			target:      snib.Identity{Name: "panic"},
			wantContain: "builtins have no identity",
		},
		"bare package function": {
			target:      snib.Identity{Name: "Exit"},
			wantContain: "builtins have no identity",
		},
		"keyword name": {
			target:      snib.Identity{Pkg: "os", Name: "func"},
			wantContain: "Name",
		},
		"keyword receiver": {
			target:      snib.Identity{Pkg: "os", Recv: "type", Name: "Sync"},
			wantContain: "Recv",
		},
		"receiver without package": {
			target:      snib.Identity{Recv: "File", Name: "Sync"},
			wantContain: "Recv without Pkg",
		},
		"package-level init": {
			target:      snib.Identity{Pkg: "os", Name: "init"},
			wantContain: "init",
		},
		"blank identifier": {
			target:      snib.Identity{Pkg: "os", Name: "_"},
			wantContain: "Name",
		},
	}

	for name, tc := range invalidCases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rule := snib.Invariant{
				Name:    "invalid-target-" + name,
				Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
				Anchors: []snib.Anchor{snib.Func("internal/a", "run")},
				Check: func(r *snib.Run) {
					f := r.GoFile("internal/a/a.go")
					r.RefsTo(f, f.Syntax(), func(snib.Reference) {}, tc.target)
				},
			}
			res := snib.Evaluate(corpus, rule)
			snibtest.Expect(t, res, snibtest.Fails, 0)
			if !strings.Contains(res.Err.Error(), tc.wantContain) {
				t.Fatalf("Err = %q, want substring %q", res.Err.Error(), tc.wantContain)
			}
		})
	}

	t.Run("universe error.Error target is valid and matches", func(t *testing.T) {
		t.Parallel()
		errError := snib.Identity{Recv: "error", Name: "Error"}
		var got []snib.Reference
		rule := snib.Invariant{
			Name:    "valid-error-Error",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/a", "run")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/a/a.go")
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					got = append(got, ref)
				}, errError)
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)
		if len(got) != 1 || got[0].Object != errError || got[0].Use != snib.RefCall {
			t.Fatalf("RefsTo(error.Error) = %+v, want [RefCall (error).Error]", got)
		}
	})

	t.Run("external package receives shape validation only", func(t *testing.T) {
		t.Parallel()
		rule := snib.Invariant{
			Name:    "absent-target",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/a", "run")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/a/a.go")
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					r.ReportAt(ref.Pos, snib.ID{Call: "refs", Finding: "unexpected", Key: f.Site(ref.Pos)}, "unexpected %s", ref.Object)
				}, snib.Identity{Pkg: "example.com/removed/pkg", Name: "Gone"})
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)
	})
}

func TestCallExprsVsCalls(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"internal/a/a.go": `package a

import "os"

type holder struct {
	hook func()
}

func run(f *os.File, h holder, g func()) {
	_ = f.Sync()
	panic("boom")
	h.hook()
	g()
	_ = int64(1)
	func() {}()
	os.Exit(1)
}
`,
	}

	corpus := snibtest.Fixture(t, rootLayout, "", files)
	defer corpus.Close()

	var astCalls []string
	var resolvedCalls []snib.Identity

	rule := snib.Invariant{
		Name:    "call-exprs-vs-calls",
		Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
		Anchors: []snib.Anchor{snib.Func("internal/a", "run")},
		Check: func(r *snib.Run) {
			f := r.GoFile("internal/a/a.go")
			snib.CallExprs(f.Syntax(), func(call *ast.CallExpr) {
				astCalls = append(astCalls, snib.CalleeName(call))
			})
			snib.CallExprs(f.Syntax(), func(call *ast.CallExpr) {
				result := r.ResolveCall(f, call)
				if !result.IsResolved() {
					return
				}
				id := result.Object
				resolvedCalls = append(resolvedCalls, id)
			})
		},
	}
	snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)

	wantAST := []string{"Sync", "panic", "hook", "g", "int64", "", "Exit"}
	if len(astCalls) != len(wantAST) {
		t.Fatalf("CallExprs = %q (%d), want %q (%d)", astCalls, len(astCalls), wantAST, len(wantAST))
	}
	for i := range wantAST {
		if astCalls[i] != wantAST[i] {
			t.Errorf("CallExprs[%d] = %q, want %q", i, astCalls[i], wantAST[i])
		}
	}

	wantResolved := []snib.Identity{
		{Pkg: "os", Recv: "File", Name: "Sync"},
		{Pkg: "os", Name: "Exit"},
	}
	if len(resolvedCalls) != len(wantResolved) {
		t.Fatalf("Calls = %+v, want %+v", resolvedCalls, wantResolved)
	}
	for i := range wantResolved {
		if resolvedCalls[i] != wantResolved[i] {
			t.Errorf("Calls[%d] = %v, want %v", i, resolvedCalls[i], wantResolved[i])
		}
	}
}

func TestSyntacticBlankLocalInitAndUnsafeBuiltin(t *testing.T) {
	t.Parallel()

	t.Run("blank decl and untyped blank assignment never produce blank identity", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": `package a

var _ int = 1

func Target() {}
`,
			"internal/a/a_test.go": `package a

import "testing"

func TestBlank(t *testing.T) {
	x := 1
	_ = x
	_ = t
	Target()
}
`,
		}
		corpus := snibtest.Fixture(t, rootLayout, "", files)
		defer corpus.Close()

		var seen []snib.Identity
		rule := snib.Invariant{
			Name:    "blank-in-untyped-test",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/a", "Target")},
			Check: func(r *snib.Run) {
				f := r.GoFile("internal/a/a_test.go")
				r.ReferencesForTest(f, f.Syntax(), func(ref snib.Reference) {
					seen = append(seen, ref.Object)
				})
				var hits int
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					hits++
				}, snib.Identity{Pkg: "example.com/fixture/internal/a", Name: "Target"})
				if hits != 1 {
					r.Fatalf("RefsTo(Target) = %d, want 1", hits)
				}
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)
		for _, id := range seen {
			if id.Name == "_" {
				t.Fatalf("References emitted blank identity %v", id)
			}
		}
	})

	t.Run("local init variable call matches typed resolver in untyped test file", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": `package a

func init() {}

func Prod() {
	init := func() {}
	init()
}
`,
			"internal/a/a_test.go": `package a

import "testing"

func TestLocalInit(t *testing.T) {
	_ = t
	init := func() {}
	init()
}
`,
		}
		corpus := snibtest.Fixture(t, rootLayout, "", files)
		defer corpus.Close()

		var prodRes, testRes snib.Resolution
		rule := snib.Invariant{
			Name:    "local-init-parity",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/a", "Prod")},
			Check: func(r *snib.Run) {
				pf := r.GoFile("internal/a/a.go")
				ast.Inspect(pf.Syntax(), func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok && snib.CalleeName(call) == "init" {
						prodRes = r.ResolveCall(pf, call)
					}
					return true
				})
				tf := r.GoFile("internal/a/a_test.go")
				ast.Inspect(tf.Syntax(), func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok && snib.CalleeName(call) == "init" {
						testRes = r.ResolveCall(tf, call)
					}
					return true
				})
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)
		if !prodRes.IsNotReference() || !prodRes.IsDynamicCall() {
			t.Fatalf("prod local init() = %+v, want NotAReference(NotRefDynamicCall)", prodRes)
		}
		if !testRes.IsNotReference() || !testRes.IsDynamicCall() {
			t.Fatalf("test local init() = %+v, want same as prod %+v", testRes, prodRes)
		}
	})

	t.Run("unsafe functions have identity in typed, untyped, and dot-imported files while len stays NotRefBuiltin", func(t *testing.T) {
		files := map[string]string{
			"internal/a/a.go": `package a

import "unsafe"

func Size(x []int) uintptr {
	_ = len(x)
	return unsafe.Sizeof(x)
}
`,
			"internal/a/dot.go": `package a

import . "unsafe"

func DotSize(x int) uintptr {
	return Sizeof(x)
}
`,
			"internal/a/a_test.go": `package a

import (
	"testing"
	"unsafe"
)

func TestSize(t *testing.T) {
	_ = t
	var x int
	_ = unsafe.Sizeof(x)
}
`,
		}
		corpus := snibtest.Fixture(t, rootLayout, "", files)
		defer corpus.Close()

		wantTarget := snib.Identity{Pkg: "unsafe", Name: "Sizeof"}
		var typedHits, dotHits, untypedHits int
		var lenRes snib.Resolution

		rule := snib.Invariant{
			Name:    "unsafe-identity",
			Claim:   "Every targeted use must resolve so forbidden calls and values are visible.",
			Anchors: []snib.Anchor{snib.Func("internal/a", "Size")},
			Check: func(r *snib.Run) {
				af := r.GoFile("internal/a/a.go")
				r.RefsTo(af, af.Syntax(), func(ref snib.Reference) {
					if ref.Use == snib.RefCall && ref.ObjKind == snib.ObjFunc {
						typedHits++
					}
				}, wantTarget)
				ast.Inspect(af.Syntax(), func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok && snib.CalleeName(call) == "len" {
						lenRes = r.ResolveCall(af, call)
					}
					return true
				})

				df := r.GoFile("internal/a/dot.go")
				r.RefsTo(df, df.Syntax(), func(ref snib.Reference) {
					if ref.Use == snib.RefCall && ref.ObjKind == snib.ObjFunc {
						dotHits++
					}
				}, wantTarget)

				tf := r.GoFile("internal/a/a_test.go")
				r.RefsTo(tf, tf.Syntax(), func(ref snib.Reference) {
					if ref.Use == snib.RefCall && ref.Object == wantTarget {
						untypedHits++
					}
				}, wantTarget)
			},
		}
		snibtest.Expect(t, snib.Evaluate(corpus, rule), snibtest.Passes, 0)
		if typedHits != 1 || dotHits != 1 || untypedHits != 1 {
			t.Fatalf("unsafe.Sizeof hits = (typed=%d, dot=%d, untyped=%d), want (1, 1, 1)", typedHits, dotHits, untypedHits)
		}
		if name, ok := lenRes.Builtin(); !lenRes.IsNotReference() || !ok || name != "len" {
			t.Fatalf("len(x) = %+v, want NotAReference(NotRefBuiltin)", lenRes)
		}
	})
}
