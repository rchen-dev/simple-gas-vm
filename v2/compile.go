package gasvm

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"math"

	"golang.org/x/tools/go/ssa"
)

const maxSource = 1 << 20

// Compile translates a script. filename is used in messages.
func (e *Env) Compile(filename, source string) (prog *Program, err error) {
	if len(source) > maxSource {
		return nil, fmt.Errorf("source exceeds %d bytes", maxSource)
	}
	files := token.NewFileSet()
	defer func() {
		switch r := recover().(type) {
		case nil:
		case failure:
			prog, err = nil, CompileError{files.Position(r.pos), r.message}
		default:
			panic(r)
		}
	}()
	file, err := parser.ParseFile(files, filename, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	if pos, message := check(file); message != "" {
		return nil, CompileError{files.Position(pos), message}
	}
	if pos, message := checkTypes(file); message != "" {
		return nil, CompileError{files.Position(pos), message}
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Implicits: map[ast.Node]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Scopes: map[ast.Node]*types.Scope{},
		Instances: map[*ast.Ident]types.Instance{}, FileVersions: map[*ast.File]string{},
	}
	conf := types.Config{Importer: e, Sizes: sizes, GoVersion: goVersion}
	pkg, err := conf.Check(file.Name.Name, files, []*ast.File{file}, info)
	if err != nil {
		return nil, err
	}

	build := ssa.NewProgram(files, ssa.InstantiateGenerics)
	for _, imported := range e.pkgs {
		build.CreatePackage(imported, nil, nil, true)
	}
	main := build.CreatePackage(pkg, []*ast.File{file}, info, false)
	main.Build()

	c := &compiler{env: e, files: files, main: main, layouts: layouts{}, ids: map[*ssa.Function]int{},
		globals: map[*ssa.Global]layout{}, prog: &Program{env: e, entries: map[string]entry{}}}
	for _, name := range pkg.Scope().Names() {
		if g, ok := main.Members[name].(*ssa.Global); ok {
			c.global(g)
		}
	}
	c.prog.init = c.function(main.Func("init"))
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			if obj, ok := info.Defs[fn.Name].(*types.Func); ok && fn.Name.Name != "_" && fn.Name.Name != "init" {
				id := c.function(build.FuncValue(obj))
				if fn.Recv == nil && fn.Name.IsExported() {
					if params, results, ok := kinds(obj.Type().(*types.Signature)); ok {
						c.prog.entries[fn.Name.Name] = entry{id, params, results}
					}
				}
			}
		}
	}
	for i := 0; i < len(c.todo); i++ { // compiling finds more functions
		*c.prog.funcs[i] = *c.compile(c.todo[i])
	}
	return c.prog, nil
}

// kinds lists the parameters and results of a function that a host can call.
func kinds(s *types.Signature) (params, results []int32, ok bool) {
	list := func(t *types.Tuple) (out []int32) {
		for i := range t.Len() {
			b, basic := t.At(i).Type().Underlying().(*types.Basic)
			if !basic || kindOf(b) < 0 {
				ok = false
				return nil
			}
			out = append(out, kindOf(b))
		}
		return out
	}
	ok = true
	params = list(s.Params())
	results = list(s.Results())
	return params, results, ok && len(params) <= 8
}

func kindOf(b *types.Basic) int32 {
	switch b.Kind() {
	case types.Int8:
		return kInt8
	case types.Int16:
		return kInt16
	case types.Int32, types.UntypedRune:
		return kInt32
	case types.Int, types.Int64, types.UntypedInt:
		return kInt64
	case types.Uint8:
		return kUint8
	case types.Uint16:
		return kUint16
	case types.Uint32:
		return kUint32
	case types.Uint, types.Uint64:
		return kUint64
	case types.Float32:
		return kFloat32
	case types.Float64, types.UntypedFloat:
		return kFloat64
	case types.Bool, types.UntypedBool:
		return kBool
	}
	return -1
}

type failure struct {
	pos     token.Pos
	message string
}

type compiler struct {
	env     *Env
	files   *token.FileSet
	main    *ssa.Package
	layouts layouts
	prog    *Program
	ids     map[*ssa.Function]int
	todo    []*ssa.Function
	globals map[*ssa.Global]layout
}

func (c *compiler) global(g *ssa.Global) layout {
	if at, ok := c.globals[g]; ok {
		return at
	}
	at := c.prog.globals
	c.globals[g] = at
	c.prog.globals = at.plus(c.layout(deref(g.Type()), g.Pos()))
	if c.prog.globals.slots() > maxSlots {
		panic(failure{g.Pos(), "package variables are too large"})
	}
	return at
}

func (c *compiler) layout(t types.Type, pos token.Pos) (l layout) {
	defer func() {
		switch r := recover().(type) {
		case nil:
		case layoutError:
			panic(failure{pos, string(r)})
		default:
			panic(r)
		}
	}()
	return c.layouts.of(t)
}

func (c *compiler) function(fn *ssa.Function) int {
	id, ok := c.ids[fn]
	if !ok {
		id = len(c.todo)
		c.ids[fn] = id
		c.todo = append(c.todo, fn)
		c.prog.funcs = append(c.prog.funcs, &function{})
	}
	return id
}

