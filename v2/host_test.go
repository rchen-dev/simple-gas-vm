package gasvm

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type kindOfUnit int8

type pos struct{ X, Y int32 }

type unit struct {
	ID   int
	Kind kindOfUnit
	At   pos
	Name string
	Tags [2]uint16
	Path []pos
	Ok   bool
	F    float32
	G    float64
	B    byte
	U    uint
	N    uint32
	S    int16
	L    int64
	M    uint64
}

const unitAPI = `// Package game is a test.
package game

import "math"

type Kind int8

const (
	Scout Kind = iota
	Tank
)

type Pos struct{ X, Y int32 }

// Dist is a method that runs as part of the script.
func (p Pos) Dist(q Pos) float64 { return math.Hypot(float64(p.X-q.X), float64(p.Y-q.Y)) }

type Unit struct {
	ID   int
	Kind Kind
	At   Pos
	Name string
	Tags [2]uint16
	Path []Pos
	Ok   bool
	F    float32
	G    float64
	B    byte
	U    uint
	N    uint32
	S    int16
	L    int64
	M    uint64
}

// Costs is data.
var Costs = [...]int{Tank: 7}

var Weights = []float32{1, 2}

// Table needs code to set up.
var Table = []int{0, Costs[1], 4}[:]
`

type bot struct {
	units []unit
	got   []unit
	log   []string
}

func (b *bot) Units() []unit          { return b.units }
func (b *bot) Send(u []unit) int      { b.got = u; return len(u) }
func (b *bot) One(u unit, k int) unit { u.ID += k; return u }
func (b *bot) HP(id int) int          { return id * 10 }
func (b *bot) Far(c *Call, n int) (int, error) {
	if err := c.Charge(int64(n)); err != nil {
		return 0, err
	}
	if n == 13 {
		return 0, errBad
	}
	return n + 1, nil
}
func (b *bot) Say(words ...string)            { b.log = append(b.log, strings.Join(words, " ")) }
func (b *bot) Two() (string, float64)         { return "two", 2.5 }
func (b *bot) Grid(g [2][3]int8) [2][3]int8   { g[1][2]++; return g }
func (b *bot) Nested(x [][]string) [][]string { return append(x, []string{}, nil) }
func (b *bot) Stop(c *Call) error             { return errBad }

var errBad = errors.New("bad")

const unitFuncs = `
func Units() []Unit
func Send(u []Unit) int
func One(u Unit, k int) Unit
//gas:3
func HP(id int) int { panic("host") }
//gas:2
func Far(n int) int
func Say(words ...string)
func Two() (string, float64)
func Grid(g [2][3]int8) [2][3]int8
func Nested(x [][]string) [][]string
func Stop()
`

