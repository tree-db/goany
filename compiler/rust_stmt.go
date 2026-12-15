package compiler

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

// ============================================================
// Expression Statements
// ============================================================

func (e *RustEmitter) PreVisitExprStmt(node *ast.ExprStmt, indent int) {
	e.indent = indent
}

func (e *RustEmitter) PostVisitExprStmtX(node ast.Expr, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitExprStmtX))
	for _, t := range tokens {
		e.fs.AddTree(t)
	}
}

func (e *RustEmitter) PostVisitExprStmt(node *ast.ExprStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitExprStmt))
	ind := rustIndent(indent / 2)
	var children []IRNode
	children = append(children, Leaf(WhiteSpace, ind))
	if len(tokens) >= 1 {
		children = append(children, tokens[0])
	}
	children = append(children, Leaf(Semicolon, ";"), Leaf(NewLine, "\n"))
	e.fs.AddTree(IRTree(ExprStatement, KindStmt, children...))
}

// ============================================================
// Assignment Statements
// ============================================================

func (e *RustEmitter) PreVisitAssignStmt(node *ast.AssignStmt, indent int) {
	e.indent = indent
	e.assignmentStack = append(e.assignmentStack, e.rustAssignment)
	e.rustAssignment = rustAssignment{}

	// Track LHS name for compound assignment clone insertion
	switch node.Tok {
	case token.ADD_ASSIGN, token.SUB_ASSIGN, token.MUL_ASSIGN, token.QUO_ASSIGN,
		token.REM_ASSIGN, token.AND_ASSIGN, token.OR_ASSIGN, token.XOR_ASSIGN,
		token.SHL_ASSIGN, token.SHR_ASSIGN:
		if len(node.Lhs) == 1 {
			if ident, ok := node.Lhs[0].(*ast.Ident); ok {
				lhsType := e.getExprGoType(node.Lhs[0])
				if lhsType != nil && !isCopyType(lhsType) {
					e.compoundAssignLhsName = ident.Name
				}
			}
		}
	}

	// Track LHS names for move optimization
	if e.Opt.OptimizeMoves && len(node.Lhs) >= 1 && len(node.Rhs) == 1 {
		e.Opt.currentAssignLhsNames = make(map[string]bool)
		for _, lhs := range node.Lhs {
			if ident, ok := lhs.(*ast.Ident); ok {
				e.Opt.currentAssignLhsNames[ident.Name] = true
			}
		}
		// Build call arg ident counts for the RHS call
		if callExpr, ok := node.Rhs[0].(*ast.CallExpr); ok {
			counts := CollectCallArgIdentCounts(callExpr.Args, e.pkg)
			e.Opt.currentCallArgIdentsStack = append(e.Opt.currentCallArgIdentsStack, counts)
		}
		// Analyze for temp extraction and std::mem::take
		e.Opt.analyzeMoveOptExtraction(node)
		e.Opt.analyzeMemTakeOpt(node)
	}
}

func (e *RustEmitter) PreVisitAssignStmtLhsExpr(node ast.Expr, index int, indent int) {
	e.inAssignLhs = true
	clear(e.lhsIndices)
}

func (e *RustEmitter) PostVisitAssignStmtLhsExpr(node ast.Expr, index int, indent int) {
	e.inAssignLhs = false
	lhsNode := collectToNode(e.fs.CollectForest(string(PreVisitAssignStmtLhsExpr)))
	lhsCode := lhsNode.Serialize()

	if indexExpr, ok := node.(*ast.IndexExpr); ok {
		if e.isMapTypeExpr(indexExpr.X) {
			e.mapAssignVar = e.lastIndexXCode
			e.mapAssignKey = e.lastIndexKeyCode
			e.fs.AddLeaf(lhsCode, KindExpr, nil)
			return
		}
	}
	e.fs.AddTree(lhsNode)
}

func (e *RustEmitter) PostVisitAssignStmtLhs(node *ast.AssignStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitAssignStmtLhs))
	if node.Tok == token.AND_NOT_ASSIGN && len(tokens) == 1 {
		e.fs.AddTree(tokens[0])
		return
	}
	var lhsExprs []string
	for _, t := range tokens {
		if t.Serialize() != "" {
			lhsExprs = append(lhsExprs, t.Serialize())
		}
	}
	e.fs.AddLeaf(strings.Join(lhsExprs, ", "), KindExpr, nil)
}

func (e *RustEmitter) PostVisitAssignStmtRhsExpr(node ast.Expr, index int, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitAssignStmtRhsExpr))
	for _, t := range tokens {
		e.fs.AddTree(t)
	}
}

func (e *RustEmitter) PostVisitAssignStmtRhs(node *ast.AssignStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitAssignStmtRhs))
	var nonEmpty []IRNode
	for _, t := range tokens {
		if t.Serialize() != "" {
			nonEmpty = append(nonEmpty, t)
		}
	}
	if len(nonEmpty) == 1 {
		e.fs.AddTree(nonEmpty[0])
	} else if len(nonEmpty) > 1 {
		var children []IRNode
		for i, t := range nonEmpty {
			if i > 0 {
				children = append(children, IRNode{Type: Comma, Content: ", "})
			}
			children = append(children, t)
		}
		e.fs.AddTree(IRTree(Identifier, KindExpr, children...))
	}
}

