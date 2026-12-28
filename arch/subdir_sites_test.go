package arch_test

import (
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/arch"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func TestModuleSubdirCorpusRelativeSites(t *testing.T) {
	t.Parallel()

	layout := snib.Layout{ModuleSubdir: "server"}
	corpus := snibtest.Fixture(t, layout, "module example.org/test\n\ngo 1.23.0\n", map[string]string{
		"server/internal/a/a.go": `package a

import "example.org/test/internal/b"

func CallB() {
	b.Target()
}

var Names = []string{
	"dup",
	"dup",
}
`,
		"server/internal/b/b.go": `package b

func Target() {}
`,
	})
	defer corpus.Close()

	// 1. arch.ForbidImports: Finding.File is corpus-relative ("server/internal/a/a.go"),
	// while Key keeps module-relative file prefix ("internal/a/a.go:example.org/test/internal/b").
	impRule := snib.Invariant{
		Name:    "forbid-imports-subdir",
		Claim:   "internal/a must not import internal/b.",
		Anchors: []snib.Anchor{snib.File("server/internal/a/a.go")},
		Check: func(r *snib.Run) {
			arch.ForbidImports(r, "imp", arch.Packages("internal/a"), arch.Packages("internal/b"))
		},
	}
	impRes := snib.Evaluate(corpus, impRule)
	snibtest.Expect(t, impRes, snibtest.Violates, 1)
	snibtest.ExpectSite(t, impRes.Violations, "server/internal/a/a.go", 3, 8, snib.ID{
		Call:    "imp",
		Finding: "import",
		Key:     "internal/a/a.go:example.org/test/internal/b",
	})

	// 2. arch.ForbidReferences: Finding.File is corpus-relative, Key keeps module-relative file:Func.
	refRule := snib.Invariant{
		Name:    "forbid-refs-subdir",
		Claim:   "internal/a must not reference b.Target.",
		Anchors: []snib.Anchor{snib.File("server/internal/a/a.go")},
		Check: func(r *snib.Run) {
			arch.ForbidReferences(r, "ref", arch.Packages("internal/a"), snib.Identity{
				Pkg:  "example.org/test/internal/b",
				Name: "Target",
			})
		},
	}
	refRes := snib.Evaluate(corpus, refRule)
	snibtest.Expect(t, refRes, snibtest.Violates, 1)
	snibtest.ExpectSite(t, refRes.Violations, "server/internal/a/a.go", 6, 4, snib.ID{
		Call:    "ref",
		Finding: "reference",
		Key:     "internal/a/a.go:CallB:example.org/test/internal/b.Target",
	})

	// 3. Primary site AND duplicate supporting Evidence site are both corpus-relative.
	dupRule := snib.Invariant{
		Name:    "dup-evidence-subdir",
		Claim:   "Names must be unique.",
		Anchors: []snib.Anchor{snib.File("server/internal/a/a.go")},
		Check: func(r *snib.Run) {
			r.Unique("names", snib.Side{Name: "names", Items: r.Strings("internal/a", "Names")})
		},
	}
	dupRes := snib.Evaluate(corpus, dupRule)
	snibtest.Expect(t, dupRes, snibtest.Violates, 1)
	snibtest.ExpectSite(t, dupRes.Violations, "server/internal/a/a.go", 11, 2, snib.ID{
		Call:    "names",
		Finding: "duplicate",
		Key:     "dup",
	})
	if len(dupRes.Violations[0].Evidence) != 1 || dupRes.Violations[0].Evidence[0].File != "server/internal/a/a.go" || dupRes.Violations[0].Evidence[0].Line != 10 {
		t.Fatalf("expected corpus-relative supporting evidence at server/internal/a/a.go:10, got %+v", dupRes.Violations[0].Evidence)
	}

	// 4. GoPath missing anchor reports corpus-relative File.
	missingRule := snib.Invariant{
		Name:    "missing-gopath-subdir",
		Claim:   "Missing GoPath anchor reports corpus-relative file.",
		Anchors: []snib.Anchor{snib.GoPath("internal/a/missing.go")},
		Check:   func(r *snib.Run) {},
	}
	missingRes := snib.Evaluate(corpus, missingRule)
	if len(missingRes.MissingAnchors) != 1 || missingRes.MissingAnchors[0].File != "server/internal/a/missing.go" {
		t.Fatalf("expected missing anchor at server/internal/a/missing.go, got %+v", missingRes.MissingAnchors)
	}
}
