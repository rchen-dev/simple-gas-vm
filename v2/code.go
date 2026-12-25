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
	opGas       // charge imm
	opJmp       // goto imm
	opJnz       // if r[a] != 0
	opJz        // if r[a] == 0
	opJeq       // if r[a] == r[b]
	opJne       //
	opJlt       // signed
	opJle       //
	opJltu      // unsigned
	opJleu      //
	opSwitch    // look r[a] up in switch table imm
	opSwitchStr // look up string r[a:], q[b]
	opCall      // function imm, whose frame starts at n: a, p: b
	opCallV     // function value r[c], q[e]
	opRet       //
	opHost      // host function imm, arguments and results from n: a, p: b
	opPanic     // fail with string r[a:], q[b]

	// Moves.
	opMov   // r[d] = r[a]
	opMovN  // r[d:d+b] = r[a:a+b]
	opMovP  // q[d:d+b] = q[a:a+b]
	opZero  // clear r[d:d+a] and q[e:e+b]
	opConst // r[d:d+a] = constants from imm
	opText  // q[d] = string constant imm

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

	// Loads and stores of one numeric slot, d, at offset r[c] + imm.
	opLdFd // frame
	opStFd
	opLdGd // global
	opStGd
	opLdPd // pointer q[b], r[a]
	opStPd

	// Objects and slices. Results at n: d, p: e.
	opNew       // object of aux.cnt slots
	opMake      // slice of length r[a], capacity r[b]
	opSlice     // aux.args: operand, low, high, max
	opAppend    // slice aux.args[0] with slice aux.args[1]
	opAppendVal // slice aux.args[0] with aux.n elements in the frame at aux.args[1]
	opCopy      // slice aux.args[0] from aux.args[1], count to r[d]

	opClear    // zero the elements of slice r[a:], q[b]
	opArrayPtr // pointer to the first imm elements of slice r[a:], q[b]

	// Strings, which are an offset and a length in r and text in q.
	opStrIdx  // r[d] = byte r[c] of string r[a:], q[b]
	opStrEq   // r[d] = string r[a:], q[c] == string r[b:], q[e]
	opStrLt   //
	opStrLe   //
	opStrCat  // to r[d:], q[imm]
	opStrMin  //
	opStrMax  //
	opStrSub  // slice, like opSlice
	opStrNext // r[d:] = ok, position, rune from iterator r[a:], q[b]
	opStrConv // between strings and slices or runes: conversion imm

	// Maps, in q[c]. Keys are at n: a, p: b, and values at n: d, p: e.
	opMapMake // to q[e], of type imm
	opMapGet  // with aux.has[0], also whether the key is there
	opMapSet
	opMapDel
	opMapClear
	opMapLen  // to r[d]
	opMapIter // iterator over q[c] to n: d, p: e
	opMapNext // iterator r[a:], q[b]

	// Built-in packages, with arguments and results from n: a, p: b.
	opGasLeft
	opLog  // string at n: a, p: b
	opMath // function imm of r[a] and r[a+1]
	opDense

	opCount // how many there are
)

// String conversions.
const (
	convRune      = iota // integer to string
	convFromBytes        // []byte to string
	convFromRunes        // []rune to string
	convToBytes          // string to []byte
	convToRunes          // string to []rune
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
	kString
)

// Prices. Gas is counted on the operations of go/ssa and not on bytecode, so a
// better compiler back end does not change what a script pays.
const (
	gasCall     = 4
	gasAlloc    = 4
	gasAppend   = 2
	slotsPerGas = 8
	gasMap      = 4
	bytesPerGas = 64
	objectBytes = 96 // what an object takes besides its slots
	slotBytes   = 8
)

func gasSlots(n int) int64 { return int64(n) / slotsPerGas }

type function struct {
	name      string
	code      []instr
	lines     []int32
	aux       []aux
	consts    []uint64
	kept      layout // how many of consts and strs each frame gets
	constAt   int    // where they go in the frame
	nilAt     int    // where nils go in the reference bank
	nils      int
	strs      []*object
	strAt     int
	switches  []switchTable
	closureAt int  // where a closure finds its object, or -1
	library   bool // not written by the author of the script
	frame     layout
	// stretches tells which lines the gas of an opGas is for. Loaded programs
	// do not have it.
	stretches map[int32][]lineGas
}

type lineGas struct {
	line int32
	gas  int64
}

// Program is a compiled script. It is safe for concurrent use.
type Program struct {
	hosts   []hostEntry
	host    *hostType
	funcs   []*function
	entries map[string]entry
	init    int
	globals layout
	// variables is the part of the globals before the constant tables.
	variables layout
	maps      []*mapType
	tables    []constTable
}

type entry struct {
	fn              int
	params, results []int32 // kinds
}

// switchTable says where to go on for each value of a switch.
type switchTable struct {
	other  int32 // for values that are not listed
	low    uint64
	dense  []int32 // by value - low
	sparse map[uint64]int32
	texts  map[string]int32
}

// constTable is a package variable whose elements are constants. They are
// copied from here, and not set by code.
type constTable struct {
	name string
	at   layout // in the globals
	n    []uint64
	p    []*object
	// header is where the slice value goes, if the variable is a slice. The
	// elements are then in the globals too, after all variables.
	header *layout
	length int
}
