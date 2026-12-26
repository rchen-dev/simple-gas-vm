# Gas VM v2

Scripts for games, written in Go. Each run has a gas and memory limit that gives the same result on every machine, so all players get the same thinking time.

Version 2 is under development. [plan.md](../plan.md) says what works, and [LANGUAGE.md](LANGUAGE.md) is the page for script authors.

## Add it to a game

**1. Write an API file.** It is a normal Go package that says what scripts can see and do. The number after `//gas:` is the price of a call.

```go
// Package game is what a bot can see and do.
package game

type Unit struct{ ID, HP int }

// Enemies lists the enemies in sight.
//
//gas:20
func Enemies() []Unit { panic("host") }

// Attack orders an attack. It reports whether the order was accepted.
//
//gas:5
func Attack(id int) bool { panic("host") }
```

**2. Write a type whose methods have the same names.** `NewEnv` reports every method that is missing or has the wrong type.

```go
type Bot struct{ world *World }

func (b *Bot) Enemies() []game.Unit { return b.world.EnemiesOf(b) }
func (b *Bot) Attack(id int) bool   { return b.world.Attack(b, id) }
```

**3. Compile and run.**

```go
//go:embed game/game.go
var api string

env, err := gasvm.NewEnv[*Bot](api, gasvm.Entry[func()]("Decide"))
program, err := env.Compile("bot.go", source) // share it between bots
instance, err := program.NewInstance(&Bot{world: w}, gasvm.Limits{Gas: 300_000, Memory: 1 << 20}) // one for each bot
result, err := instance.Run(ctx, "Decide")
```

The [example](examples/decision/main.go) is a whole program.

## Good to know

- **What can cross:** numbers, bools, strings, and arrays, slices and structs of these. They are copied, and slices cost gas and memory by their size.
- **Prices that depend on arguments:** give the method a `*gasvm.Call` before its other parameters, and call `Charge` before doing the work.
- **Errors:** a method may return an `error` last, which ends the run.
- **Fast calls:** a call takes about 25 ns if it only uses ints, and may return a bool or float64. Others take about 200 ns, or as little as the first kind with an option such as `gasvm.F1("Path", (*Bot).Path)`.
- **Methods, constants and variables** in the API file work in scripts. The file is a string, so a game can also generate one for each match.
- **Replays:** keep `program.Save()`, not the source. Take source from players, not saved programs.
- **Checking that two machines agree:** `instance.Hash()` stands for everything the script remembers between runs. Mix it into the hash of your game state.
- **Public servers:** compile in a separate process with a timeout and a memory limit.

## For script authors

```sh
go install github.com/rchen-dev/simple-gas-vm/v2/cmd/gasvm@latest
gasvm init game.go bots        # completion and errors in any Go editor
gasvm run -gas bots/bot.go     # run without the game, and show the gas of each line
gasvm doc                      # what differs from Go
gasvm doc game.go              # what this game offers
```

`gasvm run` uses the function bodies in the API file to play the game. Return sample data there instead of `panic("host")` to make it useful.
