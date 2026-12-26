package gasvm

import (
	"errors"
	"fmt"
	"go/types"
	"reflect"
	"strings"
	"unsafe"
)

// NewEnv prepares an environment for a game. api is the source of a Go package
// that declares what scripts can use, and every function in it is a method of H
// with the same name and type. For example, the function
//
//	// HP returns the health of a unit.
//	//
//	//gas:5
//	func HP(id int) int { panic("host") }
//
// belongs to a method func (b *Bot) HP(id int) int of H = *Bot. The method runs
// on the host given to Program.NewInstance. The body in the file only matters
// to NewFake.
//
// Parameters and results are copied. They can be numbers, bools, strings, and
// arrays, slices and structs of these. Slices cost the script gas and memory by
// their size.
//
// A method may have a *Call before its other parameters, to charge more gas, and
// an error after its results, which ends the run. Call.Fail does that too.
//
// Methods and variables in the file work as in a script. Each instance has its
// own copy of the variables.
func NewEnv[H any](api string, options ...Option) (*Env, error) {
	t := reflect.TypeFor[H]()
	if t.Kind() == reflect.Interface {
		return nil, fmt.Errorf("the host must have a concrete type, and %s is an interface", t)
	}
	o := collect(options)
	e, err := newEnv()
	if err != nil {
		return nil, err
	}
	name, err := packageName(api)
	if err != nil {
		return nil, err
	}
	file, err := e.parseAPI(name, api, false)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	err = e.addAPI(name, file, true, func(name string, sig *types.Signature) (HostFunc, error) {
		m, ok := t.MethodByName(name)
		if !ok {
			return nil, fmt.Errorf("%s has no method %s", t, name)
		}
		a := o.adapters[name]
		if a == nil {
			a = quick[H](m.Func.Interface())
		} else if a.typ != m.Type {
			return nil, fmt.Errorf("the adapter for %s has the type %s, and the method has %s", name, a.typ, m.Type)
		}
		used[name] = true
		in, out, err := connect(sig, m.Type)
		if err != nil {
			return nil, fmt.Errorf("method %s of %s does not match: %w", name, t, err)
		}
		if a == nil {
			return reflected(m, in, out), nil
		}
		return a.bind(in, out), nil
	})
	if err != nil {
		return nil, err
	}
	for name := range o.adapters {
		if !used[name] {
			return nil, fmt.Errorf("there is an adapter for %s, which package %s does not declare", name, file.Name.Name)
		}
	}
	e.entries = o.entries
	e.host = &hostType{accepts: func(host any) (any, error) {
		if _, ok := host.(H); !ok {
			return nil, fmt.Errorf("the host is a %T, not a %s", host, t)
		}
		return host, nil
	}}
	return e, nil
}

// hostType checks or makes the host of an instance.
type hostType struct {
	accepts func(host any) (any, error)
}

func (h *hostType) accept(host any) (any, error) {
	if h == nil {
		return host, nil
	}
	return h.accepts(host)
}

// Option is an option of NewEnv and NewFake.
type Option func(*options)

type options struct {
	entries  []required
	adapters map[string]*adapter
}

func collect(list []Option) *options {
	o := &options{adapters: map[string]*adapter{}}
	for _, f := range list {
		f(o)
	}
	return o
}

// required is a function that every script must have.
type required struct {
	name string
	typ  reflect.Type
}

// Entry says that every script must have an exported function with this name
// and type, such as Entry[func(turn int) bool]("Decide"). Its parameters and
// results must be numbers, bools and strings.
func Entry[F any](name string) Option {
	return func(o *options) { o.entries = append(o.entries, required{name, reflect.TypeFor[F]()}) }
}

func (r required) check(p *Program) error {
	e, ok := p.entries[r.name]
	ok = ok && r.typ.Kind() == reflect.Func && len(e.params) == r.typ.NumIn() && len(e.results) == r.typ.NumOut()
	for i := 0; ok && i < len(e.params); i++ {
		ok = e.params[i] == kindOfGo(r.typ.In(i))
	}
	for i := 0; ok && i < len(e.results); i++ {
		ok = e.results[i] == kindOfGo(r.typ.Out(i))
	}
	if !ok {
		return fmt.Errorf("the script must have func %s%s", r.name, strings.TrimPrefix(r.typ.String(), "func"))
	}
	return nil
}

// param is where a parameter or result is, relative to the call.
type param struct {
	*codec
	at layout
}

// read and write mark the time in which a panic is not the fault of the host,
// but of a damaged program.
func (x *param) read(c *Call, to unsafe.Pointer) error {
	c.copying = true
	err := x.load(c, c.n[x.at.n:], c.p[x.at.p:], to)
	c.copying = false
	return err
}

