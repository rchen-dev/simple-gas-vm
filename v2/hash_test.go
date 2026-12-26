package gasvm

import (
	"context"
	"testing"
)

const hashScript = `
type node struct { next *node; v int }
var (
	n int
	f float64
	s string
	a, b *node
	list []int
	m = map[int]string{}
	call func() int
	weights = [...]int{1, 2, 3}
)
func Nothing() { n++; n-- }
func Int(x int) { n = x }
func Float() { f = 0.5 }
func Text(x string) { s = x }
func Shared() { a = &node{v: 1}; b = a }
func Apart() { a = &node{v: 1}; b = &node{v: 1} }
func Ring() { a = &node{}; a.next = a }
func Deep(x int) { a = &node{next: &node{next: &node{v: x}}} }
func List(x, y int) { list = []int{x, y} }
func Short() { list = []int{1, 2}[:1] }
func Map(x, y int) { m = map[int]string{}; m[x] = "a"; m[y] = "a" }
func Closure(x int) { call = func() int { x++; return x } }
func Bump() { call() }
func Other() { call = func() int { return 1 } }
func Const() { s = "abcdefghi" }
func Fail() { n = 9; panic("no") }
func Read() int { return n + weights[n&1] }`

func TestHash(t *testing.T) {
	limits := Limits{Gas: 1 << 20, Memory: 1 << 20}
	program := instance(t, limits, hashScript).program
	type step struct {
		name string
		args []any
	}
	do := func(name string, args ...any) step { return step{name, args} }
	after := func(p *Program, steps ...step) uint64 {
		t.Helper()
		in, err := p.NewInstance(nil, limits)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range steps {
			in.Hash() // must not be kept
			if _, err := in.Run(context.Background(), s.name, s.args...); err != nil && s.name != "Fail" {
				t.Fatal(err)
			}
		}
		return in.Hash()
	}

	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := env.Load(program.Save())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[uint64]int{}
	for i, steps := range [][]step{
		{}, {do("Int", 1)}, {do("Int", 2)}, {do("Int", -1)}, {do("Float")},
		{do("Text", "a")}, {do("Text", "b")}, {do("Text", "12345678")}, {do("Text", "123456789")},
		{do("Shared")}, {do("Apart")}, {do("Ring")}, {do("Deep", 1)}, {do("Deep", 2)},
		{do("List", 1, 2)}, {do("List", 2, 1)}, {do("Short")},
		{do("Map", 1, 2)}, {do("Map", 2, 1)}, {do("Map", 1, 1)},
		{do("Closure", 1)}, {do("Closure", 2), do("Bump")}, {do("Other")}, {do("Const")},
	} {
		h := after(program, steps...)
		if j, ok := seen[h]; ok {
			t.Errorf("cases %d and %d have the same hash", j, i)
		}
		seen[h] = i
		if after(program, steps...) != h || after(loaded, steps...) != h {
			t.Errorf("case %d: the hash is not always the same", i)
		}
		for _, s := range []string{"Nothing", "Fail", "Read"} {
			if after(program, append(steps[:len(steps):len(steps)], do(s))...) != h {
				t.Errorf("case %d: %s changed the hash", i, s)
			}
		}
	}
	if after(program, do("Closure", 1), do("Bump")) != after(program, do("Closure", 2)) {
		t.Error("equal closures have different hashes")
	}
	// It must stay the same in every process and on every machine.
	const want = 0x7555829362f08ec3
	if h := after(program, do("Map", 1, 2), do("Text", "123456789"), do("Shared"), do("Closure", 5)); h != want {
		t.Errorf("the hash is %#x, not %#x", h, uint64(want))
	}
}

func BenchmarkHash(b *testing.B) {
	in := instance(b, Limits{Gas: 1 << 24, Memory: 1 << 24}, `
type unit struct { id, hp int; at [2]float32 }
var units = map[int]unit{}
func F() { for i := range 1000 { units[i] = unit{i, i, [2]float32{1, 2}} } }`)
	if _, err := in.Run(context.Background(), "F"); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(in.State())
	for b.Loop() {
		in.digest()
	}
}