func (e *RustEmitter) PostVisitAssignStmt(node *ast.AssignStmt, indent int) {
	// Clean up move optimization tracking
	defer func() {
		last := len(e.assignmentStack) - 1
		e.rustAssignment = e.assignmentStack[last]
		e.assignmentStack[last] = rustAssignment{}
		e.assignmentStack = e.assignmentStack[:last]
		e.Opt.currentAssignLhsNames = nil
		if len(e.Opt.currentCallArgIdentsStack) > 0 {
			e.Opt.currentCallArgIdentsStack = e.Opt.currentCallArgIdentsStack[:len(e.Opt.currentCallArgIdentsStack)-1]
		}
		e.Opt.moveOptActive = false
		e.Opt.moveOptModifiedCounts = nil
		e.Opt.moveOptTempExtractions = nil
		e.Opt.memTakeActive = false
		e.Opt.memTakeLhsExpr = ""
		e.Opt.memTakeArgIdx = -1
	}()

	tokens := e.fs.CollectForest(string(PreVisitAssignStmt))
	lhsStr := ""
	rhsStr := ""
	if len(tokens) >= 1 {
		lhsStr = tokens[0].Serialize()
	}
	if len(tokens) >= 2 {
		rhsStr = tokens[1].Serialize()
	}

	ind := rustIndent(indent / 2)

	// Pointer alias elimination: emit comment instead of assignment
	if len(node.Lhs) == 1 {
		if lhsIdent, ok := node.Lhs[0].(*ast.Ident); ok {
			if comment, ok := PtrLocalComments[lhsIdent.Pos()]; ok {
				e.fs.AddTree(IRTree(AssignStatement, KindStmt,
					Leaf(WhiteSpace, ind),
					Leaf(LineComment, comment),
					Leaf(NewLine, "\n"),
				))
				return
			}
		}
	}

	// Map updates use a functional setter. Passing just the RHS for
	// m[k] += x would silently discard the previous entry.
	if node.Tok != token.ASSIGN && node.Tok != token.DEFINE && len(node.Lhs) == 1 && nativeCompoundMapTarget(node.Lhs[0], e.getExprGoType) {
		unsupportedNativeOperator(e.pkg, node.TokPos, "Rust compound map assignments are unsupported")
	}

	if node.Tok == token.AND_NOT_ASSIGN {
		e.emitBitClearAssign(node, tokens[0], tokens[1], ind)
		return
	}

	tokStr := node.Tok.String()

	// Local closure inlining for parameterless closures that capture mutable variables.
	// Closures WITH parameters are emitted as normal Rust closures.
	// Parameterless closures (e.g., addToken := func() { ... }) are inlined at the call
	// site to avoid Rust borrow checker issues with captured mutable variables.
	if tokStr == ":=" && len(node.Lhs) == 1 && len(node.Rhs) == 1 {
		if funcLit, isFuncLit := node.Rhs[0].(*ast.FuncLit); isFuncLit {
			hasParams := funcLit.Type.Params != nil && funcLit.Type.Params.NumFields() > 0
			if ident, ok := node.Lhs[0].(*ast.Ident); ok && !hasParams && e.pkg != nil && e.pkg.TypesInfo != nil && e.pkg.TypesInfo.Defs[ident] != nil && e.canInlineLocalClosure(ident, funcLit, len(rhsStr)) {
				if e.localClosureBodies == nil {
					e.localClosureBodies = make(map[types.Object]string)
				}
				e.localClosureBodies[e.pkg.TypesInfo.Defs[ident]] = rhsStr
				// Don't emit the assignment
				e.fs.AddTree(IRTree(AssignStatement, KindStmt, Leaf(Identifier, "")))
				return
			}
		}
	}

	// Map-of-slices assignment: map[key][idx] = value (or map[k1][k2][idx] = value)
	// Pattern: the LHS is a slice index, but the slice comes from a map access chain
	if len(node.Lhs) == 1 && len(node.Rhs) == 1 {
		if outerIdx, ok := node.Lhs[0].(*ast.IndexExpr); ok {
			if len(tokens) >= 2 {
				for _, part := range collectMapIndexChain(outerIdx) {
					if e.isMapTypeExpr(part.X) {
						rhsStr = e.Opt.mapOperand(tokens[1])
						break
					}
				}
			}
			code := e.emitMapSliceAssign(outerIdx, node.Rhs[0], rhsStr, ind)
			if code != "" {
				mapSliceNode := IRTree(AssignStatement, KindStmt, Leaf(Identifier, code))
				mapSliceNode.OptMeta = &OptMeta{Kind: OptMapOp}
				e.fs.AddTree(mapSliceNode)
				e.mapAssignVar = ""
				e.mapAssignKey = ""
				return
			}
		}
	}

	// Map assignment: m[k] = v -> m = hmap::hashMapSet(m, Rc::new(k), Rc::new(v))
	if e.mapAssignVar != "" && e.mapAssignKey != "" {
		code := e.emitMapAssign(node, rhsStr, ind)
		mapAssignNode := IRTree(AssignStatement, KindStmt, Leaf(Identifier, code))
		mapAssignNode.OptMeta = &OptMeta{Kind: OptMapOp}
		e.fs.AddTree(mapAssignNode)
		e.mapAssignVar = ""
		e.mapAssignKey = ""
		return
	}

	// Comma-ok map read: val, ok := m[key]
	if len(node.Lhs) == 2 && len(node.Rhs) == 1 {
		if indexExpr, ok := node.Rhs[0].(*ast.IndexExpr); ok {
			if e.isMapTypeExpr(indexExpr.X) {
				valName := exprToString(node.Lhs[0])
				okName := exprToString(node.Lhs[1])
				mapName := e.lastIndexXCode
				keyStr := e.lastIndexKeyCode

				mapGoType := e.getExprGoType(indexExpr.X)
				keyCast := ""
				keyIsStr := false
				valType := "Rc<dyn Any>"
				zeroVal := "Default::default()"
				if mapGoType != nil {
					if mapUnderlying, ok2 := mapGoType.Underlying().(*types.Map); ok2 {
						keyCast = getRustKeyCast(mapUnderlying.Key())
						keyIsStr = isRustStringKey(mapUnderlying.Key())
						valType = e.qualifiedRustTypeName(mapUnderlying.Elem())
						zeroVal = rustDefaultForRustType(valType)
						if valType == "hmap::HashMap" {
							zeroVal = rustEmptyMap(mapUnderlying.Elem())
						}
					}
				}
				var keyExpr string
				if keyIsStr {
					keyExpr = fmt.Sprintf("Rc::new((%s).to_string())", keyStr)
				} else {
					keyExpr = fmt.Sprintf("Rc::new((%s)%s)", keyStr, keyCast)
				}

				castExpr := ""
				if valType != "Rc<dyn Any>" {
					castExpr = fmt.Sprintf(".downcast_ref::<%s>().unwrap().clone()", valType)
				}

				// A key call must run once even on a hit. Keep nontrivial map
				// bases alive across both probes, including nested reads.
				var setup strings.Builder
				key := e.mapTemporary(indexExpr)
				// Reuse the ordinary lookup's call ordering for both probes.
				if plan, ok := e.lookups[indexExpr]; ok {
					mapName, keyExpr = plan.base, plan.key
					setup.WriteString(plan.setup)
				}
				if _, plain := indexExpr.X.(*ast.Ident); !plain {
					base := e.mapTemporary(indexExpr)
					fmt.Fprintf(&setup, "%slet %s = &(%s);\n", ind, base, mapName)
					mapName = base
				}
				fmt.Fprintf(&setup, "%slet %s: Rc<dyn Any> = %s;\n", ind, key, keyExpr)
				// Evaluate both probes before binding either result. In a
				// nested scope either name can hide the input map or key.
				present := e.mapTemporary(indexExpr)
				ref := rustMapRead(mapName)
				fmt.Fprintf(&setup, "%slet %s = hmap::hashMapContains(%s, %s.clone());\n", ind, present, ref, key)
				lhs := []string{valName, okName}
				prefix := ""
				if tokStr == ":=" {
					prefix = "let "
					for i, name := range lhs {
						if name != "_" {
							lhs[i] = "mut " + name
						}
					}
				}
				value := "()"
				if valName != "_" {
					value = fmt.Sprintf("if %s { hmap::hashMapGet(%s, %s)%s } else { %s }", present, ref, key, castExpr, zeroVal)
				}
				fmt.Fprintf(&setup, "%s%s(%s, %s) = (%s, %s);\n", ind, prefix, lhs[0], lhs[1], value, present)
				assignment := IRTree(AssignStatement, KindStmt, Leaf(Identifier, setup.String()))
				assignment.OptMeta = &OptMeta{Kind: OptMapOp}
				e.fs.AddTree(assignment)
				return
			}
		}
	}

	// Comma-ok type assertion: val, ok := x.(Type)
	if len(node.Lhs) == 2 && len(node.Rhs) == 1 {
		if typeAssert, ok := node.Rhs[0].(*ast.TypeAssertExpr); ok {
			valName := exprToString(node.Lhs[0])
			okName := exprToString(node.Lhs[1])
			assertType := ""
			if typeAssert.Type != nil {
				assertType = exprToString(typeAssert.Type)
				if rustType, ok := rustTypesMap[assertType]; ok {
					assertType = rustType
				}
			}
			xExpr := exprToString(typeAssert.X)
			zeroVal := rustDefaultForRustType(assertType)
			if tokStr == ":=" {
				e.fs.AddTree(IRTree(AssignStatement, KindStmt,
					Leaf(WhiteSpace, ind),
					LeafTag(Keyword, "let", TagRust),
					Leaf(WhiteSpace, " "),
					LeafTag(Keyword, "mut", TagRust),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, okName),
					Leaf(WhiteSpace, " "),
					Leaf(Assignment, "="),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, xExpr),
					Leaf(Dot, "."),
					Leaf(Identifier, "downcast_ref"),
					Leaf(Identifier, "::"),
					Leaf(LeftAngle, "<"),
					Leaf(TypeKeyword, assertType),
					Leaf(RightAngle, ">"),
					Leaf(Identifier, "().is_some()"),
					Leaf(Semicolon, ";"),
					Leaf(NewLine, "\n"),
				))
				// Build let binding for the value; skip "mut" for blank identifier "_"
				valLetNodes := []IRNode{
					Leaf(WhiteSpace, ind),
					LeafTag(Keyword, "let", TagRust),
					Leaf(WhiteSpace, " "),
				}
				if valName != "_" {
					valLetNodes = append(valLetNodes, LeafTag(Keyword, "mut", TagRust), Leaf(WhiteSpace, " "))
				}
				valLetNodes = append(valLetNodes,
					Leaf(Identifier, valName),
					Leaf(WhiteSpace, " "),
					Leaf(Assignment, "="),
					Leaf(WhiteSpace, " "),
					Leaf(IfKeyword, "if"),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, okName),
					Leaf(WhiteSpace, " "),
					Leaf(LeftBrace, "{"),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, xExpr),
					Leaf(Dot, "."),
					Leaf(Identifier, "downcast_ref"),
					Leaf(Identifier, "::"),
					Leaf(LeftAngle, "<"),
					Leaf(TypeKeyword, assertType),
					Leaf(RightAngle, ">"),
					Leaf(Identifier, "().unwrap().clone()"),
					Leaf(WhiteSpace, " "),
					Leaf(RightBrace, "}"),
					Leaf(WhiteSpace, " "),
					Leaf(ElseKeyword, "else"),
					Leaf(WhiteSpace, " "),
					Leaf(LeftBrace, "{"),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, zeroVal),
					Leaf(WhiteSpace, " "),
					Leaf(RightBrace, "}"),
					Leaf(Semicolon, ";"),
					Leaf(NewLine, "\n"),
				)
				e.fs.AddTree(IRTree(AssignStatement, KindStmt, valLetNodes...))
			} else {
				e.fs.AddTree(IRTree(AssignStatement, KindStmt,
					Leaf(WhiteSpace, ind),
					Leaf(Identifier, okName),
					Leaf(WhiteSpace, " "),
					Leaf(Assignment, "="),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, xExpr),
					Leaf(Dot, "."),
					Leaf(Identifier, "downcast_ref"),
					Leaf(Identifier, "::"),
					Leaf(LeftAngle, "<"),
					Leaf(TypeKeyword, assertType),
					Leaf(RightAngle, ">"),
					Leaf(Identifier, "().is_some()"),
					Leaf(Semicolon, ";"),
					Leaf(NewLine, "\n"),
				))
				e.fs.AddTree(IRTree(AssignStatement, KindStmt,
					Leaf(WhiteSpace, ind),
					Leaf(Identifier, valName),
					Leaf(WhiteSpace, " "),
					Leaf(Assignment, "="),
					Leaf(WhiteSpace, " "),
					Leaf(IfKeyword, "if"),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, okName),
					Leaf(WhiteSpace, " "),
					Leaf(LeftBrace, "{"),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, xExpr),
					Leaf(Dot, "."),
					Leaf(Identifier, "downcast_ref"),
					Leaf(Identifier, "::"),
					Leaf(LeftAngle, "<"),
					Leaf(TypeKeyword, assertType),
					Leaf(RightAngle, ">"),
					Leaf(Identifier, "().unwrap().clone()"),
					Leaf(WhiteSpace, " "),
					Leaf(RightBrace, "}"),
					Leaf(WhiteSpace, " "),
					Leaf(ElseKeyword, "else"),
					Leaf(WhiteSpace, " "),
					Leaf(LeftBrace, "{"),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, zeroVal),
					Leaf(WhiteSpace, " "),
					Leaf(RightBrace, "}"),
					Leaf(Semicolon, ";"),
					Leaf(NewLine, "\n"),
				))
			}
			return
		}
	}

	// Multi-value return: a, b := func() -> let (mut a, mut b) = func()
	if len(node.Lhs) > 1 && len(node.Rhs) == 1 {
		if tokStr == ":=" {
			lhsParts := make([]string, len(node.Lhs))
			for i, lhs := range node.Lhs {
				if ident, ok := lhs.(*ast.Ident); ok {
					if ident.Name == "_" {
						lhsParts[i] = "_"
					} else {
						lhsParts[i] = "mut " + escapeRustKeyword(ident.Name)
					}
				} else {
					lhsParts[i] = exprToString(lhs)
				}
			}
			destructured := "(" + strings.Join(lhsParts, ", ") + ")"
			var rhsNode IRNode
			if len(tokens) >= 2 {
				rhsNode = tokens[1]
			} else {
				rhsNode = Leaf(Identifier, rhsStr)
			}
			assignNode := IRTree(AssignStatement, KindStmt,
				Leaf(WhiteSpace, ind),
				LeafTag(Keyword, "let", TagRust),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, destructured),
				Leaf(WhiteSpace, " "),
				Leaf(Assignment, "="),
				Leaf(WhiteSpace, " "),
				rhsNode,
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			)
			if e.Opt.moveOptActive && len(e.Opt.moveOptTempExtractions) > 0 {
				assignNode.OptMeta = &OptMeta{Kind: OptAssignment, TempExtractions: e.Opt.moveOptTempExtractions}
			}
			e.fs.AddTree(assignNode)
		} else {
			// For reassignment, don't use `mut`
			lhsParts := make([]string, len(node.Lhs))
			for i, lhs := range node.Lhs {
				if ident, ok := lhs.(*ast.Ident); ok {
					if ident.Name == "_" {
						lhsParts[i] = "_"
					} else {
						lhsParts[i] = escapeRustKeyword(ident.Name)
					}
				} else {
					lhsParts[i] = exprToString(lhs)
				}
			}
			destructured := "(" + strings.Join(lhsParts, ", ") + ")"
			var rhsNode IRNode
			if len(tokens) >= 2 {
				rhsNode = tokens[1]
			} else {
				rhsNode = Leaf(Identifier, rhsStr)
			}
			assignNode := IRTree(AssignStatement, KindStmt,
				Leaf(WhiteSpace, ind),
				Leaf(Identifier, destructured),
				Leaf(WhiteSpace, " "),
				Leaf(Assignment, "="),
				Leaf(WhiteSpace, " "),
				rhsNode,
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			)
			if e.Opt.moveOptActive && len(e.Opt.moveOptTempExtractions) > 0 {
				assignNode.OptMeta = &OptMeta{Kind: OptAssignment, TempExtractions: e.Opt.moveOptTempExtractions}
			}
			e.fs.AddTree(assignNode)
		}
		return
	}

	// Check if LHS is interface{}/any type and RHS is a concrete type -> wrap in Rc::new()
	needsRcWrap := false
	if len(node.Lhs) == 1 && len(node.Rhs) == 1 && e.pkg != nil && e.pkg.TypesInfo != nil {
		lhsTypeInfo := e.pkg.TypesInfo.Types[node.Lhs[0]]
		rhsTypeInfo := e.pkg.TypesInfo.Types[node.Rhs[0]]
		if lhsTypeInfo.Type != nil && rhsTypeInfo.Type != nil {
			lhsTypeStr := lhsTypeInfo.Type.String()
			rhsTypeStr := rhsTypeInfo.Type.String()
			if (lhsTypeStr == "interface{}" || lhsTypeStr == "any") &&
				rhsTypeStr != "interface{}" && rhsTypeStr != "any" {
				needsRcWrap = true
			}
		}
	}

	// Start with tree-preserved RHS node (keeps OptCallArg annotations)
	rhsNode := Leaf(Identifier, rhsStr)
	if len(tokens) >= 2 {
		rhsNode = tokens[1]
	}

	// Cast RHS for small-int LHS fields (handles untyped Go constants emitted as i32)
	// Apply as tree wrapper to preserve inner OptCallArg annotations
	if len(node.Lhs) == 1 && len(node.Rhs) == 1 && !needsRcWrap {
		lhsType := e.getExprGoType(node.Lhs[0])
		if lhsType != nil {
			castStr := e.castSmallIntFieldValue(lhsType, rhsStr)
			if castStr != rhsStr {
				rhsStr = castStr
				rhsNode = e.wrapSmallIntCastTree(lhsType, rhsNode)
			}
		}
	}

	// Clone RHS for non-Copy references (ident, selector, index) to prevent move
	if len(node.Lhs) == 1 && len(node.Rhs) == 1 && !needsRcWrap && (tokStr == ":=" || tokStr == "=") {
		if e.exprNeedsClone(node.Rhs[0]) && !strings.HasSuffix(rhsStr, ".clone()") {
			rhsStr = rhsStr + ".clone()"
			rhsNode = Leaf(Identifier, rhsStr)
		}
	}

	if needsRcWrap {
		// Clone non-Copy values inside Rc::new() to prevent move
		rcInner := rhsStr
		if len(node.Rhs) == 1 && e.exprNeedsClone(node.Rhs[0]) && !strings.HasSuffix(rcInner, ".clone()") {
			rcInner = rcInner + ".clone()"
		}
		wrappedRhs := "Rc::new(" + rcInner + ")"
		switch tokStr {
		case ":=":
			e.fs.AddTree(IRTree(AssignStatement, KindStmt,
				Leaf(WhiteSpace, ind),
				LeafTag(Keyword, "let", TagRust),
				Leaf(WhiteSpace, " "),
				LeafTag(Keyword, "mut", TagRust),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, lhsStr),
				Leaf(WhiteSpace, " "),
				Leaf(Assignment, "="),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, wrappedRhs),
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			))
		default:
			e.fs.AddTree(IRTree(AssignStatement, KindStmt,
				Leaf(WhiteSpace, ind),
				Leaf(Identifier, lhsStr),
				Leaf(WhiteSpace, " "),
				Leaf(Assignment, "="),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, wrappedRhs),
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			))
		}
	} else {
		switch tokStr {
		case ":=":
			e.fs.AddTree(IRTree(AssignStatement, KindStmt,
				Leaf(WhiteSpace, ind),
				LeafTag(Keyword, "let", TagRust),
				Leaf(WhiteSpace, " "),
				LeafTag(Keyword, "mut", TagRust),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, lhsStr),
				Leaf(WhiteSpace, " "),
				Leaf(Assignment, "="),
				Leaf(WhiteSpace, " "),
				rhsNode,
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			))
		case "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "<<=", ">>=":
			// For string +=, RHS must be &str, so add & prefix
			if tokStr == "+=" && len(node.Lhs) == 1 {
				lhsType := e.getExprGoType(node.Lhs[0])
				if lhsType != nil {
					if basic, ok := lhsType.Underlying().(*types.Basic); ok && basic.Kind() == types.String {
						e.fs.AddTree(IRTree(AssignStatement, KindStmt,
							Leaf(WhiteSpace, ind),
							Leaf(Identifier, lhsStr),
							Leaf(WhiteSpace, " "),
							Leaf(ArithmeticOperator, "+="),
							Leaf(WhiteSpace, " "),
							Leaf(Identifier, "&("),
							rhsNode,
							Leaf(Identifier, ")"),
							Leaf(Semicolon, ";"),
							Leaf(NewLine, "\n"),
						))
						return
					}
				}
			}
			e.fs.AddTree(IRTree(AssignStatement, KindStmt,
				Leaf(WhiteSpace, ind),
				Leaf(Identifier, lhsStr),
				Leaf(WhiteSpace, " "),
				Leaf(ArithmeticOperator, tokStr),
				Leaf(WhiteSpace, " "),
				rhsNode,
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			))
		default:
			assignNode := IRTree(AssignStatement, KindStmt,
				Leaf(WhiteSpace, ind),
				Leaf(Identifier, lhsStr),
				Leaf(WhiteSpace, " "),
				Leaf(Assignment, "="),
				Leaf(WhiteSpace, " "),
				rhsNode,
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			)
			if e.Opt.moveOptActive && len(e.Opt.moveOptTempExtractions) > 0 {
				assignNode.OptMeta = &OptMeta{Kind: OptAssignment, TempExtractions: e.Opt.moveOptTempExtractions}
			}
			e.fs.AddTree(assignNode)
		}
	}
}

