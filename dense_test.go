package gasvm

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const denseSource = `
w := [...]float{1, 2, 3, 4, 5, 6}
b := [...]float{0.5, -1}
entry run(a float, c float, d float, pick int) float {
	x := [3]float{}
	x[0] = a
	x[1] = c
	x[2] = d
	y := [2]float{}
	dense(y, w, b, x)
	return y[pick]
}
`

func denseRun(t *testing.T, cfg Config, p *Program, budget uint32, pick int32) (Result, error) {
	t.Helper()
	vm, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return vm.Run(context.Background(), p, "run", budget, FloatValue(1), FloatValue(10), FloatValue(100), IntValue(pick))
}

func TestDense(t *testing.T) {
	vm, _ := New(Config{})
	p, err := vm.Compile(denseSource)
	if err != nil {
		t.Fatal(err)
	}
	data, err := p.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, prog := range []*Program{p, loaded} {
		for pick, want := range []float32{321.5, 653} {
			res, err := denseRun(t, Config{}, prog, 1000, int32(pick))
			if got, _ := res.Value.Float32(); err != nil || got != want {
				t.Fatalf("output %d: got %v, %v want %v", pick, got, err, want)
			}
		}
	}
}

func TestDenseGas(t *testing.T) {
	vm, _ := New(Config{})
	p, err := vm.Compile(denseSource)
	if err != nil {
		t.Fatal(err)
	}
	price := func(n uint32) Config { return Config{DenseWeightCost: &n} }
	free, _ := denseRun(t, price(0), p, 1000, 0)
	one, _ := denseRun(t, Config{}, p, 1000, 0)
	ten, _ := denseRun(t, price(10), p, 1000, 0)
	if one.GasUsed-free.GasUsed != 6 || ten.GasUsed-free.GasUsed != 60 {
		t.Fatalf("gas free=%d default=%d ten=%d for 6 weights", free.GasUsed, one.GasUsed, ten.GasUsed)
	}
	if _, err := denseRun(t, price(10), p, ten.GasUsed-1, 0); !errors.Is(err, ErrOutOfGas) {
		t.Fatalf("want out of gas, got %v", err)
	}
	if _, err := denseRun(t, price(^uint32(0)), p, MaxGas, 0); !errors.Is(err, ErrOutOfGas) {
		t.Fatalf("huge price must not wrap, got %v", err)
	}
}

func TestDenseCompileErrors(t *testing.T) {
	vm, _ := New(Config{})
	const head = "w := [...]float{1, 2, 3, 4}\nb := [...]float{0, 0}\nn := [...]int{1, 2}\nentry e() {\n x := [2]float{}\n y := [2]float{}\n z := [3]float{}\n k := [2]int{}\n"
	for call, want := range map[string]string{
		"dense(y, w, b)":    "dense takes",
		"dense(x, w, b, x)": "different array",
		"dense(y, w, b, z)": "has 4 elements",
		"dense(z, w, b, x)": "has 4 elements",
		"dense(k, w, b, x)": "local float array",
		"dense(y, w, n, x)": "float constant table",
		"dense(y, x, b, x)": "float constant table",
	} {
		_, err := vm.Compile(head + call + "\n}\n")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", call, err, want)
		}
	}
}

// Damaged bytecode must be rejected or run safely, never panic.
func TestDenseLoadIsSafe(t *testing.T) {
	vm, _ := New(Config{})
	p, err := vm.Compile(denseSource)
	if err != nil {
		t.Fatal(err)
	}
	data, err := p.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	for i := range data {
		for _, v := range []byte{0, 1, 2, 7, 127, 255} {
			bad := append([]byte(nil), data...)
			bad[i] = v
			q, err := Load(bad)
			if err != nil {
				continue
			}
			_, _ = vm.Run(context.Background(), q, "run", 1000, FloatValue(1), FloatValue(1), FloatValue(1), IntValue(0))
		}
	}
}

func TestDenseHook(t *testing.T) {
	vm, _ := New(Config{})
	p, err := vm.Compile(denseSource)
	if err != nil {
		t.Fatal(err)
	}
	data, err := p.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(data)
	if err != nil {
		t.Fatal(err)
	}
	var calls []DenseCall
	hook := func(c DenseCall) {
		calls = append(calls, DenseCall{c.Weights, c.Biases, append([]float32(nil), c.In...), append([]float32(nil), c.Out...)})
		c.Out[1] = 7 // steer the result
	}
	for _, prog := range []*Program{p, loaded} {
		calls = nil
		r, err := denseRun(t, Config{Dense: hook}, prog, 1000, 1)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := r.Value.Float32(); got != 7 {
			t.Fatalf("result %v, want the changed output 7", got)
		}
		if len(calls) != 1 {
			t.Fatalf("%d calls, want 1", len(calls))
		}
		c := calls[0]
		names := prog == p
		if (c.Weights == "w" && c.Biases == "b") != names || (c.Weights == "" && c.Biases == "") == names {
			t.Errorf("names %q and %q", c.Weights, c.Biases)
		}
		if want := []float32{1, 10, 100}; !equalFloats(c.In, want) {
			t.Errorf("input %v, want %v", c.In, want)
		}
		if want := []float32{321.5, 653}; !equalFloats(c.Out, want) {
			t.Errorf("output %v, want %v", c.Out, want)
		}
	}
	// Without a hook nothing changes.
	r, err := denseRun(t, Config{}, p, 1000, 1)
	if got, _ := r.Value.Float32(); err != nil || got != 653 {
		t.Fatalf("got %v, %v without a hook", got, err)
	}
}

func equalFloats(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
