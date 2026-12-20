// Package gasvm compiles and runs gas-metered decision scripts.
package gasvm

import (
	"context"
	"errors"
	"fmt"
	"go/token"
	"math"
)

type Type uint8

const (
	Void Type = iota
	Int
	Bool
	Float
	Coord
)

func (t Type) String() string {
	switch t {
	case Void:
		return "void"
	case Int:
		return "int"
	case Bool:
		return "bool"
	case Float:
		return "float"
	case Coord:
		return "coord"
	default:
		return "invalid"
	}
}

// Value holds a signed 32-bit integer, a boolean, a 32-bit float, a coordinate,
// or a void result. Floats are stored as their IEEE 754 bits.
type Value struct {
	t Type
	n int32 // x of a coordinate
	y int32 // zero unless t is Coord
}

// CoordValue returns the pair (x, y).
func CoordValue(x, y int32) Value { return Value{Coord, x, y} }

// Coord returns both parts of the value when it has type Coord.
func (v Value) Coord() (x, y int32, ok bool) { return v.n, v.y, v.t == Coord }

// FloatValue wraps f. NaNs are canonicalized so results do not depend on the
// payload an architecture happens to produce.
func FloatValue(f float32) Value {
	if f != f {
		return Value{t: Float, n: 0x7fc00000}
	}
	return Value{t: Float, n: int32(math.Float32bits(f))}
}

// Float32 returns the value as a float32 when it has type Float.
func (v Value) Float32() (float32, bool) { return v.float(), v.t == Float }
func (v Value) float() float32           { return math.Float32frombits(uint32(v.n)) }

func IntValue(n int32) Value { return Value{t: Int, n: n} }
func BoolValue(b bool) Value {
	if b {
		return Value{t: Bool, n: 1}
	}
	return Value{t: Bool}
}
func (v Value) Type() Type           { return v.t }
func (v Value) Int32() (int32, bool) { return v.n, v.t == Int }
func (v Value) Bool() (bool, bool)   { return v.n != 0, v.t == Bool }

// CallContext provides the calling VM, its entity, and the active gas budget.
// Pass Context to nested Run calls so the run-depth limit applies.
type CallContext struct {
	Context context.Context
	VM      *VM
	GasLeft uint32
}

type HostFunc struct {
	Params []Type
	Result Type
	Gas    uint32
	// Quote, when set, replaces Gas. It should do bounded, read-only work.
	// Run is called only after the entire quoted charge has been paid.
	Quote func(CallContext, []Value) (uint32, error)
	Run   func(CallContext, []Value) (Value, error)
	// Live, when set, makes the function a plain read of a value that the host
	// owns. Params must be empty, Result must be the type of the value, and Run
	// and Quote must be nil. A read costs Gas and nothing for the call itself,
	// so with Gas 0 it is free. The host may change the value between runs and
	// from its callbacks, but not its type, and not while another goroutine
	// runs this VM.
	Live *Value
}

type Config struct {
	Caller    any
	Constants map[string]Value
	// Tables are read-only arrays that scripts use like constant tables of their
	// own. The elements of a table must have one type. Like constants, they are
	// copied into the programs that use them.
	Tables    map[string][]Value
	Functions map[string]HostFunc
	// Costs overrides the default cost of one gas per instruction.
	// Zero is allowed. MaxFreeInstructions bounds execution without gas usage.
	Costs map[Opcode]uint32
	// DenseWeightCost is the gas charged per weight by dense, on top of the
	// cost of OpDense itself. Nil means DefaultDenseWeightCost.
	DenseWeightCost *uint32
	// Dense, if set, sees every dense layer right after it runs, and may change
	// its output. It is meant for tools that train nets: recording what a net
	// saw, or steering what it chose. Runs that must give the same result for
	// everyone leave it nil.
	Dense func(DenseCall)
}

// DenseCall describes a dense layer that has just run, for Config.Dense.
type DenseCall struct {
	// Weights and Biases name the tables of the layer. They are empty for
	// programs loaded from bytecode, which do not keep names.
	Weights, Biases string
	In              []float32 // the input, not to be changed
	Out             []float32 // the output; changes are written back
}

// DefaultDenseWeightCost is the gas per weight when Config.DenseWeightCost is nil.
const DefaultDenseWeightCost = 1

type VM struct {
	caller    any
	constants map[string]Value
	tables    map[string]table
	functions map[string]HostFunc
	costs     [opcodeCount]uint32
	weight    uint32 // gas per dense weight
	dense     func(DenseCall)
}

func (vm *VM) Caller() any { return vm.caller }

