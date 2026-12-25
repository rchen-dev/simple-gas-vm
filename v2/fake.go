package gasvm

import (
	"context"
	"fmt"
	"go/ast"
	"go/types"
	"math"
	"reflect"
	"strings"
)

// NewFake prepares an environment for trying scripts without the game. The
// functions of the API file run their own bodies, which are written like a
// script and can keep state in variables. A function whose body only panics does
// nothing, and returns zeros. Prices are the same as in the game.
//
// Pass nil as the host of an instance. watch, if it is not nil, sees every call
// of a function of the game, such as "Attack(3) = true".
func NewFake(api string, watch func(call string), options ...Option) (*Env, error) {
	name, err := packageName(api)
	if err != nil {
		return nil, err
	}
	// The API file becomes a script of its own, which plays the game.
	inner, err := newEnv()
	if err != nil {
		return nil, err
	}
	file, err := inner.parseAPI(name, api, true)
	if err != nil {
		return nil, err
	}
	game, ids, err := inner.compile(inner.files, file)
	if err != nil {
		return nil, err
	}
	empty := map[string]bool{}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
			empty[fn.Name.Name] = onlyPanics(fn.Body)
		}
	}

	e, err := newEnv()
	if err != nil {
		return nil, err
	}
	if file, err = e.parseAPI(name, api, false); err != nil {
		return nil, err
	}
	err = e.addAPI(name, file, true, func(name string, sig *types.Signature) (HostFunc, error) {
		id := ids[name]
		if empty[name] {
			id = -1
		}
		return pretend(name, id, sig, watch), nil
	})
	if err != nil {
		return nil, err
	}
	e.entries = collect(options).entries
	e.host = &hostType{accepts: func(host any) (any, error) {
		if host != nil {
			return nil, fmt.Errorf("a script runs without a host in a fake environment")
		}
		return game.NewInstance(nil, fakeLimits)
	}}
	return e, nil
}

var fakeLimits = Limits{Gas: 1 << 40, Memory: 1 << 30}

func onlyPanics(b *ast.BlockStmt) bool {
	if len(b.List) != 1 {
		return false
	}
	x, ok := b.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := x.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := call.Fun.(*ast.Ident)
	return ok && id.Name == "panic"
}

// pretend runs function id of the instance that plays the game. Values pass
// through Go memory, so that they cost what they cost in the game.
func pretend(name string, id int, sig *types.Signature, watch func(string)) HostFunc {
	list := func(t *types.Tuple) (params []param, goTypes []reflect.Type, at layout) {
		for i := range t.Len() {
			g := goType(t.At(i).Type())
			params, goTypes = append(params, param{newCodec(g), at}), append(goTypes, g)
			at = at.plus(params[i].size)
		}
		return params, goTypes, at
	}
	in, inTypes, inSize := list(sig.Params())
	out, outTypes, outSize := list(sig.Results())
	return func(c *Call) error {
		outside := func(size layout) *Call {
			return &Call{fuel: math.MaxInt64, mem: math.MaxInt64, n: make([]uint64, size.n), p: make([]*object, size.p)}
		}
		args, results := outside(inSize), outside(outSize)
		var texts []string
		for i := range in {
			v := reflect.New(inTypes[i])
			if err := in[i].read(c, v.UnsafePointer()); err != nil {
				return err
			}
			if err := in[i].write(args, v.UnsafePointer()); err != nil {
				return err
			}
			texts = append(texts, show(v.Elem()))
		}
		if id >= 0 {
			ctx := c.Context
			if ctx == nil {
				ctx = context.Background()
			}
			if _, err := c.Host.(*Instance).run(ctx, id, args.n, args.p, output{n: results.n, p: results.p}); err != nil {
				return err
			}
		}
		line := name + "(" + strings.Join(texts, ", ") + ")"
		texts = nil
		for i := range out {
			v := reflect.New(outTypes[i])
			if err := out[i].read(results, v.UnsafePointer()); err != nil {
				return err
			}
			if err := out[i].write(c, v.UnsafePointer()); err != nil {
				return err
			}
			texts = append(texts, show(v.Elem()))
		}
		if watch != nil {
			if len(texts) > 0 {
				line += " = " + strings.Join(texts, ", ")
			}
			watch(line)
		}
		return nil
	}
}

func show(v reflect.Value) string {
	if v.Kind() == reflect.String {
		return fmt.Sprintf("%q", v.String())
	}
	return fmt.Sprint(v.Interface())
}
