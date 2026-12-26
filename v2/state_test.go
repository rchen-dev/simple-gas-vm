package gasvm

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// stateScript changes package variables in every way that a script can.
const stateScript = `
import ("nn"; "slices")
type node struct { next *node; value int; tags []string; at map[string]int }
type wide struct { a [40]int; p *node }
var (
	list *node
	count, total int
	name = "start"
	ints = []int{1, 2, 3}
	big [3000]int
	table = [...]int{4: 5, 6, 7}
	rows = [][]int{{1}, {2, 3}}
	byInt = map[int]int{}
	byName = map[string]*node{}
	wides = map[int]wide{}
	refs [1500]*node
	hooks []func(int) int
	large = make([]int, 5000)
	spare = make([]int, 0, 50)
	nodes = make([]*node, 0, 1200)
	net = make([]float32, 30)
)
func Step(op, a, b int) int {
	count++
	n := &node{list, a, []string{name}, map[string]int{name: b}}
	switch op {
	case 0: list = n
	case 1: for p := list; p != nil; p = p.next { p.value += b; total++ }
	case 2: if list != nil { list = list.next }
	case 3: ints = append(ints, a, b); ints[a%len(ints)]++
	case 4: slices.Sort(ints)
	case 5: big[a] = b; big[b]++; big[a^1] ^= 5
	case 6: for i := range b { big[i] += a; table[i%7] -= i }
	case 7: byInt[a&63] += b; delete(byInt, b&63)
	case 8: byName[name] = n; name = string(rune('a' + a%26)) + name[:min(len(name), 9)]
	case 9: w := wides[a&7]; w.a[b&31]++; w.p = n; wides[a&7] = w
	case 10: refs[a%1500], refs[b%1500] = refs[b%1500], n
	case 11: k := a; hooks = append(hooks, func(x int) int { k += x; list = &node{list, k, nil, nil}; return k })
	case 12: for _, h := range hooks { total += h(b) }
	case 13: hooks = nil; clear(byName); ints = ints[:min(len(ints), 5)]
	case 14: rows[a&1] = append(rows[a&1][:1], b); rows = append(rows, rows[1]); rows = rows[len(rows)-2:]
	case 15: large[a] += b; copy(large[b:], large[a:a+20]); clear(large[a+b:a+b+3])
	case 16: spare = append(spare, a); if len(spare) > 40 { spare = spare[:0] }; spare[:50][b%50]--
	case 17: for _, p := range refs { if p != nil { p.tags = append(p.tags, "x"); if p.at != nil { p.at["y"] = a } } }
	case 18: refs = [1500]*node{}; clear(byInt)
	case 20: nodes = append(nodes, n); if len(nodes) > 900 { nodes = nodes[:0] }
	case 21: copy(nodes[:1200][b%1100:], refs[a%1400:a%1400+30])
	case 22: clear(refs[a%1400:a%1400+30]); clear(nodes[:1200][b%1100:b%1100+9])
	case 23: x := []float32{float32(a), 2}; nn.Dense(net[b%25:b%25+2], []float32{1, 2, 3, 4}, x, x)
	case 24: spare = append(spare[:b%20], ints[:min(20, len(ints))]...)
	case 25: copy(ints, ints[1:]); clear(ints[:1])
	case 26: large[4000+b%900] = a
	case 27: delete(byInt, a&63); delete(byInt, b&63)
	case 28: clear(byInt)
	case 29: clear(byName)
	case 30: clear(large[b:b+3])
	case 31: large[2000+a] = b; large[b] = a
	case 19: if a&3 == 0 { panic("no") }; list = nil
	}
	for range 3 { tail() } // so that a run can fail after all changes
	return a ^ b
}
func tail() {}
func hash(h, x int) int { return (h ^ x) * 1099511628211 }
func Digest() int {
	h := count*3 + total*5 + len(name)
	node := func(p *node) { for i := 0; p != nil && i < 50; i++ { h = hash(h, p.value+len(p.tags)*100+p.at["y"]+p.at["start"]); p = p.next } }
	node(list)
	for _, x := range ints { h = hash(h, x) }
	for _, x := range big { h = hash(h, x) }
	for _, x := range table { h = hash(h, x) }
	for _, r := range rows { for _, x := range r { h = hash(h, x) } }
	for k, v := range byInt { h = hash(h, k*1000+v) }
	for k, v := range byName { h = hash(h, len(k)); node(v) }
	for k, v := range wides { h = hash(h, k); for _, x := range v.a { h = hash(h, x) }; node(v.p) }
	for _, p := range refs { node(p) }
	for _, x := range large { h = hash(h, x) }
	for _, x := range spare[:50] { h = hash(h, x) }
	for _, p := range nodes[:1200] { node(p) }
	for _, x := range net { h = hash(h, int(x)) }
	return h*31 + len(hooks)
}`

