# Simple Gas VM

> Version 2, whose scripts are ordinary Go, is under development in [v2](v2/README.md).

An importable Go library for compiling and running small, gas-metered decision scripts. The host supplies domain-specific constants and functions, controls the budget, and owns any external state.

```sh
go get github.com/rchen-dev/simple-gas-vm
go run ./examples/decision
```

The [runnable example](examples/decision/main.go) registers `see_friend`, `wave`, and `turn`, then compiles this script and runs it from saved bytecode. A scout pays less for `see_friend` than a regular entity.

```go
for gas_left() > 16 {
    if see_friend() {
        wave()
        return
    }
    turn(left)
}
```

## Go API

- Construct a VM with `gasvm.New(gasvm.Config{...})`. Register constants as `map[string]gasvm.Value` and helpers as `map[string]gasvm.HostFunc`. Set `Config.Caller` to the entity running the script. Host callbacks can access it through `call.VM.Caller()`.
- Compile source with `vm.Compile(source)`. Save a program with `program.MarshalBinary()` and load it with `gasvm.Load(data)`. Bytecode includes a format version, embedded constant values, and the names and signatures of the host calls it uses. A compatible VM can use different callers, callback implementations, and gas costs with the same program.
- Execute with `vm.Run(ctx, program, "", budget)`. Pass an entry name and typed arguments to invoke a named entry. `Result` reports both the return value and gas spent, including gas spent before an error.
- Cancel the context or set a deadline to stop a run between instructions. Host callbacks can stop their own work by observing `CallContext.Context`.
- Share a compiled program across VM instances. Concurrent runs have independent locals, stacks, and budgets. Synchronize shared state in host callbacks as needed.

## Script language

