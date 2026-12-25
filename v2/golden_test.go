package gasvm

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rchen-dev/simple-gas-vm/v2/internal/golden"
	"github.com/rchen-dev/simple-gas-vm/v2/internal/golden/lang"
)

var roomy = Limits{Gas: 1 << 40, Memory: 1 << 30}

func compileFile(t testing.TB, path string) *Program {
	t.Helper()
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	program, err := env.Compile(filepath.Base(path), string(source))
	if err != nil {
		t.Fatal(err)
	}
	reload(t, env, program)
	return program
}

func TestGolden(t *testing.T) {
	compareWithGo(t, "internal/golden/golden.go", map[string]any{
		"Arithmetic": golden.Arithmetic, "Narrow": golden.Narrow, "Divide": golden.Divide, "Shift": golden.Shift,
		"Compare": golden.Compare, "Floats": golden.Floats, "Fib": golden.Fib, "Recursive": golden.Recursive,
		"Rotate": golden.Rotate, "Arrays": golden.Arrays, "Grid": golden.Grid, "Structs": golden.Structs,
		"Slices": golden.Slices, "Sort": golden.Sort, "Switch": golden.Switch, "Labels": golden.Labels,
		"Functions": golden.Functions, "Builtins": golden.Builtins, "State": golden.State, "Tree": golden.Tree,
	})
}

func TestGoldenLanguage(t *testing.T) {
	compareWithGo(t, "internal/golden/lang/lang.go", map[string]any{
		"Strings": lang.Strings, "Convert": lang.Convert, "Maps": lang.Maps, "Keys": lang.Keys, "Grow": lang.Grow,
		"Closures": lang.Closures, "Methods": lang.Methods, "State": lang.State, "Tables": lang.Tables, "Choose": lang.Choose,
		"Chain": lang.Chain, "Late": lang.Late,
		"Sorting": lang.Sorting, "Slices": lang.Slices, "Text": lang.Text, "Exact": lang.Exact,
	})
}