// emitter writes the code of one function.
type emitter struct {
	*compiler
	*placer
	src    *ssa.Function
	out    *function
	pos    token.Pos
	consts map[uint64]int
	// The frame holds, in this order, the slots given out by the placer,
	// constants or nils, scratch slots, and the arguments of calls. The sizes
	// of the last three are only known after a first pass over the function.
	scratch, maxScratch, maxArgs layout
	scratchAt, argsAt            layout
	starts                       []int // of blocks
	fixups                       []fixup
	stubs                        []stub
}

type fixup struct{ at, block int }

type stub struct {
	jump     int
	from, to *ssa.BasicBlock
}

func (c *compiler) compile(fn *ssa.Function) *function {
	// Report unusable types first, so that the passes can rely on layouts.
	for _, p := range fn.Params {
		c.layout(p.Type(), p.Pos())
		if ptr, ok := p.Type().Underlying().(*types.Pointer); ok {
			c.layout(ptr.Elem(), p.Pos())
		}
	}
	for _, b := range fn.Blocks {
		for _, in := range b.Instrs {
			pos := in.Pos()
			if !pos.IsValid() {
				pos = fn.Pos()
			}
			if v, ok := in.(ssa.Value); ok {
				if _, isRange := in.(*ssa.Range); isRange {
					panic(failure{pos, "range over this type is not supported yet"})
				}
				c.layout(v.Type(), pos)
				if ptr, ok := v.Type().Underlying().(*types.Pointer); ok {
					c.layout(ptr.Elem(), pos)
				}
			}
			for _, o := range in.Operands(nil) {
				if *o == nil {
					continue
				}
				switch (*o).(type) {
				case *ssa.Builtin:
				case *ssa.Function:
					if call, ok := in.(*ssa.Call); !ok || call.Call.Value != *o {
						panic(failure{pos, "function values are not supported yet"})
					}
				default:
					c.layout((*o).Type(), pos)
				}
			}
		}
	}
	e := &emitter{compiler: c, placer: place(fn, c.layouts), src: fn, consts: map[uint64]int{}}
	e.out = &function{name: fn.Name()}
	e.pass()
	n, p := len(e.out.consts), e.out.nils
	e.out = &function{name: fn.Name(), consts: e.out.consts, nils: p}
	e.scratchAt = e.size.plus(layout{n, p})
	e.argsAt = e.scratchAt.plus(e.maxScratch)
	e.out.constAt, e.out.nilAt = e.size.n, e.size.p
	e.out.frame = e.argsAt.plus(e.maxArgs)
	if e.out.frame.n >= window || e.out.frame.p >= window {
		panic(failure{fn.Pos(), "function is too large"})
	}
	e.pass()
	if len(e.out.consts) != n || e.out.nils != p {
		panic("gasvm: passes differ")
	}
	return e.out
}

func (e *emitter) fail(format string, args ...any) {
	pos := e.pos
	if !pos.IsValid() {
		pos = e.src.Pos()
	}
	panic(failure{pos, fmt.Sprintf(format, args...)})
}

func (e *emitter) emit(i instr) int {
	e.out.code = append(e.out.code, i)
	e.out.lines = append(e.out.lines, int32(e.files.Position(e.pos).Line))
	return len(e.out.code) - 1
}

func (e *emitter) aux(a aux) int32 {
	e.out.aux = append(e.out.aux, a)
	return int32(len(e.out.aux) - 1)
}

// temp returns scratch slots that last until the next SSA instruction.
func (e *emitter) temp(l layout) layout {
	at := e.scratchAt.plus(e.scratch)
	e.scratch = e.scratch.plus(l)
	e.maxScratch = layout{max(e.maxScratch.n, e.scratch.n), max(e.maxScratch.p, e.scratch.p)}
	return at
}

func (e *emitter) args(l layout) layout {
	e.maxArgs = layout{max(e.maxArgs.n, l.n), max(e.maxArgs.p, l.p)}
	return e.argsAt
}

func (e *emitter) constant(v uint64) int {
	i, ok := e.consts[v]
	if !ok {
		i = len(e.out.consts)
		e.consts[v] = i
		e.out.consts = append(e.out.consts, v)
	}
	return e.size.n + i
}

// s narrows a slot. The first pass may produce numbers that do not fit. The
// check of the frame size makes the second one safe.
func s(n int) uint16 { return uint16(n) }

func (e *emitter) val(v ssa.Value) layout {
	switch v := v.(type) {
	case *ssa.Const:
		return e.constValue(v)
	case *ssa.Global:
		at := e.temp(layout{1, 1})
		e.lea(e.address(v), at)
		return at
	}
	switch e.mode[v] {
	case isPart:
		part := e.parts[v]
		if e.mode[part.of] == inFrame {
			return e.at[part.of].plus(part.off)
		}
		return e.val(part.of).plus(part.off)
	case isAddress:
		at := e.temp(layout{1, 1})
		e.lea(e.address(v), at)
		return at
	}
	return e.at[v]
}