func (x *param) write(c *Call, from unsafe.Pointer) error {
	c.copying = true
	err := x.store(c, c.n[x.at.n:], c.p[x.at.p:], from)
	c.copying = false
	return err
}

// connect compares a function of the API file with a method, whose first
// parameter is the host.
func connect(sig *types.Signature, m reflect.Type) (in, out []param, err error) {
	from, to := 1, m.NumOut()
	if m.NumIn() > 1 && m.In(1) == callType {
		in = append(in, param{codec: newCodec(callType)})
		from++
	}
	if to > 0 && m.Out(to-1) == errorType {
		to--
	}
	if m.NumIn()-from != sig.Params().Len() || m.IsVariadic() != sig.Variadic() {
		return nil, nil, fmt.Errorf("it takes %d parameters, not %d", m.NumIn()-from, sig.Params().Len())
	}
	if to != sig.Results().Len() {
		return nil, nil, fmt.Errorf("it returns %d values, not %d", to, sig.Results().Len())
	}
	var at layout
	for i := range sig.Params().Len() {
		t := m.In(from + i)
		if err := sameType(sig.Params().At(i).Type(), t); err != nil {
			return nil, nil, fmt.Errorf("parameter %d: %w", i+1, err)
		}
		in = append(in, param{newCodec(t), at})
		at = at.plus(in[len(in)-1].size)
	}
	at = layout{}
	for i := range to {
		if err := sameType(sig.Results().At(i).Type(), m.Out(i)); err != nil {
			return nil, nil, fmt.Errorf("result %d: %w", i+1, err)
		}
		out = append(out, param{newCodec(m.Out(i)), at})
		at = at.plus(out[i].size)
	}
	if to < m.NumOut() {
		out = append(out, param{codec: newCodec(errorType)})
	}
	return in, out, nil
}

// reflected calls a method of any type.
func reflected(m reflect.Method, in, out []param) HostFunc {
	return func(c *Call) error {
		args := make([]reflect.Value, len(in)+1)
		args[0] = reflect.ValueOf(c.Host)
		for i := range in {
			v := reflect.New(m.Type.In(i + 1))
			if err := in[i].read(c, v.UnsafePointer()); err != nil {
				return err
			}
			args[i+1] = v.Elem()
		}
		var results []reflect.Value
		if m.Type.IsVariadic() {
			results = m.Func.CallSlice(args)
		} else {
			results = m.Func.Call(args)
		}
		// An error matters more than the results.
		for i := len(out) - 1; i >= 0; i-- {
			v := reflect.New(m.Type.Out(i))
			v.Elem().Set(results[i])
			if err := out[i].write(c, v.UnsafePointer()); err != nil {
				return err
			}
		}
		return nil
	}
}

// adapter calls a method without reflection.
type adapter struct {
	typ  reflect.Type
	bind func(in, out []param) HostFunc
}

func adapt(name string, f any, bind func(in, out []param) HostFunc) Option {
	return func(o *options) { o.adapters[name] = &adapter{reflect.TypeOf(f), bind} }
}

// F0 to F4 make calls of a method with that many parameters and one result much
// faster, and P0 to P4 do so for methods without a result:
//
//	gasvm.F1("Path", (*Bot).Path)
//
// Without them, a call takes about 0.2 microseconds more, unless all
// parameters and the result are ints, or the result is a bool or float64. A
// *Call counts as a parameter, and an error as a result. Methods that can fail
// are faster if they use Call.Fail instead of returning an error.
func F0[H, R any](name string, f func(H) R) Option {
	return adapt(name, f, func(_, out []param) HostFunc {
		return func(c *Call) error {
			r := f(c.Host.(H))
			return out[0].write(c, unsafe.Pointer(&r))
		}
	})
}

// F1 is explained at F0.
func F1[H, A, R any](name string, f func(H, A) R) Option {
	return adapt(name, f, func(in, out []param) HostFunc {
		return func(c *Call) error {
			var a A
			if err := in[0].read(c, unsafe.Pointer(&a)); err != nil {
				return err
			}
			r := f(c.Host.(H), a)
			return out[0].write(c, unsafe.Pointer(&r))
		}
	})
}

// F2 is explained at F0.
func F2[H, A, B, R any](name string, f func(H, A, B) R) Option {
	return adapt(name, f, func(in, out []param) HostFunc {
		return func(c *Call) error {
			var a A
			var b B
			if err := errors.Join(in[0].read(c, unsafe.Pointer(&a)), in[1].read(c, unsafe.Pointer(&b))); err != nil {
				return err
			}
			r := f(c.Host.(H), a, b)
			return out[0].write(c, unsafe.Pointer(&r))
		}
	})
}

