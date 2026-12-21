package gasvm

import (
	"go/ast"
	"go/token"
)

func (c *compiler) statements(nodes []ast.Stmt) {
	for _, node := range nodes {
		c.statement(node)
	}
}

func (c *compiler) statement(node ast.Stmt) {
	c.statementDepth++
	defer func() { c.statementDepth-- }()
	if c.statementDepth > MaxNesting {
		c.fail(node.Pos(), "maximum statement nesting exceeded")
	}
	switch n := node.(type) {
	case *ast.EmptyStmt:
	case *ast.BlockStmt:
		defer c.scope()()
		c.statements(n.List)
	case *ast.AssignStmt:
		c.assign(n)
	case *ast.IncDecStmt:
		tok := token.ADD_ASSIGN
		if n.Tok == token.DEC {
			tok = token.SUB_ASSIGN
		}
		one := &ast.BasicLit{ValuePos: n.TokPos, Kind: token.INT, Value: "1"}
		switch x := n.X.(type) {
		case *ast.SelectorExpr:
			c.assignPart(x, tok, one)
			return
		case *ast.IndexExpr:
			c.incDecIndex(&ast.AssignStmt{Lhs: []ast.Expr{x}, TokPos: n.TokPos, Tok: tok, Rhs: []ast.Expr{one}}, x)
			return
		}
		b := c.assignedLocal(n.X)
		c.need(n.Pos(), b.t, Int)
		c.emit(OpLoad, b.slot)
		c.literal(IntValue(1))
		op := OpAdd
		if n.Tok == token.DEC {
			op = OpSub
		}
		c.emit(op, 0)
		c.emit(OpStore, b.slot)
	case *ast.DeclStmt:
		c.declStmt(n)
	case *ast.ExprStmt:
		if _, ok := n.X.(*ast.CallExpr); !ok {
			c.fail(n.Pos(), "expected a host call as a statement")
		}
		if c.expr(n.X, 0).t != Void {
			c.emit(OpPop, 0)
		}
	case *ast.IfStmt:
		c.ifStmt(n)
	case *ast.ForStmt:
		c.forStmt(n)
	case *ast.SwitchStmt:
		c.switchStmt(n)
	case *ast.BranchStmt:
		c.branch(n)
	case *ast.ReturnStmt:
		c.ret(n)
	default:
		c.fail(node.Pos(), "unsupported statement")
	}
}

func (c *compiler) declStmt(n *ast.DeclStmt) {
	gen, ok := n.Decl.(*ast.GenDecl)
	if !ok || gen.Tok != token.VAR {
		c.fail(n.Pos(), "only var array declarations are supported")
	}
	for _, spec := range gen.Specs {
		vs := spec.(*ast.ValueSpec)
		if len(vs.Names) != 1 || len(vs.Values) > 1 {
			c.fail(vs.Pos(), "declare one array per var")
		}
		switch {
		case len(vs.Values) == 0:
			at, ok := vs.Type.(*ast.ArrayType)
			if !ok {
				c.fail(vs.Pos(), "only array variables can be declared with var")
			}
			c.arrayDecl(vs.Names[0], at, nil)
		default:
			lit, ok := vs.Values[0].(*ast.CompositeLit)
			var at *ast.ArrayType
			if ok {
				at, ok = lit.Type.(*ast.ArrayType)
			}
			if !ok || vs.Type != nil {
				c.fail(vs.Pos(), "expected var name = [N]T{...}")
			}
			c.arrayDecl(vs.Names[0], at, lit.Elts)
		}
	}
}

func (c *compiler) assignedLocal(node ast.Expr) binding {
	if id, ok := node.(*ast.Ident); ok {
		if b, found := c.lookup(id.Name); found && !b.array {
			return b
		}
	}
	c.fail(node.Pos(), "assignment requires a declared local variable")
	return binding{}
}

