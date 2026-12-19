// Copyright 2016 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package ast

// safeVarsView is a read-only view of the vars in base or added, minus those
// in excluded. It lets us layer vars over a safe set without copying it. The
// zero values of added and excluded add and remove nothing.
type safeVarsView struct {
	base     VarSet
	added    VarSet
	excluded VarSet
}

// Contains reports whether v is in the view.
func (s safeVarsView) Contains(v Var) bool {
	return (s.base.Contains(v) || s.added.Contains(v)) && !s.excluded.Contains(v)
}

// containsAll reports whether every var in vs is in the view.
func (s safeVarsView) containsAll(vs VarSet) bool {
	for v := range vs {
		if !s.Contains(v) {
			return false
		}
	}
	return true
}

func isRefSafe(ref Ref, safe safeVarsView) bool {
	switch head := ref[0].Value.(type) {
	case Var:
		return safe.Contains(head)
	case Call:
		return isCallSafe(head, safe)
	default:
		vis := varVisitorPool.Get().WithParams(SafetyCheckVisitorParams)
		vis.Walk(ref[0])
		isSafe := safe.containsAll(vis.Vars())
		varVisitorPool.Put(vis)
		return isSafe
	}
}

func isCallSafe(call Call, safe safeVarsView) bool {
	vis := varVisitorPool.Get().WithParams(SafetyCheckVisitorParams)
	vis.Walk(call)
	isSafe := safe.containsAll(vis.Vars())
	varVisitorPool.Put(vis)

	return isSafe
}

// Unify returns a set of variables that will be unified when the equality expression defined by
// terms a and b is evaluated. The unifier assumes that variables in the VarSet safe are already
// unified.
func Unify(safe VarSet, a *Term, b *Term) VarSet {
	return unifyView(safeVarsView{base: safe}, a, b)
}

// unifyView is like Unify, but assumes that the variables in the view safe are
// already unified. We only read the view, so callers can keep using its sets.
func unifyView(safe safeVarsView, a *Term, b *Term) VarSet {
	u := &unifier{
		safe:    safe,
		unified: VarSet{},
		unknown: map[Var]VarSet{},
	}
	u.unify(a, b)
	return u.unified
}

type unifier struct {
	safe    safeVarsView
	unified VarSet
	unknown map[Var]VarSet
}

func (u *unifier) isSafe(x Var) bool {
	return u.safe.Contains(x) || u.unified.Contains(x)
}

func (u *unifier) unify(a *Term, b *Term) {

	switch a := a.Value.(type) {

	case Var:
		switch b := b.Value.(type) {
		case Var:
			if u.isSafe(b) {
				u.markSafe(a)
			} else if u.isSafe(a) {
				u.markSafe(b)
			} else {
				u.markUnknown(a, b)
				u.markUnknown(b, a)
			}
		case *Array, Object:
			u.unifyAll(a, b)
		case Ref:
			if isRefSafe(b, u.safe) {
				u.markSafe(a)
			}
		case Call:
			if isCallSafe(b, u.safe) {
				u.markSafe(a)
			}
		default:
			u.markSafe(a)
		}

	case Ref:
		if isRefSafe(a, u.safe) {
			switch b := b.Value.(type) {
			case Var:
				u.markSafe(b)
			case *Array, Object:
				u.markAllSafe(b)
			}
		}

	case Call:
		if isCallSafe(a, u.safe) {
			switch b := b.Value.(type) {
			case Var:
				u.markSafe(b)
			case *Array, Object:
				u.markAllSafe(b)
			}
		}

	case *ArrayComprehension:
		switch b := b.Value.(type) {
		case Var:
			u.markSafe(b)
		case *Array:
			u.markAllSafe(b)
		}
	case *ObjectComprehension:
		switch b := b.Value.(type) {
		case Var:
			u.markSafe(b)
		case *object:
			u.markAllSafe(b)
		}
	case *SetComprehension:
		if b, ok := b.Value.(Var); ok {
			u.markSafe(b)
		}

	case *Array:
		switch b := b.Value.(type) {
		case Var:
			u.unifyAll(b, a)
		case *ArrayComprehension, *ObjectComprehension, *SetComprehension:
			u.markAllSafe(a)
		case Ref:
			if isRefSafe(b, u.safe) {
				u.markAllSafe(a)
			}
		case Call:
			if isCallSafe(b, u.safe) {
				u.markAllSafe(a)
			}
		case *Array:
			if a.Len() == b.Len() {
				for i := range a.Len() {
					u.unify(a.Elem(i), b.Elem(i))
				}
			}
		}

	case *object:
		switch b := b.Value.(type) {
		case Var:
			u.unifyAll(b, a)
		case Ref:
			if isRefSafe(b, u.safe) {
				u.markAllSafe(a)
			}
		case Call:
			if isCallSafe(b, u.safe) {
				u.markAllSafe(a)
			}
		case *object:
			if a.Len() == b.Len() {
				for _, node := range a.sortedKeys() {
					if v2 := b.Get(node.key); v2 != nil {
						u.unify(node.value, v2)
					}
				}
			}
		}

	default:
		if v, ok := b.Value.(Var); ok {
			u.markSafe(v)
		}
	}
}

func (u *unifier) markAllSafe(x Value) {
	vis := varVisitorPool.Get().WithParams(VarVisitorParams{
		SkipRefHead:    true,
		SkipObjectKeys: true,
		SkipClosures:   true,
	})
	vis.Walk(x)
	for v := range vis.Vars() {
		u.markSafe(v)
	}
	varVisitorPool.Put(vis)
}

func (u *unifier) markSafe(x Var) {
	u.unified.Add(x)

	// Add dependencies of 'x' to safe set
	vs := u.unknown[x]
	delete(u.unknown, x)
	for v := range vs {
		u.markSafe(v)
	}

	// Add dependants of 'x' to safe set if they have no more
	// dependencies.
	for v, deps := range u.unknown {
		if deps.Contains(x) {
			delete(deps, x)
			if len(deps) == 0 {
				u.markSafe(v)
			}
		}
	}
}

func (u *unifier) markUnknown(a, b Var) {
	if _, ok := u.unknown[a]; !ok {
		u.unknown[a] = NewVarSet(b)
	} else {
		u.unknown[a].Add(b)
	}
}

func (u *unifier) unifyAll(a Var, b Value) {
	if u.isSafe(a) {
		u.markAllSafe(b)
	} else {
		vis := varVisitorPool.Get().WithParams(VarVisitorParams{
			SkipRefHead:    true,
			SkipObjectKeys: true,
			SkipClosures:   true,
		})
		vis.Walk(b)
		// Marking a var unknown doesn't make any var safe, so we can mark them
		// as we find them.
		allSafe := true
		for v := range vis.Vars() {
			if !u.isSafe(v) {
				allSafe = false
				u.markUnknown(a, v)
			}
		}
		if allSafe {
			u.markSafe(a)
		}
		varVisitorPool.Put(vis)
	}
}