func (e *emitter) constValue(c *ssa.Const) layout {
	l := e.layouts.of(c.Type())
	if c.Value == nil {
		// The zero value of any type.
		if l.p > e.out.nils {
			e.out.nils = l.p
		}
		at := layout{0, e.size.p}
		switch {
		case l.n == 1:
			at.n = e.constant(0)
		case l.n > 1:
			at.n = e.temp(layout{l.n, 0}).n
			e.emit(instr{op: opZero, d: s(at.n), a: s(l.n)})
		}
		return at
	}
	b := c.Type().Underlying().(*types.Basic)
	var v uint64
	switch kind := kindOf(b); kind {
	case kBool:
		v = b2u(constant.BoolVal(c.Value))
	case kFloat32:
		f, _ := constant.Float32Val(c.Value)
		v = uf32(f)
	case kFloat64:
		f, _ := constant.Float64Val(c.Value)
		v = uf64(f)
	case kUint8, kUint16, kUint32, kUint64:
		v = c.Uint64()
	default:
		v = uint64(c.Int64())
	}
	return layout{e.constant(v), 0}
}

// Addresses.

type base uint8

const (
	baseFrame base = iota
	baseGlobal
	basePointer
	baseSlice
)

// address is a place in memory: base + off + scaled + index*stride.
type address struct {
	base   base
	at     layout // the frame variable, or the slots of the pointer or slice
	off    layout
	scaled int       // slot of a packed offset, or -1
	index  ssa.Value // or nil
	n      int64     // length of the array that index is for
	stride layout
}

func (e *emitter) address(v ssa.Value) address {
	switch v := v.(type) {
	case *ssa.Alloc:
		if e.mode[v] == inFrame {
			return address{base: baseFrame, at: e.at[v], scaled: -1}
		}
	case *ssa.Global:
		return address{base: baseGlobal, off: e.global(v), scaled: -1}
	case *ssa.FieldAddr:
		if e.mode[v] == isAddress {
			return e.fieldAddress(v)
		}
	case *ssa.IndexAddr:
		if e.mode[v] == isAddress {
			return e.indexAddress(v)
		}
	}
	return address{base: basePointer, at: e.val(v), scaled: -1}
}

func (e *emitter) fieldAddress(v *ssa.FieldAddr) address {
	a := e.address(v.X)
	a.off = a.off.plus(e.layouts.field(deref(v.X.Type()), v.Field))
	return a
}

func (e *emitter) indexAddress(v *ssa.IndexAddr) address {
	elem := e.layouts.of(deref(v.Type()))
	if _, ok := v.X.Type().Underlying().(*types.Slice); ok {
		return address{base: baseSlice, at: e.val(v.X), scaled: -1, index: v.Index, stride: elem}
	}
	a := e.address(v.X)
	n := deref(v.X.Type()).Underlying().(*types.Array).Len()
	if c, ok := v.Index.(*ssa.Const); ok && a.base != baseSlice {
		i := c.Int64()
		if i < 0 || i >= n {
			e.fail("index %d is out of range", i)
		}
		a.off = a.off.plus(elem.times(int(i)))
		return a
	}
	if a.index != nil {
		a = e.scale(a)
	}
	a.index, a.n, a.stride = v.Index, n, elem
	return a
}

// scale turns the index of an address into an offset.
func (e *emitter) scale(a address) address {
	if a.index == nil {
		return a
	}
	if a.base == baseSlice {
		at := e.temp(layout{1, 1})
		e.lea(a, at)
		return address{base: basePointer, at: at, scaled: -1}
	}
	add := a.scaled
	if add < 0 {
		add = e.constant(0)
	}
	at := e.temp(layout{1, 0}).n
	e.emit(instr{op: opScale, a: s(e.val(a.index).n), b: s(add), d: s(at), imm: e.aux(aux{n: a.n, stride: a.stride.packed()})})
	a.scaled, a.index = at, nil
	return a
}

// lea computes a pointer.
func (e *emitter) lea(a address, to layout) {
	i := instr{d: s(to.n), e: s(to.p), a: s(a.at.n), b: s(a.at.p)}
	if a.base == baseSlice {
		i.op, i.c = opLeaS, s(e.val(a.index).n)
		i.imm = e.aux(aux{off: a.off.packed(), stride: a.stride.packed()})
		e.emit(i)
		return
	}
	a = e.scale(a)
	i.op = opLeaP
	if a.base == baseGlobal {
		i.op = opLeaG
	}
	i.c = s(e.scaledOrZero(a))
	i.imm = e.aux(aux{off: a.off.packed()})
	e.emit(i)
}

func (e *emitter) scaledOrZero(a address) int {
	if a.scaled < 0 {
		return e.constant(0)
	}
	return a.scaled
}