var compoundOps = map[token.Token]Opcode{
	token.ADD_ASSIGN: OpAdd, token.SUB_ASSIGN: OpSub, token.MUL_ASSIGN: OpMul,
	token.QUO_ASSIGN: OpDiv, token.REM_ASSIGN: OpMod, token.AND_ASSIGN: OpBitAnd,
	token.OR_ASSIGN: OpBitOr, token.XOR_ASSIGN: OpBitXor, token.AND_NOT_ASSIGN: OpBitClear,
	token.SHL_ASSIGN: OpShiftLeft, token.SHR_ASSIGN: OpShiftRight,
}

func (c *compiler) assign(n *ast.AssignStmt) {
	if len(n.Lhs) != 1 || len(n.Rhs) != 1 {
		c.fail(n.Pos(), "assignment requires one local and one value")
	}
	lhs, rhs := n.Lhs[0], n.Rhs[0]
	if ix, ok := lhs.(*ast.IndexExpr); ok {
		c.assignIndex(n, ix)
		return
	}
	if sel, ok := lhs.(*ast.SelectorExpr); ok {
		c.assignPart(sel, n.Tok, rhs)
		return
	}
	if n.Tok == token.DEFINE {
		id, ok := lhs.(*ast.Ident)
		if !ok {
			c.fail(lhs.Pos(), "expected a local name")
		}
		if lit, ok := rhs.(*ast.CompositeLit); ok {
			at, isArray := lit.Type.(*ast.ArrayType)
			if !isArray {
				c.fail(rhs.Pos(), "expected an array literal")
			}
			c.arrayDecl(id, at, lit.Elts)
			return
		}
		t := c.expr(rhs, 0).t
		if t == Void {
			c.fail(rhs.Pos(), "expected a value")
		}
		b := c.declare(id, t)
		c.emit(OpStore, b.slot)
		return
	}
	b := c.assignedLocal(lhs)
	if n.Tok == token.ASSIGN {
		c.need(rhs.Pos(), c.expr(rhs, 0).t, b.t)
	} else {
		op := c.compoundOp(lhs.Pos(), n.Tok, b.t)
		c.emit(OpLoad, b.slot)
		c.need(rhs.Pos(), c.expr(rhs, 0).t, rightOperand(op, b.t))
		c.emit(op, 0)
	}
	c.emit(OpStore, b.slot)
}

var floatCompoundOps = map[token.Token]Opcode{
	token.ADD_ASSIGN: OpFAdd, token.SUB_ASSIGN: OpFSub, token.MUL_ASSIGN: OpFMul, token.QUO_ASSIGN: OpFDiv,
}

var coordCompoundOps = map[token.Token]Opcode{
	token.ADD_ASSIGN: OpCoordAdd, token.SUB_ASSIGN: OpCoordSub, token.MUL_ASSIGN: OpCoordMul, token.QUO_ASSIGN: OpCoordDiv,
}

// assignPart compiles p.x = v and p.x op= v for a local coord.
func (c *compiler) assignPart(sel *ast.SelectorExpr, tok token.Token, rhs ast.Expr) {
	b := c.assignedLocal(sel.X)
	c.need(sel.X.Pos(), b.t, Coord)
	get, set := c.part(sel)
	c.emit(OpLoad, b.slot)
	if tok == token.ASSIGN {
		c.need(rhs.Pos(), c.expr(rhs, 0).t, Int)
	} else {
		op := c.compoundOp(sel.Pos(), tok, Int)
		c.emit(OpLoad, b.slot)
		c.emit(get, 0)
		c.need(rhs.Pos(), c.expr(rhs, 0).t, Int)
		c.emit(op, 0)
	}
	c.emit(set, 0)
	c.emit(OpStore, b.slot)
}

func (c *compiler) compoundOp(pos token.Pos, tok token.Token, t Type) Opcode {
	ops := compoundOps
	switch t {
	case Float:
		ops = floatCompoundOps
	case Coord:
		ops = coordCompoundOps
	case Int:
	default:
		c.fail(pos, "compound assignment requires int, float or coord")
	}
	op, ok := ops[tok]
	if !ok {
		c.fail(pos, "operator %s is not defined on %s", tok, t)
	}
	return op
}

