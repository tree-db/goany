package library

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/tools/go/packages"
)

// bytePlan retains the type-checked Go body of each reachable function. Lowering
// uses Calls and the storage contracts, including each borrowed result's input.
type bytePlan struct {
	Package   *packages.Package
	Order     []*byteFunction
	Functions map[*types.Func]*byteFunction
	Globals   map[*types.Var]byteGlobal
	Calls     map[*ast.CallExpr]byteCall
	Imports   map[string]*types.Package
}

type byteFunction struct {
	Object      *types.Func
	Decl        *ast.FuncDecl
	Export      bool
	Destination int // Positional slice input transferred to and from the function, or -1.
	Result      byteResult
	Owned       map[*types.Var]bool
	NilOnly     map[*types.Var]bool // Writable locals with no possible backing storage.
	Capacity    map[int]bool        // Inputs whose original capacity the body observes.
	Clipped     map[int]bool        // Borrowed inputs requiring capacity equal to length.
}

type byteResult struct {
	Index        int // Slice result position, or -1.
	From         int // Borrowed or owned input position, or -1.
	Owned        bool
	AfterAppend  bool // Capacity may differ across backends.
	RetainsSpare bool // A shortened Go slice can retain its original capacity.
}

type byteGlobal struct {
	Bytes   []byte
	Message constant.Value // Non-nil for a sentinel.
}

type byteOp uint8

const (
	byteDirect byteOp = iota
	byteConvert
	byteLen
	byteCap
	byteAppend
	byteMake
	byteCopy
	bytePanic
	byteHasPrefix
	byteEqual
	byteGetUint64
	bytePutUint64
	byteNewError
)

type byteCall struct {
	Op     byteOp
	Callee *byteFunction
}

func checkByteLibrary(dir, exports string) (*bytePlan, error) {
	pkg, err := loadLibraryPackage(dir)
	if err != nil {
		return nil, err
	}
	return newBytePlan(pkg, exports)
}

