package library

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"strings"
	"unicode"
)

func (f *recordFunction) block(w *strings.Builder, b *ast.BlockStmt, pad string) {
	w.WriteString("{\n")
	ind := pad + "    "
	for _, stmt := range b.List {
		f.statement(w, stmt, ind)
		if f.err != nil {
			break
		}
	}
	w.WriteString(pad + "}\n")
}

func (f *recordFunction) statement(w *strings.Builder, stmt ast.Stmt, pad string) {
	switch s := stmt.(type) {
	case *ast.ReturnStmt:
		result, fallible := recordResult(f.sig)
		switch {
		case result == nil:
			fmt.Fprintf(w, "%sreturn;\n", pad)
		case len(s.Results) != f.sig.Results().Len():
			f.fail(s.Pos(), "record returns require one expression per result")
		case !fallible:
			fmt.Fprintf(w, "%sreturn %s;\n", pad, f.expr(s.Results[0], result))
		case f.pkg.TypesInfo.Types[s.Results[1]].IsNil():
			fmt.Fprintf(w, "%sreturn ::core::result::Result::Ok(%s);\n", pad, f.expr(s.Results[0], result))
		default:
			first, ok := ast.Unparen(s.Results[0]).(*ast.CompositeLit)
			if !ok || len(first.Elts) != 0 {
				f.fail(s.Pos(), "failed record result must carry a zero record")
				return
			}
			fmt.Fprintf(w, "%sreturn ::core::result::Result::Err(%s);\n", pad, f.errorExpr(s.Results[1]))
		}
	case *ast.AssignStmt:
		f.assign(w, s, pad)
	case *ast.DeclStmt:
		decl, ok := s.Decl.(*ast.GenDecl)
		if !ok || decl.Tok != token.VAR {
			f.fail(s.Pos(), "unsupported local record declaration")
			return
		}
		for _, spec := range decl.Specs {
			v := spec.(*ast.ValueSpec)
			if len(v.Names) != 1 || len(v.Values) > 1 || v.Names[0].Name == "_" {
				f.fail(v.Pos(), "unsupported local record declaration")
				return
			}
			obj := f.varOf(v.Names[0])
			init := "::core::default::Default::default()"
			if len(v.Values) != 0 {
				init = f.expr(v.Values[0], obj.Type())
			}
			fmt.Fprintf(w, "%slet mut %s: %s = %s;\n", pad, f.local(obj), f.valueType(obj.Type()), init)
		}
	case *ast.IfStmt:
		if f.skipped[s] {
			return
		}
		if s.Init != nil || s.Else != nil {
			f.fail(s.Pos(), "record if initializers and else branches are unsupported")
			return
		}
		fmt.Fprintf(w, "%sif %s ", pad, f.expr(s.Cond, types.Typ[types.Bool]))
		f.block(w, s.Body, pad)
	case *ast.ExprStmt:
		call, ok := ast.Unparen(s.X).(*ast.CallExpr)
		if !ok {
			f.fail(s.Pos(), "expected a supported record call")
			return
		}
		fmt.Fprintf(w, "%s%s;\n", pad, f.call(call, true))
	case *ast.BlockStmt:
		w.WriteString(pad)
		f.block(w, s, pad)
	default:
		f.fail(stmt.Pos(), "unsupported record statement %T", stmt)
	}
}

