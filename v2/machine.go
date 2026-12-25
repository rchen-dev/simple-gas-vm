package gasvm

import (
	"context"
	"fmt"
	"math"
	"sync"
)

// object is a piece of memory that references point to.
type object struct {
	n []uint64
	p []*object
}

const (
	window    = 1 << 16 // slots that an instruction can address
	stackSize = 2 * window
	maxDepth  = 1000
	// ctxGas is how much gas is spent between looks at the context.
	ctxGas = 1 << 16
)

// machine is the memory of one run.
type machine struct {
	n     []uint64
	p     []*object
	calls []activation
	host  Call
}

type activation struct {
	fn   *function
	pc   int
	n, p int
}

var machines = sync.Pool{New: func() any {
	return &machine{n: make([]uint64, stackSize), p: make([]*object, stackSize)}
}}

// Limits bound what an instance may use.
type Limits struct {
	// Gas is the budget of each run, and of setting up package variables.
	Gas int64
	// Memory is how many bytes a run may allocate in total. Memory that is no
	// longer in use still counts.
	Memory int64
}

// Instance is one script with its package variables. It must not be used by
// two goroutines at once.
type Instance struct {
	program *Program
	host    any
	limits  Limits
	globals *object
}

// Result is what a run returned and used.
type Result struct {
	Values     []any
	GasUsed    int64
	MemoryUsed int64
}

// Call gives a host function its arguments and takes its results. Arguments
// and results are counted from 0, and structs and arrays are counted part by
// part.
type Call struct {
	Context context.Context
	Host    any
	fuel    int64
	n       []uint64
}

func (c *Call) Int(i int) int64             { return int64(c.n[i]) }
func (c *Call) Float32(i int) float32       { return math.Float32frombits(uint32(c.n[i])) }
func (c *Call) Float64(i int) float64       { return math.Float64frombits(c.n[i]) }
func (c *Call) Bool(i int) bool             { return c.n[i] != 0 }
func (c *Call) SetInt(i int, v int64)       { c.n[i] = uint64(v) }
func (c *Call) SetFloat32(i int, v float32) { c.n[i] = uint64(math.Float32bits(v)) }
func (c *Call) SetFloat64(i int, v float64) { c.n[i] = math.Float64bits(v) }
func (c *Call) SetBool(i int, v bool)       { c.n[i] = b2u(v) }

// GasLeft is what remains of the budget.
func (c *Call) GasLeft() int64 { return c.fuel }

// Charge takes gas for work that depends on the arguments. Charge before
// acting, and return the error if there is one.
func (c *Call) Charge(gas int64) error {
	if gas < 0 || gas > c.fuel {
		return ErrOutOfGas
	}
	c.fuel -= gas
	return nil
}

// NewInstance sets up the package variables of a script. host is what host
// functions find in Call.Host.
func (p *Program) NewInstance(host any, limits Limits) (*Instance, error) {
	if limits.Gas < 0 || limits.Memory < 0 || limits.Memory > maxSlots*slotBytes {
		return nil, fmt.Errorf("invalid limits")
	}
	i := &Instance{program: p, host: host, limits: limits,
		globals: &object{make([]uint64, p.globals.n), make([]*object, p.globals.p)}}
	if _, err := i.run(context.Background(), p.init, nil, nil); err != nil {
		return nil, err
	}
	return i, nil
}

