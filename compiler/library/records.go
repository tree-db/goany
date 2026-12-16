package library

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

// recordLibrary lowers a closed, typed selection. Nonselected functions and
// package startup code have no Rust counterpart. Reachable global reads or
// writes are rejected, with the single layout-proof exception in records_layout.
type recordLibrary struct {
	pkg      *packages.Package
	decls    map[*types.Func]*ast.FuncDecl
	selected map[*types.Func]bool
	roots    map[*types.Func]string
	declared map[string]string
	skipped  map[*ast.IfStmt]bool
	err      error
}

func generateRecords(dir, exports string) (string, error) {
	pkg, err := loadLibraryPackage(dir)
	if err != nil {
		return "", err
	}
	r := &recordLibrary{
		pkg: pkg, decls: make(map[*types.Func]*ast.FuncDecl),
		selected: make(map[*types.Func]bool), roots: make(map[*types.Func]string),
		declared: make(map[string]string), skipped: make(map[*ast.IfStmt]bool),
	}
	for _, file := range pkg.Syntax {
		for _, d := range file.Decls {
			if f, ok := d.(*ast.FuncDecl); ok {
				r.decls[r.pkg.TypesInfo.Defs[f.Name].(*types.Func)] = f
			}
		}
	}
	names := strings.Split(exports, ",")
	sort.Strings(names)
	for _, name := range names {
		fn, receiver := r.lookup(name)
		if fn == nil || !fn.Exported() || r.roots[fn] != "" {
			return "", fmt.Errorf("invalid or duplicate record export %q", name)
		}
		r.roots[fn] = name
		if receiver != nil {
			r.valueType(receiver)
		}
		r.selected[fn] = true
	}

	var body strings.Builder
	emitted := make(map[*types.Func]bool)
	for len(emitted) < len(r.selected) && r.err == nil {
		var pending []*types.Func
		for fn := range r.selected {
			if !emitted[fn] {
				pending = append(pending, fn)
			}
		}
		sort.Slice(pending, func(i, j int) bool {
			return pending[i].FullName() < pending[j].FullName()
		})
		for _, fn := range pending {
			r.function(&body, fn)
			emitted[fn] = true
			if r.err != nil {
				break
			}
		}
	}
	if r.err != nil {
		return "", r.err
	}
	var out strings.Builder
	out.WriteString(recordPrelude)
	types := make([]string, 0, len(r.declared))
	for name := range r.declared {
		types = append(types, name)
	}
	sort.Strings(types)
	for _, name := range types {
		out.WriteString(r.declared[name])
	}
	out.WriteString(body.String())
	return out.String(), nil
}

const recordPrelude = `#![allow(non_snake_case, non_camel_case_types, unused_mut, unused_variables, unused_parens, unused_assignments, dead_code)]
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Trap {
    Bounds,
    Panic(&'static str),
}
#[cold]
#[inline(never)]
fn goany_record_trap(trap: Trap) -> ! {
    ::std::panic::panic_any(trap)
}
`

func (r *recordLibrary) lookup(export string) (*types.Func, types.Type) {
	recv, method, ok := strings.Cut(export, ".")
	if !ok {
		f, _ := r.pkg.Types.Scope().Lookup(export).(*types.Func)
		return f, nil
	}
	name, ok := r.pkg.Types.Scope().Lookup(recv).(*types.TypeName)
	if !ok || !name.Exported() {
		return nil, nil
	}
	n, ok := types.Unalias(name.Type()).(*types.Named)
	if !ok {
		return nil, nil
	}
	// Look up declared methods only. Embedded and promoted receivers cannot
	// accidentally select a method from a different record.
	for i := 0; i < n.NumMethods(); i++ {
		if f := n.Method(i); f.Name() == method {
			return f, name.Type()
		}
	}
	return nil, nil
}

func (r *recordLibrary) fail(pos token.Pos, format string, args ...any) string {
	if r.err == nil {
		r.err = fmt.Errorf("%s: %s", r.pkg.Fset.Position(pos), fmt.Sprintf(format, args...))
	}
	return ""
}

func recordPrimitive(name string) string { return "::core::primitive::" + name }

func (r *recordLibrary) valueType(t types.Type) string {
	if alias, ok := t.(*types.Alias); ok && alias.Obj().Pkg() == r.pkg.Types && alias.Obj().Parent() == r.pkg.Types.Scope() {
		name := alias.Obj().Name()
		target := r.valueType(alias.Rhs())
		if !safeName(name) || name == "Trap" {
			return r.fail(alias.Obj().Pos(), "unsupported record alias %s", name)
		}
		r.declared[name] = fmt.Sprintf("pub type %s = %s;\n", name, target)
		return name
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		name := n.Obj().Name()
		if n.Obj().Pkg() != r.pkg.Types || n.Obj().Parent() != r.pkg.Types.Scope() || !safeName(name) || name == "Trap" || n.TypeArgs().Len() != 0 || n.TypeParams().Len() != 0 {
			return r.fail(n.Obj().Pos(), "unsupported record type %s", t)
		}
		if _, exists := r.declared[name]; exists {
			return name
		}
		if st, ok := n.Underlying().(*types.Struct); ok {
			var out strings.Builder
			fmt.Fprintf(&out, "#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]\npub struct %s {\n", name)
			for i := 0; i < st.NumFields(); i++ {
				field := st.Field(i)
				if field.Embedded() || !safeName(field.Name()) {
					return r.fail(field.Pos(), "unsupported record field %s", field.Name())
				}
				fmt.Fprintf(&out, "    pub %s: %s,\n", field.Name(), r.valueType(field.Type()))
			}
			out.WriteString("}\n")
			r.declared[name] = out.String()
		} else if b, ok := n.Underlying().(*types.Basic); ok && b.Info()&types.IsInteger != 0 {
			target := r.valueType(b)
			r.declared[name] = fmt.Sprintf("pub type %s = %s;\n", name, target)
		} else {
			return r.fail(n.Obj().Pos(), "unsupported record type %s", t)
		}
		return name
	}
	if b, ok := types.Unalias(t).(*types.Basic); ok {
		if s := scalar(b, true); s != "" {
			return recordPrimitive(s)
		}
		switch b.Kind() {
		case types.Int, types.UntypedInt, types.UntypedRune:
			return recordPrimitive("isize")
		case types.Uint:
			return recordPrimitive("usize")
		case types.Int8:
			return recordPrimitive("i8")
		case types.Int16:
			return recordPrimitive("i16")
		case types.Int32:
			return recordPrimitive("i32")
		case types.Int64:
			return recordPrimitive("i64")
		case types.UntypedBool:
			return recordPrimitive("bool")
		}
	}
	return r.fail(token.NoPos, "unsupported record value type %s", t)
}