func (f *recordFunction) assign(w *strings.Builder, s *ast.AssignStmt, pad string) {
	if len(s.Lhs) != 1 || len(s.Rhs) != 1 {
		f.fail(s.Pos(), "record assignment requires one target and one value")
		return
	}
	lhs, rhs := ast.Unparen(s.Lhs[0]), s.Rhs[0]
	if id, ok := lhs.(*ast.Ident); ok && id.Name == "_" {
		fmt.Fprintf(w, "%slet _ = %s;\n", pad, f.expr(rhs, nil))
		return
	}
	t := f.pkg.TypesInfo.TypeOf(lhs)
	if s.Tok == token.DEFINE {
		v := f.varOf(lhs)
		if v == nil {
			f.fail(s.Pos(), "unsupported record assignment target")
			return
		}
		value := f.expr(rhs, t)
		fmt.Fprintf(w, "%slet mut %s: %s = %s;\n", pad, f.local(v), f.valueType(t), value)
		return
	}
	if idx, ok := lhs.(*ast.IndexExpr); ok {
		if s.Tok != token.ASSIGN {
			f.fail(s.Pos(), "compound byte stores are unsupported")
			return
		}
		buf, index := f.byteIndex(idx)
		value := f.expr(rhs, types.Typ[types.Byte])
		// Go evaluates the right-hand value before a byte assignment traps.
		fmt.Fprintf(w, "%s{ let goany_i = %s; let goany_v = %s; *goany_i.and_then(|i| %s.get_mut(i)).unwrap_or_else(|| goany_record_trap(Trap::Bounds)) = goany_v; }\n", pad, index, value, buf)
		return
	}
	target := f.assignTarget(lhs)
	value := f.expr(rhs, t)
	switch s.Tok {
	case token.ASSIGN, token.OR_ASSIGN, token.AND_ASSIGN, token.XOR_ASSIGN:
		fmt.Fprintf(w, "%s%s %s %s;\n", pad, target, s.Tok, value)
	case token.AND_NOT_ASSIGN:
		fmt.Fprintf(w, "%s%s &= !(%s);\n", pad, target, value)
	default:
		f.fail(s.Pos(), "unsupported record assignment %s", s.Tok)
	}
}

func (f *recordFunction) assignTarget(lhs ast.Expr) string {
	switch e := lhs.(type) {
	case *ast.Ident:
		if v := f.varOf(e); v != nil && v != f.sig.Recv() && f.locals[v] != "" && !recordIsSlice(v.Type()) {
			return f.local(v)
		}
	case *ast.SelectorExpr:
		if sel := f.pkg.TypesInfo.Selections[e]; sel != nil && sel.Kind() == types.FieldVal && !sel.Indirect() && len(sel.Index()) == 1 {
			return f.assignTarget(ast.Unparen(e.X)) + "." + e.Sel.Name
		}
	}
	return f.fail(lhs.Pos(), "record writes require a local value or byte buffer")
}

func (f *recordFunction) expr(x ast.Expr, want types.Type) string {
	x = ast.Unparen(x)
	info := f.pkg.TypesInfo
	t := info.TypeOf(x)
	if c := info.Types[x].Value; c != nil {
		if b, ok := t.(*types.Basic); ok && b.Info()&types.IsUntyped != 0 && want != nil {
			t = want
		}
		switch c.Kind() {
		case constant.Bool:
			return c.ExactString()
		case constant.Int:
			value := c.ExactString()
			if value[0] == '-' {
				return fmt.Sprintf("((%s_i128) as %s)", value, f.valueType(t))
			}
			return fmt.Sprintf("(%s_u64 as %s)", value, f.valueType(t))
		default:
			return f.fail(x.Pos(), "unsupported record constant %s", c)
		}
	}
	switch e := x.(type) {
	case *ast.Ident:
		if v := f.varOf(e); v != nil {
			if id := f.locals[v]; id != "" && !recordIsSlice(v.Type()) {
				if v == f.sig.Recv() {
					if _, ptr := v.Type().(*types.Pointer); ptr {
						return f.fail(e.Pos(), "record pointer receiver may only be read through its fields")
					}
				}
				return id
			}
		}
		return f.fail(e.Pos(), "global or unsupported record value %s", e.Name)
	case *ast.SelectorExpr:
		sel := info.Selections[e]
		if sel == nil || sel.Kind() != types.FieldVal || len(sel.Index()) != 1 || !safeName(e.Sel.Name) {
			return f.fail(e.Pos(), "record selector requires a declared field")
		}
		// Rust field access performs the same implicit dereference for a
		// checked, non-null read-only method receiver.
		if recv := f.sig.Recv(); recv != nil && f.varOf(e.X) == recv {
			return "self." + e.Sel.Name
		}
		return "(" + f.expr(e.X, nil) + ")." + e.Sel.Name
	case *ast.CompositeLit:
		return f.recordLiteral(e, t)
	case *ast.UnaryExpr:
		operand := f.expr(e.X, t)
		switch e.Op {
		case token.ADD:
			return operand
		case token.NOT, token.XOR:
			return "!(" + operand + ")"
		case token.SUB:
			return "(" + operand + ").wrapping_neg()"
		}
		return f.fail(e.Pos(), "unsupported record unary operator %s", e.Op)
	case *ast.BinaryExpr:
		return f.binary(e, t)
	case *ast.IndexExpr:
		buf, index := f.byteIndex(e)
		return fmt.Sprintf("(*%s.and_then(|i| %s.get(i)).unwrap_or_else(|| goany_record_trap(Trap::Bounds)))", index, buf)
	case *ast.CallExpr:
		return f.call(e, false)
	default:
		return f.fail(x.Pos(), "unsupported record expression %T", x)
	}
}