func (e *RustEmitter) emitBitClearAssign(node *ast.AssignStmt, lhs, rhs IRNode, ind string) {
	if nativeCompoundMapTarget(node.Lhs[0], e.getExprGoType) {
		unsupportedNativeOperator(e.pkg, node.TokPos, "Rust &^= map targets are unsupported")
	}
	if v, ok := exactInteger(e.pkg, node.Rhs[0]); ok {
		rhs = Leaf(Identifier, v+rustMaskSuffix(e.getExprGoType(node.Lhs[0])))
	}
	target := ast.Unparen(node.Lhs[0])
	if index, ok := target.(*ast.IndexExpr); ok {
		if _, ok := ast.Unparen(index.X).(*ast.Ident); !ok {
			unsupportedNativeOperator(e.pkg, node.TokPos, "Rust &^= requires a direct slice or array variable for indexed targets")
		}
		lhs = unparenNativeTarget(lhs)
		if lhs.Type != IndexExpression || len(lhs.Children) != 4 ||
			lhs.Children[1].Type != LeftBracket || lhs.Children[3].Type != RightBracket {
			unsupportedNativeOperator(e.pkg, node.TokPos, "Rust &^= indexed assignment target is unsupported")
		}
		idx, mask := e.mapTemporary(index), e.mapTemporary(index)
		first, second, pattern := lhs.Children[2], rhs, idx+", "+mask
		if nativeDeferredIndex(e.pkg, index.Index) {
			// Read the variable after a callback may have changed it.
			first, second, pattern = rhs, first, mask+", "+idx
		}
		// Match scrutinee operands evaluate left to right, before names are
		// bound. Delay the mutable index access until RHS evaluation ends.
		e.fs.AddTree(IRTree(AssignStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			Leaf(Identifier, "match ("),
			first,
			Leaf(Identifier, ", "),
			second,
			Leaf(Identifier, ") { ("+pattern+") => "),
			lhs.Children[0],
			Leaf(Identifier, "["+idx+"] &= !"+mask+" };"),
			Leaf(NewLine, "\n"),
		))
		return
	}
	if _, ok := target.(*ast.Ident); !ok {
		unsupportedNativeOperator(e.pkg, node.TokPos, "Rust &^= requires an integer variable or direct slice or array element")
	}
	e.fs.AddTree(IRTree(AssignStatement, KindStmt,
		Leaf(WhiteSpace, ind), lhs, Leaf(Assignment, " &= !("), rhs,
		Leaf(Identifier, ");"), Leaf(NewLine, "\n")))
}

// ============================================================
// Declaration Statements (var x int, var y = 5)
// ============================================================

func (e *RustEmitter) PreVisitDeclStmt(node *ast.DeclStmt, indent int) {
	e.indent = indent
}

func (e *RustEmitter) PostVisitDeclStmtValueSpecType(node *ast.ValueSpec, index int, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitDeclStmtValueSpecType))
	typeStr := ""
	for _, t := range tokens {
		typeStr += t.Serialize()
	}
	var goType types.Type
	if e.pkg != nil && e.pkg.TypesInfo != nil && index < len(node.Names) {
		if obj := e.pkg.TypesInfo.Defs[node.Names[index]]; obj != nil {
			goType = obj.Type()
		}
	}
	e.fs.AddLeaf(typeStr, TagType, goType)
}

func (e *RustEmitter) PostVisitDeclStmtValueSpecNames(node *ast.Ident, index int, indent int) {
	e.fs.CollectForest(string(PreVisitDeclStmtValueSpecNames))
	e.fs.AddLeaf(node.Name, TagIdent, nil)
}

func (e *RustEmitter) PostVisitDeclStmtValueSpecValue(node ast.Expr, index int, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitDeclStmtValueSpecValue))

	// Clone non-Copy references (ident, selector, index) to prevent move
	needsClone := e.exprNeedsClone(node)

	if len(tokens) == 1 {
		t := tokens[0]
		if needsClone {
			s := t.Serialize()
			if !strings.HasSuffix(s, ".clone()") {
				t = Leaf(Identifier, s+".clone()")
			}
		}
		t.Kind = TagExpr
		e.fs.AddTree(t)
	} else {
		valCode := ""
		for _, t := range tokens {
			valCode += t.Serialize()
		}
		if needsClone && !strings.HasSuffix(valCode, ".clone()") {
			valCode += ".clone()"
		}
		e.fs.AddLeaf(valCode, TagExpr, nil)
	}
}

func (e *RustEmitter) PostVisitDeclStmt(node *ast.DeclStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitDeclStmt))
	ind := rustIndent(indent / 2)

	var children []IRNode
	i := 0
	for i < len(tokens) {
		typeStr := ""
		var goType types.Type
		nameStr := ""
		valueStr := ""
		var valueToken IRNode

		if i < len(tokens) && tokens[i].Kind == TagType {
			typeStr = tokens[i].Serialize()
			goType = tokens[i].GoType
			i++
		}
		if i < len(tokens) && tokens[i].Kind == TagIdent {
			nameStr = tokens[i].Serialize()
			i++
		}
		if i < len(tokens) && tokens[i].Kind == TagExpr {
			valueStr = tokens[i].Serialize()
			valueToken = tokens[i]
			i++
		}

		if nameStr == "" {
			continue
		}

		escapedName := escapeRustKeyword(nameStr)

		if valueStr != "" {
			// Wrap in Rc::new() when declared type is interface{}/any
			needsRcWrap := false
			if goType != nil {
				goTypeStr := goType.String()
				if goTypeStr == "interface{}" || goTypeStr == "any" {
					needsRcWrap = true
				}
			}
			children = append(children,
				Leaf(WhiteSpace, ind),
				LeafTag(Keyword, "let", TagRust),
				Leaf(WhiteSpace, " "),
				LeafTag(Keyword, "mut", TagRust),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, escapedName),
				Leaf(Colon, ":"),
				Leaf(WhiteSpace, " "),
				Leaf(TypeKeyword, typeStr),
				Leaf(WhiteSpace, " "),
				Leaf(Assignment, "="),
				Leaf(WhiteSpace, " "),
			)
			if needsRcWrap {
				children = append(children,
					Leaf(Identifier, "Rc::new"),
					Leaf(LeftParen, "("),
					valueToken,
					Leaf(RightParen, ")"),
				)
			} else {
				children = append(children, valueToken)
			}
			children = append(children,
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			)
		} else {
			// Generate default value
			defaultVal := "Default::default()"
			if goType != nil {
				if _, isSlice := goType.Underlying().(*types.Slice); isSlice {
					defaultVal = "Vec::new()"
				} else if _, isMap := goType.Underlying().(*types.Map); isMap {
					// Find map type for key type
					for _, spec := range node.Decl.(*ast.GenDecl).Specs {
						if vs, ok := spec.(*ast.ValueSpec); ok {
							if mapType, ok := vs.Type.(*ast.MapType); ok {
								keyConst := e.getMapKeyTypeConst(mapType)
								defaultVal = fmt.Sprintf("hmap::newHashMap(%d)", keyConst)
							}
						}
					}
				} else if _, isStruct := goType.Underlying().(*types.Struct); isStruct {
					defaultVal = fmt.Sprintf("%s::default()", typeStr)
				} else {
					defaultVal = e.rustDefaultForGoType(goType)
				}
			} else if typeStr != "" {
				defaultVal = rustDefaultForRustType(typeStr)
			}
			children = append(children,
				Leaf(WhiteSpace, ind),
				LeafTag(Keyword, "let", TagRust),
				Leaf(WhiteSpace, " "),
				LeafTag(Keyword, "mut", TagRust),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, escapedName),
				Leaf(Colon, ":"),
				Leaf(WhiteSpace, " "),
				Leaf(TypeKeyword, typeStr),
				Leaf(WhiteSpace, " "),
				Leaf(Assignment, "="),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, defaultVal),
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			)
		}
	}
	if len(children) > 0 {
		e.fs.AddTree(IRTree(DeclStatement, KindStmt, children...))
	} else {
		e.fs.AddTree(IRTree(DeclStatement, KindStmt, Leaf(Identifier, "")))
	}
}

