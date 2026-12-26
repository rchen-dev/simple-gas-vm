package gasvm

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"math"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// Compile translates a script. filename is used in messages.
func (e *Env) Compile(filename, source string) (*Program, error) {
	if len(source) > maxSource {
		return nil, fmt.Errorf("source exceeds %d bytes", maxSource)
	}
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, filename, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	prog, _, err := e.compile(files, file)
	if err != nil {
		return nil, err
	}
	for _, want := range e.entries {
		if err := want.check(prog); err != nil {
			return nil, CompileError{files.Position(file.Package), err.Error()}
		}
	}
	return prog, nil
}

// compile also returns the numbers of all functions that are not methods.
func (e *Env) compile(files *token.FileSet, file *ast.File) (prog *Program, ids map[string]int, err error) {
	defer func() {
		switch r := recover().(type) {
		case nil:
		case failure:
			prog, err = nil, CompileError{files.Position(r.pos), r.message}
		default:
			prog, err = nil, fmt.Errorf("%w while compiling: %v", ErrInternal, r)
		}
	}()
	if pos, message := e.checkSize(file); message != "" {
		return nil, nil, CompileError{files.Position(pos), message}
	}
	if pos, message := check(file); message != "" {
		return nil, nil, CompileError{files.Position(pos), message}
	}
	if pos, message := checkTypes(file); message != "" {
		return nil, nil, CompileError{files.Position(pos), message}
	}
	info := newInfo()
	conf := types.Config{Importer: e, Sizes: sizes, GoVersion: goVersion}
	pkg, err := conf.Check(file.Name.Name, files, []*ast.File{file}, info)
	if err != nil {
		return nil, nil, err
	}

	if pos, message := checkUses(file, info); message != "" {
		return nil, nil, CompileError{files.Position(pos), message}
	}

	c := &compiler{env: e, files: files, layouts: layouts{}, ids: map[*ssa.Function]int{}, wrappers: map[int]int{},
		globals: map[*ssa.Global]layout{}, mapTypes: map[types.Type]int32{}, inits: map[*types.Package]bool{},
		prog: &Program{hosts: e.funcs, host: e.host, entries: map[string]entry{}}}
	tables := c.constTables(info)

	build := ssa.NewProgram(files, ssa.InstantiateGenerics)
	imported := map[*types.Package]bool{}
	var libs []*ssa.Package
	var add func(p *types.Package)
	add = func(p *types.Package) {
		for _, i := range p.Imports() {
			if imported[i] {
				continue
			}
			imported[i] = true
			add(i)
			if l := e.libs[i.Path()]; l != nil {
				info := *l.info // constTables changes the order, and others use it too
				tables = append(tables, c.constTables(&info)...)
				c.inits[i] = len(info.InitOrder) > 0
				p := build.CreatePackage(i, []*ast.File{l.file}, &info, true)
				p.Build()
				libs = append(libs, p)
			} else {
				build.CreatePackage(i, nil, nil, true)
			}
		}
	}
	add(pkg)
	main := build.CreatePackage(pkg, []*ast.File{file}, info, false)
	main.Build()
	c.main = main
	isTable := map[types.Object]bool{}
	for _, t := range tables {
		isTable[t.variable] = true
	}
	for _, p := range append(libs, main) {
		for _, name := range p.Pkg.Scope().Names() {
			if g, ok := p.Members[name].(*ssa.Global); ok && !isTable[g.Object()] {
				c.global(g)
			}
		}
		if p == main || c.inits[p.Pkg] {
			c.global(p.Var("init$guard"))
		}
	}
	c.prog.variables = c.prog.globals
	c.placeTables(build, tables)
	c.prog.init = c.function(main.Func("init"))
	ids = map[string]int{}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			if obj, ok := info.Defs[fn.Name].(*types.Func); ok && fn.Name.Name != "_" && fn.Name.Name != "init" {
				id := c.function(build.FuncValue(obj))
				if fn.Recv == nil {
					ids[fn.Name.Name] = id
				}
				if fn.Recv == nil && fn.Name.IsExported() {
					if params, results, ok := kinds(obj.Type().(*types.Signature)); ok {
						c.prog.entries[fn.Name.Name] = entry{id, params, results}
					}
				}
			}
		}
	}
	for i := 0; i < len(c.todo); i++ { // compiling finds more functions
		if c.todo[i] != nil {
			*c.prog.funcs[i] = *c.compile(c.todo[i])
		}
	}
	return c.prog, ids, nil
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
	case types.String, types.UntypedString:
		return kString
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
	// wrappers are the functions that stand for host functions used as values.
	wrappers map[int]int
	mapTypes map[types.Type]int32
	inits    map[*types.Package]bool // imported packages with variables to set up
	// tableSlots is the size of all constant tables so far.
	tableSlots int
	liveness   int
	codeSize   int
	current    token.Pos // the function being compiled
}