// F3 is explained at F0.
func F3[H, A, B, C, R any](name string, f func(H, A, B, C) R) Option {
	return adapt(name, f, func(in, out []param) HostFunc {
		return func(c *Call) error {
			var a A
			var b B
			var d C
			if err := errors.Join(in[0].read(c, unsafe.Pointer(&a)), in[1].read(c, unsafe.Pointer(&b)), in[2].read(c, unsafe.Pointer(&d))); err != nil {
				return err
			}
			r := f(c.Host.(H), a, b, d)
			return out[0].write(c, unsafe.Pointer(&r))
		}
	})
}

// F4 is explained at F0.
func F4[H, A, B, C, D, R any](name string, f func(H, A, B, C, D) R) Option {
	return adapt(name, f, func(in, out []param) HostFunc {
		return func(c *Call) error {
			var a A
			var b B
			var d C
			var e D
			if err := errors.Join(in[0].read(c, unsafe.Pointer(&a)), in[1].read(c, unsafe.Pointer(&b)), in[2].read(c, unsafe.Pointer(&d)),
				in[3].read(c, unsafe.Pointer(&e))); err != nil {
				return err
			}
			r := f(c.Host.(H), a, b, d, e)
			return out[0].write(c, unsafe.Pointer(&r))
		}
	})
}

// P0 is explained at F0.
func P0[H any](name string, f func(H)) Option {
	return adapt(name, f, func(_, _ []param) HostFunc {
		return func(c *Call) error { f(c.Host.(H)); return nil }
	})
}

// P1 is explained at F0.
func P1[H, A any](name string, f func(H, A)) Option {
	return adapt(name, f, func(in, _ []param) HostFunc {
		return func(c *Call) error {
			var a A
			if err := in[0].read(c, unsafe.Pointer(&a)); err != nil {
				return err
			}
			f(c.Host.(H), a)
			return nil
		}
	})
}

// P2 is explained at F0.
func P2[H, A, B any](name string, f func(H, A, B)) Option {
	return adapt(name, f, func(in, _ []param) HostFunc {
		return func(c *Call) error {
			var a A
			var b B
			if err := errors.Join(in[0].read(c, unsafe.Pointer(&a)), in[1].read(c, unsafe.Pointer(&b))); err != nil {
				return err
			}
			f(c.Host.(H), a, b)
			return nil
		}
	})
}

// P3 is explained at F0.
func P3[H, A, B, C any](name string, f func(H, A, B, C)) Option {
	return adapt(name, f, func(in, _ []param) HostFunc {
		return func(c *Call) error {
			var a A
			var b B
			var d C
			if err := errors.Join(in[0].read(c, unsafe.Pointer(&a)), in[1].read(c, unsafe.Pointer(&b)), in[2].read(c, unsafe.Pointer(&d))); err != nil {
				return err
			}
			f(c.Host.(H), a, b, d)
			return nil
		}
	})
}

// P4 is explained at F0.
func P4[H, A, B, C, D any](name string, f func(H, A, B, C, D)) Option {
	return adapt(name, f, func(in, _ []param) HostFunc {
		return func(c *Call) error {
			var a A
			var b B
			var d C
			var e D
			if err := errors.Join(in[0].read(c, unsafe.Pointer(&a)), in[1].read(c, unsafe.Pointer(&b)), in[2].read(c, unsafe.Pointer(&d)),
				in[3].read(c, unsafe.Pointer(&e))); err != nil {
				return err
			}
			f(c.Host.(H), a, b, d, e)
			return nil
		}
	})
}

// quick returns the adapter for a method with a common type, or nil.
func quick[H any](f any) *adapter {
	var o Option
	switch f := f.(type) {
	case func(H):
		o = P0("", f)
	case func(H, int):
		o = P1("", f)
	case func(H, int, int):
		o = P2("", f)
	case func(H, *Call, int) int:
		o = F2("", f)
	case func(H, *Call, int) bool:
		o = F2("", f)
	case func(H, *Call, int, int) int:
		o = F3("", f)
	case func(H, *Call, int, int) bool:
		o = F3("", f)
	case func(H) int:
		o = F0("", f)
	case func(H) bool:
		o = F0("", f)
	case func(H) float64:
		o = F0("", f)
	case func(H, int) int:
		o = F1("", f)
	case func(H, int) bool:
		o = F1("", f)
	case func(H, int) float64:
		o = F1("", f)
	case func(H, int, int) int:
		o = F2("", f)
	case func(H, int, int) bool:
		o = F2("", f)
	case func(H, int, int) float64:
		o = F2("", f)
	default:
		return nil
	}
	return collect([]Option{o}).adapters[""]
}