// transfer loads cnt slots from an address to the frame, or stores them.
func (e *emitter) transfer(a address, reg, cnt layout, store bool) {
	if cnt.slots() == 0 {
		return
	}
	pick := func(load op) op {
		if store {
			return load + 1
		}
		return load
	}
	small := cnt == layout{1, 0} && a.scaled < 0
	i := instr{d: s(reg.n), e: s(reg.p), a: s(a.at.n), b: s(a.at.p)}
	switch a.base {
	case baseFrame:
		if a.index == nil && a.scaled < 0 {
			if v := a.at.plus(a.off); store {
				e.move(v, reg, cnt)
			} else {
				e.move(reg, v, cnt)
			}
			return
		}
		if small {
			e.emit(instr{op: pick(opLdFi), a: s(e.val(a.index).n), b: s(a.at.n + a.off.n), d: s(reg.n), e: s(a.stride.n), imm: int32(a.n)})
			return
		}
		a = e.scale(a)
		i.op, i.c, i.imm = pick(opLdFN), s(a.scaled), e.aux(aux{cnt: cnt, args: [5]layout{a.at.plus(a.off)}})
	case baseGlobal:
		if small && a.index == nil {
			e.emit(instr{op: pick(opLdG), d: s(reg.n), imm: int32(a.off.n)})
			return
		}
		if small && a.stride.n < window {
			e.emit(instr{op: pick(opLdGi), a: s(e.val(a.index).n), d: s(reg.n), e: s(a.stride.n), imm: e.aux(aux{n: a.n, off: a.off.packed()})})
			return
		}
		a = e.scale(a)
		i.op, i.c, i.imm = pick(opLdGN), s(e.scaledOrZero(a)), e.aux(aux{cnt: cnt, off: a.off.packed()})
	case basePointer:
		if small && a.index == nil {
			i.op, i.imm = pick(opLdP), int32(a.off.n)
			break
		}
		a = e.scale(a)
		i.op, i.c, i.imm = pick(opLdPN), s(e.scaledOrZero(a)), e.aux(aux{cnt: cnt, off: a.off.packed()})
	case baseSlice:
		i.c = s(e.val(a.index).n)
		if small && a.stride.n < window {
			i.op, i.e, i.imm = pick(opLdS), s(a.stride.n), int32(a.off.n)
			break
		}
		i.op, i.imm = pick(opLdSN), e.aux(aux{cnt: cnt, off: a.off.packed(), stride: a.stride.packed()})
	}
	e.emit(i)
}

// Moves.

func (e *emitter) move(to, from, cnt layout) {
	if cnt.n > 0 && to.n != from.n {
		if cnt.n == 1 {
			e.emit(instr{op: opMov, d: s(to.n), a: s(from.n)})
		} else {
			e.emit(instr{op: opMovN, d: s(to.n), a: s(from.n), b: s(cnt.n)})
		}
	}
	if cnt.p > 0 && to.p != from.p {
		e.emit(instr{op: opMovP, d: s(to.p), a: s(from.p), b: s(cnt.p)})
	}
}

type transferSlots struct{ to, from, n int }

// moveAll performs moves as if they happened at the same time.
func (e *emitter) moveAll(to, from, cnt []layout) {
	var n, p []transferSlots
	for i := range to {
		if cnt[i].n > 0 && to[i].n != from[i].n {
			n = append(n, transferSlots{to[i].n, from[i].n, cnt[i].n})
		}
		if cnt[i].p > 0 && to[i].p != from[i].p {
			p = append(p, transferSlots{to[i].p, from[i].p, cnt[i].p})
		}
	}
	e.order(n, func(to, from, k int) { e.move(layout{to, 0}, layout{from, 0}, layout{k, 0}) },
		func(k int) int { return e.temp(layout{k, 0}).n })
	e.order(p, func(to, from, k int) { e.move(layout{0, to}, layout{0, from}, layout{0, k}) },
		func(k int) int { return e.temp(layout{0, k}).p })
}

func (e *emitter) order(moves []transferSlots, move func(to, from, n int), temp func(int) int) {
	for len(moves) > 0 {
		progress := false
		for i, m := range moves {
			blocked := false
			for j, o := range moves {
				if i != j && m.to < o.from+o.n && o.from < m.to+m.n {
					blocked = true
				}
			}
			if !blocked {
				move(m.to, m.from, m.n)
				moves = append(moves[:i:i], moves[i+1:]...)
				progress = true
				break
			}
		}
		if !progress { // a cycle: save one source
			at := temp(moves[0].n)
			move(at, moves[0].from, moves[0].n)
			moves[0].from = at
		}
	}
}

// Gas.

// gas is the price of an instruction as far as it is known now.
func (e *emitter) gas(in ssa.Instruction) int64 {
	switch in := in.(type) {
	case *ssa.Phi, *ssa.DebugRef, *ssa.FieldAddr, *ssa.Field, *ssa.Extract, *ssa.ChangeType:
		return 0
	case *ssa.Store:
		return 1 + gasSlots(e.layouts.of(in.Val.Type()).slots())
	case *ssa.UnOp:
		return 1 + gasSlots(e.layouts.of(in.Type()).slots())
	case *ssa.BinOp:
		return 1 + gasSlots(e.layouts.of(in.X.Type()).slots())
	case *ssa.Index:
		return 1 + gasSlots(e.layouts.of(in.X.Type()).slots())
	case *ssa.Alloc:
		slots := gasSlots(e.layouts.of(deref(in.Type())).slots())
		if e.mode[in] == inFrame {
			return slots
		}
		return gasAlloc + slots
	case *ssa.MakeSlice:
		return gasAlloc
	case *ssa.Return:
		n := 0
		for _, r := range in.Results {
			n += e.layouts.of(r.Type()).slots()
		}
		return 1 + gasSlots(n)
	case *ssa.Call:
		n := 0
		for _, a := range in.Call.Args {
			n += e.layouts.of(a.Type()).slots()
		}
		switch f := in.Call.Value.(type) {
		case *ssa.Builtin:
			switch f.Name() {
			case "len", "cap":
				return 0
			case "append":
				return gasAppend
			}
			return 1
		case *ssa.Function:
			if e.isInit(f) {
				return 0
			}
			if id, ok := e.env.hosts[f.Object()]; ok {
				if e.env.funcs[id].op != opInvalid {
					return 1
				}
				return gasSlots(n) // the host's price comes on top
			}
		}
		return gasCall + gasSlots(n)
	}
	return 1
}