func (c *compiler) fail(pos token.Pos, message string) { panic(failure{pos, message}) }

// grow counts what the compiled program takes.
func (c *compiler) grow(n int) {
	if c.codeSize += n; c.codeSize > maxCode {
		c.fail(c.current, "script compiles to too much code")
	}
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
	consts map[string]int // runs of numbers, by content
	texts  map[string]int
	// strings and nils are the final counts, known after the first pass.
	strings int
	// The frame holds, in this order, the slots given out by the placer,
	// constants, scratch slots, and the arguments of calls. The sizes
	// of the last three are only known after a first pass over the function.
	scratch, maxScratch, maxArgs layout
	scratchAt, argsAt            layout
	starts                       []int // of blocks
	loops                        map[any]token.Pos
	fixups                       []fixup
	stubs                        []stub
}

// A fixup or a stub is a jump to a block whose position is not known yet. set
// is for the entries of a switch.
type fixup struct {
	at, block int
	set       func(pc int)
}

type stub struct {
	jump     int
	from, to *ssa.BasicBlock
	set      func(pc int)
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
				if m, ok := in.(*ssa.MakeInterface); ok {
					for _, r := range users(m.Referrers()) {
						if _, ok := r.(*ssa.Panic); !ok {
							panic(failure{pos, missing("interfaces")})
						}
					}
					if b, ok := m.X.Type().Underlying().(*types.Basic); !ok || b.Info()&types.IsString == 0 {
						panic(failure{pos, "panic takes a string in scripts"})
					}
					continue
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
				case *ssa.Builtin, *ssa.MakeInterface:
				default:
					c.layout((*o).Type(), pos)
				}
			}
		}
	}
	c.checkLiveness(fn)
	c.current = fn.Pos()
	e := &emitter{compiler: c, placer: place(fn, c.layouts), src: fn, consts: map[string]int{}, texts: map[string]int{}}
	e.out = &function{name: fn.Name()}
	if !c.isLibrary(fn) {
		e.loops = rangeLoops(fn)
	}
	e.pass()
	n, p, t := len(e.out.consts), e.out.nils, len(e.out.strs)
	kept := e.out.kept
	e.strings = kept.p
	e.out = &function{name: fn.Name(), consts: e.out.consts, kept: kept, nils: p, strs: e.out.strs, closureAt: e.closureAt, library: c.isLibrary(fn)}
	e.scratchAt = e.size.plus(kept).plus(layout{0, p})
	e.argsAt = e.scratchAt.plus(e.maxScratch)
	e.out.constAt, e.out.strAt, e.out.nilAt = e.size.n, e.size.p, e.size.p+kept.p
	e.out.frame = e.argsAt.plus(e.maxArgs)
	if e.out.frame.n >= window || e.out.frame.p >= window {
		panic(failure{fn.Pos(), "function is too large"})
	}
	e.pass()
	if len(e.out.consts) != n || e.out.nils != p || e.out.kept != kept || len(e.out.strs) != t {
		panic("gasvm: passes differ")
	}
	return e.out
}

func (e *emitter) failf(format string, args ...any) {
	pos := e.pos
	if !pos.IsValid() {
		pos = e.src.Pos()
	}
	panic(failure{pos, fmt.Sprintf(format, args...)})
}

func (e *emitter) emit(i instr) int {
	e.grow(1)
	e.out.code = append(e.out.code, i)
	line := 0
	if !e.out.library {
		line = e.files.Position(e.pos).Line
	}
	e.out.lines = append(e.out.lines, int32(line))
	return len(e.out.code) - 1
}

