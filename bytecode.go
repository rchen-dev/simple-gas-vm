package gasvm

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
)

// Opcode identifies an instruction for gas schedule overrides.
type Opcode uint8

const (
	OpPushInt Opcode = iota
	OpPushBool
	OpLoad
	OpStore
	OpPop
	OpJump
	OpJumpFalse
	OpAndThen
	OpOrElse
	OpGasLeft
	OpCall
	OpReturn
	OpAdd
	OpSub
	OpMul
	OpDiv
	OpMod
	OpBitAnd
	OpBitOr
	OpBitXor
	OpBitClear
	OpShiftLeft
	OpShiftRight
	OpNeg
	OpBitNot
	OpNot
	OpEq
	OpNe
	OpLt
	OpLe
	OpGt
	OpGe
	OpJumpTrue
	OpPushFloat // arg: IEEE 754 bits as int32
	OpFAdd
	OpFSub
	OpFMul
	OpFDiv
	OpFNeg
	OpFEq
	OpFNe
	OpFLt
	OpFLe
	OpFGt
	OpFGe
	OpTanh
	OpIntToFloat
	OpFloatToInt
	OpLoadIdx   // pops index; arg: first slot, n: array length
	OpStoreIdx  // pops value, then index
	OpTable     // pops index; arg: constant table number
	OpDense     // out = weights*in + bias over local float arrays and float tables
	OpPushCoord // arg: x, n: y
	OpCoord     // pops y, then x
	OpCoordX
	OpCoordY
	OpCoordWithX // pops an int, then a coord whose x it replaces
	OpCoordWithY
	OpCoordAdd
	OpCoordSub
	OpCoordMul // coord * int
	OpCoordDiv // coord / int
	OpCoordNeg
	opcodeCount
)

// operator reports the type of the left operand of a stack operator and whether
// it takes only one. Void means any type is accepted if both operands match.
func operator(op Opcode) (Type, bool) {
	switch op {
	case OpNeg, OpBitNot, OpIntToFloat:
		return Int, true
	case OpNot:
		return Bool, true
	case OpFNeg, OpTanh, OpFloatToInt:
		return Float, true
	case OpEq, OpNe:
		return Void, false
	case OpCoordX, OpCoordY, OpCoordNeg:
		return Coord, true
	case OpCoordWithX, OpCoordWithY, OpCoordAdd, OpCoordSub, OpCoordMul, OpCoordDiv:
		return Coord, false
	case OpFAdd, OpFSub, OpFMul, OpFDiv, OpFEq, OpFNe, OpFLt, OpFLe, OpFGt, OpFGe:
		return Float, false
	default:
		return Int, false
	}
}

// rightOperand returns the type of the right operand of a binary operator.
func rightOperand(op Opcode, left Type) Type {
	switch op {
	case OpCoordWithX, OpCoordWithY, OpCoordMul, OpCoordDiv:
		return Int
	}
	return left
}

func operatorResult(op Opcode) Type {
	switch op {
	case OpNot, OpEq, OpNe, OpLt, OpLe, OpGt, OpGe, OpFEq, OpFNe, OpFLt, OpFLe, OpFGt, OpFGe:
		return Bool
	case OpFAdd, OpFSub, OpFMul, OpFDiv, OpFNeg, OpTanh, OpIntToFloat:
		return Float
	case OpCoord, OpCoordWithX, OpCoordWithY, OpCoordAdd, OpCoordSub, OpCoordMul, OpCoordDiv, OpCoordNeg:
		return Coord
	default:
		return Int
	}
}

func floatToInt(f float32) int32 {
	switch {
	case f != f:
		return 0
	case f >= 2147483648:
		return math.MaxInt32
	case f <= -2147483648:
		return math.MinInt32
	}
	return int32(f)
}