func New(cfg Config) (*VM, error) {
	vm := &VM{
		caller: cfg.Caller, constants: make(map[string]Value, len(cfg.Constants)),
		functions: make(map[string]HostFunc, len(cfg.Functions)),
		tables:    make(map[string]table, len(cfg.Tables)),
		weight:    DefaultDenseWeightCost,
		dense:     cfg.Dense,
	}
	if cfg.DenseWeightCost != nil {
		vm.weight = *cfg.DenseWeightCost
	}
	for op := range vm.costs {
		vm.costs[op] = 1
	}
	for op, gas := range cfg.Costs {
		if op >= opcodeCount {
			return nil, fmt.Errorf("invalid opcode %d in gas schedule", op)
		}
		vm.costs[op] = gas
	}
	for name, value := range cfg.Constants {
		if !validName(name) || !isValueType(value.t) {
			return nil, fmt.Errorf("invalid constant %q", name)
		}
		vm.constants[name] = value
	}
	for name, values := range cfg.Tables {
		tab, ok := newTable(values)
		if !ok || !validName(name) {
			return nil, fmt.Errorf("invalid table %q", name)
		}
		if _, ok := vm.constants[name]; ok {
			return nil, fmt.Errorf("duplicate host name %q", name)
		}
		vm.tables[name] = tab
	}
	for name, fn := range cfg.Functions {
		if !validName(name) || (fn.Run == nil) == (fn.Live == nil) || !validSignature(fn.Params, fn.Result) {
			return nil, fmt.Errorf("invalid host function %q", name)
		}
		if fn.Live != nil && (len(fn.Params) != 0 || fn.Quote != nil || fn.Result == Void || fn.Live.t != fn.Result) {
			return nil, fmt.Errorf("invalid live value %q", name)
		}
		_, constant := vm.constants[name]
		if _, ok := vm.tables[name]; ok || constant {
			return nil, fmt.Errorf("duplicate host name %q", name)
		}
		fn.Params = append([]Type(nil), fn.Params...)
		vm.functions[name] = fn
	}
	return vm, nil
}

func validName(name string) bool {
	if len(name) > maxItems {
		return false
	}
	switch name {
	case "_", "entry", "int", "int32", "bool", "float", "float32", "coord", "true", "false", "gas_left", "tanh", "len", "dense":
		return false
	default:
		return token.IsIdentifier(name)
	}
}

func isValueType(t Type) bool { return t >= Int && t <= Coord }

func validSignature(params []Type, result Type) bool {
	if len(params) > maxItems || result > Coord {
		return false
	}
	for _, t := range params {
		if !isValueType(t) {
			return false
		}
	}
	return true
}

const (
	MaxNesting          = 64
	MaxRunDepth         = 64
	MaxGas              = math.MaxInt32
	MaxFreeInstructions = 65536
)

var (
	ErrOutOfGas        = errors.New("out of gas")
	ErrDivisionByZero  = errors.New("division by zero")
	ErrNegativeShift   = errors.New("negative shift count")
	ErrRunDepth        = errors.New("maximum run depth exceeded")
	ErrNoGasProgress   = errors.New("too many instructions without spending gas")
	ErrInvalidBytecode = errors.New("invalid bytecode")
	ErrIndexOutOfRange = errors.New("index out of range")
)

type Result struct {
	Value   Value
	GasUsed uint32
}

type runDepthKey struct{}