// isInit recognises the calls that set up imported packages.
func (e *emitter) isInit(f *ssa.Function) bool {
	return f.Pkg != e.main && f.Name() == "init" && f.Object() == nil
}

// observes reports whether gas must be exact after an instruction. All gas up
// to and including it is charged before, and the rest after.
func (e *emitter) observes(in ssa.Instruction) bool {
	call, ok := in.(*ssa.Call)
	if !ok {
		return false
	}
	f, ok := call.Call.Value.(*ssa.Function)
	return ok && !e.isInit(f)
}

func (e *emitter) charge(instrs []ssa.Instruction) {
	var gas int64
	for _, in := range instrs {
		gas += e.gas(in)
		if e.observes(in) {
			break
		}
	}
	for gas > 0 {
		part := min(gas, math.MaxInt32)
		e.emit(instr{op: opGas, imm: int32(part)})
		gas -= part
	}
}

// Code.

func (e *emitter) pass() {
	e.starts = make([]int, len(e.src.Blocks))
	e.fixups, e.stubs = nil, nil
	for i, b := range e.src.Blocks {
		e.starts[i] = len(e.out.code)
		var next *ssa.BasicBlock
		if i+1 < len(e.src.Blocks) {
			next = e.src.Blocks[i+1]
		}
		e.block(b, next)
	}
	for i := 0; i < len(e.stubs); i++ {
		st := e.stubs[i]
		e.out.code[st.jump].imm = int32(len(e.out.code))
		e.scratch = layout{}
		e.edge(st.from, st.to)
		e.jump(instr{op: opJmp}, st.to)
	}
	for _, f := range e.fixups {
		// Charge for the target block in the jump.
		target := e.starts[f.block]
		in := &e.out.code[f.at]
		if t := e.out.code[target]; t.op == opGas && t.imm < window {
			in.e = uint16(t.imm)
			target++
		}
		in.imm = int32(target)
	}
}

func (e *emitter) jump(i instr, to *ssa.BasicBlock) {
	e.fixups = append(e.fixups, fixup{e.emit(i), to.Index})
}

func hasPhis(b *ssa.BasicBlock) bool {
	_, ok := b.Instrs[0].(*ssa.Phi)
	return ok
}

// edge moves the values that the phis of a block take from a predecessor.
func (e *emitter) edge(from, to *ssa.BasicBlock) {
	if !hasPhis(to) {
		return
	}
	pred := 0
	for i, p := range to.Preds {
		if p == from {
			pred = i
		}
	}
	var dst, src, cnt []layout
	for _, in := range to.Instrs {
		phi, ok := in.(*ssa.Phi)
		if !ok {
			break
		}
		l := e.layouts.of(phi.Type())
		if l.slots() == 0 {
			continue
		}
		dst, src, cnt = append(dst, e.at[phi]), append(src, e.val(phi.Edges[pred])), append(cnt, l)
	}
	e.moveAll(dst, src, cnt)
}

func (e *emitter) block(b, next *ssa.BasicBlock) {
	e.charge(b.Instrs)
	for i, in := range b.Instrs {
		e.scratch = layout{}
		if in.Pos().IsValid() {
			e.pos = in.Pos()
		}
		switch in := in.(type) {
		case *ssa.Jump:
			to := b.Succs[0]
			e.edge(b, to)
			if to == next {
				return
			}
			if to.Index <= b.Index && e.isLoopTest(to) {
				// Repeat the test here to save a jump per round.
				e.block(to, next)
				return
			}
			e.jump(instr{op: opJmp}, to)
			return
		case *ssa.If:
			e.branch(in, b, next)
			return
		case *ssa.Return:
			var dst, src, cnt []layout
			var at layout
			for _, r := range in.Results {
				l := e.layouts.of(r.Type())
				dst, src, cnt = append(dst, at), append(src, e.val(r)), append(cnt, l)
				at = at.plus(l)
			}
			e.args(at) // the frame must have room for the results
			e.moveAll(dst, src, cnt)
			e.emit(instr{op: opRet})
			return
		default:
			e.instruction(in)
			if e.observes(in) {
				e.charge(b.Instrs[i+1:])
			}
		}
	}
}

// isLoopTest recognises small blocks that only decide whether to go on.
func (e *emitter) isLoopTest(b *ssa.BasicBlock) bool {
	if _, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If); !ok {
		return false
	}
	n := 0
	for _, in := range b.Instrs {
		if _, ok := in.(*ssa.Phi); !ok {
			n++
		}
	}
	return n <= 4
}

