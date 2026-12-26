package gasvm

import (
	"context"
	"errors"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

var forged = flag.Int("forged", 3000, "how many changed programs TestForged makes of each script")

func fuzzSources(f *testing.F) (sources []string) {
	for _, path := range []string{"internal/golden/golden.go", "internal/golden/lang/lang.go"} {
		source, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}
		sources = append(sources, string(source))
	}
	for _, x := range features {
		sources = append(sources, x.script())
	}
	for _, source := range runAttacks {
		if len(source) < 2000 {
			sources = append(sources, "package bot\n"+source)
		}
	}
	return append(sources, "package bot\n"+stateScript, "package bot\n"+unitScript)
}

// FuzzCompile compiles and runs whatever it gets. Nothing may crash, hang, or
// lead to an error that is our fault.
func FuzzCompile(f *testing.F) {
	for _, s := range fuzzSources(f) {
		f.Add(s)
	}
	env := testEnv(f)
	f.Fuzz(func(t *testing.T, source string) {
		if len(source) < 50_000 {
			tryScript(t, env, source)
		}
	})
}

// tryScript compiles and runs a script, and reports whether it compiles.
func tryScript(t *testing.T, env *Env, source string) bool {
	start := time.Now()
	program, err := env.Compile("bot.go", source)
	if errors.Is(err, ErrInternal) {
		t.Fatalf("%v\n%s", err, source)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("compiling took %v", d)
	}
	if err != nil {
		return false
	}
	loaded := reload(t, env, program)
	limits := Limits{Gas: 50_000, Memory: 1 << 20, State: 1 << 26}
	in, err := loaded.NewInstance(testHost(), limits)
	if errors.Is(err, ErrInternal) {
		t.Fatalf("%v\n%s", err, source)
	}
	if err != nil {
		return true
	}
	other, err := program.NewInstance(testHost(), limits)
	if err != nil {
		t.Fatalf("only the loaded program works: %v\n%s", err, source)
	}
	same := func(after string) {
		if in.Hash() != other.Hash() {
			t.Fatalf("the loaded program has another state after %s\n%s", after, source)
		}
	}
	same("setup")
	for name, e := range loaded.entries {
		args := make([]any, len(e.params))
		for i, kind := range e.params {
			switch {
			case kind == kString:
				args[i] = strings.Repeat("ab", i)
			case kind < kFloat32:
				args[i] = narrow(uint64(i*3+2), kind)
			default:
				args[i] = decode(uint64(i), kind)
			}
		}
		if _, err := in.Run(context.Background(), name, args...); errors.Is(err, ErrInternal) {
			t.Fatalf("%s: %v\n%s", name, err, source)
		}
		other.Run(context.Background(), name, args...)
		same(name)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %v", d)
	}
	return true
}

var mixed = flag.Int("mixed", 5000, "how many scripts TestMixed makes")

// TestMixed swaps parts of the same kind between scripts. Many of the results
// compile, unlike what FuzzCompile makes.
func TestMixed(t *testing.T) {
	env := testEnv(t)
	parts := map[string][]string{}
	kind := func(n ast.Node) string {
		switch n := n.(type) {
		case *ast.BasicLit, *ast.Ident:
			return "name"
		case *ast.CompositeLit, *ast.FuncLit, *ast.CallExpr, *ast.BinaryExpr, *ast.UnaryExpr, *ast.StarExpr, *ast.IndexExpr, *ast.SliceExpr:
			return "expression"
		case *ast.ArrayType, *ast.StructType, *ast.MapType, *ast.FuncType:
			return "type"
		case *ast.BlockStmt:
			return "block"
		case *ast.CaseClause:
			return "case"
		case ast.Stmt:
			return "statement"
		case *ast.GenDecl:
			if n.Tok != token.IMPORT {
				return "declaration"
			}
		}
		return ""
	}
	type piece struct {
		kind     string
		from, to int
	}
	split := func(source string) (list []piece) {
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, "bot.go", source, parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if n != nil && kind(n) != "" {
				list = append(list, piece{kind(n), files.Position(n.Pos()).Offset, files.Position(n.End()).Offset})
			}
			return true
		})
		return list
	}
	var sources []string
	for _, x := range features {
		if !x.missing {
			sources = append(sources, x.script())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(runAttacks)) {
		if len(runAttacks[name]) < 2000 {
			sources = append(sources, "package bot\n"+runAttacks[name])
		}
	}
	sources = append(sources, "package bot\n"+stateScript, "package bot\n"+unitScript)
	for _, path := range []string{"internal/golden/golden.go", "internal/golden/lang/lang.go"} {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, string(source))
	}
	for _, s := range sources {
		for _, p := range split(s) {
			parts[p.kind] = append(parts[p.kind], s[p.from:p.to])
		}
	}
	g := rand.New(rand.NewPCG(uint64(*mixSeed), 1))
	compiled := 0
	for range *mixed {
		source := sources[g.IntN(len(sources))]
		for range 1 + g.IntN(6) {
			list := split(source)
			if len(list) == 0 {
				break
			}
			p := list[g.IntN(len(list))]
			var with string
			if g.IntN(2) == 0 { // from the same script, where names mean something
				var same []piece
				for _, q := range list {
					if q.kind == p.kind {
						same = append(same, q)
					}
				}
				q := same[g.IntN(len(same))]
				with = source[q.from:q.to]
			} else {
				with = parts[p.kind][g.IntN(len(parts[p.kind]))]
			}
			next := source[:p.from] + with + source[p.to:]
			if len(next) > 40_000 {
				break
			}
			// Go on from the last script that compiles.
			if !tryScript(t, env, next) {
				continue
			}
			source = next
			compiled++
		}
		if t.Failed() {
			t.Fatalf("\n%s", source)
		}
	}
	t.Logf("%d scripts compiled", compiled)
	if compiled < *mixed/4 {
		t.Errorf("only %d scripts compiled", compiled)
	}
}

var mixSeed = flag.Int("mixseed", 1, "seed of TestMixed")

// FuzzLoad reads damaged programs whose checksum is right.
func FuzzLoad(f *testing.F) {
	env := testEnv(f)
	for _, s := range fuzzSources(f) {
		if program, err := env.Compile("bot.go", s); err == nil {
			data := program.Save()
			f.Add(data[:len(data)-4])
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := env.load(data)
		if errors.Is(err, ErrInternal) {
			t.Fatal(err)
		}
		if err == nil {
			tryForged(t, p)
		}
	})
}
