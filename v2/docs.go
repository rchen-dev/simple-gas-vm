package gasvm

import (
	_ "embed"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"slices"
	"strings"
)

// Language is a page in Markdown that tells script authors, people or AI, what
// differs from Go. Together with Reference, it is all they need.
//
//go:embed LANGUAGE.md
var Language string

func packageName(api string) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "api.go", api, parser.PackageClauseOnly)
	if err != nil {
		return "", err
	}
	return file.Name.Name, nil
}

// Reference turns an API file into a page in Markdown with all exported names
// and the price of each function.
func Reference(api string) (string, error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "api.go", api, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	var s strings.Builder
	doc := func(groups ...*ast.CommentGroup) {
		for _, g := range groups {
			if text := g.Text(); text != "" { // without lines such as //gas:5
				s.WriteString("\n" + text)
			}
		}
	}
	code := func(n ast.Node) error {
		s.WriteString("\n```go\n")
		config := printer.Config{Mode: printer.UseSpaces | printer.TabIndent, Tabwidth: 4}
		if err := config.Fprint(&s, files, &printer.CommentedNode{Node: n, Comments: file.Comments}); err != nil {
			return err
		}
		s.WriteString("\n```\n")
		return nil
	}
	fmt.Fprintf(&s, "# Package %s\n", file.Name.Name)
	doc(file.Doc)
	fmt.Fprintf(&s, "\nImport it with `import %q`. Each function names its price, and slices cost 1 gas more for every 8 values in them.\n", file.Name.Name)

	var functions, others []ast.Decl
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if !d.Name.IsExported() || d.Recv != nil && !ast.IsExported(receiver(d)) {
				continue
			}
			if d.Recv != nil {
				others = append(others, d)
			} else {
				functions = append(functions, d)
			}
		case *ast.GenDecl:
			if d.Tok != token.IMPORT && exports(d) {
				others = append(others, d)
			}
		}
	}
	heading := func(title string, any bool) {
		if any {
			fmt.Fprintf(&s, "\n## %s\n", title)
		}
	}
	heading("Functions", len(functions) > 0)
	for _, decl := range functions {
		d := decl.(*ast.FuncDecl)
		gas, err := price(d.Doc)
		if err != nil {
			return "", CompileError{files.Position(d.Pos()), err.Error()}
		}
		fmt.Fprintf(&s, "\n### %s: %d gas\n", d.Name.Name, gas)
		if err := code(&ast.FuncDecl{Name: d.Name, Type: d.Type}); err != nil {
			return "", err
		}
		doc(d.Doc)
	}
	heading("Types, constants and variables", len(others) > 0)
	for _, decl := range others {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if err := code(&ast.FuncDecl{Recv: d.Recv, Name: d.Name, Type: d.Type}); err != nil {
				return "", err
			}
			doc(d.Doc)
		case *ast.GenDecl:
			n := *d
			n.Doc = nil
			if err := code(&n); err != nil {
				return "", err
			}
			doc(d.Doc)
		}
	}
	return s.String(), nil
}

// receiver is the name of the type that a method belongs to.
func receiver(d *ast.FuncDecl) string {
	t := d.Recv.List[0].Type
	if p, ok := t.(*ast.StarExpr); ok {
		t = p.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func exports(d *ast.GenDecl) bool {
	return slices.ContainsFunc(d.Specs, func(s ast.Spec) bool {
		switch s := s.(type) {
		case *ast.TypeSpec:
			return s.Name.IsExported()
		case *ast.ValueSpec:
			return slices.ContainsFunc(s.Names, (*ast.Ident).IsExported)
		}
		return false
	})
}

// EditorFiles returns files, by path, to put next to scripts. With them, any
// editor for Go completes names and shows errors. Scripts belong in the same
// folder as go.mod.
func EditorFiles(api string) (map[string]string, error) {
	name, err := packageName(api)
	if err != nil {
		return nil, err
	}
	mod := editorMark + "module bot\n\ngo 1.24\n"
	files := map[string]string{}
	for _, p := range []struct{ name, source string }{{name, api}, {"gas", gasSource}, {"nn", nnSource}} {
		source, err := withBodies(p.source)
		if err != nil {
			return nil, err
		}
		dir := ".gasvm/" + p.name
		files[dir+"/"+p.name+".go"] = source
		files[dir+"/go.mod"] = "module " + p.name + "\n\ngo 1.24\n"
		mod += fmt.Sprintf("\nrequire %s v0.0.0\n\nreplace %s => ./%s\n", p.name, p.name, dir)
	}
	files["go.mod"] = mod
	return files, nil
}

const editorMark = "// Written by gasvm, for editors. The game does not use this file.\n\n"

// withBodies gives functions without a body one, because Go insists.
func withBodies(source string) (string, error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "api.go", source, parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	for _, decl := range slices.Backward(file.Decls) {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body == nil {
			at := files.Position(fn.End()).Offset
			source = source[:at] + ` { panic("host") }` + source[at:]
		}
	}
	return source, nil
}
