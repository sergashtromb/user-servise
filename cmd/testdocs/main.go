package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// кейс: "имя — описание" (дефис, em dash, en dash)
var caseRe = regexp.MustCompile(`^([A-Za-z0-9_]+)\s*(?:—|–|-{1,2})\s*(\S.*)$`)
var whatRe = regexp.MustCompile(`^Что это и что делает\??\s*[—–-]?\s*`)

func decorative(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	for _, r := range s {
		if r != '=' && r != '-' && r != '—' && r != ' ' {
			return false
		}
	}
	return true
}

func cleanLine(t string) string {
	switch {
	case strings.HasPrefix(t, "//"):
		t = strings.TrimPrefix(t, "//")
	case strings.HasPrefix(t, "/*"):
		t = strings.TrimSuffix(strings.TrimPrefix(t, "/*"), "*/")
	}
	t = strings.TrimSpace(t)
	if t == "SPEC" || strings.HasPrefix(t, "SPEC ") {
		return ""
	}
	return whatRe.ReplaceAllString(t, "")
}

func parseDoc(doc *ast.CommentGroup) (purpose string, cases [][2]string) {
	if doc == nil {
		return "—", nil
	}
	var lines []string
	for _, c := range doc.List {
		t := cleanLine(c.Text)
		if t != "" && !decorative(t) {
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 {
		return "—", nil
	}

	testsIdx := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == "Tests:" {
			testsIdx = i
			break
		}
	}

	split := func(source []string) (string, [][2]string) {
		var desc []string
		var cs [][2]string
		for _, l := range source {
			if m := caseRe.FindStringSubmatch(l); m != nil {
				cs = append(cs, [2]string{m[1], strings.TrimSpace(m[2])})
			} else {
				desc = append(desc, l)
			}
		}
		p := "—"
		if len(desc) > 0 {
			p = strings.Join(desc, " ")
		}
		return p, cs
	}

	if testsIdx >= 0 {
		p, _ := split(lines[:testsIdx])
		_, cs := split(lines[testsIdx+1:])
		return p, cs
	}
	// маркера "Tests:" нет — эвристика: строки вида "имя — описание" это кейсы
	return split(lines)
}

func main() {
	roots := os.Args[1:]
	if len(roots) == 0 {
		roots = []string{"."}
	}

	fset := token.NewFileSet()
	type row struct {
		file, name, purpose string
		cases               [][2]string
	}
	var rows []row

	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() != "." && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir // .git, .gigacode_vsc и прочие скрытые
				}
				return nil
			}
			if !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, perr := parser.ParseFile(fset, path, nil, parser.ParseComments)
			if perr != nil {
				return nil
			}
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") {
					continue
				}
				purpose, cases := parseDoc(fn.Doc)
				rows = append(rows, row{file: path, name: fn.Name.Name, purpose: purpose, cases: cases})
			}
			return nil
		})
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
				desc := strings.ReplaceAll(c[1], "|", "\\|")
				fmt.Fprintf(&b, "| `%s` | %s |\n", c[0], desc)
			}
		}
	}
	os.Stdout.WriteString(b.String())
}