func (e *emitter) aux(a aux) int32 {
	e.grow(8)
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

func (e *emitter) constant(v uint64) int { return e.run(v) }

// A new frame gets the first constants of its function, up to maxKept. That is
// fast for normal functions. The others are loaded where they are used, so that
// calling a function with thousands of constants costs no more than another.
var maxKept = layout{64, 16}

// run returns slots that hold the given numbers in a row.
func (e *emitter) run(values ...uint64) int {
	key := fmt.Sprint(values)
	i, ok := e.consts[key]
	if !ok {
		i = len(e.out.consts)
		e.consts[key] = i
		e.out.consts = append(e.out.consts, values...)
	}
	if i+len(values) > maxKept.n {
		at := e.temp(layout{len(values), 0}).n
		e.emit(instr{op: opConst, d: s(at), a: s(len(values)), imm: int32(i)})
		return at
	}
	e.out.kept.n = max(e.out.kept.n, i+len(values))
	return e.size.n + i
}

// nil returns reference slots that hold n nils.
func (e *emitter) nil(n int) int {
	e.out.nils = max(e.out.nils, n)
	return e.size.p + e.strings
}

func (e *emitter) text(v string) layout {
	if v == "" {
		return layout{e.run(0, 0), e.nil(1)}
	}
	i, ok := e.texts[v]
	if !ok {
		i = len(e.out.strs)
		e.texts[v] = i
		e.out.strs = append(e.out.strs, &object{s: v, fixed: true})
	}
	n := e.run(0, uint64(len(v)))
	if i >= maxKept.p {
		at := e.temp(layout{0, 1}).p
		e.emit(instr{op: opText, d: s(at), imm: int32(i)})
		return layout{n, at}
	}
	e.out.kept.p = max(e.out.kept.p, i+1)
	return layout{n, e.size.p + i}
}

// s narrows a slot. The first pass may produce numbers that do not fit. The
// check of the frame size makes the second one safe.
func s(n int) uint16 { return uint16(n) }

func (e *emitter) val(v ssa.Value) layout {
	switch v := v.(type) {
	case *ssa.Const:
		return e.constValue(v)
	case *ssa.Function:
		return layout{e.constant(uint64(e.callee(v) + 1)), e.nil(1)}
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

// maxZeros is the longest row of zeros that is kept with the constants.
const maxZeros = 16

func (e *emitter) constValue(c *ssa.Const) layout {
	if c.Value == nil {
		// The zero value of any type.
		l := e.layouts.of(c.Type())
		if l.n > maxZeros || l.p > maxZeros {
			at := e.temp(l)
			e.emit(instr{op: opZero, d: s(at.n), a: s(l.n), e: s(at.p), b: s(l.p)})
			return at
		}
		at := layout{0, e.nil(l.p)}
		if l.n > 0 {
			at.n = e.run(make([]uint64, l.n)...)
		}
		return at
	}
	b := c.Type().Underlying().(*types.Basic)
	if kindOf(b) == kString {
		return e.text(constant.StringVal(c.Value))
	}
	return layout{e.constant(constBits(c.Value, b)), 0}
}

// constBits is the slot of a constant number or bool.
func constBits(v constant.Value, b *types.Basic) uint64 {
	switch kind := kindOf(b); kind {
	case kBool:
		return b2u(constant.BoolVal(v))
	case kFloat32:
		f, _ := constant.Float32Val(v)
		return uf32(f)
	case kFloat64:
		f, _ := constant.Float64Val(v)
		return uf64(f)
	case kUint8, kUint16, kUint32, kUint64:
		u, _ := constant.Uint64Val(constant.ToInt(v))
		return u
	default:
		i, _ := constant.Int64Val(constant.ToInt(v))
		return uint64(i)
	}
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
			e.failf("index %d is out of range", i)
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
	one := cnt == layout{1, 0}
	small := one && a.scaled < 0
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
		if one {
			i.op, i.c, i.imm = pick(opLdFd), s(a.scaled), int32(a.at.n+a.off.n)
			break
		}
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
		if one {
			i.op, i.c, i.imm = pick(opLdGd), s(e.scaledOrZero(a)), int32(a.off.n)
			break
		}
		i.op, i.c, i.imm = pick(opLdGN), s(e.scaledOrZero(a)), e.aux(aux{cnt: cnt, off: a.off.packed()})
	case basePointer:
		if small && a.index == nil {
			i.op, i.imm = pick(opLdP), int32(a.off.n)
			break
		}
		a = e.scale(a)
		if one {
			i.op, i.c, i.imm = pick(opLdPd), s(e.scaledOrZero(a)), int32(a.off.n)
			break
		}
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
		if in.Op == token.ADD && isText(in.Type()) {
			return gasAlloc
		}
		return 1 + gasSlots(e.layouts.of(in.X.Type()).slots())
	case *ssa.Convert:
		if _, ok := conversion(in); ok {
			return gasAlloc
		}
		return 1
	case *ssa.MakeInterface:
		return 0
	case *ssa.MakeClosure:
		n := 0
		for _, b := range in.Bindings {
			n += e.layouts.of(b.Type()).slots()
		}
		return gasAlloc + gasSlots(n)
	case *ssa.MakeMap:
		return gasAlloc
	case *ssa.Lookup:
		return gasMap + gasSlots(e.layouts.of(in.Index.Type()).slots()+e.layouts.of(in.Type()).slots())
	case *ssa.MapUpdate:
		return gasMap + gasSlots(e.layouts.of(in.Key.Type()).slots()+e.layouts.of(in.Value.Type()).slots())
	case *ssa.Next:
		return 1 + gasSlots(e.layouts.of(in.Type()).slots())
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
			case "delete":
				return gasMap + gasSlots(n)
			}
			return 1
		case *ssa.Function:
			if e.isInit(f) {
				return 0
			}
			if id, ok := e.env.hosts[f.Object()]; ok {
				if h := e.env.funcs[id]; h.op != opInvalid {
					return h.gas
				}
				// The host's price comes on top.
				return gasSlots(n) + gasSlots(e.layouts.of(in.Type()).slots())
			}
		}
		return gasCall + gasSlots(n)
	}
	return 1
}

