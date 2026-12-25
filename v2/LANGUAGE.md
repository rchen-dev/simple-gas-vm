# Script language

<!-- Generated from features.go by go test -run LanguagePage -update. -->

**Scripts are Go.** If it compiles in Go and is not listed here, it works here.

```go
package bot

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
```

## Not available

| Missing | Use instead |
| --- | --- |
| Goroutines and select | plain code, because a script is one thread |
| Channels | slices |
| Defer | plain code |
| Recover | checks before the error, because an error ends the run |
| Interfaces | named types and switch |
| Declaring generic functions and types | specific types; calling generic functions is fine |
| Range over functions | range over a slice |
| Complex numbers | two floats |
| Uintptr | uint64 |
| Print and println | gas.Log |
| Other packages | The ones below |

## Packages

| Package | What it has |
| --- | --- |
| `cmp` | `Compare`, `Less` |
| `gas` | `Left`, `Log` |
| `math` | `Abs`, `Acos`, `Asin`, `Atan`, `Atan2`, `Ceil`, `Cos`, `Exp`, `Floor`, `Hypot`, `Inf`, `IsInf`, `IsNaN`, `Log`, `Max`, `Min`, `Mod`, `NaN`, `Pow`, `Round`, `Sin`, `Sqrt`, `Tan`, `Tanh`, `Trunc`, and the usual constants |
| `nn` | `Dense` |
| `slices` | `Contains`, `ContainsFunc`, `Index`, `IndexFunc`, `Max`, `Min`, `Reverse`, `Sort`, `SortFunc`, `SortStableFunc` |
| `strconv` | `Itoa` |
| `strings` | `Contains`, `HasPrefix`, `HasSuffix`, `Index`, `Join`, `Repeat`, `Split` |

## Different from normal Go

- Maps iterate in the order in which keys were added.
- Package variables last between runs. If a run fails, their changes are undone.
- The game limits how much they may hold.
- `panic` takes a string.
- Converting a float that does not fit an integer gives the nearest one that does, and 0 for NaN.
- `slices.SortFunc` keeps the order of equal elements.
- Going over the limit of gas, memory or call depth ends the run.

## Cost

A simple operation costs 1 gas. Constants, and variables with constant elements such as weights, are free. A `switch` on constants costs the same whichever case matches, and so does an `if` chain that compares one value with constants. Allocating, copying and text cost more the bigger they are. `gas.Left()` tells what remains.
