package gasvm

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
)

func runEntry(t *testing.T, vm *VM, src, entry string, args ...Value) Result {
	t.Helper()
	res, err := vm.Run(context.Background(), compileScript(t, vm, src), entry, 1<<30, args...)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestFloatArithmeticAndConversions(t *testing.T) {
	vm := newVM(t, Config{})
	src := `
entry f(a float, b float) float {
	return (a*b + 1.5) / 2.0 - -0.25
}
entry cmp(a float, b float) bool { return a < b && b >= 2.0 && a != b }
entry toint(a float) int { return int(a) + int(3) }
entry tofloat(n int) float { return float(n) * 0.5 }
entry th(a float) float { return tanh(a) }
entry folded() float { return tanh(0.5) + float(2) * 1e-1 }
entry neg(a float) float { return -a }
`
	got, _ := runEntry(t, vm, src, "f", FloatValue(3), FloatValue(2)).Value.Float32()
	if want := float32((3*2+1.5)/2.0 + 0.25); got != want {
		t.Fatalf("f = %v want %v", got, want)
	}
	if ok, _ := runEntry(t, vm, src, "cmp", FloatValue(1), FloatValue(2)).Value.Bool(); !ok {
		t.Fatal("cmp")
	}
	for _, c := range []struct {
		in   float32
		want int32
	}{{2.9, 5}, {-2.9, 1}, {float32(math.NaN()), 3}} {
		if n, _ := runEntry(t, vm, src, "toint", FloatValue(c.in)).Value.Int32(); n != c.want {
			t.Fatalf("toint(%v) = %d want %d", c.in, n, c.want)
		}
	}
	if n := floatToInt(1e30); n != math.MaxInt32 {
		t.Fatal(n)
	}
	if n := floatToInt(-1e30); n != math.MinInt32 {
		t.Fatal(n)
	}
	if f, _ := runEntry(t, vm, src, "tofloat", IntValue(5)).Value.Float32(); f != 2.5 {
		t.Fatal(f)
	}
	for _, x := range []float32{-3, -0.5, 0, 0.7, 4} {
		got, _ := runEntry(t, vm, src, "th", FloatValue(x)).Value.Float32()
		if want := float32(math.Tanh(float64(x))); got != want {
			t.Fatalf("tanh(%v) = %v want %v", x, got, want)
		}
	}
	p := compileScript(t, vm, src)
	if n := len(p.entries["folded"].code); n != 2 { // one literal, one return
		t.Fatalf("constant expression not folded: %d instructions", n)
	}
	if f, _ := runEntry(t, vm, src, "neg", FloatValue(2)).Value.Float32(); f != -2 {
		t.Fatal(f)
	}
}

func TestFloatDivisionByZeroIsNotAnError(t *testing.T) {
	vm := newVM(t, Config{})
	f, _ := runEntry(t, vm, `entry d(a float) float { return a / 0.0 }`, "d", FloatValue(1)).Value.Float32()
	if !math.IsInf(float64(f), 1) {
		t.Fatal(f)
	}
}

func TestTablesAndLocalArrays(t *testing.T) {
	vm := newVM(t, Config{})
	src := `
w := [...]float{1, 2.5, -3, 0.25}
flags := [3]bool{true, false, true}
ids := [2]int{7, -9}
entry dot(a float, b float, c float, d float) float {
	x := [4]float{}
	x[0] = a
	x[1] = b
	x[2] = c
	x[3] = d
	s := 0.0
	for i := 0; i < len(w); i++ {
		s += w[i] * x[i]
	}
	return s
}
entry accum() float {
	h := [3]float{}
	for i := 0; i < 3; i++ {
		h[i] += 1.5
		h[i] *= 2.0
	}
	return h[0] + h[1] + h[2]
}
entry pick(i int) int {
	if flags[i] { return ids[0] }
	return ids[1] + len(ids) + len(flags)
}
entry oob(i int) float { return w[i] }
entry oobStore(i int) bool {
	var a [2]bool
	a[i] = true
	return a[0]
}
`
	f, _ := runEntry(t, vm, src, "dot", FloatValue(1), FloatValue(2), FloatValue(3), FloatValue(4)).Value.Float32()
	if want := float32(1*1 + 2.5*2 - 3*3 + 0.25*4); f != want {
		t.Fatalf("dot %v want %v", f, want)
	}
	if f, _ := runEntry(t, vm, src, "accum").Value.Float32(); f != 9 {
		t.Fatalf("accum %v", f)
	}
	if n, _ := runEntry(t, vm, src, "pick", IntValue(0)).Value.Int32(); n != 7 {
		t.Fatal(n)
	}
	if n, _ := runEntry(t, vm, src, "pick", IntValue(1)).Value.Int32(); n != -9+2+3 {
		t.Fatal(n)
	}
	p := compileScript(t, vm, src)
	for _, name := range []string{"oob", "oobStore"} {
		for _, i := range []int32{-1, 4} {
			if _, err := vm.Run(context.Background(), p, name, 1000, IntValue(i)); !errors.Is(err, ErrIndexOutOfRange) {
				t.Fatalf("%s(%d): %v", name, i, err)
			}
		}
	}
}

func TestFloatBytecodeRoundTripAndV1(t *testing.T) {
	vm := newVM(t, Config{})
	src := `
t := [3]float{0.1, -2e3, 3}
b := [2]bool{false, true}
n := [2]int{-5, 1000000}
entry f(i int) float {
	a := [2]float{}
	a[1] = t[i] * 2.0
	if b[1] { return a[1] }
	return float(n[0])
}
`
	p := compileScript(t, vm, src)
	data, err := p.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	q, err := Load(data)
	if err != nil {
		t.Fatal(err)
	}
	for i := int32(0); i < 3; i++ {
		a, err1 := vm.Run(context.Background(), p, "f", 1000, IntValue(i))
		b, err2 := vm.Run(context.Background(), q, "f", 1000, IntValue(i))
		if err1 != nil || err2 != nil || a != b {
			t.Fatalf("round trip differs: %v %v %v %v", a, b, err1, err2)
		}
	}
	for cut := 0; cut < len(data); cut += 7 { // truncation must never panic
		_, _ = Load(data[:cut])
	}
	// A scalar program saved in the version 1 layout (no table section) still loads.
	scalar, _ := compileScript(t, vm, `return`).MarshalBinary()
	if scalar[len(bytecodeHeader)] != 0 {
		t.Fatal("expected empty table section")
	}
	v1 := append([]byte(bytecodeHeaderV1), scalar[len(bytecodeHeader)+1:]...)
	if _, err := Load(v1); err != nil {
		t.Fatal(err)
	}
}

func TestFloatCompileErrors(t *testing.T) {
	vm := newVM(t, Config{})
	for name, src := range map[string]string{
		"mixed int and float": `entry f(a float) float { return a + 1 }`,
		"float modulo":        `entry f(a float) float { return a % 2.0 }`,
		"float switch":        `entry f(a float) int { switch a { case 1.0: return 1 }; return 0 }`,
		"bare array":          `entry f() float { a := [2]float{}; return a }`,
		"bare table":          `t := [1]float{1}; entry f() float { return t }`,
		"table write":         `t := [1]float{1}; entry f() { t[0] = 2.0 }`,
		"table in entry":      `entry f() { t := [1]float{1} }`,
		"bad element":         `t := [1]float{true}`,
		"too many elements":   `t := [1]float{1, 2}`,
		"float index":         `t := [2]float{1, 2}; entry f() float { return t[1.0] }`,
		"huge literal":        `entry f() float { return 1e99 }`,
		"array bad type":      `entry f() { a := [2]float{}; a[0] = 1 }`,
	} {
		if _, err := vm.Compile(src); err == nil {
			t.Errorf("%s: expected a compile error", name)
		}
	}
}

func TestHostFloatValuesAndConstants(t *testing.T) {
	vm := newVM(t, Config{
		Constants: map[string]Value{"k": FloatValue(1.5)},
		Functions: map[string]HostFunc{"half": {
			Params: []Type{Float}, Result: Float, Gas: 3,
			Run: func(_ CallContext, a []Value) (Value, error) {
				f, _ := a[0].Float32()
				return FloatValue(f / 2), nil
			},
		}},
	})
	res := runEntry(t, vm, `entry f() float { return half(k * 4.0) }`, "f")
	if f, _ := res.Value.Float32(); f != 3 {
		t.Fatal(f)
	}
	if !strings.Contains(Float.String(), "float") {
		t.Fatal("type name")
	}
}

// Corrupted bytecode must either fail to load or run without panicking.
func TestCorruptedFloatBytecodeNeverPanics(t *testing.T) {
	vm := newVM(t, Config{})
	p := compileScript(t, vm, `
t := [3]float{1, 2, 3}
entry f(i int) float {
	a := [2]float{}
	a[i] = tanh(t[i])
	return a[0] + float(i)
}`)
	data, _ := p.MarshalBinary()
	for i := range data {
		for _, x := range []byte{0, 1, 0x7f, 0xff} {
			mut := append([]byte(nil), data...)
			mut[i] = x
			q, err := Load(mut)
			if err != nil || q.entries["f"] == nil {
				continue
			}
			_, _ = vm.Run(context.Background(), q, "f", 1000, IntValue(1))
		}
	}
}
