package gasvm

import (
	"fmt"
	"go/types"
	"reflect"
	"unsafe"
)

// codec copies values of one Go type between the memory of the host and the
// slots of a script. It is made once for each type, because looking at types
// for each value would be slow.
//
// The copying uses unsafe. It is sound because offsets and kinds come from
// reflect.Type, and pointers always point to a variable of that type.
type codec struct {
	parts []piece
	size  layout
}

type piece struct {
	kind reflect.Kind
	off  uintptr // in the Go value
	at   layout  // in the slots
	// For arrays and slices.
	typ    reflect.Type
	elem   *codec
	stride uintptr
	count  int
}

var (
	callType  = reflect.TypeFor[*Call]()
	errorType = reflect.TypeFor[error]()
)

func newCodec(t reflect.Type) *codec {
	c := &codec{}
	c.add(t, 0)
	return c
}

func (d *codec) add(t reflect.Type, off uintptr) {
	x := piece{kind: t.Kind(), off: off, at: d.size, typ: t}
	size := layout{1, 0}
	switch t.Kind() {
	case reflect.Struct:
		for i := range t.NumField() {
			d.add(t.Field(i).Type, off+t.Field(i).Offset)
		}
		return
	case reflect.String:
		size = layout{2, 1}
	case reflect.Slice:
		size = layout{3, 1}
		x.elem, x.stride = newCodec(t.Elem()), t.Elem().Size()
	case reflect.Array:
		x.elem, x.stride, x.count = newCodec(t.Elem()), t.Elem().Size(), t.Len()
		size = x.elem.size.times(x.count)
	case reflect.Pointer, reflect.Interface: // *Call and error, which have no slots
		size = layout{}
	}
	d.parts = append(d.parts, x)
	d.size = d.size.plus(size)
}

// sliceHeader is how Go stores a slice.
type sliceHeader struct {
	data     unsafe.Pointer
	len, cap int
}

// copied charges for the elements of a slice that crosses in either direction.
// The copy counts as memory of the script.
func (c *Call) copied(elem layout, n int) (bytes int64, err error) {
	slots := int64(elem.slots()) * int64(n)
	if err := c.Charge(slots / slotsPerGas); err != nil {
		return 0, err
	}
	if bytes = slots*slotBytes + objectBytes; bytes > c.mem {
		return 0, ErrOutOfMemory
	}
	return bytes, nil
}

// load copies a value from slots to a Go variable, whose old value must be zero.
func (d *codec) load(c *Call, n []uint64, p []*object, to unsafe.Pointer) error {
	for i := range d.parts {
		x := &d.parts[i]
		at := unsafe.Add(to, x.off)
		switch x.kind {
		case reflect.Int:
			*(*int)(at) = int(n[x.at.n])
		case reflect.Bool:
			*(*bool)(at) = n[x.at.n] != 0
		case reflect.Float32:
			*(*uint32)(at) = uint32(n[x.at.n])
		case reflect.Int32, reflect.Uint32:
			*(*uint32)(at) = uint32(n[x.at.n])
		case reflect.Float64, reflect.Int64, reflect.Uint64:
			*(*uint64)(at) = n[x.at.n]
		case reflect.Int8, reflect.Uint8:
			*(*uint8)(at) = uint8(n[x.at.n])
		case reflect.Int16, reflect.Uint16:
			*(*uint16)(at) = uint16(n[x.at.n])
		case reflect.Uint:
			*(*uint)(at) = uint(n[x.at.n])
		case reflect.String:
			*(*string)(at) = text(n[x.at.n:], p[x.at.p])
		case reflect.Pointer:
			*(**Call)(at) = c
		case reflect.Array:
			for i := range x.count {
				from := x.at.plus(x.elem.size.times(i))
				if err := x.elem.load(c, n[from.n:], p[from.p:], unsafe.Add(at, uintptr(i)*x.stride)); err != nil {
					return err
				}
			}
		case reflect.Slice:
			o := p[x.at.p]
			if o == nil {
				continue
			}
			count := int(n[x.at.n+1])
			bytes, err := c.copied(x.elem.size, count)
			if err != nil {
				return err
			}
			c.mem -= bytes
			data := reflect.MakeSlice(x.typ, count, count).UnsafePointer()
			*(*sliceHeader)(at) = sliceHeader{data, count, count}
			if len(x.elem.parts) == 0 {
				continue
			}
			from := layout{int(uint32(n[x.at.n])), int(n[x.at.n] >> 32)}
			for i := range count {
				if err := x.elem.load(c, o.n[from.n:], o.p[from.p:], unsafe.Add(data, uintptr(i)*x.stride)); err != nil {
					return err
				}
				from = from.plus(x.elem.size)
			}
		}
	}
	return nil
}

