package snib

import (
	"fmt"
	"go/ast"
	"go/types"
)

// TargetReason distinguishes a missing declaration from insufficient evidence
// and a promoted method whose uses have a different identity.
type TargetReason string

const (
	TargetUndeclared TargetReason = "not declared"
	TargetUnknown    TargetReason = "cannot determine declaration"
	TargetPromoted   TargetReason = "promoted method"
)

// TargetFailure names an unusable query target. A package query sets only Pkg.
// Declaring is the identity to use for a promoted method.
type TargetFailure struct {
	Rule      string
	Target    Identity
	Reason    TargetReason
	Declaring Identity
}

func (f TargetFailure) String() string {
	name := f.Target.String()
	if f.Target.Name == "" {
		name = f.Target.Pkg
	}
	msg := fmt.Sprintf("%s: %s: %s", f.Rule, name, f.Reason)
	if f.Reason == TargetPromoted {
		msg += "; use " + f.Declaring.String()
	}
	return msg
}

func (r *Run) checkTarget(id Identity) {
	if _, ok := r.targets[id]; ok {
		return
	}
	g := r.Go()
	result := TargetFailure{Target: id}
	if isPackageUnderRoots(g.Module, id.Pkg, g.layout.goRoots()) {
		result.Reason, result.Declaring = r.targetDeclaration(g, id)
	}
	r.recordTarget(result)
}

func (r *Run) recordTarget(f TargetFailure) {
	if r.targets == nil {
		r.targets = make(map[Identity]TargetFailure)
	}
	if _, ok := r.targets[f.Target]; ok {
		return
	}
	r.targets[f.Target] = f
	if f.Reason != "" && r.rule != nil {
		f.Rule = r.rule.Name
		r.targetFailures = append(r.targetFailures, f)
	}
}

func (r *Run) targetDeclaration(g *GoCorpus, id Identity) (TargetReason, Identity) {
	if id.Recv == "" {
		if id.Name == "" {
			if g.dirPkg[id.Pkg] != "" || len(g.testPackages[id.Pkg]) != 0 {
				return "", Identity{}
			}
		} else if len(g.targetEntries(id.Pkg, id.Name)) != 0 {
			return "", Identity{}
		}
		return TargetUndeclared, Identity{}
	}
	for _, d := range g.targetEntries(id.Pkg, id.Recv+"."+id.Name) {
		if d.kind == declFunc {
			return "", Identity{}
		}
	}
	// Fields share the member index with interface methods. Only explicit
	// methods have an identity. Embedded members require the method set.
	reason := TargetUndeclared
	var declaring Identity
	for _, d := range g.targetEntries(id.Pkg, id.Recv) {
		if d.kind != declType {
			continue
		}
		node, _, _ := findDeclInAST(d.file.Syntax(), id.Recv)
		spec, ok := node.(*ast.TypeSpec)
		if !ok {
			reason = TargetUnknown
			continue
		}
		var members *ast.FieldList
		switch x := ast.Unparen(spec.Type).(type) {
		case *ast.InterfaceType:
			members = x.Methods
			for _, field := range members.List {
				for _, name := range field.Names {
					if name.Name == id.Name && !spec.Assign.IsValid() {
						return "", Identity{}
					}
				}
			}
		case *ast.StructType:
			members = x.Fields
		}
		needsTypes := spec.Assign.IsValid() || members == nil
		if members != nil {
			for _, field := range members.List {
				if len(field.Names) == 0 {
					needsTypes = true
				}
			}
		}
		if !needsTypes {
			continue
		}
		p, ok := r.Types().packageForFile(d.file)
		if !ok || len(p.typeErrors()) != 0 {
			reason = TargetUnknown
			continue
		}
		recv := p.Types.Scope().Lookup(id.Recv)
		if recv == nil {
			reason = TargetUnknown
			continue
		}
		obj, index, _ := types.LookupFieldOrMethod(recv.Type(), true, p.Types, id.Name)
		if _, ok := obj.(*types.Func); !ok {
			continue
		}
		if isIface, origins, unnamedCount := interfaceMethodOrigins(recv.Type(), index, id.Name); isIface {
			if len(origins) > 1 || (len(origins) == 1 && unnamedCount > 0) {
				reason = TargetUnknown
				continue
			}
		}
		actual, _, ok := IdentityOf(obj)
		if !ok {
			reason = TargetUnknown
			continue
		}
		if actual == id {
			return "", Identity{}
		}
		if declaring != (Identity{}) && declaring != actual {
			reason = TargetUnknown
			continue
		}
		declaring = actual
		if reason != TargetUnknown {
			reason = TargetPromoted
		}
	}
	return reason, declaring
}

func (g *GoCorpus) targetEntries(pkg, name string) []declEntry {
	entries := g.decls[pkg+"."+name]
	for prefix := range g.testPackages[pkg] {
		entries = append(entries[:len(entries):len(entries)], g.testDecls[prefix+name]...)
	}
	return entries
}
