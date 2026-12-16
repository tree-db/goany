package library

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

// verifyLayouts may omit precisely an endian-guarded byte-for-byte copy of a
// fixed-width record. The generated code is the checked portable Go branch.
// Both branches must have the same preceding bounds check, memory footprint,
// field mapping and return behavior. There is no unsafe Rust or cast of a
// caller's buffer to a native record reference.
func (f *recordFunction) verifyLayouts() bool {
	body := f.decl.Body.List
	for i, stmt := range body {
		guard, ok := stmt.(*ast.IfStmt)
		if !ok {
			continue
		}
		v := f.varOf(guard.Cond)
		if v == nil || v.Pkg() != f.pkg.Types || v.Parent() != f.pkg.Types.Scope() {
			continue
		}
		if i != 1 || guard.Init != nil || guard.Else != nil || !f.endianGuard(v) || !f.layoutEquivalent(body[0], guard.Body.List, body[i+1:]) {
			f.fail(guard.Pos(), "record fast branch requires a verified endian probe and equivalent size, offsets, and portable operations")
			return false
		}
		f.skipped[guard] = true
	}
	return true
}

// endianGuard admits an unexported, read-only Go endian probe consisting
// exclusively of observing the first byte of a local uint16 initialized to 1.
func (f *recordFunction) endianGuard(v *types.Var) bool {
	if v.Exported() || !types.Identical(v.Type(), types.Typ[types.Bool]) {
		return false
	}
	for _, file := range f.pkg.Syntax {
		isGuard := make(map[*ast.Ident]bool)
		valid := true
		ast.Inspect(file, func(n ast.Node) bool {
			switch e := n.(type) {
			case *ast.IfStmt:
				test := ast.Unparen(e.Cond)
				if not, ok := test.(*ast.UnaryExpr); ok && not.Op == token.NOT {
					test = ast.Unparen(not.X)
				}
				if id, ok := test.(*ast.Ident); ok {
					isGuard[id] = true
				}
			case *ast.Ident:
				if f.pkg.TypesInfo.Uses[e] == v && !isGuard[e] {
					valid = false
				}
			}
			return valid
		})
		if !valid {
			return false
		}
	}
	for _, init := range f.pkg.TypesInfo.InitOrder {
		if len(init.Lhs) != 1 || init.Lhs[0] != v {
			continue
		}
		call, ok := ast.Unparen(init.Rhs).(*ast.CallExpr)
		if !ok || len(call.Args) != 0 {
			return false
		}
		lit, ok := ast.Unparen(call.Fun).(*ast.FuncLit)
		if !ok || len(lit.Body.List) != 2 {
			return false
		}
		local, value := f.singleVar(lit.Body.List[0])
		if local == nil || value == nil || !types.Identical(local.Type(), types.Typ[types.Uint16]) || !f.constInt(value, 1) {
			return false
		}
		ret, ok := lit.Body.List[1].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return false
		}
		cmp, ok := ast.Unparen(ret.Results[0]).(*ast.BinaryExpr)
		if !ok || cmp.Op != token.EQL || !f.constInt(cmp.Y, 1) {
			return false
		}
		raw, ok := f.reinterpret(cmp.X, types.Typ[types.Byte])
		return ok && f.addressedVar(raw) == local
	}
	return false
}

func (f *recordFunction) singleVar(s ast.Stmt) (*types.Var, ast.Expr) {
	stmt, ok := s.(*ast.DeclStmt)
	if !ok {
		return nil, nil
	}
	decl, ok := stmt.Decl.(*ast.GenDecl)
	if !ok || decl.Tok != token.VAR || len(decl.Specs) != 1 {
		return nil, nil
	}
	spec := decl.Specs[0].(*ast.ValueSpec)
	if len(spec.Names) != 1 || len(spec.Values) > 1 {
		return nil, nil
	}
	v := f.varOf(spec.Names[0])
	if len(spec.Values) != 0 {
		return v, spec.Values[0]
	}
	return v, nil
}

func (f *recordFunction) constInt(e ast.Expr, want int64) bool {
	if e == nil {
		return false
	}
	v := f.pkg.TypesInfo.Types[e].Value
	if v == nil || v.Kind() != constant.Int {
		return false
	}
	n, ok := constant.Int64Val(v)
	return ok && n == want
}

