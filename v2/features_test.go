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
	s.WriteString("| Other packages | The ones below |\n\n## Packages\n\n| Package | What it has |\n| --- | --- |\n")
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"cmp", "gas", "math", "nn", "slices", "strconv", "strings"} {
		var names []string
		constants := false
		for _, name := range env.pkgs[path].Scope().Names() {
			if !token.IsExported(name) {
				continue
			}
			switch env.pkgs[path].Scope().Lookup(name).(type) {
			case *types.Func:
				names = append(names, "`"+name+"`")
			case *types.Const:
				constants = true
			}
		}
		list := strings.Join(names, ", ")
		if constants {
			list += ", and the usual constants"
		}
		fmt.Fprintf(&s, "| `%s` | %s |\n", path, list)
	}
	s.WriteString(`
## Different from normal Go

- Maps iterate in the order in which keys were added.
- Package variables last between runs. If a run fails, their changes are undone.
- The game limits how much they may hold.
- ` + "`panic`" + ` takes a string.
- Converting a float that does not fit an integer gives the nearest one that does, and 0 for NaN.
- ` + "`slices.SortFunc`" + ` keeps the order of equal elements.
- Going over the limit of gas, memory or call depth ends the run.

## Cost

A simple operation costs 1 gas. Constants, and variables with constant elements such as weights, are free. A ` + "`switch`" + ` on constants costs the same whichever case matches, and so does an ` + "`if`" + ` chain that compares one value with constants. Allocating, copying and text cost more the bigger they are. ` + "`gas.Left()`" + ` tells what remains.
`)
	return s.String()
}

const exampleScript = `package bot

import (
	"slices"

	"game"
)

var visits = map[int]int{} // kept between runs

func Decide() {
	ids := make([]int, game.Enemies())
	for i := range ids {
		ids[i] = i
	}
	slices.SortFunc(ids, func(a, b int) int { return game.HP(a) - game.HP(b) })
	visits[ids[0]]++
	switch {
	case game.HP(ids[0]) < 20, visits[ids[0]] > 5:
		game.Attack(ids[0])
	default:
		game.Wait()
	}
}
`

func TestLanguagePage(t *testing.T) {
	page := languagePage(t)
	if n := strings.Count(page, "\n"); n > 75 {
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

	var orders []string
	hp := []int64{50, 30, 90}
	in := instance(t, roomy, strings.TrimPrefix(exampleScript, "package bot\n"), Package{Path: "game",
		Source: "package game\nfunc Enemies() int\nfunc HP(i int) int\nfunc Attack(i int)\nfunc Wait()", Funcs: map[string]HostFunc{
			"Enemies": func(c *Call) error { c.SetInt(0, int64(len(hp))); return nil },
			"HP":      func(c *Call) error { c.SetInt(0, hp[c.Int(0)]); return nil },
			"Attack":  func(c *Call) error { orders = append(orders, fmt.Sprint("attack ", c.Int(0))); return nil },
			"Wait":    func(*Call) error { orders = append(orders, "wait"); return nil },
		}})
	for range 6 {
		if _, err := in.Run(context.Background(), "Decide"); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(orders, ", "); got != "wait, wait, wait, wait, wait, attack 1" {
		t.Errorf("got %s", got)
	}
}