func evaluate(op Opcode, a, b Value) (Value, error) {
	x, y := a.n, b.n
	fx, fy := a.float(), b.float()
	switch op {
	case OpFAdd:
		return FloatValue(fx + fy), nil
	case OpFSub:
		return FloatValue(fx - fy), nil
	case OpFMul:
		return FloatValue(fx * fy), nil
	case OpFDiv:
		return FloatValue(fx / fy), nil
	case OpFNeg:
		return FloatValue(-fy), nil
	case OpFEq:
		return BoolValue(fx == fy), nil
	case OpFNe:
		return BoolValue(fx != fy), nil
	case OpFLt:
		return BoolValue(fx < fy), nil
	case OpFLe:
		return BoolValue(fx <= fy), nil
	case OpFGt:
		return BoolValue(fx > fy), nil
	case OpFGe:
		return BoolValue(fx >= fy), nil
	case OpTanh:
		return FloatValue(float32(math.Tanh(float64(fy)))), nil
	case OpIntToFloat:
		return FloatValue(float32(y)), nil
	case OpFloatToInt:
		return IntValue(floatToInt(fy)), nil
	case OpAdd:
		return IntValue(x + y), nil
	case OpSub:
		return IntValue(x - y), nil
	case OpMul:
		return IntValue(x * y), nil
	case OpDiv, OpMod:
		if y == 0 {
			return Value{}, ErrDivisionByZero
		}
		if op == OpDiv {
			return IntValue(x / y), nil
		}
		return IntValue(x % y), nil
	case OpBitAnd:
		return IntValue(x & y), nil
	case OpBitOr:
		return IntValue(x | y), nil
	case OpBitXor:
		return IntValue(x ^ y), nil
	case OpBitClear:
		return IntValue(x &^ y), nil
	case OpShiftLeft, OpShiftRight:
		if y < 0 {
			return Value{}, ErrNegativeShift
		}
		if op == OpShiftLeft {
			return IntValue(x << uint(y)), nil
		}
		return IntValue(x >> uint(y)), nil
	case OpNeg:
		return IntValue(-x), nil
	case OpBitNot:
		return IntValue(^x), nil
	case OpNot:
		return BoolValue(y == 0), nil
	case OpEq:
		return BoolValue(x == y && a.y == b.y), nil
	case OpNe:
		return BoolValue(x != y || a.y != b.y), nil
	case OpLt:
		return BoolValue(x < y), nil
	case OpLe:
		return BoolValue(x <= y), nil
	case OpGt:
		return BoolValue(x > y), nil
	case OpGe:
		return BoolValue(x >= y), nil
	case OpCoord:
		return CoordValue(x, y), nil
	case OpCoordX:
		return IntValue(b.n), nil
	case OpCoordY:
		return IntValue(b.y), nil
	case OpCoordWithX:
		return CoordValue(b.n, a.y), nil
	case OpCoordWithY:
		return CoordValue(a.n, b.n), nil
	case OpCoordAdd:
		return CoordValue(a.n+b.n, a.y+b.y), nil
	case OpCoordSub:
		return CoordValue(a.n-b.n, a.y-b.y), nil
	case OpCoordMul:
		return CoordValue(a.n*b.n, a.y*b.n), nil
	case OpCoordDiv:
		if b.n == 0 {
			return Value{}, ErrDivisionByZero
		}
		return CoordValue(a.n/b.n, a.y/b.n), nil
	case OpCoordNeg:
		return CoordValue(-b.n, -b.y), nil
	default:
		return Value{}, ErrInvalidBytecode
	}
}

const (
	bytecodeHeader   = "SGVM\x02"
	bytecodeHeaderV1 = "SGVM\x01" // no table section
	maxItems         = 4096
	maxLocals        = 1 << 16
	maxTableLen      = 1 << 20
	maxStack         = 256
	maxCode          = 65536
	maxBytecode      = 4 << 20
)

type instruction struct {
	op  Opcode
	arg int
	n   int // array length for OpLoadIdx and OpStoreIdx, y for OpPushCoord
	d   *dense
}

// dense describes one OpDense layer: first local slot and length of the output
// and input arrays, and the table numbers of the weights and biases.
type dense struct{ out, nOut, in, nIn, w, b int }

func (d *dense) fields() []*int { return []*int{&d.out, &d.nOut, &d.in, &d.nIn, &d.w, &d.b} }

