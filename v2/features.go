package gasvm

// feature is one part of Go and whether scripts have it. This table is the only
// place that says so: the checks and their messages, the language page and the
// tests all come from it.
type feature struct {
	name    string
	missing bool
	// instead tells what to use for a missing feature.
	instead string
	// covers lists the keywords, predeclared names, syntax nodes and SSA
	// instructions that belong to the feature. A test checks that every one of
	// them is in the table.
	covers string
	// example is the body of a function that returns want, or that does not
	// compile. decls go before the function.
	decls, example string
	want           any
}

var features = []feature{
	// Missing.
	{name: "goroutines and select", missing: true, instead: "plain code, because a script is one thread",
		covers: "go select GoStmt SelectStmt CommClause Go Select", example: "go func() {}()"},
	{name: "channels", missing: true, instead: "slices",
		covers: "chan close ChanType SendStmt MakeChan Send", example: "var c chan int; _ = c"},
	{name: "defer", missing: true, instead: "plain code",
		covers: "defer DeferStmt Defer RunDefers", example: "defer func() {}()"},
	{name: "recover", missing: true, instead: "checks before the error, because an error ends the run",
		covers: "recover", example: "recover()"},
	{name: "interfaces", missing: true, instead: "named types and switch",
		covers: "interface any error comparable InterfaceType TypeSwitchStmt TypeAssertExpr ChangeInterface TypeAssert", example: "var x any; _ = x"},
	{name: "declaring generic functions and types", missing: true, instead: "specific types; calling generic functions is fine",
		covers: "MultiConvert", decls: "func id[T int | bool](x T) T { return x }", example: "id(1)"},
	{name: "range over functions", missing: true, instead: "range over a slice",
		covers: "", example: "for range func(yield func() bool) {} {}"},
	{name: "complex numbers", missing: true, instead: "two floats",
		covers: "complex64 complex128 complex real imag", example: "x := 1i; _ = x"},
	{name: "uintptr", missing: true, instead: "uint64",
		covers: "uintptr", example: "var x uintptr; _ = x"},
	{name: "print and println", missing: true, instead: "gas.Log, if the game shows it",
		covers: "print println", example: "println(1)"},

	// Available.
	{name: "integers", covers: "int int8 int16 int32 int64 uint uint8 uint16 uint32 uint64 byte rune BinaryExpr UnaryExpr ParenExpr BasicLit BinOp UnOp",
		example: "var a int8 = 127; a++; var b uint16; b--; return int(a) + int(b)", want: 65407},
	{name: "floats", covers: "float32 float64 Convert", example: "x, y := float32(0.1), 7.9; return int(float64(x)*1e9) + int(y)", want: 100000008},
	{name: "booleans", covers: "bool true false", example: "a, b := true, false; if a && !b || b { return 1 }; return 0", want: 1},
	{name: "strings", covers: "string len IndexExpr SliceExpr Index Slice",
		example: `s := "héllo" + "!"; return len(s)*1000 + int(s[1]) + len(s[2:4])`, want: 7197},
	{name: "string conversions", covers: "", example: `b := []byte("abc"); b[0] = 'x'; return len(string(b) + string([]rune("é")) + string('z'))`, want: 6},
	{name: "arrays", covers: "ArrayType CompositeLit KeyValueExpr Ellipsis IndexAddr", example: "a := [...]int{2: 5, 6}; b := a; b[0] = 1; if a == b { return 0 }; return len(a)*10 + a[3]", want: 46},
	{name: "slices", covers: "append copy cap make MakeSlice SliceToArrayPointer Lookup",
		example: "s := make([]int, 2, 9); s = append(s, 7); p := (*[3]int)(s); p[0] = 4; return copy(s[1:], s) + s[1] + cap(s)", want: 15},
	{name: "maps", covers: "map delete MapType MakeMap MapUpdate", example: `m := map[string]int{"a": 1}; m["b"] += 5; delete(m, "a"); _, ok := m["a"]; if ok { return 0 }; return m["b"] + len(m)`, want: 6},
	{name: "clear", covers: "clear", example: "s := []int{1, 2}; m := map[int]int{1: 2}; clear(s); clear(m); return s[0] + len(m)", want: 0},
	{name: "structs", covers: "struct StructType Field FieldList SelectorExpr FieldAddr", decls: "type p struct{ x, y int }", example: "a := p{y: 3}; a.x = 4; return p{1, 2}.y + a.x + a.y", want: 9},
	{name: "embedding", covers: "", decls: "type a struct{ x int }\nfunc (v a) get() int { return v.x }\ntype b struct{ a }", example: "return b{a{3}}.get()", want: 3},
	{name: "named types and methods", covers: "type TypeSpec ChangeType", decls: "type n int\nfunc (v *n) add(k int) { *v += n(k) }", example: "var v n; v.add(3); return int(v)", want: 3},
	{name: "pointers", covers: "new nil StarExpr Alloc Store", example: "p := new(int); q := p; *q = 8; if q == nil { return 0 }; return *p", want: 8},
	{name: "constants", covers: "const iota ValueSpec GenDecl DeclStmt", decls: "const (a = iota + 1; b)", example: "return b", want: 2},
	{name: "package variables", covers: "var", decls: "var x = f()\nvar y = 2\nfunc f() int { return y * 2 }\nfunc init() { x++ }", example: "return x", want: 5},
	{name: "if", covers: "if else IfStmt If", example: "if x := 3; x > 5 { return 1 } else if x > 2 { return 2 }; return 3", want: 2},
	{name: "for", covers: "for ForStmt IncDecStmt AssignStmt BlockStmt Jump Phi", example: "n := 0; for i := 0; i < 5; i++ { n += i }; for n < 100 { n *= 2 }; for { return n }", want: 160},
	{name: "range", covers: "range RangeStmt Range Next Extract", example: `n := 0; for i := range 3 { n += i }; for i, c := range "ab" { n += i * int(c) }; for k, v := range map[int]int{2: 3} { n += k * v }; for _, v := range []int{4} { n += v }; return n`, want: 111},
	{name: "break, continue, labels and goto", covers: "break continue goto BranchStmt LabeledStmt EmptyStmt", example: "n := 0\nouter: for { for { n++; if n > 5 { break outer }; continue outer } }\nagain: n++; if n < 9 { goto again }; return n", want: 9},
	{name: "switch", covers: "switch case default fallthrough SwitchStmt CaseClause", example: `n := 0; switch x := 4; x { case 1, 4: n++; fallthrough; case 2: n += 10; default: n = 50 }; switch { case n > 5: n++ }; switch "b" { case "a": n = 0 }; return n`, want: 12},
	{name: "functions", covers: "func return FuncDecl FuncType ReturnStmt CallExpr ExprStmt Call Return",
		decls: "func f(xs ...int) (n int, ok bool) { for _, x := range xs { n += x }; return n, n > 2 }", example: "n, ok := f(1, 2); if !ok { return 0 }; return n", want: 3},
	{name: "function literals", covers: "FuncLit MakeClosure", example: "n := 1; f := func(k int) { n += k }; f(2); f(3); return n", want: 6},
	{name: "method values", covers: "", decls: "type n int\nfunc (v n) add(k int) int { return int(v) + k }", example: "f, g := n(3).add, n.add; return f(4) + g(1, 1)", want: 9},
	{name: "calling generic functions", covers: "IndexListExpr", example: "return slices.Max([]int{1, 9, 3})", want: 9},
	{name: "min and max", covers: "min max", example: `s := max("a", "b"); return min(4, 2, 3) + int(s[0])`, want: 100},
	{name: "panic", covers: "panic Panic MakeInterface", example: `if len("a") == 2 { panic("no") }; return 1`, want: 1},
	{name: "imports", covers: "import package ImportSpec Ident File", example: `return strings.Index("abc", "c")`, want: 2},
	{name: "debug information", covers: "Comment CommentGroup DebugRef Package BadDecl BadExpr BadStmt", example: "return 1 // not visible to scripts", want: 1},
}

// missing is the message for a feature that scripts do not have.
func missing(name string) string {
	for _, f := range features {
		if f.name == name && f.missing {
			return "scripts do not support " + f.name + "; use " + f.instead
		}
	}
	panic("gasvm: no feature " + name)
}