// ============================================================
// Return Statements
// ============================================================

func (e *RustEmitter) PreVisitReturnStmt(node *ast.ReturnStmt, indent int) {
	e.indent = indent
	e.Opt.returnTempReplacements = nil
	e.Opt.returnTempPreamble = nil

	// Return temp extraction: when the first return result is an identifier and
	// later results reference it, extract those later results into temp variables
	// so the first result can be moved instead of cloned.
	if e.Opt.OptimizeMoves && len(node.Results) > 1 {
		if ident, ok := node.Results[0].(*ast.Ident); ok {
			ind := rustIndent(indent / 2)
			replacements := make(map[int]string)
			tempIdx := 0
			var preambleTokens []IRNode
			for i := 1; i < len(node.Results); i++ {
				if !ExprContainsIdent(node.Results[i], ident.Name) {
					continue
				}
				// Check if the result type is Copy
				tv := e.pkg.TypesInfo.Types[node.Results[i]]
				if tv.Type == nil || !isCopyType(tv.Type) {
					continue
				}
				basic, isBasic := tv.Type.Underlying().(*types.Basic)
				if !isBasic {
					continue
				}
				exprStr := e.Opt.exprToRustCodeOpt(node.Results[i])
				if exprStr == "" {
					continue
				}
				tempName := fmt.Sprintf("__mv%d", tempIdx)
				tempIdx++
				rustType := e.Opt.goTypeToRust(basic.Name())
				preambleTokens = append(preambleTokens,
					Leaf(WhiteSpace, ind),
					LeafTag(Keyword, "let", TagRust),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, tempName),
					Leaf(Colon, ":"),
					Leaf(WhiteSpace, " "),
					Leaf(TypeKeyword, rustType),
					Leaf(WhiteSpace, " "),
					Leaf(Assignment, "="),
					Leaf(WhiteSpace, " "),
					Leaf(Identifier, exprStr),
					Leaf(Semicolon, ";"),
					Leaf(NewLine, "\n"),
				)
				replacements[i] = tempName
			}
			if len(replacements) > 0 {
				e.Opt.returnTempReplacements = replacements
				e.Opt.returnTempPreamble = preambleTokens
			}
		}
	}
}

func (e *RustEmitter) PostVisitReturnStmtResult(node ast.Expr, index int, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitReturnStmtResult))

	// If returning from a function that returns interface{}/any, wrap concrete types in Rc::new()
	if e.funcReturnType != nil && node != nil && e.pkg != nil && e.pkg.TypesInfo != nil {
		retTypeStr := e.funcReturnType.String()
		if retTypeStr == "interface{}" || retTypeStr == "any" {
			nodeTypeInfo := e.pkg.TypesInfo.Types[node]
			if nodeTypeInfo.Type != nil {
				nodeTypeStr := nodeTypeInfo.Type.String()
				if nodeTypeStr != "interface{}" && nodeTypeStr != "any" {
					var resultCode string
					for _, t := range tokens {
						resultCode += t.Serialize()
					}
					e.fs.AddLeaf(fmt.Sprintf("Rc::new(%s)", resultCode), KindExpr, nil)
					return
				}
			}
		}
	}

	for _, t := range tokens {
		e.fs.AddTree(t)
	}
}

func (e *RustEmitter) PostVisitReturnStmt(node *ast.ReturnStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitReturnStmt))
	ind := rustIndent(indent / 2)

	if len(tokens) == 0 {
		e.fs.AddTree(IRTree(ReturnStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			Leaf(ReturnKeyword, "return"),
			Leaf(Semicolon, ";"),
			Leaf(NewLine, "\n"),
		))
	} else if len(tokens) == 1 {
		e.fs.AddTree(IRTree(ReturnStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			Leaf(ReturnKeyword, "return"),
			Leaf(WhiteSpace, " "),
			tokens[0],
			Leaf(Semicolon, ";"),
			Leaf(NewLine, "\n"),
		))
	} else {
		// For multi-value returns, annotate non-Copy values for CloneMovePass
		var valNodes []IRNode

		// Return temp extraction: try to extract later results that reference the first
		// into temp variables so the first result can be moved instead of cloned.
		returnTempReplacements := e.Opt.returnTempReplacements
		returnTempPreamble := e.Opt.returnTempPreamble
		e.Opt.returnTempReplacements = nil
		e.Opt.returnTempPreamble = nil

		for i, t := range tokens {
			// If this result was extracted to a temp, use the temp name
			if returnTempReplacements != nil {
				if tempName, ok := returnTempReplacements[i]; ok {
					valNodes = append(valNodes, Leaf(Identifier, tempName))
					continue
				}
			}
			if i == 0 && len(node.Results) > 1 {
				// Annotate the first return value if it's a non-Copy type
				if len(node.Results) > 0 {
					resultType := e.getExprGoType(node.Results[i])
					if resultType != nil && !isCopyType(resultType) {
						needsClone := true
						if e.Opt.OptimizeMoves {
							firstName := ""
							if ident, ok := node.Results[0].(*ast.Ident); ok {
								firstName = ident.Name
							}
							if firstName != "" {
								referencesFirst := false
								for j := 1; j < len(node.Results); j++ {
									if ExprContainsIdent(node.Results[j], firstName) {
										referencesFirst = true
										break
									}
								}
								if !referencesFirst {
									needsClone = false
									e.Opt.MoveOptCount++
								}
							}
							if needsClone && returnTempReplacements != nil {
								allExtracted := true
								firstName := ""
								if ident, ok := node.Results[0].(*ast.Ident); ok {
									firstName = ident.Name
								}
								if firstName != "" {
									for j := 1; j < len(node.Results); j++ {
										if ExprContainsIdent(node.Results[j], firstName) {
											if _, replaced := returnTempReplacements[j]; !replaced {
												allExtracted = false
												break
											}
										}
									}
								}
								if allExtracted {
									needsClone = false
									e.Opt.MoveOptCount++
								}
							}
						}
						if needsClone {
							// Wrap with .clone() preserving inner tree structure
							// so that OptMeta annotations on children survive for passes.
							t = IRTree(CallExpression, KindExpr, t, Leaf(Dot, ".clone()"))
							t.Content = t.Serialize()
						}
					}
				}
			}
			valNodes = append(valNodes, t)
		}
		// Emit temp bindings before the return statement (e.g., let __mv0 = expr;)
		if len(returnTempPreamble) > 0 {
			e.fs.AddTree(IRTree(ReturnStatement, KindStmt, returnTempPreamble...))
		}
		children := []IRNode{
			Leaf(WhiteSpace, ind),
			Leaf(ReturnKeyword, "return"),
			Leaf(WhiteSpace, " "),
			Leaf(LeftParen, "("),
		}
		for i, vn := range valNodes {
			if i > 0 {
				children = append(children, Leaf(Comma, ","), Leaf(WhiteSpace, " "))
			}
			children = append(children, vn)
		}
		children = append(children,
			Leaf(RightParen, ")"),
			Leaf(Semicolon, ";"),
			Leaf(NewLine, "\n"),
		)
		e.fs.AddTree(IRTree(ReturnStatement, KindStmt, children...))
	}
}

// ============================================================
// If Statements
// ============================================================

func (e *RustEmitter) PreVisitIfStmt(node *ast.IfStmt, indent int) {
	e.indent = indent
	e.ifInitStack = append(e.ifInitStack, "")
	e.ifCondStack = append(e.ifCondStack, "")
	e.ifBodyStack = append(e.ifBodyStack, "")
	e.ifElseStack = append(e.ifElseStack, "")
	e.ifInitNodes = append(e.ifInitNodes, IRNode{})
	e.ifCondNodes = append(e.ifCondNodes, IRNode{})
	e.ifBodyNodes = append(e.ifBodyNodes, IRNode{})
	e.ifElseNodes = append(e.ifElseNodes, IRNode{})
}

func (e *RustEmitter) PostVisitIfStmtInit(node ast.Stmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitIfStmtInit))
	e.ifInitNodes[len(e.ifInitNodes)-1] = collectToNode(tokens)
	e.ifInitStack[len(e.ifInitStack)-1] = e.ifInitNodes[len(e.ifInitNodes)-1].Serialize()
}

func (e *RustEmitter) PostVisitIfStmtCond(node *ast.IfStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitIfStmtCond))
	e.ifCondNodes[len(e.ifCondNodes)-1] = collectToNode(tokens)
	e.ifCondStack[len(e.ifCondStack)-1] = e.ifCondNodes[len(e.ifCondNodes)-1].Serialize()
}

func (e *RustEmitter) PostVisitIfStmtBody(node *ast.IfStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitIfStmtBody))
	e.ifBodyNodes[len(e.ifBodyNodes)-1] = collectToNode(tokens)
	e.ifBodyStack[len(e.ifBodyStack)-1] = e.ifBodyNodes[len(e.ifBodyNodes)-1].Serialize()
}

func (e *RustEmitter) PostVisitIfStmtElse(node *ast.IfStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitIfStmtElse))
	e.ifElseNodes[len(e.ifElseNodes)-1] = collectToNode(tokens)
	e.ifElseStack[len(e.ifElseStack)-1] = e.ifElseNodes[len(e.ifElseNodes)-1].Serialize()
}