// compareWithGo runs the functions of a script here and as normal Go.
func compareWithGo(t *testing.T, path string, functions map[string]any) {
	program := compileFile(t, path)
	in, err := program.NewInstance(nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := reload(t, env, program).NewInstance(nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	inputs := [][2]int{{0, 0}, {1, 0}, {0, 1}, {-1, 1}, {5, 5}, {7, -3}, {127, 128}, {-128, 255},
		{math.MaxInt32, 2}, {math.MinInt32, -1}, {math.MaxInt64, 3}, {math.MinInt64, -1}}
	random := rand.New(rand.NewPCG(1, 2))
	for range 300 {
		inputs = append(inputs, [2]int{int(random.Int64()) >> random.IntN(64), int(random.Int64()) >> random.IntN(64)})
	}
	if len(functions) != len(program.entries) {
		t.Errorf("%d functions are tested, the script has %d", len(functions), len(program.entries))
	}
	for name, fn := range functions {
		t.Run(name, func(t *testing.T) {
			for _, x := range inputs {
				got, err := in.Run(context.Background(), name, x[0], x[1])
				if err != nil {
					t.Fatalf("%v: %v", x, err)
				}
				var want any
				switch fn := fn.(type) {
				case func(int, int) int:
					want = int64(fn(x[0], x[1]))
				case func(int, int) string:
					want = fn(x[0], x[1])
				case func(int, int) float64:
					want = fn(x[0], x[1])
				}
				if fmt.Sprint(got.Values[0]) != fmt.Sprint(want) {
					t.Fatalf("%v: got %.500v, Go gives %.500v", x, got.Values[0], want)
				}
				if again, err := loaded.Run(context.Background(), name, x[0], x[1]); err != nil || fmt.Sprint(again) != fmt.Sprint(got) {
					t.Fatalf("%v: got %.500v, %v after loading, not %.500v", x, again, err, got)
				}
			}
		})
	}
}

// generator writes random functions, to find mistakes in how values share
// slots. Loops are bounded, and every operation is defined for all inputs.
type generator struct {
	*rand.Rand
	strings.Builder
	vars  int
	loops int
	// captures says that closures may change the variables, which moves them
	// out of the frame.
	captures bool
}

func (g *generator) expr(depth int) string {
	if depth == 0 || g.IntN(4) == 0 {
		switch g.IntN(6) {
		case 0:
			return fmt.Sprintf("(%d)", g.IntN(20)-5)
		case 1:
			return fmt.Sprintf("h[%s&7]", g.variable())
		case 2:
			return fmt.Sprintf("s[%s&3].%c", g.variable(), "xy"[g.IntN(2)])
		case 3:
			return fmt.Sprintf("p.%c", "xy"[g.IntN(2)])
		}
		return g.variable()
	}
	switch g.IntN(12) {
	case 0:
		return "m[" + g.expr(0) + "&7]"
	case 1:
		return "len(t)"
	case 2:
		return "call(func(k int) int { return k + " + g.expr(0) + " }, " + g.expr(0) + ")"
	}
	op := []string{"+", "-", "*", "&", "|", "^", "&^"}[g.IntN(7)]
	return "(" + g.expr(depth-1) + op + g.expr(depth-1) + ")"
}

func (g *generator) variable() string { return fmt.Sprintf("v%d", g.IntN(g.vars)) }

func (g *generator) condition() string {
	op := []string{"<", "<=", ">", ">=", "==", "!="}[g.IntN(6)]
	c := g.expr(1) + op + g.expr(1)
	switch g.IntN(5) {
	case 0:
		return c + " && " + g.variable() + ">" + g.variable()
	case 1:
		return c + " || " + g.variable() + "&1==0"
	}
	return c
}

func (g *generator) block(depth int, inLoop bool) {
	for range 1 + g.IntN(5) {
		switch k := g.IntN(19); {
		case k < 4:
			fmt.Fprintf(g, "%s = %s\n", g.variable(), g.expr(2))
		case k == 4:
			a, b, c := g.variable(), g.variable(), g.variable()
			if a != b && b != c && a != c {
				fmt.Fprintf(g, "%s, %s, %s = %s, %s, %s\n", a, b, c, b, c, a)
			}
		case k == 5:
			fmt.Fprintf(g, "h[%s&7] = %s\n", g.variable(), g.expr(1))
		case k == 6:
			fmt.Fprintf(g, "p.x, p.y = p.y, %s\n", g.expr(1))
		case k == 7:
			fmt.Fprintf(g, "s[%s&3] = p\np = s[%s&3]\n", g.variable(), g.variable())
		case k == 8:
			fmt.Fprintf(g, "p = swap(s[%s&3], %s)\n", g.variable(), g.variable())
		case k == 9:
			fmt.Fprintf(g, "s = append(s, pt{%s, %s})\n", g.variable(), g.expr(1))
		case k == 14:
			fmt.Fprintf(g, "m[%s&7] += %s\n", g.variable(), g.expr(1))
		case k == 15:
			fmt.Fprintf(g, "t = t[len(t)/2:] + word(%s)\n", g.variable())
		case k == 16:
			fmt.Fprintf(g, "delete(m, %s&7)\nif t > word(%s) { %s++ }\n", g.variable(), g.variable(), g.variable())
		case k == 17 && g.captures:
			fmt.Fprintf(g, "func() { %s = %s }()\n", g.variable(), g.expr(1))
		case k == 18 && depth > 0:
			fmt.Fprintf(g, "switch %s&%d {\n", g.variable(), []int{7, 1023}[g.IntN(2)])
			for c := range 3 + g.IntN(3) {
				fmt.Fprintf(g, "case %d, %d:\n", c*2, 100*c+101)
				if g.IntN(4) > 0 {
					g.block(depth-1, false)
				} else {
					g.WriteString("fallthrough\n")
				}
			}
			g.WriteString("default:\n")
			g.block(0, false)
			g.WriteString("}\n")
		case k == 10 && inLoop:
			fmt.Fprintf(g, "if %s { %s }\n", g.condition(), []string{"break", "continue"}[g.IntN(2)])
		case depth == 0:
		case k <= 11:
			fmt.Fprintf(g, "if %s {\n", g.condition())
			g.block(depth-1, inLoop)
			if g.IntN(2) == 0 {
				g.WriteString("} else {\n")
				g.block(depth-1, inLoop)
			}
			g.WriteString("}\n")
		default:
			g.loops++
			fmt.Fprintf(g, "for i%d := 0; i%d < %d; i%d++ {\nv0 += i%d\n", g.loops, g.loops, 1+g.IntN(6), g.loops, g.loops)
			g.block(depth-1, true)
			g.WriteString("}\n")
		}
	}
}

// TestRandomPrograms compares random functions with the output of go run.
func TestRandomPrograms(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the Go toolchain")
	}
	const count = 400
	g := &generator{Rand: rand.New(rand.NewPCG(3, 4)), vars: 5}
	g.WriteString("package main\ntype pt struct{ x, y int }\nfunc swap(p pt, d int) pt { return pt{p.y, p.x + d} }\n" +
		"func call(f func(int) int, x int) int { return f(x) }\nfunc word(x int) string { return [4]string{\"a\", \"\", \"xyz\", \"b\"}[x&3] }\n")
	for i := range count {
		fmt.Fprintf(g, "func F%d(v0, v1 int) int {\nv2, v3, v4 := 1, v0, v1\nvar h [8]int\nvar p pt\ns := make([]pt, 4)\n", i)
		g.WriteString("m := map[int]int{3: v0}\nt := \"start\"\n")
		g.captures = i%4 == 0
		g.block(3, false)
		g.WriteString("n := len(s)\nfor _, v := range h { n = n*3 + v }\nfor _, q := range s { n = n*3 + q.x - q.y }\nfor k, v := range m { n += k * v }\nfor i := range t { n = n*3 + int(t[i]) }\nreturn n + v0 + 3*v1 + 5*v2 + 7*v3 + 11*v4 + p.x + 13*p.y\n}\n")
	}
	script := g.String()
	inputs := [][2]int{{0, 0}, {3, -4}, {1000, 17}, {-99, 12345}}
	var main strings.Builder
	main.WriteString("package main\nfunc main() {\n")
	for i := range count {
		for _, x := range inputs {
			fmt.Fprintf(&main, "println(F%d(%d, %d))\n", i, x[0], x[1])
		}
	}
	main.WriteString("}\n")
	dir := t.TempDir()
	for name, text := range map[string]string{"script.go": script, "main.go": main.String(), "go.mod": "module random\ngo 1.24\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%.2000s", err, output)
	}
	want := strings.Fields(string(output))

	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	in, err := reload(t, env, compileFile(t, filepath.Join(dir, "script.go"))).NewInstance(nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	for i := range count {
		for j, x := range inputs {
			got, err := in.Run(context.Background(), fmt.Sprintf("F%d", i), x[0], x[1])
			if err != nil {
				t.Errorf("F%d%v: %v", i, x, err)
				failed++
				break
			}
			if fmt.Sprint(got.Values[0]) != want[i*len(inputs)+j] {
				from := strings.Index(script, fmt.Sprintf("func F%d(", i))
				t.Errorf("F%d%v: got %v, Go gives %s\n%.1500s", i, x, got.Values[0], want[i*len(inputs)+j], script[from:])
				failed++
				break
			}
		}
		if failed > 2 {
			t.FailNow()
		}
	}
}
