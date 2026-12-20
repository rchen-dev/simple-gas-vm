package gasvm

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCoords(t *testing.T) {
	var moved Value
	vm := newVM(t, Config{
		Constants: map[string]Value{"base": CoordValue(-2100, 2200)},
		Functions: map[string]HostFunc{
			"pos": {Params: []Type{Int}, Result: Coord, Run: func(_ CallContext, a []Value) (Value, error) {
				return CoordValue(a[0].n, -a[0].n), nil
			}},
			"move": {Params: []Type{Coord}, Run: func(_ CallContext, a []Value) (Value, error) {
				moved = a[0]
				return Value{}, nil
			}},
		},
	})
	const maxInt = 1<<31 - 1
	for _, c := range []struct {
		body string
		x, y int32
	}{
		{"return coord(3, -4)", 3, -4},
		{"return p", 10, 20},
		{"return p + coord(1, 2)", 11, 22},
		{"return p - coord(1, 2)", 9, 18},
		{"return p * 3", 30, 60},
		{"return p / 3", 3, 6},
		{"return -p", -10, -20},
		{"return +p", 10, 20},
		{"return coord(p.y, p.x)", 20, 10},
		{"return base + p", -2090, 2220},
		{"return coord(base.y, pos(7).y)", 2200, -7},
		{"p.x = 5\nreturn p", 5, 20},
		{"p.y -= p.x\nreturn p", 10, 10},
		{"p.x++\np.y--\nreturn p", 11, 19},
		{"p += coord(1, 1)\np *= 2\np /= 11\np -= coord(0, 1)\nreturn p", 2, 2},
		{"a := [3]coord{}\na[1] = p\na[1] += p\na[2] += a[1]\nreturn a[2] + a[0]", 20, 40},
		{"a := [2]coord{}\na[1] = p\na[1] *= 4\nreturn a[1]", 40, 80},
		{"return path[1] + path[2]", -3, 4},
		{"return coord(2147483647, 0) + coord(1, 0)", -maxInt - 1, 0},
		{"switch p { case coord(10, 21): return coord(1, 1)\ncase coord(10, 20): return coord(2, 2) }\nreturn coord(3, 3)", 2, 2},
		{"if p == coord(10, 21) || p != coord(10, 20) { return coord(0, 0) }\nreturn p", 10, 20},
	} {
		src := "path := [3]coord{coord(9, 9), coord(-3, +4)}\nentry f(p coord) coord {\n" + c.body + "\n}"
		v := runEntry(t, vm, src, "f", CoordValue(10, 20)).Value
		if x, y, ok := v.Coord(); !ok || x != c.x || y != c.y {
			t.Errorf("%s = %v, want (%d, %d)", c.body, v, c.x, c.y)
		}
	}
	if _, err := vm.Run(context.Background(), compileScript(t, vm, "move(pos(4) * 2)"), "", 100); err != nil || moved != CoordValue(8, -8) {
		t.Errorf("host got %v, %v", moved, err)
	}
}

func TestCoordConstantsFold(t *testing.T) {
	vm := newVM(t, Config{Constants: map[string]Value{"base": CoordValue(-21, 22)}})
	p := compileScript(t, vm, "return (base + coord(6, 4) * 2 - -coord(1, 1)).y")
	if code := p.entries[""].code; len(code) != 2 || code[0].op != OpPushInt || code[0].arg != 31 {
		t.Errorf("%+v", code)
	}
}

func TestCoordErrors(t *testing.T) {
	vm := newVM(t, Config{})
	for src, want := range map[string]string{
		"p := coord(1)":                          "coord takes x and y",
		"p := coord(1, 2.0)":                     "expected int, got float",
		"p := coord(1, 2)\np.z = 1":              `not "z"`,
		"p := coord(1, 2)\nq := p.z":             `not "z"`,
		"p := 1\np.x = 1":                        "expected coord, got int",
		"q := (1).x":                             "expected coord, got int",
		"p := coord(1, 2)\nq := p + 1":           "expected coord, got int",
		"p := coord(1, 2)\nq := 2 * p":           "expected int, got coord",
		"p := coord(1, 2)\nq := p * p":           "expected int, got coord",
		"p := coord(1, 2)\nq := p < p":           "unsupported binary operator <",
		"p := coord(1, 2)\np *= p":               "expected int, got coord",
		"p := coord(1, 2)\np %= 2":               "not defined on coord",
		"p := coord(1, 2)\np++":                  "expected int, got coord",
		"p := coord(1, 2)\np.x += 1.5":           "expected int, got float",
		"a := [2]coord{}\na[0].x = 1":            "declared local variable",
		"a := [1]coord{3}\nif a[0].x == 0 { }":   "table elements must be coord",
		"a := [1]coord{-coord(1, 2)}\nq := a[0]": "table elements must be coord",
		"coord := 3":                             "invalid or duplicate local",
	} {
		if _, err := vm.Compile(src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", src, err, want)
		}
	}
	p := compileScript(t, vm, "z := 0\np := coord(1, 2) / z")
	if _, err := vm.Run(context.Background(), p, "", 100); !errors.Is(err, ErrDivisionByZero) {
		t.Errorf("got %v", err)
	}
}