// isInit recognises the calls that set up imported packages without anything to
// set up.
func (e *emitter) isInit(f *ssa.Function) bool {
	return f.Pkg != e.main && f.Pkg != nil && f.Name() == "init" && f.Object() == nil && !e.inits[f.Pkg.Pkg]
}

// isLibrary reports whether a function belongs to one of our packages.
func (c *compiler) isLibrary(f *ssa.Function) bool {
	for f.Parent() != nil {
		f = f.Parent()
	}
	if o := f.Origin(); o != nil {
		f = o
	}
	return f.Pkg != nil && f.Pkg != c.main
}

// observes reports whether gas must be exact after an instruction. All gas up
// to and including it is charged before, and the rest after.
func (e *emitter) observes(in ssa.Instruction) bool {
	call, ok := in.(*ssa.Call)
	if !ok {
		return false
	}
	switch f := call.Call.Value.(type) {
	case *ssa.Builtin:
		return false
	case *ssa.Function:
		return !e.isInit(f)
	}
	return true
}

func (e *emitter) charge(instrs []ssa.Instruction) {
	var gas int64
	var lines []lineGas
	pos := e.pos
	for _, in := range instrs {
		part := e.gas(in)
		gas += part
		e.setPos(&pos, in)
		if part > 0 && !e.out.library {
			line := int32(e.files.Position(pos).Line)
			if n := len(lines); n > 0 && lines[n-1].line == line {
				lines[n-1].gas += part
			} else {
				lines = append(lines, lineGas{line, part})
			}
		}
		if e.observes(in) {
			break
		}
	}
	if len(lines) > 0 && gas <= math.MaxInt32 {
		if e.out.stretches == nil {
			e.out.stretches = map[int32][]lineGas{}
		}
		e.out.stretches[int32(len(e.out.code))] = lines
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
	e.scratch = layout{}
	// The captured variables follow each other in the closure's object.
	var off layout
	for _, v := range e.src.FreeVars {
		l := e.layouts.of(v.Type())
		e.transfer(address{base: basePointer, at: layout{e.constant(0), e.closureAt}, off: off, scaled: -1}, e.at[v], l, false)
		off = off.plus(l)
	}
	for i, b := range e.src.Blocks {
		e.starts[i] = len(e.out.code)
		if e.inChain[b] {
			continue
		}
		var next *ssa.BasicBlock
		if i+1 < len(e.src.Blocks) {
			next = e.src.Blocks[i+1]
		}
		e.block(b, next)
	}
	for i := 0; i < len(e.stubs); i++ {
		st := e.stubs[i]
		if st.set != nil {
			st.set(len(e.out.code))
		} else {
			e.out.code[st.jump].imm = int32(len(e.out.code))
		}
		e.scratch = layout{}
		e.edge(st.from, st.to)
		e.jump(instr{op: opJmp}, st.to)
	}
	for _, f := range e.fixups {
		if f.set != nil {
			f.set(e.starts[f.block])
			continue
		}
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
	e.fixups = append(e.fixups, fixup{at: e.emit(i), block: to.Index})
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

// rangeLoops finds the lines of range loops, because go/ssa gives no positions
// to the instructions that count. The result has the blocks that start on such a
// line, and instructions in the middle of other blocks.
func rangeLoops(fn *ssa.Function) map[any]token.Pos {
	if fn.Syntax() == nil {
		return nil
	}
	var loops []token.Pos
	ast.Inspect(fn.Syntax(), func(n ast.Node) bool {
		if r, ok := n.(*ast.RangeStmt); ok {
			loops = append(loops, r.Pos())
		}
		_, isFunc := n.(*ast.FuncLit)
		return !isFunc || n == fn.Syntax()
	})
	var bodies []*ssa.BasicBlock // in the order of the loops
	for _, b := range fn.Blocks {
		if strings.HasPrefix(b.Comment, "range") && strings.HasSuffix(b.Comment, ".body") {
			bodies = append(bodies, b)
		}
	}
	if len(bodies) != len(loops) {
		return nil // go/ssa has removed a loop that is never reached
	}
	found := map[any]token.Pos{}
	for i, b := range bodies {
		found[b] = loops[i]
		if p := b.Preds[0]; strings.HasSuffix(p.Comment, ".loop") {
			found[p] = loops[i]
		}
		for _, in := range b.Instrs {
			phi, ok := in.(*ssa.Phi)
			if !ok {
				break
			}
			for _, v := range phi.Edges { // the counter of a loop over an integer
				if add, ok := v.(*ssa.BinOp); ok && phi.Comment == "rangeint.iter" {
					found[add] = loops[i]
				}
			}
		}
	}
	return found
}

// setPos moves on to the position of an instruction. Those without one belong
// to the instruction before them.
func (e *emitter) setPos(pos *token.Pos, in ssa.Instruction) {
	if at, ok := e.loops[in]; ok {
		*pos = at
	} else if _, isPhi := in.(*ssa.Phi); in.Pos().IsValid() && !isPhi {
		*pos = in.Pos()
	}
}

func (e *emitter) block(b, next *ssa.BasicBlock) {
	if pos, ok := e.loops[b]; ok {
		e.pos = pos
	}
	e.charge(b.Instrs)
	for i, in := range b.Instrs {
		e.scratch = layout{}
		e.setPos(&e.pos, in)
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
			if c := e.chains[b]; c != nil {
				e.choose(c)
			} else {
				e.branch(in, b, next)
			}
			return
		case *ssa.Panic:
			at := e.val(in.X)
			e.emit(instr{op: opPanic, a: s(at.n), b: s(at.p)})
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

// choose emits a switch instruction for a chain.
func (e *emitter) choose(c *chain) {
	e.out.switches = append(e.out.switches, switchTable{})
	id := len(e.out.switches) - 1
	out := e.out
	target := func(from, to *ssa.BasicBlock, set func(pc int)) {
		if hasPhis(to) {
			e.stubs = append(e.stubs, stub{from: from, to: to, set: set})
		} else {
			e.fixups = append(e.fixups, fixup{block: to.Index, set: set})
		}
	}
	last := c.from[len(c.from)-1]
	at := e.val(c.value)
	if isText(c.value.Type()) {
		texts := map[string]int32{}
		out.switches[id].texts = texts
		for i, k := range c.cases {
			v := constant.StringVal(k.Value)
			if _, seen := texts[v]; !seen {
				texts[v] = 0
				target(c.from[i], c.from[i].Succs[0], func(pc int) { texts[v] = int32(pc) })
			}
		}
		target(last, last.Succs[1], func(pc int) { out.switches[id].other = int32(pc) })
		e.emit(instr{op: opSwitchStr, a: s(at.n), b: s(at.p), imm: int32(id)})
		return
	}
	b := c.value.Type().Underlying().(*types.Basic)
	values := make([]uint64, len(c.cases))
	for i, k := range c.cases {
		values[i] = constBits(k.Value, b)
	}
	// Flipping the sign bit gives signed numbers the order of unsigned ones.
	const flip = 1 << 63
	low, high := values[0]^flip, values[0]^flip
	for _, v := range values {
		low, high = min(low, v^flip), max(high, v^flip)
	}
	t := &out.switches[id]
	sparse := map[uint64]int32{}
	var dense []int32
	if high-low < uint64(16+4*len(values)) {
		dense = make([]int32, high-low+1)
		t.low, t.dense = low^flip, dense
	} else {
		t.sparse = sparse
	}
	seen := map[uint64]bool{}
	for i, v := range values {
		if !seen[v] {
			seen[v] = true
			target(c.from[i], c.from[i].Succs[0], func(pc int) {
				if dense != nil {
					dense[v^flip-low] = int32(pc)
				} else {
					sparse[v] = int32(pc)
				}
			})
		}
	}
	target(last, last.Succs[1], func(pc int) {
		out.switches[id].other = int32(pc)
		for i := range dense {
			if !seen[(low+uint64(i))^flip] {
				dense[i] = int32(pc)
			}
		}
	})
	e.emit(instr{op: opSwitch, a: s(at.n), imm: int32(id)})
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
		e.stubs = append(e.stubs, stub{jump: e.emit(i), from: b, to: yes})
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
	case *ssa.MakeClosure:
		var l layout
		for _, b := range in.Bindings {
			l = l.plus(e.layouts.of(b.Type()))
		}
		at := e.temp(layout{1, 1})
		e.emit(instr{op: opNew, d: s(at.n), e: s(at.p), imm: e.aux(aux{cnt: l})})
		var off layout
		for _, b := range in.Bindings {
			l := e.layouts.of(b.Type())
			e.transfer(address{base: basePointer, at: at, off: off, scaled: -1}, e.val(b), l, true)
			off = off.plus(l)
		}
		e.move(to, layout{e.constant(uint64(e.function(in.Fn.(*ssa.Function)) + 1)), at.p}, layout{1, 1})
	case *ssa.MakeMap:
		e.emit(instr{op: opMapMake, e: s(to.p), imm: e.mapType(in.Type())})
	case *ssa.Lookup:
		m, k := e.val(in.X), e.val(in.Index)
		x := aux{cnt: e.layouts.of(in.X.Type().Underlying().(*types.Map).Elem())}
		x.has[0] = in.CommaOk
		e.emit(instr{op: opMapGet, a: s(k.n), b: s(k.p), c: s(m.p), d: s(to.n), e: s(to.p), imm: e.aux(x)})
	case *ssa.MapUpdate:
		m, k, v := e.val(in.Map), e.val(in.Key), e.val(in.Value)
		e.emit(instr{op: opMapSet, a: s(k.n), b: s(k.p), c: s(m.p), d: s(v.n), e: s(v.p)})
	case *ssa.Range:
		x := e.val(in.X)
		if isText(in.X.Type()) {
			e.move(to, x, layout{2, 1})
			e.emit(instr{op: opMov, a: s(e.constant(0)), d: s(to.n + 2)})
		} else {
			e.emit(instr{op: opMapIter, c: s(x.p), d: s(to.n), e: s(to.p)})
		}
	case *ssa.Next:
		e.next(in, to)
	case *ssa.SliceToArrayPointer:
		x := e.val(in.X)
		e.emit(instr{op: opArrayPtr, a: s(x.n), b: s(x.p), d: s(to.n), e: s(to.p), imm: int32(deref(in.Type()).Underlying().(*types.Array).Len())})
	case *ssa.Index:
		if isText(in.X.Type()) {
			x := e.val(in.X)
			e.emit(instr{op: opStrIdx, a: s(x.n), b: s(x.p), c: s(e.val(in.Index).n), d: s(to.n)})
			return
		}
		array, ok := in.X.Type().Underlying().(*types.Array)
		if !ok {
			e.failf("cannot index this type yet")
		}
		elem := e.layouts.of(in.Type())
		e.transfer(address{base: baseFrame, at: e.val(in.X), scaled: -1, index: in.Index, n: array.Len(), stride: elem}, to, elem, false)
	case *ssa.MakeSlice:
		elem := e.layouts.of(in.Type().Underlying().(*types.Slice).Elem())
		e.emit(instr{op: opMake, a: s(e.val(in.Len).n), b: s(e.val(in.Cap).n), d: s(to.n), e: s(to.p), imm: e.aux(aux{cnt: elem})})
	case *ssa.Slice:
		x := aux{n: -1}
		o := opSlice
		switch t := in.X.Type().Underlying().(type) {
		case *types.Slice:
			x.stride = e.layouts.of(t.Elem()).packed()
		case *types.Pointer:
			array := t.Elem().Underlying().(*types.Array)
			x.n, x.stride = array.Len(), e.layouts.of(array.Elem()).packed()
		default:
			o = opStrSub
		}
		x.args[0] = e.val(in.X)
		for i, bound := range []ssa.Value{in.Low, in.High, in.Max} {
			if bound != nil {
				x.has[i], x.args[i+1] = true, e.val(bound)
			}
		}
		e.emit(instr{op: o, d: s(to.n), e: s(to.p), imm: e.aux(x)})
	case *ssa.Call:
		e.call(in, to)
	default:
		e.failf("%T is not supported yet", in)
	}
}

func (e *emitter) next(in *ssa.Next, to layout) {
	it := e.val(in.Iter)
	l := e.layouts.of(in.Type())
	t := in.Type().(*types.Tuple)
	i := instr{op: opMapNext, a: s(it.n), b: s(it.p), d: s(to.n), e: s(to.p)}
	if !in.IsString {
		x := aux{cnt: l}
		x.has[0] = t.At(1).Type() != types.Typ[types.Invalid]
		x.has[1] = t.At(2).Type() != types.Typ[types.Invalid]
		i.imm = e.aux(x)
		e.emit(i)
		return
	}
	i.op = opStrNext
	if l.n == 3 {
		e.emit(i)
		return
	}
	at := e.temp(layout{3, 0}).n
	i.d = s(at)
	e.emit(i)
	for j := range t.Len() {
		if e.layouts.of(t.At(j).Type()).n > 0 {
			e.emit(instr{op: opMov, a: s(at + j), d: s(to.n)})
			to.n++
		}
	}
}

// mapType returns the number of the description of a map type.
func (c *compiler) mapType(t types.Type) int32 {
	id, ok := c.mapTypes[t]
	if !ok {
		m := t.Underlying().(*types.Map)
		d := &mapType{key: c.layouts.of(m.Key()), value: c.layouts.of(m.Elem())}
		var at layout
		var add func(t types.Type)
		add = func(t types.Type) {
			switch u := t.Underlying().(type) {
			case *types.Struct:
				for i := range u.NumFields() {
					add(u.Field(i).Type())
				}
				return
			case *types.Array:
				if c.layouts.of(t).slots() > 0 {
					for range u.Len() {
						add(u.Elem())
					}
				}
				return
			}
			kind := leafInt
			switch {
			case isText(t):
				kind = leafString
			case isFloat(t) == 32:
				kind = leafF32
			case isFloat(t) == 64:
				kind = leafF64
			}
			if _, ok := t.Underlying().(*types.Pointer); ok {
				kind = leafPointer
			}
			d.leaves = append(d.leaves, leaf{kind, at})
			at = at.plus(c.layouts.of(t))
		}
		if d.key.slots() > 1000 {
			panic(failure{c.current, fmt.Sprintf("keys of type %s are too large", m.Key())})
		}
		c.grow(d.key.slots())
		add(m.Key())
		id = int32(len(c.prog.maps))
		c.mapTypes[t] = id
		c.prog.maps = append(c.prog.maps, d)
	}
	return id
}

func isText(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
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
		e.failf("operator %s is not available in scripts", in.Op)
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
	if isText(in.X.Type()) {
		x, y := e.val(in.X), e.val(in.Y)
		if in.Op == token.GTR || in.Op == token.GEQ {
			x, y = y, x
		}
		i := instr{op: opStrLt, a: s(x.n), b: s(y.n), c: s(x.p), e: s(y.p), d: s(to.n), imm: int32(to.p)}
		switch in.Op {
		case token.ADD:
			i.op = opStrCat
		case token.LEQ, token.GEQ:
			i.op = opStrLe
		}
		e.emit(i)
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
		e.failf("operator %s is not available in scripts", in.Op)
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
	v := in.X
	if isNil(v) {
		v = in.Y
	}
	switch in.X.Type().Underlying().(type) {
	case *types.Slice, *types.Map:
		e.emit(instr{op: opIsNil, a: s(e.val(v).p), d: s(to.n)})
	case *types.Signature:
		e.emit(instr{op: opEq, a: s(e.val(v).n), b: s(e.constant(0)), d: s(to.n)})
	default:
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
		e.failf("values of this type are too large to compare")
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
	} else if isText(t) {
		i.op, i.c, i.e = opStrEq, s(x.p), s(y.p)
	} else if bits := isFloat(t); bits == 32 {
		i.op = opEqF32
	} else if bits == 64 {
		i.op = opEqF64
	}
	e.emit(i)
}

// conversion recognises conversions from and to strings.
func conversion(in *ssa.Convert) (kind int32, ok bool) {
	from, to := in.X.Type().Underlying(), in.Type().Underlying()
	runes := func(t types.Type) bool {
		return kindOf(t.(*types.Slice).Elem().Underlying().(*types.Basic)) == kInt32
	}
	switch {
	case isText(to) && isText(from):
		return 0, false
	case isText(to):
		if _, ok := from.(*types.Slice); !ok {
			return convRune, true
		}
		if runes(from) {
			return convFromRunes, true
		}
		return convFromBytes, true
	case isText(from):
		if runes(to) {
			return convToRunes, true
		}
		return convToBytes, true
	}
	return 0, false
}

func (e *emitter) convert(in *ssa.Convert, to layout) {
	if kind, ok := conversion(in); ok {
		x := e.val(in.X)
		e.emit(instr{op: opStrConv, a: s(x.n), b: s(x.p), d: s(to.n), e: s(to.p), imm: kind})
		return
	}
	if isText(in.Type()) {
		e.move(to, e.val(in.X), layout{2, 1})
		return
	}
	from, ok1 := in.X.Type().Underlying().(*types.Basic)
	target, ok2 := in.Type().Underlying().(*types.Basic)
	if !ok1 || !ok2 {
		e.failf("scripts cannot convert from %s to %s", in.X.Type(), in.Type())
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
	if f, ok := in.Call.Value.(*ssa.Builtin); ok {
		e.builtin(in, f.Name(), to)
		return
	}
	f, isStatic := in.Call.Value.(*ssa.Function)
	if isStatic && e.isInit(f) {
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
	at := e.args(layout{max(size.n, results.n, 2), max(size.p, results.p, 1)})
	for i := range dst {
		e.move(at.plus(dst[i]), src[i], cnt[i])
	}
	i := instr{a: s(at.n), b: s(at.p)}
	if !isStatic {
		v := e.val(in.Call.Value)
		i.op, i.c, i.e = opCallV, s(v.n), s(v.p)
	} else if id, ok := e.env.hosts[f.Object()]; ok {
		i.op, i.imm = e.env.funcs[id].call(id)
		if i.op == opHost && e.src == e.main.Func("init") {
			e.failf("%s: %v", e.env.funcs[id].name, errSetup)
		}
	} else {
		i.op, i.imm = opCall, int32(e.callee(f))
	}
	e.emit(i)
	if len(users(in.Referrers())) > 0 {
		e.move(to, at, results)
	}
}

// call returns the instruction that runs a host function.
func (h hostEntry) call(id int) (op, int32) {
	if h.op != opInvalid {
		return h.op, h.arg
	}
	return opHost, int32(id)
}

// callee returns the number of the function to call for f. If it is a host
// function that is used as a value, that is a function that calls it.
func (e *emitter) callee(f *ssa.Function) int {
	host, ok := e.env.hosts[f.Object()]
	if !ok {
		if len(f.Blocks) == 0 {
			e.failf("cannot call %s", f.Name())
		}
		return e.function(f)
	}
	id, ok := e.wrappers[host]
	if !ok {
		id = len(e.todo)
		e.wrappers[host] = id
		h := e.env.funcs[host]
		o, arg := h.call(host)
		code := []instr{{op: o, imm: arg}, {op: opRet}}
		params, results := e.layouts.of(f.Signature.Params()), e.layouts.of(f.Signature.Results())
		gas := gasSlots(results.slots())
		if o != opHost {
			gas = h.gas
		}
		if gas > 0 {
			code = append([]instr{{op: opGas, imm: int32(gas)}}, code...)
		}
		e.todo = append(e.todo, nil)
		e.prog.funcs = append(e.prog.funcs, &function{name: h.name, code: code, lines: make([]int32, len(code)), closureAt: -1,
			frame: layout{max(params.n, results.n, 2), max(params.p, results.p, 1)}, library: true})
	}
	return id
}

func (e *emitter) builtin(in *ssa.Call, name string, to layout) {
	args := in.Call.Args
	switch name {
	case "len":
		if _, ok := args[0].Type().Underlying().(*types.Map); !ok {
			e.failf("cannot take the length of %s", args[0].Type())
		}
		e.emit(instr{op: opMapLen, c: s(e.val(args[0]).p), d: s(to.n)})
	case "delete":
		m, k := e.val(args[0]), e.val(args[1])
		e.emit(instr{op: opMapDel, a: s(k.n), b: s(k.p), c: s(m.p)})
	case "clear":
		x := e.val(args[0])
		if t, ok := args[0].Type().Underlying().(*types.Slice); ok {
			e.emit(instr{op: opClear, a: s(x.n), b: s(x.p), imm: e.aux(aux{cnt: e.layouts.of(t.Elem())})})
		} else {
			e.emit(instr{op: opMapClear, c: s(x.p)})
		}
	case "min", "max":
		if isText(in.Type()) {
			o := opStrMin
			if name == "max" {
				o = opStrMax
			}
			at := e.temp(layout{2, 1})
			e.move(at, e.val(args[0]), layout{2, 1})
			for _, a := range args[1:] {
				x := e.val(a)
				e.emit(instr{op: o, a: s(at.n), c: s(at.p), b: s(x.n), e: s(x.p), d: s(at.n), imm: int32(at.p)})
			}
			e.move(to, at, layout{2, 1})
			return
		}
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
			x.args[1] = e.bytes(args[1])
		}
		i.imm = e.aux(x)
		e.emit(i)
	case "copy":
		x := aux{cnt: e.layouts.of(args[0].Type().Underlying().(*types.Slice).Elem())}
		x.args[0], x.args[1] = e.val(args[0]), e.bytes(args[1])
		d := to.n
		if len(users(in.Referrers())) == 0 {
			d = e.temp(layout{1, 0}).n
		}
		e.emit(instr{op: opCopy, d: s(d), imm: e.aux(x)})
	default:
		e.failf("scripts do not support %s", name)
	}
}

// bytes returns a slice, also for the string that append and copy accept.
func (e *emitter) bytes(v ssa.Value) layout {
	x := e.val(v)
	if !isText(v.Type()) {
		return x
	}
	at := e.temp(layout{3, 1})
	e.emit(instr{op: opStrConv, a: s(x.n), b: s(x.p), d: s(at.n), e: s(at.p), imm: convToBytes})
	return at
}
