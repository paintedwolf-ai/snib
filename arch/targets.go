package arch

import (
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"sort"
	"strings"

	"github.com/paintedwolf-ai/snib"
)

type allowedKinds uint8

const (
	kindRefTarget    allowedKinds = iota + 1 // func, method, var, const
	kindFuncOrMethod                         // func, method
	kindNamedType                            // named type (Recv == "")
)

func (k allowedKinds) accepts(ok snib.ObjectKind) bool {
	switch k {
	case kindRefTarget:
		return ok == snib.ObjFunc || ok == snib.ObjMethod || ok == snib.ObjVar || ok == snib.ObjConst
	case kindFuncOrMethod:
		return ok == snib.ObjFunc || ok == snib.ObjMethod
	case kindNamedType:
		return ok == snib.ObjType
	default:
		return false
	}
}

func validateIdentitySyntax(r *snib.Run, context string, id snib.Identity) {
	if id.Name == "" || id.Name == "_" || !token.IsIdentifier(id.Name) || token.IsKeyword(id.Name) {
		r.Fatalf("%s: target %v has invalid Name %q (must be a non-blank plain Go identifier)", context, id, id.Name)
	}
	if id.Recv != "" && (id.Recv == "_" || !token.IsIdentifier(id.Recv) || token.IsKeyword(id.Recv)) {
		r.Fatalf("%s: target %v has invalid Recv %q (must be a non-blank plain Go identifier)", context, id, id.Recv)
	}
	if id.Pkg == "" && id.Recv == "" {
		r.Fatalf("%s: target %v has neither Pkg nor Recv (builtins have no identity)", context, id)
	}
	if id.Pkg == "" && id.Recv != "" && (id.Recv != "error" || id.Name != "Error") {
		r.Fatalf("%s: target %v has Recv without Pkg (only (error).Error has no package)", context, id)
	}
	if id.Recv == "" && id.Name == "init" {
		r.Fatalf("%s: target %v names a package-level init function (init has no identity)", context, id)
	}
}

type targetLookup struct {
	found     bool
	kind      snib.ObjectKind
	reason    snib.TargetReason
	declaring snib.Identity
	named     *types.Named
}

func lookupTargetInProgram(g *snib.GoCorpus, prog *snib.Program, id snib.Identity, allowed allowedKinds) targetLookup {
	if id.Pkg == "" && id.Recv == "error" && id.Name == "Error" {
		if allowed.accepts(snib.ObjMethod) {
			return targetLookup{found: true, kind: snib.ObjMethod}
		}
		return targetLookup{reason: snib.TargetUndeclared}
	}

	var pkg *types.Package
	if tp, ok := prog.Packages[id.Pkg]; ok {
		pkg = tp.Types
	} else if _, inMain := pkgPathToDir(g.Module, id.Pkg); inMain {
		return targetLookup{reason: snib.TargetUndeclared}
	} else {
		var err error
		pkg, err = prog.ImportPackage(id.Pkg)
		if err != nil || pkg == nil {
			return targetLookup{reason: snib.TargetUndeclared}
		}
	}

	if id.Recv == "" {
		obj := pkg.Scope().Lookup(id.Name)
		if obj == nil {
			return targetLookup{reason: snib.TargetUndeclared}
		}
		var kind snib.ObjectKind
		var named *types.Named
		switch o := obj.(type) {
		case *types.Func:
			kind = snib.ObjFunc
		case *types.Var:
			kind = snib.ObjVar
		case *types.Const:
			kind = snib.ObjConst
		case *types.TypeName:
			kind = snib.ObjType
			if n, ok := types.Unalias(o.Type()).(*types.Named); ok {
				named = n
			}
		default:
			return targetLookup{reason: snib.TargetUndeclared}
		}
		if !allowed.accepts(kind) {
			return targetLookup{reason: snib.TargetUndeclared}
		}
		if allowed == kindNamedType && named == nil {
			return targetLookup{reason: snib.TargetUndeclared}
		}
		return targetLookup{found: true, kind: kind, named: named}
	}

	if allowed == kindNamedType {
		return targetLookup{reason: snib.TargetUndeclared}
	}
	recvObj := pkg.Scope().Lookup(id.Recv)
	tn, ok := recvObj.(*types.TypeName)
	if !ok {
		return targetLookup{reason: snib.TargetUndeclared}
	}
	obj, _, _ := types.LookupFieldOrMethod(tn.Type(), true, pkg, id.Name)
	fn, ok := obj.(*types.Func)
	if !ok {
		return targetLookup{reason: snib.TargetUndeclared}
	}
	actual, kind, ok := snib.IdentityOf(fn)
	if !ok {
		return targetLookup{reason: snib.TargetUnknown}
	}
	if actual != id {
		return targetLookup{reason: snib.TargetPromoted, declaring: actual}
	}
	if !allowed.accepts(kind) {
		return targetLookup{reason: snib.TargetUndeclared}
	}
	return targetLookup{found: true, kind: kind}
}

func validateTarget(r *snib.Run, progs []*snib.Program, id snib.Identity, allowed allowedKinds) bool {
	g := r.Go()
	bestReason := snib.TargetUndeclared
	var declaring snib.Identity
	for _, prog := range progs {
		res := lookupTargetInProgram(g, prog, id, allowed)
		if res.found {
			return true
		}
		if res.reason == snib.TargetPromoted {
			bestReason = snib.TargetPromoted
			declaring = res.declaring
		} else if res.reason == snib.TargetUnknown && bestReason != snib.TargetPromoted {
			bestReason = snib.TargetUnknown
		}
	}
	r.RecordTargetFailure(snib.TargetFailure{
		Target:    id,
		Reason:    bestReason,
		Declaring: declaring,
	})
	return false
}