// Bytecode with coordinates survives a round trip, and damaged bytecode is
// either refused or safe to run.
func TestCoordBytecode(t *testing.T) {
	vm := newVM(t, Config{
		Tables:    map[string][]Value{"starts": {CoordValue(-5, 6), CoordValue(1<<31-1, -1<<31)}},
		Functions: map[string]HostFunc{"pos": {Params: []Type{Int}, Result: Coord, Run: func(CallContext, []Value) (Value, error) { return CoordValue(1, 2), nil }}},
	})
	data, err := compileScript(t, vm, `
own := [2]coord{coord(1, 2)}
p := pos(1) + starts[0] - own[0] * 3
p.x += p.y
q := [3]coord{}
q[1] = -p / 2
return coord(q[1].y, 4)`).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	p, err := Load(data)
	if err != nil {
		t.Fatal(err)
	}
	r, err := vm.Run(context.Background(), p, "", 1000)
	if err != nil || r.Value != CoordValue(-1, 4) {
		t.Errorf("got %v, %v", r.Value, err)
	}
	for i := range data {
		if _, err := Load(data[:i]); err == nil {
			t.Errorf("accepted the first %d bytes", i)
		}
		for b := range 256 {
			bad := append([]byte(nil), data...)
			bad[i] = byte(b)
			if p, err := Load(bad); err == nil {
				vm.Run(context.Background(), p, "", 1000)
			}
		}
	}
}

func TestHostTables(t *testing.T) {
	starts := []Value{CoordValue(1, 2), CoordValue(3, 4)}
	vm := newVM(t, Config{Tables: map[string][]Value{"starts": starts, "odds": {IntValue(1), IntValue(3)}, "unused": {FloatValue(1)}}})
	starts[0] = CoordValue(9, 9) // the VM keeps its own copy
	p := compileScript(t, vm, "sum := coord(0, 0)\nfor i := 0; i < len(starts); i++ { sum += starts[i] }\nreturn sum")
	if r, err := vm.Run(context.Background(), p, "", 1000); err != nil || r.Value != CoordValue(4, 6) {
		t.Errorf("got %v, %v", r.Value, err)
	}
	if len(p.tables) != 1 {
		t.Errorf("program holds %d tables, want only the one it uses", len(p.tables))
	}
	// The program carries the values, like those of constants.
	if r, err := newVM(t, Config{}).Run(context.Background(), p, "", 1000); err != nil || r.Value != CoordValue(4, 6) {
		t.Errorf("got %v, %v", r.Value, err)
	}
	if _, err := vm.Run(context.Background(), compileScript(t, vm, "i := 2\nreturn odds[i]"), "", 100); !errors.Is(err, ErrIndexOutOfRange) {
		t.Errorf("got %v", err)
	}
	for src, want := range map[string]string{
		"odds := [1]int{5}":  "duplicate table",
		"odds[0] = 4":        "not a local array",
		"x := odds":          "must be indexed",
		"x := odds[0] + 1.0": "expected int, got float",
	} {
		if _, err := vm.Compile(src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", src, err, want)
		}
	}
	run := func(CallContext, []Value) (Value, error) { return Value{}, nil }
	for name, c := range map[string]Config{
		"empty":    {Tables: map[string][]Value{"a": {}}},
		"mixed":    {Tables: map[string][]Value{"a": {IntValue(1), BoolValue(true)}}},
		"void":     {Tables: map[string][]Value{"a": {{}}}},
		"name":     {Tables: map[string][]Value{"len": {IntValue(1)}}},
		"constant": {Tables: map[string][]Value{"a": {IntValue(1)}}, Constants: map[string]Value{"a": IntValue(1)}},
		"function": {Tables: map[string][]Value{"a": {IntValue(1)}}, Functions: map[string]HostFunc{"a": {Run: run}}},
	} {
		if _, err := New(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLiveValues(t *testing.T) {
	left := IntValue(3)
	act := HostFunc{Result: Bool, Gas: 5, Run: func(CallContext, []Value) (Value, error) {
		left = IntValue(left.n - 1)
		return BoolValue(true), nil
	}}
	free := HostFunc{Result: Int, Live: &left}
	vm := newVM(t, Config{Functions: map[string]HostFunc{"left": free, "act": act}, Costs: map[Opcode]uint32{OpPop: 0, OpReturn: 0}})
	run := func(vm *VM, src string, budget uint32) (Result, error) {
		return vm.Run(context.Background(), compileScript(t, vm, src), "", budget)
	}
	// A read sees what a callback changed, and costs nothing at all.
	if r, err := run(vm, "act()\nleft()\nleft()\nreturn left()", 100); err != nil || r.Value != IntValue(2) || r.GasUsed != 6 {
		t.Errorf("got %+v, %v", r, err)
	}
	left = IntValue(40)
	if r, err := run(vm, "return left()", 0); err != nil || r.Value != IntValue(40) || r.GasUsed != 0 {
		t.Errorf("got %+v, %v", r, err)
	}
	if _, err := vm.Compile("left(1)"); err == nil {
		t.Error("accepted an argument")
	}
	left = BoolValue(true)
	if _, err := run(vm, "return left()", 10); err == nil || !strings.Contains(err.Error(), "left holds bool") {
		t.Errorf("got %v", err)
	}
	left = IntValue(1)

	priced := newVM(t, Config{Functions: map[string]HostFunc{"left": {Result: Int, Gas: 4, Live: &left}}})
	if r, err := run(priced, "return left()", 100); err != nil || r.GasUsed != 5 {
		t.Errorf("got %+v, %v", r, err)
	}
	if _, err := run(priced, "return left()", 3); !errors.Is(err, ErrOutOfGas) {
		t.Errorf("got %v", err)
	}
	for name, f := range map[string]HostFunc{
		"both":       {Result: Int, Live: &left, Run: act.Run},
		"neither":    {Result: Int},
		"parameters": {Result: Int, Live: &left, Params: []Type{Int}},
		"type":       {Result: Bool, Live: &left},
		"void":       {Live: &Value{}},
		"quote":      {Result: Int, Live: &left, Quote: func(CallContext, []Value) (uint32, error) { return 0, nil }},
	} {
		if _, err := New(Config{Functions: map[string]HostFunc{"f": f}}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