// valid reports whether d stays inside locals and tables, with matching shapes,
// float elements and output that does not overlap the input.
func (d *dense) valid(locals []Type, tables []table) bool {
	floats := func(first, n int) bool {
		if first < 0 || n < 1 || n > len(locals) || first > len(locals)-n {
			return false
		}
		for _, t := range locals[first : first+n] {
			if t != Float {
				return false
			}
		}
		return true
	}
	floatTable := func(i, n int) bool {
		return i >= 0 && i < len(tables) && tables[i].t == Float && len(tables[i].data) == n
	}
	return floats(d.out, d.nOut) && floats(d.in, d.nIn) &&
		(d.out+d.nOut <= d.in || d.in+d.nIn <= d.out) &&
		d.nIn <= maxTableLen/d.nOut &&
		floatTable(d.w, d.nIn*d.nOut) && floatTable(d.b, d.nOut)
}

// run computes the layer. Weights are row-major, one row of inputs per output.
// The explicit float32 conversion forbids fused multiply-add, so every
// architecture rounds the same way.
func (d *dense) run(locals []Value, tables []table) {
	w, bias := tables[d.w].data, tables[d.b].data
	in := locals[d.in : d.in+d.nIn]
	for o := 0; o < d.nOut; o++ {
		s := math.Float32frombits(uint32(bias[o]))
		row := w[o*d.nIn : (o+1)*d.nIn]
		for i, x := range in {
			s += float32(math.Float32frombits(uint32(row[i])) * x.float())
		}
		locals[d.out+o] = FloatValue(s)
	}
}

// observe shows a layer that has just run to a hook, and keeps what the hook
// changed in the output.
func (p *Program) observe(hook func(DenseCall), d *dense, locals []Value) {
	call := DenseCall{In: make([]float32, d.nIn), Out: make([]float32, d.nOut)}
	if p.names != nil {
		call.Weights, call.Biases = p.names[d.w], p.names[d.b]
	}
	for i := range call.In {
		call.In[i] = locals[d.in+i].float()
	}
	for o := range call.Out {
		call.Out[o] = locals[d.out+o].float()
	}
	hook(call)
	for o, v := range call.Out {
		locals[d.out+o] = FloatValue(v)
	}
}

// table is a read-only constant array shared by all entries of a program.
type table struct {
	t    Type
	data []int32 // ints, bools (0/1), float bits or the x of coordinates
	y    []int32 // the y of coordinates, otherwise nil
}

func (tab *table) at(i int) Value {
	if tab.t == Coord {
		return CoordValue(tab.data[i], tab.y[i])
	}
	return Value{t: tab.t, n: tab.data[i]}
}

// makeTable returns a table of n zeros.
func makeTable(t Type, n int) table {
	tab := table{t: t, data: make([]int32, n)}
	if t == Coord {
		tab.y = make([]int32, n)
	}
	return tab
}

func (tab *table) set(i int, v Value) {
	tab.data[i] = v.n
	if tab.t == Coord {
		tab.y[i] = v.y
	}
}

// newTable builds a table from values of one type.
func newTable(values []Value) (table, bool) {
	if len(values) == 0 || len(values) > maxTableLen || !isValueType(values[0].t) {
		return table{}, false
	}
	tab := makeTable(values[0].t, len(values))
	for i, v := range values {
		if v.t != tab.t {
			return table{}, false
		}
		tab.set(i, v)
	}
	return tab, true
}

type hostRef struct {
	name   string
	params []Type
	result Type
}

type entryPoint struct {
	params, locals []Type
	result         Type
	code           []instruction
	stackSize      int
}

// Program is immutable compiled bytecode. It can be reused across VM instances.
type Program struct {
	entries map[string]*entryPoint
	hosts   []hostRef
	tables  []table
	names   []string // of the tables; nil in programs loaded from bytecode
}