func (f *recordFunction) recordLiteral(e *ast.CompositeLit, t types.Type) string {
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return f.fail(e.Pos(), "only named record literals are supported")
	}
	if _, ok := types.Unalias(t).(*types.Named); !ok {
		return f.fail(e.Pos(), "only named record literals are supported")
	}
	if len(e.Elts) == 0 {
		return "<" + f.valueType(t) + " as ::core::default::Default>::default()"
	}
	var fields []string
	for i, expr := range e.Elts {
		var field *types.Var
		if pair, ok := expr.(*ast.KeyValueExpr); ok {
			field = f.varOf(pair.Key)
			expr = pair.Value
		} else {
			field = st.Field(i)
		}
		fields = append(fields, field.Name()+": "+f.expr(expr, field.Type()))
	}
	if len(fields) < st.NumFields() {
		fields = append(fields, "..::core::default::Default::default()")
	}
	return f.valueType(t) + " { " + strings.Join(fields, ", ") + " }"
}

func (f *recordFunction) binary(e *ast.BinaryExpr, result types.Type) string {
	info := f.pkg.TypesInfo
	left, right := info.TypeOf(e.X), info.TypeOf(e.Y)
	x := f.expr(e.X, right)
	// An untyped constant on the right must adopt the left operand's type.
	y := f.expr(e.Y, left)
	switch e.Op {
	case token.ADD, token.SUB, token.MUL:
		op := map[token.Token]string{token.ADD: "add", token.SUB: "sub", token.MUL: "mul"}[e.Op]
		return fmt.Sprintf("(%s).wrapping_%s(%s)", x, op, y)
	case token.AND_NOT:
		return fmt.Sprintf("(%s & !(%s))", x, y)
	case token.SHL, token.SHR:
		c := info.Types[e.Y].Value
		if c == nil {
			return f.fail(e.Pos(), "record shifts require a nonnegative constant count")
		}
		// In Go a shift at or above the width produces zero or a sign fill.
		u, ok := constant.Uint64Val(c)
		if !ok || u > 0xffffffff {
			return f.fail(e.Pos(), "record shift count exceeds u32")
		}
		x = f.expr(e.X, result)
		if e.Op == token.SHL {
			return fmt.Sprintf("(%s).checked_shl(%d).unwrap_or(0)", x, u)
		}
		b, ok := result.Underlying().(*types.Basic)
		if !ok || b.Info()&types.IsInteger == 0 {
			return f.fail(e.Pos(), "record shift requires an integer")
		}
		if b.Info()&types.IsUnsigned != 0 {
			return fmt.Sprintf("(%s).checked_shr(%d).unwrap_or(0)", x, u)
		}
		return fmt.Sprintf("{ let goany_v = %s; goany_v.checked_shr(%d).unwrap_or(goany_v >> (<%s>::BITS - 1)) }", x, u, f.valueType(result))
	case token.AND, token.OR, token.XOR, token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ, token.LAND, token.LOR:
		return fmt.Sprintf("(%s %s %s)", x, e.Op, y)
	default:
		return f.fail(e.Pos(), "unsupported record binary operator %s", e.Op)
	}
}