// store copies a value from a Go variable to slots.
func (d *codec) store(c *Call, n []uint64, p []*object, from unsafe.Pointer) error {
	for i := range d.parts {
		x := &d.parts[i]
		at := unsafe.Add(from, x.off)
		switch x.kind {
		case reflect.Int:
			n[x.at.n] = uint64(*(*int)(at))
		case reflect.Bool:
			n[x.at.n] = b2u(*(*bool)(at))
		case reflect.Float32, reflect.Uint32:
			n[x.at.n] = uint64(*(*uint32)(at))
		case reflect.Int32:
			n[x.at.n] = uint64(*(*int32)(at))
		case reflect.Float64, reflect.Int64, reflect.Uint64:
			n[x.at.n] = *(*uint64)(at)
		case reflect.Int8:
			n[x.at.n] = uint64(*(*int8)(at))
		case reflect.Uint8:
			n[x.at.n] = uint64(*(*uint8)(at))
		case reflect.Int16:
			n[x.at.n] = uint64(*(*int16)(at))
		case reflect.Uint16:
			n[x.at.n] = uint64(*(*uint16)(at))
		case reflect.Uint:
			n[x.at.n] = uint64(*(*uint)(at))
		case reflect.String:
			v := *(*string)(at)
			o, mem, err := newText(v, c.mem)
			if err != nil {
				return err
			}
			c.mem = mem
			n[x.at.n], n[x.at.n+1], p[x.at.p] = 0, uint64(len(v)), o
		case reflect.Interface:
			if err := *(*error)(at); err != nil {
				return err
			}
		case reflect.Array:
			for i := range x.count {
				to := x.at.plus(x.elem.size.times(i))
				if err := x.elem.store(c, n[to.n:], p[to.p:], unsafe.Add(at, uintptr(i)*x.stride)); err != nil {
					return err
				}
			}
		case reflect.Slice:
			h := (*sliceHeader)(at)
			n[x.at.n], n[x.at.n+1], n[x.at.n+2], p[x.at.p] = 0, uint64(h.len), uint64(h.len), nil
			if h.data == nil {
				continue
			}
			if _, err := c.copied(x.elem.size, h.len); err != nil {
				return err
			}
			o, mem, err := alloc(x.elem.size.times(h.len), c.mem)
			if err != nil {
				return err
			}
			c.mem, p[x.at.p] = mem, o
			if len(x.elem.parts) == 0 {
				continue
			}
			var to layout
			for i := range h.len {
				if err := x.elem.store(c, o.n[to.n:], o.p[to.p:], unsafe.Add(h.data, uintptr(i)*x.stride)); err != nil {
					return err
				}
				to = to.plus(x.elem.size)
			}
		}
	}
	return nil
}

// kindOfGo is the kind of a basic Go type, or -1.
func kindOfGo(t reflect.Type) int32 {
	switch t.Kind() {
	case reflect.Int8:
		return kInt8
	case reflect.Int16:
		return kInt16
	case reflect.Int32:
		return kInt32
	case reflect.Int, reflect.Int64:
		return kInt64
	case reflect.Uint8:
		return kUint8
	case reflect.Uint16:
		return kUint16
	case reflect.Uint32:
		return kUint32
	case reflect.Uint, reflect.Uint64:
		return kUint64
	case reflect.Float32:
		return kFloat32
	case reflect.Float64:
		return kFloat64
	case reflect.Bool:
		return kBool
	case reflect.String:
		return kString
	}
	return -1
}

// sameType explains how a Go type differs from one in the API file. Names of
// types do not matter, but names of fields do.
func sameType(api types.Type, t reflect.Type) error {
	differ := func() error { return fmt.Errorf("%s is not %s", t, types.TypeString(api, noPackage)) }
	switch u := api.Underlying().(type) {
	case *types.Basic:
		if kind := kindOfGo(t); kind < 0 || kind != kindOf(u) || (t.Kind() == reflect.Int) != (u.Kind() == types.Int) ||
			(t.Kind() == reflect.Uint) != (u.Kind() == types.Uint) {
			return differ()
		}
		return nil
	case *types.Slice:
		if t.Kind() != reflect.Slice {
			return differ()
		}
		return sameType(u.Elem(), t.Elem())
	case *types.Array:
		if t.Kind() != reflect.Array || int64(t.Len()) != u.Len() {
			return differ()
		}
		return sameType(u.Elem(), t.Elem())
	case *types.Struct:
		if t.Kind() != reflect.Struct || t.NumField() != u.NumFields() {
			return differ()
		}
		for i := range u.NumFields() {
			if t.Field(i).Name != u.Field(i).Name() {
				return fmt.Errorf("%s: field %s is not %s", t, t.Field(i).Name, u.Field(i).Name())
			}
			if err := sameType(u.Field(i).Type(), t.Field(i).Type); err != nil {
				return fmt.Errorf("%s.%s: %w", t, t.Field(i).Name, err)
			}
		}
		return nil
	}
	return differ()
}

// goType makes a Go type with the layout of an API type.
func goType(t types.Type) reflect.Type {
	switch u := t.Underlying().(type) {
	case *types.Slice:
		return reflect.SliceOf(goType(u.Elem()))
	case *types.Array:
		return reflect.ArrayOf(int(u.Len()), goType(u.Elem()))
	case *types.Struct:
		fields := make([]reflect.StructField, u.NumFields())
		for i := range fields {
			fields[i] = reflect.StructField{Name: fmt.Sprintf("F%d", i), Type: goType(u.Field(i).Type())}
		}
		return reflect.StructOf(fields)
	case *types.Basic:
		return basicTypes[kindOf(u)]
	}
	panic("gasvm: type cannot cross")
}

var basicTypes = [...]reflect.Type{
	kInt8: reflect.TypeFor[int8](), kInt16: reflect.TypeFor[int16](), kInt32: reflect.TypeFor[int32](), kInt64: reflect.TypeFor[int64](),
	kUint8: reflect.TypeFor[uint8](), kUint16: reflect.TypeFor[uint16](), kUint32: reflect.TypeFor[uint32](), kUint64: reflect.TypeFor[uint64](),
	kFloat32: reflect.TypeFor[float32](), kFloat64: reflect.TypeFor[float64](), kBool: reflect.TypeFor[bool](), kString: reflect.TypeFor[string](),
}
