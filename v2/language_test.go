package gasvm

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMath compares package math with Go, which may differ in the last bits.
func TestMath(t *testing.T) {
	reference := map[string]any{
		"Exp": math.Exp, "Log": math.Log, "Sin": math.Sin, "Cos": math.Cos, "Tan": math.Tan, "Asin": math.Asin,
		"Acos": math.Acos, "Atan": math.Atan, "Tanh": math.Tanh, "Pow": math.Pow, "Atan2": math.Atan2, "Hypot": math.Hypot,
		"Mod": math.Mod, "Abs": math.Abs, "Floor": math.Floor, "Ceil": math.Ceil, "Trunc": math.Trunc, "Round": math.Round,
		"Sqrt": math.Sqrt, "Max": math.Max, "Min": math.Min,
	}
	special := []float64{0, math.Copysign(0, -1), 1, -1, 0.5, 2, 3, -3, 1e-310, 5e-324, 1e300, -1e300, math.MaxFloat64, math.Inf(1), math.Inf(-1), math.NaN(), math.Pi, 1 << 53}
	g := rand.New(rand.NewPCG(1, 2))
	pick := func() float64 {
		switch g.IntN(4) {
		case 0:
			return special[g.IntN(len(special))]
		case 1:
			return math.Float64frombits(g.Uint64())
		case 2:
			return g.Float64()*2 - 1
		}
		return g.NormFloat64() * 100
	}
	for _, f := range mathTable {
		want := reference[f.name]
		if want == nil {
			continue // Inf, NaN, IsNaN and IsInf are in the golden scripts
		}
		worst := uint64(0)
		for range 100_000 {
			x, y := pick(), pick()
			if (f.name == "Log" || f.name == "Pow") && x != 0 && math.Abs(x) < 0x1p-1022 {
				continue // Go's version for amd64 is wrong for these
			}
			var w float64
			switch want := want.(type) {
			case func(float64) float64:
				w = want(x)
			case func(x, y float64) float64:
				w = want(x, y)
			}
			got := f64(f.run(uf64(x), uf64(y)))
			if got != got && w != w {
				continue
			}
			if got != got || w != w || math.Signbit(got) != math.Signbit(w) {
				t.Fatalf("%s(%v, %v) = %v, Go gives %v", f.name, x, y, got, w)
			}
			a, b := uf64(got), uf64(w)
			worst = max(worst, max(a, b)-min(a, b))
		}
		if f.name == "Mod" && worst > 0 || worst > 4 {
			t.Errorf("%s is off by up to %d units in the last place", f.name, worst)
		}
	}
}

// TestMathIsFixed pins the bits of the functions that Go computes differently
// on different CPUs. The same values must come out everywhere.
func TestMathIsFixed(t *testing.T) {
	h := uint64(14695981039346656037)
	for _, f := range mathTable {
		for i := range 2000 {
			x := float64(i-1000) / 37
			v := f.run(uf64(x), uf64(float64(i%17)/3))
			if f64(v) != f64(v) {
				v = 1 // CPUs have different NaNs, which scripts cannot tell apart
			}
			h = (h ^ v) * 1099511628211
		}
	}
	if want := uint64(0x1b1b434e9bce8641); h != want {
		t.Errorf("got %#x, want %#x", h, want)
	}
}

// TestHardKeys uses keys that a plain hash would put in one place.
func TestHardKeys(t *testing.T) {
	in := instance(t, Limits{Gas: 1 << 40, Memory: 1 << 30}, `
import "math"
type big struct { a [20]int; p *int }
func NaNs(n int) int { m := map[float64]int{}; for i := range n { m[math.NaN()] = i }; return len(m) }
func Pointers(n int) int { m := map[*int]int{}; for i := range n { m[new(int)] = i }; return len(m) }
func Shifted(n int) int { m := map[int]int{}; for i := range n { m[i<<40] = i }; s := 0; for i := range n { s += m[i<<40] }; return s }
func Queue(n int) int { m := map[int]int{}; for i := range n { m[i] = i; delete(m, i-100) }; return len(m) }
func Drain(n int) int { m := map[int]int{}; for i := range n { m[i] = i }; s := 0; for len(m) > 0 { for k := range m { s += k; delete(m, k); break } }; return s }
func Order() string { m := map[string]int{"c": 1, "a": 2, "b": 3}; delete(m, "c"); m["c"] = 4; m["a"] = 5; s := ""; for k := range m { s += k }; return s }`)
	const n = 100_000
	for name, want := range map[string]int64{"NaNs": n, "Pointers": n, "Shifted": n * (n - 1) / 2, "Queue": 100} {
		start := time.Now()
		res, err := in.Run(context.Background(), name, n)
		if err != nil || res.Values[0] != want {
			t.Errorf("%s: got %v, %v, want %d", name, res.Values, err, want)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s took %v", name, d)
		}
	}
	// Looking for the first entry passes the gaps before it, and pays for that.
	a, err := in.Run(context.Background(), "Drain", 1000)
	b, err2 := in.Run(context.Background(), "Drain", 4000)
	if err != nil || err2 != nil || a.Values[0] != int64(499500) || b.GasUsed < 5*a.GasUsed {
		t.Errorf("got %v, %v and %v, %v", a, err, b, err2)
	}
	if res, err := in.Run(context.Background(), "Order"); err != nil || res.Values[0] != "abc" {
		t.Errorf("got %v, %v", res, err)
	}
}

