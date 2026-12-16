// Package library selects a closed set of pure Go functions for native callers.
// Its restricted value ABI is separate from Goany's program runtime.
package library

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

type Options struct {
	Dir, Exports, Backend, Output, Bindings string
	Check, Bytes, Records                   bool
}

type program struct {
	recordExports string
	pkg           *packages.Package
	functions     map[*types.Func]*ast.FuncDecl
	roots         map[*types.Func]bool
	order         []*types.Func
	seen          map[*types.Func]bool
	structs       map[string]*types.Struct
	bound         map[*types.Func]string
}

// Generate validates the complete selection before publishing a single artifact.
func Generate(o Options) error {
	if o.Dir == "" || o.Exports == "" {
		return fmt.Errorf("library requires -source and -exports")
	}
	if o.Backend != "cpp" && o.Backend != "rust" {
		return fmt.Errorf("library requires one backend, cpp or rust")
	}
	if !o.Check && (o.Output == "" || filepath.Base(o.Output) == ".") {
		return fmt.Errorf("library requires -output stem")
	}
	if o.Records && (o.Backend != "rust" || o.Bytes || o.Bindings != "") {
		return fmt.Errorf("-library-records requires the Rust backend without byte mode or native bindings")
	}
	if o.Bytes {
		if o.Backend != "rust" || o.Bindings != "" {
			return fmt.Errorf("-library-bytes requires the Rust backend without native bindings")
		}
		plan, err := checkByteLibrary(o.Dir, o.Exports)
		if err != nil {
			return err
		}
		src, err := emitRustBytes(plan)
		if err != nil || o.Check {
			return err
		}
		return publishLibrary(o.Output+".rs", src)
	}
	pkg, err := loadLibraryPackage(o.Dir)
	if err != nil {
		return err
	}
	p := &program{pkg: pkg, functions: make(map[*types.Func]*ast.FuncDecl), roots: make(map[*types.Func]bool), seen: make(map[*types.Func]bool), structs: make(map[string]*types.Struct), bound: make(map[*types.Func]string)}
	for _, file := range pkg.Syntax {
		if !o.Records && len(file.Imports) > 0 {
			imp := file.Imports[0]
			return p.at(imp, "library input must be self-contained (import %s)", imp.Path.Value)
		}
		for _, d := range file.Decls {
			if f, ok := d.(*ast.FuncDecl); ok {
				if !o.Records && f.Recv == nil && f.Name.Name == "init" {
					return p.at(f, "package initialization is unsupported")
				}
				if fn, ok := pkg.TypesInfo.Defs[f.Name].(*types.Func); ok {
					p.functions[fn] = f
				}
			}
		}
	}
	if o.Records {
		// The record renderer checks reachable package state and imports
		// during lowering, including in check-only mode.
		p.recordExports = o.Exports
	} else if err := p.selectValues(o); err != nil {
		return err
	}
	src, ext, err := p.emit(o.Backend)
	if err != nil || o.Check {
		return err
	}
	return publishLibrary(o.Output+ext, src)
}

func (p *program) selectValues(o Options) error {
	pkg := p.pkg
	for _, init := range pkg.TypesInfo.InitOrder {
		if pkg.TypesInfo.Types[init.Rhs].Value == nil {
			return p.at(init.Rhs, "nonconstant package initializer")
		}
	}
	if err := p.bind(o.Bindings); err != nil {
		return err
	}
	names := strings.Split(o.Exports, ",")
	sort.Strings(names)
	for _, name := range names {
		fn, ok := pkg.Types.Scope().Lookup(name).(*types.Func)
		if !ok || !fn.Exported() || p.roots[fn] || p.bound[fn] != "" {
			return fmt.Errorf("invalid, duplicate or bound export %q", name)
		}
		p.roots[fn] = true
		if err := p.visit(fn); err != nil {
			return err
		}
	}
	for f, native := range p.bound {
		target, _ := pkg.Types.Scope().Lookup(native).(*types.Func)
		if p.roots[target] {
			return fmt.Errorf("native binding %q conflicts with selected export", native)
		}
		if !p.seen[f] {
			return fmt.Errorf("unused binding %q", f.Name())
		}
	}
	return nil
}