func (e *RustEmitter) PostVisitIfStmt(node *ast.IfStmt, indent int) {
	e.fs.CollectForest(string(PreVisitIfStmt))
	ind := rustIndent(indent / 2)

	n := len(e.ifInitStack)
	initCode := e.ifInitStack[n-1]
	_ = e.ifCondStack[n-1]
	_ = e.ifBodyStack[n-1]
	elseCode := e.ifElseStack[n-1]
	initNode := e.ifInitNodes[n-1]
	condNode := e.ifCondNodes[n-1]
	bodyNode := e.ifBodyNodes[n-1]
	elseNode := e.ifElseNodes[n-1]
	e.ifInitStack = e.ifInitStack[:n-1]
	e.ifCondStack = e.ifCondStack[:n-1]
	e.ifBodyStack = e.ifBodyStack[:n-1]
	e.ifElseStack = e.ifElseStack[:n-1]
	e.ifInitNodes = e.ifInitNodes[:n-1]
	e.ifCondNodes = e.ifCondNodes[:n-1]
	e.ifBodyNodes = e.ifBodyNodes[:n-1]
	e.ifElseNodes = e.ifElseNodes[:n-1]

	var children []IRNode
	if initCode != "" {
		children = append(children,
			Leaf(WhiteSpace, ind),
			Leaf(LeftBrace, "{"),
			Leaf(NewLine, "\n"),
			initNode,
			Leaf(WhiteSpace, ind),
			Leaf(IfKeyword, "if"),
			Leaf(WhiteSpace, " "),
			condNode,
			Leaf(WhiteSpace, " "),
			bodyNode,
		)
	} else {
		children = append(children,
			Leaf(WhiteSpace, ind),
			Leaf(IfKeyword, "if"),
			Leaf(WhiteSpace, " "),
			condNode,
			Leaf(WhiteSpace, " "),
			bodyNode,
		)
	}
	if elseCode != "" {
		trimmed := strings.TrimLeft(elseCode, " \t\n")
		if strings.HasPrefix(trimmed, "if ") || strings.HasPrefix(trimmed, "if(") {
			// Else-if chain: strip leading whitespace from the inner IfStmt tree
			elseIfNode := stripLeadingWhitespace(elseNode)
			children = append(children,
				Leaf(WhiteSpace, " "),
				Leaf(ElseKeyword, "else"),
				Leaf(WhiteSpace, " "),
				elseIfNode,
			)
		} else {
			children = append(children,
				Leaf(WhiteSpace, " "),
				Leaf(ElseKeyword, "else"),
				Leaf(WhiteSpace, " "),
				elseNode,
			)
		}
	}
	children = append(children, Leaf(NewLine, "\n"))
	if initCode != "" {
		children = append(children,
			Leaf(WhiteSpace, ind),
			Leaf(RightBrace, "}"),
			Leaf(NewLine, "\n"),
		)
	}
	e.fs.AddTree(IRTree(IfStatement, KindStmt, children...))
}

// ============================================================
// For Statements
// ============================================================

func (e *RustEmitter) PreVisitForStmt(node *ast.ForStmt, indent int) {
	e.indent = indent
	e.forInitStack = append(e.forInitStack, "")
	e.forCondStack = append(e.forCondStack, "")
	e.forPostStack = append(e.forPostStack, "")
	e.forCondNodes = append(e.forCondNodes, IRNode{})
	e.forBodyNodes = append(e.forBodyNodes, IRNode{})
}

func (e *RustEmitter) PostVisitForStmtInit(node ast.Stmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitForStmtInit))
	initCode := collectToNode(tokens).Serialize()
	initCode = strings.TrimRight(initCode, ";\n \t")
	initCode = strings.TrimLeft(initCode, " \t")
	e.forInitStack[len(e.forInitStack)-1] = initCode
}

func (e *RustEmitter) PostVisitForStmtCond(node ast.Expr, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitForStmtCond))
	e.forCondNodes[len(e.forCondNodes)-1] = collectToNode(tokens)
	e.forCondStack[len(e.forCondStack)-1] = e.forCondNodes[len(e.forCondNodes)-1].Serialize()
}

func (e *RustEmitter) PostVisitForStmtPost(node ast.Stmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitForStmtPost))
	postCode := collectToNode(tokens).Serialize()
	postCode = strings.TrimRight(postCode, ";\n \t")
	postCode = strings.TrimLeft(postCode, " \t")
	e.forPostStack[len(e.forPostStack)-1] = postCode
}

func (e *RustEmitter) PostVisitForStmt(node *ast.ForStmt, indent int) {
	bodyTokens := e.fs.CollectForest(string(PreVisitForStmt))
	bodyNode := collectToNode(bodyTokens)
	ind := rustIndent(indent / 2)

	n := len(e.forInitStack)
	initCode := e.forInitStack[n-1]
	condCode := e.forCondStack[n-1]
	condNode := e.forCondNodes[n-1]
	postCode := e.forPostStack[n-1]
	e.forInitStack = e.forInitStack[:n-1]
	e.forCondStack = e.forCondStack[:n-1]
	e.forPostStack = e.forPostStack[:n-1]
	e.forCondNodes = e.forCondNodes[:n-1]
	e.forBodyNodes = e.forBodyNodes[:n-1]

	// Infinite loop: for {}
	if node.Init == nil && node.Cond == nil && node.Post == nil {
		e.fs.AddTree(IRTree(ForStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			Leaf(ForKeyword, "loop"),
			Leaf(WhiteSpace, " "),
			bodyNode,
			Leaf(NewLine, "\n"),
		))
		return
	}

	// Condition-only loop: for cond {}
	if node.Init == nil && node.Post == nil && node.Cond != nil {
		e.fs.AddTree(IRTree(ForStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			Leaf(WhileKeyword, "while"),
			Leaf(WhiteSpace, " "),
			condNode,
			Leaf(WhiteSpace, " "),
			bodyNode,
			Leaf(NewLine, "\n"),
		))
		return
	}

	// Try to detect simple integer range pattern: for i := start; i < end; i++ (or variants)
	if rangeToken := e.tryEmitForRange(node, ind, bodyNode, initCode); rangeToken.Content != "" {
		e.fs.AddTree(rangeToken)
		return
	}

	// Full for loop that doesn't match a range pattern: emit as loop with manual control
	firstIter := e.mapTemporary(node)
	// Use a fresh first-iteration guard so that `continue` goes to top of loop which executes post
	// Pattern: { init; let mut __first = true; loop { if !__first { post; } __first = false; if !cond { break; } body; } }
	if condCode == "" {
		condCode = "true"
		condNode = Leaf(Identifier, "true")
	}
	ind4 := ind + "    "
	ind8 := ind + "        "
	ind12 := ind + "            "
	var children []IRNode
	children = append(children,
		Leaf(WhiteSpace, ind),
		Leaf(LeftBrace, "{"),
		Leaf(NewLine, "\n"),
	)
	if initCode != "" {
		children = append(children,
			Leaf(WhiteSpace, ind4),
			Leaf(Identifier, initCode),
			Leaf(Semicolon, ";"),
			Leaf(NewLine, "\n"),
		)
	}
	children = append(children,
		Leaf(WhiteSpace, ind4),
		LeafTag(Keyword, "let", TagRust),
		Leaf(WhiteSpace, " "),
		LeafTag(Keyword, "mut", TagRust),
		Leaf(WhiteSpace, " "),
		Leaf(Identifier, firstIter),
		Leaf(WhiteSpace, " "),
		Leaf(Assignment, "="),
		Leaf(WhiteSpace, " "),
		Leaf(BooleanLiteral, "true"),
		Leaf(Semicolon, ";"),
		Leaf(NewLine, "\n"),
		Leaf(WhiteSpace, ind4),
		Leaf(ForKeyword, "loop"),
		Leaf(WhiteSpace, " "),
		Leaf(LeftBrace, "{"),
		Leaf(NewLine, "\n"),
	)
	if postCode != "" {
		children = append(children,
			Leaf(WhiteSpace, ind8),
			Leaf(IfKeyword, "if"),
			Leaf(WhiteSpace, " "),
			Leaf(UnaryOperator, "!"),
			Leaf(Identifier, firstIter),
			Leaf(WhiteSpace, " "),
			Leaf(LeftBrace, "{"),
			Leaf(NewLine, "\n"),
			Leaf(WhiteSpace, ind12),
			Leaf(Identifier, postCode),
			Leaf(Semicolon, ";"),
			Leaf(NewLine, "\n"),
			Leaf(WhiteSpace, ind8),
			Leaf(RightBrace, "}"),
			Leaf(NewLine, "\n"),
		)
	}
	children = append(children,
		Leaf(WhiteSpace, ind8),
		Leaf(Identifier, firstIter),
		Leaf(WhiteSpace, " "),
		Leaf(Assignment, "="),
		Leaf(WhiteSpace, " "),
		Leaf(BooleanLiteral, "false"),
		Leaf(Semicolon, ";"),
		Leaf(NewLine, "\n"),
		Leaf(WhiteSpace, ind8),
		Leaf(IfKeyword, "if"),
		Leaf(WhiteSpace, " "),
		Leaf(UnaryOperator, "!"),
		Leaf(LeftParen, "("),
		condNode,
		Leaf(RightParen, ")"),
		Leaf(WhiteSpace, " "),
		Leaf(LeftBrace, "{"),
		Leaf(WhiteSpace, " "),
		Leaf(BreakKeyword, "break"),
		Leaf(Semicolon, ";"),
		Leaf(WhiteSpace, " "),
		Leaf(RightBrace, "}"),
		Leaf(NewLine, "\n"),
	)
	// Extract body children (preserve tree structure for pass-based optimization)
	bodyChildren := extractBlockChildren(bodyNode)
	children = append(children, bodyChildren...)
	children = append(children,
		Leaf(WhiteSpace, ind4),
		Leaf(RightBrace, "}"),
		Leaf(NewLine, "\n"),
		Leaf(WhiteSpace, ind),
		Leaf(RightBrace, "}"),
		Leaf(NewLine, "\n"),
	)
	e.fs.AddTree(IRTree(ForStatement, KindStmt, children...))
}

