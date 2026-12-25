// Package bench compares version 2 with version 1 on the same work. It is a
// module of its own so that version 2 does not depend on version 1.
package bench

import (
	"context"
	"fmt"
	"strings"
	"testing"

	v1 "github.com/rchen-dev/simple-gas-vm"
	v2 "github.com/rchen-dev/simple-gas-vm/v2"
)

func runV1(b *testing.B, source string) {
	b.Helper()
	vm, err := v1.New(v1.Config{Functions: map[string]v1.HostFunc{
		"next": {Params: []v1.Type{v1.Int}, Result: v1.Int, Gas: 1,
			Run: func(_ v1.CallContext, args []v1.Value) (v1.Value, error) {
				n, _ := args[0].Int32()
				return v1.IntValue(n + 1), nil
			}},
	}})
	if err != nil {
		b.Fatal(err)
	}
	program, err := vm.Compile(source)
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	b.ReportAllocs()
	var gas uint64
	var last v1.Result
	for b.Loop() {
		if last, err = vm.Run(ctx, program, "", v1.MaxGas); err != nil {
			b.Fatal(err)
		}
		gas += uint64(last.GasUsed)
	}
	b.ReportMetric(float64(gas)/float64(b.N), "gas/op")
	n, _ := last.Value.Int32()
	check(b, int64(n))
}

func newEnv(b *testing.B) *v2.Env {
	env, err := v2.New(v2.Package{Path: "game", Source: "package game\n//gas:1\nfunc Next(x int32) int32", Funcs: map[string]v2.HostFunc{
		"Next": func(c *v2.Call) error { c.SetInt(0, int64(int32(c.Int(0)+1))); return nil },
	}})
	if err != nil {
		b.Fatal(err)
	}
	return env
}

func runV2(b *testing.B, source string) {
	b.Helper()
	program, err := newEnv(b).Compile("bot.go", source)
	if err != nil {
		b.Fatal(err)
	}
	in, err := program.NewInstance(nil, v2.Limits{Gas: 1 << 31, Memory: 1 << 24})
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	b.ReportAllocs()
	var gas int64
	var last v2.Result
	for b.Loop() {
		if last, err = in.Run(ctx, "Decide"); err != nil {
			b.Fatal(err)
		}
		gas += last.GasUsed
	}
	b.ReportMetric(float64(gas)/float64(b.N), "gas/op")
	check(b, last.Values[0].(int64))
}

// answers makes sure that both versions compute the same thing.
var answers = map[string]int64{}

func check(b *testing.B, got int64) {
	name := strings.Split(b.Name(), "/")[0]
	if want, ok := answers[name]; ok && want != got {
		b.Fatalf("got %d, the other version gives %d", got, want)
	}
	answers[name] = got
}

func compare(b *testing.B, source1, source2 string) {
	b.Run("v1", func(b *testing.B) { runV1(b, source1) })
	b.Run("v2", func(b *testing.B) { runV2(b, source2) })
}

func BenchmarkEmpty(b *testing.B) {
	compare(b, "return 1", "package bot\nfunc Decide() int32 { return 1 }")
}

// The next three are the benchmarks of rts-agent.

func BenchmarkArithmetic(b *testing.B) {
	compare(b, `x := 0
for i := 0; i < 1000; i++ { if i % 3 == 0 { x += i } else { x -= 1 } }
return x`, `package bot
func Decide() int32 {
	x := int32(0)
	for i := int32(0); i < 1000; i++ { if i%3 == 0 { x += i } else { x -= 1 } }
	return x
}`)
}

func BenchmarkHostCalls(b *testing.B) {
	compare(b, "x := 0\nfor i := 0; i < 1000; i++ { x = next(x) }\nreturn x", `package bot
import "game"
func Decide() int32 {
	x := int32(0)
	for i := 0; i < 1000; i++ { x = game.Next(x) }
	return x
}`)
}

func table(format, name string, n int) string {
	var s strings.Builder
	fmt.Fprintf(&s, format, name, n)
	for i := range n {
		fmt.Fprintf(&s, "%.4f, ", float64(i%17-8)/32)
	}
	return s.String() + "}\n"
}