// resolveNamedTarget validates typ as a named type and returns its canonical
// (pkgPath, typeName) pair after resolving any type alias.
func resolveNamedTarget(r *snib.Run, progs []*snib.Program, typ snib.Identity) (pkgPath, typeName string, ok bool) {
	g := r.Go()
	bestReason := snib.TargetUndeclared
	for _, prog := range progs {
		res := lookupTargetInProgram(g, prog, typ, kindNamedType)
		if res.found && res.named != nil && res.named.Obj() != nil {
			obj := res.named.Obj()
			var p string
			if obj.Pkg() != nil {
				p = obj.Pkg().Path()
			}
			return p, obj.Name(), true
		}
		if res.reason == snib.TargetUnknown {
			bestReason = snib.TargetUnknown
		}
	}
	r.RecordTargetFailure(snib.TargetFailure{
		Target: typ,
		Reason: bestReason,
	})
	return "", "", false
}

// checkUnexamined verifies build-context coverage for every non-test Go file in
// scopeDirs, records Result.Unexamined, fails closed on unlisted unexamined
// files, and marks stale Layout.Unexamined entries.
func checkUnexamined(r *snib.Run, callID string, progs []*snib.Program, scopeDirs []string) {
	g := r.Go()

	// Validate Layout.Unexamined entries.
	declared := map[string]bool{}
	var declaredOrder []string
	for _, u := range r.Corpus.Unexamined() {
		rawFile := strings.TrimSpace(u.File)
		if rawFile == "" {
			r.Fatalf("Layout.Unexamined entry has empty file path")
		}
		if strings.TrimSpace(u.Reason) == "" {
			r.Fatalf("Layout.Unexamined entry %q requires a non-blank reason", u.File)
		}
		rel := strings.TrimPrefix(path.Clean(rawFile), "./")
		if declared[rel] {
			r.Fatalf("Layout.Unexamined lists %q twice", rel)
		}
		declared[rel] = true
		declaredOrder = append(declaredOrder, rel)
	}

	// Build set of files compiled in at least one build context.
	compiled := map[string]bool{}
	for _, prog := range progs {
		for _, tp := range prog.Packages {
			for _, f := range tp.Files {
				compiled[f.Rel] = true
			}
		}
	}

	// Index all non-test files on disk in the corpus.
	existing := map[string]bool{}
	for _, f := range g.Files() {
		if !f.IsTest {
			existing[f.Rel] = true
		}
	}

	// Check for stale Layout.Unexamined entries (compiled by some context or missing).
	for _, rel := range declaredOrder {
		if compiled[rel] || !existing[rel] {
			r.RecordStaleExemption(snib.ID{
				Call:    callID,
				Finding: "unexamined",
				Key:     rel,
			})
		}
	}

	// Check every non-test file in scopeDirs.
	dirSet := make(map[string]bool, len(scopeDirs))
	for _, d := range scopeDirs {
		dirSet[d] = true
	}
	var unlisted []string
	for _, f := range g.Files() {
		if f.IsTest || !dirSet[f.Dir] {
			continue
		}
		if !compiled[f.Rel] {
			r.RecordUnexamined(f.Rel)
			if !declared[f.Rel] {
				unlisted = append(unlisted, f.Rel)
			}
		}
	}
	if len(unlisted) > 0 {
		sort.Strings(unlisted)
		r.Fatalf("unexamined files in scope (add a build context or list in Layout.Unexamined): %s", strings.Join(unlisted, ", "))
	}
}

type dedupFinding struct {
	pos     token.Pos
	finding string
	key     string
	msg     string
}

type findingCollector struct {
	seen  map[dedupKey]bool
	items []dedupFinding
}

type dedupKey struct {
	finding string
	pos     token.Pos
	key     string
}

func (c *findingCollector) add(pos token.Pos, finding, key, msg string) {
	if c.seen == nil {
		c.seen = map[dedupKey]bool{}
	}
	k := dedupKey{finding: finding, pos: pos, key: key}
	if c.seen[k] {
		return
	}
	c.seen[k] = true
	c.items = append(c.items, dedupFinding{pos: pos, finding: finding, key: key, msg: msg})
}

func (c *findingCollector) emit(r *snib.Run, callID string) {
	for _, item := range c.items {
		r.ReportCheckAt(item.pos, snib.ID{Call: callID, Finding: item.finding, Key: item.key}, "%s", item.msg)
	}
}

func unwrapCallTargetIdent(fun ast.Expr) *ast.Ident {
	for {
		fun = ast.Unparen(fun)
		switch x := fun.(type) {
		case *ast.IndexExpr:
			fun = x.X
		case *ast.IndexListExpr:
			fun = x.X
		case *ast.SelectorExpr:
			return x.Sel
		case *ast.Ident:
			return x
		default:
			return nil
		}
	}
}

func resolveDirectCall(tp *snib.TypedPackage, call *ast.CallExpr) (snib.Identity, bool) {
	ident := unwrapCallTargetIdent(call.Fun)
	if ident == nil {
		return snib.Identity{}, false
	}
	obj := tp.Info.Uses[ident]
	if obj == nil {
		return snib.Identity{}, false
	}
	fn, ok := obj.(*types.Func)
	if !ok {
		return snib.Identity{}, false
	}
	id, _, ok := snib.IdentityOf(fn)
	return id, ok
}
