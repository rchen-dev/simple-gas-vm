# Gas VM v2: scripts are Go

**Status:** phases 1 to 4 are done and passed their checks. See the results of [phase 1](#phase-1-results), [phase 2](#phase-2-results), [phase 3](#phase-3-results) and [phase 4](#phase-4-results). Phase 5, porting rts-agent, is under way with v2.0.0-beta.1. Work on v2 happens on `main`, in `v2/`. The `1.x` branch keeps v1 for fixes and any 1.5 release.

Numbers marked † come from throwaway experiments on 2026-12-25 (Go 1.24.0, `x/tools` v0.31.0, a busy Ryzen 7 7700X). Use them for scale, not as benchmarks.

## Goal

A script is an ordinary Go file. Go's own parser and type checker decide what it means. We run it with a gas and memory limit that gives the same result on any machine.

Success means:

1. The language fits on one page, because we document only what is **missing** from Go.
2. A game adds scripting with one API file and one Go type.
3. The same script does the same work at least as fast as in v1.

**Not goals:** running arbitrary Go modules, the full standard library, matching v1's gas numbers, or running v1 scripts unchanged.

## How it works

```text
script.go ─ go/parser ─ go/types ─ our checks ─ go/ssa ─ our bytecode ─ metered loop
            syntax      types      limits and    about 40   compact,      gas, memory,
                                   exclusions    simple     can be saved  call depth
                                                 operations
```

We own the last two steps and the checks. Go's libraries own the rest.

## Scope

**In** ships in 2.0. **Later** can be added without breaking scripts. **Out** is not planned.

The rule: if Go's libraries give us a feature for free, keep it. Each exclusion costs a line of documentation, so it needs a reason.

### Types

| Feature | 2.0 | Notes |
| --- | --- | --- |
| `bool`, all sized ints, `int`, `uint`, `byte`, `rune` | In | `int` is 64-bit, as in normal Go. It was 32-bit in v1. |
| `float32`, `float64` | In | |
| `string` | In | Building and comparing strings costs gas by length. |
| Structs, embedding, methods, named types | In | Replaces `coord` and parallel arrays. |
| Arrays, slices, `append`, `copy` | In | Replaces fixed-size local arrays. |
| Maps | In | Iterate in insertion order, so runs repeat exactly. |
| Pointers | In | No pointer arithmetic. |
| `const`, `iota`, package variables | In | Package variables last between runs and replace `mem`/`set_mem`. |
| Interfaces, `any`, `error`, type switches | Later | Needs dynamic types and method lookup at run time. Named types and `switch` cover most bots. |
| Channels, complex numbers, `uintptr` | Out | |

### Decisions and loops

| Feature | 2.0 | Notes |
| --- | --- | --- |
| `if` with an init statement | In | |
| `for`: three-clause, condition, endless | In | Endless loops are legal. Gas stops them. |
| `for range` over ints, slices, arrays, strings, maps | In | |
| `for range` over functions | Later | Uses hidden closures, so its cost is hard to explain. |
| Labels, `break`, `continue`, `goto` | In | Free: `go/ssa` turns them into jumps. |
| `switch`, in every form except type switches | In | See below. |

**A useful `switch`.** All of these work: several values per case, no tag, an init statement, `fallthrough`, and cases on strings, structs and named constants.

```go
switch s := game.State(); {
case s == Fleeing, hp < 20:
	retreat()
case s == Idle && len(game.Enemies()) > 0:
	attack()
default:
	patrol()
}
```

`go/ssa` turns every `switch` into a chain of comparisons†, so case 30 would cost 30 times as much as case 1. That punishes readable code. The compiler will therefore detect a switch on constant ints or strings and emit one `Switch` instruction:

- **Fixed price**, whichever case matches.
- **All other switches** test their cases in order, and each test costs gas.
- `x/tools` has a detector, `ssautil.Switches`. Its package pulls in `go/packages`, so we write our own small version.

### Functions and lambdas

| Feature | 2.0 | Notes |
| --- | --- | --- |
| Functions, multiple results, variadics, recursion | In | Call depth is limited, and each call's frame counts as memory. |
| Methods and method values | In | |
| **Lambdas and closures** | **In** | See below. |
| `panic("message")` | In | Ends the run and reports the message and line. |
| `defer`, `recover` | Out | Little use in a bot, and scripts must never catch "out of gas". |
| `go`, `select` | Out | Not deterministic. |

**Why lambdas are in.** `go/ssa` already turns a lambda into a normal function plus a list of captured variables. We need one instruction to create it and one kind of call. Without lambdas, there is no good way to sort units by distance. Two rules keep it simple:

- A captured variable that changes moves to the heap, so it costs a little memory.
- Scripts can't pass functions to the game. The game never has to call back into a running script.

### Generics

**Decision: scripts can call generic functions but not declare them.**

- **Declaring them is a security problem.** `go/ssa` makes one copy per combination of types. An 841-byte script became 131,122 functions and took 5.7 s to compile†. We would need limits inside a library we don't control.
- **Calling ours is safe.** `slices.Contains(ids, 7)` and `slices.SortFunc(...)` work, because we wrote the generic code and it can't multiply.
- **Little is lost.** `min` and `max` are built in, and bots rarely need their own generic code.

The check is a few lines: reject type parameters on any script function or type. Allowing them later would break nothing.

### Packages

| Package | 2.0 |
| --- | --- |
| `math` | Common functions, computed identically on every CPU |
| `slices` | `Sort`, `SortFunc`, `Contains`, `Index`, `IndexFunc`, `Reverse`, `Min`, `Max`, `Clone`, `Equal`, `Concat`, `Insert`, `Delete` |
| `strings` | `Contains`, `HasPrefix`, `HasSuffix`, `Index`, `Split`, `Join`, `Repeat` |
| `strconv` | `Itoa`. `Atoi` returns an `error`, so it waits for interfaces. |
| `gas` | `Left()`, `Log(string)` |
| `nn` | `Dense`, as in v1, with the same training hook |
| The game's own package | Whatever the game offers |

We write `slices` and `strings` in the script language itself, so they are metered like any other code. Random numbers come from the game, which owns the seed.

## Gas and memory

One fixed price list for all games, so it is documented once. Games price only their own functions.

| Work | Price |
| --- | --- |
| Arithmetic, comparison, load, store, jump | 1 |
| Constants and moving values between variables | 0 |
| Script function call | Small fixed price, set by benchmark |
| Constant `switch` | Small fixed price |
| Allocating, zeroing, copying, `append`, string work | Base price plus size |
| Map operations | Base price plus key size |
| Game function | Set by the game |

- **Size always counts.** In the first experiment, `make([]int32, 1000)` cost almost nothing, because `go/ssa` rewrites it as a different instruction†. Every instruction that can touch many bytes needs a test for this.
- **Memory per run:** a cap on the total allocated, not on what is live. It is simple and exact, and doesn't depend on Go's garbage collector.
- **Memory between runs:** a separate cap on what package variables can reach, measured after each run.
- **A failed run rolls back** package variables, so a script never wakes up with half-written state. A game can choose to keep them instead. Exceeding the cap between runs always rolls back. Orders already given belong to the game, as in v1.
- **Floats:** never fuse multiply and add. Define out-of-range float-to-int conversion as v1 does: saturate, and NaN becomes 0.

## Documentation

**Document the difference, not the language.** Readers, human or AI, already know Go. They need four things: the promise, what is missing, what behaves differently, and the game's API.

### The whole language page

This was the draft. [LANGUAGE.md](v2/LANGUAGE.md) is the real page, and a test keeps it under 60 lines.

> **Scripts are Go.** If it compiles in Go and isn't listed here, it works here.
>
> ```go
> package bot
>
> import (
> 	"slices"
>
> 	"game"
> )
>
> var visits = map[int]int{} // kept between runs
>
> func Decide() {
> 	units := game.Enemies()
> 	if len(units) == 0 {
> 		return
> 	}
> 	slices.SortFunc(units, func(a, b game.Unit) int { return a.HP - b.HP })
> 	target := units[0]
> 	visits[target.ID]++
> 	switch {
> 	case target.HP < 20, visits[target.ID] > 5:
> 		game.Attack(target.ID)
> 	default:
> 		game.Wait()
> 	}
> }
> ```
>
> **Not available**
>
> | Missing | Use instead |
> | --- | --- |
> | `go`, `select`, channels | Nothing. A script is one thread. |
> | `defer`, `recover` | Plain code. An error ends the run. |
> | Interfaces, `any`, `error`, type switches | Named types and `switch` |
> | Declaring generic functions or types | Calling generic functions is fine |
> | `range` over a function | `range` over a slice |
> | Complex numbers, `uintptr` | |
> | Other packages | `math`, `slices`, `strings`, `strconv`, `gas`, `nn` (parts of each) |
>
> **Different from normal Go**
>
> - Maps iterate in insertion order.
> - Package variables last between runs. If a run fails, their changes are undone.
> - Going over the gas, memory or call depth limit ends the run.
>
> **Cost:** about 1 gas per simple operation. Anything that copies or allocates costs more the bigger it is. `gas.Left()` tells you what remains.

### Keeping it true

One table in Go code lists every feature: its name, its status, a short example and the "use instead" text. Four things come from it:

1. The compile check that rejects the feature.
2. The error message, such as `bot.go:12: defer is not available in scripts; use plain code`.
3. The "Not available" table above.
4. A test per row. Allowed examples must run, and excluded ones must fail with that message.

A second test goes through every Go keyword, built-in function, syntax node and SSA instruction. It fails if any has no row, so a new Go version can't add a feature unnoticed.

### The game's reference

The API file (below) is Go source with comments, so it is the reference. `gasvm doc` prints it as Markdown with prices, because `go doc` hides the `//gas:` lines†.

Script authors also get autocomplete and error checking in any Go editor, once `gasvm init` has written a small `go.mod` that points `game` at the API file.

## Integration

### What a game writes

**1. One API file**, a normal Go package that both sides share:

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

The game never runs the bodies. They are there because `go build` rejects functions without one†, and `gasvm run` uses them to play the game.

**2. One type** whose methods have the same names:

```go
type Bot struct{ world *World }

func (b *Bot) Enemies() []game.Unit { return b.world.EnemiesOf(b) }
func (b *Bot) Attack(id int) bool   { return b.world.Attack(b, id) }
```

**3. The setup:**

```go
//go:embed game/game.go
var api string

env, err := gasvm.NewEnv[*Bot](api, gasvm.Entry[func()]("Decide"))
prog, err := env.Compile("bot.go", source)
inst, err := prog.NewInstance(&Bot{world: w}, gasvm.Limits{Gas: 300_000, Memory: 1 << 20, State: 64 << 10})
res, err := inst.Run(ctx, "Decide")
```

`NewEnv` compares the file with the methods. A missing method or wrong type is an error at startup, not in the middle of a match.

### Friction, and what we do about it

| Friction | Answer |
| --- | --- |
| Writing each signature twice, in the file and as a method | Accepted. In return, one file gives types, docs, prices and editor support. |
| Finding methods by name uses reflection, about 200 ns per call | Methods that take only ints, and return nothing, an int, a bool or a float64, are fast without any setup: 23 ns. Others get as fast with an option such as `gasvm.F1("Path", (*Bot).Path)`. |
| Prices that depend on arguments | The method takes a `*gasvm.Call` first and calls `c.Charge(n)` before acting. This replaces `Quote`. |
| Constants that differ per match, as in rts-agent | The API file is just a string, so generate it per match. |
| Passing data across | Numbers, strings, arrays, slices and structs of them are copied and charged by size. Maps, pointers and functions can't cross. |
| Replays | Save the bytecode, not the source. `Save` and `Load` do this since phase 3. Saved programs keep their prices, even if the game changes its own. |
| Running many bots | A program is shared. An instance belongs to one bot and one goroutine. |
| New dependency | `golang.org/x/tools`, where v1 had none. A test program using it was 3.6 MB larger than "hello world"†. No Go toolchain is needed at run time. |

### Moving from v1

v2 lives in `v2/` with its own `go.mod`, as `github.com/rchen-dev/simple-gas-vm/v2`. The nine sibling projects that use v1 don't change until they choose to. v1 gets fixes, and features only if a game needs them before v2 is ready. That happens on the `1.x` branch.

| v1 | v2 |
| --- | --- |
| Top-level script, `entry f()` | `func Decide()`, `func F()` |
| `coord` | A struct in the API file |
| `Config.Constants`, `Config.Tables` | `const` and `var` in the API file. Each instance has its own copy. |
| `mem(i)`, `set_mem(i, v)` | Package variables |
| `HostFunc.Quote` | `c.Charge(n)` |
| `HostFunc.Live` | A cheap function with a typed adapter |
| `dense(out, w, b, in)` | `nn.Dense(out, w, b, in)` |
| `gas_left()` | `gas.Left()` |

Scripts must be ported by hand, and every gas budget must be retuned.

## Downsides

| Downside | How bad | Plan |
| --- | --- | --- |
| **"It's Go" sets high expectations.** People will try `fmt.Println` and `error`. | Medium | Error messages that name the replacement. Reconsider interfaces after the first port. |
| **Compiling is slower**, about 6 to 9 times: 2 ms for 4 KB, where v1 takes 0.3 ms. | Low | Compile once and save the bytecode. |
| **Gas depends on `x/tools`.** If a game or another dependency upgrades it, prices can shift. | High | Tests with exact gas for a set of scripts. Replays use saved bytecode. If it still hurts, copy `go/ssa` into the repo: about 17,000 lines, BSD licence. |
| **Compiling can be attacked.** Go's libraries assume friendly input. 14 nested structs kept Go's size function busy for 2 s, and 16 for 19 s†. Go's type checker has the same weakness, so checking sizes afterwards is too late. Doubling a string constant doubles memory with each line. | High for public servers | Fixed in phase 3 for every attack we know: a check of the syntax tree runs before the type checker, and the compiler has budgets for its own work. Unknown ones may remain, so public servers should still compile in a separate process with a timeout. |
| **Large weight tables compile slowly.** 100,000 floats take 0.23 s and 139 MB, down from 0.5 s and 187 MB†. | Medium for neural nets | Constant tables are now stored as data. The rest is Go's parser and type checker. Compile once and save the bytecode. |
| **Gas is harder to predict.** Prices follow `go/ssa` output, not source lines. | Medium | A `gasvm run -gas` command that shows gas per line. |
| **More code to own**: maps, strings, closures, copying and rollback, where v1 has about 2,700 lines without tests. | Medium | Keep the exclusion list firm. Run the same scripts in real Go and compare the results. |

## Phases

Each phase ends with a check. If one fails, stop and rethink.

**1. Prove the speed. Done.** Numbers, structs, arrays, slices, functions, `if`, `for` and basic gas. Choose how values are stored.
*Check:* the v1 arithmetic, host-call and dense benchmarks from rts-agent, rewritten in Go, take no longer than v1 on the same machine. If they do and can't be fixed, compare against WebAssembly before going on.

**2. Finish the language. Done.** Strings, maps, pointers, methods, lambdas, constant `switch`, constant tables, packages and the feature table.
*Check:* every row of the feature table has a passing test. A set of scripts gives the same results as real Go, apart from the listed differences.

**3. Make it safe. Done.** Memory caps, rollback, call depth, compile limits, saved bytecode with a verifier, and fuzzing.
*Check:* none of the attacks above gets past the limits, and fuzzing finds no crash or hang.

**4. Make it easy. Done.** API file loading, method matching, typed adapters, `gasvm init`, `doc` and `run`, and the language page.
*Check:* the v1 example takes no more host code than before, and the language page stays under 60 lines.

**5. Port rts-agent.** It has benchmarks, neural nets and the most workarounds.
*Check:* scripts are shorter, matches are no slower, and an AI agent given only the language page and game reference writes a working bot. Then release 2.0 and decide on the other games.

## Phase 1 results

Measured on 2026-12-25 with `go test -bench .` in `v2/bench`, which runs the same work in both versions. Medians of five runs on a Ryzen 7 7700X that was also doing other things.

| Benchmark | v1 | v2 | |
| --- | --- | --- | --- |
| Arithmetic, 1,000 rounds | 95.7 µs | 13.4 µs | 7.1 times faster |
| 1,000 host calls | 72.9 µs | 15.3 µs | 4.8 times faster |
| 64-64-32 neural net | 23.7 µs | 14.4 µs | 1.6 times faster |
| Weakest of 64 units | 16.2 µs | 5.3 µs | 3.1 times faster |
| Empty run | 52 ns | 60 ns | 15% slower |
| Compile 4 KB | 0.39 ms | 2.3 ms | 5.9 times slower |

The host calls use v2's low-level interface. See [friction](#friction-and-what-we-do-about-it) for what a friendlier one may cost.

**How values are stored.** A frame has two banks: 64-bit numbers, and references. Every type is a fixed count of slots in each, so structs need no boxes and arithmetic never touches Go's garbage collector. Variables whose address does not escape live in the frame.

**What makes it fast.** Operands are 16-bit slots in a fixed window, so Go needs no bounds checks and bytecode can't reach outside it. A small loop runs simple instructions. Everything else, and every error, goes to a second loop.

**Gas is counted on `go/ssa` operations, not on bytecode.** Improving our code generator therefore doesn't change prices. Gas is charged for a stretch of code at a time, up to the next call or branch. A run that can't afford a stretch stops before it.

**How it is tested.** Twenty functions and 400 random programs give the same results as real Go. Another 9,600 random programs were run once. `TestPrices` pins exact gas.

**Known gaps**

- Two-dimensional arrays were slow, about 90 ns per element for a read, a write and a sum. Phase 2 brought this down to 30 ns.
- Host functions can't take slices or pointers yet, and API files can't declare variables or methods.

## Phase 2 results

Everything marked **In** under [Scope](#scope) works, except what a game's API file needs (phase 4) and the limits of phase 3. [LANGUAGE.md](v2/LANGUAGE.md) is the generated page for script authors, and `v2/features.go` is the table behind it.

Same machine and benchmarks as phase 1. Compare the columns only within a row, because the machine was less busy this time.

| Benchmark | v1 | v2 | |
| --- | --- | --- | --- |
| Arithmetic, 1,000 rounds | 97.8 µs | 13.2 µs | 7.4 times faster |
| 1,000 host calls | 78.8 µs | 14.7 µs | 5.4 times faster |
| 64-64-32 neural net | 18.6 µs | 8.5 µs | 2.2 times faster |
| Weakest of 64 units | 12.1 µs | 4.6 µs | 2.6 times faster |
| Empty run | 54 ns | 67 ns | 25% slower |
| Compile 4 KB | 0.25 ms | 2.2 ms | 8.8 times slower |

| New in v2 | Time | Gas |
| --- | --- | --- |
| Loop round with a 50-case `switch` | 14 ns | 8 |
| Loop round with `m[k] += v` | 62 ns | 13 |
| Loop round with a call to a lambda | 34 ns | 11 |
| `slices.SortFunc` on 64 numbers | 17 µs | 8,900 |
| Compile a table of 100,000 floats | 0.23 s, 139 MB | |

**How it is tested**

- Every row of the feature table has a passing test, and a test fails if a Go keyword, predeclared name, syntax node or SSA instruction has no row.
- 36 functions and 400 random programs give the same results as real Go. Another 3,200 random programs were run once.
- Rules in the compiler and the map were broken on purpose to see whether a test notices. That led to new tests for `switch` detection.
- The math functions are within 4 units in the last place of Go's, and `Mod` is exact. A test pins their bits. It passes on 64-bit and 32-bit x86, but has not run on ARM.

**Decisions made on the way**

- **`if` chains are switches too.** `go/ssa` doesn't tell them apart. Three or more tests of one value against constants, with nothing in between, cost the same as a `switch`.
- **Our own math functions.** Go computes some of them differently on each CPU. Go's `math.Log` on amd64 is also wrong for the tiniest numbers.
- **Map hashes are seeded per process**, so nobody can prepare keys that collide. Nothing a script sees depends on the hash.
- **Library functions are blamed on the script.** An error inside `slices.Min` reports the script line that called it.

**Known gaps**

- The language page has 73 lines, and the target for phase 4 is under 60. The example gets shorter once games can return slices.
- A large table still takes 1.4 KB per element while compiling, mostly in Go's parser and type checker.

## Phase 3 results

| Protection | How it works |
| --- | --- |
| Memory per run | `Limits.Memory` caps everything a run allocates. |
| Memory between runs | `Limits.State` caps what package variables can reach after a run. 0 means the same as `Memory`. |
| Failed runs | Changes to package variables are undone. `Limits.KeepFailed` keeps them, unless `State` is exceeded. |
| Call depth | A fixed stack size, besides the memory that each call costs. |
| Bugs in the VM | A run that hits one is undone and returns `ErrInternal`. A panic in a game function is undone too, but still reaches the game. |
| Compiling | Limits on source size, nesting, constant text, branches and variables per function, and total code. |
| Saved programs | `Program.Save` and `Env.Load`. Loading checks every instruction, and that every loop and call costs gas. |

**Attacks**

- **Compiling:** before, three attacks used more than 3 GB and one ran for more than 20 s. Now every attack we wrote, including those that stay just under the limits, ends within 0.8 s and 400 MB.
- **Running:** the most expensive scripts we found cost 21 ns of real time per gas, so 300,000 gas is at most about 6 ms. Two needed fixes: `nn.Dense` with no inputs (26,000 ns per gas) and functions with thousands of constants (270 ns).

**Fuzzing**

| What | Amount | Result |
| --- | --- | --- |
| Random changes to source | 10 million | Nothing found |
| Swapping parts between scripts | 850,000 that compile and run | Nothing found |
| Random changes to saved files | 14 million, after the fix | One bug: `Load` returned neither a program nor an error |
| Random changes to instructions | 260,000 that pass the checks and run | One bug: a crash while reading results |

Both bugs are fixed. Short versions of the swapping and instruction tests, and all attacks, run with `go test`. To fuzz for longer, use `go test -fuzz FuzzCompile` or `-fuzz FuzzLoad`.

**Rollback** is tested with random changes to every kind of variable, stopped at random points. Each part of the undo code was removed once, and the test noticed every time.

**Speed**

Same benchmarks as before. The undo log has little effect.

| Benchmark | v1 | v2 | |
| --- | --- | --- | --- |
| Arithmetic, 1,000 rounds | 93.9 µs | 13.7 µs | 6.9 times faster |
| 1,000 host calls | 73.2 µs | 14.4 µs | 5.1 times faster |
| 64-64-32 neural net | 17.5 µs | 8.0 µs | 2.2 times faster |
| Weakest of 64 units | 11.4 µs | 4.4 µs | 2.6 times faster |
| Empty run | 49 ns | 66 ns | 35% slower |
| Compile 4 KB | 0.24 ms | 2.1 ms | 8.8 times slower |

Loading a saved program is about 50 times faster than compiling it: 0.14 ms instead of 6.9 ms for a 9 KB script.

**Known gaps**

- **Load only what `Save` made.** `Load` stops crashes and hangs, but a forged file can lie about prices. Players must submit source.
- Compiling can still use a few hundred MB for a hostile script. Go has no way to cap that from inside, so a public server should compile in a separate process.
- Limits don't cover the time that a game's own functions take.
- Writing to a two-dimensional array became about 10% slower.

## Phase 4 results

[v2/README.md](v2/README.md) shows how to add v2 to a game.

| New | What it does |
| --- | --- |
| `NewEnv[*Bot](api, ...)` | Reads the API file and finds the method for each function. It reports all missing methods and wrong types at once. |
| `Entry[func()]("Decide")` | Says which functions every script must have. |
| `F0` to `F3`, `P0` to `P3` | Make calls of methods with unusual types fast. |
| Slices, structs and arrays | Cross in both directions as copies. Slices cost gas and memory by their size. |
| Methods, constants and variables in the API file | Work in scripts, such as `unit.Dist(other)`. |
| `NewFake` | Runs scripts without the game, for the same gas. The bodies in the API file play the game. |
| `Instance.Lines` | Gas for each source line. |
| `Instance.Hash` | A number for all that a script remembers, for games that compare the state of two runs. rts-agent needs it. |
| `gasvm init`, `doc`, `run` | Editor support, documentation, and trying out scripts. |

**The check**

- **Host code:** the v1 example takes 93 lines of Go and the v2 example 71, of which 9 are the API file. Scripts, comments and blank lines don't count.
- **Language page:** 59 lines.

**Speed**

| Call of a game function | Time |
| --- | --- |
| Low-level `HostFunc` | 15 ns |
| Method with only ints, or with an adapter | 23 ns |
| Any other method | 205 ns |
| Method that returns 64 positions, with an adapter | 0.6 µs, and 36 gas |

The benchmarks of phase 3 have the same ratio to v1 as before.

**How it is tested**

- Values of every type cross in both directions, with and without adapters, and must come back equal and cost the same gas.
- A folder made by `gasvm init` must pass `go vet`. It was also checked once with `gopls`, which editors use.
- All fuzzers now have a game with every kind of value. They ran 2.8 million changed sources, 3.9 million changed saved files, 94,000 mixed scripts and 257,000 forged programs. Nothing was found after the fixes below.

**Bugs found on the way**

- `Load` from phase 3 rejected valid programs with a loop that starts with a game call. Fixed.
- A forged program could crash the host while values were copied. Fixed: it now ends the run with `ErrInternal`.

**Known gaps**

- The copying uses `unsafe`, to avoid reflection for each value. Offsets and types come from `reflect`, once for each method.
- Programs get larger. The v2 example is 8.1 MB and the v1 example 3.4 MB.
- Matching methods by name makes Go's linker keep all exported methods of the program.
- Gas for each line needs a program that was compiled, not loaded.
- `gasvm run` can only pass ints, floats, bools and strings as arguments.

## Phase 5 findings

The port of rts-agent is under way. Its first findings, and what changed in v2:

| Finding | Now |
| --- | --- |
| Methods that return an error are ten times slower | A failed `Charge` ends the run by itself, and `Call.Fail` does so for other errors. Neither needs an error result. Methods with a `*Call` and one or two ints are fast without an adapter. |
| Adapters end at three parameters | `F4` and `P4` |
| Calls cost less gas than they take time | The default price is 15 instead of 1, and the README says what a price has to cover. |
| Package variables can call the game before it begins | An error, when compiling if the call is in the variable's own value, and otherwise in `NewInstance`. |
| The reference is long and has no groups | One line for each function, and sections. That of rts-agent went from 1,558 to 372 lines. |
| `slices.Clone` and others are missing | `Clone`, `Equal`, `Concat`, `Insert` and `Delete` |
| The language page is wrong with `KeepFailed` | It says that the game may differ. |
| `gas.Log` looks like it works where the game ignores it | The page has the signatures of `gas` and `nn`, and says that the game decides where the text appears. |
| Comments on constants and types come after them in the reference | They come first. |
| A bot can't be split into files, and bots can't share code | Left out. One file is easier to submit, save and hand to an AI, and the limits don't depend on it. |

Compiling takes 10 to 15 times as long as in v1, 23 ms for the largest script. That stays as it is, because a program is compiled once and can be saved.

## Decisions to confirm

The plan assumes the first option in each row.

| Question | Assumed | Alternative |
| --- | --- | --- |
| Interfaces in 2.0? | No, later | Yes. Closer to "just Go", but a larger Phase 2. |
| Failed run | Undo package variables | Keep them. Better for scripts that think until the gas runs out. |
| `int` size | 64-bit, like Go | 32-bit, like v1. Would be one more difference to document. |
| Gas prices | One fixed list | Configurable per game, as in v1. Each game must then document its own. |