// incDecIndex compiles name[i]++ and name[i]--, which are name[i] += 1 and
// name[i] -= 1.
func (c *compiler) incDecIndex(n *ast.AssignStmt, ix *ast.IndexExpr) {
	if id, ok := ix.X.(*ast.Ident); ok {
		// As for a scalar, say that the element is not an int rather than
		// that the implied 1 has the wrong type.
		if b, found := c.lookup(id.Name); found && b.array {
			c.need(n.Pos(), b.t, Int)
		}
	}
	c.assignIndex(n, ix)
}

// assignIndex compiles name[i] = v and name[i] op= v for local arrays.
func (c *compiler) assignIndex(n *ast.AssignStmt, ix *ast.IndexExpr) {
	id, ok := ix.X.(*ast.Ident)
	if !ok || n.Tok == token.DEFINE {
		c.fail(n.Pos(), "assignment requires a declared local array element")
	}
	b, found := c.lookup(id.Name)
	if !found || !b.array {
		c.fail(id.Pos(), "%q is not a local array (tables are read-only)", id.Name)
	}
	c.need(ix.Index.Pos(), c.expr(ix.Index, 0).t, Int)
	if n.Tok == token.ASSIGN {
		c.need(n.Rhs[0].Pos(), c.expr(n.Rhs[0], 0).t, b.t)
		c.emitArray(OpStoreIdx, b.slot, b.n)
		return
	}
	op := c.compoundOp(n.Pos(), n.Tok, b.t)
	tmp := c.tempSlot(n.Pos())
	c.emit(OpStore, tmp)
	c.emit(OpLoad, tmp)
	c.emit(OpLoad, tmp)
	c.emitArray(OpLoadIdx, b.slot, b.n)
	c.need(n.Rhs[0].Pos(), c.expr(n.Rhs[0], 0).t, rightOperand(op, b.t))
	c.emit(op, 0)
	c.emitArray(OpStoreIdx, b.slot, b.n)
}

func (c *compiler) ret(n *ast.ReturnStmt) {
	if len(n.Results) > 1 {
		c.fail(n.Pos(), "return accepts at most one value")
	}
	if len(n.Results) == 0 {
		c.need(n.Pos(), Void, c.entry.result)
	} else {
		t := c.expr(n.Results[0], 0).t
		if !isValueType(t) {
			c.fail(n.Pos(), "expected a return value")
		}
		if !c.topLevel {
			c.need(n.Pos(), t, c.entry.result)
		}
	}
	c.emit(OpReturn, len(n.Results))
}

// conditionBranch consumes a boolean expression or emits direct control
// flow for a constant guard. -1 means the branch is never taken.
func (c *compiler) conditionBranch(node ast.Expr, onTrue bool) int {
	start := c.pc()
	// A direct negation can invert the branch instead of computing a value.
	if unary, ok := node.(*ast.UnaryExpr); ok && unary.Op == token.NOT {
		node, onTrue = unary.X, !onTrue
	}
	expr := c.expr(node, 0)
	c.need(node.Pos(), expr.t, Bool)
	if truth, known := expr.constant.Bool(); known {
		c.entry.code = c.entry.code[:start]
		if truth != onTrue {
			return -1
		}
		return c.emit(OpJump, 0)
	}
	if onTrue {
		return c.emit(OpJumpTrue, 0)
	}
	return c.emit(OpJumpFalse, 0)
}

func (c *compiler) ifStmt(n *ast.IfStmt) {
	defer c.scope()()
	if n.Init != nil {
		c.statement(n.Init)
	}
	skip := c.conditionBranch(n.Cond, false)
	c.statement(n.Body)
	if n.Else == nil {
		c.patch(skip, c.pc())
		return
	}
	done := c.emit(OpJump, 0)
	c.patch(skip, c.pc())
	c.statement(n.Else)
	c.patch(done, c.pc())
}

