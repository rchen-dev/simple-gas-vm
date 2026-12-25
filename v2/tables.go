package gasvm

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// Package variables such as
//
//	var weights = [...]float32{0.5, -1, 2}
//
// are data, not code. Compiling them as code would take an instruction or two,
// and hundreds of bytes, for each element.

// maxTableSlots limits the tables of a script together.
const maxTableSlots = 1 << 22

type pendingTable struct {
	variable *types.Var
	slice    bool
	size     layout
	length   int
	n        []uint64
	p        []*object
}

// constTables takes the variables whose elements are all constant out of the
// list of variables that need code.
func (c *compiler) constTables(info *types.Info) (tables []pendingTable) {
	var rest []*types.Initializer
	for _, i := range info.InitOrder {
		if t, ok := c.constTable(info, i); ok {
			tables = append(tables, t)
		} else {
			rest = append(rest, i)
		}
	}
	info.InitOrder = rest
	return tables
}

func (c *compiler) constTable(info *types.Info, i *types.Initializer) (t pendingTable, ok bool) {
	lit, isLit := ast.Unparen(i.Rhs).(*ast.CompositeLit)
	if !isLit || len(i.Lhs) != 1 || i.Lhs[0].Name() == "_" {
		return t, false
	}
	t.variable = i.Lhs[0]
	switch u := info.TypeOf(lit).Underlying().(type) {
	case *types.Array:
		t.length = int(u.Len())
		t.size = c.layout(u, lit.Pos())
	case *types.Slice:
		length, ok := literalLength(info, lit)
		if !ok {
			return t, false
		}
		t.slice, t.length = true, length
		t.size = c.layout(types.NewArray(u.Elem(), int64(length)), lit.Pos())
	default:
		return t, false
	}
	if !isConstant(info, lit) {
		return t, false
	}
	// A short text can ask for a large table: [1 << 27]int{}.
	if c.tableSlots += t.size.slots(); c.tableSlots > maxTableSlots {
		c.fail(lit.Pos(), "constant tables are too large")
	}
	t.n, t.p = make([]uint64, t.size.n), make([]*object, t.size.p)
	return t, c.fill(info, lit, t.n, t.p)
}

// literalLength is the length of a slice literal.
func literalLength(info *types.Info, lit *ast.CompositeLit) (int, bool) {
	next, length := int64(0), int64(0)
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			k, exact := constant.Int64Val(constant.ToInt(info.Types[kv.Key].Value))
			if !exact || k > maxSlots {
				return 0, false
			}
			next = k
		}
		next++
		length = max(length, next)
	}
	return int(length), true
}

// isConstant reports whether a literal consists of constants.
func isConstant(info *types.Info, e ast.Expr) bool {
	e = ast.Unparen(e)
	if info.Types[e].Value != nil {
		return true
	}
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		return false
	}
	switch info.TypeOf(lit).Underlying().(type) {
	case *types.Array, *types.Slice, *types.Struct:
	default:
		return false
	}
	for _, x := range lit.Elts {
		if kv, ok := x.(*ast.KeyValueExpr); ok {
			x = kv.Value
		}
		if inner, ok := ast.Unparen(x).(*ast.CompositeLit); ok {
			if _, isSlice := info.TypeOf(inner).Underlying().(*types.Slice); isSlice {
				return false // a slice in a table needs an object of its own
			}
		}
		if !isConstant(info, x) {
			return false
		}
	}
	return true
}

// fill writes the elements of a constant literal to n and p.
func (c *compiler) fill(info *types.Info, lit *ast.CompositeLit, n []uint64, p []*object) bool {
	put := func(e ast.Expr, t types.Type, at layout) bool {
		e = ast.Unparen(e)
		v := info.Types[e].Value
		if v == nil {
			return c.fill(info, e.(*ast.CompositeLit), n[at.n:], p[at.p:])
		}
		b, ok := t.Underlying().(*types.Basic)
		if !ok {
			return false
		}
		if kindOf(b) == kString {
			if text := constant.StringVal(v); text != "" {
				n[at.n+1], p[at.p] = uint64(len(text)), &object{s: text, fixed: true}
			}
			return true
		}
		n[at.n] = constBits(v, b)
		return true
	}
	switch u := info.TypeOf(lit).Underlying().(type) {
	case *types.Struct:
		for i, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				e = kv.Value
				for j := range u.NumFields() {
					if u.Field(j).Name() == kv.Key.(*ast.Ident).Name {
						i = j
					}
				}
			}
			if !put(e, u.Field(i).Type(), c.layouts.field(u, i)) {
				return false
			}
		}
		return true
	case *types.Array:
		return c.fillElements(info, lit, u.Elem(), put)
	case *types.Slice:
		return c.fillElements(info, lit, u.Elem(), put)
	}
	return false
}

func (c *compiler) fillElements(info *types.Info, lit *ast.CompositeLit, elem types.Type, put func(ast.Expr, types.Type, layout) bool) bool {
	l := c.layouts.of(elem)
	next := 0
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			k, _ := constant.Int64Val(constant.ToInt(info.Types[kv.Key].Value))
			next, e = int(k), kv.Value
		}
		if !put(e, elem, l.times(next)) {
			return false
		}
		next++
	}
	return true
}

// placeTables gives the tables their places in the globals.
func (c *compiler) placeTables(build *ssa.Program, tables []pendingTable) {
	for _, t := range tables {
		pkg := build.Package(t.variable.Pkg())
		at := c.global(pkg.Members[t.variable.Name()].(*ssa.Global))
		name := t.variable.Name()
		if pkg != c.main {
			name = pkg.Pkg.Name() + "." + name
		}
		out := constTable{name: name, at: at, n: t.n, p: t.p, length: t.length}
		if t.slice {
			out.header = &layout{at.n, at.p}
			out.at = c.prog.globals
			c.prog.globals = c.prog.globals.plus(t.size)
			if c.prog.globals.slots() > maxSlots {
				c.fail(token.NoPos, "package variables are too large")
			}
		}
		c.prog.tables = append(c.prog.tables, out)
	}
}