// A 64-64-32 net followed by an argmax.
func BenchmarkDenseNet(b *testing.B) {
	tables := func(format string) string {
		return table(format, "w0", 64*64) + table(format, "b0", 64) + table(format, "w1", 64*32) + table(format, "b1", 32)
	}
	compare(b, tables("%s := [%d]float{")+`
x := [64]float{}
for i := 0; i < 64; i++ { x[i] = float(i) / 64.0 }
h := [64]float{}
dense(h, w0, b0, x)
for i := 0; i < 64; i++ { h[i] = tanh(h[i]) }
out := [32]float{}
dense(out, w1, b1, h)
best := 0
for i := 1; i < 32; i++ { if out[i] > out[best] { best = i } }
return best`, "package bot\nimport (\"math\"; \"nn\")\n"+tables("var %s = [%d]float32{")+`
func Decide() int32 {
	var x, h [64]float32
	var out [32]float32
	for i := range x { x[i] = float32(i) / 64 }
	nn.Dense(h[:], w0[:], b0[:], x[:])
	for i := range h { h[i] = float32(math.Tanh(float64(h[i]))) }
	nn.Dense(out[:], w1[:], b1[:], h[:])
	best := 0
	for i := 1; i < 32; i++ { if out[i] > out[best] { best = i } }
	return int32(best)
}`)
}

// Pick the weakest of 64 units, with fields in parallel arrays as version 1
// needs them, and as structs.
func BenchmarkUnits(b *testing.B) {
	compare(b, `id := [64]int{}
hp := [64]int{}
for i := 0; i < 64; i++ { id[i] = i; hp[i] = (i * 37 + 11) % 64 }
best := 0
for i := 1; i < 64; i++ { if hp[i] < hp[best] { best = i } }
return id[best]`, `package bot
type unit struct { id, hp int32 }
func Decide() int32 {
	units := make([]unit, 64)
	for i := range units { units[i] = unit{int32(i), int32(i*37+11) % 64} }
	best := units[0]
	for _, u := range units[1:] { if u.hp < best.hp { best = u } }
	return best.id
}`)
}

// The four below have no counterpart in version 1.

func BenchmarkFib20(b *testing.B) {
	runV2(b, `package bot
func fib(n int) int { if n < 2 { return n }; return fib(n-1) + fib(n-2) }
func Decide() int32 { return int32(fib(20)) }`)
}

func BenchmarkGrid(b *testing.B) {
	runV2(b, `package bot
var grid [32][32]int32
func Decide() int32 {
	sum := int32(0)
	for y := range grid { for x := range grid[y] { grid[y][x] += int32(x ^ y); sum += grid[y][x] & 1 } }
	return sum * 0
}`)
}

func BenchmarkSort64(b *testing.B) {
	runV2(b, `package bot
func Decide() int32 {
	xs := make([]int32, 64)
	for i := range xs { xs[i] = int32(i*37+11) % 64 }
	for i := 1; i < len(xs); i++ { for j := i; j > 0 && xs[j] < xs[j-1]; j-- { xs[j], xs[j-1] = xs[j-1], xs[j] } }
	return xs[5]
}`)
}

// Compiling the same 4 KB in both versions.
func BenchmarkCompile(b *testing.B) {
	b.Run("v1", func(b *testing.B) {
		vm, _ := v1.New(v1.Config{})
		source := strings.Repeat("{\nx := 0\nfor i := 0; i < 1000; i++ { if i % 3 == 0 { x += i } else { x -= 1 } }\n}\n", 50)
		for b.Loop() {
			if _, err := vm.Compile(source); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("v2", func(b *testing.B) {
		env := newEnv(b)
		source := "package bot\nfunc Decide() {\n" + strings.Repeat("{\nx := 0\nfor i := 0; i < 1000; i++ { if i % 3 == 0 { x += i } else { x -= 1 } }\n_ = x\n}\n", 50) + "}\n"
		for b.Loop() {
			if _, err := env.Compile("bot.go", source); err != nil {
				b.Fatal(err)
			}
		}
	})
}
