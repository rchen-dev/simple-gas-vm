package gasvm

import (
	"fmt"
	"go/types"
)

// Values live in two banks: n holds numbers as 64-bit slots, p holds references
// to objects. Every type takes a fixed count of slots in each, so structs and
// arrays need no boxes and arithmetic never touches the garbage collector.
//
//	bool, integer  n: the value, sign- or zero-extended to 64 bits
//	float          n: its IEEE 754 bits
//	pointer        n: packed offsets into the object  p: the object
//	slice          n: packed offsets, len, cap        p: the object
//	struct, array  the slots of their parts, in order
type layout struct{ n, p int }

func (a layout) plus(b layout) layout { return layout{a.n + b.n, a.p + b.p} }
func (a layout) times(k int) layout   { return layout{a.n * k, a.p * k} }
func (a layout) slots() int           { return a.n + a.p }

// packed puts both offsets in one number. Objects have fewer than 1<<31 slots,
// so adding packed offsets and multiplying them by an index cannot mix them.
func (a layout) packed() uint64 { return uint64(uint32(a.n)) | uint64(a.p)<<32 }

const maxSlots = 1 << 28

type layoutError string

func (e layoutError) Error() string { return string(e) }

// layoutOf works out the slots of a type. It fails for types that scripts
// cannot use and for types that are too large.
func layoutOf(t types.Type) (l layout, err error) {
	defer func() {
		if e, ok := recover().(layoutError); ok {
			err = e
		}
	}()
	return layouts{}.of(t), nil
}

// layouts remembers the types it has seen. Without that, nested structs take
// time exponential in their depth.
type layouts map[types.Type]layout

func (m layouts) of(t types.Type) layout {
	if l, ok := m[t]; ok {
		return l
	}
	var l layout
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&(types.IsInteger|types.IsBoolean) != 0 && u.Kind() != types.Uintptr,
			u.Kind() == types.Float32, u.Kind() == types.Float64, u.Kind() == types.UntypedFloat:
			l = layout{1, 0}
		case u.Info()&types.IsString != 0:
			panic(layoutError("strings are not supported yet"))
		case u.Kind() == types.UntypedNil:
		default:
			panic(layoutError(fmt.Sprintf("type %s is not available in scripts", t)))
		}
	case *types.Pointer:
		l = layout{1, 1}
	case *types.Slice:
		l = layout{3, 1}
	case *types.Struct:
		for i := range u.NumFields() {
			l = l.plus(m.of(u.Field(i).Type()))
			m.check(l, t)
		}
	case *types.Array:
		elem := m.of(u.Elem())
		if u.Len() > maxSlots || elem.slots() > 0 && u.Len() > int64(maxSlots/elem.slots()) {
			panic(layoutError(fmt.Sprintf("type %s is too large", t)))
		}
		l = elem.times(int(u.Len()))
	case *types.Tuple:
		for i := range u.Len() {
			l = l.plus(m.of(u.At(i).Type()))
			m.check(l, t)
		}
	case *types.Map:
		panic(layoutError("maps are not supported yet"))
	case *types.Signature:
		panic(layoutError("function values are not supported yet"))
	case *types.Interface:
		panic(layoutError("interfaces are not available in scripts"))
	default:
		panic(layoutError(fmt.Sprintf("type %s is not available in scripts", t)))
	}
	m[t] = l
	return l
}

func (m layouts) check(l layout, t types.Type) {
	if l.slots() > maxSlots {
		panic(layoutError(fmt.Sprintf("type %s is too large", t)))
	}
}

// field is where a field starts in its struct, or a value in its tuple.
func (m layouts) field(t types.Type, i int) (l layout) {
	switch u := t.Underlying().(type) {
	case *types.Struct:
		for j := range i {
			l = l.plus(m.of(u.Field(j).Type()))
		}
	case *types.Tuple:
		for j := range i {
			l = l.plus(m.of(u.At(j).Type()))
		}
	}
	return l
}
