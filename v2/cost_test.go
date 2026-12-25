package gasvm

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// runAttacks are scripts that try to get much work for little gas. Each runs
// until its gas is gone.
var runAttacks = map[string]string{
	"swapStructs":  "type t struct { a [3000]int }\nfunc F(k int) int { var x, y t; for i := 0; ; i++ { x, y = y, x; if i < 0 { return x.a[k] + y.a[k] } } }",
	"phiStructs":   "type t struct { a [3000]int }\nvar g, h t\nfunc F(k int) int { x, y := g, h; for i := 0; ; i++ { z := x; x = y; y = z; if i < 0 { return x.a[k] + y.a[k] } } }",
	"zeroStruct":   "type t struct { a [3000]int }\nvar g t\nfunc F(k int) int { x := g; for i := 0; ; i++ { if i&1 == 0 { x = t{} } else { x = g }; if i < 0 { return x.a[k] } } }",
	"manyConsts":   "func f(k int) int { if k >= 0 { return k }; s := \"\"\n" + rep(4000, func(i int) string { return fmt.Sprintf("k += k ^ %d\ns += \"%d\"\n", i*3+1000, i) }) + "return k + len(s) }\nfunc F(k int) int { for { f(k) } }",
	"bigArgs":      "type t struct { a [3000]int }\nvar g t\nfunc f(x t) int { return x.a[1] }\nfunc F(k int) int { for { f(g) } }",
	"bigResults":   "type t struct { a [3000]int }\nvar g t\nfunc f() t { return g }\nfunc F(k int) int { for { f() } }",
	"bigLocals":    "func f(k int) int { var a [30000]int; a[k&7] = 1; return a[1] }\nfunc F(k int) int { for { f(k) } }",
	"calls":        "func f() {}\nfunc F(k int) int { for { f() } }",
	"recursion":    "func f(k int) int { if k == 0 { return 0 }; return f(k-1) + 1 }\nfunc F(k int) int { for { f(900) } }",
	"compare":      "var a, b [900]int\nfunc F(k int) int { for { if a != b { return 1 } } }",
	"compareText":  "func F(k int) int { s := string(make([]byte, 100000)); t := string(make([]byte, 100000)); for { if s != t { return 1 } } }",
	"concat":       "func F(k int) int { s := string(make([]byte, 100000)); for { _ = s + \"a\" } }",
	"toBytes":      "func F(k int) int { s := string(make([]byte, 100000)); for { _ = []byte(s) } }",
	"toRunes":      "func F(k int) int { s := string(make([]byte, 100000)); for { _ = []rune(s) } }",
	"fromRunes":    "func F(k int) int { s := make([]rune, 100000); for { _ = string(s) } }",
	"make":         "func F(k int) int { for { _ = make([]int, 100000) } }",
	"makeSmall":    "func F(k int) int { for { _ = make([]int, k&7) } }",
	"makeMaps":     "func F(k int) int { for { m := map[int]int{}; m[1] = 2 } }",
	"makePointers": "func F(k int) int { for { _ = make([]*int, 100000) } }",
	"append":       "func F(k int) int { s := make([]int, 99990); for { _ = append(s, 1) } }",
	"appendMany":   "func F(k int) int { s := make([]int, 99990); for { _ = append(s, s...) } }",
	"copy":         "func F(k int) int { s := make([]int, 99990); for { copy(s, s[1:]) } }",
	"clear":        "func F(k int) int { s := make([]int, 99990); for { clear(s) } }",
	"clearMap":     "func F(k int) int { m := map[int]int{}; for i := range 10000 { m[i] = i }; for { clear(m); m[1] = 1 } }",
	"mapDrain":     "func F(k int) int { m := map[int]int{}; for i := range 10000 { m[i] = i }; for { for k := range m { delete(m, k); m[k] = 1; break } } }",
	"mapGrow":      "func F(k int) int { for { m := map[int]int{}; for i := range 1000 { m[i] = i } } }",
	"mapBigKeys":   "func F(k int) int { m := map[[900]int]int{}; var a [900]int; m[a] = 1; for { m[a]++ } }",
	"mapTextKeys":  "func F(k int) int { m := map[string]int{}; s := string(make([]byte, 100000)); for { m[s]++ } }",
	"mapManyText":  "func F(k int) int { m := map[[300]string]int{}; var a [300]string; for { m[a]++ } }",
	"mapBigValues": "func F(k int) int { m := map[int][3000]int{}; var a [3000]int; for { m[1] = a } }",
	"closures":     "func F(k int) int { for { f := func() int { return k }; k = f() } }",
	"rangeText":    "func F(k int) int { s := string(make([]byte, 100000)); n := 0; for { for _, c := range s { n += int(c) } } }",
	"sortFunc":     "import \"slices\"\nfunc F(k int) int { s := make([]int, 10000); for { slices.SortFunc(s, func(a, b int) int { return b - a }) } }",
	"split":        "import \"strings\"\nfunc F(k int) int { s := string(make([]byte, 10000)); for { strings.Split(s, \"\") } }",
	"index":        "import \"strings\"\nfunc F(k int) int { s := string(make([]byte, 10000)); t := string(make([]byte, 5000)) + \"a\"; for { strings.Index(s, t) } }",
	"pow":          "import \"math\"\nfunc F(k int) int { x := 1.1; for { x = math.Pow(x, 1.0000001) } }",
	"mod":          "import \"math\"\nfunc F(k int) int { x := 1.1e300; for { x = math.Mod(1.1e300, x*0 + 3e-300) } }",
	"sin":          "import \"math\"\nfunc F(k int) int { x := 1.1e300; for { math.Sin(x) } }",
	"divide":       "func F(k int) int { for { k = 1<<62 / (k | 1) } }",
	"dense":        "import \"nn\"\nfunc F(k int) int { w := make([]float32, 65536); x := make([]float32, 256); y := make([]float32, 256); b := make([]float32, 256); for { nn.Dense(y, w, b, x) } }",
	"denseEmpty":   "import \"nn\"\nfunc F(k int) int { y := make([]float32, 65536); b := make([]float32, 65536); for { nn.Dense(y, nil, b, nil) } }",
	"readTable":    "var a [1 << 20]int\nfunc F(k int) int { for { k = a[(k*7919+1)&(1<<20-1)] + k + 1 } }",
}

// TestCosts checks that no gas is worth much more time than usual.
func TestCosts(t *testing.T) {
	const gas = 100_000
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for name, source := range runAttacks {
		program, err := env.Compile("bot.go", "package bot\n"+source)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		in, err := program.NewInstance(nil, Limits{Gas: gas, Memory: 1 << 30})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		best := time.Hour
		var res Result
		for range 3 {
			start := time.Now()
			res, err = in.Run(context.Background(), "F", 1)
			best = min(best, time.Since(start))
		}
		perGas := float64(best.Nanoseconds()) / float64(res.GasUsed)
		t.Logf("%-13s %7.1f ns per gas, %8d gas, %5d MB, %v", name, perGas, res.GasUsed, res.MemoryUsed>>20, err)
		if perGas > 100 && best > time.Millisecond {
			t.Errorf("%s gets %.0f ns for each gas", name, perGas)
		}
	}
}
