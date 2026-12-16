package library

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// renderer only handles the checked, pure value subset. Never fall through
// to emitting raw Go tokens for unsupported AST forms.
type renderer struct {
	*program
	rust bool
	ids  map[*types.Var]string
	err  error
}

func (p *program) emit(backend string) (string, string, error) {
	if p.recordExports != "" {
		src, err := p.emitRecords()
		return src, ".rs", err
	}
	r := &renderer{program: p, rust: backend == "rust", ids: make(map[*types.Var]string)}
	var decl, code, out strings.Builder
	ext := ".hpp"
	if r.rust {
		ext = ".rs"
		out.WriteString("#![allow(non_snake_case, unused_mut, unused_variables, unused_parens, unused_assignments)]\n")
	}
	if !r.rust {
		out.WriteString("#pragma once\n#include <cstdint>\n")
	}
	for _, fn := range p.order {
		sig := fn.Type().(*types.Signature)
		result := r.typ(sig.Results().At(0).Type())
		var params []string
		for i := 0; i < sig.Params().Len(); i++ {
			v := sig.Params().At(i)
			name, t := r.local(v), r.typ(v.Type())
			if r.rust {
				params = append(params, "mut "+name+": "+t)
			} else {
				params = append(params, t+" "+name)
			}
		}
		args := strings.Join(params, ", ")
		if native := p.bound[fn]; native != "" {
			if !r.rust {
				fmt.Fprintf(&out, "%s %s(%s);\n", result, native, args)
			}
			continue
		}
		name := r.function(fn)
		if r.rust {
			if p.roots[fn] {
				code.WriteString("pub ")
			}
			fmt.Fprintf(&code, "fn %s(%s) -> %s ", name, args, result)
		} else {
			signature := "inline " + result + " " + name + "(" + args + ")"
			decl.WriteString(signature + ";\n")
			code.WriteString(signature + " ")
		}
		r.block(&code, p.functions[fn].Body, "")
		if r.err != nil {
			return "", "", p.at(p.functions[fn], "%v", r.err)
		}
	}
	if !r.rust {
		out.WriteString("namespace goany {\n")
	}
	var names []string
	for k := range p.structs {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		st := p.structs[name]
		if r.rust {
			out.WriteString("#[derive(Clone, Copy)]\npub ")
		}
		fmt.Fprintf(&out, "struct %s {\n", name)
		for i := 0; i < st.NumFields(); i++ {
			f := st.Field(i)
			t := scalar(f.Type(), r.rust)
			if t == "" || !safeName(f.Name()) || !f.Exported() || f.Embedded() {
				return "", "", fmt.Errorf("unsupported field %s.%s", name, f.Name())
			}
			if r.rust {
				fmt.Fprintf(&out, "    pub %s: %s,\n", f.Name(), t)
			} else {
				fmt.Fprintf(&out, "    %s %s{};\n", t, f.Name())
			}
		}
		if r.rust {
			out.WriteString("}\n")
		} else {
			out.WriteString("};\n")
		}
	}
	out.WriteString(decl.String())
	out.WriteString(code.String())
	if !r.rust {
		out.WriteString("} // namespace goany\n")
	}
	return out.String(), ext, nil
}

func scalar(t types.Type, rust bool) string {
	b, ok := types.Unalias(t).(*types.Basic)
	if !ok {
		return ""
	}
	var bits string
	switch b.Kind() {
	case types.Bool:
		return "bool"
	case types.Uint8:
		bits = "8"
	case types.Uint16:
		bits = "16"
	case types.Uint32:
		bits = "32"
	case types.Uint64:
		bits = "64"
	default:
		return ""
	}
	if rust {
		return "u" + bits
	}
	return "std::uint" + bits + "_t"
}

func (r *renderer) typ(t types.Type) string {
	if s := scalar(t, r.rust); s != "" {
		return s
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		if st, ok := n.Underlying().(*types.Struct); ok && n.Obj().Pkg() == r.pkg.Types && n.TypeArgs().Len() == 0 && n.Obj().Parent() == r.pkg.Types.Scope() && safeName(n.Obj().Name()) {
			// Exported names cannot collide with vN, helperN or Rust scalar
			// names. Give private structs a disjoint, deterministic prefix.
			name := n.Obj().Name()
			if !n.Obj().Exported() {
				name = "goany_type_" + name
			}
			r.structs[name] = st
			return name
		}
	}
	return r.fail("unsupported library type %s", t)
}

