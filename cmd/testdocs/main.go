package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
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
		if strings.HasPrefix(filepath.Base(path), ".") || strings.Contains(path, ".git"+string(filepath.Separator)) {
			return filepath.SkipDir // не лезем в .git, .gigacode_vsc и прочие скрытые
		}
		f, perr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if perr != nil {
			return nil
		}

		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			fnLine := fset.Position(fn.Pos()).Line

			// ближайшие группы комментариев над функцией, в пределах 8 строк
			var groups []*ast.CommentGroup
			for _, cg := range f.Comments {
				end := fset.Position(cg.End()).Line
				if end < fnLine && fnLine-end <= 8 {
					groups = append(groups, cg)
				}
			}
			sort.Slice(groups, func(i, j int) bool {
				return fset.Position(groups[i].End()).Line > fset.Position(groups[j].End()).Line
			})

			// идём от ближайшей группы вверх, пропуская декоративные разделители
			var lines []string
			prevEnd := fnLine
			for _, cg := range groups {
				end := fset.Position(cg.End()).Line
				if len(lines) > 0 && prevEnd-end > 2 {
					break
				}
				prevEnd = fset.Position(cg.Pos()).Line
				for _, c := range cg.List {
					text := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
					if decorative(text) {
						continue
					}
					lines = append(lines, text)
				}
				if len(lines) > 0 {
					break // дошли до первой осмысленной группы — достаточно
				}
			}
			if len(lines) == 0 {
				rows = append(rows, row{file: path, name: fn.Name.Name, purpose: "—"})
				continue
			}

			// SPEC-формат: описание до "Tests:", кейсы после
			specIdx, testsIdx := -1, -1
			for i, l := range lines {
				if strings.HasPrefix(l, "SPEC") && specIdx == -1 {
					specIdx = i
				}
				if strings.TrimSpace(l) == "Tests:" {
					testsIdx = i
					break
				}
			}

			purpose := "—"
			var cases []sub
			if specIdx >= 0 && testsIdx > specIdx {
				desc := make([]string, 0, testsIdx-specIdx-1)
				for _, l := range lines[specIdx+1 : testsIdx] {
					if l != "" {
						desc = append(desc, l)
					}
				}
				purpose = strings.Join(desc, " ")
				for _, l := range lines[testsIdx+1:] {
					if m := caseRe.FindStringSubmatch(l); m != nil {
						cases = append(cases, sub{name: m[1], desc: strings.TrimSpace(m[2])})
					}
				}
			} else {
				purpose = strings.Join(lines, " ")
			}

			rows = append(rows, row{file: path, name: fn.Name.Name, purpose: purpose, cases: cases})
			return nil
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].file < rows[j].file ||
			(rows[i].file == rows[j].file && rows[i].name < rows[j].name)
	})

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
