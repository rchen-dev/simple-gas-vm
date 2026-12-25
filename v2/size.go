package gasvm

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// Limits of the compiler. Go's own libraries trust their input, so a short
// script could keep them busy for hours or make them use all memory. Everything
// here is checked before the step that it protects.
const (
	maxSource = 1 << 20
	// maxNesting is how deep the syntax may be nested.
	maxNesting = 1000
	// maxText is how many bytes all sums of constant strings may have together.
	maxText = 16 << 20
	// maxJoins limits the work of go/ssa, which looks at every place where
	// control flow joins once for each variable.
	maxJoins = 50_000_000
	// maxLiveness limits the tables that say which values are in use where, in
	// bits.
	maxLiveness = 1 << 30
	// maxCode limits the instructions and other parts of the compiled program.
	// The compiler goes over each function twice, and both times count.
	maxCode = 1 << 22
)

// checkSize rejects scripts that would take too long to compile. It runs right
// after the parser, so names have no meaning yet: if several constants share a
// name, the longest counts.
func (e *Env) checkSize(file *ast.File) (pos token.Pos, message string) {
	depth := 0
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			depth--
			return true
		}
		depth++
		if depth > maxNesting && message == "" {
			pos, message = n.Pos(), "code is nested too deeply"
		}
		if message != "" {
			depth--
			return false
		}
		return true
	})
	if message != "" {
		return pos, message
	}
	if pos := e.checkText(file); pos.IsValid() {
		return pos, "constant strings are too long"
	}
	work := 0
	for _, decl := range file.Decls {
		if work += joins(decl); work > maxJoins {
			return decl.Pos(), "function has too many variables and branches"
		}
	}
	return token.NoPos, ""
}

// checkText returns the position where the sums of constant strings become too
// long.
func (e *Env) checkText(file *ast.File) token.Pos {
	values := map[string][]ast.Expr{}
	type repeated struct {
		pos    token.Pos
		values []ast.Expr
	}
	var repeats []repeated
	ast.Inspect(file, func(n ast.Node) bool {
		if g, ok := n.(*ast.GenDecl); ok && g.Tok == token.CONST {
			var last []ast.Expr
			for _, spec := range g.Specs {
				s := spec.(*ast.ValueSpec)
				if len(s.Values) > 0 {
					last = s.Values
				} else { // a constant without a value repeats the one above
					repeats = append(repeats, repeated{s.Pos(), last})
				}
				for i, name := range s.Names {
					if i < len(last) {
						values[name.Name] = append(values[name.Name], last[i])
					}
				}
			}
		}
		return true
	})
	lengths := map[string]int{}
	var length func(x ast.Expr) int
	length = func(x ast.Expr) int {
		switch x := x.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				return len(x.Value)
			}
		case *ast.ParenExpr:
			return length(x.X)
		case *ast.CallExpr: // may be a conversion
			if len(x.Args) == 1 {
				return length(x.Args[0])
			}
		case *ast.BinaryExpr:
			if x.Op == token.ADD {
				return min(length(x.X)+length(x.Y), maxText+1)
			}
		case *ast.SelectorExpr:
			n := 0
			for _, p := range e.pkgs {
				if c, ok := p.Scope().Lookup(x.Sel.Name).(*types.Const); ok && c.Val().Kind() == constant.String {
					n = max(n, len(constant.StringVal(c.Val())))
				}
			}
			return n
		case *ast.Ident:
			n, seen := lengths[x.Name]
			if !seen {
				lengths[x.Name] = 0 // for constants that refer to themselves
				for _, v := range values[x.Name] {
					n = max(n, length(v))
				}
				lengths[x.Name] = n
			}
			return n
		}
		return 0
	}
	total := 0
	var tooLong token.Pos
	add := func(x ast.Expr, pos token.Pos) {
		if total += length(x); total > maxText && !tooLong.IsValid() {
			tooLong = pos
		}
	}
	for _, r := range repeats {
		for _, v := range r.values {
			add(v, r.pos)
		}
	}
	// Only whole sums are ever put together, not the parts of one.
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		b, ok := n.(*ast.BinaryExpr)
		if !ok || b.Op != token.ADD {
			return true
		}
		add(b, b.Pos())
		for ok && b.Op == token.ADD {
			// The right side may hold calls with sums of their own.
			if inner, isSum := ast.Unparen(b.Y).(*ast.BinaryExpr); !isSum || inner.Op != token.ADD {
				ast.Inspect(b.Y, visit)
			}
			left := ast.Unparen(b.X)
			if b, ok = left.(*ast.BinaryExpr); !ok || b.Op != token.ADD {
				ast.Inspect(left, visit)
				break
			}
		}
		return false
	}
	ast.Inspect(file, visit)
	return tooLong
}

// joins estimates the work for the control flow of a declaration.
func joins(decl ast.Decl) int {
	branches, variables := 1, 0
	names := func(list []ast.Expr) {
		for _, x := range list {
			if _, ok := x.(*ast.Ident); ok {
				variables++
			}
		}
	}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.IfStmt, *ast.ForStmt, *ast.LabeledStmt, *ast.BranchStmt, *ast.ReturnStmt:
			branches++
		case *ast.RangeStmt:
			branches++
			variables += 3
		case *ast.CaseClause:
			branches += 1 + len(n.List)
		case *ast.BinaryExpr:
			if n.Op == token.LAND || n.Op == token.LOR {
				branches++
			}
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				names(n.Lhs)
			}
		case *ast.ValueSpec:
			variables += len(n.Names)
		case *ast.Field:
			variables += len(n.Names)
		}
		return true
	})
	if _, isFunc := decl.(*ast.FuncDecl); !isFunc && branches == 1 {
		return 0
	}
	if branches > maxJoins || variables > maxJoins/10 {
		return maxJoins + 1
	}
	return branches * (branches + 10*variables)
}

// checkLiveness limits the work of the placer.
func (c *compiler) checkLiveness(fn *ssa.Function) {
	values := len(fn.Params) + len(fn.FreeVars)
	for _, b := range fn.Blocks {
		values += len(b.Instrs)
	}
	if c.liveness += len(fn.Blocks) * values; c.liveness > maxLiveness {
		c.fail(fn.Pos(), "function has too many variables and branches")
	}
}
