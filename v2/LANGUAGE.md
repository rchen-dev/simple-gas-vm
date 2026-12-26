# Script language
<!-- Generated from features.go by go test -run LanguagePage -update. -->

**Scripts are Go.** If it compiles in Go and is not listed here, it works here.

```go
package bot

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
| Print and println | gas.Log, if the game shows it |

## Packages, and what they have

- `math`: `Abs`, `Acos`, `Asin`, `Atan`, `Atan2`, `Ceil`, `Cos`, `Exp`, `Floor`, `Hypot`, `Inf`, `IsInf`, `IsNaN`, `Log`, `Max`, `Min`, `Mod`, `NaN`, `Pow`, `Round`, `Sin`, `Sqrt`, `Tan`, `Tanh`, `Trunc`, and the usual constants
- `slices`: `Clone`, `Concat`, `Contains`, `ContainsFunc`, `Delete`, `Equal`, `Index`, `IndexFunc`, `Insert`, `Max`, `Min`, `Reverse`, `Sort`, `SortFunc`, `SortStableFunc`
- `strings`: `Contains`, `HasPrefix`, `HasSuffix`, `Index`, `Join`, `Repeat`, `Split`
- `cmp`: `Compare`, `Less`; `gas`: `Left() int`, `Log(message string)`; `nn`: `Dense(out, w, b, in []float32)`; `strconv`: `Itoa`. `gas.Left` returns the gas that is left. `gas.Log` sends text to the game, which decides where it appears, if at all. `nn.Dense` sets each `out[o]` to `b[o]` plus the sum of `w[o*len(in)+i]*in[i]`.

## Different from normal Go

- Maps iterate in the order in which keys were added.
- Package variables last between runs, and the game limits their size. If a run fails, their changes are undone, unless the game says otherwise.
- Slices that the game returns are copies.
- `panic` takes a string. It ends the run, and so does going over the limit of gas, memory or call depth.
- Converting a float that does not fit an integer gives the nearest one that does, and 0 for NaN.
- `slices.SortFunc` keeps the order of equal elements.
- A simple operation costs 1 gas. Allocating, copying and text cost more the bigger they are. Constants, and variables with constant elements such as weights, are free. A `switch` on constants costs the same whichever case matches.