func (p *Program) MarshalBinary() ([]byte, error) {
	if p == nil || len(p.entries) == 0 {
		return nil, ErrInvalidBytecode
	}
	data := []byte(bytecodeHeader)
	writeCount := func(n int) { data = binary.AppendUvarint(data, uint64(n)) }
	writeCount(len(p.tables))
	for _, tab := range p.tables {
		data = append(data, byte(tab.t))
		writeCount(len(tab.data))
		for i, v := range tab.data {
			switch tab.t {
			case Float:
				data = binary.LittleEndian.AppendUint32(data, uint32(v))
			case Bool:
				data = append(data, byte(v))
			case Coord:
				data = binary.AppendVarint(data, int64(v))
				data = binary.AppendVarint(data, int64(tab.y[i]))
			default:
				data = binary.AppendVarint(data, int64(v))
			}
		}
	}
	writeName := func(name string) {
		writeCount(len(name))
		data = append(data, name...)
	}
	writeTypes := func(types []Type) {
		writeCount(len(types))
		for _, t := range types {
			data = append(data, byte(t))
		}
	}
	writeCount(len(p.hosts))
	for _, host := range p.hosts {
		writeName(host.name)
		writeTypes(host.params)
		data = append(data, byte(host.result))
	}
	names := make([]string, 0, len(p.entries))
	for name := range p.entries {
		names = append(names, name)
	}
	sort.Strings(names)
	writeCount(len(names))
	for _, name := range names {
		entry := p.entries[name]
		writeName(name)
		writeTypes(entry.params)
		writeTypes(entry.locals)
		data = append(data, byte(entry.result))
		writeCount(len(entry.code))
		for pc, ins := range entry.code {
			data = append(data, byte(ins.op))
			switch ins.op {
			case OpPushInt, OpPushFloat:
				data = binary.AppendVarint(data, int64(ins.arg))
			case OpPushCoord:
				data = binary.AppendVarint(data, int64(ins.arg))
				data = binary.AppendVarint(data, int64(ins.n))
			case OpJump, OpJumpFalse, OpJumpTrue, OpAndThen, OpOrElse:
				data = binary.AppendVarint(data, int64(ins.arg-pc))
			case OpLoad, OpStore, OpCall, OpTable:
				writeCount(ins.arg)
			case OpLoadIdx, OpStoreIdx:
				writeCount(ins.arg)
				writeCount(ins.n)
			case OpDense:
				for _, f := range ins.d.fields() {
					writeCount(*f)
				}
			case OpPushBool, OpReturn:
				data = append(data, byte(ins.arg))
			}
		}
	}
	if len(data) > maxBytecode {
		return nil, fmt.Errorf("bytecode exceeds %d bytes", maxBytecode)
	}
	return data, nil
}

type decoder struct {
	*bytes.Reader
	bad bool
}

func (d *decoder) octet() byte {
	b, err := d.ReadByte()
	d.bad = d.bad || err != nil
	return b
}

func (d *decoder) count(max int) int {
	n, err := binary.ReadUvarint(d)
	if err != nil || n > uint64(max) {
		d.bad = true
		return 0
	}
	return int(n)
}

func (d *decoder) signed(minimum, maximum int64) int {
	n, err := binary.ReadVarint(d)
	if err != nil || n < minimum || n > maximum {
		d.bad = true
		return 0
	}
	return int(n)
}

func (d *decoder) name() string {
	n := d.count(maxItems)
	if n > d.Len() {
		d.bad = true
		return ""
	}
	b := make([]byte, n)
	_, _ = d.Read(b)
	return string(b)
}

func (d *decoder) types(max int) []Type {
	n := d.count(max)
	if n > d.Len() {
		d.bad = true
		return nil
	}
	types := make([]Type, n)
	for i := range types {
		types[i] = Type(d.octet())
	}
	return types
}