- Values are signed 32-bit `int` (also spelled `int32`), `bool`, 32-bit `float` (also `float32`), and `coord`, a pair of ints. See [Floats, arrays and tables](#floats-arrays-and-tables) and [Coordinates](#coordinates). Integer arithmetic wraps, right shifts are arithmetic, and division or remainder by zero and negative shifts fail the run.
- Scripts support scoped locals with `:=`, assignment, compound assignment, `++` and `--`, and Go operator precedence. Logical `&&` and `||` short-circuit. Locals live for one run.
- Control flow includes `if`/`else`, condition-only and three-clause `for` loops, `switch` with multiple expressions per case and optional `default`, unlabeled `break` and `continue`, and `return`. A switch evaluates its tag once and tests cases in order, exiting after the first match.
- The top-level script may return a value or finish without one. Put named entries after top-level statements. For example, `entry decide(square int) bool { return threats(square) == 0 }` defines a host-callable entry with one argument and one result. Entries may also omit a return type. Script calls are limited to Go-registered helpers and `gas_left()`.
- Declare script constants in Go through `Config.Constants`. They are available as bare identifiers, such as `left` in the example, also as elements of constant tables. Scripts cannot declare constants of their own.

## Floats, arrays and tables

- `float` is IEEE 754 binary32. `+ - * /`, comparisons and unary minus work on floats. Mixing int and float needs an explicit `float(x)` or `int(x)`. `int(f)` truncates toward zero, maps NaN to 0 and saturates at the int32 limits. Float division by zero yields Inf or NaN and is not an error. NaNs are canonicalized. `tanh(f)` is a built-in. Host constants, host function parameters and results, entry arguments, and `Value` (`FloatValue`, `Float32`) all support floats.
- Fixed-size local arrays: `h := [64]float{}` or `var h [64]float`, then `h[i]`, `h[i] = v`, `h[i] += v`, `len(h)`. In an int array, `h[i]++` and `h[i]--` mean `h[i] += 1` and `h[i] -= 1`: `i` is evaluated once, with the same bounds check and the same gas. An index outside the array fails the run with `ErrIndexOutOfRange`. Each element uses one local slot (65,536 slots per entry).
- Constant tables: a top-level statement with elements, `w := [...]float{0.5, -1, 2}` or `var w = [3]int{1, 2, 3}`, defines a read-only array shared by every entry in the program. Elements are anything known when compiling: literals, host constants, and constant expressions of them, as in `[...]int{unit_tank, unit_tank * 2}` or `[...]coord{base + coord(1, 0)}`. A literal in a float table may be written as an int; anything else needs the table's type, so write `float(n)` for an int constant. Locals, array and table elements, host functions, live values and `gas_left()` are only known when the script runs, so the compiler refuses them. `[N]` is an integer literal, and may exceed the element count to zero-pad. Tables are stored in the bytecode (up to 1,048,576 elements each), so loops over trained weights stay small. `w[i]` costs one table opcode, with the same bounds check.
- `dense(out, w, b, in)` computes one fully connected layer: `out[o] = b[o] + sum_i w[o*len(in)+i] * in[i]`. `out` and `in` are different local float arrays; `w` and `b` are float tables of length `len(out)*len(in)` and `len(out)`. Shapes are checked at compile and load time. It costs the `OpDense` price plus `Config.DenseWeightCost` per weight (default 1), charged before the layer runs. Multiply and add are never fused, so a layer gives the same bits on every architecture.
- `Config.Dense` lets a tool that trains nets watch every `dense` layer: the names of its tables, its input and its output, which the hook may change. Leave it nil wherever results must be reproducible.
- Bytecode version 2 adds a table section. Version 1 bytecode still loads. Programs that use coordinates need v1.2 or later to load; all others are encoded as before.
- Float `tanh` uses Go's `math.Tanh` and the other float operations are plain float32 arithmetic, so results are reproducible on the same architecture. A compiler that fuses multiply-add on another architecture could differ in the last bit.

## Coordinates

- `coord(x, y)` makes a coordinate from two ints. `p.x` and `p.y` read its parts, and `p.x = 3`, `p.y += 2` and `p.x++` change one part of a local.
- `p + q`, `p - q`, `-p`, `p * n` and `p / n` work on both parts at once and follow the rules of int arithmetic. `p == q` and `p != q` compare both parts. The int in `p * n` goes on the right.
- Coordinates work wherever other values do: locals, arrays (`path := [8]coord{}`), constant tables (`posts := [...]coord{coord(1, 2), coord(3, 4)}`), `switch`, entry arguments and results, and host constants, parameters and results. In Go, use `CoordValue(x, y)` and `value.Coord()`.
- Each operation is one opcode, so `p + q` costs as much as adding two ints.

## Host data

- `Config.Constants` are compiled into programs and take part in constant folding.
- `Config.Tables` are read-only arrays, which scripts use like their own constant tables: `starts[i]`, `len(starts)`. They are compiled into the programs that use them.
- `HostFunc.Live` points to a value that the host owns and may change, even from a callback during a run. Scripts read it like a function without arguments, as in `ammo()`, and always see the current value. No callback runs and the call opcode is not charged, so a live value costs exactly its `Gas`, which may be 0.

To make constants free as well, set the costs of `OpPushInt`, `OpPushBool`, `OpPushFloat` and `OpPushCoord` to 0. Literals are then free too.

## Metering and limits

Every opcode defaults to one gas. Set `Config.Costs` to override individual opcodes, including setting a cost to zero. `gas_left()` has zero additional helper cost and reports the budget after paying for its own opcode. The run budget is at most `gasvm.MaxGas` so its value fits an `int32`.

A registered helper adds its fixed `Gas` cost or the amount returned by `Quote`. The VM first charges the call opcode, then quotes using the caller and arguments, then charges the full helper cost before invoking `Run`. If the helper charge exceeds the remaining budget, its action never starts. Quotes should be cheap and read-only. The host owns side effects already performed by callbacks when a later instruction fails.

The compiler rejects unconditional or constant-true loops with no reachable `break` or `return`. For state-dependent conditions or exits it relies on runtime gas. The compiler caps nesting at 64. When a Go helper starts a nested run, pass its `CallContext.Context` to enforce the 64-run depth limit. A custom schedule that allows 65,536 consecutive instructions without charging gas halts with `ErrNoGasProgress`.

See [compiler optimizations](docs/optimizations.md) for details on bytecode size and how optimization affects gas.