func TestRollback(t *testing.T) {
	limits := Limits{Gas: 1 << 30, Memory: 1 << 28, State: 1 << 28}
	good := instance(t, limits, stateScript)
	tried, err := good.program.NewInstance(nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	g := rand.New(rand.NewPCG(5, 6))
	digest := func(in *Instance) string {
		res, err := in.Run(ctx, "Digest")
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(res.Values, in.State(), in.Hash())
	}
	failed := 0
	for i := range 4000 {
		op, a, b := g.IntN(32), g.IntN(2900), g.IntN(2000)
		var before string
		if i%50 == 0 {
			before = digest(tried)
		}
		want, wantErr := good.Run(ctx, "Step", op, a, b)
		for range g.IntN(3) {
			old := tried.limits
			if g.IntN(4) == 0 && want.MemoryUsed > 0 {
				tried.limits.Memory = g.Int64N(want.MemoryUsed)
			} else if g.IntN(2) == 0 {
				tried.limits.Gas = want.GasUsed - 1
			} else {
				tried.limits.Gas = g.Int64N(want.GasUsed)
			}
			_, err := tried.Run(ctx, "Step", op, a, b)
			tried.limits = old
			if err == nil {
				t.Fatalf("step %d, op %d: no error", i, op)
			}
			failed++
			if i%50 == 0 && digest(tried) != before {
				t.Fatalf("step %d, op %d: a failed run changed something: %v", i, op, err)
			}
		}
		if g.IntN(3) == 0 {
			// Failing in this way must not matter either.
			tried.limits.State = 1
			if _, err := tried.Run(ctx, "Step", 0, 1, 1); !errors.Is(err, ErrState) {
				t.Fatalf("got %v", err)
			}
			tried.limits.State = limits.State
		}
		got, err := tried.Run(ctx, "Step", op, a, b)
		if fmt.Sprint(got, err) != fmt.Sprint(want, wantErr) {
			t.Fatalf("step %d, op %d: got %v, %v, want %v, %v", i, op, got, err, want, wantErr)
		}
		if x, y := good.State(), tried.State(); x != y {
			t.Fatalf("step %d, op %d: the state is %d and %d bytes", i, op, x, y)
		}
		if i%10 == 0 {
			if x, y := digest(good), digest(tried); x != y {
				t.Fatalf("step %d, op %d: %s and %s", i, op, x, y)
			}
			if h := good.Hash(); h != good.digest() || h != tried.digest() {
				t.Fatalf("step %d, op %d: the hash is out of date", i, op)
			}
			if size := good.reach(); size != good.State() {
				t.Fatalf("step %d, op %d: the state is %d bytes, not %d", i, op, size, good.State())
			}
		}
	}
	if failed < 1000 {
		t.Errorf("only %d runs failed", failed)
	}
}

func TestStateLimit(t *testing.T) {
	source := `
var kept []int
var m = map[int]int{}
var x int
func Grow(n int) { kept = make([]int, n) }
func Fill(n int) { for i := range n { m[i] = i } }
func Size() int { return len(kept)*1000 + len(m) }
func Fail() { x++; panic("no") }
func X() int { return x }`
	in := instance(t, Limits{Gas: 1e6, Memory: 1 << 20, State: 5000}, source)
	ctx := context.Background()
	size := func() int64 {
		res, err := in.Run(ctx, "Size")
		if err != nil {
			t.Fatal(err)
		}
		return res.Values[0].(int64)
	}
	for _, test := range []struct {
		name string
		n    int
		ok   bool
		size int64
	}{{"Grow", 100, true, 100_000}, {"Grow", 1000, false, 100_000}, {"Fill", 50, true, 100_050}, {"Fill", 500, false, 100_050},
		{"Grow", 0, true, 50}, {"Grow", 400, false, 50}, {"Fill", 60, true, 60}} {
		_, err := in.Run(ctx, test.name, test.n)
		if (err == nil) != test.ok || err != nil && !errors.Is(err, ErrState) {
			t.Errorf("%s(%d): %v", test.name, test.n, err)
		}
		if got := size(); got != test.size {
			t.Errorf("%s(%d): got %d, want %d", test.name, test.n, got, test.size)
		}
	}
	if _, err := in.program.NewInstance(nil, Limits{Gas: 1000, Memory: 1000, State: 10}); !errors.Is(err, ErrState) {
		t.Errorf("got %v", err)
	}
	for _, keep := range []bool{false, true} {
		in.limits.KeepFailed = keep
		in.Run(ctx, "Fail")
		if res, err := in.Run(ctx, "X"); err != nil || res.Values[0] != int64(b2u(keep)) {
			t.Errorf("KeepFailed %v: got %v, %v", keep, res, err)
		}
	}
}

func TestStackLimit(t *testing.T) {
	in := instance(t, roomy, `
func deep(n int) int { var a, b, c [250]int; a[n&7] = n; b[n&7] = 1; c[n&7] = b[n&7]; if n == 0 { return 0 }; return deep(n-1) + a[n&7]*c[n&7] }
func Deep(n int) int { return deep(n) }`)
	if _, err := in.Run(context.Background(), "Deep", 900); !errors.Is(err, ErrCallDepth) {
		t.Errorf("got %v", err)
	}
	if res, err := in.Run(context.Background(), "Deep", 100); err != nil || res.Values[0] != int64(5050) {
		t.Errorf("got %v, %v", res, err)
	}
}

// TestHostPanic checks that a bug of the host is not hidden, and leaves the
// instance usable.
func TestHostPanic(t *testing.T) {
	var in *Instance
	in = instance(t, roomy, "import \"game\"\nvar x int\nfunc F() { x++; game.Crash() }\nfunc G() { x++; game.Again() }\nfunc X() int { return x }",
		Package{Path: "game", Source: "package game\nfunc Crash()\nfunc Again()", Funcs: map[string]HostFunc{
			"Crash": func(*Call) error { panic("host bug") },
			"Again": func(c *Call) error { _, err := in.Run(c.Context, "X"); return err },
		}})
	func() {
		defer func() {
			if r := recover(); r != "host bug" {
				t.Errorf("got %v", r)
			}
		}()
		in.Run(context.Background(), "F")
	}()
	if _, err := in.Run(context.Background(), "G"); err == nil || !strings.Contains(err.Error(), "cannot be run by") {
		t.Errorf("got %v", err)
	}
	if res, err := in.Run(context.Background(), "X"); err != nil || res.Values[0] != int64(0) {
		t.Errorf("got %v, %v", res, err)
	}
}
