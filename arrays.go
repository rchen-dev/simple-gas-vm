package gasvm

import (
	"errors"
	"go/ast"
	"go/token"
)

// table finds a table that the script or the host declared, and adds a host
// table to the program when it is first used.
func (c *compiler) table(name string) (int, bool) {
	i, ok := c.tables[name]
	if ok {
		return i, true
	}
	tab, ok := c.vm.tables[name]
	if !ok {
		return 0, false
	}
	if len(c.program.tables) >= maxItems {
		c.fail(token.NoPos, "too many tables")
	}
	c.tables[name] = len(c.program.tables)
	c.program.tables = append(c.program.tables, tab)
	c.program.names = append(c.program.names, name)
	return c.tables[name], true
}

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
	if i, found := c.table(id.Name); found {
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
			if i, found := c.table(id.Name); found && !shadowed && c.program.tables[i].t == Float {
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

// builtin compiles conversions, coord, tanh, len and dense. ok is false for other names.
func (c *compiler) builtin(n *ast.CallExpr, name string, depth int) (expression, bool) {
	switch name {
	case "int", "int32", "float", "float32", "tanh":
	case "dense":
		c.denseCall(n)
		return expression{t: Void}, true
	case "coord":
		if len(n.Args) != 2 {
			c.fail(n.Pos(), "coord takes x and y")
		}
		start := c.pc()
		x := c.expr(n.Args[0], depth)
		c.need(n.Args[0].Pos(), x.t, Int)
		y := c.expr(n.Args[1], depth)
		c.need(n.Args[1].Pos(), y.t, Int)
		if x.constant.t != Void && y.constant.t != Void {
			c.entry.code = c.entry.code[:start]
			return c.literal(CoordValue(x.constant.n, y.constant.n)), true
		}
		c.emit(OpCoord, 0)
		return expression{t: Coord}, true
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
		if tab, found := c.vm.tables[id.Name]; found {
			return c.literal(IntValue(int32(len(tab.data)))), true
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
	switch name {
	case "int", "int32":
		if a.t == Float {
			op = OpFloatToInt
		} else {
			c.need(n.Args[0].Pos(), a.t, Int)
			return a, true
		}
	case "float", "float32":
		if a.t == Int {
			op = OpIntToFloat
		} else {
			c.need(n.Args[0].Pos(), a.t, Float)
			return a, true
		}
	default:
		c.need(n.Args[0].Pos(), a.t, Float)
		op = OpTanh
	}
	return c.apply(op, start, a), true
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
	_, dup := c.tables[id.Name]
	if _, host := c.vm.tables[id.Name]; host || dup || len(c.program.tables) >= maxItems {
		c.fail(id.Pos(), "duplicate table %q or too many tables", id.Name)
	}
	t, n := c.arrayShape(at, len(elts), maxTableLen)
	tab := makeTable(t, n)
	for i, e := range elts {
		tab.set(i, c.tableElement(e, t))
	}
	c.tables[id.Name] = len(c.program.tables)
	c.program.tables = append(c.program.tables, tab)
	c.program.names = append(c.program.names, id.Name)
}

// tableElement returns the value of one element of a constant table of type t.
// A literal in a float table may be written as an int. Everything else has the
// type that it has in any other expression.
func (c *compiler) tableElement(node ast.Expr, t Type) Value {
	whole := node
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
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "coord" && t == Coord && !negative && len(n.Args) == 2 {
				return CoordValue(c.tableElement(n.Args[0], Int).n, c.tableElement(n.Args[1], Int).n)
			}
		}
		return c.constantElement(whole, t)
	}
}

// constantElement evaluates an element that is not written as a literal, such
// as a host constant or a constant expression.
func (c *compiler) constantElement(node ast.Expr, t Type) Value {
	start := c.pc()
	ex := c.expr(node, 0)
	if ex.constant.t == Void {
		c.notConstant(node, c.entry.code[start:])
	}
	c.entry.code = c.entry.code[:start]
	if ex.t != t {
		c.fail(node.Pos(), "table elements must be %s, got %s", t, ex.t)
	}
	return ex.constant
}

// notConstant reports why the table element node, which compiled to code, has
// no value yet.
func (c *compiler) notConstant(node ast.Expr, code []instruction) {
	const rule = "table elements must be known when compiling"
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok {
				if id.Name == "len" {
					return false // the length of a local array is constant
				}
				if _, host := c.vm.functions[id.Name]; host || id.Name == "gas_left" {
					c.fail(n.Pos(), "%s: %s() is only known when the script runs", rule, id.Name)
				}
			}
		case *ast.IndexExpr:
			c.fail(n.Pos(), "%s: arrays and tables are only read when the script runs", rule)
		case *ast.Ident:
			if _, local := c.lookup(n.Name); local {
				c.fail(n.Pos(), "%s: %q is a local variable", rule, n.Name)
			}
		}
		return true
	})
	// Only constants are left, so an operator failed to fold. The first one
	// that does has its operands right before it.
	for i := 2; i < len(code); i++ {
		a, b := code[i-2], code[i-1]
		if _, err := evaluate(code[i].op, IntValue(int32(a.arg)), IntValue(int32(b.arg))); errors.Is(err, ErrDivisionByZero) || errors.Is(err, ErrNegativeShift) {
			c.fail(node.Pos(), "%s: %v", rule, err)
		}
	}
	c.fail(node.Pos(), "%s", rule)
}