func (e *emitter) branch(in *ssa.If, b, next *ssa.BasicBlock) {
	yes, no := b.Succs[0], b.Succs[1]
	i := instr{op: opJnz}
	inverse := opJz
	if cmp, ok := in.Cond.(*ssa.BinOp); ok && e.mode[cmp] == inBranch {
		x, y := s(e.val(cmp.X).n), s(e.val(cmp.Y).n)
		less, lessEq := opJlt, opJle
		if cmp.X.Type().Underlying().(*types.Basic).Info()&types.IsUnsigned != 0 {
			less, lessEq = opJltu, opJleu
		}
		i.a, i.b = x, y
		switch cmp.Op {
		case token.EQL:
			i.op, inverse = opJeq, opJne
		case token.NEQ:
			i.op, inverse = opJne, opJeq
		case token.LSS: // the inverse is y <= x
			i.op, inverse = less, lessEq
		case token.LEQ:
			i.op, inverse = lessEq, less
		case token.GTR: // y < x, the inverse is x <= y
			i.op, inverse, i.a, i.b = less, lessEq, y, x
		case token.GEQ:
			i.op, inverse, i.a, i.b = lessEq, less, y, x
		}
	} else {
		i.a = s(e.val(in.Cond).n)
	}
	if yes == next || hasPhis(yes) && !hasPhis(no) && no != next {
		i.op = inverse
		switch i.op {
		case opJlt, opJle, opJltu, opJleu:
			i.a, i.b = i.b, i.a
		}
		yes, no = no, yes
	}
	if hasPhis(yes) {
		e.stubs = append(e.stubs, stub{e.emit(i), b, yes})
	} else {
		e.jump(i, yes)
	}
	e.edge(b, no)
	if no != next {
		e.jump(instr{op: opJmp}, no)
	}
}

func (e *emitter) instruction(in ssa.Instruction) {
	v, isValue := in.(ssa.Value)
	if isValue && e.mode[v] != inSlots && e.mode[v] != inFrame {
		return
	}
	var to layout
	if isValue {
		to = e.at[v]
	}
	switch in := in.(type) {
	case *ssa.DebugRef, *ssa.Phi:
	case *ssa.Alloc:
		l := e.layouts.of(deref(in.Type()))
		if e.mode[in] == inFrame {
			if l.slots() > 0 {
				e.emit(instr{op: opZero, d: s(to.n), a: s(l.n), e: s(to.p), b: s(l.p)})
			}
			return
		}
		e.emit(instr{op: opNew, d: s(to.n), e: s(to.p), imm: e.aux(aux{cnt: l})})
	case *ssa.Store:
		reg := e.val(in.Val)
		e.transfer(e.address(in.Addr), reg, e.layouts.of(in.Val.Type()), true)
	case *ssa.UnOp:
		e.unary(in, to)
	case *ssa.BinOp:
		e.binary(in, to)
	case *ssa.Convert:
		e.convert(in, to)
	case *ssa.FieldAddr:
		e.lea(e.fieldAddress(in), to)
	case *ssa.IndexAddr:
		e.lea(e.indexAddress(in), to)
	case *ssa.Index:
		array, ok := in.X.Type().Underlying().(*types.Array)
		if !ok {
			e.fail("cannot index this type yet")
		}
		elem := e.layouts.of(in.Type())
		e.transfer(address{base: baseFrame, at: e.val(in.X), scaled: -1, index: in.Index, n: array.Len(), stride: elem}, to, elem, false)
	case *ssa.MakeSlice:
		elem := e.layouts.of(in.Type().Underlying().(*types.Slice).Elem())
		e.emit(instr{op: opMake, a: s(e.val(in.Len).n), b: s(e.val(in.Cap).n), d: s(to.n), e: s(to.p), imm: e.aux(aux{cnt: elem})})
	case *ssa.Slice:
		x := aux{n: -1}
		switch t := in.X.Type().Underlying().(type) {
		case *types.Slice:
			x.stride = e.layouts.of(t.Elem()).packed()
		case *types.Pointer:
			array := t.Elem().Underlying().(*types.Array)
			x.n, x.stride = array.Len(), e.layouts.of(array.Elem()).packed()
		default:
			e.fail("cannot slice this type yet")
		}
		x.args[0] = e.val(in.X)
		for i, bound := range []ssa.Value{in.Low, in.High, in.Max} {
			if bound != nil {
				x.has[i], x.args[i+1] = true, e.val(bound)
			}
		}
		e.emit(instr{op: opSlice, d: s(to.n), e: s(to.p), imm: e.aux(x)})
	case *ssa.Call:
		e.call(in, to)
	default:
		e.fail("%T is not supported yet", in)
	}
}

func isFloat(t types.Type) (bits int) {
	if b, ok := t.Underlying().(*types.Basic); ok {
		switch kindOf(b) {
		case kFloat32:
			return 32
		case kFloat64:
			return 64
		}
	}
	return 0
}

// wrap brings a result back into the range of its integer type.
func (e *emitter) wrap(t types.Type, to layout) {
	b := t.Underlying().(*types.Basic)
	switch kind := kindOf(b); kind {
	case kInt64, kUint64, kBool:
	default:
		e.emit(instr{op: opExt, a: s(to.n), d: s(to.n), imm: kind})
	}
}