// tryEmitForRange detects simple integer range patterns and emits Rust for..in syntax.
// Returns a IRNode with children, or a zero IRNode if the pattern doesn't match.
func (e *RustEmitter) tryEmitForRange(node *ast.ForStmt, ind string, bodyNode IRNode, initCode string) IRNode {
	// Must have init, cond, and post
	if node.Init == nil || node.Cond == nil || node.Post == nil {
		return IRNode{}
	}

	// Init must be an assignment: i := start
	assignStmt, ok := node.Init.(*ast.AssignStmt)
	if !ok || len(assignStmt.Lhs) != 1 || len(assignStmt.Rhs) != 1 || assignStmt.Tok != token.DEFINE {
		return IRNode{}
	}
	loopIdent, ok := assignStmt.Lhs[0].(*ast.Ident)
	if !ok {
		return IRNode{}
	}
	loopVar := escapeRustKeyword(loopIdent.Name)

	// Keep the range shortcut for constant int bounds. A dynamic
	// initializer must use the normal emitter, including checked shifts.
	startVal, constantStart := exactInteger(e.pkg, assignStmt.Rhs[0])
	if !constantStart || !types.Identical(e.pkg.TypesInfo.TypeOf(loopIdent), types.Typ[types.Int]) {
		return IRNode{}
	}

	// Cond must be binary expr: i < end, i <= end, i > end, i >= end
	condBin, ok := node.Cond.(*ast.BinaryExpr)
	if !ok {
		return IRNode{}
	}
	condIdent, ok := condBin.X.(*ast.Ident)
	if !ok || condIdent.Name != loopIdent.Name {
		return IRNode{}
	}

	// A range takes a snapshot of its end. Use the condition-based
	// lowering whenever the Go bound could change between iterations.
	endCode, constantBound := exactInteger(e.pkg, condBin.Y)
	if !constantBound {
		return IRNode{}
	}

	// A Rust range ignores changes to its binding during the loop.
	counter := e.pkg.TypesInfo.ObjectOf(loopIdent)
	writesCounter := func(x ast.Expr) bool {
		id, ok := ast.Unparen(x).(*ast.Ident)
		return ok && e.pkg.TypesInfo.ObjectOf(id) == counter
	}
	modified := false
	ast.Inspect(node.Body, func(n ast.Node) bool {
		if modified {
			return false
		}
		switch stmt := n.(type) {
		case *ast.AssignStmt:
			for _, target := range stmt.Lhs {
				if writesCounter(target) {
					modified = true
					break
				}
			}
		case *ast.IncDecStmt:
			modified = writesCounter(stmt.X)
		case *ast.RangeStmt:
			modified = writesCounter(stmt.Key) || writesCounter(stmt.Value)
		case *ast.UnaryExpr:
			modified = stmt.Op == token.AND && writesCounter(stmt.X)
		}
		return !modified
	})
	if modified {
		return IRNode{}
	}

	// Post must be inc/dec statement or assign with +=/-=
	stepVal := ""
	isIncrement := false
	isDecrement := false

	if incDec, ok := node.Post.(*ast.IncDecStmt); ok {
		postIdent, ok := incDec.X.(*ast.Ident)
		if !ok || postIdent.Name != loopIdent.Name {
			return IRNode{}
		}
		if incDec.Tok == token.INC {
			isIncrement = true
			stepVal = "1"
		} else if incDec.Tok == token.DEC {
			isDecrement = true
			stepVal = "1"
		}
	} else if assignPost, ok := node.Post.(*ast.AssignStmt); ok {
		if len(assignPost.Lhs) != 1 || len(assignPost.Rhs) != 1 {
			return IRNode{}
		}
		postIdent, ok := assignPost.Lhs[0].(*ast.Ident)
		if !ok || postIdent.Name != loopIdent.Name {
			return IRNode{}
		}
		rhsLit, ok := assignPost.Rhs[0].(*ast.BasicLit)
		if !ok || rhsLit.Kind != token.INT {
			return IRNode{}
		}
		// Rust step_by(0) panics before the body can break. Normalize
		// the Go literal first so octal and hexadecimal steps work too.
		step, ok := exactInteger(e.pkg, rhsLit)
		if !ok || step == "0" {
			return IRNode{}
		}
		if assignPost.Tok == token.ADD_ASSIGN {
			isIncrement = true
			stepVal = step
		} else if assignPost.Tok == token.SUB_ASSIGN {
			isDecrement = true
			stepVal = step
		} else {
			return IRNode{}
		}
	} else {
		return IRNode{}
	}

	// Helper to build a for..in IRTree
	buildForIn := func(rangeExpr string) IRNode {
		return IRTree(TypeKeyword, TagExpr,
			Leaf(WhiteSpace, ind),
			Leaf(ForKeyword, "for"),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, loopVar),
			Leaf(WhiteSpace, " "),
			LeafTag(Keyword, "in", TagRust),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, rangeExpr),
			Leaf(WhiteSpace, " "),
			bodyNode,
			Leaf(NewLine, "\n"),
		)
	}

	// Now compose the Rust range expression
	if isIncrement {
		if condBin.Op == token.LSS {
			// for i := start; i < end; i++ → for i in start..end
			rangeExpr := startVal + ".." + endCode
			if stepVal != "1" {
				rangeExpr = "(" + rangeExpr + ").step_by(" + stepVal + ")"
			}
			return buildForIn(rangeExpr)
		} else if condBin.Op == token.LEQ {
			// for i := start; i <= end; i++ → for i in start..=end
			rangeExpr := startVal + "..=" + endCode
			if stepVal != "1" {
				rangeExpr = "(" + rangeExpr + ").step_by(" + stepVal + ")"
			}
			return buildForIn(rangeExpr)
		}
	} else if isDecrement {
		if condBin.Op == token.GTR {
			// for i := start; i > end; i-- → for i in (end+1..=start).rev()
			rangeExpr := "(" + endCode + " + 1..=" + startVal + ").rev()"
			if stepVal != "1" {
				rangeExpr = "(" + endCode + " + 1..=" + startVal + ").rev().step_by(" + stepVal + ")"
			}
			return buildForIn(rangeExpr)
		} else if condBin.Op == token.GEQ {
			// for i := start; i >= end; i-- → for i in (end..=start).rev()
			rangeExpr := "(" + endCode + "..=" + startVal + ").rev()"
			if stepVal != "1" {
				rangeExpr = "(" + endCode + "..=" + startVal + ").rev().step_by(" + stepVal + ")"
			}
			return buildForIn(rangeExpr)
		}
	}

	return IRNode{}
}

// ============================================================
// Range Statements
// ============================================================

func (e *RustEmitter) PreVisitRangeStmt(node *ast.RangeStmt, indent int) {
	e.indent = indent
}

// A map selected through an index is cloned by the current runtime.
// Writes through the same collection may change an entry still to be read.
// Keep the path up to the first index or slice. In s.Maps[i] the
// collection is s.Maps, so updating s.Count is independent.
func rustMapOwner(x ast.Expr) (owner ast.Expr, indexed bool) {
	owner = x
	for x != nil {
		switch part := ast.Unparen(x).(type) {
		case *ast.IndexExpr:
			indexed = true
			owner, x = part.X, part.X
		case *ast.SliceExpr:
			owner, x = part.X, part.X
		case *ast.SelectorExpr:
			x = part.X
		default:
			return owner, indexed
		}
	}
	return owner, indexed
}

// Rebinding a parent also replaces its collection. Check ancestors
// in both directions, without treating sibling fields as aliases.
func rustPathContains(info *types.Info, parent, child ast.Expr) bool {
	for child != nil {
		if rustSameBinding(info, parent, child) {
			return true
		}
		field, ok := ast.Unparen(child).(*ast.SelectorExpr)
		if !ok {
			break
		}
		child = field.X
	}
	return false
}

// Find local function values in the enclosing function. Follow calls by
// object identity, including aliases and mutually recursive assignments.
func (e *RustEmitter) rangeClosures(at token.Pos) map[types.Object][]ast.Expr {
	bindings := map[types.Object][]ast.Expr{}
	add := func(lhs, rhs ast.Expr) {
		id, ok := ast.Unparen(lhs).(*ast.Ident)
		if !ok {
			return
		}
		obj := e.pkg.TypesInfo.ObjectOf(id)
		if obj == nil {
			return
		}
		if _, ok := obj.Type().Underlying().(*types.Signature); ok {
			bindings[obj] = append(bindings[obj], ast.Unparen(rhs))
		}
	}
	for _, f := range e.pkg.Syntax {
		if f.Pos() > at || f.End() < at {
			continue
		}
		for _, d := range f.Decls {
			if d.Pos() > at || d.End() < at {
				continue
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.AssignStmt:
					if len(x.Lhs) == len(x.Rhs) {
						for i, id := range x.Lhs {
							add(id, x.Rhs[i])
						}
					}
				case *ast.ValueSpec:
					if len(x.Names) == len(x.Values) {
						for i, id := range x.Names {
							add(id, x.Values[i])
						}
					}
				}
				return true
			})
		}
	}
	return bindings
}

// A helper that only queries a parameter's length or capacity cannot
// mutate or leak it. Check the actual parameter object, since reference
// optimization does not cover maps and may be disabled.
func (e *RustEmitter) rustSizeOnlyArg(call *ast.CallExpr, index int) bool {
	info := e.pkg.TypesInfo
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok {
		return false
	}
	fn, ok := info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() != e.pkg.Types {
		return false
	}
	sig := fn.Type().(*types.Signature)
	if sig.Variadic() || index >= sig.Params().Len() {
		return false
	}
	param := sig.Params().At(index)
	for _, file := range e.pkg.Syntax {
		if fn.Pos() < file.Pos() || fn.Pos() > file.End() {
			continue
		}
		for _, decl := range file.Decls {
			d, ok := decl.(*ast.FuncDecl)
			if !ok || info.Defs[d.Name] != fn || d.Body == nil {
				continue
			}
			return rustUsesOnlySize(info, d.Body, param)
		}
	}
	return false
}

func rustUsesOnlySize(info *types.Info, body *ast.BlockStmt, param *types.Var) bool {
	safe := true
	ast.Inspect(body, func(n ast.Node) bool {
		if !safe {
			return false
		}
		if id, ok := n.(*ast.Ident); ok && info.Uses[id] == param {
			safe = false
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		f, _ := ast.Unparen(call.Fun).(*ast.Ident)
		b, ok := info.Uses[f].(*types.Builtin)
		if !ok || (b.Name() != "len" && b.Name() != "cap") {
			return true
		}
		// Skip only a direct size query. An arbitrary expression
		// inside len or cap may itself mutate the collection.
		arg, _ := ast.Unparen(call.Args[0]).(*ast.Ident)
		return info.Uses[arg] != param
	})
	return safe
}

func (e *RustEmitter) checkMapRange(node *ast.RangeStmt) bool {
	// Go skips entries removed before their turn. A body that can
	// clear/delete needs a presence check even for a key-only range.
	// Ordinary reads still perform just the value lookup.
	mayRemove := false
	// The map runtime models writes as replacement, so a later
	// rebind cannot recover the original map's identity.
	root, indexed := rustMapOwner(node.X)
	sharesOwner := func(lhs ast.Expr) bool {
		if !indexed {
			return false
		}
		owner, _ := rustMapOwner(lhs)
		info := e.pkg.TypesInfo
		return rustPathContains(info, root, owner) || rustPathContains(info, owner, root)
	}
	checkIndexed := func(lhs ast.Expr) {
		if sharesOwner(lhs) {
			unsupportedNativeOperator(e.pkg, lhs.Pos(), "Rust cannot mutate a collection during an indexed map range")
		}
	}
	checkWrite := func(lhs ast.Expr) {
		checkIndexed(lhs)
		if rustPathContains(e.pkg.TypesInfo, lhs, node.X) {
			unsupportedNativeOperator(e.pkg, lhs.Pos(), "Rust cannot rebind a ranged map or its owner during iteration")
		}
	}
	var bindings map[types.Object][]ast.Expr
	var inspect func(ast.Node) bool
	var invoke func(ast.Expr)
	invoke = func(expr ast.Expr) {
		switch x := ast.Unparen(expr).(type) {
		case *ast.FuncLit:
			ast.Inspect(x.Body, inspect)
		case *ast.Ident:
			obj := e.pkg.TypesInfo.Uses[x]
			if _, ok := obj.(*types.Var); !ok {
				return
			}
			if bindings == nil {
				bindings = e.rangeClosures(node.Pos())
			}
			defs := bindings[obj]
			delete(bindings, obj)
			for _, def := range defs {
				invoke(def)
			}
		}
	}
	inspect = func(n ast.Node) bool {
		switch stmt := n.(type) {
		case *ast.FuncLit:
			return false // Calls visit the body separately.
		case *ast.CallExpr:
			// A called closure can remove keys even when its body
			// is outside the range. Only conversions and builtins
			// other than delete/clear are known not to do so.
			info := e.pkg.TypesInfo
			if info.Types[stmt.Fun].IsType() {
				break
			}
			if id, ok := ast.Unparen(stmt.Fun).(*ast.Ident); ok {
				if b, ok := info.Uses[id].(*types.Builtin); ok && b.Name() != "clear" && b.Name() != "delete" {
					break
				}
			}
			mayRemove = true
			invoke(stmt.Fun)
			for i, arg := range stmt.Args {
				if ty := info.TypeOf(arg); ty != nil {
					switch ty.Underlying().(type) {
					case *types.Map, *types.Slice:
						if sharesOwner(arg) && !e.rustSizeOnlyArg(stmt, i) {
							unsupportedNativeOperator(e.pkg, arg.Pos(), "Rust cannot pass an indexed map range owner to a potentially mutating call")
						}
					case *types.Signature:
						invoke(arg)
					}
				}
			}
		case *ast.IncDecStmt:
			checkIndexed(stmt.X)
		case *ast.AssignStmt:
			for _, lhs := range stmt.Lhs {
				checkWrite(lhs)
			}
		case *ast.RangeStmt:
			if stmt.Tok == token.ASSIGN {
				checkWrite(stmt.Key)
				checkWrite(stmt.Value)
			}
		}
		return true
	}
	ast.Inspect(node.Body, inspect)
	return mayRemove
}

func (e *RustEmitter) PostVisitRangeStmtKey(node ast.Expr, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitRangeStmtKey))
	for _, t := range tokens {
		t.Kind = TagIdent
		e.fs.AddTree(t)
	}
}

