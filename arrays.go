package gasvm

import (
	"go/ast"
	"go/token"
)

// index compiles name[i] for a local array or a constant table.
func (c *compiler) index(n *ast.IndexExpr, depth int) expression {
	id, ok := n.X.(*ast.Ident)
	if !ok {
		c.fail(n.Pos(), "expected an array or table name")
	}
	if b, found := c.lookup(id.Name); found {
		if !b.array {
			c.fail(id.Pos(), "%q is not an array", id.Name)
		}
		c.need(n.Index.Pos(), c.expr(n.Index, depth).t, Int)
		c.emitArray(OpLoadIdx, b.slot, b.n)
		return expression{t: b.t}
	}
	if i, found := c.tables[id.Name]; found {
		c.need(n.Index.Pos(), c.expr(n.Index, depth).t, Int)
		c.emit(OpTable, i)
		return expression{t: c.program.tables[i].t}
	}
	c.fail(id.Pos(), "unknown array or table %q", id.Name)
	return expression{}
}

// denseCall compiles dense(out, weights, bias, in).
func (c *compiler) denseCall(n *ast.CallExpr) {
	if len(n.Args) != 4 {
		c.fail(n.Pos(), "dense takes (out, weights, bias, in)")
	}
	array := func(e ast.Expr) binding {
		if id, ok := e.(*ast.Ident); ok {
			if b, found := c.lookup(id.Name); found && b.array && b.t == Float {
				return b
			}
		}
		c.fail(e.Pos(), "dense needs a local float array here")
		return binding{}
	}
	tableID := func(e ast.Expr, want int) int {
		if id, ok := e.(*ast.Ident); ok {
			_, shadowed := c.lookup(id.Name)
			if i, found := c.tables[id.Name]; found && !shadowed && c.program.tables[i].t == Float {
				if got := len(c.program.tables[i].data); got != want {
					c.fail(e.Pos(), "table %q has %d elements, dense needs %d", id.Name, got, want)
				}
				return i
			}
		}
		c.fail(e.Pos(), "dense needs a float constant table here")
		return 0
	}
	out, in := array(n.Args[0]), array(n.Args[3])
	if out.slot == in.slot {
		c.fail(n.Pos(), "dense output must be a different array from its input")
	}
	if in.n > maxTableLen/out.n {
		c.fail(n.Pos(), "dense layer is too large")
	}
	at := c.emit(OpDense, 0)
	c.entry.code[at].d = &dense{out: out.slot, nOut: out.n, in: in.slot, nIn: in.n,
		w: tableID(n.Args[1], in.n*out.n), b: tableID(n.Args[2], out.n)}
}

// builtin compiles conversions, tanh, len and dense. ok is false for other names.
func (c *compiler) builtin(n *ast.CallExpr, name string, depth int) (expression, bool) {
	switch name {
	case "int", "int32", "float", "float32", "tanh":
	case "dense":
		c.denseCall(n)
		return expression{t: Void}, true
	case "len":
		if len(n.Args) != 1 {
			c.fail(n.Pos(), "len takes one array or table")
		}
		id, ok := n.Args[0].(*ast.Ident)
		if !ok {
			c.fail(n.Pos(), "len takes one array or table")
		}
		if b, found := c.lookup(id.Name); found && b.array {
			return c.literal(IntValue(int32(b.n))), true
		}
		if i, found := c.tables[id.Name]; found {
			return c.literal(IntValue(int32(len(c.program.tables[i].data)))), true
		}
		c.fail(id.Pos(), "unknown array or table %q", id.Name)
	default:
		return expression{}, false
	}
	if len(n.Args) != 1 {
		c.fail(n.Pos(), "%s takes one argument", name)
	}
	start := c.pc()
	a := c.expr(n.Args[0], depth)
	var op Opcode
	var result Type
	switch name {
	case "int", "int32":
		result = Int
		if a.t == Float {
			op = OpFloatToInt
		} else {
			c.need(n.Args[0].Pos(), a.t, Int)
			return a, true
		}
	case "float", "float32":
		result = Float
		if a.t == Int {
			op = OpIntToFloat
		} else {
			c.need(n.Args[0].Pos(), a.t, Float)
			return a, true
		}
	default:
		c.need(n.Args[0].Pos(), a.t, Float)
		op, result = OpTanh, Float
	}
	if a.constant.t != Void {
		v, _ := evaluate(op, a.constant, a.constant)
		c.entry.code = c.entry.code[:start]
		return c.literal(v), true
	}
	c.emit(op, 0)
	return expression{t: result}, true
}

// arrayShape validates [N]T or [...]T with elts elements already counted.
func (c *compiler) arrayShape(at *ast.ArrayType, elts int, limit int) (Type, int) {
	t := c.scriptType(at.Elt)
	var n int
	switch l := at.Len.(type) {
	case *ast.BasicLit:
		if l.Kind != token.INT {
			c.fail(l.Pos(), "array length must be an integer literal")
		}
		n = int(c.intValue(l, false).n)
	case *ast.Ellipsis:
		n = elts
	default:
		c.fail(at.Pos(), "array length must be an integer literal")
	}
	if n < 1 || n > limit || elts > n {
		c.fail(at.Pos(), "invalid array length or element count")
	}
	return t, n
}

// arrayDecl handles `name := [N]T{...}` and `var name = [N]T{...}` or `var name [N]T`.
// Without elements the array is a zeroed local. With elements it is a program-wide
// constant table, allowed only as a direct top-level statement.
func (c *compiler) arrayDecl(id *ast.Ident, at *ast.ArrayType, elts []ast.Expr) {
	if len(elts) == 0 {
		t, n := c.arrayShape(at, 0, maxLocals)
		c.declareArray(id, t, n, true)
		return
	}
	if !c.topLevel || c.statementDepth != 1 {
		c.fail(id.Pos(), "constant tables must be declared as direct top-level statements")
	}
	if !validName(id.Name) {
		c.fail(id.Pos(), "invalid table name %q", id.Name)
	}
	if _, dup := c.tables[id.Name]; dup || len(c.program.tables) >= maxItems {
		c.fail(id.Pos(), "duplicate table %q or too many tables", id.Name)
	}
	t, n := c.arrayShape(at, len(elts), maxTableLen)
	tab := table{t: t, data: make([]int32, n)}
	for i, e := range elts {
		tab.data[i] = c.tableElement(e, t).n
	}
	c.tables[id.Name] = len(c.program.tables)
	c.program.tables = append(c.program.tables, tab)
}

func (c *compiler) tableElement(node ast.Expr, t Type) Value {
	negative := false
	for {
		switch n := node.(type) {
		case *ast.ParenExpr:
			node = n.X
			continue
		case *ast.UnaryExpr:
			if n.Op == token.SUB || n.Op == token.ADD {
				negative = negative != (n.Op == token.SUB)
				node = n.X
				continue
			}
		case *ast.BasicLit:
			switch {
			case n.Kind == token.INT && t == Int:
				return c.intValue(n, negative)
			case n.Kind == token.INT && t == Float:
				return FloatValue(float32(c.intValue(n, negative).n))
			case n.Kind == token.FLOAT && t == Float:
				return c.floatValue(n, negative)
			}
		case *ast.Ident:
			if t == Bool && !negative && (n.Name == "true" || n.Name == "false") {
				return BoolValue(n.Name == "true")
			}
		}
		c.fail(node.Pos(), "table elements must be %s literals", t)
	}
}
