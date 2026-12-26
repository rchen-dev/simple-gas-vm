package gasvm

import (
	"context"
	"flag"
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"os"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write LANGUAGE.md")

func (f feature) script() string {
	result := " int"
	if f.missing {
		result = ""
	}
	var imports string
	for _, name := range []string{"slices", "strings"} {
		if strings.Contains(f.example, name+".") {
			imports += fmt.Sprintf("import %q\n", name)
		}
	}
	return "package bot\n" + imports + f.decls + "\nfunc F()" + result + " {\n" + f.example + "\n}\n"
}

// TestFeatures runs the example of every feature that scripts have, and checks
// the message for every one that they do not.
func TestFeatures(t *testing.T) {
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range features {
		t.Run(f.name, func(t *testing.T) {
			program, err := env.Compile("bot.go", f.script())
			if f.missing {
				if err == nil || !strings.HasSuffix(err.Error(), ": "+missing(f.name)) {
					t.Fatalf("got %v, want %q", err, missing(f.name))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			in, err := program.NewInstance(nil, roomy)
			if err != nil {
				t.Fatal(err)
			}
			res, err := in.Run(context.Background(), "F")
			if err != nil || fmt.Sprint(res.Values) != fmt.Sprintf("[%v]", f.want) {
				t.Fatalf("got %v, %v, want %v", res.Values, err, f.want)
			}
		})
	}
}

// TestFeaturesAreComplete looks for parts of Go that the table forgets. It
// fails when a new version of Go or go/ssa adds something.
func TestFeaturesAreComplete(t *testing.T) {
	known := map[string]string{}
	for _, f := range features {
		for _, word := range strings.Fields(f.covers) {
			if known[word] != "" {
				t.Errorf("%s is in %q and in %q", word, known[word], f.name)
			}
			known[word] = f.name
		}
	}
	used := map[string]bool{}
	need := func(word, what string) {
		used[word] = true
		if known[word] == "" {
			t.Errorf("no feature covers the %s %s", what, word)
		}
	}
	for tok := token.BREAK; tok <= token.VAR; tok++ {
		need(tok.String(), "keyword")
	}
	for _, name := range types.Universe.Names() {
		need(name, "predeclared name")
	}
	source := importer.ForCompiler(token.NewFileSet(), "source", nil)
	implementers := func(path, iface string) {
		pkg, err := source.Import(path)
		if err != nil {
			t.Fatal(err)
		}
		want := pkg.Scope().Lookup(iface).Type().Underlying().(*types.Interface)
		for _, name := range pkg.Scope().Names() {
			obj, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok || !obj.Exported() || types.IsInterface(obj.Type()) || !types.Implements(types.NewPointer(obj.Type()), want) {
				continue
			}
			need(name, path+" type")
		}
	}
	implementers("go/ast", "Node")
	implementers("golang.org/x/tools/go/ssa", "Instruction")
	for word, name := range known {
		if !used[word] {
			t.Errorf("%q covers %s, which does not exist", name, word)
		}
	}
}

// languagePage writes the page that tells script authors what they can use.
func languagePage(t *testing.T) string {
	var s strings.Builder
	s.WriteString(`# Script language
<!-- Generated from features.go by go test -run LanguagePage -update. -->

**Scripts are Go.** If it compiles in Go and is not listed here, it works here.

` + "```go\n" + exampleScript + "```\n" + `
## Not available

| Missing | Use instead |
| --- | --- |
`)
	for _, f := range features {
		if f.missing {
			fmt.Fprintf(&s, "| %s | %s |\n", strings.ToUpper(f.name[:1])+f.name[1:], f.instead)
		}
	}
	s.WriteString("\n## Packages, and what they have\n\n")
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	var short []string
	for _, path := range []string{"cmp", "gas", "nn", "strconv", "math", "slices", "strings"} {
		var names []string
		constants := false
		for _, name := range env.pkgs[path].Scope().Names() {
			if !token.IsExported(name) {
				continue
			}
			switch obj := env.pkgs[path].Scope().Lookup(name).(type) {
			case *types.Func:
				if path == "gas" || path == "nn" { // not in Go, so nobody knows them
					name += strings.ReplaceAll(strings.TrimPrefix(types.TypeString(obj.Type(), nil), "func"), " []float32, ", ", ")
				}
				names = append(names, "`"+name+"`")
			case *types.Const:
				constants = true
			}
		}
		list := strings.Join(names, ", ")
		if constants {
			list += ", and the usual constants"
		}
		if len(names) < 3 {
			short = append(short, fmt.Sprintf("`%s`: %s", path, list))
			continue
		}
		fmt.Fprintf(&s, "- `%s`: %s\n", path, list)
	}
	fmt.Fprintf(&s, "- %s. ", strings.Join(short, "; "))
	s.WriteString("`gas.Left` returns the gas that is left. `gas.Log` sends text to the game, which decides where it appears, if at all. " +
		"`nn.Dense` sets each `out[o]` to `b[o]` plus the sum of `w[o*len(in)+i]*in[i]`.\n")
	s.WriteString(`
## Different from normal Go

- Maps iterate in the order in which keys were added.
- Package variables last between runs, and the game limits their size. If a run fails, their changes are undone, unless the game says otherwise.
- Slices that the game returns are copies.
- ` + "`panic`" + ` takes a string. It ends the run, and so does going over the limit of gas, memory or call depth.
- Converting a float that does not fit an integer gives the nearest one that does, and 0 for NaN.
- ` + "`slices.SortFunc`" + ` keeps the order of equal elements.
- A simple operation costs 1 gas. Allocating, copying and text cost more the bigger they are. Constants, and variables with constant elements such as weights, are free. A ` + "`switch`" + ` on constants costs the same whichever case matches.
`)
	return s.String()
}

const exampleScript = `package bot

import (
	"game"
	"slices"
)

var seen = map[int]int{} // kept between runs

func Decide() {
	units := game.Enemies()
	slices.SortFunc(units, func(a, b game.Unit) int { return a.HP - b.HP })
	for _, u := range units {
		if seen[u.ID]++; seen[u.ID] > 5 || u.HP < 20 {
			game.Attack(u.ID)
			return
		}
	}
	game.Wait()
}
`

type exampleUnit struct{ ID, HP int }

type example struct {
	units  []exampleUnit
	orders []string
}

func (e *example) Enemies() []exampleUnit { return e.units }
func (e *example) Attack(id int)          { e.orders = append(e.orders, fmt.Sprint("attack ", id)) }
func (e *example) Wait()                  { e.orders = append(e.orders, "wait") }

func TestLanguagePage(t *testing.T) {
	page := languagePage(t)
	if n := strings.Count(page, "\n"); n >= 60 {
		t.Errorf("the page has %d lines", n)
	}
	if *update {
		if err := os.WriteFile("LANGUAGE.md", []byte(page), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	file, err := os.ReadFile("LANGUAGE.md")
	if err != nil || strings.ReplaceAll(string(file), "\r\n", "\n") != page {
		t.Errorf("LANGUAGE.md is out of date: run go test -run LanguagePage -update (%v)", err)
	}

	host := &example{units: []exampleUnit{{1, 50}, {2, 30}, {3, 90}}}
	in := hosted(t, "package game\ntype Unit struct{ ID, HP int }\nfunc Enemies() []Unit\nfunc Attack(id int)\nfunc Wait()",
		host, roomy, strings.TrimPrefix(exampleScript, "package bot\n"))
	for range 6 {
		if _, err := in.Run(context.Background(), "Decide"); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(host.orders, ", "); got != "wait, wait, wait, wait, wait, attack 2" {
		t.Errorf("got %s", got)
	}
}