func recordIsSlice(t types.Type) bool {
	s, ok := types.Unalias(t).(*types.Slice)
	return ok && types.Identical(s.Elem(), types.Typ[types.Byte])
}

func recordResult(sig *types.Signature) (types.Type, bool) {
	switch results := sig.Results(); results.Len() {
	case 0:
		return nil, false
	case 1:
		return results.At(0).Type(), false
	case 2:
		return results.At(0).Type(), types.Identical(results.At(1).Type(), types.Universe.Lookup("error").Type())
	default:
		return nil, false
	}
}

func (r *recordLibrary) name(fn *types.Func) string {
	name := fn.Name()
	if !safeName(name) || name == "Trap" {
		return r.fail(fn.Pos(), "unsupported Rust record function name %s", name)
	}
	if fn.Type().(*types.Signature).Recv() == nil && r.roots[fn] == "" {
		return "goany_fn_" + name
	}
	return name
}

type recordFunction struct {
	*recordLibrary
	decl   *ast.FuncDecl
	sig    *types.Signature
	locals map[*types.Var]string
	bufs   map[*types.Var]bool // A true entry requires an exclusive Rust borrow.
}

func (r *recordLibrary) function(out *strings.Builder, fn *types.Func) {
	d := r.decls[fn]
	if d == nil || d.Body == nil {
		r.fail(fn.Pos(), "unsupported external or bodyless record callee %s", fn.FullName())
		return
	}
	sig := fn.Type().(*types.Signature)
	result, fallible := recordResult(sig)
	if sig.TypeParams().Len() != 0 || sig.RecvTypeParams().Len() != 0 || sig.Variadic() || (sig.Results().Len() > 1 && !fallible) {
		r.fail(d.Pos(), "unsupported record signature %s", sig)
		return
	}
	for i := 0; i < sig.Results().Len(); i++ {
		if sig.Results().At(i).Name() != "" {
			r.fail(d.Pos(), "named record results are unsupported")
			return
		}
	}
	f := &recordFunction{recordLibrary: r, decl: d, sig: sig, locals: make(map[*types.Var]string), bufs: make(map[*types.Var]bool)}
	if !f.verifyLayouts() {
		return
	}
	ret := "()"
	if result != nil {
		ret = r.valueType(result)
	}
	if fallible {
		ret = "::core::result::Result<" + ret + ", ::std::string::String>"
	}
	var params []string
	pad := ""
	if recv := sig.Recv(); recv != nil {
		t := recv.Type()
		param := "mut self"
		if p, ok := t.(*types.Pointer); ok {
			t, param = p.Elem(), "&self"
		}
		if _, ok := t.Underlying().(*types.Struct); !ok {
			r.fail(recv.Pos(), "record receiver must be a named struct")
			return
		}
		fmt.Fprintf(out, "impl %s {\n", r.valueType(t))
		f.locals[recv] = "self"
		params = append(params, param)
		pad = "    "
	}
	for i := 0; i < sig.Params().Len(); i++ {
		param := sig.Params().At(i)
		var t string
		if recordIsSlice(param.Type()) {
			if param.Name() == "" || param.Name() == "_" {
				r.fail(param.Pos(), "byte buffer parameters must be named")
				return
			}
			f.bufs[param] = f.writesBuffer(param)
			t = "&[" + recordPrimitive("u8") + "]"
			if f.bufs[param] {
				t = "&mut [" + recordPrimitive("u8") + "]"
			}
		} else {
			t = r.valueType(param.Type())
		}
		params = append(params, "mut "+f.local(param)+": "+t)
	}
	visibility := ""
	if r.roots[fn] != "" {
		visibility = "pub "
	}
	fmt.Fprintf(out, "%s#[inline]\n%s%sfn %s(%s) -> %s ", pad, pad, visibility, r.name(fn), strings.Join(params, ", "), ret)
	f.block(out, d.Body, pad)
	if sig.Recv() != nil {
		out.WriteString("}\n")
	}
}

func (f *recordFunction) local(v *types.Var) string {
	if s, exists := f.locals[v]; exists {
		return s
	}
	s := fmt.Sprintf("v%d", len(f.locals))
	f.locals[v] = s
	return s
}

func (f *recordFunction) varOf(e ast.Expr) *types.Var {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	v, _ := f.pkg.TypesInfo.ObjectOf(id).(*types.Var)
	return v
}