// Run calls an exported function of the script. Arguments must have the basic
// types that the function declares.
func (i *Instance) Run(ctx context.Context, name string, args ...any) (Result, error) {
	e, ok := i.program.entries[name]
	if !ok {
		return Result{}, fmt.Errorf("script has no exported function %s with only numbers and bools", name)
	}
	if len(args) != len(e.params) {
		return Result{}, fmt.Errorf("%s takes %d arguments, not %d", name, len(e.params), len(args))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var in [8]uint64
	slots := in[:0]
	for j, a := range args {
		v, kind := encode(a)
		if kind != e.params[j] {
			return Result{}, fmt.Errorf("argument %d of %s has the wrong type %T", j+1, name, a)
		}
		slots = append(slots, v)
	}
	return i.run(ctx, e.fn, slots, e.results)
}

func encode(v any) (uint64, int32) {
	switch v := v.(type) {
	case bool:
		return b2u(v), kBool
	case int:
		return uint64(v), kInt64
	case int8:
		return uint64(v), kInt8
	case int16:
		return uint64(v), kInt16
	case int32:
		return uint64(v), kInt32
	case int64:
		return uint64(v), kInt64
	case uint:
		return uint64(v), kUint64
	case uint8:
		return uint64(v), kUint8
	case uint16:
		return uint64(v), kUint16
	case uint32:
		return uint64(v), kUint32
	case uint64:
		return v, kUint64
	case float32:
		return uint64(math.Float32bits(v)), kFloat32
	case float64:
		return math.Float64bits(v), kFloat64
	}
	return 0, -1
}

func decode(v uint64, kind int32) any {
	switch kind {
	case kBool:
		return v != 0
	case kFloat32:
		return math.Float32frombits(uint32(v))
	case kFloat64:
		return math.Float64frombits(v)
	case kUint8, kUint16, kUint32, kUint64:
		return v
	}
	return int64(v)
}

func b2u(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func f32(v uint64) float32  { return math.Float32frombits(uint32(v)) }
func f64(v uint64) float64  { return math.Float64frombits(v) }
func uf32(v float32) uint64 { return uint64(math.Float32bits(v)) }
func uf64(v float64) uint64 { return math.Float64bits(v) }

func (i *Instance) run(ctx context.Context, fn int, args []uint64, results []int32) (Result, error) {
	var res Result
	if err := ctx.Err(); err != nil {
		return res, err
	}
	m := machines.Get().(*machine)
	copy(m.n, args)
	fuel, mem, high, err := m.exec(ctx, i, i.program.funcs[fn])
	res.GasUsed = i.limits.Gas - fuel
	res.MemoryUsed = i.limits.Memory - mem
	if err == nil {
		for j, kind := range results {
			res.Values = append(res.Values, decode(m.n[j], kind))
		}
	}
	// Do not keep the script's objects alive.
	clear(m.p[:min(high, len(m.p))])
	m.calls = m.calls[:0]
	m.host = Call{}
	machines.Put(m)
	return res, err
}

// grow makes room for a frame at n, p and the window after it.
func (m *machine) grow(n, p int) {
	if need := n + window; need > len(m.n) {
		m.n = append(m.n, make([]uint64, need)...)
	}
	if need := p + window; need > len(m.p) {
		m.p = append(m.p, make([]*object, need)...)
	}
}

// recharge handles a price that fuel does not cover. It looks at the context
// and moves gas from the reserve to the fuel. The helpers of exec take and
// return its variables, because closures would force them out of registers.
func recharge(ctx context.Context, cost, fuel, reserve int64) (int64, int64, error) {
	if cost > fuel+reserve {
		return fuel, reserve, ErrOutOfGas
	}
	if err := ctx.Err(); err != nil {
		return fuel, reserve, err
	}
	fuel += reserve - cost
	reserve = 0
	if ctx.Done() != nil && fuel > ctxGas {
		fuel, reserve = ctxGas, fuel-ctxGas
	}
	return fuel, reserve, nil
}

// alloc makes an object and returns what remains of mem.
func alloc(slots layout, mem int64) (*object, int64, error) {
	size := int64(slots.slots())*slotBytes + objectBytes
	if size > mem {
		return nil, mem, ErrOutOfMemory
	}
	o := &object{}
	if slots.n > 0 {
		o.n = make([]uint64, slots.n)
	}
	if slots.p > 0 {
		o.p = make([]*object, slots.p)
	}
	return o, mem - size, nil
}

// slice is a slice value outside the frame.
type slice struct {
	o      *object
	off    uint64
	n, cap int64
}

func sliceAt(r *[window]uint64, q *[window]*object, at layout) slice {
	return slice{q[uint16(at.p)], r[uint16(at.n)], int64(r[uint16(at.n+1)]), int64(r[uint16(at.n+2)])}
}

// growth is the capacity a slice gets to hold need elements.
func growth(s slice, need int64) int64 { return max(need, 2*s.cap, 4) }

// regrown copies s to a new object of the given capacity.
func regrown(s slice, elem layout, capacity, mem int64) (slice, int64, error) {
	o, mem, err := alloc(elem.times(int(capacity)), mem)
	if err != nil {
		return s, mem, err
	}
	if s.o != nil {
		n, p := int(uint32(s.off)), int(s.off>>32)
		copy(o.n, s.o.n[n:n+int(s.n)*elem.n])
		copy(o.p, s.o.p[p:p+int(s.n)*elem.p])
	}
	return slice{o, 0, s.n, capacity}, mem, nil
}

// exec runs fn with its arguments at the start of the stack, and leaves its
// results there. high is where the used part of the reference stack ends.
//
// r and q are windows on the stack at the current frame. Their length is fixed
// at 1<<16 and operands are uint16, so Go needs no bounds checks on slots and
// no instruction can reach outside the window.
func (m *machine) exec(ctx context.Context, in *Instance, fn *function) (left, mem int64, high int, err error) {
	var (
		funcs   = in.program.funcs
		hosts   = in.program.env.funcs
		globals = in.globals
		code    = fn.code
		pc      = 0
		nb, pb  = 0, 0
		r       = (*[window]uint64)(m.n)
		q       = (*[window]*object)(m.p)
	)
	mem = in.limits.Memory
	// fuel is what may be spent before the next look at the context, and
	// reserve is the rest of the budget.
	fuel, reserve := in.limits.Gas, int64(0)
	done := ctx.Done()
	if done != nil && fuel > ctxGas {
		fuel, reserve = ctxGas, fuel-ctxGas
	}
	high = fn.frame.p
	fn.enter(r, q)

loop:
	for {
		pc, fuel = fast(code, pc, r, q, globals, fuel)
		i := &code[pc]
		pc++
		switch i.op {
		// The fast loop stops at an instruction that it cannot complete. For
		// those that it knows, only the reason is left to find.
		case opGas:
			if fuel, reserve, err = recharge(ctx, int64(i.imm), fuel, reserve); err != nil {
				break loop
			}
		case opJmp, opJnz, opJz, opJeq, opJne, opJlt, opJle, opJltu, opJleu:
			// The jump is taken, but fuel does not cover the target.
			if fuel, reserve, err = recharge(ctx, int64(i.e), fuel, reserve); err != nil {
				break loop
			}
			pc = int(i.imm)
		case opDivS, opDivU, opRemS, opRemU:
			err = ErrDivisionByZero
			break loop
		case opShiftCount:
			err = ErrNegativeShift
			break loop
		case opLdP, opStP:
			err = ErrNilPointer
			break loop
		case opLdFi, opStFi, opLdS, opStS:
			err = ErrIndexOutOfRange
			break loop

		case opCall:
			if len(m.calls) >= maxDepth {
				err = ErrCallDepth
				break loop
			}
			m.calls = append(m.calls, activation{fn, pc, nb, pb})
			fn = funcs[i.imm]
			code, pc = fn.code, 0
			nb += int(i.a)
			pb += int(i.b)
			if nb+window > len(m.n) || pb+window > len(m.p) {
				m.grow(nb, pb)
			}
			high = max(high, pb+fn.frame.p)
			r = (*[window]uint64)(m.n[nb:])
			q = (*[window]*object)(m.p[pb:])
			fn.enter(r, q)
		case opRet:
			top := len(m.calls) - 1
			if top < 0 {
				break loop
			}
			a := &m.calls[top]
			fn, pc, nb, pb = a.fn, a.pc, a.n, a.p
			m.calls = m.calls[:top]
			code = fn.code
			r = (*[window]uint64)(m.n[nb:])
			q = (*[window]*object)(m.p[pb:])
		case opHost:
			h := &hosts[i.imm]
			if fuel -= h.gas; fuel < 0 {
				fuel += h.gas
				if fuel, reserve, err = recharge(ctx, h.gas, fuel, reserve); err != nil {
					break loop
				}
			}
			c := &m.host
			c.Context, c.Host, c.fuel = ctx, in.host, fuel+reserve
			c.n = r[i.a:]
			if err = h.run(c); err != nil {
				fuel, reserve = c.fuel, 0
				err = fmt.Errorf("%s: %w", h.name, err)
				break loop
			}
			if spent := fuel + reserve - c.fuel; spent <= fuel {
				fuel -= spent
			} else {
				fuel, reserve = c.fuel, 0
			}
		case opGasLeft:
			r[i.a] = uint64(fuel + reserve)
		case opZero:
			clear(r[i.d : int(i.d)+int(i.a)])
			clear(q[i.e : int(i.e)+int(i.b)])
		case opFToI:
			r[i.d] = saturate(f64(r[i.a]), i.imm)
		case opMin:
			r[i.d] = minMax(r[i.a], r[i.b], i.imm, false)
		case opMax:
			r[i.d] = minMax(r[i.a], r[i.b], i.imm, true)
		case opScale:
			x := &fn.aux[i.imm]
			if r[i.a] >= uint64(x.n) {
				err = ErrIndexOutOfRange
				break loop
			}
			r[i.d] = r[i.a]*x.stride + r[i.b]
		case opLeaG:
			r[i.d], q[i.e] = fn.aux[i.imm].off+r[i.c], globals
		case opLeaP:
			o := q[i.b]
			if o == nil {
				err = ErrNilPointer
				break loop
			}
			r[i.d], q[i.e] = r[i.a]+fn.aux[i.imm].off+r[i.c], o
		case opLeaS:
			x := &fn.aux[i.imm]
			if r[i.c] >= r[i.a+1] {
				err = ErrIndexOutOfRange
				break loop
			}
			r[i.d], q[i.e] = r[i.a]+r[i.c]*x.stride+x.off, q[i.b]
		case opLdGi:
			x := &fn.aux[i.imm]
			if r[i.a] >= uint64(x.n) {
				err = ErrIndexOutOfRange
				break loop
			}
			r[i.d] = globals.n[uint32(x.off)+uint32(r[i.a])*uint32(i.e)]
		case opStGi:
			x := &fn.aux[i.imm]
			if r[i.a] >= uint64(x.n) {
				err = ErrIndexOutOfRange
				break loop
			}
			globals.n[uint32(x.off)+uint32(r[i.a])*uint32(i.e)] = r[i.d]
		case opLdFN, opStFN:
			x := &fn.aux[i.imm]
			at := r[i.c]
			n, p := x.args[0].n+int(uint32(at)), x.args[0].p+int(at>>32)
			if i.op == opLdFN {
				copy(r[i.d:int(i.d)+x.cnt.n], r[n:])
				copy(q[i.e:int(i.e)+x.cnt.p], q[p:])
			} else {
				copy(r[n:n+x.cnt.n], r[i.d:])
				copy(q[p:p+x.cnt.p], q[i.e:])
			}
		case opLdGN, opStGN, opLdPN, opStPN, opLdSN, opStSN:
			x := &fn.aux[i.imm]
			o, at := globals, x.off
			load := false
			switch i.op {
			case opLdGN, opStGN:
				at += r[i.c]
				load = i.op == opLdGN
			case opLdPN, opStPN:
				if o = q[i.b]; o == nil {
					err = ErrNilPointer
					break loop
				}
				at += r[i.a] + r[i.c]
				load = i.op == opLdPN
			default:
				if r[i.c] >= r[i.a+1] {
					err = ErrIndexOutOfRange
					break loop
				}
				o = q[i.b]
				at += r[i.a] + r[i.c]*x.stride
				load = i.op == opLdSN
			}
			n, p := int(uint32(at)), int(at>>32)
			if load {
				copy(r[i.d:int(i.d)+x.cnt.n], o.n[n:])
				copy(q[i.e:int(i.e)+x.cnt.p], o.p[p:])
			} else {
				copy(o.n[n:n+x.cnt.n], r[i.d:])
				copy(o.p[p:p+x.cnt.p], q[i.e:])
			}
		case opNew:
			var o *object
			if o, mem, err = alloc(fn.aux[i.imm].cnt, mem); err != nil {
				break loop
			}
			r[i.d], q[i.e] = 0, o
		case opMake:
			n, c := int64(r[i.a]), int64(r[i.b])
			elem := fn.aux[i.imm].cnt
			if n < 0 || n > c || c > math.MaxInt32 {
				err = fmt.Errorf("make: %w", ErrIndexOutOfRange)
				break loop
			}
			if c*int64(elem.slots())*slotBytes > mem {
				err = ErrOutOfMemory
				break loop
			}
			cost := gasSlots(int(c) * elem.slots())
			if fuel -= cost; fuel < 0 {
				fuel += cost
				if fuel, reserve, err = recharge(ctx, cost, fuel, reserve); err != nil {
					break loop
				}
			}
			var o *object
			if o, mem, err = alloc(elem.times(int(c)), mem); err != nil {
				break loop
			}
			r[i.d], r[i.d+1], r[i.d+2], q[i.e] = 0, uint64(n), uint64(c), o
		case opSlice:
			x := &fn.aux[i.imm]
			s := x.args[0]
			o, off := q[uint16(s.p)], r[uint16(s.n)]
			length, capacity := uint64(x.n), uint64(x.n)
			if x.n < 0 {
				length, capacity = r[uint16(s.n+1)], r[uint16(s.n+2)]
			} else if o == nil {
				err = ErrNilPointer
				break loop
			}
			var lo uint64
			hi, limit := length, capacity
			if x.has[0] {
				lo = r[uint16(x.args[1].n)]
			}
			if x.has[1] {
				hi = r[uint16(x.args[2].n)]
			}
			if x.has[2] {
				limit = r[uint16(x.args[3].n)]
			}
			if limit > capacity || hi > limit || lo > hi {
				err = ErrIndexOutOfRange
				break loop
			}
			r[i.d], r[i.d+1], r[i.d+2], q[i.e] = off+lo*x.stride, hi-lo, limit-lo, o
		case opAppend, opAppendVal:
			x := &fn.aux[i.imm]
			src := x.args[1]
			count := x.n
			if i.op == opAppend {
				count = int64(r[uint16(src.n+1)])
			}
			to := sliceAt(r, q, x.args[0])
			if count > 0 {
				cost := gasSlots(int(count) * x.cnt.slots())
				capacity := to.cap
				grow := to.o == nil || to.n+count > to.cap
				if grow {
					capacity = growth(to, to.n+count)
					if capacity > math.MaxInt32 || capacity*int64(x.cnt.slots())*slotBytes > mem {
						err = ErrOutOfMemory
						break loop
					}
					cost += gasSlots(int(capacity) * x.cnt.slots())
				}
				if fuel -= cost; fuel < 0 {
					fuel += cost
					if fuel, reserve, err = recharge(ctx, cost, fuel, reserve); err != nil {
						break loop
					}
				}
				if grow {
					if to, mem, err = regrown(to, x.cnt, capacity, mem); err != nil {
						break loop
					}
				}
				toN := to.o.n[int(uint32(to.off))+int(to.n)*x.cnt.n:]
				toP := to.o.p[int(to.off>>32)+int(to.n)*x.cnt.p:]
				if i.op == opAppend {
					from, at := q[uint16(src.p)], r[uint16(src.n)]
					copy(toN[:int(count)*x.cnt.n], from.n[uint32(at):])
					copy(toP[:int(count)*x.cnt.p], from.p[at>>32:])
				} else {
					copy(toN[:int(count)*x.cnt.n], r[uint16(src.n):])
					copy(toP[:int(count)*x.cnt.p], q[uint16(src.p):])
				}
				to.n += count
			}
			r[i.d], r[i.d+1], r[i.d+2], q[i.e] = to.off, uint64(to.n), uint64(to.cap), to.o
		case opCopy:
			x := &fn.aux[i.imm]
			to, from := x.args[0], x.args[1]
			count := int(min(r[uint16(to.n+1)], r[uint16(from.n+1)]))
			if count > 0 {
				cost := gasSlots(count * x.cnt.slots())
				if fuel -= cost; fuel < 0 {
					fuel += cost
					if fuel, reserve, err = recharge(ctx, cost, fuel, reserve); err != nil {
						break loop
					}
				}
				d, s := q[uint16(to.p)], q[uint16(from.p)]
				dn, sn := r[uint16(to.n)], r[uint16(from.n)]
				copy(d.n[uint32(dn):int(uint32(dn))+count*x.cnt.n], s.n[uint32(sn):])
				copy(d.p[dn>>32:int(dn>>32)+count*x.cnt.p], s.p[sn>>32:])
			}
			r[i.d] = uint64(count)
		case opMath:
			v := f64(r[i.a])
			switch i.imm {
			case mathTanh:
				v = math.Tanh(v)
			case mathSqrt:
				v = math.Sqrt(v)
			case mathAbs:
				v = math.Abs(v)
			}
			r[i.a] = uf64(v)
		case opDense:
			// out, w, b and in are four slices in a row.
			s := r[i.a:]
			nOut, nIn := s[1], s[10]
			if s[4] != nOut*nIn || s[7] != nOut {
				err = errDenseShape
				break loop
			}
			cost := int64(nOut * nIn)
			if fuel -= cost; fuel < 0 {
				fuel += cost
				if fuel, reserve, err = recharge(ctx, cost, fuel, reserve); err != nil {
					break loop
				}
			}
			if nOut > 0 {
				o := q[i.b:]
				outAt, wAt, bAt, inAt := uint64(uint32(s[0])), uint64(uint32(s[3])), uint64(uint32(s[6])), uint64(uint32(s[9]))
				if o[0] == o[3] && outAt < inAt+nIn && inAt < outAt+nOut {
					err = errDenseShape
					break loop
				}
				var in, w []uint64
				if nIn > 0 {
					in = o[3].n[inAt : inAt+nIn]
					w = o[1].n[wAt : wAt+nOut*nIn]
				}
				dense(o[0].n[outAt:outAt+nOut], w, o[2].n[bAt:bAt+nOut], in)
			}
		default:
			err = fmt.Errorf("invalid instruction %d", i.op)
			break loop
		}
	}
	if err != nil {
		line := 0
		if pc > 0 && pc <= len(fn.lines) {
			line = int(fn.lines[pc-1])
		}
		err = &RunError{fn.name, line, err}
	}
	return fuel + reserve, mem, high, err
}

// fast runs instructions until one needs more than the current frame, or
// fails. It returns the position of that instruction, which has had no effect.
// The loop has few variables, so that they stay in registers.
func fast(code []instr, pc int, r *[window]uint64, q *[window]*object, g *object, fuel int64) (int, int64) {
	for {
		i := &code[pc]
		pc++
		switch i.op {
		case opGas:
			if fuel < int64(i.imm) {
				return pc - 1, fuel
			}
			fuel -= int64(i.imm)
		case opJmp:
			goto jump
		case opJnz:
			if r[i.a] != 0 {
				goto jump
			}
		case opJz:
			if r[i.a] == 0 {
				goto jump
			}
		case opJeq:
			if r[i.a] == r[i.b] {
				goto jump
			}
		case opJne:
			if r[i.a] != r[i.b] {
				goto jump
			}
		case opJlt:
			if int64(r[i.a]) < int64(r[i.b]) {
				goto jump
			}
		case opJle:
			if int64(r[i.a]) <= int64(r[i.b]) {
				goto jump
			}
		case opJltu:
			if r[i.a] < r[i.b] {
				goto jump
			}
		case opJleu:
			if r[i.a] <= r[i.b] {
				goto jump
			}
		case opMov:
			r[i.d] = r[i.a]
		case opMovN:
			copy(r[i.d:int(i.d)+int(i.b)], r[i.a:int(i.a)+int(i.b)])
		case opMovP:
			if i.b == 1 {
				q[i.d] = q[i.a]
			} else {
				copy(q[i.d:int(i.d)+int(i.b)], q[i.a:int(i.a)+int(i.b)])
			}
		case opAdd:
			r[i.d] = r[i.a] + r[i.b]
		case opSub:
			r[i.d] = r[i.a] - r[i.b]
		case opMul:
			r[i.d] = r[i.a] * r[i.b]
		case opDivS:
			if r[i.b] == 0 {
				return pc - 1, fuel
			}
			r[i.d] = uint64(int64(r[i.a]) / int64(r[i.b]))
		case opDivU:
			if r[i.b] == 0 {
				return pc - 1, fuel
			}
			r[i.d] = r[i.a] / r[i.b]
		case opRemS:
			if r[i.b] == 0 {
				return pc - 1, fuel
			}
			r[i.d] = uint64(int64(r[i.a]) % int64(r[i.b]))
		case opRemU:
			if r[i.b] == 0 {
				return pc - 1, fuel
			}
			r[i.d] = r[i.a] % r[i.b]
		case opAnd:
			r[i.d] = r[i.a] & r[i.b]
		case opOr:
			r[i.d] = r[i.a] | r[i.b]
		case opXor:
			r[i.d] = r[i.a] ^ r[i.b]
		case opAndNot:
			r[i.d] = r[i.a] &^ r[i.b]
		case opShl:
			r[i.d] = r[i.a] << r[i.b]
		case opShrS:
			r[i.d] = uint64(int64(r[i.a]) >> r[i.b])
		case opShrU:
			r[i.d] = r[i.a] >> r[i.b]
		case opAdd32:
			r[i.d] = uint64(int32(r[i.a]) + int32(r[i.b]))
		case opSub32:
			r[i.d] = uint64(int32(r[i.a]) - int32(r[i.b]))
		case opMul32:
			r[i.d] = uint64(int32(r[i.a]) * int32(r[i.b]))
		case opAddF32:
			r[i.d] = uf32(f32(r[i.a]) + f32(r[i.b]))
		case opSubF32:
			r[i.d] = uf32(f32(r[i.a]) - f32(r[i.b]))
		case opMulF32:
			r[i.d] = uf32(f32(r[i.a]) * f32(r[i.b]))
		case opDivF32:
			r[i.d] = uf32(f32(r[i.a]) / f32(r[i.b]))
		case opAddF64:
			r[i.d] = uf64(f64(r[i.a]) + f64(r[i.b]))
		case opSubF64:
			r[i.d] = uf64(f64(r[i.a]) - f64(r[i.b]))
		case opMulF64:
			r[i.d] = uf64(f64(r[i.a]) * f64(r[i.b]))
		case opDivF64:
			r[i.d] = uf64(f64(r[i.a]) / f64(r[i.b]))
		case opShiftCount:
			if int64(r[i.a]) < 0 {
				return pc - 1, fuel
			}
		case opEq:
			r[i.d] = b2u(r[i.a] == r[i.b])
		case opNe:
			r[i.d] = b2u(r[i.a] != r[i.b])
		case opLt:
			r[i.d] = b2u(int64(r[i.a]) < int64(r[i.b]))
		case opLe:
			r[i.d] = b2u(int64(r[i.a]) <= int64(r[i.b]))
		case opLtu:
			r[i.d] = b2u(r[i.a] < r[i.b])
		case opLeu:
			r[i.d] = b2u(r[i.a] <= r[i.b])
		case opEqF32:
			r[i.d] = b2u(f32(r[i.a]) == f32(r[i.b]))
		case opLtF32:
			r[i.d] = b2u(f32(r[i.a]) < f32(r[i.b]))
		case opLeF32:
			r[i.d] = b2u(f32(r[i.a]) <= f32(r[i.b]))
		case opEqF64:
			r[i.d] = b2u(f64(r[i.a]) == f64(r[i.b]))
		case opLtF64:
			r[i.d] = b2u(f64(r[i.a]) < f64(r[i.b]))
		case opLeF64:
			r[i.d] = b2u(f64(r[i.a]) <= f64(r[i.b]))
		case opEqP:
			r[i.d] = b2u(q[i.c] == q[i.e] && (r[i.a] == r[i.b] || q[i.c] == nil))
		case opIsNil:
			r[i.d] = b2u(q[i.a] == nil)
		case opNot:
			r[i.d] = r[i.a] ^ 1
		case opNegF32:
			r[i.d] = uf32(-f32(r[i.a]))
		case opNegF64:
			r[i.d] = uf64(-f64(r[i.a]))
		case opExt:
			r[i.d] = extend64(r[i.a], i.imm)
		case opIToF32:
			r[i.d] = uf32(float32(int64(r[i.a])))
		case opIToF64:
			r[i.d] = uf64(float64(int64(r[i.a])))
		case opUToF32:
			r[i.d] = uf32(float32(r[i.a]))
		case opUToF64:
			r[i.d] = uf64(float64(r[i.a]))
		case opF32ToF64:
			r[i.d] = uf64(float64(f32(r[i.a])))
		case opF64ToF32:
			r[i.d] = uf32(float32(f64(r[i.a])))
		case opLdFi:
			if r[i.a] >= uint64(i.imm) {
				return pc - 1, fuel
			}
			r[i.d] = r[i.b+uint16(r[i.a])*i.e]
		case opStFi:
			if r[i.a] >= uint64(i.imm) {
				return pc - 1, fuel
			}
			r[i.b+uint16(r[i.a])*i.e] = r[i.d]
		case opLdG:
			r[i.d] = g.n[i.imm]
		case opStG:
			g.n[i.imm] = r[i.d]
		case opLdP:
			o := q[i.b]
			if o == nil {
				return pc - 1, fuel
			}
			r[i.d] = o.n[uint32(r[i.a])+uint32(i.imm)]
		case opStP:
			o := q[i.b]
			if o == nil {
				return pc - 1, fuel
			}
			o.n[uint32(r[i.a])+uint32(i.imm)] = r[i.d]
		case opLdS:
			if r[i.c] >= r[i.a+1] {
				return pc - 1, fuel
			}
			r[i.d] = q[i.b].n[uint32(r[i.a])+uint32(r[i.c])*uint32(i.e)+uint32(i.imm)]
		case opStS:
			if r[i.c] >= r[i.a+1] {
				return pc - 1, fuel
			}
			q[i.b].n[uint32(r[i.a])+uint32(r[i.c])*uint32(i.e)+uint32(i.imm)] = r[i.d]
		default:
			return pc - 1, fuel
		}
		continue
	jump:
		if fuel < int64(i.e) {
			return pc - 1, fuel
		}
		fuel -= int64(i.e)
		pc = int(i.imm)
	}
}

// enter writes the constants of a function into its new frame.
func (fn *function) enter(r *[window]uint64, q *[window]*object) {
	at := r[uint16(fn.constAt):]
	for i, c := range fn.consts {
		at[i] = c
	}
	if fn.nils > 0 {
		clear(q[fn.nilAt : fn.nilAt+fn.nils])
	}
}

var errDenseShape = fmt.Errorf("nn.Dense: lengths do not match, or out overlaps in")

// dense computes out = b + w*in. It never fuses multiplying with adding, so
// every architecture gives the same bits.
func dense(out, w, b, in []uint64) {
	for o := range out {
		s := f32(b[o])
		row := w[o*len(in) : (o+1)*len(in)]
		for i, x := range in {
			s += float32(f32(row[i]) * f32(x))
		}
		out[o] = uf32(s)
	}
}

func extend64(v uint64, kind int32) uint64 {
	switch kind {
	case kInt8:
		return uint64(int8(v))
	case kInt16:
		return uint64(int16(v))
	case kInt32:
		return uint64(int32(v))
	case kUint8:
		return uint64(uint8(v))
	case kUint16:
		return uint64(uint16(v))
	case kUint32:
		return uint64(uint32(v))
	}
	return v
}

// saturate converts a float to an integer. Go leaves the result open when it
// does not fit. Here it is the nearest integer that does, and 0 for NaN.
func saturate(f float64, kind int32) uint64 {
	if f != f {
		return 0
	}
	if kind >= kUint8 {
		if f <= 0 {
			return 0
		}
		if bits := 8 << (kind - kUint8); f >= math.Ldexp(1, bits) {
			return math.MaxUint64 >> (64 - bits)
		}
		return uint64(f)
	}
	bits := 8 << kind
	limit := math.Ldexp(1, bits-1)
	if f >= limit {
		return uint64(math.MaxInt64 >> (64 - bits))
	}
	if f < -limit {
		return uint64(int64(math.MinInt64) >> (64 - bits))
	}
	return uint64(int64(f))
}

func minMax(a, b uint64, kind int32, largest bool) uint64 {
	switch {
	case kind == kFloat32 && largest:
		return uf32(max(f32(a), f32(b)))
	case kind == kFloat32:
		return uf32(min(f32(a), f32(b)))
	case kind == kFloat64 && largest:
		return uf64(max(f64(a), f64(b)))
	case kind == kFloat64:
		return uf64(min(f64(a), f64(b)))
	case kind >= kUint8 && largest:
		return max(a, b)
	case kind >= kUint8:
		return min(a, b)
	case largest:
		return uint64(max(int64(a), int64(b)))
	}
	return uint64(min(int64(a), int64(b)))
}
