package gasvm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rchen-dev/simple-gas-vm/v2/internal/golden"
)

func instance(t testing.TB, limits Limits, source string, packages ...Package) *Instance {
	t.Helper()
	env, err := New(packages...)
	if err != nil {
		t.Fatal(err)
	}
	program, err := env.Compile("bot.go", "package bot\n"+source)
	if err != nil {
		t.Fatal(err)
	}
	in, err := reload(t, env, program).NewInstance(nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestRunErrors(t *testing.T) {
	for _, test := range []struct {
		source string
		want   error
		line   int
	}{
		{"func F() {\nfor {\n}\n}", ErrOutOfGas, 0},
		{"func f() { f() }\nfunc F() { f() }", ErrCallDepth, 2},
		{"func F() (n int) {\nfor {\nb := make([]int32, 1000)\nn += len(b)\n}\n}", ErrOutOfMemory, 4},
		{"func F() (n int) {\nk := 1000\nfor {\nb := make([]int32, k)\nn += len(b)\n}\n}", ErrOutOfMemory, 5},
		{"func F() {\nvar s []int\nfor {\ns = append(s, 1, 2)\n}\n}", ErrOutOfMemory, 5},
		{"func F() int {\nn := 1 << 40\nreturn len(make([]int, n))\n}", ErrIndexOutOfRange, 4},
		{"func F(i int) int {\nvar a [4]int\nreturn a[i]\n}", ErrIndexOutOfRange, 4},
		{"var a [4]int\nfunc F(i int) {\na[i] = 1\n}", ErrIndexOutOfRange, 4},
		{"var a [4][4]int\nfunc F(i int) {\na[i][1] = 1\n}", ErrIndexOutOfRange, 4},
		{"func F(i int) int {\nreturn make([]int, 4)[i]\n}", ErrIndexOutOfRange, 3},
		{"func F(i int) []int {\nreturn make([]int, 4)[i:]\n}\nfunc G(i int) int { return len(F(i)) }", ErrIndexOutOfRange, 3},
		{"type p struct{ x int }\nfunc F() int {\nvar q *p\nreturn q.x\n}", ErrNilPointer, 5},
		{"func F() {\nvar m map[int]int\nm[1] = 2\n}", ErrNilMap, 4},
		{"func F() {\nvar f func()\nf()\n}", ErrNilPointer, 4},
		{"func F() {\nm := map[int]int{}\nfor i := 0; ; i++ {\nm[i] = i\n}\n}", ErrOutOfMemory, 5},
		{"func F() {\ns := \"abc\"\nfor {\ns += s\n}\n}", ErrOutOfMemory, 5},
		{"func F(i int) {\ns := \"abc\"\n_ = s[i]\n}", ErrIndexOutOfRange, 4},
		{"func F(i int) {\ns := \"abc\"\n_ = s[i:]\n}", ErrIndexOutOfRange, 4},
		{"func F(i int) {\ns := make([]int, i)\n_ = [12]int(s)\n}", ErrIndexOutOfRange, 3},
		{"import \"slices\"\nfunc F() int {\nvar s []int\nreturn slices.Min(s)\n}", Panic("slices.Min: empty list"), 5},
		{"func F() {\npanic(\"a\" + \"b\")\n}", Panic("ab"), 3},
		{"func F(i int) int {\nreturn 5 / (i - i)\n}", ErrDivisionByZero, 3},
		{"func F(i int) int {\nreturn 5 << (i - 2*i)\n}", ErrNegativeShift, 3},
	} {
		in := instance(t, Limits{Gas: 100_000, Memory: 100_000}, test.source)
		name, args := "F", []any{}
		if _, ok := in.program.entries["F"]; !ok {
			name = "G"
		}
		if len(in.program.entries[name].params) == 1 {
			args = append(args, 9)
		}
		res, err := in.Run(context.Background(), name, args...)
		var failed *RunError
		if !errors.Is(err, test.want) || !errors.As(err, &failed) {
			t.Errorf("%s\ngot %v, want %v", test.source, err, test.want)
			continue
		}
		if test.line != 0 && failed.Line != test.line {
			t.Errorf("%s\n%v: want line %d", test.source, err, test.line)
		}
		if res.GasUsed > 100_000 || res.MemoryUsed > 100_000 {
			t.Errorf("%s\nused %d gas and %d bytes", test.source, res.GasUsed, res.MemoryUsed)
		}
		// The machine is reused. A failure must not affect the next run.
		if _, err := in.Run(context.Background(), name, args...); !errors.Is(err, test.want) {
			t.Errorf("%s\nsecond run: %v", test.source, err)
		}
	}
}

// TestGasIsExact checks that a budget of exactly what a run needs is enough,
// that one less is not, and that watching a context changes nothing.
func TestGasIsExact(t *testing.T) {
	program := compileFile(t, "internal/golden/golden.go")
	cancellable, cancel := context.WithCancel(context.Background())
	defer cancel()
	for name := range program.entries {
		run := func(ctx context.Context, gas int64) (Result, error) {
			in, err := program.NewInstance(nil, roomy)
			if err != nil {
				t.Fatal(err)
			}
			in.limits.Gas = gas
			return in.Run(ctx, name, 13, 6)
		}
		want, err := run(context.Background(), roomy.Gas)
		if err != nil {
			t.Fatal(err)
		}
		for _, ctx := range []context.Context{context.Background(), cancellable} {
			got, err := run(ctx, want.GasUsed)
			if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%s: got %v, %v, want %v", name, got, err, want)
			}
			if _, err := run(ctx, want.GasUsed-1); !errors.Is(err, ErrOutOfGas) {
				t.Errorf("%s with one gas less: %v", name, err)
			}
		}
	}
}

// TestPrices pins the gas of a few scripts. A change here changes what every
// script pays, so it must be deliberate.
func TestPrices(t *testing.T) {
	program := compileFile(t, "internal/golden/golden.go")
	in, err := program.NewInstance(nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name        string
		gas, memory int64
	}{{"Arithmetic", 475, 0}, {"Structs", 104, 136}, {"Slices", 603, 1744}, {"Recursive", 6401, 0}, {"Tree", 2884, 3400}} {
		res, err := in.Run(context.Background(), test.name, 13, 6)
		if err != nil || res.GasUsed != test.gas || res.MemoryUsed != test.memory {
			t.Errorf("{%q, %d, %d}, %v", test.name, res.GasUsed, res.MemoryUsed, err)
		}
	}
}

func TestSizeCosts(t *testing.T) {
	in := instance(t, roomy, `
type big struct { a [800]int }
var x, y big
var s = make([]big, 2)
func Assign() { x = y }
func Make(n int) int { return len(make([]int, n)) }
func Array() int { a := make([]int, 800); return len(a) }
func Append() { var t []big; t = append(t, x); _ = t }
func AppendAll() { var t []big; t = append(t, s...); _ = t }
func Copy() { copy(s, s[1:]) }
func pass(b big) int { return b.a[1] }
func Pass() int { return pass(x) }
func Equal() bool { return x == y }
func Zero() { x = big{} }
func Clear() { clear(s) }
func Key() int { m := map[[800]int]int{}; m[x.a] = 1; return len(m) }
func Value() int { m := map[int]big{}; m[1] = x; return len(m) }
func Get() int { m := map[int]big{}; b := m[1]; return b.a[0] }
var text = string(make([]byte, 6400))
func Text() string { return text + "a" }
func EqualText() bool { return text == string(make([]byte, 6400)) }
func Bytes() int { return len([]byte(text)) }
func KeyText() int { m := map[string]int{}; return m[text] }
func Choose() int { switch text { case "a": return 1; case "b": return 2; case "c": return 3 }; return 0 }
func Capture() func() int { b := x; return func() int { return b.a[1] } }
func Closure() int { return Capture()() }`)
	for name := range in.program.entries {
		var args []any
		if name == "Make" {
			args = append(args, 800)
		}
		res, err := in.Run(context.Background(), name, args...)
		if err != nil || res.GasUsed < 100 {
			t.Errorf("%s moves 800 numbers for %d gas, %v", name, res.GasUsed, err)
		}
	}
}

func TestCancel(t *testing.T) {
	in := instance(t, Limits{Gas: 1 << 50, Memory: 1000}, "func F() { for { } }")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := in.Run(ctx, "F"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %v", d)
	}
}

func TestHost(t *testing.T) {
	failure := errors.New("no")
	var seen []int64
	in := instance(t, Limits{Gas: 1000, Memory: 1000}, `
import ("game"; "gas")
func Sum() int32 { return game.Add(2, game.Pos{3, 4}).Y }
func Left() int { a := gas.Left(); game.Free(); return a - gas.Left() }
func Work(n int) { game.Work(n) }
func Fail() { game.Fail() }
func Kind() int32 { return int32(game.Best) }`, Package{Path: "game", Source: `package game
type Pos struct { X, Y int32 }
type Kind int32
const (Worst Kind = iota; Best)
//gas:7
func Add(k int32, p Pos) Pos
//gas:0
func Free()
//gas:5
func Work(n int)
func Fail()`, Funcs: map[string]HostFunc{
		"Add": func(c *Call) error {
			k := c.Int(0)
			seen = append(seen, k, c.Int(1), c.Int(2))
			c.SetInt(0, c.Int(1)+k)
			c.SetInt(1, c.Int(2)+k)
			return nil
		},
		"Free": func(*Call) error { return nil },
		"Work": func(c *Call) error { return c.Charge(c.Int(0)) },
		"Fail": func(*Call) error { return failure },
	}})
	run := func(name string, args ...any) Result {
		t.Helper()
		res, err := in.Run(context.Background(), name, args...)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := run("Sum"); res.Values[0] != int64(6) || fmt.Sprint(seen) != "[2 3 4]" || res.GasUsed < 7 {
		t.Errorf("got %v after %v", res, seen)
	}
	if res := run("Left"); res.Values[0] != int64(1) {
		t.Errorf("a free call and reading the gas cost %v", res.Values[0])
	}
	if a, b := run("Work", 0), run("Work", 100); b.GasUsed != a.GasUsed+100 {
		t.Errorf("got %d and %d gas", a.GasUsed, b.GasUsed)
	}
	if res := run("Kind"); res.Values[0] != int64(1) {
		t.Errorf("got %v", res)
	}
	if res, err := in.Run(context.Background(), "Work", 1000); !errors.Is(err, ErrOutOfGas) || res.GasUsed > 1000 {
		t.Errorf("got %v, %v", res, err)
	}
	if _, err := in.Run(context.Background(), "Fail"); !errors.Is(err, failure) {
		t.Errorf("got %v", err)
	}
}

func TestHostMismatch(t *testing.T) {
	f := func(*Call) error { return nil }
	for _, p := range []Package{
		{Path: "game", Source: "package game\nfunc A()"},
		{Path: "game", Source: "package game\nfunc A()", Funcs: map[string]HostFunc{"A": f, "B": f}},
		{Path: "game", Source: "package game\n//gas:x\nfunc A()", Funcs: map[string]HostFunc{"A": f}},
		{Path: "game", Source: "package game\nfunc A() []int", Funcs: map[string]HostFunc{"A": f}},
		{Path: "math", Source: "package math"},
	} {
		if _, err := New(p); err == nil {
			t.Errorf("accepted %q", p.Source)
		}
	}
}

func TestDense(t *testing.T) {
	in := instance(t, roomy, `
import "nn"
var w = [...]float32{1, 2, 3, 4, 5, 6}
var b = [...]float32{0.5, -0.5}
func F() float32 { x := []float32{1, 10, 100}; var out [2]float32; nn.Dense(out[:], w[:], b[:], x); return out[1] - out[0] }
func Shape() { var out [3]float32; nn.Dense(out[:], w[:], b[:], out[:2]) }
func Overlap() { x := make([]float32, 5); nn.Dense(x[1:3], w[:], b[:], x[2:]) }`)
	res, err := in.Run(context.Background(), "F")
	if err != nil || res.Values[0] != float32(332) {
		t.Errorf("got %v, %v", res, err)
	}
	for _, name := range []string{"Shape", "Overlap"} {
		if _, err := in.Run(context.Background(), name); !errors.Is(err, errDenseShape) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRejected(t *testing.T) {
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for source, want := range map[string]string{
		"type T[P int] struct{ x P }":                               "declaring generic",
		"type T interface{ M() }":                                   "interfaces",
		"func F() error { return nil }":                             "interfaces",
		"var x map[string]error":                                    "interfaces",
		"func F() { var c complex128; _ = c }":                      "complex numbers",
		"import \"os\"\nvar _ = os.Args":                            "\"os\" is not available",
		"import \"unsafe\"\nvar x = unsafe.Sizeof(1)":               "not available",
		"func F() int { return 1.5 }":                               "cannot use 1.5",
		"var a [1 << 40]int":                                        "too large",
		"var a = [1 << 27]int{}\nvar b = [1 << 27]int{}":            "too large",
		"func F() { var a [1 << 40]int; a[1] = 1 }":                 "too large",
		"func F(p *[1 << 40]int) { p[1] = 1 }":                      "too large",
		"func F() { panic(1) }":                                     "panic takes a string",
		"func F() { m := map[[5000]int]int{}; m[[5000]int{}] = 1 }": "too large",
	} {
		_, err := env.Compile("bot.go", "package bot\n"+source)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\ngot %v, want %q", source, err, want)
		}
	}
}

// TestNestedStructs guards against sizes that take exponential time.
func TestNestedStructs(t *testing.T) {
	env, _ := New()
	for _, n := range []int{10, 60} {
		var s strings.Builder
		s.WriteString("package bot\ntype T0 struct{ x int8 }\n")
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&s, "type T%d struct{ a, b T%d }\n", i, i-1)
		}
		fmt.Fprintf(&s, "var x T%d\n", n)
		start := time.Now()
		_, err := env.Compile("bot.go", s.String())
		if (err == nil) != (n == 10) {
			t.Errorf("depth %d: %v", n, err)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("depth %d took %v", n, d)
		}
	}
}

func TestSharedProgram(t *testing.T) {
	program := compileFile(t, "internal/golden/golden.go")
	var wait sync.WaitGroup
	for range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			in, err := program.NewInstance(nil, roomy)
			if err != nil {
				t.Error(err)
				return
			}
			for range 200 {
				res, err := in.Run(context.Background(), "Tree", 13, 6)
				if err != nil || res.Values[0] != int64(golden.Tree(13, 6)) {
					t.Error(res, err)
				}
			}
		}()
	}
	wait.Wait()
}
