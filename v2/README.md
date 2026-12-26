# Gas VM v2

Scripts for games, written in Go. Each run has a gas and memory limit that gives the same result on every machine, so all players get the same thinking time.

Version 2 is in beta: it is complete and tested, but details may still change while the first game moves to it. Get it with `go get github.com/rchen-dev/simple-gas-vm/v2@v2.0.0-beta.1`. [plan.md](../plan.md) says what works, and [LANGUAGE.md](LANGUAGE.md) is the page for script authors.

## Add it to a game

**1. Write an API file.** It is a normal Go package that says what scripts can see and do. The number after `//gas:` is the price of a call.

```go
// Package game is what a bot can see and do.
package game

type Unit struct{ ID, HP int }

// Enemies lists the enemies in sight.
//
//gas:60
func Enemies() []Unit { panic("host") }

// Attack orders an attack. It reports whether the order was accepted.
//
//gas:20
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
- **Prices:** see [below](#what-a-price-has-to-cover). For one that depends on the arguments, give the method a `*gasvm.Call` before its other parameters, and call `Charge` before doing the work. If it returns an error, the run ends after the method, so just return.
- **Errors:** a method can end the run with `Call.Fail(err)`. It may also return an `error` last, but such calls are slow.
- **Text from scripts:** set `Instance.Log` to receive what a script passes to `gas.Log`, and show it to the author. Without it, the text is lost.
- **Failed runs** change nothing in the script's package variables, unless you set `Limits.KeepFailed`. If you do, say so in your game's reference, because the language page only says that games may differ.
- **Setting up:** the values of a script's package variables are worked out in `NewInstance`, before the game begins. Using the game's functions there is an error.
- **Sections in the reference:** a comment that starts with `# Title` and has an empty line after it begins a section of `gasvm doc`.
- **Fast calls:** a call takes about 25 ns if it only uses ints, and may return a bool or float64. Others take about 200 ns, or as little as the first kind with an option such as `gasvm.F1("Path", (*Bot).Path)`.
- **Methods, constants and variables** in the API file work in scripts. The file is a string, so a game can also generate one for each match.
- **Replays:** keep `program.Save()`, not the source. Take source from players, not saved programs.
- **Checking that two machines agree:** `instance.Hash()` stands for everything the script remembers between runs. Mix it into the hash of your game state.
- **Public servers:** compile in a separate process with a timeout and a memory limit.

## What a price has to cover

A script's own code takes about 1.4 ns for each gas. If a call takes longer than its price says, scripts can use more time than their budget is meant to allow. So a price should be the time of the call and of the method's work, in ns, divided by 1.4:

| Call | Time without the method's work | Gas |
| --- | --- | --- |
| Only ints, with a bool or float64 as the result | 20 ns | 15 |
| Structs, with an adapter | 55 ns | 40 |
| Without an adapter | 200 to 600 ns | 150 to 450 |

A function without a `//gas` line costs 15. The times are from a Ryzen 7 7700X. Measure your own methods with a script that calls them in a loop.

## For script authors

```sh
go install github.com/rchen-dev/simple-gas-vm/v2/cmd/gasvm@latest
gasvm init game.go bots        # completion and errors in any Go editor
gasvm run -gas bots/bot.go     # run without the game, and show the gas of each line
gasvm doc                      # what differs from Go
gasvm doc game.go              # what this game offers
```

`gasvm run` uses the function bodies in the API file to play the game. Return sample data there instead of `panic("host")` to make it useful.