// Load decodes and verifies the bytecode produced by MarshalBinary.
func Load(data []byte) (*Program, error) {
	if len(data) > maxBytecode {
		return nil, ErrInvalidBytecode
	}
	v1 := bytes.HasPrefix(data, []byte(bytecodeHeaderV1))
	if !v1 && !bytes.HasPrefix(data, []byte(bytecodeHeader)) {
		return nil, ErrInvalidBytecode
	}
	d := decoder{Reader: bytes.NewReader(data[len(bytecodeHeader):])}
	p := &Program{entries: make(map[string]*entryPoint)}
	if !v1 {
		for n := d.count(maxItems); n > 0 && !d.bad; n-- {
			t := Type(d.octet())
			count := d.count(maxTableLen)
			if !isValueType(t) || count > d.Len() {
				return nil, ErrInvalidBytecode
			}
			tab := makeTable(t, count)
			for i := range tab.data {
				switch tab.t {
				case Float:
					var raw [4]byte
					_, err := d.Read(raw[:])
					d.bad = d.bad || err != nil
					tab.data[i] = int32(binary.LittleEndian.Uint32(raw[:]))
				case Bool:
					if tab.data[i] = int32(d.octet()); tab.data[i] > 1 {
						d.bad = true
					}
				case Coord:
					tab.data[i] = int32(d.signed(math.MinInt32, math.MaxInt32))
					tab.y[i] = int32(d.signed(math.MinInt32, math.MaxInt32))
				default:
					tab.data[i] = int32(d.signed(math.MinInt32, math.MaxInt32))
				}
			}
			p.tables = append(p.tables, tab)
		}
	}
	seen := make(map[string]bool)
	for n := d.count(maxItems); n > 0 && !d.bad; n-- {
		ref := hostRef{d.name(), d.types(maxItems), Type(d.octet())}
		if !validName(ref.name) || seen[ref.name] || !validSignature(ref.params, ref.result) {
			return nil, ErrInvalidBytecode
		}
		seen[ref.name] = true
		p.hosts = append(p.hosts, ref)
	}
	for n := d.count(maxItems); n > 0 && !d.bad; n-- {
		name := d.name()
		e := &entryPoint{params: d.types(maxItems), locals: d.types(maxLocals), result: Type(d.octet())}
		if (name != "" && !validName(name)) || p.entries[name] != nil {
			return nil, ErrInvalidBytecode
		}
		count := d.count(maxCode)
		if count > d.Len() {
			return nil, ErrInvalidBytecode
		}
		e.code = make([]instruction, count)
		for pc := range e.code {
			ins := instruction{op: Opcode(d.octet())}
			switch ins.op {
			case OpPushInt, OpPushFloat:
				ins.arg = d.signed(math.MinInt32, math.MaxInt32)
			case OpPushCoord:
				ins.arg = d.signed(math.MinInt32, math.MaxInt32)
				ins.n = d.signed(math.MinInt32, math.MaxInt32)
			case OpJump, OpJumpFalse, OpJumpTrue, OpAndThen, OpOrElse:
				ins.arg = pc + d.signed(-maxCode, maxCode)
			case OpLoad, OpStore, OpCall, OpTable:
				ins.arg = d.count(maxLocals)
			case OpLoadIdx, OpStoreIdx:
				ins.arg = d.count(maxLocals)
				ins.n = d.count(maxLocals)
			case OpDense:
				ins.d = &dense{}
				for _, f := range ins.d.fields() {
					*f = d.count(maxTableLen)
				}
			case OpPushBool, OpReturn:
				ins.arg = int(d.octet())
			}
			e.code[pc] = ins
		}
		if d.bad || !verify(e, p.hosts, p.tables, name == "") {
			return nil, fmt.Errorf("%w in entry %q", ErrInvalidBytecode, name)
		}
		p.entries[name] = e
	}
	if d.bad || d.Len() != 0 || len(p.entries) == 0 {
		return nil, ErrInvalidBytecode
	}
	return p, nil
}

