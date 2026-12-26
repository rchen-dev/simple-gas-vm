package gasvm

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type payer struct{ ran, slots int }

func (h *payer) Look(c *Call, n int) int {
	h.ran++
	if c.Charge(int64(n)) != nil {
		return -1
	}
	return n
}
func (h *payer) Slot(c *Call, i int) int {
	if i < 0 {
		c.Fail(errBad)
		c.Fail(ErrOutOfGas) // the first one counts
	}
	return i
}
func (h *payer) Units(c *Call, n int) []int {
	if c.Charge(int64(n)) != nil {
		return make([]int, 1<<16) // must not matter
	}
	return make([]int, n)
}
func (h *payer) Cast(u, abl int, p Pos4, cancel bool) bool {
	h.slots = u + abl + p.X*p.Y
	return cancel
}
func (h *payer) Put(u, abl int, p Pos4, cancel bool) { h.slots = u - abl - p.X*p.Y }

type Pos4 struct{ X, Y int }

const payerAPI = `package game
type Pos struct { X, Y int }
//gas:20
func Look(n int) int
func Slot(i int) int
func Units(n int) []int
func Cast(u, abl int, p Pos, cancel bool) bool
func Put(u, abl int, p Pos, cancel bool)`

const payerScript = `
import "game"
var after int
func Look(n int) { game.Look(n); after++ }
func Slot(i int) int { x := game.Slot(i); after++; return x }
func Units(n int) int { return len(game.Units(n)) }
func Cast() bool { return game.Cast(1, 2, game.Pos{3, 4}, true) }
func Put() { game.Put(1, 2, game.Pos{3, 4}, true) }
func After() int { return after }`

// TestHostEndsRun checks methods that end the run without returning an error.
func TestHostEndsRun(t *testing.T) {
	h := &payer{}
	in := hosted(t, payerAPI, h, Limits{Gas: 1000, Memory: 1 << 12, KeepFailed: true}, payerScript)
	run := func(want error, name string, args ...any) Result {
		t.Helper()
		res, err := in.Run(context.Background(), name, args...)
		if !errors.Is(err, want) || (err == nil) != (want == nil) {
			t.Errorf("%s%v: got %v, want %v", name, args, err, want)
		}
		return res
	}
	run(nil, "Look", 10)
	run(ErrOutOfGas, "Look", 5000)
	run(ErrOutOfGas, "Look", -1)
	run(nil, "Slot", 1)
	run(errBad, "Slot", -1)
	run(ErrOutOfGas, "Units", 5000)
	run(nil, "Look", 10) // an error is over with its run
	if res := run(nil, "After"); res.Values[0] != int64(3) {
		t.Errorf("the script went on %v times, not 3", res.Values)
	}
	if h.ran != 4 {
		t.Errorf("Look ran %d times", h.ran)
	}
}

func TestFourParameters(t *testing.T) {
	var gas []int64
	for _, options := range [][]Option{nil, {F4("Cast", (*payer).Cast), P4("Put", (*payer).Put)}} {
		h := &payer{}
		in := hosted(t, payerAPI, h, Limits{Gas: 1000, Memory: 1 << 12}, payerScript, options...)
		res, err := in.Run(context.Background(), "Cast")
		if err != nil || res.Values[0] != true || h.slots != 15 {
			t.Errorf("Cast: %v, %v, %d", res.Values, err, h.slots)
		}
		gas = append(gas, res.GasUsed)
		if _, err := in.Run(context.Background(), "Put"); err != nil || h.slots != -13 {
			t.Errorf("Put: %v, %d", err, h.slots)
		}
	}
	if gas[0] != gas[1] {
		t.Errorf("an adapter changes the gas: %v", gas)
	}
}

// TestSetup checks that package variables cannot use the game, which may not
// be ready when they are set up.
func TestSetup(t *testing.T) {
	env, err := NewEnv[*payer](payerAPI)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		script       string
		compile, new bool // whether it works
	}{
		{"var x = game.Look(1)", false, false},
		{"var x = 1 + game.Look(1)", false, false},
		{"func f() int { return game.Look(1) }\nvar x = f()", true, false},
		{"var f = game.Look\nvar x = f(1)", true, false},
		{"func init() { game.Look(1) }", true, false},
		{"var f = game.Look", true, true},
		{"var f = func() int { return game.Look(1) }", true, true},
		{"var x = game.Pos{1, 2}\nfunc F() { game.Look(1) }", true, true},
	} {
		h := &payer{}
		program, err := env.Compile("bot.go", "package bot\nimport \"game\"\n"+c.script)
		if (err == nil) != c.compile {
			t.Errorf("%s: compiling gives %v", c.script, err)
		}
		if err == nil {
			_, err = program.NewInstance(h, Limits{Gas: 1000, Memory: 1 << 12})
			if (err == nil) != c.new {
				t.Errorf("%s: setting up gives %v", c.script, err)
			}
		}
		if err != nil && !strings.Contains(err.Error(), "game.Look: package variables are set up before") {
			t.Errorf("%s: unclear error %v", c.script, err)
		}
		if h.ran > 0 {
			t.Errorf("%s: the game was called", c.script)
		}
	}
}

func TestReferenceSections(t *testing.T) {
	page, err := Reference(`// Package game is a game.
//
// # Rules
//
// Be fair.
package game

// Now is first.
//
//gas:12
func Now() int

// # Units
//
// They are numbered.
//
// Twice.

// Pos: Where a unit is, which
// can change.
//
// It never fails:
//
//	p := game.Pos(1)
//
//gas:30
func Pos(u int) (p Coord, ok bool)

// Coord is a place.
type Coord struct{ X, Y int }

// Add adds.
func (p Coord) Add(q Coord) Coord { return Coord{p.X + q.X, p.Y + q.Y} }
func (p Coord) Neg() Coord { /* # Not a title */ return Coord{-p.X, -p.Y} }

// # Empty

// # Orders

//gas:50
func Move(u int)
`)
	if err != nil {
		t.Fatal(err)
	}
	const want = `# Package game

Package game is a game.

## Rules

Be fair.

Import it with ~import "game"~. Each function names its price, and slices cost 1 gas more for every 8 values in them.

## Functions

- ~Now() int~ (12 gas): Is first.

## Units

They are numbered.

Twice.

- ~Pos(u int) (p Coord, ok bool)~ (30 gas): Where a unit is, which can change.

  It never fails:

      p := game.Pos(1)

~~~go
type Coord struct{ X, Y int }
~~~

Coord is a place.

- ~(p Coord) Add(q Coord) Coord~: Adds.
- ~(p Coord) Neg() Coord~

## Orders

- ~Move(u int)~ (50 gas)
`
	if page != strings.ReplaceAll(want, "~", "`") {
		t.Errorf("got\n%s", page)
	}
}