func (e *RustEmitter) PostVisitRangeStmtValue(node ast.Expr, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitRangeStmtValue))
	for _, t := range tokens {
		t.Kind = TagIdent
		e.fs.AddTree(t)
	}
}

func (e *RustEmitter) PostVisitRangeStmtX(node ast.Expr, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitRangeStmtX))
	for _, t := range tokens {
		t.Kind = KindExpr
		e.fs.AddTree(t)
	}
}

// rustSameBinding compares stable paths by object, so a shadowing
// declaration or a write to a different instance is harmless.
func rustSameBinding(info *types.Info, a, b ast.Expr) bool {
	if a == nil || b == nil {
		return false
	}
	switch x := ast.Unparen(a).(type) {
	case *ast.Ident:
		y, ok := ast.Unparen(b).(*ast.Ident)
		return ok && info.ObjectOf(x) != nil && info.ObjectOf(x) == info.ObjectOf(y)
	case *ast.SelectorExpr:
		y, ok := ast.Unparen(b).(*ast.SelectorExpr)
		return ok && x.Sel.Name == y.Sel.Name && rustSameBinding(info, x.X, y.X)
	}
	return false
}

func (e *RustEmitter) PostVisitRangeStmt(node *ast.RangeStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitRangeStmt))
	ind := rustIndent(indent / 2)

	keyCode := ""
	valCode := ""
	xCode := ""
	bodyNode := Leaf(Identifier, "")

	idx := 0
	if node.Key != nil {
		if idx < len(tokens) && tokens[idx].Kind == TagIdent {
			keyCode = tokens[idx].Serialize()
			idx++
		}
	}
	if node.Value != nil {
		if idx < len(tokens) && tokens[idx].Kind == TagIdent {
			valCode = tokens[idx].Serialize()
			idx++
		}
	}
	if idx < len(tokens) {
		xCode = tokens[idx].Serialize()
		idx++
	}
	if idx < len(tokens) {
		bodyNode = tokens[idx]
	}

	isMap := false
	if node.X != nil {
		isMap = e.isMapTypeExpr(node.X)
	}

	// Check for string range
	xType := e.getExprGoType(node.X)
	isString := false
	if xType != nil {
		if basic, ok := xType.Underlying().(*types.Basic); ok && basic.Kind() == types.String {
			isString = true
		}
	}

	if isMap {
		// Map range: iterate using hashMapKeys
		mapGoType := e.getExprGoType(node.X)
		keyCast := ""
		keyIsStr := false
		valType := "Rc<dyn Any>"
		keyType := "Rc<dyn Any>"
		if mapGoType != nil {
			if mapUnderlying, ok := mapGoType.Underlying().(*types.Map); ok {
				keyCast = getRustKeyCast(mapUnderlying.Key())
				keyIsStr = isRustStringKey(mapUnderlying.Key())
				valType = e.qualifiedRustTypeName(mapUnderlying.Elem())
				keyType = e.qualifiedRustTypeName(mapUnderlying.Key())
			}
		}
		_ = keyCast
		_ = keyIsStr
		rangeKey := e.mapTemporary(node.Body)
		mayRemove := e.checkMapRange(node)
		castExpr := ""
		if valType != "Rc<dyn Any>" {
			castExpr = ".downcast_ref::<" + valType + ">().unwrap().clone()"
		}

		keyCastExpr := ""
		if keyType != "Rc<dyn Any>" {
			keyCastExpr = ".downcast_ref::<" + keyType + ">().unwrap().clone()"
		}

		// A map binding or field can be updated by the loop. Borrow it only
		// for each probe, before the body replaces its backing table.
		// Capture computed sources once, including calls and indexed maps.
		rangeMap := e.Opt.mapOperand(tokens[idx-1])
		mapKeysRef := rustMapRead(rangeMap)
		capture := ""
		base := ast.Unparen(node.X)
		for {
			field, ok := base.(*ast.SelectorExpr)
			if !ok {
				break
			}
			base = ast.Unparen(field.X)
		}
		id, simple := base.(*ast.Ident)
		if !simple || keyCode == id.Name || valCode == id.Name {
			temp := e.mapTemporary(node.Body)
			capture = "let " + temp + " = " + mapKeysRef + ";"
			mapKeysRef = temp
		}
		ind4 := ind + "    "
		ind8 := ind + "        "
		var children []IRNode
		children = append(children,
			Leaf(WhiteSpace, ind),
			Leaf(LeftBrace, "{"),
			Leaf(NewLine, "\n"),
		)
		if capture != "" {
			children = append(children, Leaf(WhiteSpace, ind4), Leaf(Identifier, capture), Leaf(NewLine, "\n"))
		}
		// Iterating the owned key snapshot advances even on continue.
		children = append(children, Leaf(WhiteSpace, ind4), Leaf(Identifier, "for "+rangeKey+" in hmap::hashMapKeys("+mapKeysRef+") {"), Leaf(NewLine, "\n"))
		if mayRemove {
			children = append(children, Leaf(WhiteSpace, ind8), Leaf(Identifier, "if !hmap::hashMapContains("+mapKeysRef+", "+rangeKey+".clone()) { continue; }"), Leaf(NewLine, "\n"))
		}
		if keyCode != "_" && keyCode != "" {
			children = append(children,
				Leaf(WhiteSpace, ind8),
				LeafTag(Keyword, "let", TagRust),
				Leaf(WhiteSpace, " "),
				LeafTag(Keyword, "mut", TagRust),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, keyCode),
				Leaf(WhiteSpace, " "),
				Leaf(Assignment, "="),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, rangeKey+".clone()"+keyCastExpr),
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			)
		}
		if valCode != "_" && valCode != "" {
			children = append(children,
				Leaf(WhiteSpace, ind8),
				LeafTag(Keyword, "let", TagRust),
				Leaf(WhiteSpace, " "),
				LeafTag(Keyword, "mut", TagRust),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, valCode),
				Leaf(WhiteSpace, " "),
				Leaf(Assignment, "="),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, "hmap::hashMapGet("+mapKeysRef+", "+rangeKey+")"+castExpr),
				Leaf(Semicolon, ";"),
				Leaf(NewLine, "\n"),
			)
		}
		// Inject body
		children = append(children,
			Leaf(WhiteSpace, ind8),
			bodyNode,
			Leaf(NewLine, "\n"),
			Leaf(WhiteSpace, ind4),
			Leaf(RightBrace, "}"),
			Leaf(NewLine, "\n"),
			Leaf(WhiteSpace, ind),
			Leaf(RightBrace, "}"),
			Leaf(NewLine, "\n"),
		)
		rangeNode := IRTree(RangeStatement, KindStmt, children...)
		rangeNode.OptMeta = &OptMeta{Kind: OptMapOp}
		e.fs.AddTree(rangeNode)
		return
	}

	// If range expression is an inline composite literal, emit a temp variable
	if _, isCompLit := node.X.(*ast.CompositeLit); isCompLit {
		tmpVar := fmt.Sprintf("_range%d", e.rangeVarCounter)
		e.rangeVarCounter++
		ind4 := ind + "    "
		var children []IRNode
		children = append(children,
			Leaf(WhiteSpace, ind),
			Leaf(LeftBrace, "{"),
			Leaf(NewLine, "\n"),
			// let tmpVar = xCode;
			Leaf(WhiteSpace, ind4),
			LeafTag(Keyword, "let", TagRust),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, tmpVar),
			Leaf(WhiteSpace, " "),
			Leaf(Assignment, "="),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, xCode),
			Leaf(Semicolon, ";"),
			Leaf(NewLine, "\n"),
		)
		xCode = tmpVar
		lenExpr := xCode + ".len() as i32"
		if valCode != "" && valCode != "_" {
			loopVar := keyCode
			if loopVar == "_" || loopVar == "" {
				loopVar = fmt.Sprintf("_i%d", e.rangeVarCounter)
				e.rangeVarCounter++
			}
			var valDecl string
			if isString {
				valDecl = fmt.Sprintf("%s        let mut %s = %s.as_bytes()[%s as usize] as i8;\n", ind, valCode, xCode, loopVar)
			} else {
				valDecl = fmt.Sprintf("%s        let mut %s = %s[%s as usize].clone();\n", ind, valCode, xCode, loopVar)
			}
			injectedBody := injectIntoBlock(bodyNode, Leaf(Identifier, valDecl))
			children = append(children,
				Leaf(WhiteSpace, ind4),
				Leaf(ForKeyword, "for"),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, loopVar),
				Leaf(WhiteSpace, " "),
				LeafTag(Keyword, "in", TagRust),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, "0.."+lenExpr),
				Leaf(WhiteSpace, " "),
				injectedBody,
				Leaf(NewLine, "\n"),
			)
		} else {
			loopVar := keyCode
			if loopVar == "_" || loopVar == "" {
				loopVar = fmt.Sprintf("_i%d", e.rangeVarCounter)
				e.rangeVarCounter++
			}
			children = append(children,
				Leaf(WhiteSpace, ind4),
				Leaf(ForKeyword, "for"),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, loopVar),
				Leaf(WhiteSpace, " "),
				LeafTag(Keyword, "in", TagRust),
				Leaf(WhiteSpace, " "),
				Leaf(Identifier, "0.."+lenExpr),
				Leaf(WhiteSpace, " "),
				bodyNode,
				Leaf(NewLine, "\n"),
			)
		}
		children = append(children,
			Leaf(WhiteSpace, ind),
			Leaf(RightBrace, "}"),
			Leaf(NewLine, "\n"),
		)
		e.fs.AddTree(IRTree(RangeStatement, KindStmt, children...))
		return
	}

	// Slice/string range with key and value — use for..in pattern for correct continue semantics
	if valCode != "" && valCode != "_" {
		loopVar := keyCode
		if loopVar == "_" || loopVar == "" {
			loopVar = fmt.Sprintf("_i%d", e.rangeVarCounter)
			e.rangeVarCounter++
		}

		var valDecl string
		if isString {
			valDecl = fmt.Sprintf("%s    let mut %s = %s.as_bytes()[%s as usize] as i8;\n", ind, valCode, xCode, loopVar)
		} else {
			valDecl = fmt.Sprintf("%s    let mut %s = %s[%s as usize].clone();\n", ind, valCode, xCode, loopVar)
		}
		// Inject val decl into body, preserving tree structure
		injectedBody := injectIntoBlock(bodyNode, Leaf(Identifier, valDecl))

		lenExpr := xCode + ".len() as i32"
		e.fs.AddTree(IRTree(RangeStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			Leaf(ForKeyword, "for"),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, loopVar),
			Leaf(WhiteSpace, " "),
			LeafTag(Keyword, "in", TagRust),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, "0.."+lenExpr),
			Leaf(WhiteSpace, " "),
			injectedBody,
			Leaf(NewLine, "\n"),
		))
	} else {
		// Key-only or no-key range — use for..in pattern for correct continue semantics
		loopVar := keyCode
		if loopVar == "_" || loopVar == "" {
			loopVar = fmt.Sprintf("_i%d", e.rangeVarCounter)
			e.rangeVarCounter++
		}

		lenExpr := xCode + ".len() as i32"
		e.fs.AddTree(IRTree(RangeStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			Leaf(ForKeyword, "for"),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, loopVar),
			Leaf(WhiteSpace, " "),
			LeafTag(Keyword, "in", TagRust),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, "0.."+lenExpr),
			Leaf(WhiteSpace, " "),
			bodyNode,
			Leaf(NewLine, "\n"),
		))
	}
}