func publishLibrary(dest, src string) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".goany-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(src)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}

func loadLibraryPackage(dir string) (*packages.Package, error) {
	pkgs, err := packages.Load(&packages.Config{Dir: dir, Mode: packages.LoadSyntax, BuildFlags: []string{"-mod=readonly"}}, ".")
	if err != nil {
		return nil, err
	}
	if len(pkgs) != 1 {
		return nil, fmt.Errorf("expected one package in %q", dir)
	}
	pkg := pkgs[0]
	if len(pkg.Errors) > 0 {
		return nil, fmt.Errorf("load selected package: %s", pkg.Errors[0])
	}
	if pkg.IllTyped || pkg.Types == nil {
		return nil, fmt.Errorf("ill-typed package %s", pkg.PkgPath)
	}
	return pkg, nil
}

func (p *program) at(n ast.Node, format string, args ...any) error {
	return fmt.Errorf("%s: %s", p.pkg.Fset.Position(n.Pos()), fmt.Sprintf(format, args...))
}

func (p *program) visit(fn *types.Func) error {
	if p.seen[fn] {
		return nil
	}
	p.seen[fn] = true
	d := p.functions[fn]
	if d == nil {
		return fmt.Errorf("unsupported callee %s", fn.FullName())
	}
	if p.bound[fn] != "" {
		p.order = append(p.order, fn)
		return nil
	}
	if d.Body == nil {
		return p.at(d, "%s requires a Go body or native binding", fn.Name())
	}
	sig := fn.Type().(*types.Signature)
	if sig.Recv() != nil || sig.TypeParams().Len() != 0 || sig.Variadic() || sig.Results().Len() != 1 || sig.Results().At(0).Name() != "" {
		return p.at(d, "unsupported signature for %s", fn.Name())
	}
	var err error
	info := p.pkg.TypesInfo
	ast.Inspect(d.Body, func(n ast.Node) bool {
		if err != nil {
			return false
		}
		switch x := n.(type) {
		case *ast.Ident:
			if v, ok := info.Uses[x].(*types.Var); ok && v.Pkg() != nil && v.Parent() == v.Pkg().Scope() {
				err = p.at(x, "global state %s", v.Name())
			}
		case *ast.CallExpr:
			if info.Types[x.Fun].IsType() {
				break
			}
			id, ok := ast.Unparen(x.Fun).(*ast.Ident)
			if !ok {
				err = p.at(x, "unsupported call")
				break
			}
			f, ok := info.Uses[id].(*types.Func)
			if !ok {
				err = p.at(x, "dynamic or builtin call is unsupported")
				break
			}
			err = p.visit(f)
		}
		return err == nil
	})
	if err == nil {
		p.order = append(p.order, fn)
	}
	return err
}

// The generated header includes <cstdint>. Macros expand even after
// namespace qualifiers, and function-like macros also collide with calls.
var integerMacro = regexp.MustCompile(`^((U?INT((_(FAST|LEAST))?(8|16|32|64)|PTR|MAX)|SIZE|PTRDIFF|SIG_ATOMIC|WCHAR|WINT)_(MIN|MAX|WIDTH)|U?INT(8|16|32|64|MAX)_C)$`)

func safeName(name string) bool {
	if integerMacro.MatchString(name) {
		return false
	}
	if !token.IsIdentifier(name) || name == "_" || strings.HasPrefix(name, "_") || strings.Contains(name, "__") {
		return false
	}
	for _, c := range name {
		if c > 127 {
			return false
		}
	}
	return !strings.Contains(" in gen static_cast typeid as async await become box move abstract macro unsized yield virtual priv typeof dyn static_assert const_cast dynamic_cast friend wchar_t char16_t char32_t thread_local mutable decltype alignas alignof and and_eq asm auto bitand bitor bool break case catch char class compl concept const constexpr continue crate default delete do double dyn enum explicit export extern false final float fn for friend if impl inline int let long loop match mod move mut namespace new noexcept not not_eq nullptr operator or or_eq override private protected pub public ref register reinterpret_cast requires return self Self short signed sizeof static struct super switch template this throw trait true try type typedef typename union unsafe unsigned use using virtual void volatile where while xor xor_eq std main ", " "+name+" ")
}
