// syntax_checker.go provides GoAny syntax validation.
// It rejects Go constructs that are not supported by the GoAny transpiler.
// This is a simple handwritten checker that explicitly lists unsupported constructs.
package compiler

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"strings"

	"golang.org/x/tools/go/packages"
)

// SyntaxChecker validates constructs against GoAny syntax rules
type SyntaxChecker struct {
	Emitter
	pkg *packages.Package
}

// reportSyntaxError reports an unsupported construct and exits
func (sc *SyntaxChecker) reportSyntaxError(pos token.Pos, construct, description string) {
	var filename string
	var line, col int

	if sc.pkg != nil && sc.pkg.Fset != nil && pos.IsValid() {
		position := sc.pkg.Fset.Position(pos)
		filename = position.Filename
		line = position.Line
		col = position.Column
	}

	fmt.Printf("\033[31m\033[1mSyntax error: %s\033[0m\n", construct)

	if filename != "" && line > 0 {
		fmt.Printf("  \033[36m-->\033[0m %s:%d:%d\n", filename, line, col)

		if sourceLine := readSourceLine(filename, line); sourceLine != "" {
			fmt.Printf("   \033[90m%4d |\033[0m %s\n", line, sourceLine)

			if col > 0 {
				padding := strings.Repeat(" ", col-1)
				fmt.Printf("   \033[90m     |\033[0m \033[31m%s^\033[0m\n", padding)
			}
		}
	}

	fmt.Printf("  %s\n", description)
	fmt.Println()
	os.Exit(-1)
}

// readSourceLine reads a specific line from a file
func readSourceLine(filename string, lineNum int) string {
	file, err := os.Open(filename)
	if err != nil {
		return ""
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	currentLine := 0
	for scanner.Scan() {
		currentLine++
		if currentLine == lineNum {
			return scanner.Text()
		}
	}
	return ""
}

func (sc *SyntaxChecker) PreVisitPackage(pkg *packages.Package, indent int) {
	sc.pkg = pkg
}

// --- Unsupported Go constructs ---

// A declaration implemented in assembly has a typed nil *ast.BlockStmt.
// Report it before the common visitor attempts to walk the body.
func (sc *SyntaxChecker) PreVisitFuncDecl(fn *ast.FuncDecl, indent int) {
	if fn.Body == nil {
		sc.reportSyntaxError(fn.Pos(), "external declaration", fn.Name.Name+" requires a Go body for program translation.")
	}
}

// Pointer lowering propagates pools within one package. An imported call
// cannot supply the callee's pool or unpack the extra return value.
func (sc *SyntaxChecker) PreVisitCallExpr(call *ast.CallExpr, indent int) {
	var id *ast.Ident
	callee := ast.Unparen(call.Fun)
	switch f := callee.(type) {
	case *ast.IndexExpr:
		callee = ast.Unparen(f.X)
	case *ast.IndexListExpr:
		callee = ast.Unparen(f.X)
	}
	switch f := callee.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return
	}
	fn, ok := sc.pkg.TypesInfo.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg() == sc.pkg.Types {
		return
	}
	dep := sc.pkg.Imports[fn.Pkg().Path()]
	if dep == nil {
		// A method can belong to a package reached only through its receiver.
		packages.Visit([]*packages.Package{sc.pkg}, func(p *packages.Package) bool {
			if p.Types == fn.Pkg() {
				dep = p
			}
			return dep == nil
		}, nil)
	}
	if dep == nil || dep.Module == nil || strings.HasPrefix(dep.Module.Path, "runtime/") {
		return
	}
	sig, ok := sc.pkg.TypesInfo.TypeOf(call.Fun).(*types.Signature)
	if !ok {
		return
	}
	for i := 0; i < sig.Results().Len(); i++ {
		if _, ptr := sig.Results().At(i).Type().Underlying().(*types.Pointer); ptr {
			sc.reportSyntaxError(call.Pos(), "imported pointer result", fn.FullName()+" returns a pointer across a package boundary. Pointer pools are package-local.")
		}
	}
}

func (sc *SyntaxChecker) PreVisitGoStmt(node *ast.GoStmt, indent int) {
	sc.reportSyntaxError(node.Pos(), "unsupported construct",
		"Goroutines (go keyword) are not supported.\n  GoAny targets languages without built-in goroutine equivalents.")
}

// Defer statements are handled by LangSemaLoweringPass.transformDefer.
// func (sc *SyntaxChecker) PreVisitDeferStmt — intentionally removed.

func (sc *SyntaxChecker) PreVisitSelectStmt(node *ast.SelectStmt, indent int) {
	sc.reportSyntaxError(node.Pos(), "unsupported construct",
		"Select statements are not supported.\n  Select requires channel support which is not available.")
}

func (sc *SyntaxChecker) PreVisitSendStmt(node *ast.SendStmt, indent int) {
	sc.reportSyntaxError(node.Pos(), "unsupported construct",
		"Channel send statements are not supported.\n  Channels are not available in GoAny.")
}

func (sc *SyntaxChecker) PreVisitChanType(node *ast.ChanType, indent int) {
	sc.reportSyntaxError(node.Pos(), "unsupported construct",
		"Channel types are not supported.\n  Channels have no equivalent in target languages.")
}

// Variadic parameters (...T) are handled by LangSemaLoweringPass.transformVariadics.
func (sc *SyntaxChecker) PreVisitEllipsis(node *ast.Ellipsis, indent int) {
}

func (sc *SyntaxChecker) PreVisitBranchStmt(node *ast.BranchStmt, indent int) {
	if node.Label != nil {
		sc.reportSyntaxError(node.Pos(), "unsupported construct",
			fmt.Sprintf("Labeled %s statements are not supported.\n  Use structured control flow instead.", node.Tok))
	}
	if node.Tok == token.FALLTHROUGH {
		sc.reportSyntaxError(node.Pos(), "unsupported construct",
			"Fallthrough in switch statements is not supported.\n  Use explicit case values or restructure the switch logic.")
	}
}

func (sc *SyntaxChecker) PreVisitLabeledStmt(node *ast.LabeledStmt, indent int) {
	sc.reportSyntaxError(node.Pos(), "unsupported construct",
		fmt.Sprintf("Labeled statements ('%s:') are not supported.\n  The transpiler cannot generate correct code for labeled blocks.\n  Use structured control flow instead.", node.Label.Name))
}

func (sc *SyntaxChecker) PreVisitArrayType(node ast.ArrayType, indent int) {
	// Fixed-size arrays [N]T are not supported, only slices []T
	if node.Len != nil {
		sc.reportSyntaxError(node.Pos(), "unsupported construct",
			"Fixed-size arrays ([N]T) are not supported.\n  Use slices ([]T) instead.")
	}
}