func (r *renderer) fail(format string, v ...any) string {
	if r.err == nil {
		r.err = fmt.Errorf(format, v...)
	}
	return ""
}

func (r *renderer) local(v *types.Var) string {
	if s, ok := r.ids[v]; ok {
		return s
	}
	s := fmt.Sprintf("v%d", len(r.ids))
	r.ids[v] = s
	return s
}

func (r *renderer) function(fn *types.Func) string {
	if native := r.bound[fn]; native != "" {
		if r.rust {
			return "crate::" + native
		}
		return "::" + native
	}
	if r.roots[fn] {
		if !safeName(fn.Name()) {
			return r.fail("unsupported export name %s", fn.Name())
		}
		return fn.Name()
	}
	return fmt.Sprintf("helper%d", slices.Index(r.order, fn))
}

func (r *renderer) block(w *strings.Builder, b *ast.BlockStmt, pad string) {
	w.WriteString("{\n")
	for _, stmt := range b.List {
		if r.err != nil {
			return
		}
		ind := pad + "    "
		w.WriteString(ind)
		switch s := stmt.(type) {
		case *ast.ReturnStmt:
			if len(s.Results) != 1 {
				r.fail("expected single return")
				return
			}
			w.WriteString("return " + r.expr(s.Results[0]) + ";\n")
		case *ast.IfStmt:
			if s.Init != nil {
				r.fail("unsupported if initializer")
				return
			}
			w.WriteString("if (" + r.expr(s.Cond) + ") ")
			r.block(w, s.Body, ind)
			if s.Else != nil {
				alt, ok := s.Else.(*ast.BlockStmt)
				if !ok {
					r.fail("unsupported else form")
					return
				}
				w.WriteString(ind + "else ")
				r.block(w, alt, ind)
			}
		case *ast.AssignStmt:
			if len(s.Lhs) != 1 || len(s.Rhs) != 1 {
				r.fail("unsupported multi-assignment")
				return
			}
			id, ok := s.Lhs[0].(*ast.Ident)
			if !ok {
				r.fail("assignment requires a variable")
				return
			}
			v, ok := r.pkg.TypesInfo.ObjectOf(id).(*types.Var)
			if !ok {
				r.fail("unsupported assignment")
				return
			}
			name := r.local(v)
			val := r.expr(s.Rhs[0])
			switch s.Tok {
			case token.DEFINE:
				t := r.typ(v.Type())
				if r.rust {
					name = "let mut " + name + ": " + t
				} else {
					name = t + " " + name
				}
			case token.ASSIGN:
			case token.OR_ASSIGN, token.AND_ASSIGN, token.XOR_ASSIGN, token.AND_NOT_ASSIGN, token.ADD_ASSIGN, token.SUB_ASSIGN, token.MUL_ASSIGN:
				val = r.binary(s.Tok-token.ADD_ASSIGN+token.ADD, v.Type(), name, val)
			default:
				r.fail("unsupported assignment %s", s.Tok)
			}
			w.WriteString(name + " = " + val + ";\n")
		default:
			r.fail("unsupported statement %T", stmt)
		}
	}
	w.WriteString(pad + "}\n")
}

