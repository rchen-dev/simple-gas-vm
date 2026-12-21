package gasvm

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// encode returns the bytecode of src.
func encode(t *testing.T, vm *VM, src string) []byte {
	t.Helper()
	data, err := compileScript(t, vm, src).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// a[i]++ and a[i]-- are a[i] += 1 and a[i] -= 1, down to the bytecode, so they
// evaluate i once, check the same bounds and cost the same gas.
func TestIncDecElement(t *testing.T) {
	var calls int32
	vm := newVM(t, Config{Functions: map[string]HostFunc{
		"next": {Result: Int, Gas: 7, Run: func(CallContext, []Value) (Value, error) {
			calls++
			return IntValue(1), nil
		}},
	}})
	for _, c := range []struct {
		short, long string
		want        int32
	}{
		{"a[1]++", "a[1] += 1", 1},
		{"a[1]--", "a[1] -= 1", -1},
		{"i := 0\na[i+1]++\na[i+1]++", "i := 0\na[i+1] += 1\na[i+1] += 1", 2},
		{"a[next()]++", "a[next()] += 1", 1},
		{"a[next()]--", "a[next()] -= 1", -1},
		{"for ; a[1] < 3; a[1]++ {\n}", "for ; a[1] < 3; a[1] += 1 {\n}", 3},
		{"a[1] = 2147483647\na[1]++", "a[1] = 2147483647\na[1] += 1", -2147483648},
		{"a[0]++\na[a[0]]--", "a[0] += 1\na[a[0]] -= 1", -1},
	} {
		short := "a := [3]int{}\n" + c.short + "\nreturn a[1]"
		long := "a := [3]int{}\n" + c.long + "\nreturn a[1]"
		if !bytes.Equal(encode(t, vm, short), encode(t, vm, long)) {
			t.Errorf("%q: bytecode differs from %q", c.short, c.long)
		}
		calls = 0
		if r := runEntry(t, vm, short, ""); r.Value != IntValue(c.want) {
			t.Errorf("%q = %v, want %d", c.short, r.Value, c.want)
		}
		if strings.Contains(c.short, "next()") && calls != 1 {
			t.Errorf("%q: the index was evaluated %d times", c.short, calls)
		}
	}
	for _, i := range []string{"-1", "3"} {
		for _, op := range []string{"++", "--"} {
			p := compileScript(t, vm, "a := [3]int{}\ni := "+i+"\na[i]"+op)
			if _, err := vm.Run(context.Background(), p, "", 1000); !errors.Is(err, ErrIndexOutOfRange) {
				t.Errorf("a[%s]%s: got %v", i, op, err)
			}
		}
	}
}

func TestIncDecElementErrors(t *testing.T) {
	vm := newVM(t, Config{Tables: map[string][]Value{"odds": {IntValue(1)}}})
	for src, want := range map[string]string{
		"w := [2]int{1, 2}\nw[0]++":               "tables are read-only",
		"w := [2]int{1, 2}\nentry f() { w[0]-- }": "tables are read-only",
		"odds[0]++":                "tables are read-only",
		"x := 1\nx[0]++":           "not a local array",
		"zz[0]++":                  "not a local array",
		"a := [1]float{}\na[0]++":  "expected int, got float",
		"a := [1]bool{}\na[0]--":   "expected int, got bool",
		"a := [1]coord{}\na[0]++":  "expected int, got coord",
		"a := [1]int{}\na[true]++": "expected int, got bool",
		"a := [1]int{}\na++":       "declared local variable",
	} {
		if _, err := vm.Compile(src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", src, err, want)
		}
	}
}

// packConfig is what a game host gives a script: named constants, a table and
// a live value.
func packConfig() Config {
	tick := IntValue(9)
	return Config{
		Constants: map[string]Value{
			"unit_trooper": IntValue(3), "unit_tank": IntValue(5),
			"speed": FloatValue(1.5), "on": BoolValue(true), "base": CoordValue(-21, 22),
		},
		Tables: map[string][]Value{"starts": {CoordValue(1, 2)}},
		Functions: map[string]HostFunc{
			"tick": {Result: Int, Live: &tick},
			"roll": {Params: []Type{Int}, Result: Int, Run: func(_ CallContext, a []Value) (Value, error) { return a[0], nil }},
		},
	}
}

// A table of named constants and constant expressions is the table of their
// values.
func TestTableConstants(t *testing.T) {
	vm := newVM(t, packConfig())
	for _, c := range []struct{ named, literal string }{
		{"[...]int{unit_trooper, unit_tank, unit_trooper}", "[...]int{3, 5, 3}"},
		{"[4]int{unit_tank * 10 + 1, -unit_tank, ^0, (unit_trooper)}", "[4]int{51, -5, -1, 3}"},
		{"[...]int{int(speed * 4.0), base.x, coord(unit_tank, 0).x, len(starts)}", "[...]int{6, -21, 5, 1}"},
		{"[...]float{speed, -speed * 2.0, float(unit_tank), tanh(0.0), 2}", "[...]float{1.5, -3.0, 5.0, 0.0, 2.0}"},
		{"[...]bool{on, !on, unit_tank > unit_trooper, on && false}", "[...]bool{true, false, true, false}"},
		{"[...]coord{base, -base, base + coord(1, 1) * unit_tank}", "[...]coord{coord(-21, 22), coord(21, -22), coord(-16, 27)}"},
		{"[...]coord{coord(unit_trooper, -unit_tank), coord(base.y, 1 + 1)}", "[...]coord{coord(3, -5), coord(22, 2)}"},
	} {
		const use = "\nreturn t[len(t)-1]"
		if !bytes.Equal(encode(t, vm, "t := "+c.named+use), encode(t, vm, "t := "+c.literal+use)) {
			t.Errorf("%s: bytecode differs from %s", c.named, c.literal)
		}
	}
	// The values are part of the program, and var declarations work the same.
	data := encode(t, vm, "var t = [...]int{unit_trooper, unit_tank}\nentry f(i int) int { return t[i] }")
	p, err := Load(data)
	if err != nil {
		t.Fatal(err)
	}
	r, err := newVM(t, Config{}).Run(context.Background(), p, "f", 100, IntValue(1))
	if err != nil || r.Value != IntValue(5) {
		t.Errorf("got %v, %v", r.Value, err)
	}
	// len of a local array is constant too.
	if r := runEntry(t, vm, "a := [7]int{}\nt := [...]int{len(a)}\nreturn t[0]", ""); r.Value != IntValue(7) {
		t.Errorf("got %v", r.Value)
	}
}

func TestTableConstantErrors(t *testing.T) {
	vm := newVM(t, packConfig())
	const known = "table elements must be known when compiling"
	for elements, want := range map[string]string{
		"[...]int{tick()}":             known + ": tick() is only known",
		"[...]int{1 + roll(2)}":        known + ": roll() is only known",
		"[...]int{gas_left()}":         known + ": gas_left() is only known",
		"[...]coord{coord(1, tick())}": known + ": tick() is only known",
		"[...]int{starts[0].x}":        known + ": arrays and tables are only read",
		"[...]int{1 / 0}":              known + ": division by zero",
		"[...]int{2 + 7 % (1 - 1)}":    known + ": division by zero",
		"[...]int{1 << -1}":            known + ": negative shift count",
		"[...]int{unit_missing}":       `unknown variable or constant "unit_missing"`,
		"[...]int{tick}":               `unknown variable or constant "tick"`,
		"[...]int{speed}":              "table elements must be int, got float",
		"[...]float{unit_tank}":        "table elements must be float, got int",
		"[...]float{1 + 2}":            "table elements must be float, got int",
		"[...]int{1.5}":                "table elements must be int, got float",
		"[...]coord{unit_tank}":        "table elements must be coord, got int",
		"[...]coord{coord(speed, 1)}":  "table elements must be int, got float",
		"[...]coord{coord(1)}":         "coord takes x and y",
		"[...]int{starts}":             "must be indexed",
	} {
		if _, err := vm.Compile("t := " + elements); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", elements, err, want)
		}
	}
	for src, want := range map[string]string{
		"x := 1\nt := [...]int{x}":                      known + `: "x" is a local variable`,
		"a := [2]int{}\nt := [...]int{a[0]}":            known + ": arrays and tables are only read",
		"w := [1]int{1}\nt := [...]int{w[0]}":           known + ": arrays and tables are only read",
		"unit_tank := 1\nt := [...]int{unit_tank + 1}":  known + `: "unit_tank" is a local variable`,
		"a := [2]int{}\nt := [...]int{len(a) + tick()}": known + ": tick() is only known",
	} {
		if _, err := vm.Compile(src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", src, err, want)
		}
	}
}