func (e *emitter) unary(in *ssa.UnOp, to layout) {
	if in.Op == token.MUL {
		e.transfer(e.address(in.X), to, e.layouts.of(in.Type()), false)
		return
	}
	i := instr{a: s(e.val(in.X).n), d: s(to.n)}
	bits := isFloat(in.Type())
	switch {
	case in.Op == token.NOT:
		i.op = opNot
	case in.Op == token.SUB && bits == 32:
		i.op = opNegF32
	case in.Op == token.SUB && bits == 64:
		i.op = opNegF64
	case in.Op == token.SUB:
		i.op, i.a, i.b = opSub, s(e.constant(0)), i.a
	case in.Op == token.XOR:
		i.op, i.b = opXor, s(e.constant(math.MaxUint64))
	default:
		e.fail("operator %s is not available in scripts", in.Op)
	}
	e.emit(i)
	if bits == 0 && in.Op != token.NOT {
		e.wrap(in.Type(), to)
	}
}

func (e *emitter) binary(in *ssa.BinOp, to layout) {
	switch in.Op {
	case token.EQL, token.NEQ:
		e.equal(in, to)
		return
	}
	x, y := s(e.val(in.X).n), s(e.val(in.Y).n)
	i := instr{a: x, b: y, d: s(to.n)}
	b := in.X.Type().Underlying().(*types.Basic)
	unsigned := b.Info()&types.IsUnsigned != 0
	bits := isFloat(b)
	narrow := kindOf(b) == kInt32
	choose := func(signed, unsignedOp, f32, f64 op) op {
		switch {
		case bits == 32:
			return f32
		case bits == 64:
			return f64
		case unsigned:
			return unsignedOp
		}
		return signed
	}
	switch in.Op {
	case token.LSS, token.GTR:
		i.op = choose(opLt, opLtu, opLtF32, opLtF64)
	case token.LEQ, token.GEQ:
		i.op = choose(opLe, opLeu, opLeF32, opLeF64)
	}
	if i.op != opInvalid {
		if in.Op == token.GTR || in.Op == token.GEQ {
			i.a, i.b = y, x
		}
		e.emit(i)
		return
	}
	wraps := bits == 0
	switch in.Op {
	case token.ADD, token.SUB, token.MUL:
		n := op(in.Op - token.ADD)
		if narrow {
			i.op, wraps = opAdd32+n, false
		} else {
			i.op = choose(opAdd, opAdd, opAddF32, opAddF64) + n
		}
	case token.QUO:
		i.op = choose(opDivS, opDivU, opDivF32, opDivF64)
	case token.REM:
		i.op = choose(opRemS, opRemU, opInvalid, opInvalid)
	case token.AND, token.OR, token.XOR, token.AND_NOT:
		i.op = map[token.Token]op{token.AND: opAnd, token.OR: opOr, token.XOR: opXor, token.AND_NOT: opAndNot}[in.Op]
		wraps = false
	case token.SHL, token.SHR:
		if _, isConst := in.Y.(*ssa.Const); !isConst && in.Y.Type().Underlying().(*types.Basic).Info()&types.IsUnsigned == 0 {
			e.emit(instr{op: opShiftCount, a: y})
		}
		i.op = opShl
		if in.Op == token.SHR {
			i.op, wraps = choose(opShrS, opShrU, opInvalid, opInvalid), false
		}
	default:
		e.fail("operator %s is not available in scripts", in.Op)
	}
	e.emit(i)
	if wraps {
		e.wrap(in.Type(), to)
	}
}

func isNil(v ssa.Value) bool {
	c, ok := v.(*ssa.Const)
	return ok && c.IsNil()
}

func (e *emitter) equal(in *ssa.BinOp, to layout) {
	if _, ok := in.X.Type().Underlying().(*types.Slice); ok {
		v := in.X
		if isNil(v) {
			v = in.Y
		}
		e.emit(instr{op: opIsNil, a: s(e.val(v).p), d: s(to.n)})
	} else {
		var parts []types.Type
		e.leaves(in.X.Type(), &parts)
		x, y := e.val(in.X), e.val(in.Y)
		switch len(parts) {
		case 0:
			e.emit(instr{op: opMov, a: s(e.constant(1)), d: s(to.n)})
		case 1:
			e.equalPart(parts[0], x, y, to.n)
		default:
			// The operands may share slots with the result.
			all, one := e.temp(layout{1, 0}).n, e.temp(layout{1, 0}).n
			for i, t := range parts {
				if i == 0 {
					e.equalPart(t, x, y, all)
				} else {
					e.equalPart(t, x, y, one)
					e.emit(instr{op: opAnd, a: s(all), b: s(one), d: s(all)})
				}
				l := e.layouts.of(t)
				x, y = x.plus(l), y.plus(l)
			}
			e.emit(instr{op: opMov, a: s(all), d: s(to.n)})
		}
	}
	if in.Op == token.NEQ {
		e.emit(instr{op: opNot, a: s(to.n), d: s(to.n)})
	}
}