func hosted[H any](t *testing.T, api string, host H, limits Limits, script string, options ...Option) *Instance {
	t.Helper()
	env, err := NewEnv[H](api, options...)
	if err != nil {
		t.Fatal(err)
	}
	program, err := env.Compile("bot.go", "package bot\n"+script)
	if err != nil {
		t.Fatal(err)
	}
	in, err := reload(t, env, program).NewInstance(host, limits)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

var manyUnits = []unit{
	{},
	{-5, 1, pos{-1, 1 << 30}, "héllo", [2]uint16{1, 65535}, []pos{{1, 2}, {-3, 4}}, true, 1.5, -2.25, 255, 1 << 63, 1 << 31, -32768, -1 << 63, 1<<64 - 1},
	{ID: 3, Path: []pos{}},
}

const unitScript = `
import ("game"; "nn")
var kept []game.Unit
func All() int { kept = game.Units(); return game.Send(kept) }
func Again() int { return game.Send(kept) }
func One() int { u := game.One(game.Units()[1], 7); kept = append(kept[:0], u); return game.Send(kept) }
func Copy() bool { a := game.Units(); a[1].Path[0].X = 99; b := game.Units(); return b[1].Path[0].X == 1 && a[1].Path[0].X == 99 }
func HP() int { n := 0; for i := range 10 { n += game.HP(i) }; f := game.HP; return n + f(1) }
func Far(n int) int { return game.Far(n) }
func Say() { game.Say("a", "b"); game.Say(); game.Say([]string{"c"}...) }
func Two() (string, float64) { return game.Two() }
func Grid() int { g := game.Grid([2][3]int8{{1, 2, 3}, {4, 5, 127}}); return int(g[1][2]) + int(g[0][1]) }
func Nested() int { x := game.Nested([][]string{{"q", "rs"}, nil}); if x[1] != nil || x[2] == nil || x[3] != nil { return -1 }; return len(x)*100 + len(x[0][1]) }
func Stop() { game.Stop() }
func Data() float64 { game.Costs[0]++; return float64(game.Costs[0] + game.Costs[game.Tank] + game.Table[1]) + game.Pos{3, 0}.Dist(game.Pos{0, 4}) }
func Net() float32 { var out [1]float32; nn.Dense(out[:], game.Weights, game.Weights[:1], []float32{1, 1}); return out[0] }
`

// testEnv has a game with every type that can cross. Its host is testHost().
func testEnv(t testing.TB) *Env {
	env, err := NewEnv[*bot](unitAPI+unitFuncs, F0("Units", (*bot).Units), F1("Send", (*bot).Send), F2("One", (*bot).One))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func testHost() *bot { return &bot{units: manyUnits} }

func TestValuesCross(t *testing.T) {
	api := unitAPI + unitFuncs
	adapters := map[string][]Option{
		"reflect": nil,
		"adapters": {F0("Units", (*bot).Units), F1("Send", (*bot).Send), F2("One", (*bot).One), F1("Grid", (*bot).Grid),
			F1("Nested", (*bot).Nested), P1("Say", func(b *bot, w []string) {}), F1("Stop", (*bot).Stop)},
	}
	var gas map[string]int64
	for name, options := range adapters {
		t.Run(name, func(t *testing.T) {
			if name == "adapters" { // a variadic method has a type of its own
				if _, err := NewEnv[*bot](api, options...); err == nil || !strings.Contains(err.Error(), "adapter for Say") {
					t.Errorf("got %v", err)
				}
				options = slices.Delete(options, 5, 6)
			}
			b := &bot{units: manyUnits}
			in := hosted(t, api, b, roomy, unitScript, options...)
			var weights string
			in.Dense = func(d DenseCall) { weights = d.Weights + " " + d.Biases }
			used := map[string]int64{}
			run := func(want string, name string, args ...any) {
				t.Helper()
				res, err := in.Run(context.Background(), name, args...)
				if err != nil || fmt.Sprint(res.Values) != want {
					t.Errorf("%s: got %v, %v, want %s", name, res.Values, err, want)
				}
				used[name] = res.GasUsed
			}
			run("[3]", "All")
			if !reflect.DeepEqual(b.got, manyUnits) {
				t.Errorf("got %+v, want %+v", b.got, manyUnits)
			}
			b.got = nil
			run("[3]", "Again")
			if !reflect.DeepEqual(b.got, manyUnits) {
				t.Errorf("after a run, got %+v, want %+v", b.got, manyUnits)
			}
			run("[1]", "One")
			want := manyUnits[1]
			want.ID += 7
			if !reflect.DeepEqual(b.got, []unit{want}) {
				t.Errorf("got %+v, want %+v", b.got, want)
			}
			run("[true]", "Copy")
			run("[460]", "HP")
			run("[6]", "Far", 5)
			run("[]", "Say")
			if got := fmt.Sprintf("%q", b.log); got != `["a b" "" "c"]` {
				t.Errorf("got %s", got)
			}
			run("[two 2.5]", "Two")
			run("[-126]", "Grid")
			run("[402]", "Nested")
			run("[20]", "Data") // 1 + 7 + 7 + 5
			run("[21]", "Data")
			run("[4]", "Net")
			if weights != "game.Weights game.Weights" {
				t.Errorf("the weights are %q", weights)
			}
			for name, args := range map[string][]any{"Far": {13}, "Stop": nil} {
				if _, err := in.Run(context.Background(), name, args...); !errors.Is(err, errBad) {
					t.Errorf("%s: got %v", name, err)
				}
			}
			if _, err := in.Run(context.Background(), "Far", 1<<50); !errors.Is(err, ErrOutOfGas) {
				t.Errorf("got %v", err)
			}
			if gas != nil && !maps.Equal(gas, used) {
				t.Errorf("adapters change the gas: %v and %v", gas, used)
			}
			gas = used
		})
	}
}

// TestSlicesArePaid checks that a script cannot make the host copy much for
// little gas or memory.
func TestSlicesArePaid(t *testing.T) {
	big := &sender{units: make([]pos, 1000)}
	source := "package game\ntype Pos struct { X, Y int32 }\nfunc Get() []Pos\nfunc Put(x [][]Pos) int\n"
	script := `
import "game"
func Get() int { return len(game.Get()) }
func Put(n int) int { a := make([]game.Pos, 1000); b := make([][]game.Pos, n); for i := range b { b[i] = a }; return game.Put(b) }`
	in := hosted(t, source, big, Limits{Gas: 1 << 30, Memory: 1 << 20}, script)
	res, err := in.Run(context.Background(), "Get")
	if err != nil || res.GasUsed < 250 || res.MemoryUsed < 16000 {
		t.Errorf("got %+v, %v", res, err)
	}
	a, err1 := in.Run(context.Background(), "Put", 10)
	b, err2 := in.Run(context.Background(), "Put", 20)
	if err1 != nil || err2 != nil || b.GasUsed-a.GasUsed < 2500 || b.MemoryUsed-a.MemoryUsed < 160_000 || a.Values[0] != int64(10_000) {
		t.Errorf("got %+v, %+v, %v, %v", a, b, err1, err2)
	}
	if _, err := in.Run(context.Background(), "Put", 100); !errors.Is(err, ErrOutOfMemory) {
		t.Errorf("got %v", err)
	}
	in = hosted(t, source, big, Limits{Gas: 200, Memory: 1 << 20}, script)
	if res, err := in.Run(context.Background(), "Get"); !errors.Is(err, ErrOutOfGas) || res.GasUsed > 200 {
		t.Errorf("got %+v, %v", res, err)
	}
}

type sender struct{ units []pos }

func (s *sender) Get() []pos { return s.units }
func (s *sender) Put(x [][]pos) (n int) {
	for _, l := range x {
		n += len(l)
	}
	return n
}

type wrong struct{}

func (wrong) A(x int32) int          { return 0 }
func (wrong) B() (int, int)          { return 0, 0 }
func (wrong) C(p struct{ Y, X int }) {}
func (wrong) D() []pos               { return nil }
func (wrong) E(x int64)              {}
func (wrong) F(x [3]int)             {}

func TestAPIMismatch(t *testing.T) {
	for source, want := range map[string]string{
		"func A(x int) int":            "parameter 1: int32 is not int",
		"func A() int":                 "takes 1 parameters, not 0",
		"func B() int":                 "returns 2 values, not 1",
		"func C(p struct{ X, Y int })": "field Y is not X",
		"type P struct { X int; Y int32 }\nfunc D() []P": "pos.X: int32 is not int",
		"func E(x int)":                             "int64 is not int",
		"func F(x [4]int)":                          "[3]int is not [4]int",
		"func None()\nfunc Nor()":                   "has no method Nor",
		"func G(x map[int]int)":                     "map[int]int cannot be passed",
		"func G(x func())":                          "cannot be passed",
		"func G(x *int)":                            "cannot be passed",
		"type T struct { Kids []T }\nfunc G(x T)":   "T cannot be passed between script and game: it contains itself",
		"func G(x any)":                             "interfaces",
		"func G[T any](x T)":                        "generic",
		"func init() {}":                            "init functions",
		"type T int\nfunc (t T) M() int { go M() }": "goroutines",
		"var x = y":                                 "undefined: y",
		"//gas:-1\nfunc A(x int32) int":             "invalid price",
		"import \"os\"":                             "not available",
	} {
		_, err := NewEnv[wrong]("package game\n" + source)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s:\ngot %v, want %q", source, err, want)
		}
	}
	if _, err := NewEnv[fmt.Stringer]("package game"); err == nil {
		t.Error("accepted an interface")
	}
	if _, err := NewEnv[wrong]("package math"); err == nil {
		t.Error("accepted a second package math")
	}
	if _, err := NewEnv[*bot]("package game", F1("HP", (*bot).HP)); err == nil {
		t.Error("accepted an adapter for a function that is not there")
	}

	env, err := NewEnv[*bot]("package game", Entry[func(int, string) bool]("Decide"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "bot.go:1:1: the script must have func Decide(int, string) bool"
	for _, source := range []string{"", "func Decide(a int) bool { return true }", "func Decide(a, b int) bool { return true }", "func Decide(a int, b string) {}", "var Decide int"} {
		if _, err := env.Compile("bot.go", "package bot\n"+source); err == nil || err.Error() != want {
			t.Errorf("%s: got %v", source, err)
		}
	}
	p, err := env.Compile("bot.go", "package bot\nfunc Decide(a int, b string) bool { return true }")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.NewInstance(bot{}, roomy); err == nil || !strings.Contains(err.Error(), "the host is a gasvm.bot, not a *gasvm.bot") {
		t.Errorf("got %v", err)
	}
}

func TestFake(t *testing.T) {
	const api = `package game
type Unit struct { ID, HP int; Tags []string }
var units = []Unit{{1, 50, nil}, {2, 30, []string{"x"}}}
//gas:20
func Enemies() []Unit { return units }
//gas:5
func Attack(id int) bool {
	for i := range units { if units[i].ID == id { units[i].HP -= 20; return true } }
	return false
}
func Score() (int, string) { panic("host") }
func Wait() { panic("host") }`
	const script = `package bot
import "game"
func Decide() int {
	es := game.Enemies()
	es[1].HP = 1000
	game.Attack(2)
	game.Wait()
	n, s := game.Score()
	return game.Enemies()[1].HP + n + len(s)
}`
	var calls []string
	env, err := NewFake(api, func(c string) { calls = append(calls, c) }, Entry[func() int]("Decide"))
	if err != nil {
		t.Fatal(err)
	}
	program, err := env.Compile("bot.go", script)
	if err != nil {
		t.Fatal(err)
	}
	in, err := program.NewInstance(nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	other, err := program.NewInstance(nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	fake, err := in.Run(context.Background(), "Decide")
	if err != nil || fake.Values[0] != int64(10) {
		t.Errorf("got %v, %v", fake, err)
	}
	if got := strings.Join(calls, "|"); got != `Enemies() = [{1 50 []} {2 30 [x]}]|Attack(2) = true|Wait()|Score() = 0, ""|Enemies() = [{1 50 []} {2 10 [x]}]` {
		t.Errorf("got %s", got)
	}
	if res, _ := in.Run(context.Background(), "Decide"); res.Values[0] != int64(-10) {
		t.Errorf("the game forgot its state: %v", res)
	}
	if res, _ := other.Run(context.Background(), "Decide"); res.Values[0] != int64(10) {
		t.Errorf("instances share a game: %v", res)
	}
	// It costs the same as in the game.
	real, err := hosted(t, api, &arena{}, roomy, strings.TrimPrefix(script, "package bot\n")).Run(context.Background(), "Decide")
	if err != nil || real.GasUsed != fake.GasUsed || real.MemoryUsed != fake.MemoryUsed {
		t.Errorf("got %+v, and %+v in the game, %v", fake, real, err)
	}
	if _, err := program.NewInstance(1, roomy); err == nil {
		t.Error("accepted a host")
	}
}

type arenaUnit struct {
	ID, HP int
	Tags   []string
}

type arena struct{}

func (arena) Enemies() []arenaUnit { return []arenaUnit{{1, 50, nil}, {2, 30, []string{"x"}}} }
func (arena) Attack(id int) bool   { return true }
func (arena) Score() (int, string) { return 0, "" }
func (arena) Wait()                {}

func TestLines(t *testing.T) {
	in := instance(t, roomy, `
import "slices"
func F(n int) int {
	x := []int{3, 1, 2}
	slices.Sort(x)
	s := 0
	for i := range n {
		s += i * i
		if i%2 == 0 { s-- }
	}
	return g(s)
}
func g(x int) int {
	return x * 2
}`)
	env, err := New()
	if err != nil {
		t.Fatal(err)
	}
	source := "package bot\nvar x = map[int]int{1: 2}\nfunc F(n int) int {\ns := 0\nfor i := range n {\ns += i * i\nif i%2 == 0 { s-- }\n}\nreturn g(s)\n}\nfunc g(x int) int {\nfor i := 0; i < 3; i++ { x++ }\nreturn x * 2\n}"
	program, err := env.Compile("bot.go", source)
	if err != nil {
		t.Fatal(err)
	}
	exact, err := program.NewInstance(nil, roomy)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []*Instance{in, exact} {
		plain, err := in.Run(context.Background(), "F", 100)
		if err != nil {
			t.Fatal(err)
		}
		in.Lines = map[int]int64{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		res, err := in.Run(ctx, "F", 100)
		sum := int64(0)
		for _, gas := range in.Lines {
			sum += gas
		}
		if err != nil || res.GasUsed != plain.GasUsed || sum != plain.GasUsed || fmt.Sprint(res.Values) != fmt.Sprint(plain.Values) {
			t.Errorf("got %+v, %v with lines %v, and %+v without", res, err, in.Lines, plain)
		}
	}
	if l := exact.Lines; l[6] != 200 || l[7] < 200 || l[5] < 100 || l[12] == 0 || l[2] != 0 {
		t.Errorf("got %v", l)
	}
	if l := in.Lines; l[6] < 20 || l[3] != 0 {
		t.Errorf("got %v", l)
	}
}

func TestReference(t *testing.T) {
	page, err := Reference(`// Package game is what a bot can see.
package game

import "math"

// Unit is a unit.
type Unit struct {
	ID int // never changes
	hp int
}

// Dist is far.
func (u Unit) Dist() float64 { return math.Sqrt(2) }

type hidden int

// Attack orders an attack.
//
//gas:5
func Attack(id int) bool { panic("host") }

func Wait()
func helper()
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Package game\n\nPackage game is what a bot can see.\n", "### Attack: 5 gas\n\n```go\nfunc Attack(id int) bool\n```\n\nAttack orders an attack.\n",
		"### Wait: 1 gas", "ID int // never changes", "```go\nfunc (u Unit) Dist() float64\n```\n\nDist is far."} {
		if !strings.Contains(page, want) {
			t.Errorf("%q is not in\n%s", want, page)
		}
	}
	for _, not := range []string{"hidden", "helper", "gas:", "panic"} {
		if strings.Contains(page, not) {
			t.Errorf("%q is in\n%s", not, page)
		}
	}
}
