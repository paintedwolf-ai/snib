package arch

import (
	"go/token"
	"path"
	"strings"

	"github.com/paintedwolf-ai/snib"
)

type ownerKind uint8

const (
	ownerFunc ownerKind = iota + 1
	ownerPkg
)

// Owner permits references or constructions inside a specific function, method,
// or package directory.
type Owner struct {
	kind   ownerKind
	fn     snib.Identity
	dir    string
	reason string
}

// Func names a function or method permitted to hold references or constructions.
func Func(id snib.Identity, reason string) Owner {
	return Owner{kind: ownerFunc, fn: id, reason: reason}
}

// Pkg names a module-relative package directory (not its subpackages) permitted
// to hold references or constructions.
func Pkg(dir, reason string) Owner {
	return Owner{kind: ownerPkg, dir: dir, reason: reason}
}

func (o Owner) key() string {
	switch o.kind {
	case ownerFunc:
		return o.fn.String()
	case ownerPkg:
		return cleanDir(o.dir)
	default:
		return ""
	}
}

func cleanDir(dir string) string {
	s := strings.TrimSpace(dir)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(path.Clean(s), "./")
	if s == "" {
		return "."
	}
	return s
}

func validateOwners(r *snib.Run, progs []*snib.Program, owners []Owner) ([]Owner, bool) {
	if len(owners) == 0 {
		r.Fatalf("at least one owner is required")
	}
	g := r.Go()
	modDirs := map[string]bool{}
	for _, d := range modulePackageDirs(r) {
		modDirs[d] = true
	}
	seen := map[string]bool{}
	out := make([]Owner, 0, len(owners))
	targetsOK := true
	for _, o := range owners {
		if o.kind != ownerFunc && o.kind != ownerPkg {
			r.Fatalf("invalid zero Owner")
		}
		if strings.TrimSpace(o.reason) == "" {
			r.Fatalf("owner %q requires a non-blank reason", o.key())
		}
		switch o.kind {
		case ownerFunc:
			validateIdentitySyntax(r, "owner", o.fn)
			if _, ok := pkgPathToDir(g.Module, o.fn.Pkg); !ok {
				r.Fatalf("func owner %s must be in the main module", o.fn)
			}
			if !validateTarget(r, progs, o.fn, kindFuncOrMethod) {
				targetsOK = false
			}
		case ownerPkg:
			d := cleanDir(o.dir)
			if d == "" || d == ".." || strings.HasPrefix(d, "../") {
				r.Fatalf("invalid package owner directory %q", o.dir)
			}
			if !modDirs[d] {
				r.Fatalf("package owner %q matches no package in the module", o.dir)
			}
			o.dir = d
		}
		k := o.key()
		if seen[k] {
			r.Fatalf("duplicate owner %q", k)
		}
		seen[k] = true
		out = append(out, o)
	}
	return out, targetsOK
}

func matchOwners(tp *snib.TypedPackage, f *snib.GoFile, pos token.Pos, owners []Owner, used []bool) bool {
	matched := false
	var enclosingChecked bool
	var enclosingID snib.Identity
	var hasEnclosing bool

	for i, o := range owners {
		switch o.kind {
		case ownerPkg:
			if f.Dir == o.dir {
				used[i] = true
				matched = true
			}
		case ownerFunc:
			if !enclosingChecked {
				enclosingChecked = true
				if fn := f.EnclosingFunc(pos); fn != nil {
					if obj := tp.Info.Defs[fn.Name]; obj != nil {
						enclosingID, _, hasEnclosing = snib.IdentityOf(obj)
					}
				}
			}
			if hasEnclosing && enclosingID == o.fn {
				used[i] = true
				matched = true
			}
		}
	}
	return matched
}

func reportStaleOwners(r *snib.Run, callID string, owners []Owner, used []bool) {
	for i, o := range owners {
		if !used[i] {
			r.RecordStaleExemption(snib.ID{
				Call:    callID,
				Finding: "owner",
				Key:     o.key(),
			})
		}
	}
}
