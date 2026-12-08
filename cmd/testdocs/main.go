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
	"strings"
)

var (
	caseRe = regexp.MustCompile(`^([A-Za-z0-9_]+)\s*(?:—|–|-{1,2})\s*(\S.*)$`)
	whatRe = regexp.MustCompile(`^Что это и что делает\??\s*[—–-]?\s*`)
	listRe = regexp.MustCompile(`^\s*(\d+\.\s+|-\s+|•\s+)`)
)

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

func splitDoc(lines []string) (desc []string, cases [][2]string) {
	for _, l := range lines {
		if m := caseRe.FindStringSubmatch(l); m != nil {
			cases = append(cases, [2]string{m[1], strings.TrimSpace(m[2])})
		} else {
			desc = append(desc, l)
		}
	}
	return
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

	var desc []string
	if testsIdx >= 0 {
		desc, _ = splitDoc(lines[:testsIdx])
		_, cases = splitDoc(lines[testsIdx+1:])
	} else {
		desc, cases = splitDoc(lines)
	}

	if len(desc) == 0 {
		return "—", cases
	}
	return strings.Join(desc, "\n"), cases
}

func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, ".\n"); i > 0 && i < 160 {
		return s[:i+1]
	}
	if len(s) > 160 {
		if i := strings.LastIndex(s[:160], " "); i > 0 {
			return s[:i] + "…"
		}
	}
	return s
}

func renderPurpose(purpose string) string {
	if purpose == "—" {
		return "—"
	}
	lines := strings.Split(purpose, "\n")
	hasList := false
	for _, l := range lines {
		if listRe.MatchString(l) {
			hasList = true
			break
		}
	}

	render := func(ls []string) string {
		var b strings.Builder
		para := []string{}
		flush := func() {
			if len(para) > 0 {
				b.WriteString(strings.Join(para, " ") + "\n\n")
				para = para[:0]
			}
		}
		for _, l := range ls {
			if listRe.MatchString(l) {
				flush()
				b.WriteString(listRe.ReplaceAllString(l, "- ") + "\n")
			} else {
				para = append(para, strings.TrimSpace(l))
			}
		}
		flush()
		return strings.TrimRight(b.String(), "\n")
	}

	if !hasList && len(purpose) <= 200 {
		return strings.ReplaceAll(purpose, "\n", " ")
	}

	var b strings.Builder
	b.WriteString(firstSentence(lines[0]) + "\n\n")
	b.WriteString("<details>\n<summary>Подробнее</summary>\n\n")
	if len(lines) > 1 {
		b.WriteString(render(lines[1:]))
	}
	b.WriteString("\n</details>")
	return b.String()
}

func anchor(file, test string) string {
	clean := func(s string) string {
		s = strings.ToLower(s)
		s = strings.NewReplacer("/", "-", ".", "", "_", "-").Replace(s)
		return s
	}
	if test == "" {
		return "f-" + clean(file)
	}
	return "t-" + clean(file) + "-" + clean(test)
}

func main() {
	roots := os.Args[1:]
	if len(roots) == 0 {
		roots = []string{"."}
	}

	fset := token.NewFileSet()
	type row struct {
		name, purpose string
		cases         [][2]string
	}
	files := map[string][]row{}
	var order []string

	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() != "." && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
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
				files[path] = append(files[path], row{name: fn.Name.Name, purpose: purpose, cases: cases})
			}
			if len(files[path]) > 0 {
				order = append(order, path)
			}
			return nil
		})
	}
	sortStrings(order)

	var b strings.Builder

	// Оглавление: по файлам, внутри — ссылки на каждый тест
	b.WriteString("<a name=\"toc\"></a>\n")
	b.WriteString("## Содержание\n\n")
	for _, path := range order {
		rows := files[path]
		fmt.Fprintf(&b, "<details>\n<summary><a href=\"#%s\"><code>%s</code></a> — %d тестов</summary>\n\n",
			anchor(path, ""), path, len(rows))
		for _, r := range rows {
			fmt.Fprintf(&b, "- [`%s`](#%s)\n", r.name, anchor(path, r.name))
		}
		b.WriteString("\n</details>\n")
	}

	b.WriteString("\n## Назначение тестов\n")
	for _, path := range order {
		fmt.Fprintf(&b, "\n<a name=\"%s\"></a>\n### `%s`\n", anchor(path, ""), path)
		for _, r := range files[path] {
			fmt.Fprintf(&b, "\n<a name=\"%s\"></a>\n**`%s`** — %s\n",
				anchor(path, r.name), r.name, renderPurpose(r.purpose))
			if len(r.cases) > 0 {
				b.WriteString("\n| Кейс | Назначение |\n|---|---|\n")
				for _, c := range r.cases {
					fmt.Fprintf(&b, "| `%s` | %s |\n", c[0], strings.ReplaceAll(c[1], "|", "\\|"))
				}
			}
			fmt.Fprintf(&b, "\n[↑ к оглавлению](#toc)\n")
		}
	}
	os.Stdout.WriteString(b.String())
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
