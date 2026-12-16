package library

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

// escapeRange recognizes a borrowed byte range that appends every byte and
// inserts one constant byte immediately after each occurrence of a marker.
func (e *rustBytes) escapeRange(s *ast.RangeStmt) bool {
	if s.Tok != token.DEFINE || len(s.Body.List) != 2 {
		return false
	}
	variable := func(x ast.Expr) *types.Var {
		id, ok := x.(*ast.Ident)
		if !ok {
			return nil
		}
		v, _ := e.info.ObjectOf(id).(*types.Var)
		return v
	}
	src, item := variable(s.X), variable(s.Value)
	if src == nil || item == nil || !byteSlice(src.Type()) || e.fn.Owned[src] {
		return false
	}
	branch, ok := s.Body.List[0].(*ast.IfStmt)
	if !ok || branch.Init != nil || branch.Else != nil || len(branch.Body.List) != 2 {
		return false
	}
	cond, ok := branch.Cond.(*ast.BinaryExpr)
	if !ok || cond.Op != token.EQL || variable(cond.X) != item {
		return false
	}
	next, ok := branch.Body.List[1].(*ast.BranchStmt)
	if !ok || next.Tok != token.CONTINUE || next.Label != nil {
		return false
	}
	appended := func(stmt ast.Stmt, argc int) (*types.Var, []ast.Expr) {
		st, ok := stmt.(*ast.AssignStmt)
		if !ok || st.Tok != token.ASSIGN || len(st.Lhs) != 1 || len(st.Rhs) != 1 {
			return nil, nil
		}
		call, ok := st.Rhs[0].(*ast.CallExpr)
		if !ok || e.Calls[call].Op != byteAppend || call.Ellipsis.IsValid() || len(call.Args) != argc {
			return nil, nil
		}
		dst := variable(st.Lhs[0])
		if dst == nil || !e.fn.Owned[dst] || variable(call.Args[0]) != dst {
			return nil, nil
		}
		return dst, call.Args
	}
	dst, plain := appended(s.Body.List[1], 2)
	other, escaped := appended(branch.Body.List[0], 3)
	if dst == nil || dst != other || variable(plain[1]) != item {
		return false
	}
	marker, first, second := e.info.Types[cond.Y].Value, e.info.Types[escaped[1]].Value, e.info.Types[escaped[2]].Value
	for _, v := range []constant.Value{marker, first, second} {
		if v == nil || v.Kind() != constant.Int {
			return false
		}
	}
	if !constant.Compare(marker, token.EQL, first) {
		return false
	}
	e.line("{let input=%s;", e.view(s.X))
	e.line("if !input.is_empty() { let buf=%s.get_or_insert_with(Vec::new);", e.id(dst))
	// Prove the worst case fits before doubling the length. Each step
	// advances by at most two and both stores remain in initialized
	// storage. The speculative escape byte is overwritten or truncated.
	e.line("if input.len()<=(buf.capacity()-buf.len())/2 {")
	e.line("let mut pos=buf.len(); buf.resize(pos+2*input.len(),0);")
	e.line("for &b in input {buf[pos]=b; buf[pos+1]=%su8; pos+=1+(b==%su8) as usize;}", second.ExactString(), marker.ExactString())
	e.line("buf.truncate(pos); } else {")
	e.line("for &b in input { if b==%su8 { buf.extend_from_slice(&[b,%su8]); } else { buf.push(b); } }", marker.ExactString(), second.ExactString())
	e.line("}}}")
	return true
}
