package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var caseRe = regexp.MustCompile(`^([A-Za-z0-9_]+)\s+-\s+(.+)$`)

func decorative(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	for _, r := range s {
		if r != '=' && r != '-' && r != ' ' {
			return false
		}
	}
	return true
}

func main() {
	fset := token.NewFileSet()

	type sub struct{ name, desc string }
	type row struct {
		file, name, purpose string
		cases               []sub
	}
	var rows []row

	err := filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if strings.HasPrefix(filepath.Base(path), ".") {
			return filepath.SkipDir
		}
		f, perr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if perr != nil {
			return nil
		}

		// зона комментариев «свой блок» — от конца предыдущей декларации до текущей функции
		prevEnd := fset.Position(f.Package).Line

		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			fnLine := fset.Position(fn.Pos()).Line

			// f.Comments упорядочен по позиции — собираем только строки внутри зоны
			var lines []string
			for _, cg := range f.Comments {
				start := fset.Position(cg.Pos()).Line
				end := fset.Position(cg.End()).Line
				if start <= prevEnd || end >= fnLine {
					continue
				}
				for _, c := range cg.List {
					text := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
					if !decorative(text) {
						lines = append(lines, text)
					}
				}
			}

			purpose := "—"
			var cases []sub

			testsIdx := -1
			for i, l := range lines {
				if strings.TrimSpace(l) == "Tests:" {
					testsIdx = i
					break
				}
			}

			if testsIdx >= 0 {
				// описание до "Tests:", кейсы после
				var desc []string
				for _, l := range lines[:testsIdx] {
					if strings.HasPrefix(l, "SPEC") {
						continue // имя теста и так в соседней колонке
					}
					if l != "" {
						desc = append(desc, l)
					}
				}
				if len(desc) > 0 {
					purpose = strings.Join(desc, " ")
				}
				for _, l := range lines[testsIdx+1:] {
					if m := caseRe.FindStringSubmatch(l); m != nil {
						cases = append(cases, sub{name: m[1], desc: strings.TrimSpace(m[2])})
					}
				}
			} else if len(lines) > 0 {
				// не табличный тест: весь блок — назначение
				var desc []string
				for _, l := range lines {
					if !strings.HasPrefix(l, "SPEC") && l != "" {
						desc = append(desc, l)
					}
				}
				if len(desc) > 0 {
					purpose = strings.Join(desc, " ")
				}
			}

			rows = append(rows, row{file: path, name: fn.Name.Name, purpose: purpose, cases: cases})
			prevEnd = fset.Position(fn.End()).Line
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	var b strings.Builder
	b.WriteString("## Назначение тестов\n")
	cur := ""
	for _, r := range rows {
		if r.file != cur {
			cur = r.file
			fmt.Fprintf(&b, "\n### `%s`\n", r.file)
		}
		fmt.Fprintf(&b, "\n**`%s`** — %s\n", r.name, r.purpose)
		if len(r.cases) > 0 {
			b.WriteString("\n| Кейс | Назначение |\n|---|---|\n")
			for _, c := range r.cases {
				desc := strings.ReplaceAll(c.desc, "|", "\\|")
				fmt.Fprintf(&b, "| `%s` | %s |\n", c.name, desc)
			}
		}
	}
	os.Stdout.WriteString(b.String())
}