func (r *renderer) expr(e ast.Expr) string {
	info := r.pkg.TypesInfo
	tv := info.Types[e]
	if tv.Value != nil {
		if tv.Type == nil {
			return r.fail("constant lacks type")
		}
		value := tv.Value.ExactString()
		if b, ok := types.Unalias(tv.Type).(*types.Basic); ok {
			if b.Info()&types.IsBoolean != 0 {
				return value
			}
			if b.Info()&types.IsInteger != 0 {
				if strings.HasPrefix(value, "-") {
					return r.fail("negative constant")
				}
				if b.Info()&types.IsUntyped != 0 || b.Kind() == types.Int {
					return value
				}
				if r.rust {
					return value + r.typ(tv.Type)
				}
				return r.cast(tv.Type, value+"ULL")
			}
		}
		return r.fail("unsupported constant %v", tv.Type)
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return r.expr(x.X)
	case *ast.Ident:
		v, ok := info.Uses[x].(*types.Var)
		if !ok {
			return r.fail("unknown identifier %s", x.Name)
		}
		return r.local(v)
	case *ast.SelectorExpr:
		sel := info.Selections[x]
		if sel == nil || sel.Kind() != types.FieldVal || len(sel.Index()) != 1 || sel.Indirect() {
			return r.fail("unsupported selector")
		}
		return r.expr(x.X) + "." + x.Sel.Name
	case *ast.CallExpr:
		if info.Types[x.Fun].IsType() {
			if len(x.Args) != 1 || scalar(tv.Type, r.rust) == "" {
				return r.fail("unsupported conversion")
			}
			return r.cast(tv.Type, r.expr(x.Args[0]))
		}
		id, ok := ast.Unparen(x.Fun).(*ast.Ident)
		if !ok {
			return r.fail("expected static callee")
		}
		f, ok := info.Uses[id].(*types.Func)
		if !ok {
			return r.fail("expected function")
		}
		var args []string
		for _, a := range x.Args {
			args = append(args, r.expr(a))
		}
		return r.function(f) + "(" + strings.Join(args, ", ") + ")"
	case *ast.UnaryExpr:
		a := r.expr(x.X)
		switch x.Op {
		case token.NOT:
			return "(!" + a + ")"
		case token.XOR:
			if r.rust {
				return "(!" + a + ")"
			}
			return r.cast(tv.Type, "~"+a)
		}
	case *ast.BinaryExpr:
		if _, ok := info.TypeOf(x.X).Underlying().(*types.Struct); ok {
			return r.fail("unsupported struct comparison")
		}
		if x.Op == token.SHL || x.Op == token.SHR {
			// A shift can have an untyped integral count written as 1.0.
			// Inspect the checked constant rather than parsing target syntax.
			count := info.Types[x.Y]
			b, ok := types.Unalias(count.Type).(*types.Basic)
			if !ok || b.Info()&types.IsUntyped == 0 || count.Value == nil {
				return r.fail("shift requires an untyped constant count")
			}
			return r.binary(x.Op, tv.Type, r.expr(x.X), constant.ToInt(count.Value).ExactString())
		}
		return r.binary(x.Op, tv.Type, r.expr(x.X), r.expr(x.Y))
	}
	return r.fail("unsupported expression %T", e)
}

func (r *renderer) cast(t types.Type, s string) string {
	if r.rust {
		return "((" + s + ") as " + r.typ(t) + ")"
	}
	return "static_cast<" + r.typ(t) + ">(" + s + ")"
}

func (r *renderer) binary(op token.Token, t types.Type, a, b string) string {
	switch op {
	case token.LAND, token.LOR, token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return "(" + a + " " + op.String() + " " + b + ")"
	case token.AND_NOT:
		if r.rust {
			b = "(!" + b + ")"
		} else {
			b = "(~" + b + ")"
		}
		op = token.AND
	case token.OR, token.AND, token.XOR:
	case token.ADD, token.SUB, token.MUL:
		if r.rust {
			method := map[token.Token]string{token.ADD: "add", token.SUB: "sub", token.MUL: "mul"}[op]
			return "(" + a + ").wrapping_" + method + "(" + b + ")"
		}
		a = "static_cast<std::uint64_t>(" + a + ")"
	case token.SHL, token.SHR:
		// Go allows oversized counts. Only constant counts are supported, so
		// never duplicate a runtime expression or invoke an undefined C++ shift.
		count, err := strconv.ParseUint(b, 10, 64)
		if err != nil {
			return r.fail("shift requires an untyped constant count")
		}
		width := types.SizesFor("gc", "amd64").Sizeof(t) * 8
		if count >= uint64(width) {
			// Preserve calls (including native hooks) in the discarded operand.
			zero := r.cast(t, "0")
			if r.rust {
				return "{ let _ = " + a + "; " + zero + " }"
			}
			return "(static_cast<void>(" + a + "), " + zero + ")"
		}
		if !r.rust {
			a = "static_cast<std::uint64_t>(" + a + ")"
		}
	default:
		return r.fail("unsupported operator %s", op)
	}
	return r.cast(t, "("+a+" "+op.String()+" "+b+")")
}
