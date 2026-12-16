package library

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

// Byte storage origins form a finite graph over formal parameters, arrays,
// and allocation sites. The union across branches and loops deliberately
// overapproximates runtime aliasing.
type byteOrigins struct {
	vars  map[*types.Var]bool
	fresh map[*ast.CallExpr]bool
}

func (c *byteChecker) origins(values ...byteValue) byteOrigins {
	o := byteOrigins{vars: make(map[*types.Var]bool), fresh: make(map[*ast.CallExpr]bool)}
	seen := make(map[*types.Var]bool)
	var visit func(byteValue)
	visit = func(v byteValue) {
		if v.expr == nil {
			return
		}
		switch e := ast.Unparen(v.expr).(type) {
		case *ast.Ident:
			x, _ := c.info.ObjectOf(e).(*types.Var)
			if x == nil || seen[x] {
				return
			}
			seen[x] = true
			if byteArray(x.Type()) != nil || c.param(x) >= 0 {
				o.vars[x] = true
			}
			for _, source := range c.flows[x] {
				visit(source)
			}
		case *ast.SliceExpr:
			visit(byteValue{expr: e.X})
		case *ast.CallExpr:
			call := c.Calls[e]
			switch call.Op {
			case byteAppend:
				// Append can turn a nil or exhausted destination into a
				// fresh allocation, while sometimes retaining its backing.
				o.fresh[e] = true
				visit(byteValue{expr: e.Args[0]})
			case byteMake:
				o.fresh[e] = true
			case byteDirect:
				result := call.Callee.Result
				if result.Index != v.slot {
					return
				}
				if result.Owned {
					o.fresh[e] = true
				}
				if result.From >= 0 {
					visit(byteValue{expr: e.Args[result.From]})
				}
			}
		}
	}
	for _, v := range values {
		visit(v)
	}
	return o
}

func value(e ast.Expr) byteValue { return byteValue{expr: e} }

func (c *byteChecker) param(v *types.Var) int {
	for i := 0; i < c.sig.Params().Len(); i++ {
		if c.sig.Params().At(i) == v {
			return i
		}
	}
	return -1
}

