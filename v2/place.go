package gasvm

import (
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// This file decides where each SSA value of a function lives. Most values get
// slots of their own. The exceptions save instructions:
//
//   - A variable whose address does not leave the function lives in the frame.
//   - An address that is only loaded from or stored to is never computed. Its
//     parts become operands of the load or store.
//   - A part of a struct or tuple is the matching slots of the whole. So are
//     the length and capacity of a slice.
//   - A load from the frame is the variable itself, if nothing changes the
//     variable before the last use.
//   - A comparison right before its branch is part of the branch.
//   - The values that meet in a phi share slots if they are never needed at the
//     same time, so loops need no moves.

type mode uint8

const (
	inSlots   mode = iota
	inFrame        // an Alloc whose variable is in the frame
	isPart         // slots of another value
	isAddress      // an address that is part of its loads and stores
	inBranch       // a comparison that is part of a branch
)

// maxFrameVar is the largest variable that lives in the frame.
const maxFrameVar = 256

type part struct {
	of  ssa.Value
	off layout
}

type placer struct {
	fn    *ssa.Function
	lay   layouts
	mode  map[ssa.Value]mode
	parts map[ssa.Value]part
	// variadic holds the hidden arrays of append(s, x, y), which stay in the
	// frame although append takes a slice of them.
	variadic map[ssa.Value]*ssa.Alloc
	at       map[ssa.Value]layout // slots of values and of frame variables
	index    map[ssa.Instruction]int
	size     layout
	// closureAt is the reference slot where a closure finds its variables.
	closureAt int
	chains    map[*ssa.BasicBlock]*chain
	inChain   map[*ssa.BasicBlock]bool // blocks that are part of a chain before them
}

// chain is a row of blocks that compare the same value with constants. It
// becomes one switch instruction.
type chain struct {
	value ssa.Value
	cases []*ssa.Const
	from  []*ssa.BasicBlock // whose first successor is the target
}

// minChain is how many constants make a chain worth it.
const minChain = 3

func place(fn *ssa.Function, l layouts) *placer {
	p := &placer{fn: fn, lay: l, mode: map[ssa.Value]mode{}, parts: map[ssa.Value]part{},
		variadic: map[ssa.Value]*ssa.Alloc{}, at: map[ssa.Value]layout{}, index: map[ssa.Instruction]int{},
		closureAt: -1, chains: map[*ssa.BasicBlock]*chain{}, inChain: map[*ssa.BasicBlock]bool{}}
	for _, b := range fn.Blocks {
		for i, in := range b.Instrs {
			p.index[in] = i
		}
	}
	p.classify()
	p.assign()
	return p
}

func isLoad(in ssa.Instruction) (*ssa.UnOp, bool) {
	u, ok := in.(*ssa.UnOp)
	return u, ok && u.Op == token.MUL
}

// users lists the instructions that use a value, without debug references.
func users(refs *[]ssa.Instruction) []ssa.Instruction {
	if refs == nil {
		return nil
	}
	var out []ssa.Instruction
	for _, r := range *refs {
		if _, ok := r.(*ssa.DebugRef); !ok {
			out = append(out, r)
		}
	}
	return out
}

// frameUses reports whether an address is only used to load and store, also
// through the addresses derived from it.
func (p *placer) frameUses(v ssa.Value) bool {
	for _, r := range users(v.Referrers()) {
		switch r := r.(type) {
		case *ssa.Store:
			if r.Val == v {
				return false
			}
		case *ssa.UnOp:
			if r.Op != token.MUL {
				return false
			}
		case *ssa.FieldAddr:
			if !p.frameUses(r) {
				return false
			}
		case *ssa.IndexAddr:
			if r.X != v || !p.frameUses(r) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func deref(t types.Type) types.Type { return t.Underlying().(*types.Pointer).Elem() }

// variadicArray returns the hidden array behind the last argument of append.
func variadicArray(call *ssa.Call) (*ssa.Slice, *ssa.Alloc) {
	if b, ok := call.Call.Value.(*ssa.Builtin); !ok || b.Name() != "append" || len(call.Call.Args) != 2 {
		return nil, nil
	}
	s, ok := call.Call.Args[1].(*ssa.Slice)
	if !ok || s.Low != nil || s.High != nil || s.Max != nil || len(users(s.Referrers())) != 1 {
		return nil, nil
	}
	a, ok := s.X.(*ssa.Alloc)
	if !ok || a.Comment != "varargs" || a.Block() != call.Block() {
		return nil, nil
	}
	return s, a
}

func (p *placer) markFrame(v ssa.Value) {
	for _, r := range users(v.Referrers()) {
		switch r := r.(type) {
		case *ssa.FieldAddr:
			p.mode[r] = isAddress
			p.markFrame(r)
		case *ssa.IndexAddr:
			p.mode[r] = isAddress
			p.markFrame(r)
		}
	}
}

func (p *placer) classify() {
	for _, b := range p.fn.Blocks {
		for _, in := range b.Instrs {
			if call, ok := in.(*ssa.Call); ok {
				s, a := variadicArray(call)
				if a == nil || p.lay.of(deref(a.Type())).slots() > maxFrameVar {
					continue
				}
				ok := true
				for _, r := range users(a.Referrers()) {
					if ia, isIndex := r.(*ssa.IndexAddr); r != ssa.Instruction(s) && !(isIndex && p.frameUses(ia)) {
						ok = false
					}
				}
				if ok {
					p.variadic[s] = a
					p.mode[a] = inFrame
					p.mode[s] = isAddress
					p.markFrame(a)
				}
			}
		}
	}
	for _, b := range p.fn.Blocks {
		for _, in := range b.Instrs {
			if a, ok := in.(*ssa.Alloc); ok && !a.Heap && p.mode[a] == inSlots &&
				p.lay.of(deref(a.Type())).slots() <= maxFrameVar && p.frameUses(a) {
				p.mode[a] = inFrame
				p.markFrame(a)
			}
		}
	}
	for _, b := range p.fn.Blocks {
		for i, in := range b.Instrs {
			switch in := in.(type) {
			case *ssa.FieldAddr:
				if p.foldable(in) {
					p.mode[in] = isAddress
				}
			case *ssa.IndexAddr:
				if p.foldable(in) {
					p.mode[in] = isAddress
				}
			case *ssa.Field:
				p.mode[in] = isPart
				p.parts[in] = part{in.X, p.lay.field(in.X.Type(), in.Field)}
			case *ssa.Extract:
				p.mode[in] = isPart
				p.parts[in] = part{in.Tuple, p.lay.field(in.Tuple.Type(), in.Index)}
			case *ssa.ChangeType:
				p.mode[in] = isPart
				p.parts[in] = part{in.X, layout{}}
			case *ssa.Call:
				// len and cap are parts of the slice.
				if b, ok := in.Call.Value.(*ssa.Builtin); ok && (b.Name() == "len" || b.Name() == "cap") {
					t := in.Call.Args[0].Type().Underlying()
					_, isSlice := t.(*types.Slice)
					if _, isText := t.(*types.Basic); isSlice || isText {
						off := layout{1, 0}
						if b.Name() == "cap" {
							off.n = 2
						}
						p.mode[in] = isPart
						p.parts[in] = part{in.Call.Args[0], off}
					}
				}
			case *ssa.MakeInterface:
				// Only panic may use these.
				p.mode[in] = isPart
				p.parts[in] = part{in.X, layout{}}
			case *ssa.BinOp:
				if i+1 < len(b.Instrs) && len(users(in.Referrers())) == 1 && branchOp(in) {
					if f, ok := b.Instrs[i+1].(*ssa.If); ok && f.Cond == in {
						p.mode[in] = inBranch
					}
				}
			}
		}
	}
	for _, b := range p.fn.Blocks {
		p.findChain(b)
	}
	// Loads come last, because they need to know where their value is used.
	for _, b := range p.fn.Blocks {
		for _, in := range b.Instrs {
			if u, ok := isLoad(in); ok {
				if a, off, ok := p.frameSlot(u.X); ok && p.unchanged(u, a) {
					p.mode[u] = isPart
					p.parts[u] = part{a, off}
				}
			}
		}
	}
}

// test returns the value and constant that the last two instructions of a block
// compare to choose the next block.
func test(b *ssa.BasicBlock) (ssa.Value, *ssa.Const, *ssa.BinOp) {
	n := len(b.Instrs)
	if n < 2 {
		return nil, nil, nil
	}
	f, ok := b.Instrs[n-1].(*ssa.If)
	if !ok {
		return nil, nil, nil
	}
	cmp, ok := b.Instrs[n-2].(*ssa.BinOp)
	if !ok || f.Cond != cmp || cmp.Op != token.EQL || len(users(cmp.Referrers())) != 1 {
		return nil, nil, nil
	}
	t, ok := cmp.X.Type().Underlying().(*types.Basic)
	if !ok || t.Info()&(types.IsInteger|types.IsString) == 0 {
		return nil, nil, nil
	}
	x, y := cmp.X, cmp.Y
	if _, ok := x.(*ssa.Const); ok {
		x, y = y, x
	}
	c, ok := y.(*ssa.Const)
	if _, both := x.(*ssa.Const); !ok || both {
		return nil, nil, nil
	}
	return x, c, cmp
}

// continues reports whether a block only goes on with a chain for x.
func continues(b *ssa.BasicBlock, x ssa.Value) bool {
	y, _, _ := test(b)
	return y != nil && y == x && len(b.Instrs) == 2 && len(b.Preds) == 1 && b.Preds[0].Succs[1] == b && b.Preds[0].Succs[0] != b
}

func (p *placer) findChain(b *ssa.BasicBlock) {
	x, _, _ := test(b)
	if x == nil {
		return
	}
	if len(b.Preds) == 1 && continues(b, x) {
		if y, _, _ := test(b.Preds[0]); y == x {
			return // the chain starts earlier
		}
	}
	c := &chain{value: x}
	var tests []*ssa.BinOp
	for at := b; len(tests) == 0 || at != b && continues(at, x); at = at.Succs[1] {
		_, k, cmp := test(at)
		c.cases, c.from, tests = append(c.cases, k), append(c.from, at), append(tests, cmp)
	}
	if len(c.cases) < minChain {
		return
	}
	p.chains[b] = c
	for i, cmp := range tests {
		p.mode[cmp] = inBranch
		if i > 0 {
			p.inChain[c.from[i]] = true
		}
	}
}

// branchOp reports whether a comparison has a branch instruction.
func branchOp(b *ssa.BinOp) bool {
	t, ok := b.X.Type().Underlying().(*types.Basic)
	if !ok || t.Info()&(types.IsInteger|types.IsBoolean) == 0 {
		return false
	}
	switch b.Op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return true
	}
	return false
}

// foldable reports whether an address outside the frame needs no slots. An
// index is checked at each use, so it must have few.
func (p *placer) foldable(v ssa.Value) bool {
	if p.mode[v] == isAddress {
		return true
	}
	refs := users(v.Referrers())
	if len(refs) == 0 {
		return false
	}
	ia, isIndex := v.(*ssa.IndexAddr)
	if isIndex && len(refs) > 2 {
		return false
	}
	for _, r := range refs {
		if isIndex && r.Block() != ia.Block() {
			return false
		}
		switch r := r.(type) {
		case *ssa.Store:
			if r.Val == v {
				return false
			}
		case *ssa.UnOp:
			if r.Op != token.MUL {
				return false
			}
		case *ssa.FieldAddr:
			if isIndex && !p.foldable(r) {
				return false
			}
		case *ssa.IndexAddr:
			if r.X != v || isIndex && !p.foldable(r) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// frameSlot finds the variable and fixed offset that an address stands for.
func (p *placer) frameSlot(v ssa.Value) (*ssa.Alloc, layout, bool) {
	switch v := v.(type) {
	case *ssa.Alloc:
		return v, layout{}, p.mode[v] == inFrame
	case *ssa.FieldAddr:
		a, off, ok := p.frameSlot(v.X)
		if !ok {
			return nil, off, false
		}
		return a, off.plus(p.lay.field(deref(v.X.Type()), v.Field)), true
	case *ssa.IndexAddr:
		c, isConst := v.Index.(*ssa.Const)
		if _, isPtr := v.X.Type().Underlying().(*types.Pointer); !isPtr || !isConst {
			return nil, layout{}, false
		}
		a, off, ok := p.frameSlot(v.X)
		if !ok {
			return nil, off, false
		}
		return a, off.plus(p.lay.of(deref(v.Type())).times(int(c.Int64()))), true
	}
	return nil, layout{}, false
}

// root finds the variable that an address points into.
func root(v ssa.Value) ssa.Value {
	for {
		switch x := v.(type) {
		case *ssa.FieldAddr:
			v = x.X
		case *ssa.IndexAddr:
			v = x.X
		default:
			return v
		}
	}
}

// unchanged reports whether variable a keeps its value from load u until the
// last use of what was loaded.
func (p *placer) unchanged(u *ssa.UnOp, a *ssa.Alloc) bool {
	last, ok := p.lastUse(u, u.Block())
	if !ok {
		return false
	}
	for _, in := range u.Block().Instrs[p.index[u]:max(last, p.index[u])] {
		if in == ssa.Instruction(a) {
			return false
		}
		if s, ok := in.(*ssa.Store); ok && root(s.Addr) == ssa.Value(a) {
			return false
		}
	}
	return true
}

// lastUse finds the last instruction of block b that needs v. ok is false if v
// is needed elsewhere.
func (p *placer) lastUse(v ssa.Value, b *ssa.BasicBlock) (last int, ok bool) {
	for _, r := range users(v.Referrers()) {
		if _, isPhi := r.(*ssa.Phi); isPhi || r.Block() != b {
			return 0, false
		}
		at := p.index[r]
		if rv, isValue := r.(ssa.Value); isValue {
			switch p.mode[rv] {
			case isPart, isAddress:
				var ok bool
				if at, ok = p.lastUse(rv, b); !ok {
					return 0, false
				}
			case inBranch:
				at++
			}
		}
		last = max(last, at)
	}
	return last, true
}

// needs calls f with every value whose slots v reads when it is used.
func (p *placer) needs(v ssa.Value, f func(ssa.Value)) {
	switch p.mode[v] {
	case isPart:
		p.needs(p.parts[v].of, f)
		return
	case isAddress:
		switch v := v.(type) {
		case *ssa.FieldAddr:
			p.needs(v.X, f)
		case *ssa.IndexAddr:
			p.needs(v.X, f)
			p.needs(v.Index, f)
		}
		return
	case inBranch:
		b := v.(*ssa.BinOp)
		p.needs(b.X, f)
		p.needs(b.Y, f)
		return
	case inFrame:
		return
	}
	switch v.(type) {
	case *ssa.Const, *ssa.Global, *ssa.Function, *ssa.Builtin:
		return
	}
	f(v)
}

type bitset []uint64

func (s bitset) has(i int) bool { return s[i/64]>>(i%64)&1 != 0 }
func (s bitset) set(i int)      { s[i/64] |= 1 << (i % 64) }
func (s bitset) clear(i int)    { s[i/64] &^= 1 << (i % 64) }

type definition struct {
	v     ssa.Value
	block int
	at    int // index of the instruction, or -1 at the start of the block
}

// assign gives slots to the values that need them.
func (p *placer) assign() {
	var defs []definition
	number := map[ssa.Value]int{}
	define := func(v ssa.Value, block, at int) {
		number[v] = len(defs)
		defs = append(defs, definition{v, block, at})
	}
	for _, v := range p.fn.Params {
		define(v, 0, -1)
	}
	for _, v := range p.fn.FreeVars {
		define(v, 0, -1)
	}
	for _, b := range p.fn.Blocks {
		for i, in := range b.Instrs {
			v, ok := in.(ssa.Value)
			if !ok || p.mode[v] != inSlots || p.lay.of(v.Type()).slots() == 0 {
				continue
			}
			if _, phi := in.(*ssa.Phi); phi {
				i = -1
			}
			define(v, b.Index, i)
		}
	}

	// Which values are needed after each block?
	words := (len(defs) + 63) / 64
	newSet := func() bitset { return make(bitset, words) }
	liveIn, liveOut := make([]bitset, len(p.fn.Blocks)), make([]bitset, len(p.fn.Blocks))
	uses := make([][][]int, len(p.fn.Blocks)) // by block and instruction
	var operands []*ssa.Value
	for _, b := range p.fn.Blocks {
		liveIn[b.Index], liveOut[b.Index] = newSet(), newSet()
		uses[b.Index] = make([][]int, len(b.Instrs))
		for i, in := range b.Instrs {
			switch in.(type) {
			case *ssa.Phi, *ssa.DebugRef:
				continue
			}
			if v, ok := in.(ssa.Value); ok && p.mode[v] != inSlots {
				continue
			}
			operands = in.Operands(operands[:0])
			for _, o := range operands {
				if *o != nil {
					p.needs(*o, func(v ssa.Value) {
						if n, ok := number[v]; ok {
							uses[b.Index][i] = append(uses[b.Index][i], n)
						}
					})
				}
			}
		}
	}
	// What the phis of a block take from each predecessor.
	for _, b := range p.fn.Blocks {
		for _, in := range b.Instrs {
			phi, ok := in.(*ssa.Phi)
			if !ok {
				break
			}
			for i, e := range phi.Edges {
				p.needs(e, func(v ssa.Value) {
					if n, ok := number[v]; ok {
						liveOut[b.Preds[i].Index].set(n)
					}
				})
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for bi := len(p.fn.Blocks) - 1; bi >= 0; bi-- {
			b := p.fn.Blocks[bi]
			out := liveOut[bi]
			for _, s := range b.Succs {
				for w := range out {
					out[w] |= liveIn[s.Index][w]
				}
			}
			in := append(newSet()[:0], out...)
			for i := len(b.Instrs) - 1; i >= 0; i-- {
				if v, ok := b.Instrs[i].(ssa.Value); ok {
					if n, ok := number[v]; ok {
						in.clear(n)
					}
				}
				for _, n := range uses[bi][i] {
					in.set(n)
				}
			}
			for w := range in {
				if in[w] != liveIn[bi][w] {
					liveIn[bi], changed = in, true
					break
				}
			}
		}
	}

	// lastUse is the last instruction of a block that needs a value.
	lastUse := make([]map[int]int, len(p.fn.Blocks))
	for b := range uses {
		lastUse[b] = map[int]int{}
		for i, list := range uses[b] {
			for _, n := range list {
				lastUse[b][n] = i
			}
		}
	}
	// neededAfter reports whether value n is needed after d is defined.
	neededAfter := func(n int, d definition) bool {
		if liveOut[d.block].has(n) {
			// It may only be defined further down.
			e := defs[n]
			return e.block != d.block || e.at <= d.at
		}
		if i, ok := lastUse[d.block][n]; ok && i > d.at {
			e := defs[n]
			return e.block != d.block || e.at <= d.at
		}
		return false
	}
	clash := func(a, b int) bool {
		x, y := defs[a], defs[b]
		return x.block == y.block && x.at == y.at || neededAfter(a, y) || neededAfter(b, x)
	}

	// Merge the values that meet in phis.
	class := make([]int, len(defs))
	members := make([][]int, len(defs))
	for i := range defs {
		class[i], members[i] = i, []int{i}
	}
	for _, d := range defs {
		phi, ok := d.v.(*ssa.Phi)
		if !ok {
			continue
		}
		for _, e := range phi.Edges {
			n, ok := number[e]
			if !ok {
				continue
			}
			a, b := class[number[phi]], class[n]
			if a == b || len(members[a])*len(members[b]) > 256 {
				continue
			}
			free := true
			for _, x := range members[a] {
				for _, y := range members[b] {
					if free && clash(x, y) {
						free = false
					}
				}
			}
			if !free {
				continue
			}
			for _, y := range members[b] {
				class[y] = a
			}
			members[a], members[b] = append(members[a], members[b]...), nil
		}
	}

	// Parameters come first, where the caller puts them.
	slots := map[int]layout{}
	for _, v := range p.fn.Params {
		if n, ok := number[v]; ok {
			slots[class[n]] = p.size
		}
		p.size = p.size.plus(p.lay.of(v.Type()))
	}
	if len(p.fn.FreeVars) > 0 {
		p.closureAt = p.size.p
		p.size.p++
	}
	for i, d := range defs {
		at, ok := slots[class[i]]
		if !ok {
			at = p.size
			slots[class[i]] = at
			p.size = p.size.plus(p.lay.of(d.v.Type()))
		}
		p.at[d.v] = at
	}
	for _, b := range p.fn.Blocks {
		for _, in := range b.Instrs {
			if a, ok := in.(*ssa.Alloc); ok && p.mode[a] == inFrame {
				p.at[a] = p.size
				p.size = p.size.plus(p.lay.of(deref(a.Type())))
			}
		}
	}
}
