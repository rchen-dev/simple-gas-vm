// Package gasvm runs scripts written in Go under a gas and memory limit that
// gives the same result on every machine.
//
// This is version 2, under development. Its API is provisional: see plan.md.
package gasvm

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

var (
	ErrOutOfGas        = errors.New("out of gas")
	ErrOutOfMemory     = errors.New("out of memory")
	ErrCallDepth       = errors.New("too many nested calls")
	ErrIndexOutOfRange = errors.New("index out of range")
	ErrDivisionByZero  = errors.New("division by zero")
	ErrNegativeShift   = errors.New("negative shift count")
	ErrNilPointer      = errors.New("nil pointer or function")
	ErrNilMap          = errors.New("assignment to an entry of a nil map")
	// ErrState means that package variables hold more than Limits.State after
	// a run.
	ErrState = errors.New("package variables hold too much")
	// ErrInternal is a bug in this package, or comes from a damaged program.
	ErrInternal = errors.New("internal error")
)

// Panic is the error of a script that calls panic.
type Panic string

func (p Panic) Error() string { return "panic: " + string(p) }

// CompileError is a problem in a script's source.
type CompileError struct {
	Pos     token.Position
	Message string
}

func (e CompileError) Error() string { return fmt.Sprintf("%s: %s", e.Pos, e.Message) }

// RunError says where a run failed. Unwrap gives the reason.
type RunError struct {
	Func string
	Line int
	Err  error
}

func (e *RunError) Error() string { return fmt.Sprintf("%s, line %d: %v", e.Func, e.Line, e.Err) }
func (e *RunError) Unwrap() error { return e.Err }

// HostFunc implements a function of a host package.
type HostFunc func(c *Call) error

// Package is a package that the host offers to scripts. Source is Go source
// that declares its constants, types and functions. Function bodies are
// ignored. A line "//gas:20" in the comment of a function sets its price,
// which is 1 otherwise.
type Package struct {
	Path   string
	Source string
	Funcs  map[string]HostFunc
}

// Env is what scripts are compiled against. It is safe for concurrent use.
type Env struct {
	files *token.FileSet
	pkgs  map[string]*types.Package
	hosts map[types.Object]int
	funcs []hostEntry
	libs  map[string]*library
}

type hostEntry struct {
	name string
	gas  int64
	run  HostFunc
	op   op // for functions that are instructions
	arg  int32
	// signature describes the parameters and results. See shape.
	signature string
}

// library is a package that is written as a script.
type library struct {
	file *ast.File
	info *types.Info
}

// sizes makes int 64 bits wide whatever machine compiles the script.
var sizes = types.SizesFor("gc", "amd64")

const goVersion = "go1.24"

// New prepares an environment. It fails if a declared function has no
// implementation, or the other way round.
func New(packages ...Package) (*Env, error) {
	e := &Env{files: token.NewFileSet(), pkgs: map[string]*types.Package{}, hosts: map[types.Object]int{}, libs: map[string]*library{}}
	mathSource, mathOps := mathPackage()
	for _, b := range []struct {
		path, source string
		ops          map[string]hostEntry
	}{
		{"gas", gasSource, map[string]hostEntry{"Left": {op: opGasLeft}, "Log": {op: opLog}}},
		{"math", mathSource, mathOps},
		{"nn", nnSource, map[string]hostEntry{"Dense": {op: opDense}}},
	} {
		if err := e.add(b.path, b.source, nil, b.ops); err != nil {
			return nil, err
		}
	}
	for _, l := range libraries {
		if err := e.addLibrary(l.path, l.source); err != nil {
			return nil, err
		}
	}
	for _, p := range packages {
		if err := e.add(p.Path, p.Source, p.Funcs, nil); err != nil {
			return nil, err
		}
	}
	return e, nil
}

func newInfo() *types.Info {
	return &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Implicits: map[ast.Node]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Scopes: map[ast.Node]*types.Scope{},
		Instances: map[*ast.Ident]types.Instance{}, FileVersions: map[*ast.File]string{},
	}
}

