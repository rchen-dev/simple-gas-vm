package gasvm

import (
	"encoding/binary"
	"errors"
	"fmt"
	"go/types"
	"hash/crc32"
	"maps"
	"math"
	"slices"
	"strings"
)

// A saved program starts with this. Raise the number whenever old programs would
// run differently: other instructions, prices, or functions in mathTable.
const saveHeader = "gasvm2\x01"

// ErrVersion means that a program was saved by a version of this package whose
// programs may behave differently.
var ErrVersion = errors.New("program was saved by another version")

// Save returns the compiled program, for Env.Load. Unlike source, it runs the
// same way and for the same gas after an update of the compiler, or after the
// host has changed its prices. That makes it right for replays.
func (p *Program) Save() []byte {
	w := &writer{texts: map[string]int{}, hosts: map[int]int{}}
	w.program(p)
	var head writer
	head.text(saveHeader)
	head.num(len(w.list))
	for _, t := range w.list {
		head.text(t)
	}
	head.num(len(w.used))
	for _, id := range w.used {
		h := &p.hosts[id]
		head.text(h.name)
		head.text(h.signature)
		head.num(int(h.gas))
	}
	out := append(head.b, w.b...)
	return binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(out))
}

// Load prepares a saved program. The environment must have the host functions
// that the program calls, with the same parameters and results.
//
// Load checks that a program cannot crash the host, hang, or use more memory
// than its limits. It cannot check that the program pays fair prices, so load
// only what Save has produced, and take scripts from players as source.
func (e *Env) Load(data []byte) (*Program, error) {
	if len(data) < 4 || crc32.ChecksumIEEE(data[:len(data)-4]) != binary.LittleEndian.Uint32(data[len(data)-4:]) {
		return nil, errors.New("saved program is damaged")
	}
	p, err := e.load(data[:len(data)-4])
	if err != nil {
		return nil, err
	}
	for _, want := range e.entries {
		if err := want.check(p); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (e *Env) load(data []byte) (p *Program, err error) {
	r := &reader{b: data}
	defer func() {
		switch r := recover().(type) {
		case nil:
		case badProgram:
			p, err = nil, fmt.Errorf("saved program is invalid: %s", string(r))
		default:
			p, err = nil, fmt.Errorf("%w while loading: %v", ErrInternal, r)
		}
	}()
	if r.text() != saveHeader {
		return nil, ErrVersion
	}
	r.texts = make([]*object, r.count())
	for i := range r.texts {
		r.texts[i] = &object{s: r.text(), fixed: true}
	}
	hosts := make([]hostEntry, r.count())
	for i := range hosts {
		name, signature, gas := r.text(), r.text(), r.num(math.MaxInt32)
		at := slices.IndexFunc(e.funcs, func(h hostEntry) bool { return h.name == name && h.op == opInvalid })
		if at < 0 {
			return nil, fmt.Errorf("the host has no function %s", name)
		}
		hosts[i] = e.funcs[at]
		if hosts[i].signature != signature {
			return nil, fmt.Errorf("function %s has other parameters or results now", name)
		}
		hosts[i].gas = int64(gas)
	}
	p = r.program()
	p.hosts, p.host = hosts, e.host
	if len(r.b) > 0 {
		panic(badProgram("data after the end"))
	}
	p.verify()
	return p, nil
}

type badProgram string

// shape describes the slots of parameters or results, so that a program does
// not run against a host whose types have changed.
func shape(t types.Type) string {
	switch t := t.Underlying().(type) {
	case *types.Basic:
		return fmt.Sprint(kindOf(t))
	case *types.Struct:
		var parts []string
		for i := range t.NumFields() {
			parts = append(parts, shape(t.Field(i).Type()))
		}
		return "{" + strings.Join(parts, " ") + "}"
	case *types.Array:
		return fmt.Sprintf("[%d]%s", t.Len(), shape(t.Elem()))
	case *types.Slice:
		return "[]" + shape(t.Elem())
	case *types.Tuple:
		var parts []string
		for i := range t.Len() {
			parts = append(parts, shape(t.At(i).Type()))
		}
		return "(" + strings.Join(parts, " ") + ")"
	case *types.Signature:
		return shape(t.Params()) + shape(t.Results())
	}
	return "?"
}

type writer struct {
	b     []byte
	texts map[string]int // strings that have a number
	list  []string
	hosts map[int]int // numbers of the host functions that are used
	used  []int
}

func (w *writer) num(v int)     { w.bits(uint64(v)) }
func (w *writer) bits(v uint64) { w.b = binary.AppendUvarint(w.b, v) }
func (w *writer) text(v string) { w.num(len(v)); w.b = append(w.b, v...) }
func (w *writer) at(l layout)   { w.num(l.n); w.num(l.p) }
func (w *writer) flag(v bool)   { w.bits(b2u(v)) }

func (w *writer) signed(v int64) { w.b = binary.AppendVarint(w.b, v) }

func (w *writer) object(o *object) {
	if o == nil {
		w.num(0)
		return
	}
	id, ok := w.texts[o.s]
	if !ok {
		id = len(w.list)
		w.texts[o.s] = id
		w.list = append(w.list, o.s)
	}
	w.num(id + 1)
}

func (w *writer) program(p *Program) {
	w.num(p.init)
	w.at(p.globals)
	w.at(p.variables)
	w.num(len(p.funcs))
	for _, f := range p.funcs {
		w.function(f)
	}
	w.num(len(p.entries))
	for _, name := range slices.Sorted(maps.Keys(p.entries)) {
		e := p.entries[name]
		w.text(name)
		w.num(e.fn)
		for _, kinds := range [][]int32{e.params, e.results} {
			w.num(len(kinds))
			for _, k := range kinds {
				w.num(int(k))
			}
		}
	}
	w.num(len(p.maps))
	for _, m := range p.maps {
		w.at(m.key)
		w.at(m.value)
		w.num(len(m.leaves))
		for _, l := range m.leaves {
			w.num(int(l.kind))
			w.at(l.at)
		}
	}
	w.num(len(p.tables))
	for _, t := range p.tables {
		w.text(t.name)
		w.at(t.at)
		w.num(t.length)
		w.flag(t.header != nil)
		if t.header != nil {
			w.at(*t.header)
		}
		w.num(len(t.n))
		for _, v := range t.n {
			w.bits(v)
		}
		w.num(len(t.p))
		for _, o := range t.p {
			w.object(o)
		}
	}
}

func (w *writer) function(f *function) {
	w.text(f.name)
	w.flag(f.library)
	w.at(f.frame)
	w.at(f.kept)
	w.num(f.constAt)
	w.num(f.strAt)
	w.num(f.nilAt)
	w.num(f.nils)
	w.num(f.closureAt + 1)
	w.num(len(f.code))
	line := int32(0)
	for i, in := range f.code {
		if in.op == opHost {
			id, ok := w.hosts[int(in.imm)]
			if !ok {
				id = len(w.used)
				w.hosts[int(in.imm)] = id
				w.used = append(w.used, int(in.imm))
			}
			in.imm = int32(id)
		}
		w.num(int(in.op))
		for _, v := range [...]uint16{in.a, in.b, in.c, in.d, in.e} {
			w.num(int(v))
		}
		w.signed(int64(in.imm))
		w.signed(int64(f.lines[i] - line))
		line = f.lines[i]
	}
	w.num(len(f.aux))
	for _, x := range f.aux {
		w.at(x.cnt)
		w.bits(x.off)
		w.bits(x.stride)
		w.signed(x.n)
		for _, a := range x.args {
			w.at(a)
		}
		for _, h := range x.has {
			w.flag(h)
		}
	}
	w.num(len(f.consts))
	for _, c := range f.consts {
		w.bits(c)
	}
	w.num(len(f.strs))
	for _, o := range f.strs {
		w.object(o)
	}
	w.num(len(f.switches))
	for _, t := range f.switches {
		w.num(int(t.other))
		w.bits(t.low)
		w.num(len(t.dense))
		for _, pc := range t.dense {
			w.num(int(pc))
		}
		w.num(len(t.sparse))
		for _, v := range slices.Sorted(maps.Keys(t.sparse)) {
			w.bits(v)
			w.num(int(t.sparse[v]))
		}
		w.num(len(t.texts))
		for _, v := range slices.Sorted(maps.Keys(t.texts)) {
			w.text(v)
			w.num(int(t.texts[v]))
		}
	}
}

// reader is the reverse of writer. It panics with a badProgram.
type reader struct {
	b     []byte
	texts []*object
}

func (r *reader) bits() uint64 {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		panic(badProgram("unexpected end"))
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) signed() int64 {
	v, n := binary.Varint(r.b)
	if n <= 0 {
		panic(badProgram("unexpected end"))
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) int32() int32 {
	v := r.signed()
	if v != int64(int32(v)) {
		panic(badProgram("number is too large"))
	}
	return int32(v)
}

// num reads a number up to a limit.
func (r *reader) num(limit int) int {
	v := r.bits()
	if v > uint64(limit) {
		panic(badProgram("number is too large"))
	}
	return int(v)
}

// count reads the length of a list. Every element takes at least one byte, so
// a short input cannot ask for much memory.
func (r *reader) count() int {
	v := r.bits()
	if v > uint64(len(r.b)) {
		panic(badProgram("number is too large"))
	}
	return int(v)
}

func (r *reader) text() string {
	n := r.count()
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s
}

func (r *reader) at() layout { return layout{r.num(maxSlots), r.num(maxSlots)} }
func (r *reader) flag() bool { return r.num(1) == 1 }

func (r *reader) object() *object {
	id := r.num(len(r.texts))
	if id == 0 {
		return nil
	}
	return r.texts[id-1]
}

func (r *reader) program() *Program {
	p := &Program{init: r.num(math.MaxInt32), globals: r.at(), variables: r.at(), entries: map[string]entry{}}
	p.funcs = make([]*function, r.count())
	for i := range p.funcs {
		p.funcs[i] = r.function()
	}
	for range r.count() {
		name := r.text()
		e := entry{fn: r.num(math.MaxInt32)}
		for _, kinds := range []*[]int32{&e.params, &e.results} {
			*kinds = make([]int32, r.count())
			for i := range *kinds {
				(*kinds)[i] = int32(r.num(int(kString)))
			}
		}
		p.entries[name] = e
	}
	p.maps = make([]*mapType, r.count())
	for i := range p.maps {
		m := &mapType{key: r.at(), value: r.at()}
		m.leaves = make([]leaf, r.count())
		for j := range m.leaves {
			m.leaves[j] = leaf{leafKind(r.num(int(leafString))), r.at()}
		}
		p.maps[i] = m
	}
	p.tables = make([]constTable, r.count())
	for i := range p.tables {
		t := constTable{name: r.text(), at: r.at(), length: r.num(maxSlots)}
		if r.flag() {
			h := r.at()
			t.header = &h
		}
		t.n = make([]uint64, r.count())
		for j := range t.n {
			t.n[j] = r.bits()
		}
		t.p = make([]*object, r.count())
		for j := range t.p {
			t.p[j] = r.object()
		}
		p.tables[i] = t
	}
	return p
}

func (r *reader) function() *function {
	f := &function{name: r.text(), library: r.flag(), frame: r.at(), kept: r.at(), constAt: r.num(window), strAt: r.num(window),
		nilAt: r.num(window), nils: r.num(window), closureAt: r.num(window) - 1}
	n := r.count()
	f.code, f.lines = make([]instr, n), make([]int32, n)
	line := int32(0)
	for i := range f.code {
		in := instr{op: op(r.num(int(opCount) - 1))}
		for _, v := range [...]*uint16{&in.a, &in.b, &in.c, &in.d, &in.e} {
			*v = uint16(r.num(window - 1))
		}
		in.imm = r.int32()
		line += r.int32()
		f.code[i], f.lines[i] = in, line
	}
	f.aux = make([]aux, r.count())
	for i := range f.aux {
		x := aux{cnt: r.at(), off: r.bits(), stride: r.bits(), n: r.signed()}
		for j := range x.args {
			x.args[j] = r.at()
		}
		for j := range x.has {
			x.has[j] = r.flag()
		}
		f.aux[i] = x
	}
	f.consts = make([]uint64, r.count())
	for i := range f.consts {
		f.consts[i] = r.bits()
	}
	f.strs = make([]*object, r.count())
	for i := range f.strs {
		f.strs[i] = r.object()
	}
	f.switches = make([]switchTable, r.count())
	for i := range f.switches {
		t := switchTable{other: r.pc(), low: r.bits()}
		if n := r.count(); n > 0 {
			t.dense = make([]int32, n)
			for j := range t.dense {
				t.dense[j] = r.pc()
			}
		}
		if n := r.count(); n > 0 {
			t.sparse = map[uint64]int32{}
			for range n {
				v := r.bits()
				t.sparse[v] = r.pc()
			}
		}
		if n := r.count(); n > 0 {
			t.texts = map[string]int32{}
			for range n {
				v := r.text()
				t.texts[v] = r.pc()
			}
		}
		f.switches[i] = t
	}
	return f
}

func (r *reader) pc() int32 { return int32(r.num(math.MaxInt32)) }