// leaves lists the basic types and pointers that make up a type.
func (e *emitter) leaves(t types.Type, out *[]types.Type) {
	if len(*out) > 1000 {
		e.fail("values of this type are too large to compare")
	}
	switch u := t.Underlying().(type) {
	case *types.Struct:
		for i := range u.NumFields() {
			e.leaves(u.Field(i).Type(), out)
		}
	case *types.Array:
		if e.layouts.of(t).slots() > 0 {
			for range u.Len() {
				e.leaves(u.Elem(), out)
			}
		}
	default:
		*out = append(*out, t)
	}
}

func (e *emitter) equalPart(t types.Type, x, y layout, to int) {
	i := instr{op: opEq, a: s(x.n), b: s(y.n), d: s(to)}
	if _, ok := t.Underlying().(*types.Pointer); ok {
		i.op, i.c, i.e = opEqP, s(x.p), s(y.p)
	} else if bits := isFloat(t); bits == 32 {
		i.op = opEqF32
	} else if bits == 64 {
		i.op = opEqF64
	}
	e.emit(i)
}

func (e *emitter) convert(in *ssa.Convert, to layout) {
	from, ok1 := in.X.Type().Underlying().(*types.Basic)
	target, ok2 := in.Type().Underlying().(*types.Basic)
	if !ok1 || !ok2 {
		e.fail("conversion from %s to %s is not supported yet", in.X.Type(), in.Type())
	}
	x := e.val(in.X)
	fromBits, toBits := isFloat(from), isFloat(target)
	i := instr{a: s(x.n), d: s(to.n)}
	switch {
	case fromBits == toBits && fromBits > 0:
		i.op = opMov
	case fromBits == 32 && toBits == 64:
		i.op = opF32ToF64
	case fromBits == 64 && toBits == 32:
		i.op = opF64ToF32
	case fromBits > 0:
		if fromBits == 32 {
			e.emit(instr{op: opF32ToF64, a: i.a, d: i.d})
			i.a = i.d
		}
		i.op, i.imm = opFToI, kindOf(target)
	case toBits > 0:
		i.op = opIToF32
		if from.Info()&types.IsUnsigned != 0 {
			i.op = opUToF32
		}
		if toBits == 64 {
			i.op++
		}
	default:
		i.op, i.imm = opExt, kindOf(target)
	}
	e.emit(i)
}

func (e *emitter) call(in *ssa.Call, to layout) {
	switch f := in.Call.Value.(type) {
	case *ssa.Builtin:
		e.builtin(in, f.Name(), to)
	case *ssa.Function:
		if e.isInit(f) {
			return
		}
		var dst, src, cnt []layout
		var size layout
		for _, a := range in.Call.Args {
			l := e.layouts.of(a.Type())
			dst, src, cnt = append(dst, size), append(src, e.val(a)), append(cnt, l)
			size = size.plus(l)
		}
		results := e.layouts.of(in.Type())
		at := e.args(layout{max(size.n, results.n), max(size.p, results.p)})
		for i := range dst {
			e.move(at.plus(dst[i]), src[i], cnt[i])
		}
		i := instr{a: s(at.n), b: s(at.p)}
		if id, ok := e.env.hosts[f.Object()]; ok {
			i.op, i.imm = opHost, int32(id)
			if h := e.env.funcs[id]; h.op != opInvalid {
				i.op, i.imm = h.op, h.arg
			}
		} else {
			if len(f.Blocks) == 0 {
				e.fail("cannot call %s", f.Name())
			}
			i.op, i.imm = opCall, int32(e.function(f))
		}
		e.emit(i)
		if len(users(in.Referrers())) > 0 {
			e.move(to, at, results)
		}
	default:
		e.fail("function values are not supported yet")
	}
}

func (e *emitter) builtin(in *ssa.Call, name string, to layout) {
	args := in.Call.Args
	switch name {
	case "min", "max":
		o := opMin
		if name == "max" {
			o = opMax
		}
		kind := kindOf(in.Type().Underlying().(*types.Basic))
		at := e.temp(layout{1, 0}).n
		e.emit(instr{op: opMov, a: s(e.val(args[0]).n), d: s(at)})
		for _, a := range args[1:] {
			e.emit(instr{op: o, a: s(at), b: s(e.val(a).n), d: s(at), imm: kind})
		}
		e.emit(instr{op: opMov, a: s(at), d: s(to.n)})
	case "append":
		elem := e.layouts.of(in.Type().Underlying().(*types.Slice).Elem())
		x := aux{cnt: elem}
		x.args[0] = e.val(args[0])
		i := instr{op: opAppend, d: s(to.n), e: s(to.p)}
		if a := e.variadic[args[1]]; a != nil {
			i.op = opAppendVal
			x.args[1], x.n = e.at[a], deref(a.Type()).Underlying().(*types.Array).Len()
		} else {
			x.args[1] = e.val(args[1])
		}
		i.imm = e.aux(x)
		e.emit(i)
	case "copy":
		x := aux{cnt: e.layouts.of(args[0].Type().Underlying().(*types.Slice).Elem())}
		x.args[0], x.args[1] = e.val(args[0]), e.val(args[1])
		d := to.n
		if len(users(in.Referrers())) == 0 {
			d = e.temp(layout{1, 0}).n
		}
		e.emit(instr{op: opCopy, d: s(d), imm: e.aux(x)})
	default:
		e.fail("%s is not supported yet", name)
	}
}
