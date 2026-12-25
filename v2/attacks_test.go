package gasvm

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

var attack = flag.String("attack", "", "measure one attack")

func rep(n int, f func(i int) string) string {
	var s strings.Builder
	for i := range n {
		s.WriteString(f(i))
	}
	return s.String()
}

// compileAttacks are scripts that make a compiler slow or hungry.
var compileAttacks = map[string]func() string{
	"doubling": func() string {
		return "const a0 = \"xxxxxxxxxxxxxxxx\"\n" + rep(40, func(i int) string { return fmt.Sprintf("const a%d = a%d + a%d\n", i+1, i, i) }) + "func F() int { return len(a40) }"
	},
	"manyLong": func() string {
		return "const a = \"" + strings.Repeat("x", 300_000) + "\"\nfunc F() int { n := 0\n" + rep(20_000, func(i int) string { return fmt.Sprintf("n += len(a + \"%d\")\n", i) }) + "return n }"
	},
	"parens": func() string { return "var x = " + strings.Repeat("(", 90_000) + "1" + strings.Repeat(")", 90_000) },
	"unary":  func() string { return "var y = 1\nvar x = " + strings.Repeat("- ", 90_000) + "y" },
	"sum":    func() string { return "var y = 1\nfunc F() int { return y" + strings.Repeat("+y", 400_000) + "}" },
	"blocks": func() string { return "func F() {" + strings.Repeat("{", 90_000) + strings.Repeat("}", 90_000) + "}" },
	"elses":  func() string { return "func F(x int) {" + strings.Repeat("if x > 1 {} else ", 8_000) + "{} }" },
	"slices": func() string { return "var x " + strings.Repeat("[]", 90_000) + "int" },
	"funcs": func() string {
		return "var x = " + strings.Repeat("func() {_ = ", 9000) + "1" + strings.Repeat("}", 9000)
	},
	"phis": func() string {
		const n = 3000
		return "func F(k int) int {\n" + rep(n, func(i int) string { return fmt.Sprintf("v%d := k\n", i) }) + "for k > 0 {\n" +
			rep(n, func(i int) string { return fmt.Sprintf("v%d++\nif v%d > 7 { continue }\n", i, i) }) + "}\nreturn 0" +
			rep(n, func(i int) string { return fmt.Sprintf("+v%d", i) }) + "}"
	},
	"blocksAndValues": func() string {
		return "func F(k int) int {\n" + rep(35_000, func(i int) string { return fmt.Sprintf("if k > %d { k += k*k }\n", i) }) + "return k }"
	},
	"longBlock": func() string {
		return "func F(k int) int {\n" + rep(60_000, func(i int) string { return "k = k*k+k\n" }) + "return k }"
	},
	"variables": func() string {
		return "func F(k int) int {\nn := 0\n" + rep(10_000, func(i int) string {
			return fmt.Sprintf("a%d := k; b%d := k\nfor k > 0 { a%d, b%d = b%d, a%d; k-- }\nn += a%d\n", i, i, i, i, i, i, i)
		}) + "return n }"
	},
	"manyFuncs": func() string { return rep(40_000, func(i int) string { return fmt.Sprintf("func f%d() {}\n", i) }) },
	"instances": func() string {
		return "import \"slices\"\n" + rep(8000, func(i int) string {
			return fmt.Sprintf("type t%d int\nvar x%d = slices.Contains([]t%d{1}, 2)\n", i, i, i)
		})
	},
	"captures": func() string {
		return "func F() {\n" + rep(300, func(i int) string { return fmt.Sprintf("v%d := 1\n", i) }) + rep(900, func(i int) string { return "func() {\n" }) +
			rep(300, func(i int) string { return fmt.Sprintf("v%d++\n", i) }) + strings.Repeat("}()\n", 900) + "}"
	},
	"bigStructs": func() string {
		return "type t struct { a [3000]int; b [3000]string }\nfunc F(k int) int {\nvar x t\n" + rep(20_000, func(i int) string { return "{ y := x; y.a[1]++; x = y }\n" }) + "return x.a[k] }"
	},
	"fields": func() string {
		return "type t struct {\n" + rep(20_000, func(i int) string { return fmt.Sprintf("f%d int\n", i) }) + "}\nvar x t\nfunc F() int { return 0" + rep(20_000, func(i int) string { return fmt.Sprintf("+x.f%d", i) }) + "}"
	},
	"bigTable": func() string { return "var x = [1 << 22]int{}\nfunc F() int { return x[1] }" },
	"hugeFloat": func() string {
		return "const x = 1e1000000000\nconst y = 1e-1000000000\nvar z = 1e100000000 / 1e99999999"
	},
	"floats": func() string {
		return "const x0 = 1.1\n" + rep(20_000, func(i int) string { return fmt.Sprintf("const x%d = x%d * x%d / 1.3\n", i+1, i, i) }) + "var z = x20000"
	},
	"shifts": func() string {
		return rep(20_000, func(i int) string { return fmt.Sprintf("const x%d = 1 << 500 >> %d\n", i, i%500) })
	},
	"initChain": func() string {
		return "var x0 = 1\n" + rep(20_000, func(i int) string { return fmt.Sprintf("var x%d = x%d + f()\n", i+1, i) }) + "func f() int { return x0 }"
	},
	"initGraph": func() string {
		return rep(5000, func(i int) string {
			return fmt.Sprintf("var x%d = f%d()\nfunc f%d() int { return f%d() }\n", i, i, i, i+1)
		}) + "func f5000() int { return 1 }"
	},
	"cases": func() string {
		return "func F(x string) int { switch x {\n" + rep(40_000, func(i int) string { return fmt.Sprintf("case \"%d\": return 1\n", i) }) + "}; return 0 }"
	},
	"gotos": func() string {
		return "func F(k int) {\n" + rep(20_000, func(i int) string { return fmt.Sprintf("L%d: if k > %d { goto L%d }\n", i, i, (i*7919)%20_000) }) + "}"
	},
	"embedded": func() string {
		return "type t0 struct { x int }\n" + rep(6000, func(i int) string { return fmt.Sprintf("type t%d struct { *t%d }\n", i+1, i) }) + "func F() int { var v t6000; return v.x }"
	},
	// These stay just below the limits.
	"nearPhis": func() string {
		const n = 2200
		return "func F(k int) int {\n" + rep(n, func(i int) string { return fmt.Sprintf("v%d := k\n", i) }) + "for k > 0 {\n" +
			rep(n/2, func(i int) string { return fmt.Sprintf("v%d++\nif v%d > 7 { continue }\n", i, i) }) + "}\nreturn 0" +
			rep(900, func(i int) string { return fmt.Sprintf("+v%d", i) }) + "}"
	},
	"nearBranches": func() string {
		return "func F(k int) int {\n" + rep(7000, func(i int) string { return fmt.Sprintf("if k > %d { k += k*k }\n", i) }) + "return k }"
	},
	"nearCases": func() string {
		return "func F(x string) int { switch x {\n" + rep(3500, func(i int) string { return fmt.Sprintf("case \"%d\": return 1\n", i) }) + "}; return 0 }"
	},
	"nearSwaps": func() string {
		return "func F(k int) int {\nn := 0\n" + rep(700, func(i int) string {
			return fmt.Sprintf("a%d := k; b%d := k\nfor k > 0 { a%d, b%d = b%d, a%d; k-- }\nn += a%d\n", i, i, i, i, i, i, i)
		}) + "return n }"
	},
	"nearSwapAll": func() string { // one loop whose values all change places
		names := func(shift int) string {
			return strings.TrimSuffix(rep(1500, func(i int) string { return fmt.Sprintf("v%d,", (i+shift)%1500) }), ",")
		}
		return "func F(k int) int {\nvar " + names(0) + " int\nfor k > 0 { " + names(0) + " = " + names(1) + "; k-- }\nreturn v1 }"
	},
	"nearSwapStructs": func() string {
		return "type t struct { a [100]int }\nvar g t\nfunc F(k int) int {\nx, y := g, g\n" + rep(1500, func(i int) string { return "if k > 5 { x, y = y, x }\n" }) + "return x.a[1] }"
	},
	"nearText": func() string {
		return "const a = \"" + strings.Repeat("x", 500_000) + "\"\nfunc F() int { n := 0\n" + rep(32, func(i int) string { return fmt.Sprintf("n += len(a + \"%d\")\n", i) }) + "return n }"
	},
	"nearDepth": func() string {
		return rep(50, func(i int) string {
			return "func F" + fmt.Sprint(i) + "(x int) {" + strings.Repeat("if x > 1 {} else ", 900) + "{} }\n"
		})
	},
	"nearCaptures": func() string {
		return rep(20, func(k int) string {
			return fmt.Sprintf("func F%d() {\n", k) + rep(300, func(i int) string { return fmt.Sprintf("v%d := 1\n", i) }) + strings.Repeat("func() {\n", 190) +
				rep(300, func(i int) string { return fmt.Sprintf("v%d++\n", i) }) + strings.Repeat("}()\n", 190) + "}\n"
		})
	},
	"nearTables": func() string {
		return rep(4, func(i int) string { return fmt.Sprintf("var x%d = [1 << 20]int{}\n", i) })
	},
	"nearTypes": func() string {
		return "type t0 struct { x int }\n" + rep(3000, func(i int) string { return fmt.Sprintf("type t%d struct { *t%d }\n", i+1, i) }) + "func F() int { var v t3000; return v.x }"
	},
	"compareLarge": func() string {
		return "type t struct { a [990]string }\nvar x, y t\nfunc F() int { n := 0\n" + rep(2000, func(i int) string { return "if x == y { n++ }\n" }) + "return n }"
	},
	"compareFuncs": func() string {
		return "type t struct { a [990]string }\nvar x, y t\n" + rep(20_000, func(i int) string { return fmt.Sprintf("func f%d() bool { return x == y }\n", i) })
	},
	"sameTypes": func() string {
		big := "struct { " + rep(1000, func(i int) string { return fmt.Sprintf("a%d int; ", i) }) + "}"
		return "var x " + big + "\nvar y " + big + "\nfunc F() {\n" + rep(20_000, func(i int) string { return "x = y\n" }) + "}"
	},
	"mapKeys": func() string {
		return rep(9000, func(i int) string { return fmt.Sprintf("type t%d [900]int\nvar x%d = map[t%d]int{}\n", i, i, i) })
	},
	"diamond": func() string {
		return "type t0 struct { x int }\n" + rep(60, func(i int) string {
			return fmt.Sprintf("type a%d struct { *t%d }\ntype b%d struct { *t%d }\ntype t%d struct { a%d; b%d }\n", i, i, i, i, i+1, i, i)
		}) + "func F() int { var v t60; return v.x }"
	},
}

