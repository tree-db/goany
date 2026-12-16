package compiler

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"log"

	"golang.org/x/tools/go/packages"
)

// The target languages disagree with Go about the precedence of bitwise
// operators. Group bitwise operands as they appear in the Go syntax tree.
func groupBitwiseOperand(parent token.Token, child ast.Expr, emitted IRNode) IRNode {
	if binary, ok := child.(*ast.BinaryExpr); ok &&
		(isBitwiseOperator(parent) || isBitwiseOperator(binary.Op)) &&
		parent != binary.Op {
		return IRTree(ParenExpression, KindExpr, Leaf(LeftParen, "("), emitted, Leaf(RightParen, ")"))
	}
	return emitted
}

func isBitwiseOperator(op token.Token) bool {
	switch op {
	case token.AND, token.OR, token.XOR, token.AND_NOT, token.SHL, token.SHR:
		return true
	}
	return false
}

// A map target needs a hash-map read, update, and writeback. The backends'
// ordinary map-assignment paths only perform the write.
func nativeCompoundMapTarget(expr ast.Expr, exprType func(ast.Expr) types.Type) bool {
	switch target := ast.Unparen(expr).(type) {
	case *ast.IndexExpr:
		if t := exprType(target.X); t != nil {
			if _, ok := t.Underlying().(*types.Map); ok {
				return true
			}
		}
		return nativeCompoundMapTarget(target.X, exprType)
	case *ast.SelectorExpr:
		return nativeCompoundMapTarget(target.X, exprType)
	}
	return false
}

func unsupportedNativeOperator(pkg *packages.Package, pos token.Pos, message string) {
	if pkg != nil && pkg.Fset != nil {
		log.Fatalf("%s: %s", pkg.Fset.Position(pos), message)
	}
	log.Fatal(message)
}

// Both JS and Rust preserve wrapper nodes while collecting assignment targets.
func unparenNativeTarget(target IRNode) IRNode {
	for target.Type == ParenExpression && len(target.Children) == 3 {
		target = target.Children[1]
	}
	return target
}

// Use the type checker's exact integer value before target-language promotions
// or shift-count masking can change a compile-time operand.
func exactInteger(pkg *packages.Package, expr ast.Expr) (string, bool) {
	if pkg != nil && pkg.TypesInfo != nil {
		if v := pkg.TypesInfo.Types[expr].Value; v != nil && v.Kind() == constant.Int {
			return v.ExactString(), true
		}
	}
	return "", false
}

// Go accepts integral untyped floating-point constants in shift counts.
// Keep this conversion local to shifts so ordinary floating expressions
// keep their type.
func exactShiftCount(pkg *packages.Package, expr ast.Expr) (string, bool) {
	if pkg != nil && pkg.TypesInfo != nil {
		if v := pkg.TypesInfo.Types[expr].Value; v != nil {
			if count := constant.ToInt(v); count.Kind() == constant.Int {
				return count.ExactString(), true
			}
		}
	}
	return "", false
}

// Field selection from a local has stable storage. An indexed element or
// temporary may expire if a later argument reallocates its container.
func nativeStableTarget(expr ast.Expr) bool {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return true
	case *ast.SelectorExpr:
		return nativeStableTarget(x.X)
	}
	return false
}

// Delay pure index reads until after the RHS, including arithmetic like i+1.
// A call or receive has its own evaluation order and must stay before the RHS.
func nativeDeferredIndex(pkg *packages.Package, expr ast.Expr) bool {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident, *ast.BasicLit:
		return true
	case *ast.SelectorExpr:
		return nativeDeferredIndex(pkg, x.X)
	case *ast.IndexExpr:
		return nativeDeferredIndex(pkg, x.X) && nativeDeferredIndex(pkg, x.Index)
	case *ast.BinaryExpr:
		return nativeDeferredIndex(pkg, x.X) && nativeDeferredIndex(pkg, x.Y)
	case *ast.CallExpr:
		// Type conversions have call syntax but only their operands can
		// introduce effects. Do not delay a conversion of an actual call.
		return pkg != nil && pkg.TypesInfo != nil && pkg.TypesInfo.Types[x.Fun].IsType() &&
			len(x.Args) == 1 && nativeDeferredIndex(pkg, x.Args[0])
	case *ast.UnaryExpr:
		return x.Op != token.ARROW && nativeDeferredIndex(pkg, x.X)
	}
	return false
}