func (c *byteChecker) ownership() error {
	owned := make(map[*types.Var]bool)
	result := c.origins(c.returns...)
	var returned *types.Var
	for v := range result.vars {
		i := c.param(v)
		if i < 0 {
			return c.at(c.fn.Decl, "a slice borrowed from a local or global array cannot escape")
		}
		if returned != nil {
			return c.at(c.fn.Decl, "slice result must borrow from at most one input")
		}
		returned, c.fn.Result.From = v, i
	}
	if returned != nil && len(result.fresh) != 0 {
		owned[returned] = true
	}
	c.fn.NilOnly = make(map[*types.Var]bool)
	for _, w := range c.writes {
		o := c.origins(value(w))
		if id, ok := ast.Unparen(w).(*ast.Ident); ok && len(o.vars) == 0 {
			if v, ok := c.info.ObjectOf(id).(*types.Var); ok && c.local(v) && byteSlice(v.Type()) {
				owned[v] = true // Zero-value or locally allocated storage.
				// copy and element writes cannot give a nil slice storage.
				// origins follows all assignments, including later ones.
				if len(o.fresh) == 0 {
					c.fn.NilOnly[v] = true
				}
			}
		}
		for v := range o.vars {
			if c.param(v) >= 0 {
				owned[v] = true
			} else if !c.local(v) {
				return c.at(w, "global byte storage cannot be mutated")
			}
		}
	}
	c.fn.Destination = -1
	for i := 0; i < c.sig.Params().Len(); i++ {
		p := c.sig.Params().At(i)
		if !owned[p] {
			continue
		}
		if returned != p || c.fn.Destination != -1 {
			return c.at(c.fn.Decl, "mutation requires one independent destination returned to the caller")
		}
		c.fn.Destination = i
	}
	c.fn.Result.Owned = len(result.fresh) > 0 || c.fn.Destination >= 0
	for v := range c.flows {
		o := c.origins(c.flows[v]...)
		// A local with a fresh or exclusively held origin is itself owned.
		// The structural check on each store disallows a second owning name.
		if len(o.fresh) != 0 {
			owned[v] = true
		}
		for origin := range o.vars {
			if byteArray(origin.Type()) != nil {
				return c.at(c.fn.Decl, "an array view cannot be stored as a slice local")
			}
			if owned[origin] {
				owned[v] = true
			}
		}
		// The function signature fixes each parameter's representation at
		// entry. A later fresh assignment must not grant ownership to an
		// earlier borrowed use, even on a different control-flow path.
		if i := c.param(v); i >= 0 && i != c.fn.Destination && owned[v] {
			return c.at(c.fn.Decl, "borrowed parameter %s cannot acquire owned storage", v.Name())
		}
	}
	c.fn.Owned = owned
	for _, s := range c.stores {
		if !owned[s.target] {
			continue
		}
		root, err := c.ownedRoot(s.value)
		if err != nil {
			return err
		}
		if root != nil && root != s.target {
			return c.at(s.value.expr, "overlapping named owners of byte storage")
		}
	}
	if c.fn.Result.Owned {
		for _, v := range c.returns {
			if _, err := c.ownedRoot(v); err != nil {
				return err
			}
		}
	}
	for _, w := range c.writes {
		if !c.validWrite(w) {
			return c.at(w, "byte mutation requires an owned slice or a direct local array view")
		}
	}
	for _, x := range c.ranges {
		if c.hasOwnedOrigin(x) {
			return c.at(x, "byte range requires a borrowed slice")
		}
		for v := range c.origins(value(x)).vars {
			if byteArray(v.Type()) != nil && c.local(v) {
				return c.at(x, "byte range cannot retain a view of a local array")
			}
		}
	}
	for _, pair := range c.overlaps {
		if c.mayOverlap(pair[0], pair[1]) {
			return c.at(pair[1], "byte destination and read source may overlap")
		}
	}
	if err := c.checkCapacityAndBounds(); err != nil {
		return err
	}
	var orphan *ast.CallExpr
	ast.Inspect(c.fn.Decl.Body, func(n ast.Node) bool {
		if orphan != nil {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if ok && c.consumesOwner(call) && !c.ownedCalls[call] {
			orphan = call
		}
		return true
	})
	if orphan != nil {
		return c.at(orphan, "owned byte operation must be assigned or returned directly")
	}
	return nil
}

func (c *byteChecker) consumesOwner(e *ast.CallExpr) bool {
	call, ok := c.Calls[e]
	return ok && (call.Op == byteAppend || call.Op == byteMake || call.Op == byteDirect && call.Callee.Result.Owned)
}

// A call can move its destination before another value in the same
// assignment or return reads it. Compare typed objects across the entire
// list, including nested expressions. A bare owner can instead be moved
// after the scalar fields have been evaluated.
func (c *byteChecker) checkTransfers(exprs []ast.Expr) error {
	for i, expr := range exprs {
		call, ok := ast.Unparen(expr).(*ast.CallExpr)
		if !ok || !c.consumesOwner(call) {
			continue
		}
		dst := c.destination(call)
		if dst < 0 {
			continue
		}
		id, ok := ast.Unparen(call.Args[dst]).(*ast.Ident)
		if !ok || c.isNil(id) {
			continue
		}
		owner := c.info.Uses[id]
		for j, sibling := range exprs {
			if i == j {
				continue
			}
			var read *ast.Ident
			ast.Inspect(sibling, func(node ast.Node) bool {
				if use, ok := node.(*ast.Ident); ok && c.info.Uses[use] == owner {
					read = use
				}
				return read == nil
			})
			if read != nil {
				return c.at(read, "another value reads transferred byte owner %s", id.Name)
			}
		}
	}
	return nil
}

func (c *byteChecker) destination(e *ast.CallExpr) int {
	call := c.Calls[e]
	switch call.Op {
	case byteAppend:
		return 0
	case byteDirect:
		return call.Callee.Destination
	}
	return -1
}

func (c *byteChecker) ownedRoot(v byteValue) (*types.Var, error) {
	switch e := ast.Unparen(v.expr).(type) {
	case *ast.Ident:
		if c.isNil(e) {
			return nil, nil
		}
		root, _ := c.info.ObjectOf(e).(*types.Var)
		if c.fn.Owned[root] {
			return root, nil
		}
	case *ast.SliceExpr:
		if e.Low == nil {
			if id, ok := ast.Unparen(e.X).(*ast.Ident); ok {
				return c.ownedRoot(value(id))
			}
		}
	case *ast.CallExpr:
		if c.consumesOwner(e) {
			c.ownedCalls[e] = true
			i := c.destination(e)
			if i < 0 {
				return nil, nil
			}
			if id, ok := ast.Unparen(e.Args[i]).(*ast.Ident); ok {
				return c.ownedRoot(value(id))
			}
		}
	}
	return nil, c.at(v.expr, "owned byte transfer requires a direct owner, nil, fresh allocation or checked call")
}

func (c *byteChecker) validWrite(w ast.Expr) bool {
	switch w := ast.Unparen(w).(type) {
	case *ast.Ident:
		if c.isNil(w) {
			return true
		}
		v, _ := c.info.ObjectOf(w).(*types.Var)
		return c.fn.Owned[v] || c.local(v) && byteArray(v.Type()) != nil
	case *ast.SliceExpr:
		if w.Low == nil && w.High == nil && byteArray(c.info.TypeOf(w.X)) != nil {
			if id, ok := ast.Unparen(w.X).(*ast.Ident); ok {
				v, _ := c.info.ObjectOf(id).(*types.Var)
				return c.local(v)
			}
		}
	}
	return false
}

func (c *byteChecker) canReadCapacity(x ast.Expr) bool {
	switch x := ast.Unparen(x).(type) {
	case *ast.Ident:
		v, _ := c.info.ObjectOf(x).(*types.Var)
		return c.fn.Owned[v] || byteArray(c.info.TypeOf(x)) != nil
	}
	return false
}

func (c *byteChecker) hasOwnedOrigin(x ast.Expr) bool {
	if id, ok := ast.Unparen(x).(*ast.Ident); ok {
		v, _ := c.info.ObjectOf(id).(*types.Var)
		if c.fn.Owned[v] {
			return true
		}
	}
	o := c.origins(value(x))
	if len(o.fresh) > 0 {
		return true
	}
	for v := range o.vars {
		if c.fn.Owned[v] {
			return true
		}
	}
	return false
}

func (c *byteChecker) mayOverlap(x, y ast.Expr) bool {
	a, b := c.origins(value(x)), c.origins(value(y))
	for v := range a.vars {
		if b.vars[v] {
			return true
		}
	}
	for v := range a.fresh {
		if b.fresh[v] {
			return true
		}
	}
	return false
}

func (c *byteChecker) sameVar(a, b ast.Expr) bool {
	x, ok := ast.Unparen(a).(*ast.Ident)
	y, other := ast.Unparen(b).(*ast.Ident)
	v, _ := c.info.Uses[x].(*types.Var)
	return ok && other && v != nil && v == c.info.Uses[y]
}

func (c *byteChecker) indexProvesHigh(s *ast.SliceExpr) bool {
	high, ok := ast.Unparen(s.High).(*ast.BinaryExpr)
	if !ok || high.Op != token.ADD {
		return false
	}
	delta := c.info.Types[high.Y].Value
	if delta == nil || !constant.Compare(delta, token.EQL, constant.MakeInt64(1)) {
		return false
	}
	proved := false
	ast.Inspect(c.fn.Decl.Body, func(n ast.Node) bool {
		cond, ok := n.(*ast.IfStmt)
		if !ok || proved || s.Pos() < cond.Body.Pos() || s.End() > cond.Body.End() {
			return !proved
		}
		cmp, ok := ast.Unparen(cond.Cond).(*ast.BinaryExpr)
		if !ok || cmp.Op != token.EQL && cmp.Op != token.NEQ {
			return true
		}
		idx, ok := ast.Unparen(cmp.X).(*ast.IndexExpr)
		if !ok || !c.sameVar(s.X, idx.X) || !c.sameVar(high.X, idx.Index) || c.info.Types[cmp.Y].Value == nil {
			return true
		}
		// The indexed byte may be updated, but no intervening statement
		// may change the index or slice header before the return.
		for _, stmt := range cond.Body.List {
			switch stmt := stmt.(type) {
			case *ast.IncDecStmt:
				mut, ok := ast.Unparen(stmt.X).(*ast.IndexExpr)
				if !ok || !c.sameVar(mut.X, idx.X) || !c.sameVar(mut.Index, idx.Index) {
					return true
				}
			case *ast.ReturnStmt:
				for _, expr := range stmt.Results {
					if ast.Unparen(expr) == s {
						proved = true
						return false
					}
				}
				return true
			default:
				return true
			}
		}
		return true
	})
	return proved
}