func (f *recordFunction) addressedVar(e ast.Expr) *types.Var {
	if addr, ok := ast.Unparen(e).(*ast.UnaryExpr); ok && addr.Op == token.AND {
		return f.varOf(addr.X)
	}
	return nil
}

// reinterpret recognizes *(*T)(unsafe.Pointer(x)) using Go's resolved types
// for both conversions. Only the verified endian probe and record-copy matcher
// can consume this form.
func (f *recordFunction) reinterpret(e ast.Expr, t types.Type) (ast.Expr, bool) {
	deref, ok := ast.Unparen(e).(*ast.StarExpr)
	if !ok {
		return nil, false
	}
	cast, ok := ast.Unparen(deref.X).(*ast.CallExpr)
	info := f.pkg.TypesInfo
	if !ok || len(cast.Args) != 1 || !info.Types[cast.Fun].IsType() || !types.Identical(info.TypeOf(cast), types.NewPointer(t)) {
		return nil, false
	}
	raw, ok := ast.Unparen(cast.Args[0]).(*ast.CallExpr)
	if !ok || len(raw.Args) != 1 || !info.Types[raw.Fun].IsType() || !types.Identical(info.TypeOf(raw), types.Typ[types.UnsafePointer]) {
		return nil, false
	}
	return raw.Args[0], true
}

