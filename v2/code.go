package gasvm

type op uint16

// instr is one bytecode instruction. The meaning of its operands depends on op.
// a to e are usually slots of the current frame.
type instr struct {
	op            op
	a, b, c, d, e uint16
	imm           int32
}

// aux holds the operands that do not fit in an instruction.
type aux struct {
	cnt    layout // slots to transfer
	off    uint64 // packed constant offset
	stride uint64 // packed size of an element
	n      int64  // length of an array, or -1
	args   [5]layout
	has    [3]bool
}

// In the comments, r is the numeric bank and q the reference bank.
const (
	opInvalid op = iota

	// Control flow. A taken jump also charges e, the gas of its target.
	opGas    // charge imm
	opJmp    // goto imm
	opJnz    // if r[a] != 0
	opJz     // if r[a] == 0
	opJeq    // if r[a] == r[b]
	opJne    //
	opJlt    // signed
	opJle    //
	opJltu   // unsigned
	opJleu   //
	opCall   // function imm, whose frame starts at n: a, p: b
	opRet    //
	opHost   // host function imm, arguments and results from n: a, p: b
	opPanics // always fails

	// Moves.
	opMov  // r[d] = r[a]
	opMovN // r[d:d+b] = r[a:a+b]
	opMovP // q[d:d+b] = q[a:a+b]
	opZero // clear r[d:d+a] and q[e:e+b]

	// Arithmetic: r[d] = r[a] op r[b].
	opAdd
	opSub
	opMul
	opDivS
	opDivU
	opRemS
	opRemU
	opAnd
	opOr
	opXor
	opAndNot
	opShl
	opShrS
	opShrU
	opAdd32
	opSub32
	opMul32
	opAddF32
	opSubF32
	opMulF32
	opDivF32
	opAddF64
	opSubF64
	opMulF64
	opDivF64
	opShiftCount // fail if r[a] < 0

	// Comparisons: r[d] = r[a] op r[b].
	opEq
	opNe
	opLt
	opLe
	opLtu
	opLeu
	opEqF32
	opLtF32
	opLeF32
	opEqF64
	opLtF64
	opLeF64
	opEqP   // r[a] == r[b] && q[c] == q[e]
	opIsNil // q[a] == nil

	// Conversions: r[d] = convert(r[a]).
	opNot
	opNegF32
	opNegF64
	opExt    // to the integer kind imm
	opIToF32 // from signed
	opIToF64 //
	opUToF32 // from unsigned
	opUToF64 //
	opF32ToF64
	opF64ToF32
	opFToI // float64 to the integer kind imm, saturating
	opMin  // of kind imm
	opMax

	// Addresses.
	opScale // r[d] = r[a]*stride + r[b], checked against the array length in aux imm
	opLeaG  // pointer to a global: aux offset + r[c]
	opLeaP  // pointer q[b], r[a] + aux offset + r[c]
	opLeaS  // element r[c] of slice q[b], r[a:]

	// Loads and stores of one numeric slot, d.
	opLdFi // frame array at b, index a, stride e, length imm
	opStFi
	opLdG // global at imm
	opStG
	opLdGi // global array, index a, stride e, aux imm
	opStGi
	opLdP // pointer q[b], r[a], offset imm
	opStP
	opLdS // slice q[b], r[a:], index c, stride e, offset imm
	opStS

	// Loads and stores of aux.cnt slots at n: d, p: e.
	opLdFN // frame at aux.args[0], offset r[c]
	opStFN
	opLdGN // global, offset r[c]
	opStGN
	opLdPN // pointer q[b], r[a], offset r[c]
	opStPN
	opLdSN // slice q[b], r[a:], index c
	opStSN

	// Objects and slices. Results at n: d, p: e.
	opNew       // object of aux.cnt slots
	opMake      // slice of length r[a], capacity r[b]
	opSlice     // aux.args: operand, low, high, max
	opAppend    // slice aux.args[0] with slice aux.args[1]
	opAppendVal // slice aux.args[0] with aux.n elements in the frame at aux.args[1]
	opCopy      // slice aux.args[0] from aux.args[1], count to r[d]

	// Built-in packages, with arguments and results from n: a, p: b.
	opGasLeft
	opMath
	opDense
)

const (
	mathTanh = iota
	mathSqrt
	mathAbs
)

// Kinds of numbers for conversions.
const (
	kInt8 int32 = iota
	kInt16
	kInt32
	kInt64
	kUint8
	kUint16
	kUint32
	kUint64
	kFloat32
	kFloat64
	kBool
)

// Prices. Gas is counted on the operations of go/ssa and not on bytecode, so a
// better compiler back end does not change what a script pays.
const (
	gasCall       = 4
	gasAlloc      = 4
	gasAppend     = 2
	slotsPerGas   = 8
	objectBytes   = 48 // what an object takes besides its slots
	slotBytes     = 8
	denseBlockGas = 1
)

func gasSlots(n int) int64 { return int64(n) / slotsPerGas }

type function struct {
	name      string
	code      []instr
	lines     []int32
	aux       []aux
	consts    []uint64
	constAt   int // where consts go in the frame
	nilAt     int // where nils go in the reference bank
	nils      int
	frame     layout
	arguments layout
	results   layout
}

// Program is a compiled script. It is safe for concurrent use.
type Program struct {
	env     *Env
	funcs   []*function
	entries map[string]entry
	init    int
	globals layout
}

type entry struct {
	fn              int
	params, results []int32 // kinds
}