func verify(e *entryPoint, hosts []hostRef, tables []table, topLevel bool) bool {
	if len(e.code) == 0 || len(e.code) > maxCode || len(e.locals) > maxLocals ||
		!validSignature(e.params, e.result) || !valueTypes(e.locals) ||
		len(e.locals) < len(e.params) || !sameTypes(e.params, e.locals[:len(e.params)]) ||
		(topLevel && (len(e.params) != 0 || e.result != Void)) {
		return false
	}
	for pc, ins := range e.code {
		switch ins.op {
		case OpJump, OpJumpFalse, OpJumpTrue, OpAndThen, OpOrElse:
			if ins.arg < 0 || ins.arg >= len(e.code) || (ins.op != OpJump && ins.arg <= pc) {
				return false
			}
		case OpLoad, OpStore:
			if ins.arg < 0 || ins.arg >= len(e.locals) {
				return false
			}
		case OpCall:
			if ins.arg < 0 || ins.arg >= len(hosts) {
				return false
			}
		case OpTable:
			if ins.arg < 0 || ins.arg >= len(tables) {
				return false
			}
		case OpLoadIdx, OpStoreIdx:
			if ins.arg < 0 || ins.n < 1 || ins.arg+ins.n > len(e.locals) {
				return false
			}
			for _, t := range e.locals[ins.arg : ins.arg+ins.n] {
				if t != e.locals[ins.arg] {
					return false
				}
			}
		case OpDense:
			if ins.d == nil || !ins.d.valid(e.locals, tables) {
				return false
			}
		case OpPushBool, OpReturn:
			if ins.arg < 0 || ins.arg > 1 {
				return false
			}
		case OpPushFloat:
			if ins.arg < math.MinInt32 || ins.arg > math.MaxInt32 {
				return false
			}
		default:
			if ins.op >= opcodeCount {
				return false
			}
		}
	}
	states := make([][]Type, len(e.code))
	queue := make([]int, 0, len(e.code))
	add := func(pc int, stack []Type) bool {
		if pc >= len(states) || len(stack) > maxStack {
			return false
		}
		e.stackSize = max(e.stackSize, len(stack))
		if states[pc] != nil {
			return sameTypes(states[pc], stack)
		}
		states[pc] = append(make([]Type, 0, len(stack)), stack...)
		queue = append(queue, pc)
		return true
	}
	add(0, nil)
	for i := 0; i < len(queue); i++ {
		pc := queue[i]
		stack := states[pc][:len(states[pc]):len(states[pc])]
		pop := func(want Type) bool {
			if len(stack) == 0 || (want != Void && stack[len(stack)-1] != want) {
				return false
			}
			stack = stack[: len(stack)-1 : len(stack)-1]
			return true
		}
		ins := e.code[pc]
		switch ins.op {
		case OpDense: // works on locals only; the operand stack is unchanged
		case OpPushInt, OpGasLeft:
			stack = append(stack, Int)
		case OpPushBool:
			stack = append(stack, Bool)
		case OpPushFloat:
			stack = append(stack, Float)
		case OpPushCoord:
			stack = append(stack, Coord)
		case OpLoadIdx:
			if !pop(Int) {
				return false
			}
			stack = append(stack, e.locals[ins.arg])
		case OpStoreIdx:
			if !pop(e.locals[ins.arg]) || !pop(Int) {
				return false
			}
		case OpTable:
			if !pop(Int) {
				return false
			}
			stack = append(stack, tables[ins.arg].t)
		case OpLoad:
			stack = append(stack, e.locals[ins.arg])
		case OpStore, OpPop:
			want := Void
			if ins.op == OpStore {
				want = e.locals[ins.arg]
			}
			if !pop(want) {
				return false
			}
		case OpJump:
			if !add(ins.arg, stack) {
				return false
			}
			continue
		case OpJumpFalse, OpJumpTrue:
			if !pop(Bool) || !add(ins.arg, stack) {
				return false
			}
		case OpAndThen, OpOrElse:
			if !add(ins.arg, stack) || !pop(Bool) {
				return false
			}
		case OpCall:
			h := hosts[ins.arg]
			for j := len(h.params) - 1; j >= 0; j-- {
				if !pop(h.params[j]) {
					return false
				}
			}
			if h.result != Void {
				stack = append(stack, h.result)
			}
		case OpReturn:
			if len(stack) != ins.arg ||
				(!topLevel && ((e.result == Void) != (ins.arg == 0) || (ins.arg == 1 && stack[0] != e.result))) {
				return false
			}
			continue
		default:
			want, unary := operator(ins.op)
			if want == Void && len(stack) >= 1 {
				want = stack[len(stack)-1]
			}
			if (!unary && !pop(rightOperand(ins.op, want))) || !pop(want) {
				return false
			}
			stack = append(stack, operatorResult(ins.op))
		}
		if !add(pc+1, stack) {
			return false
		}
	}
	return true
}

func valueTypes(types []Type) bool {
	for _, t := range types {
		if !isValueType(t) {
			return false
		}
	}
	return true
}