func (f *recordFunction) call(call *ast.CallExpr, statement bool) string {
	info := f.pkg.TypesInfo
	callee := ast.Unparen(call.Fun)
	if info.Types[callee].IsType() {
		t := info.TypeOf(call)
		b, ok := t.Underlying().(*types.Basic)
		if !ok || b.Info()&types.IsInteger == 0 || len(call.Args) != 1 {
			return f.fail(call.Pos(), "record conversions require a fixed-width integer")
		}
		return fmt.Sprintf("((%s) as %s)", f.expr(call.Args[0], nil), f.valueType(t))
	}
	if obj, ok := f.calledObj(callee).(*types.Builtin); ok {
		if obj.Name() == "len" && len(call.Args) == 1 {
			return "(" + f.buffer(call.Args[0]) + ".len() as " + recordPrimitive("isize") + ")"
		}
		if obj.Name() == "panic" && statement && len(call.Args) == 1 {
			if msg, ok := f.stringValue(call.Args[0]); ok {
				return "goany_record_trap(Trap::Panic(" + msg + "))"
			}
		}
		return f.fail(call.Pos(), "unsupported record builtin %s", obj.Name())
	}
	fn, _ := f.calledObj(callee).(*types.Func)
	if fn == nil {
		return f.fail(call.Pos(), "unsupported dynamic record call")
	}
	if width, write := f.endian(fn, callee); width != 0 {
		return f.endianCall(call, width, write, statement)
	}
	if fn.Pkg() != f.pkg.Types || f.functions[fn] == nil {
		return f.fail(call.Pos(), "unsupported external record call %s", fn.FullName())
	}
	sig := fn.Type().(*types.Signature)
	result, fallible := recordResult(sig)
	if fallible || (result == nil && !statement) || sig.Variadic() || len(call.Args) != sig.Params().Len() {
		return f.fail(call.Pos(), "unsupported internal record call signature")
	}
	f.selected[fn] = true
	var args []string
	for i, arg := range call.Args {
		t := sig.Params().At(i).Type()
		if recordIsSlice(t) {
			return f.fail(arg.Pos(), "passing byte buffers to Go helpers is unsupported")
		}
		args = append(args, f.expr(arg, t))
	}
	name := f.name(fn)
	if sig.Recv() != nil {
		sel, ok := callee.(*ast.SelectorExpr)
		if !ok || info.Selections[sel] == nil || info.Selections[sel].Kind() != types.MethodVal {
			return f.fail(call.Pos(), "record calls require a direct method receiver")
		}
		recv := "self"
		if f.varOf(sel.X) == nil || f.varOf(sel.X) != f.sig.Recv() {
			recv = f.expr(sel.X, nil)
		}
		name = "(" + recv + ")." + name
	}
	return name + "(" + strings.Join(args, ", ") + ")"
}

func (f *recordFunction) calledObj(e ast.Expr) types.Object {
	switch n := ast.Unparen(e).(type) {
	case *ast.Ident:
		return f.pkg.TypesInfo.Uses[n]
	case *ast.SelectorExpr:
		return f.pkg.TypesInfo.Uses[n.Sel]
	default:
		return nil
	}
}

func (f *recordFunction) stringValue(e ast.Expr) (string, bool) {
	c := f.pkg.TypesInfo.Types[e].Value
	if c == nil || c.Kind() != constant.String {
		return "", false
	}
	s := constant.StringVal(c)
	// Go and Rust escape control characters differently. Restrict literal
	// messages to printable ASCII plus the common newline/tab/CR escapes.
	for _, r := range s {
		if (r > unicode.MaxASCII || r < 32 || r == 127) && r != '\n' && r != '\r' && r != '\t' {
			return "", false
		}
	}
	return strconv.Quote(s), true
}

func (f *recordFunction) errorExpr(expr ast.Expr) string {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok || len(call.Args) != 2 {
		return f.fail(expr.Pos(), "record errors require fmt.Errorf with a literal format and one integer")
	}
	fn, ok := f.calledObj(call.Fun).(*types.Func)
	format, literal := f.stringValue(call.Args[0])
	argType := types.Unalias(f.pkg.TypesInfo.TypeOf(call.Args[1]))
	b, integer := argType.Underlying().(*types.Basic)
	if n, ok := argType.(*types.Named); ok && n.NumMethods() != 0 {
		return f.fail(expr.Pos(), "record error integers cannot have custom formatting methods")
	}
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "fmt" || fn.Name() != "Errorf" || !literal || !integer || b.Info()&types.IsInteger == 0 {
		return f.fail(expr.Pos(), "record errors require fmt.Errorf with a literal format and one integer")
	}
	if strings.Count(format, "%") != 1 || !strings.Contains(format, "%d") || strings.ContainsAny(format, "{}") {
		return f.fail(expr.Pos(), "record error format requires a single decimal placeholder")
	}
	return fmt.Sprintf("::std::format!(%s, %s)", strings.Replace(format, "%d", "{}", 1), f.expr(call.Args[1], nil))
}