// Run executes the selected entry point. The empty name selects the top-level
// script. GasUsed includes only successful charges, even when the run fails.
// Cancellation is checked before execution and between instructions. Host
// callbacks must observe CallContext.Context to stop while they are running.
// The host owns any external effects produced by its callbacks.
func (vm *VM) Run(ctx context.Context, p *Program, entryName string, budget uint32, args ...Value) (Result, error) {
	var result Result
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	depth, _ := ctx.Value(runDepthKey{}).(int)
	if depth >= MaxRunDepth {
		return result, ErrRunDepth
	}
	ctx = context.WithValue(ctx, runDepthKey{}, depth+1)
	if budget > MaxGas {
		return result, fmt.Errorf("gas budget exceeds %d", MaxGas)
	}
	if p == nil {
		return result, ErrInvalidBytecode
	}
	entry, ok := p.entries[entryName]
	if !ok {
		return result, fmt.Errorf("unknown entry %q", entryName)
	}
	if !matches(args, entry.params) {
		return result, fmt.Errorf("arguments do not match entry %q", entryName)
	}
	hosts := make([]HostFunc, len(p.hosts))
	for i, ref := range p.hosts {
		fn, ok := vm.functions[ref.name]
		if !ok || fn.Result != ref.result || !sameTypes(fn.Params, ref.params) {
			return result, fmt.Errorf("host function %q has no matching registration", ref.name)
		}
		hosts[i] = fn
	}
	locals := make([]Value, len(entry.locals))
	for i, t := range entry.locals {
		locals[i].t = t
	}
	copy(locals, args)
	stack := make([]Value, 0, entry.stackSize)
	charge := func(cost uint32) bool {
		if cost > budget-result.GasUsed {
			return false
		}
		result.GasUsed += cost
		return true
	}
	pop := func() Value {
		top := len(stack) - 1
		v := stack[top]
		stack = stack[:top]
		return v
	}
	var lastGas uint32
	free := 0
	for pc := 0; ; {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if result.GasUsed != lastGas {
			lastGas, free = result.GasUsed, 0
		}
		if free == MaxFreeInstructions {
			return result, ErrNoGasProgress
		}
		free++
		ins := entry.code[pc]
		if ins.op == OpCall {
			if fn := &hosts[ins.arg]; fn.Live != nil {
				if !charge(fn.Gas) {
					return result, ErrOutOfGas
				}
				v := *fn.Live
				if v.t != fn.Result {
					return result, fmt.Errorf("%s holds %s, expected %s", p.hosts[ins.arg].name, v.t, fn.Result)
				}
				stack = append(stack, v)
				pc++
				continue
			}
		}
		if !charge(vm.costs[ins.op]) {
			return result, ErrOutOfGas
		}
		pc++
		switch ins.op {
		case OpPushInt:
			stack = append(stack, IntValue(int32(ins.arg)))
		case OpPushBool:
			stack = append(stack, BoolValue(ins.arg != 0))
		case OpLoad:
			stack = append(stack, locals[ins.arg])
		case OpStore:
			locals[ins.arg] = pop()
		case OpPop:
			pop()
		case OpJump:
			pc = ins.arg
		case OpJumpFalse, OpJumpTrue:
			if (pop().n != 0) == (ins.op == OpJumpTrue) {
				pc = ins.arg
			}
		case OpAndThen, OpOrElse:
			truth := stack[len(stack)-1].n != 0
			if truth == (ins.op == OpOrElse) {
				pc = ins.arg
			} else {
				pop()
			}
		case OpPushFloat:
			stack = append(stack, Value{t: Float, n: int32(ins.arg)})
		case OpPushCoord:
			stack = append(stack, CoordValue(int32(ins.arg), int32(ins.n)))
		case OpLoadIdx:
			i := pop().n
			if i < 0 || int(i) >= ins.n {
				return result, ErrIndexOutOfRange
			}
			stack = append(stack, locals[ins.arg+int(i)])
		case OpStoreIdx:
			v := pop()
			i := pop().n
			if i < 0 || int(i) >= ins.n {
				return result, ErrIndexOutOfRange
			}
			locals[ins.arg+int(i)] = v
		case OpTable:
			tab := p.tables[ins.arg]
			i := pop().n
			if i < 0 || int(i) >= len(tab.data) {
				return result, ErrIndexOutOfRange
			}
			stack = append(stack, tab.at(int(i)))
		case OpDense:
			cost := uint64(vm.weight) * uint64(ins.d.nIn) * uint64(ins.d.nOut)
			if cost > uint64(budget-result.GasUsed) || !charge(uint32(cost)) {
				return result, ErrOutOfGas
			}
			ins.d.run(locals, p.tables)
			if vm.dense != nil {
				p.observe(vm.dense, ins.d, locals)
			}
		case OpGasLeft:
			stack = append(stack, IntValue(int32(budget-result.GasUsed)))
		case OpCall:
			fn := hosts[ins.arg]
			n := len(stack) - len(fn.Params)
			callArgs := append([]Value(nil), stack[n:]...)
			stack = stack[:n]
			call := CallContext{ctx, vm, budget - result.GasUsed}
			extra := fn.Gas
			if fn.Quote != nil {
				var err error
				extra, err = fn.Quote(call, append([]Value(nil), callArgs...))
				if err != nil {
					return result, fmt.Errorf("quoting %s: %w", p.hosts[ins.arg].name, err)
				}
			}
			if err := ctx.Err(); err != nil {
				return result, err
			}
			if !charge(extra) {
				return result, ErrOutOfGas
			}
			call.GasLeft = budget - result.GasUsed
			value, err := fn.Run(call, callArgs)
			if err != nil {
				return result, fmt.Errorf("calling %s: %w", p.hosts[ins.arg].name, err)
			}
			if value.t != fn.Result {
				return result, fmt.Errorf("%s returned %s, expected %s", p.hosts[ins.arg].name, value.t, fn.Result)
			}
			if value.t != Void {
				stack = append(stack, value)
			}
		case OpReturn:
			if ins.arg != 0 {
				result.Value = pop()
			}
			return result, nil
		default:
			_, unary := operator(ins.op)
			b := pop()
			a := b
			if !unary {
				a = pop()
			}
			v, err := evaluate(ins.op, a, b)
			if err != nil {
				return result, err
			}
			stack = append(stack, v)
		}
	}
}

func matches(values []Value, types []Type) bool {
	if len(values) != len(types) {
		return false
	}
	for i, v := range values {
		if v.t != types[i] {
			return false
		}
	}
	return true
}

func sameTypes(a, b []Type) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
