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
// ignored, but methods and variables work as in a script. A line "//gas:20" in
// the comment of a function sets its price, which is DefaultPrice otherwise.
type Package struct {
	Path   string
	Source string
	Funcs  map[string]HostFunc
}

// DefaultPrice is the gas for a call of a host function that names no price. It
// covers the time of the call itself, compared to a script's own arithmetic. A
// price in the API file replaces it, so it should cover that time as well.
const DefaultPrice = 15

// Env is what scripts are compiled against. It is safe for concurrent use.
type Env struct {
	files *token.FileSet
	pkgs  map[string]*types.Package
	hosts map[types.Object]int
	funcs []hostEntry
	libs  map[string]*library
	// host is the type of the host, if NewEnv made the environment.
	host    *hostType
	entries []required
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

// New prepares an environment from packages whose functions use Call. Most
// games want NewEnv, which takes ordinary methods.
//
// New fails if a declared function has no implementation, or the other way
// round.
func New(packages ...Package) (*Env, error) {
	e, err := newEnv()
	if err != nil {
		return nil, err
	}
	for _, p := range packages {
		if err := e.add(p.Path, p.Source, p.Funcs, nil); err != nil {
			return nil, err
		}
	}
	return e, nil
}

func newEnv() (*Env, error) {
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

// add makes a package of the host available. Functions come from funcs, or are
// instructions listed in ops.
func (e *Env) add(path, source string, funcs map[string]HostFunc, ops map[string]hostEntry) error {
	if ops != nil {
		return e.addBuiltin(path, source, ops)
	}
	file, err := e.parseAPI(path, source, false)
	if err != nil {
		return err
	}
	found := 0
	err = e.addAPI(path, file, false, func(name string, _ *types.Signature) (HostFunc, error) {
		if funcs[name] == nil {
			return nil, fmt.Errorf("function %s.%s has no implementation", path, name)
		}
		found++
		return funcs[name], nil
	})
	if err != nil {
		return err
	}
	if found != len(funcs) {
		for name := range funcs {
			if _, ok := e.pkgs[path].Scope().Lookup(name).(*types.Func); !ok {
				return fmt.Errorf("package %q does not declare function %s", path, name)
			}
		}
	}
	return nil
}

func (e *Env) addBuiltin(path, source string, ops map[string]hostEntry) error {
	file, err := parser.ParseFile(e.files, path, source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	conf := types.Config{IgnoreFuncBodies: true, Importer: e, Sizes: sizes, GoVersion: goVersion}
	pkg, err := conf.Check(path, e.files, []*ast.File{file}, nil)
	if err != nil {
		return err
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			entry := ops[fn.Name.Name]
			entry.name = path + "." + fn.Name.Name
			if entry.gas, err = price(fn.Doc); err != nil {
				return err
			}
			e.hosts[pkg.Scope().Lookup(fn.Name.Name)] = len(e.funcs)
			e.funcs = append(e.funcs, entry)
		}
	}
	e.pkgs[path] = pkg
	return nil
}

// parseAPI reads the source of a host package. The bodies of its functions are
// replaced, unless they are wanted.
func (e *Env) parseAPI(path, source string, bodies bool) (*ast.File, error) {
	if e.pkgs[path] != nil {
		return nil, fmt.Errorf("duplicate package %q", path)
	}
	file, err := parser.ParseFile(e.files, path+".go", source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if fn.Name.Name == "init" {
			return nil, CompileError{e.files.Position(fn.Pos()), "host packages cannot have init functions"}
		}
		if fn.Body == nil || !bodies {
			at := fn.Type.End()
			fn.Body = &ast.BlockStmt{Lbrace: at, Rbrace: at, List: []ast.Stmt{&ast.ExprStmt{X: &ast.CallExpr{
				Fun: &ast.Ident{NamePos: at, Name: "panic"}, Lparen: at, Rparen: at,
				Args: []ast.Expr{&ast.BasicLit{ValuePos: at, Kind: token.STRING, Value: `"host"`}},
			}}}}
		}
	}
	return file, nil
}

// addAPI checks a host package and finds the implementations of its functions.
// typed says that they can take and return slices.
func (e *Env) addAPI(path string, file *ast.File, typed bool, find func(name string, sig *types.Signature) (HostFunc, error)) error {
	// Compiling the package as a script checks everything in it.
	if _, _, err := e.compile(e.files, file); err != nil {
		return err
	}
	info := newInfo()
	conf := types.Config{Importer: e, Sizes: sizes, GoVersion: goVersion}
	pkg, err := conf.Check(path, e.files, []*ast.File{file}, info)
	if err != nil {
		return err
	}
	var problems []error
	code := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			g := decl.(*ast.GenDecl)
			code = code || g.Tok == token.VAR
			continue
		}
		if fn.Recv != nil {
			code = true
			continue
		}
		fail := func(err error) {
			problems = append(problems, CompileError{e.files.Position(decl.Pos()), err.Error()})
		}
		sig := info.Defs[fn.Name].Type().(*types.Signature)
		if err := canCross(sig, typed); err != nil {
			fail(err)
			continue
		}
		run, err := find(fn.Name.Name, sig)
		if err != nil {
			fail(err)
			continue
		}
		entry := hostEntry{name: path + "." + fn.Name.Name, run: run, signature: shape(sig)}
		if entry.gas, err = price(fn.Doc); err != nil {
			fail(err)
			continue
		}
		e.hosts[info.Defs[fn.Name]] = len(e.funcs)
		e.funcs = append(e.funcs, entry)
	}
	if len(problems) > 0 {
		return errors.Join(problems...)
	}
	if code {
		e.libs[path] = &library{file, info}
	}
	e.pkgs[path] = pkg
	return nil
}

// canCross reports an error if a host function cannot have a signature. Slices
// can only cross if the host function has Go types.
func canCross(s *types.Signature, typed bool) error {
	inside := map[types.Type]bool{}
	var problem func(t types.Type) string
	problem = func(t types.Type) string {
		if inside[t] {
			return "contains itself"
		}
		inside[t] = true
		defer delete(inside, t)
		switch t := t.Underlying().(type) {
		case *types.Basic:
			return ""
		case *types.Struct:
			for i := range t.NumFields() {
				if p := problem(t.Field(i).Type()); p != "" {
					return p
				}
			}
			return ""
		case *types.Array:
			return problem(t.Elem())
		case *types.Slice:
			if typed {
				return problem(t.Elem())
			}
			return "needs an environment made by NewEnv"
		}
		return "is or contains a map, pointer or function"
	}
	for _, list := range []*types.Tuple{s.Params(), s.Results()} {
		for i := range list.Len() {
			if t := list.At(i).Type(); problem(t) != "" {
				return fmt.Errorf("%s cannot be passed between script and game: it %s", types.TypeString(t, noPackage), problem(t))
			}
		}
	}
	return nil
}

func noPackage(*types.Package) string { return "" }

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
	return DefaultPrice, nil
}

// Import implements types.Importer.
func (e *Env) Import(path string) (*types.Package, error) {
	if p := e.pkgs[path]; p != nil {
		return p, nil
	}
	return nil, fmt.Errorf("package %q is not available in scripts", path)
}