// TestAttack measures one attack, in a process of its own.
func TestAttack(t *testing.T) {
	if *attack == "" {
		t.Skip()
	}
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	source := "package bot\n" + compileAttacks[*attack]()
	var peak uint64
	go func() {
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapInuse+m.StackInuse)
			if peak > 3<<30 {
				fmt.Printf("%-16s %7d bytes: MORE THAN 3 GB\n", *attack, len(source))
				os.Exit(0)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	time.AfterFunc(20*time.Second, func() {
		fmt.Printf("%-16s %7d bytes: MORE THAN 20 s, %d MB\n", *attack, len(source), peak>>20)
		os.Exit(0)
	})
	start := time.Now()
	_, err = env.Compile("bot.go", source)
	message := fmt.Sprint(err)
	fmt.Printf("%-16s %7d bytes: %6d ms, %5d MB, %.90s\n", *attack, len(source), time.Since(start).Milliseconds(), peak>>20, message)
}

// TestCompileAttacks checks that no script keeps the compiler busy for long.
// Run TestAttack with -attack to see how much memory one takes.
func TestCompileAttacks(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a few seconds")
	}
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for name, source := range compileAttacks {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		_, err := env.Compile("bot.go", "package bot\n"+source())
		runtime.ReadMemStats(&after)
		if errors.Is(err, ErrInternal) {
			t.Errorf("%s: %v", name, err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s took %v", name, d)
		}
		if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 1500 {
			t.Errorf("%s allocated %d MB", name, mb)
		}
	}
}