func (c *compiler) forStmt(n *ast.ForStmt) {
	defer c.scope()()
	if n.Init != nil {
		c.statement(n.Init)
	}
	head := c.pc()
	exit := -1
	if n.Cond != nil {
		exit = c.conditionBranch(n.Cond, false)
	}
	block := &control{loop: true}
	c.control = append(c.control, block)
	c.statement(n.Body)
	c.control = c.control[:len(c.control)-1]
	for _, jump := range block.continues {
		c.patch(jump, c.pc())
	}
	if n.Post != nil {
		if assign, ok := n.Post.(*ast.AssignStmt); ok && assign.Tok == token.DEFINE {
			c.fail(n.Post.Pos(), "loop post statement cannot declare locals")
		}
		c.statement(n.Post)
	}
	c.emit(OpJump, head)
	end := c.pc()
	c.patch(exit, end)
	for _, jump := range block.breaks {
		c.patch(jump, end)
	}
	if exit == -1 {
		reached := reachable(c.entry.code, head)
		if reached[end] {
			return
		}
		for pc := head; pc < end; pc++ {
			if reached[pc] && c.entry.code[pc].op == OpReturn {
				return
			}
		}
		c.fail(n.Pos(), "unconditional loop has no reachable break or return")
	}
}

func (c *compiler) branch(n *ast.BranchStmt) {
	if n.Label != nil || (n.Tok != token.BREAK && n.Tok != token.CONTINUE) {
		c.fail(n.Pos(), "only unlabeled break and continue are supported")
	}
	for i := len(c.control) - 1; i >= 0; i-- {
		block := c.control[i]
		if n.Tok == token.BREAK {
			block.breaks = append(block.breaks, c.emit(OpJump, 0))
			return
		}
		if block.loop {
			block.continues = append(block.continues, c.emit(OpJump, 0))
			return
		}
	}
	c.fail(n.Pos(), "%s outside a compatible control block", n.Tok)
}

func (c *compiler) switchStmt(n *ast.SwitchStmt) {
	defer c.scope()()
	if n.Init != nil {
		c.statement(n.Init)
	}
	tag := expression{Bool, BoolValue(true)}
	var slot int
	if n.Tag != nil {
		start := c.pc()
		tag = c.expr(n.Tag, 0)
		if tag.t == Void || tag.t == Float {
			c.fail(n.Tag.Pos(), "switch requires an int, bool or coord value")
		}
		if tag.constant.t != Void {
			c.entry.code = c.entry.code[:start]
		} else {
			slot = c.local(n.Tag.Pos(), tag.t).slot
			c.emit(OpStore, slot)
		}
	}
	type clause struct {
		node  *ast.CaseClause
		jumps []int
	}
	var clauses []clause
	defaultIndex := -1
	for _, stmt := range n.Body.List {
		cs := stmt.(*ast.CaseClause)
		current := clause{node: cs}
		if len(cs.List) == 0 {
			if defaultIndex != -1 {
				c.fail(cs.Pos(), "duplicate default clause")
			}
			defaultIndex = len(clauses)
		}
		for _, condition := range cs.List {
			if n.Tag == nil {
				if jump := c.conditionBranch(condition, true); jump >= 0 {
					current.jumps = append(current.jumps, jump)
				}
				continue
			}
			start := c.pc()
			if tag.constant.t == Void {
				c.emit(OpLoad, slot)
			} else {
				c.literal(tag.constant)
			}
			test := c.expr(condition, 0)
			c.need(condition.Pos(), test.t, tag.t)
			if tag.constant.t != Void && test.constant.t != Void {
				c.entry.code = c.entry.code[:start]
				if tag.constant == test.constant {
					current.jumps = append(current.jumps, c.emit(OpJump, 0))
				}
			} else {
				c.emit(OpEq, 0)
				current.jumps = append(current.jumps, c.emit(OpJumpTrue, 0))
			}
		}
		clauses = append(clauses, current)
	}
	noMatch := c.emit(OpJump, 0)
	block := &control{}
	c.control = append(c.control, block)
	for i, cs := range clauses {
		if i == defaultIndex {
			c.patch(noMatch, c.pc())
		}
		for _, jump := range cs.jumps {
			c.patch(jump, c.pc())
		}
		closeScope := c.scope()
		c.statements(cs.node.Body)
		closeScope()
		block.breaks = append(block.breaks, c.emit(OpJump, 0))
	}
	c.control = c.control[:len(c.control)-1]
	if defaultIndex == -1 {
		c.patch(noMatch, c.pc())
	}
	for _, jump := range block.breaks {
		c.patch(jump, c.pc())
	}
}