func newBytePlan(pkg *packages.Package, exports string) (*bytePlan, error) {
	p := &bytePlan{
		Package: pkg, Functions: make(map[*types.Func]*byteFunction),
		Globals: make(map[*types.Var]byteGlobal), Calls: make(map[*ast.CallExpr]byteCall),
		Imports: make(map[string]*types.Package),
	}
	if pkg.TypesSizes == nil || pkg.TypesSizes.Sizeof(types.Typ[types.Int]) != 8 {
		return nil, fmt.Errorf("byte library requires 64-bit Go int semantics")
	}
	for _, imp := range pkg.Types.Imports() {
		p.Imports[imp.Path()] = imp
	}
	for _, file := range pkg.Syntax {
		for _, imp := range file.Imports {
			switch imp.Path.Value {
			case `"bytes"`, `"encoding/binary"`, `"errors"`, `"math"`:
			default:
				return nil, p.at(imp, "unknown package initialization for %s", imp.Path.Value)
			}
		}
		for _, decl := range file.Decls {
			f, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if f.Recv == nil && f.Name.Name == "init" {
				return nil, p.at(f, "package initialization is unsupported")
			}
			if f.Body == nil {
				return nil, p.at(f, "external function body is unsupported in byte selection")
			}
			if fn, ok := pkg.TypesInfo.Defs[f.Name].(*types.Func); ok {
				p.Functions[fn] = &byteFunction{Object: fn, Decl: f, Destination: -1, Result: byteResult{Index: -1, From: -1}}
			}
		}
	}
	if err := p.globals(); err != nil {
		return nil, err
	}
	names := strings.Split(exports, ",")
	sort.Strings(names)
	for _, name := range names {
		obj, _ := pkg.Types.Scope().Lookup(name).(*types.Func)
		fn := p.Functions[obj]
		if fn == nil || !obj.Exported() || fn.Export || !safeName(name) {
			return nil, fmt.Errorf("invalid, duplicate or unsupported byte export %q", name)
		}
		fn.Export = true
		if err := p.visit(fn); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *bytePlan) at(n ast.Node, format string, args ...any) error {
	return fmt.Errorf("%s: %s", p.Package.Fset.Position(n.Pos()), fmt.Sprintf(format, args...))
}

func (p *bytePlan) globals() error {
	info := p.Package.TypesInfo
	for _, init := range info.InitOrder {
		if info.Types[init.Rhs].Value != nil {
			continue // Foldable but still unavailable as mutable storage.
		}
		if len(init.Lhs) != 1 || init.Lhs[0].Name() == "_" {
			return p.at(init.Rhs, "unsupported package initializer")
		}
		v := init.Lhs[0]
		switch rhs := ast.Unparen(init.Rhs).(type) {
		case *ast.CallExpr:
			c, ok := p.intrinsic(rhs)
			if ok && c == byteNewError && types.Identical(v.Type(), byteError) && len(rhs.Args) == 1 {
				msg := info.Types[rhs.Args[0]].Value
				if msg != nil && msg.Kind() == constant.String {
					p.Globals[v] = byteGlobal{Message: msg}
					continue
				}
			}
		case *ast.CompositeLit:
			n, data, ok := p.arrayLiteral(rhs)
			if ok && byteArray(v.Type()) != nil {
				if v.Exported() {
					return p.at(rhs, "global byte array must be private")
				}
				p.Globals[v] = byteGlobal{Bytes: append(data, make([]byte, n-len(data))...)}
				continue
			}
		}
		return p.at(init.Rhs, "unsupported package initializer")
	}
	// Initialization and every use must preserve the binding. Inspect
	// unselected functions too: a Go caller could run them before a root.
	for _, file := range p.Package.Syntax {
		var path []ast.Node
		var err error
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				path = path[:len(path)-1]
				return true
			}
			if err != nil {
				return false
			}
			if id, ok := n.(*ast.Ident); ok {
				v, _ := info.Uses[id].(*types.Var)
				if g, ok := p.Globals[v]; ok {
					err = p.globalUse(path, id, g)
				}
			}
			path = append(path, n)
			return true
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *bytePlan) globalUse(path []ast.Node, id *ast.Ident, g byteGlobal) error {
	var use ast.Expr = id
	for i := len(path) - 1; i >= 0; i-- {
		switch n := path[i].(type) {
		case *ast.ParenExpr:
			use = n
			continue
		case *ast.SliceExpr:
			if g.Message == nil && use == n.X && n.Low == nil && n.High == nil && !n.Slice3 {
				use = n
				continue
			}
		case *ast.CallExpr:
			if g.Message == nil {
				op, ok := p.intrinsic(n)
				if ok && ((!n.Ellipsis.IsValid() && (op == byteLen || op == byteCap) && n.Args[0] == use) ||
					((op == byteHasPrefix || op == byteEqual || op == byteGetUint64) && (n.Args[0] == use || len(n.Args) == 2 && n.Args[1] == use)) ||
					((op == byteAppend && n.Ellipsis.IsValid() || op == byteCopy) && n.Args[1] == use)) {
					return nil
				}
			}
		case *ast.AssignStmt:
			if g.Message != nil {
				for _, lhs := range n.Lhs {
					if lhs == use {
						return p.at(id, "sentinel binding cannot be reassigned")
					}
				}
			}
		case *ast.RangeStmt:
			if g.Message != nil && n.Tok == token.ASSIGN && (n.Key == use || n.Value == use) {
				return p.at(id, "sentinel binding cannot be reassigned")
			}
		case *ast.UnaryExpr:
			if g.Message != nil && n.Op == token.AND {
				return p.at(id, "sentinel binding cannot be addressed")
			}
		}
		break
	}
	if g.Message != nil {
		return nil
	}
	return p.at(id, "global byte array can only be read by checked operations")
}

var byteError = types.Universe.Lookup("error").Type()

func byteSlice(t types.Type) bool {
	s, ok := types.Unalias(t).(*types.Slice)
	return ok && types.Identical(s.Elem(), types.Typ[types.Uint8])
}

func byteArray(t types.Type) *types.Array {
	a, _ := types.Unalias(t).(*types.Array)
	if a == nil || a.Len() > 1<<16 || !types.Identical(a.Elem(), types.Typ[types.Uint8]) {
		return nil
	}
	return a
}

func byteInteger(t types.Type) bool {
	b, ok := types.Unalias(t).(*types.Basic)
	if !ok {
		return false
	}
	switch b.Kind() {
	case types.Int, types.UntypedInt, types.UntypedRune, types.Uint8, types.Uint16, types.Uint32, types.Uint64:
		return true
	}
	return false
}

func byteBoolean(t types.Type) bool {
	return types.Identical(t, types.Typ[types.Bool]) || types.Identical(t, types.Typ[types.UntypedBool])
}

func byteABIType(t types.Type) bool {
	return byteInteger(t) || byteBoolean(t) || byteSlice(t) || types.Identical(t, byteError)
}

func (p *bytePlan) arrayLiteral(l *ast.CompositeLit) (int, []byte, bool) {
	a := byteArray(p.Package.TypesInfo.TypeOf(l))
	if a == nil {
		return 0, nil, false
	}
	data := make([]byte, len(l.Elts))
	for i, e := range l.Elts {
		v := p.Package.TypesInfo.Types[e].Value
		if v == nil || v.Kind() != constant.Int {
			return 0, nil, false
		}
		b, ok := constant.Uint64Val(v)
		if !ok || b > 255 {
			return 0, nil, false
		}
		data[i] = byte(b)
	}
	return int(a.Len()), data, true
}

func (p *bytePlan) intrinsic(c *ast.CallExpr) (byteOp, bool) {
	info := p.Package.TypesInfo
	switch f := ast.Unparen(c.Fun).(type) {
	case *ast.Ident:
		obj, ok := info.Uses[f].(*types.Builtin)
		if !ok || types.Universe.Lookup(obj.Name()) != obj {
			return 0, false
		}
		switch obj.Name() {
		case "len":
			return byteLen, true
		case "cap":
			return byteCap, true
		case "append":
			return byteAppend, true
		case "make":
			return byteMake, true
		case "copy":
			return byteCopy, true
		case "panic":
			return bytePanic, true
		}
	case *ast.SelectorExpr:
		obj := info.Uses[f.Sel]
		if obj == nil || obj.Pkg() == nil || obj.Pkg() != p.Imports[obj.Pkg().Path()] {
			return 0, false
		}
		switch obj.Pkg().Path() {
		case "bytes":
			switch obj {
			case obj.Pkg().Scope().Lookup("HasPrefix"):
				return byteHasPrefix, true
			case obj.Pkg().Scope().Lookup("Equal"):
				return byteEqual, true
			}
		case "errors":
			if obj == obj.Pkg().Scope().Lookup("New") {
				return byteNewError, true
			}
		case "encoding/binary":
			base, ok := ast.Unparen(f.X).(*ast.SelectorExpr)
			be := obj.Pkg().Scope().Lookup("BigEndian")
			if !ok || be == nil || info.Uses[base.Sel] != be || info.Selections[f] == nil {
				break
			}
			for _, op := range []struct {
				name string
				code byteOp
			}{{"Uint64", byteGetUint64}, {"PutUint64", bytePutUint64}} {
				method, _, _ := types.LookupFieldOrMethod(be.Type(), false, nil, op.name)
				if obj == method {
					return op.code, true
				}
			}
		}
	}
	return 0, false
}

func (p *bytePlan) visit(fn *byteFunction) error {
	if fn.Owned != nil {
		return nil
	}
	// A contract is only defined after all direct callees have been checked.
	if fn.Destination == -2 {
		return p.at(fn.Decl, "recursive byte call")
	}
	fn.Destination = -2
	sig := fn.Object.Type().(*types.Signature)
	if sig.Recv() != nil || sig.TypeParams().Len() != 0 || sig.Variadic() || sig.Results().Len() == 0 || sig.Results().Len() > 4 {
		return p.at(fn.Decl, "unsupported byte signature for %s", fn.Object.Name())
	}
	for i := 0; i < sig.Params().Len(); i++ {
		v := sig.Params().At(i)
		if !byteABIType(v.Type()) || types.Identical(v.Type(), byteError) || v.Name() == "" || v.Name() == "_" {
			return p.at(fn.Decl, "unsupported byte parameter %d: %s", i, v.Type())
		}
	}
	for i := 0; i < sig.Results().Len(); i++ {
		v := sig.Results().At(i)
		if !byteABIType(v.Type()) || types.Identical(v.Type(), byteError) && i != sig.Results().Len()-1 {
			return p.at(fn.Decl, "unsupported byte result %d: %s", i, v.Type())
		}
		if byteSlice(v.Type()) {
			if fn.Result.Index >= 0 {
				return p.at(fn.Decl, "at most one byte slice result is supported")
			}
			fn.Result.Index = i
		}
	}
	c := &byteChecker{
		bytePlan: p, fn: fn, info: p.Package.TypesInfo, sig: sig,
		flows: make(map[*types.Var][]byteValue), ownedCalls: make(map[*ast.CallExpr]bool),
	}
	if err := c.checkGlobalReferences(); err != nil {
		return err
	}
	if err := c.block(fn.Decl.Body); err != nil {
		return err
	}
	if err := c.ownership(); err != nil {
		return err
	}
	p.Order = append(p.Order, fn)
	return nil
}

type byteValue struct {
	expr ast.Expr
	slot int
}

type byteStore struct {
	target *types.Var
	value  byteValue
}

type byteChecker struct {
	*bytePlan
	fn          *byteFunction
	info        *types.Info
	sig         *types.Signature
	flows       map[*types.Var][]byteValue
	stores      []byteStore
	returns     []byteValue
	writes      []ast.Expr
	capacity    []ast.Expr
	ownedCalls  map[*ast.CallExpr]bool
	overlaps    [][2]ast.Expr
	slices      []*ast.SliceExpr
	ranges      []ast.Expr
	loopDepth   int
	loops       []ast.Stmt
	directCalls []*ast.CallExpr
}

// Folded expressions such as len(globalArray) still have to respect the
// package's global storage policy.
func (c *byteChecker) checkGlobalReferences() error {
	var err error
	ast.Inspect(c.fn.Decl.Body, func(n ast.Node) bool {
		if err != nil {
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		v, ok := c.info.Uses[id].(*types.Var)
		if ok && v.Pkg() == c.Package.Types && v.Parent() == c.Package.Types.Scope() {
			if _, known := c.Globals[v]; !known {
				err = c.at(id, "mutable global %s", id.Name)
			}
		}
		return err == nil
	})
	return err
}

func (c *byteChecker) block(b *ast.BlockStmt) error {
	for _, s := range b.List {
		if err := c.stmt(s); err != nil {
			return err
		}
	}
	return nil
}

func (c *byteChecker) stmt(s ast.Stmt) error {
	switch s := s.(type) {
	case *ast.BlockStmt:
		return c.block(s)
	case *ast.ReturnStmt:
		values, err := c.values(s.Results, c.sig.Results().Len())
		if err == nil && c.fn.Result.Index >= 0 {
			c.returns = append(c.returns, values[c.fn.Result.Index])
		}
		return err
	case *ast.IfStmt:
		if s.Init != nil {
			if err := c.stmt(s.Init); err != nil {
				return err
			}
		}
		if err := c.expr(s.Cond); err != nil {
			return err
		}
		if err := c.block(s.Body); err != nil {
			return err
		}
		if s.Else != nil {
			return c.stmt(s.Else)
		}
		return nil
	case *ast.ForStmt:
		c.loops = append(c.loops, s)
		for _, part := range []ast.Stmt{s.Init, s.Post} {
			if part != nil {
				if err := c.stmt(part); err != nil {
					return err
				}
			}
		}
		if s.Cond != nil {
			if err := c.expr(s.Cond); err != nil {
				return err
			}
		}
		c.loopDepth++
		err := c.block(s.Body)
		c.loopDepth--
		return err
	case *ast.RangeStmt:
		c.loops = append(c.loops, s)
		if !byteSlice(c.info.TypeOf(s.X)) || s.Tok != token.DEFINE {
			return c.at(s, "expected byte range with short declaration")
		}
		if _, ok := s.Key.(*ast.Ident); !ok {
			return c.at(s, "unsupported byte range key")
		}
		if _, ok := s.Value.(*ast.Ident); !ok && s.Value != nil {
			return c.at(s, "unsupported byte range value")
		}
		if err := c.expr(s.X); err != nil {
			return err
		}
		c.ranges = append(c.ranges, s.X)
		c.loopDepth++
		err := c.block(s.Body)
		c.loopDepth--
		return err
	case *ast.BranchStmt:
		if s.Tok == token.CONTINUE && s.Label == nil && c.loopDepth > 0 {
			return nil
		}
	case *ast.SwitchStmt:
		if s.Init != nil || s.Tag == nil || !byteInteger(c.info.TypeOf(s.Tag)) {
			break
		}
		if err := c.expr(s.Tag); err != nil {
			return err
		}
		for _, branch := range s.Body.List {
			cc := branch.(*ast.CaseClause)
			for _, e := range cc.List {
				if c.info.Types[e].Value == nil {
					return c.at(e, "byte switch case must be constant")
				}
				if err := c.expr(e); err != nil {
					return err
				}
			}
			if err := c.block(&ast.BlockStmt{List: cc.Body}); err != nil {
				return err
			}
		}
		return nil
	case *ast.AssignStmt:
		return c.assign(s)
	case *ast.IncDecStmt:
		return c.update(s.X)
	case *ast.DeclStmt:
		decl, ok := s.Decl.(*ast.GenDecl)
		if !ok {
			break
		}
		if decl.Tok == token.CONST {
			// Every use is folded by go/types. Const declarations have no
			// runtime effects, including declarations with omitted values.
			return nil
		}
		if decl.Tok != token.VAR {
			break
		}
		for _, spec := range decl.Specs {
			v := spec.(*ast.ValueSpec)
			var values []byteValue
			if len(v.Values) != 0 {
				var err error
				values, err = c.values(v.Values, len(v.Names))
				if err != nil {
					return err
				}
			}
			for i, id := range v.Names {
				target, _ := c.info.Defs[id].(*types.Var)
				if target == nil || !byteABIType(target.Type()) && byteArray(target.Type()) == nil {
					return c.at(id, "unsupported byte local declaration")
				}
				if values != nil {
					c.store(target, values[i])
				} else if byteSlice(target.Type()) {
					c.flows[target] = nil
				}
			}
		}
		return nil
	case *ast.ExprStmt:
		if call, ok := ast.Unparen(s.X).(*ast.CallExpr); ok {
			op, allowed := c.intrinsic(call)
			if allowed && (op == bytePanic || op == bytePutUint64 || op == byteCopy) {
				return c.expr(s.X)
			}
		}
	}
	return c.at(s, "unsupported byte statement %T", s)
}

func (c *byteChecker) values(exprs []ast.Expr, arity int) ([]byteValue, error) {
	var values []byteValue
	for _, e := range exprs {
		if err := c.expr(e); err != nil {
			return nil, err
		}
		if t, ok := c.info.TypeOf(e).(*types.Tuple); ok {
			for i := 0; i < t.Len(); i++ {
				values = append(values, byteValue{e, i})
			}
		} else {
			values = append(values, byteValue{expr: e})
		}
	}
	if len(values) != arity {
		return nil, c.at(c.fn.Decl, "unsupported byte return or assignment arity")
	}
	if len(exprs) > 1 {
		if err := c.checkTransfers(exprs); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func (c *byteChecker) assign(s *ast.AssignStmt) error {
	if s.Tok != token.DEFINE && s.Tok != token.ASSIGN {
		if len(s.Lhs) != 1 || len(s.Rhs) != 1 || !byteMath(s.Tok-token.ADD_ASSIGN+token.ADD) {
			return c.at(s, "unsupported byte assignment operator %s", s.Tok)
		}
		if err := c.update(s.Lhs[0]); err != nil {
			return err
		}
		return c.expr(s.Rhs[0])
	}
	values, err := c.values(s.Rhs, len(s.Lhs))
	if err != nil {
		return err
	}
	for i, lhs := range s.Lhs {
		switch lhs := ast.Unparen(lhs).(type) {
		case *ast.Ident:
			if lhs.Name == "_" {
				continue
			}
			target, _ := c.info.ObjectOf(lhs).(*types.Var)
			if !c.local(target) || !byteABIType(target.Type()) && byteArray(target.Type()) == nil {
				return c.at(lhs, "mutable global or unsupported byte assignment")
			}
			c.store(target, values[i])
		case *ast.IndexExpr:
			if len(s.Lhs) != 1 {
				return c.at(lhs, "multi-assignment to byte storage is unsupported")
			}
			if err := c.update(lhs); err != nil {
				return err
			}
		default:
			return c.at(lhs, "unsupported byte assignment target")
		}
	}
	return nil
}

func (c *byteChecker) store(target *types.Var, value byteValue) {
	if byteSlice(target.Type()) {
		c.flows[target] = append(c.flows[target], value)
		c.stores = append(c.stores, byteStore{target: target, value: value})
	}
}

func (c *byteChecker) local(v *types.Var) bool {
	return v != nil && v.Pkg() == c.Package.Types && v.Parent() != c.Package.Types.Scope() && !v.IsField()
}

func (c *byteChecker) update(e ast.Expr) error {
	if !byteInteger(c.info.TypeOf(e)) {
		return c.at(e, "byte update requires a supported integer")
	}
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		v, _ := c.info.Uses[e].(*types.Var)
		if c.local(v) {
			return nil
		}
	case *ast.IndexExpr:
		if _, ok := ast.Unparen(e.X).(*ast.Ident); ok {
			c.writes = append(c.writes, e.X)
			return c.expr(e)
		}
	}
	return c.at(e, "mutable global or unsupported byte update")
}

func byteMath(op token.Token) bool {
	switch op {
	case token.ADD, token.SUB, token.MUL, token.AND, token.OR, token.XOR, token.AND_NOT:
		return true
	}
	return false
}

func (c *byteChecker) expr(e ast.Expr) error {
	tv := c.info.Types[e]
	if tv.Value != nil {
		if byteBoolean(tv.Type) {
			return nil
		}
		if byteInteger(tv.Type) && tv.Value.Kind() == constant.Int {
			_, signed := constant.Int64Val(tv.Value)
			_, unsigned := constant.Uint64Val(tv.Value)
			b := types.Unalias(tv.Type).(*types.Basic)
			if signed || unsigned && b.Info()&types.IsUnsigned != 0 {
				return nil
			}
		}
		return c.at(e, "unsupported byte constant %s", tv.Type)
	}
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj := c.info.ObjectOf(e)
		if obj == types.Universe.Lookup("nil") {
			return nil
		}
		if v, ok := obj.(*types.Var); ok {
			if c.local(v) && (byteABIType(v.Type()) || byteArray(v.Type()) != nil) {
				return nil
			}
			if _, ok := c.Globals[v]; ok {
				return nil
			}
		}
		return c.at(e, "mutable global or unsupported byte value %s", e.Name)
	case *ast.CallExpr:
		return c.call(e)
	case *ast.CompositeLit:
		if _, _, ok := c.arrayLiteral(e); ok {
			return nil
		}
	case *ast.IndexExpr:
		if (byteSlice(c.info.TypeOf(e.X)) || byteArray(c.info.TypeOf(e.X)) != nil) && byteInteger(c.info.TypeOf(e.Index)) {
			return c.expressions(e.X, e.Index)
		}
	case *ast.SliceExpr:
		c.slices = append(c.slices, e)
		if e.Slice3 || !byteSlice(c.info.TypeOf(e.X)) && byteArray(c.info.TypeOf(e.X)) == nil {
			break
		}
		if err := c.expr(e.X); err != nil {
			return err
		}
		for _, bound := range []ast.Expr{e.Low, e.High} {
			if bound != nil {
				if !byteInteger(c.info.TypeOf(bound)) {
					return c.at(bound, "unsupported byte slice bound")
				}
				if err := c.expr(bound); err != nil {
					return err
				}
			}
		}
		return nil
	case *ast.UnaryExpr:
		switch e.Op {
		case token.NOT:
			if byteBoolean(tv.Type) {
				return c.expr(e.X)
			}
		case token.ADD, token.SUB, token.XOR:
			if byteInteger(tv.Type) {
				return c.expr(e.X)
			}
		}
	case *ast.BinaryExpr:
		x, y := c.info.TypeOf(e.X), c.info.TypeOf(e.Y)
		if byteMath(e.Op) && byteInteger(x) && byteInteger(y) {
			return c.expressions(e.X, e.Y)
		}
		switch e.Op {
		case token.LAND, token.LOR:
			if byteBoolean(x) && byteBoolean(y) {
				return c.expressions(e.X, e.Y)
			}
		case token.EQL, token.NEQ:
			if byteInteger(x) && byteInteger(y) || byteBoolean(x) && byteBoolean(y) ||
				types.Identical(x, byteError) && (types.Identical(y, byteError) || c.isNil(e.Y)) ||
				types.Identical(y, byteError) && c.isNil(e.X) ||
				byteSlice(x) && c.isNil(e.Y) || byteSlice(y) && c.isNil(e.X) {
				return c.expressions(e.X, e.Y)
			}
		case token.LSS, token.LEQ, token.GTR, token.GEQ:
			if byteInteger(x) && byteInteger(y) {
				return c.expressions(e.X, e.Y)
			}
		}
		return c.at(e, "unsupported byte operator %s", e.Op)
	}
	return c.at(e, "unsupported byte expression %T", e)
}

func (c *byteChecker) expressions(exprs ...ast.Expr) error {
	for _, e := range exprs {
		if err := c.expr(e); err != nil {
			return err
		}
	}
	return nil
}

func (c *byteChecker) isNil(e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && c.info.Uses[id] == types.Universe.Lookup("nil")
}

func (c *byteChecker) call(call *ast.CallExpr) error {
	fun := ast.Unparen(call.Fun)
	t := c.info.TypeOf(call)
	if c.info.Types[fun].IsType() {
		if len(call.Args) != 1 || !byteInteger(t) || !byteInteger(c.info.TypeOf(call.Args[0])) {
			return c.at(call, "unsupported byte conversion")
		}
		c.Calls[call] = byteCall{Op: byteConvert}
		return c.expr(call.Args[0])
	}
	op, ok := c.intrinsic(call)
	if !ok {
		var target *byteFunction
		if id, ok := fun.(*ast.Ident); ok {
			obj, _ := c.info.Uses[id].(*types.Func)
			target = c.Functions[obj]
		}
		if target == nil {
			return c.at(call, "unclassified byte call")
		}
		if err := c.visit(target); err != nil {
			return err
		}
		sig := target.Object.Type().(*types.Signature)
		if len(call.Args) != sig.Params().Len() || call.Ellipsis.IsValid() {
			return c.at(call, "unsupported byte call arity")
		}
		for _, a := range call.Args {
			if _, ok := c.info.TypeOf(a).(*types.Tuple); ok {
				return c.at(a, "tuple expansion in a call is unsupported")
			}
		}
		c.Calls[call] = byteCall{Op: byteDirect, Callee: target}
		c.directCalls = append(c.directCalls, call)
		if i := target.Destination; i >= 0 {
			c.writes = append(c.writes, call.Args[i])
			for j, a := range call.Args {
				if j != i && byteSlice(c.info.TypeOf(a)) {
					c.overlaps = append(c.overlaps, [2]ast.Expr{call.Args[i], a})
				}
			}
		}
		return c.expressions(call.Args...)
	}
	args := call.Args
	isSlice := func(e ast.Expr) bool { return byteSlice(c.info.TypeOf(e)) || c.isNil(e) }
	isInt := func(e ast.Expr) bool { return byteInteger(c.info.TypeOf(e)) }
	switch op {
	case byteMake:
		if len(args) >= 2 && len(args) <= 3 && byteSlice(t) && c.info.Types[args[0]].IsType() &&
			isInt(args[1]) && (len(args) == 2 || isInt(args[2])) {
			c.Calls[call] = byteCall{Op: op}
			return c.expressions(args[1:]...)
		}
	case byteLen, byteCap:
		if len(args) == 1 && (isSlice(args[0]) || byteArray(c.info.TypeOf(args[0])) != nil) {
			if op == byteCap {
				c.capacity = append(c.capacity, args[0])
			}
			c.Calls[call] = byteCall{Op: op}
			return c.expr(args[0])
		}
	case byteAppend:
		if len(args) < 2 || !byteSlice(t) || !isSlice(args[0]) || call.Ellipsis.IsValid() && (len(args) != 2 || !isSlice(args[1])) {
			break
		}
		if call.Ellipsis.IsValid() {
			c.overlaps = append(c.overlaps, [2]ast.Expr{args[0], args[1]})
		} else {
			for _, a := range args[1:] {
				if !types.Identical(c.info.TypeOf(a), types.Typ[types.Uint8]) {
					return c.at(a, "append requires byte elements")
				}
			}
		}
		c.writes = append(c.writes, args[0])
		c.Calls[call] = byteCall{Op: op}
		return c.expressions(args...)
	case byteCopy, byteHasPrefix, byteEqual:
		if len(args) == 2 && isSlice(args[0]) && isSlice(args[1]) {
			if op == byteCopy {
				c.writes = append(c.writes, args[0])
				c.overlaps = append(c.overlaps, [2]ast.Expr{args[0], args[1]})
			}
			c.Calls[call] = byteCall{Op: op}
			return c.expressions(args...)
		}
	case byteGetUint64:
		if len(args) == 1 && isSlice(args[0]) {
			c.Calls[call] = byteCall{Op: op}
			return c.expr(args[0])
		}
	case bytePutUint64:
		if len(args) == 2 && isSlice(args[0]) && types.Identical(c.info.TypeOf(args[1]), types.Typ[types.Uint64]) {
			c.writes = append(c.writes, args[0])
			c.Calls[call] = byteCall{Op: op}
			return c.expressions(args...)
		}
	case bytePanic:
		if len(args) == 1 {
			v := c.info.Types[args[0]].Value
			if v != nil && v.Kind() == constant.String {
				if !utf8.ValidString(constant.StringVal(v)) {
					return c.at(args[0], "panic message must be UTF-8")
				}
				c.Calls[call] = byteCall{Op: op}
				return nil
			}
		}
	}
	return c.at(call, "unsupported byte intrinsic or arity")
}
