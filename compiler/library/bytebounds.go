package library

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

type byteStorageProperty uint8

const (
	byteAfterAppend byteStorageProperty = iota
	byteRetainsSpare
)

// checkCapacityAndBounds records preconditions that must also hold at every
// Go call site in the selection. The native input contract supplies them at
// exported entry points.
func (c *byteChecker) checkCapacityAndBounds() error {
	c.fn.Capacity = make(map[int]bool)
	c.fn.Clipped = make(map[int]bool)
	for _, x := range c.capacity {
		if !c.canReadCapacity(x) {
			return c.at(x, "capacity requires owned byte storage")
		}
		if err := c.requireOriginalCapacity(x); err != nil {
			return err
		}
	}
	for _, s := range c.slices {
		if s.High == nil || c.highWithinLength(s) || c.indexProvesHigh(s) {
			continue
		}
		if err := c.requireClipped(s.X); err != nil {
			return err
		}
	}
	for _, call := range c.directCalls {
		target := c.Calls[call].Callee
		for i, a := range call.Args {
			if target.Capacity[i] {
				if err := c.requireOriginalCapacity(a); err != nil {
					return err
				}
			}
			if target.Clipped[i] {
				if err := c.requireClipped(a); err != nil {
					return err
				}
			}
		}
	}
	for _, r := range c.returns {
		c.fn.Result.AfterAppend = c.fn.Result.AfterAppend || c.storageHas(r, byteAfterAppend)
		c.fn.Result.RetainsSpare = c.fn.Result.RetainsSpare || c.storageHas(r, byteRetainsSpare)
	}
	return nil
}

func (c *byteChecker) requireOriginalCapacity(x ast.Expr) error {
	if c.storageHas(value(x), byteAfterAppend) {
		return c.at(x, "capacity after append is unsupported")
	}
	for v := range c.origins(value(x)).vars {
		if i := c.param(v); i >= 0 {
			c.fn.Capacity[i] = true
		}
	}
	return nil
}

func (c *byteChecker) requireClipped(x ast.Expr) error {
	if c.storageHas(value(x), byteRetainsSpare) {
		return c.at(x, "slice bound could expose spare capacity")
	}
	for v := range c.origins(value(x)).vars {
		if i := c.param(v); i >= 0 {
			c.fn.Clipped[i] = true
		}
	}
	return nil
}

func (c *byteChecker) highWithinLength(s *ast.SliceExpr) bool {
	high := ast.Unparen(s.High)
	if v := c.info.Types[high].Value; v != nil && constant.Sign(v) == 0 {
		return true
	}
	// Go slice lengths are nonnegative. Subtracting a nonnegative int
	// constant cannot wrap above len. Negative bounds still fail at runtime.
	if sub, ok := high.(*ast.BinaryExpr); ok && sub.Op == token.SUB {
		delta := c.info.Types[sub.Y].Value
		if delta == nil || constant.Sign(delta) < 0 {
			return false
		}
		high = ast.Unparen(sub.X)
	}
	call, ok := high.(*ast.CallExpr)
	mark, found := c.Calls[call]
	return ok && found && mark.Op == byteLen && c.sameVar(s.X, call.Args[0])
}

func (c *byteChecker) storageHas(v byteValue, property byteStorageProperty) bool {
	seen := make(map[byteValue]bool)
	var visit func(byteValue) bool
	visit = func(v byteValue) bool {
		if seen[v] {
			return false
		}
		seen[v] = true
		switch e := ast.Unparen(v.expr).(type) {
		case *ast.Ident:
			x, _ := c.info.ObjectOf(e).(*types.Var)
			if property == byteRetainsSpare && c.fn.Owned[x] {
				return true
			}
			for _, source := range c.flows[x] {
				if (property == byteRetainsSpare || c.canPrecede(source.expr, e)) && visit(source) {
					return true
				}
			}
		case *ast.SliceExpr:
			return property == byteRetainsSpare && e.High != nil || visit(value(e.X))
		case *ast.CallExpr:
			call, ok := c.Calls[e]
			if !ok {
				break
			}
			switch call.Op {
			case byteAppend:
				return true
			case byteMake:
				return property == byteRetainsSpare
			case byteDirect:
				r := call.Callee.Result
				if r.Index != v.slot {
					break
				}
				if property == byteAfterAppend && r.AfterAppend || property == byteRetainsSpare && r.RetainsSpare {
					return true
				}
				return r.From >= 0 && visit(value(e.Args[r.From]))
			}
		}
		return false
	}
	return visit(v)
}

// With no gotos or arbitrary control transfers in the subset, a later
// assignment can reach a use only on a loop backedge. Earlier assignments
// remain possible even when an intervening assignment overwrites them.
func (c *byteChecker) canPrecede(assignment, use ast.Expr) bool {
	if assignment.End() <= use.Pos() {
		return true
	}
	for _, loop := range c.loops {
		if loop.Pos() <= use.Pos() && assignment.End() <= loop.End() {
			return true
		}
	}
	return false
}