func (e *Env) addLibrary(path, source string) error {
	file, err := parser.ParseFile(e.files, path, source, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	info := newInfo()
	conf := types.Config{Importer: e, Sizes: sizes, GoVersion: goVersion}
	pkg, err := conf.Check(path, e.files, []*ast.File{file}, info)
	if err != nil {
		return err
	}
	e.pkgs[path], e.libs[path] = pkg, &library{file, info}
	return nil
}

func (e *Env) add(path, source string, funcs map[string]HostFunc, ops map[string]hostEntry) error {
	if e.pkgs[path] != nil {
		return fmt.Errorf("duplicate package %q", path)
	}
	file, err := parser.ParseFile(e.files, path, source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	conf := types.Config{IgnoreFuncBodies: true, Importer: e, Sizes: sizes, GoVersion: goVersion}
	pkg, err := conf.Check(path, e.files, []*ast.File{file}, nil)
	if err != nil {
		return err
	}
	found := 0
	for _, decl := range file.Decls {
		pos := e.files.Position(decl.Pos())
		if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.VAR {
			return CompileError{pos, "host packages cannot declare variables yet"}
		}
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fn.Recv != nil || fn.Type.TypeParams != nil {
			return CompileError{pos, "host packages cannot declare methods or generic functions yet"}
		}
		name := fn.Name.Name
		entry, ok := ops[name]
		if !ok {
			entry.run = funcs[name]
			if entry.run == nil {
				return CompileError{pos, fmt.Sprintf("function %s.%s has no implementation", path, name)}
			}
			found++
		}
		entry.name = path + "." + name
		if entry.gas, err = price(fn.Doc); err != nil {
			return CompileError{pos, err.Error()}
		}
		obj := pkg.Scope().Lookup(name)
		_, err := layoutOf(obj.Type().(*types.Signature).Params())
		if err == nil {
			_, err = layoutOf(obj.Type().(*types.Signature).Results())
		}
		if err == nil && !ok {
			err = canCross(obj.Type().(*types.Signature))
		}
		if err != nil {
			return CompileError{pos, err.Error()}
		}
		entry.signature = shape(obj.Type())
		e.hosts[obj] = len(e.funcs)
		e.funcs = append(e.funcs, entry)
	}
	if found != len(funcs) {
		for name := range funcs {
			if _, ok := pkg.Scope().Lookup(name).(*types.Func); !ok {
				return fmt.Errorf("package %q does not declare function %s", path, name)
			}
		}
	}
	e.pkgs[path] = pkg
	return nil
}

// canCross reports an error if a host function cannot have a signature yet.
func canCross(s *types.Signature) error {
	var ok func(t types.Type) bool
	ok = func(t types.Type) bool {
		switch t := t.Underlying().(type) {
		case *types.Basic:
			return true
		case *types.Struct:
			for i := range t.NumFields() {
				if !ok(t.Field(i).Type()) {
					return false
				}
			}
			return true
		case *types.Array:
			return ok(t.Elem())
		}
		return false
	}
	for _, list := range []*types.Tuple{s.Params(), s.Results()} {
		for i := range list.Len() {
			if t := list.At(i).Type(); !ok(t) {
				return fmt.Errorf("host functions cannot take or return %s yet", t)
			}
		}
	}
	return nil
}

func price(doc *ast.CommentGroup) (int64, error) {
	if doc != nil {
		for _, c := range doc.List {
			if s, ok := strings.CutPrefix(c.Text, "//gas:"); ok {
				n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 31)
				if err != nil {
					return 0, fmt.Errorf("invalid price %q", s)
				}
				return int64(n), nil
			}
		}
	}
	return 1, nil
}

// Import implements types.Importer.
func (e *Env) Import(path string) (*types.Package, error) {
	if p := e.pkgs[path]; p != nil {
		return p, nil
	}
	return nil, fmt.Errorf("package %q is not available in scripts", path)
}