// ============================================================
// Switch / Case Statements
// ============================================================

func (e *RustEmitter) PreVisitSwitchStmt(node *ast.SwitchStmt, indent int) {
	e.indent = indent
}

func (e *RustEmitter) PostVisitSwitchStmtTag(node ast.Expr, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitSwitchStmtTag))
	for _, t := range tokens {
		t.Kind = KindExpr
		e.fs.AddTree(t)
	}
}

func (e *RustEmitter) PostVisitSwitchStmt(node *ast.SwitchStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitSwitchStmt))
	ind := rustIndent(indent / 2)

	tagCode := ""
	idx := 0
	if idx < len(tokens) {
		tagCode = tokens[idx].Serialize()
		idx++
	}

	// Cast small-int match tags to i32 so they match i32 constants
	needsWildcard := false
	if node.Tag != nil {
		tagType := e.getExprGoType(node.Tag)
		if tagType != nil {
			if basic, ok := tagType.Underlying().(*types.Basic); ok {
				switch basic.Kind() {
				case types.Int8, types.Uint8, types.Int16, types.Uint16:
					tagCode = fmt.Sprintf("%s as i32", tagCode)
					// Check if there's already a default case
					hasDefault := false
					if node.Body != nil {
						for _, stmt := range node.Body.List {
							if cc, ok := stmt.(*ast.CaseClause); ok && len(cc.List) == 0 {
								hasDefault = true
								break
							}
						}
					}
					if !hasDefault {
						needsWildcard = true
					}
				}
			}
		}
	}

	var children []IRNode
	children = append(children,
		Leaf(WhiteSpace, ind),
		Leaf(SwitchKeyword, "match"),
		Leaf(WhiteSpace, " "),
		Leaf(Identifier, tagCode),
		Leaf(WhiteSpace, " "),
		Leaf(LeftBrace, "{"),
		Leaf(NewLine, "\n"),
	)
	for i := idx; i < len(tokens); i++ {
		children = append(children, tokens[i])
	}
	if needsWildcard {
		children = append(children,
			Leaf(WhiteSpace, ind),
			Leaf(DefaultKeyword, "_"),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, "=>"),
			Leaf(WhiteSpace, " "),
			Leaf(LeftBrace, "{"),
			Leaf(RightBrace, "}"),
			Leaf(NewLine, "\n"),
		)
	}
	children = append(children,
		Leaf(WhiteSpace, ind),
		Leaf(RightBrace, "}"),
		Leaf(NewLine, "\n"),
	)
	e.fs.AddTree(IRTree(SwitchStatement, KindStmt, children...))
}

func (e *RustEmitter) PreVisitCaseClause(node *ast.CaseClause, indent int) {
	e.indent = indent
}

func (e *RustEmitter) PostVisitCaseClauseListExpr(node ast.Expr, index int, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitCaseClauseListExpr))
	for _, t := range tokens {
		t.Kind = KindExpr
		e.fs.AddTree(t)
	}
}

func (e *RustEmitter) PostVisitCaseClauseList(node []ast.Expr, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitCaseClauseList))
	var exprs []string
	for _, t := range tokens {
		if t.Serialize() != "" {
			exprs = append(exprs, t.Serialize())
		}
	}
	e.fs.AddLeaf(strings.Join(exprs, " | "), KindExpr, nil)
}

func (e *RustEmitter) PostVisitCaseClause(node *ast.CaseClause, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitCaseClause))
	ind := rustIndent(indent / 2)

	var children []IRNode
	idx := 0
	if len(node.List) == 0 {
		children = append(children,
			Leaf(WhiteSpace, ind),
			Leaf(DefaultKeyword, "_"),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, "=>"),
			Leaf(WhiteSpace, " "),
			Leaf(LeftBrace, "{"),
			Leaf(NewLine, "\n"),
		)
	} else {
		caseExprs := ""
		if idx < len(tokens) {
			caseExprs = tokens[idx].Serialize()
			idx++
		}
		children = append(children,
			Leaf(WhiteSpace, ind),
			Leaf(Identifier, caseExprs),
			Leaf(WhiteSpace, " "),
			Leaf(Identifier, "=>"),
			Leaf(WhiteSpace, " "),
			Leaf(LeftBrace, "{"),
			Leaf(NewLine, "\n"),
		)
	}
	for i := idx; i < len(tokens); i++ {
		children = append(children, tokens[i])
	}
	children = append(children,
		Leaf(WhiteSpace, ind),
		Leaf(RightBrace, "}"),
		Leaf(NewLine, "\n"),
	)
	e.fs.AddTree(IRTree(CaseClauseStatement, KindStmt, children...))
}

// ============================================================
// Inc/Dec Statements
// ============================================================

func (e *RustEmitter) PostVisitIncDecStmt(node *ast.IncDecStmt, indent int) {
	tokens := e.fs.CollectForest(string(PreVisitIncDecStmt))
	xNode := collectToNode(tokens)
	ind := rustIndent(indent / 2)
	if node.Tok == token.INC {
		e.fs.AddTree(IRTree(IncDecStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			xNode,
			Leaf(WhiteSpace, " "),
			Leaf(ArithmeticOperator, "+="),
			Leaf(WhiteSpace, " "),
			Leaf(NumberLiteral, "1"),
			Leaf(Semicolon, ";"),
			Leaf(NewLine, "\n"),
		))
	} else {
		e.fs.AddTree(IRTree(IncDecStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			xNode,
			Leaf(WhiteSpace, " "),
			Leaf(ArithmeticOperator, "-="),
			Leaf(WhiteSpace, " "),
			Leaf(NumberLiteral, "1"),
			Leaf(Semicolon, ";"),
			Leaf(NewLine, "\n"),
		))
	}
}

// ============================================================
// Branch Statements (break, continue)
// ============================================================

func (e *RustEmitter) PreVisitBranchStmt(node *ast.BranchStmt, indent int) {
	ind := rustIndent(indent / 2)
	switch node.Tok {
	case token.BREAK:
		e.fs.AddTree(IRTree(BranchStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			Leaf(BreakKeyword, "break"),
			Leaf(Semicolon, ";"),
			Leaf(NewLine, "\n"),
		))
	case token.CONTINUE:
		e.fs.AddTree(IRTree(BranchStatement, KindStmt,
			Leaf(WhiteSpace, ind),
			Leaf(ContinueKeyword, "continue"),
			Leaf(Semicolon, ";"),
			Leaf(NewLine, "\n"),
		))
	}
}

// Inlining a closure at a use site with a shadowed capture would silently
// rebind the name. Keep the original declaration whenever bindings differ.
func (e *RustEmitter) canInlineLocalClosure(name *ast.Ident, lit *ast.FuncLit, renderedBytes int) bool {
	info := e.pkg.TypesInfo
	captures := map[types.Object]bool{}
	var collect func(ast.Node) bool
	collect = func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			// Only the receiver or package is resolved in lexical scope.
			ast.Inspect(sel.X, collect)
			return false
		}
		if id, ok := n.(*ast.Ident); ok {
			obj := info.Uses[id]
			if obj != nil && obj.Parent() != nil && (obj.Pos() < lit.Pos() || obj.Pos() > lit.End()) {
				// Expanding an earlier closure embeds all of its free names
				// here, including captures of further expanded closures.
				if nested, ok := e.localClosureCaptures[obj]; ok {
					for outer := range nested {
						captures[outer] = true
					}
				} else {
					captures[obj] = true
				}
			}
		}
		return true
	}
	ast.Inspect(lit.Body, collect)
	// Only direct calls have an expression substitution. A value use
	// needs the original binding. Distinct Rust closure types cannot
	// be reassigned safely by the current backend.
	calls := map[*ast.Ident]bool{}
	for _, file := range e.pkg.Syntax {
		if name.Pos() < file.Pos() || name.Pos() > file.End() {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok && info.Uses[id] == info.Defs[name] {
					calls[id] = true
				}
			case *ast.AssignStmt:
				for _, lhs := range x.Lhs {
					if id, ok := ast.Unparen(lhs).(*ast.Ident); ok && info.Uses[id] == info.Defs[name] {
						unsupportedNativeOperator(e.pkg, id.Pos(), "Rust cannot reassign a local closure")
					}
				}
			}
			return true
		})
	}
	for use, obj := range info.Uses {
		if obj != info.Defs[name] {
			continue
		}
		if !calls[use] {
			return false
		}
		scope := e.pkg.Types.Scope().Innermost(use.Pos())
		if scope == nil {
			return false
		}
		for capture := range captures {
			_, bound := scope.LookupParent(capture.Name(), use.Pos())
			if bound != capture {
				return false
			}
		}
	}
	// Count bytes after nested substitutions. A closure with no captured
	// variables can share a binding. A captured closure must keep each
	// call's borrows local, even with many direct calls. Diagnose excessive
	// duplication instead of silently extending a borrow across calls.
	const shareAfter = 4096
	const maxCapturedExpansion = 1 << 20
	if len(calls) > 1 && renderedBytes > shareAfter/len(calls) {
		capturesVar := false
		for capture := range captures {
			if _, ok := capture.(*types.Var); ok {
				capturesVar = true
				break
			}
		}
		if !capturesVar {
			return false
		}
		if renderedBytes > maxCapturedExpansion/len(calls) {
			unsupportedNativeOperator(e.pkg, name.Pos(), "Rust captured closure expansion exceeds 1 MiB")
		}
	}
	if e.localClosureCaptures == nil {
		e.localClosureCaptures = make(map[types.Object]map[types.Object]bool)
	}
	e.localClosureCaptures[info.Defs[name]] = captures
	return true
}
