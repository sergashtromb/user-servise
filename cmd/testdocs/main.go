package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func main() {
	fset := token.NewFileSet()
	type row struct{ file, name, desc string }
	var rows []row

	err := filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if perr != nil {
			return nil
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Recv != nil {
				continue
			}
			desc := "—"
			if fn.Doc != nil {
				if text := strings.TrimSpace(fn.Doc.Text()); text != "" {
					desc = strings.Split(text, "\n")[0]
				}
			}
			rows = append(rows, row{file: filepath.ToSlash(path), name: fn.Name.Name, desc: desc})
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].file < rows[j].file || (rows[i].file == rows[j].file && rows[i].name < rows[j].name)
	})

	var b strings.Builder
	b.WriteString("## Назначение тестов\n\n")
	cur := ""
	for _, r := range rows {
		if r.file != cur {
			cur = r.file
			fmt.Fprintf(&b, "\n### `%s`\n\n| Тест | Назначение |\n|---|---|\n", r.file)
		}
		fmt.Fprintf(&b, "| `%s` | %s |\n", r.name, r.desc)
	}
	os.Stdout.WriteString(b.String())
}