// TestSwitchPrice checks that every case of a switch on constants costs the same.
func TestSwitchPrice(t *testing.T) {
	var s strings.Builder
	s.WriteString("func Near(x int) int { switch x {\n")
	for i := range 50 {
		fmt.Fprintf(&s, "case %d: return %d\n", i, i*3)
	}
	s.WriteString("}; return -1 }\nfunc Far(x int) int { switch x {\n")
	for i := range 50 {
		fmt.Fprintf(&s, "case %d: return %d\n", i*i*i*1000, i*3)
	}
	s.WriteString("}; return -1 }\nfunc Text(x string) int { switch x {\n")
	for i := range 50 {
		fmt.Fprintf(&s, "case \"k%d\": return %d\n", i, i*3)
	}
	s.WriteString("}; return -1 }\n")
	in := instance(t, roomy, s.String())
	for _, f := range []struct {
		name string
		arg  func(i int) any
	}{{"Near", func(i int) any { return i }}, {"Far", func(i int) any { return i * i * i * 1000 }}, {"Text", func(i int) any { return fmt.Sprint("k", i) }}} {
		var gas int64
		for i := range 52 {
			want := int64(i * 3)
			if i >= 50 {
				want = -1
			}
			res, err := in.Run(context.Background(), f.name, f.arg(i))
			if err != nil || res.Values[0] != want {
				t.Fatalf("%s(%v): got %v, %v, want %d", f.name, f.arg(i), res.Values, err, want)
			}
			if i > 0 && res.GasUsed != gas {
				t.Errorf("%s(%v) cost %d, not %d", f.name, f.arg(i), res.GasUsed, gas)
			}
			gas = res.GasUsed
		}
		if gas > 10 {
			t.Errorf("%s costs %d", f.name, gas)
		}
	}
}

func TestTables(t *testing.T) {
	var s strings.Builder
	s.WriteString("var w = []float32{")
	for i := range 100_000 {
		fmt.Fprintf(&s, "%d.5,", i)
	}
	s.WriteString("}\nfunc F(i int) float32 { w[i]++; return w[i] }")
	start := time.Now()
	in := instance(t, Limits{Gas: 100, Memory: 1 << 20}, s.String())
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("compiling took %v", d)
	}
	if res, err := in.Run(context.Background(), "F", 99_999); err != nil || res.Values[0] != float32(100_000.5) {
		t.Errorf("got %v, %v", res, err)
	}
	// Instances must not share their variables.
	other, err := in.program.NewInstance(nil, in.limits)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := other.Run(context.Background(), "F", 99_999); err != nil || res.Values[0] != float32(100_000.5) {
		t.Errorf("got %v, %v", res, err)
	}
}

func TestTextAndHooks(t *testing.T) {
	var got []string
	in := instance(t, roomy, `
import ("game"; "gas"; "nn"; "math")
var weights = [...]float32{1, 2}
var bias = []float32{0.5}
var log = gas.Log
var shout = game.Shout
func Hello(name string) (string, int) { gas.Log("hi " + name); return shout(name[1:], 2), len(name) }
func Values() float64 { fs := []func(float64) float64{math.Sqrt, math.Floor}; log("x"); return fs[0](16) + fs[1](2.5) }
func Net() float32 { var out [1]float32; nn.Dense(out[:], weights[:], bias, []float32{1, 1}); return out[0] }`,
		Package{Path: "game", Source: "package game\nfunc Shout(s string, n int) string", Funcs: map[string]HostFunc{
			"Shout": func(c *Call) error {
				return c.SetString(0, 0, strings.Repeat(strings.ToUpper(c.String(0, 0)), int(c.Int(2))))
			}}})
	in.Log = func(s string) { got = append(got, s) }
	in.Dense = func(d DenseCall) {
		got = append(got, fmt.Sprintf("%s %s %v %v", d.Weights, d.Biases, d.In, d.Out))
		d.Out[0] = 9
	}
	res, err := in.Run(context.Background(), "Hello", "bob")
	if err != nil || fmt.Sprint(res.Values) != "[OBOB 3]" {
		t.Errorf("got %v, %v", res.Values, err)
	}
	if res, err := in.Run(context.Background(), "Values"); err != nil || res.Values[0] != 6.0 {
		t.Errorf("got %v, %v", res.Values, err)
	}
	if res, err := in.Run(context.Background(), "Net"); err != nil || res.Values[0] != float32(9) {
		t.Errorf("got %v, %v", res.Values, err)
	}
	if s := strings.Join(got, "|"); s != "hi bob|x|weights bias [1 1] [3.5]" {
		t.Errorf("got %s", s)
	}
	var stop Panic
	in = instance(t, roomy, "import \"strings\"\nfunc F() string {\nreturn strings.Repeat(\"a\", -1)\n}")
	_, err = in.Run(context.Background(), "F")
	var where *RunError
	if !errors.As(err, &stop) || !errors.As(err, &where) || where.Line != 4 || where.Func != "F" {
		t.Errorf("got %v", err)
	}
}

func TestCompileAtOnce(t *testing.T) {
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	source := "package bot\nimport \"slices\"\nfunc F(n int) int { s := []int{n, 3, 1}; slices.Sort(s); return s[0] }"
	var wait sync.WaitGroup
	for range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for i := range 20 {
				program, err := env.Compile("bot.go", source)
				if err != nil {
					t.Error(err)
					return
				}
				in, err := program.NewInstance(nil, roomy)
				if err != nil {
					t.Error(err)
					return
				}
				if res, err := in.Run(context.Background(), "F", i-20); err != nil || res.Values[0] != int64(i-20) {
					t.Errorf("got %v, %v", res, err)
				}
			}
		}()
	}
	wait.Wait()
}