func (f *recordFunction) layoutEquivalent(check ast.Stmt, fast, portable []ast.Stmt) bool {
	if f.sig.Params().Len() != 1 || !recordIsSlice(f.sig.Params().At(0).Type()) {
		return false
	}
	buf := f.sig.Params().At(0)
	encode := f.sig.Recv() != nil
	var record types.Type
	if encode {
		ptr, ok := f.sig.Recv().Type().(*types.Pointer)
		if !ok || f.sig.Results().Len() != 0 || len(fast) != 2 {
			return false
		}
		record = ptr.Elem()
	} else {
		if f.sig.Results().Len() != 1 || len(fast) != 3 {
			return false
		}
		record = f.sig.Results().At(0).Type()
	}
	fields, ok := record.Underlying().(*types.Struct)
	if !ok || fields.NumFields() == 0 {
		return false
	}

	// Check the Go ABI of all supported gc targets. The endianness probe
	// restricts the memory path to little-endian hosts. Requiring the same
	// no-padding layout everywhere keeps this check independent of GOARCH.
	offsets, size, ok := f.fixedRecordOffsets(fields)
	if !ok || !f.layoutBounds(check, buf, size) {
		return false
	}
	array := types.NewArray(types.Typ[types.Byte], size)
	if encode {
		assign, ok := layoutAssign(fast[0])
		ret, returns := fast[1].(*ast.ReturnStmt)
		if !ok || !returns || len(ret.Results) != 0 {
			return false
		}
		dst, validDst := f.reinterpret(assign.Lhs[0], array)
		src, validSrc := f.reinterpret(assign.Rhs[0], array)
		if !validDst || !validSrc || !f.addressesFirstByte(dst, buf) || f.varOf(src) != f.sig.Recv() || len(portable) != fields.NumFields() {
			return false
		}
		for i, stmt := range portable {
			fld := fields.Field(i)
			e, ok := stmt.(*ast.ExprStmt)
			if !ok {
				return false
			}
			call, ok := ast.Unparen(e.X).(*ast.CallExpr)
			if !ok || len(call.Args) != 2 || !f.layoutEndian(call, buf, fld, offsets[i], true) {
				return false
			}
			sel, ok := ast.Unparen(call.Args[1]).(*ast.SelectorExpr)
			if !ok || f.varOf(sel.X) != f.sig.Recv() || f.calledObj(sel) != fld {
				return false
			}
		}
		return true
	}

	local, init := f.singleVar(fast[0])
	assign, ok := layoutAssign(fast[1])
	ret, returns := fast[2].(*ast.ReturnStmt)
	if local == nil || init != nil || !types.Identical(local.Type(), record) || !ok || !returns || len(ret.Results) != 1 || f.varOf(ret.Results[0]) != local {
		return false
	}
	dst, validDst := f.reinterpret(assign.Lhs[0], array)
	src, validSrc := f.reinterpret(assign.Rhs[0], array)
	if !validDst || !validSrc || f.addressedVar(dst) != local || !f.addressesFirstByte(src, buf) || len(portable) != 1 {
		return false
	}
	ret, ok = portable[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	lit, ok := ast.Unparen(ret.Results[0]).(*ast.CompositeLit)
	if !ok || !types.Identical(f.pkg.TypesInfo.TypeOf(lit), record) || len(lit.Elts) != fields.NumFields() {
		return false
	}
	// For the exact lowering, keep the portable evaluation in field order.
	for i, elt := range lit.Elts {
		pair, ok := elt.(*ast.KeyValueExpr)
		if !ok || f.varOf(pair.Key) != fields.Field(i) {
			return false
		}
		call, ok := ast.Unparen(pair.Value).(*ast.CallExpr)
		if !ok || !f.layoutEndian(call, buf, fields.Field(i), offsets[i], false) {
			return false
		}
	}
	return true
}

func layoutAssign(stmt ast.Stmt) (*ast.AssignStmt, bool) {
	a, ok := stmt.(*ast.AssignStmt)
	return a, ok && a.Tok == token.ASSIGN && len(a.Lhs) == 1 && len(a.Rhs) == 1
}

func recordFieldWidth(field *types.Var) int64 {
	if b, ok := field.Type().Underlying().(*types.Basic); ok {
		switch b.Kind() {
		case types.Uint16:
			return 2
		case types.Uint32:
			return 4
		case types.Uint64:
			return 8
		}
	}
	return 0
}

func (f *recordFunction) fixedRecordOffsets(st *types.Struct) ([]int64, int64, bool) {
	fields := make([]*types.Var, st.NumFields())
	expected := make([]int64, len(fields))
	var size int64
	for i := range fields {
		field := st.Field(i)
		width := recordFieldWidth(field)
		if width == 0 {
			return nil, 0, false
		}
		fields[i], expected[i] = field, size
		size += width
	}
	for _, arch := range []string{"386", "amd64", "arm", "arm64", "loong64", "mips", "mipsle", "mips64", "mips64le", "ppc64", "ppc64le", "riscv64", "s390x", "wasm"} {
		sizes := types.SizesFor("gc", arch)
		if sizes == nil || sizes.Sizeof(st) != size {
			return nil, 0, false
		}
		for i, offset := range sizes.Offsetsof(fields) {
			if offset != expected[i] {
				return nil, 0, false
			}
		}
	}
	return expected, size, true
}

func (f *recordFunction) layoutBounds(check ast.Stmt, buf *types.Var, size int64) bool {
	a, ok := layoutAssign(check)
	if !ok {
		return false
	}
	blank, ok := ast.Unparen(a.Lhs[0]).(*ast.Ident)
	if !ok || blank.Name != "_" {
		return false
	}
	e, ok := ast.Unparen(a.Rhs[0]).(*ast.IndexExpr)
	return ok && f.varOf(e.X) == buf && f.constInt(e.Index, size-1)
}

func (f *recordFunction) addressesFirstByte(e ast.Expr, buf *types.Var) bool {
	adr, ok := ast.Unparen(e).(*ast.UnaryExpr)
	if !ok || adr.Op != token.AND {
		return false
	}
	idx, ok := ast.Unparen(adr.X).(*ast.IndexExpr)
	return ok && f.varOf(idx.X) == buf && f.constInt(idx.Index, 0)
}

func (f *recordFunction) layoutEndian(call *ast.CallExpr, buf *types.Var, field *types.Var, offset int64, write bool) bool {
	fn, ok := f.calledObj(call.Fun).(*types.Func)
	if !ok || len(call.Args) == 0 {
		return false
	}
	width, isWrite := f.endian(fn, ast.Unparen(call.Fun))
	if width == 0 || int64(width) != recordFieldWidth(field) || write != isWrite {
		return false
	}
	span, ok := ast.Unparen(call.Args[0]).(*ast.SliceExpr)
	return ok && !span.Slice3 && f.varOf(span.X) == buf && f.constInt(span.Low, offset) && f.constInt(span.High, offset+int64(width))
}