func (f *recordFunction) buffer(expr ast.Expr) string {
	v := f.varOf(expr)
	if _, ok := f.bufs[v]; !ok {
		return f.fail(expr.Pos(), "byte operations require a direct buffer parameter")
	}
	return f.local(v)
}

func (f *recordFunction) byteIndex(e *ast.IndexExpr) (string, string) {
	return f.buffer(e.X), recordIndex(f.expr(e.Index, nil))
}

// endian recognizes the typed standard-library little-endian object, including
// import aliases. Local lookalikes or values copied from it cannot qualify.
func (f *recordFunction) endian(fn *types.Func, callee ast.Expr) (width int, write bool) {
	sel, ok := callee.(*ast.SelectorExpr)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "encoding/binary" {
		return 0, false
	}
	recv, ok := f.calledObj(sel.X).(*types.Var)
	if !ok || recv.Pkg() != fn.Pkg() || recv.Name() != "LittleEndian" || recv.Parent() != recv.Pkg().Scope() {
		return 0, false
	}
	name, write := strings.CutPrefix(fn.Name(), "Put")
	switch name {
	case "Uint16":
		return 2, write
	case "Uint32":
		return 4, write
	case "Uint64":
		return 8, write
	default:
		return 0, false
	}
}

func (f *recordFunction) endianCall(call *ast.CallExpr, width int, write, statement bool) string {
	span, ok := ast.Unparen(call.Args[0]).(*ast.SliceExpr)
	if !ok || span.Slice3 || span.Low == nil || span.High == nil {
		return f.fail(call.Pos(), "endian calls require an explicit two-index byte range")
	}
	buf := f.buffer(span.X)
	low, high := f.expr(span.Low, nil), f.expr(span.High, nil)
	if f.err != nil {
		return ""
	}
	t := recordPrimitive(fmt.Sprintf("u%d", width*8))
	rangeExpr := fmt.Sprintf("{ let goany_low = %s; let goany_high = %s; goany_low.unwrap_or_else(|| goany_record_trap(Trap::Bounds))..goany_high.unwrap_or_else(|| goany_record_trap(Trap::Bounds)) }", recordIndex(low), recordIndex(high))
	if write {
		if !statement || !f.bufs[f.varOf(span.X)] {
			return f.fail(call.Pos(), "endian store requires an exclusive byte buffer")
		}
		value := f.expr(call.Args[1], types.Universe.Lookup(fmt.Sprintf("uint%d", width*8)).Type())
		return fmt.Sprintf("{ let goany_span = %s; if %s.get(goany_span.clone()).is_none() { goany_record_trap(Trap::Bounds); } let goany_val = %s; let goany_dst = %s[goany_span].get_mut(..%d).unwrap_or_else(|| goany_record_trap(Trap::Bounds)); goany_dst.copy_from_slice(&(%s::to_le_bytes(goany_val))); }", rangeExpr, buf, value, buf, width, t)
	}
	return fmt.Sprintf("%s::from_le_bytes(%s.get(%s).and_then(|s| s.get(..%d)).and_then(|s| s.try_into().ok()).unwrap_or_else(|| goany_record_trap(Trap::Bounds)))", t, buf, rangeExpr, width)
}

func recordIndex(expr string) string {
	return recordPrimitive("usize") + "::try_from(" + expr + ").ok()"
}

func (f *recordFunction) writesBuffer(buffer *types.Var) bool {
	writes := false
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if stmt, ok := n.(*ast.IfStmt); ok && f.skipped[stmt] {
			return false
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if idx, ok := ast.Unparen(lhs).(*ast.IndexExpr); ok && f.varOf(idx.X) == buffer {
					writes = true
				}
			}
		case *ast.CallExpr:
			if fn, ok := f.calledObj(x.Fun).(*types.Func); ok && len(x.Args) != 0 {
				if _, write := f.endian(fn, ast.Unparen(x.Fun)); write {
					if span, ok := ast.Unparen(x.Args[0]).(*ast.SliceExpr); ok && f.varOf(span.X) == buffer {
						writes = true
					}
				}
			}
		}
		return !writes
	})
	return writes
}
