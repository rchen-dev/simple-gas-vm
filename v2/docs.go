package gasvm

import (
	_ "embed"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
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
//
// A comment that starts with "# Title" and stands on its own, with an empty line
// after it, begins a section of the page. The rest of the comment introduces it.
func Reference(api string) (string, error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "api.go", api, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	var s strings.Builder
	fmt.Fprintf(&s, "# Package %s\n", file.Name.Name)
	if text := file.Doc.Text(); text != "" {
		s.WriteString("\n" + headingLine.ReplaceAllString(text, "#$0"))
	}
	fmt.Fprintf(&s, "\nImport it with `import %q`. Each function names its price, and slices cost 1 gas more for every 8 values in them.\n", file.Name.Name)

	sections := []*section{{}}
	comments := file.Comments
	for _, decl := range file.Decls {
		for len(comments) > 0 && comments[0].Pos() < decl.End() {
			if g := comments[0]; g != file.Doc && g.End() < start(decl) {
				sections = begin(sections, g)
			}
			comments = comments[1:]
		}
		last := sections[len(sections)-1]
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if !d.Name.IsExported() || d.Recv != nil && !ast.IsExported(receiver(d)) {
				continue
			}
			line, err := describe(files, d)
			if err != nil {
				return "", err
			}
			if d.Recv != nil {
				last.add(line, true)
			} else {
				last.functions = append(last.functions, line)
			}
		case *ast.GenDecl:
			if d.Tok == token.IMPORT || !exports(d) {
				continue
			}
			n := *d
			n.Doc = nil
			var code strings.Builder
			config := printer.Config{Mode: printer.UseSpaces | printer.TabIndent, Tabwidth: 4}
			if err := config.Fprint(&code, files, &printer.CommentedNode{Node: &n, Comments: file.Comments}); err != nil {
				return "", err
			}
			text := "```go\n" + code.String() + "\n```\n"
			if doc := d.Doc.Text(); doc != "" {
				text = doc + "\n" + text
			}
			last.add(text, false)
		}
	}
	for _, x := range sections {
		x.write(&s)
	}
	return s.String(), nil
}

var headingLine = regexp.MustCompile(`(?m)^#+ `)

// section is a part of the page that Reference makes.
type section struct {
	title, intro string
	functions    []string // a line for each, or more if the comment is long
	others       []string // blocks of types, constants, variables and methods
	inList       bool     // others ends with a method
}

// add appends to the others. Methods that follow each other make a list.
func (x *section) add(text string, method bool) {
	if n := len(x.others); method && x.inList {
		x.others[n-1] += text
	} else {
		x.others = append(x.others, text)
	}
	x.inList = method
}

func (x *section) write(s *strings.Builder) {
	if len(x.functions)+len(x.others) == 0 {
		return
	}
	title := func(t string) { s.WriteString("\n## " + t + "\n") }
	if x.title != "" {
		title(x.title)
		if x.intro != "" {
			s.WriteString("\n" + x.intro + "\n")
		}
	}
	if len(x.functions) > 0 {
		if x.title == "" {
			title("Functions")
		}
		s.WriteString("\n" + strings.TrimRight(strings.Join(x.functions, ""), "\n") + "\n")
	}
	if len(x.others) > 0 {
		if x.title == "" {
			title("Types, constants and variables")
		}
		s.WriteString("\n" + strings.Join(x.others, "\n"))
	}
}

// begin starts a section if a comment is a heading.
func begin(sections []*section, g *ast.CommentGroup) []*section {
	first, rest, _ := strings.Cut(g.Text(), "\n")
	title, ok := strings.CutPrefix(first, "# ")
	if !ok {
		return sections
	}
	return append(sections, &section{title: strings.TrimSpace(title), intro: strings.TrimSpace(rest)})
}

// start is where a declaration begins, with its comment.
func start(decl ast.Decl) token.Pos {
	var doc *ast.CommentGroup
	switch d := decl.(type) {
	case *ast.FuncDecl:
		doc = d.Doc
	case *ast.GenDecl:
		doc = d.Doc
	}
	if doc != nil {
		return doc.Pos()
	}
	return decl.Pos()
}

// describe makes an entry of a list for a function or method, such as
//
//   - `HP(id int) int` (5 gas): Returns the health of a unit.
func describe(files *token.FileSet, d *ast.FuncDecl) (string, error) {
	var code strings.Builder
	if err := printer.Fprint(&code, files, &ast.FuncDecl{Recv: d.Recv, Name: d.Name, Type: d.Type}); err != nil {
		return "", err
	}
	line := "- `" + strings.TrimPrefix(strings.Join(strings.Fields(code.String()), " "), "func ") + "`"
	if d.Recv == nil {
		gas, err := price(d.Doc)
		if err != nil {
			return "", CompileError{files.Position(d.Pos()), err.Error()}
		}
		line += fmt.Sprintf(" (%d gas)", gas)
	}
	first, rest, _ := strings.Cut(strings.TrimSpace(d.Doc.Text()), "\n\n")
	// Go wants comments to start with the name, which is there already.
	if after, ok := strings.CutPrefix(first, d.Name.Name); ok && strings.HasPrefix(strings.TrimPrefix(after, ":"), " ") {
		first = strings.TrimSpace(strings.TrimPrefix(after, ":"))
		r, size := utf8.DecodeRuneInString(first)
		first = string(unicode.ToUpper(r)) + first[size:]
	}
	if first != "" {
		line += ": " + strings.Join(strings.Fields(first), " ")
	}
	line += "\n"
	if rest != "" {
		line += "\n"
		for _, l := range strings.Split(rest, "\n") {
			if l != "" {
				line += "  " + strings.ReplaceAll(l, "\t", "    ")
			}
			line += "\n"
		}
		line += "\n"
	}
	return line, nil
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
