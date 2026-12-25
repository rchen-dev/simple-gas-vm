package gasvm

import (
	"go/ast"
	"go/token"
)

// check rejects the parts of Go that scripts do not have. It runs before the
// type checker, so that a script gets one clear message.
func check(file *ast.File) (pos token.Pos, message string) {
	no := func(n ast.Node, m string) bool {
		if message == "" {
			pos, message = n.Pos(), m
		}
		return false
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if message != "" {
			return false
		}
		switch n := n.(type) {
		case *ast.FuncDecl:
			if n.Type.TypeParams != nil {
				return no(n, "scripts cannot declare generic functions")
			}
			if n.Body == nil {
				return no(n, "function has no body")
			}
		case *ast.TypeSpec:
			if n.TypeParams != nil {
				return no(n, "scripts cannot declare generic types")
			}
		case *ast.GoStmt:
			return no(n, "go is not available in scripts")
		case *ast.DeferStmt:
			return no(n, "defer is not available in scripts; use plain code")
		case *ast.SelectStmt:
			return no(n, "select is not available in scripts")
		case *ast.ChanType, *ast.SendStmt:
			return no(n, "channels are not available in scripts")
		case *ast.TypeSwitchStmt, *ast.TypeAssertExpr:
			return no(n, "type switches and type assertions are not available in scripts")
		case *ast.InterfaceType:
			return no(n, "interfaces are not available in scripts; use named types and switch")
		case *ast.MapType:
			return no(n, "maps are not supported yet")
		case *ast.FuncLit:
			return no(n, "function literals are not supported yet")
		case *ast.Ident:
			if n.Name == "recover" {
				return no(n, "recover is not available in scripts")
			}
		}
		return true
	})
	return pos, message
}

// maxTypeParts is how many types one type may contain, counting repeats.
const maxTypeParts = 10_000

// checkTypes rejects types that contain too many others. The type checker
// walks through all of them, so a few lines of nested structs could keep it
// busy for years. Names are looked up without scopes: if several types share a
// name, the largest counts.
func checkTypes(file *ast.File) (pos token.Pos, message string) {
	specs := map[string][]*ast.TypeSpec{}
	ast.Inspect(file, func(n ast.Node) bool {
		if s, ok := n.(*ast.TypeSpec); ok {
			specs[s.Name.Name] = append(specs[s.Name.Name], s)
		}
		return true
	})
	parts := map[string]int{}
	var named func(name string) int
	var count func(e ast.Expr) int
	count = func(e ast.Expr) int {
		n := 1
		switch e := e.(type) {
		case *ast.Ident:
			n += named(e.Name)
		case *ast.ParenExpr:
			n += count(e.X)
		case *ast.StarExpr:
			n += count(e.X)
		case *ast.ArrayType:
			n += count(e.Elt)
		case *ast.FuncType:
			for _, list := range []*ast.FieldList{e.Params, e.Results} {
				if list != nil {
					for _, f := range list.List {
						n = min(n+count(f.Type)*max(1, len(f.Names)), maxTypeParts+1)
					}
				}
			}
		case *ast.StructType:
			for _, f := range e.Fields.List {
				n = min(n+count(f.Type)*max(1, len(f.Names)), maxTypeParts+1)
			}
		}
		return min(n, maxTypeParts+1)
	}
	named = func(name string) int {
		n, seen := parts[name]
		if !seen {
			parts[name] = 0 // for types that contain themselves
			for _, s := range specs[name] {
				n = max(n, count(s.Type))
			}
			parts[name] = n
		}
		return n
	}
	for name, list := range specs {
		if named(name) > maxTypeParts && (!pos.IsValid() || list[0].Pos() < pos) {
			pos, message = list[0].Pos(), "type "+name+" contains too many other types"
		}
	}
	return pos, message
}
