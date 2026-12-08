package main

import (
	"encoding/xml"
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

var (
	caseRe    = regexp.MustCompile(`^([A-Za-z0-9_]+)\s*(?:—|–|-{1,2})\s*(\S.*)$`)
	whatRe    = regexp.MustCompile(`^Что это и что делает\??\s*[—–-]?\s*`)
	listRe    = regexp.MustCompile(`^\s*(\d+\.\s+|-\s+|•\s+)`)
	sentEndRe = regexp.MustCompile(`[.!?](\s|$)`)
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

func groupHasContent(cg *ast.CommentGroup) bool {
	if cg == nil {
		return false
	}
	for _, c := range cg.List {
		t := cleanLine(c.Text)
		if t != "" && !decorative(t) {
			return true
		}
	}
	return false
}

func docLines(cgs ...*ast.CommentGroup) []string {
	var lines []string
	for _, cg := range cgs {
		if cg == nil {
			continue
		}
		for _, c := range cg.List {
			t := cleanLine(c.Text)
			if t != "" && !decorative(t) {
				lines = append(lines, t)
			}
		}
	}
	return lines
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

func parseLines(lines []string) (string, [][2]string) {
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
	var cases [][2]string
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
	if len(s) <= 160 {
		return s
	}
	if m := sentEndRe.FindStringIndex(s[40:]); m != nil {
		return strings.TrimSpace(s[:40+m[0]+1])
	}
	if i := strings.LastIndex(s[:160], " "); i > 0 {
		return s[:i] + "…"
	}
	return s[:160] + "…"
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
		return strings.NewReplacer("/", "-", ".", "", "_", "-").Replace(s)
	}
	if test == "" {
		return "f-" + clean(file)
	}
	return "t-" + clean(file) + "-" + clean(test)
}

// --- junit: упавшие тесты ---

type junitFailure struct {
	Message string `xml:"message,attr"`
	Body    string `xml:",chardata"`
}
type junitCase struct {
	Name     string         `xml:"name,attr"`
	Failures []junitFailure `xml:"failure"`
}
type junitSuite struct {
	Name  string      `xml:"name,attr"`
	Cases []junitCase `xml:"testcase"`
}
type junitSuites struct {
	Suites []junitSuite `xml:"testsuite"`
}

func loadFailures(path string) []junitCase {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	pick := func(cases []junitCase, out *[]junitCase) {
		for _, c := range cases {
			if len(c.Failures) > 0 {
				*out = append(*out, c)
			}
		}
	}
	var ws junitSuites
	if err := xml.Unmarshal(data, &ws); err == nil && len(ws.Suites) > 0 {
		var out []junitCase
		for _, s := range ws.Suites {
			pick(s.Cases, &out)
		}
		return out
	}
	var s junitSuite
	if err := xml.Unmarshal(data, &s); err == nil {
		var out []junitCase
		pick(s.Cases, &out)
		return out
	}
	return nil
}

func clip(s string, maxLines, maxChars int) string {
	s = strings.TrimRight(s, "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], "…")
	}
	out := strings.Join(lines, "\n")
	if len(out) > maxChars {
		out = out[:maxChars] + "\n…"
	}
	return out
}

func firstNonEmptyLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			return t
		}
	}
	return ""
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

			prevEnd := fset.Position(f.Package).Line
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok &&
					fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
					fnLine := fset.Position(fn.Pos()).Line

					var lines []string
					if groupHasContent(fn.Doc) {
						// основной путь: док-function примыкает к func
						lines = docLines(fn.Doc)
					} else {
						// фолбэк: ближайшая осмысленная группа над func,
						// в зоне между предыдущей декларацией и этой функцией
						var nearest *ast.CommentGroup
						for _, cg := range f.Comments {
							start := fset.Position(cg.Pos()).Line
							end := fset.Position(cg.End()).Line
							if start > prevEnd && end < fnLine && groupHasContent(cg) {
								nearest = cg // f.Comments упорядочен — последняя = ближайшая
							}
						}
						lines = docLines(nearest)
					}

					purpose, cases := parseLines(lines)
					files[path] = append(files[path],
						row{name: fn.Name.Name, purpose: purpose, cases: cases})
				}
				if end := decl.End(); end.IsValid() {
					if l := fset.Position(end).Line; l > prevEnd {
						prevEnd = l
					}
				}
			}
			if len(files[path]) > 0 {
				order = append(order, path)
			}
			return nil
		})
	}
	sort.Strings(order)

	// индекс имя_теста -> якорь (для ссылок из секции падений)
	anchorIndex := map[string]string{}
	for _, path := range order {
		for _, r := range files[path] {
			if _, ok := anchorIndex[r.name]; !ok {
				anchorIndex[r.name] = anchor(path, r.name)
			}
		}
	}

	var b strings.Builder

	// 1. Упавшие тесты — в самое начало, с ошибками
	if failed := loadFailures("junit.xml"); len(failed) > 0 {
		b.WriteString("## 🔴 Упавшие тесты\n\n")
		for _, c := range failed {
			base := c.Name
			if i := strings.Index(base, "/"); i >= 0 {
				base = base[:i]
			}
			if a, ok := anchorIndex[base]; ok {
				fmt.Fprintf(&b, "**`%s`** → [`%s`](#%s)\n\n", c.Name, base, a)
			} else {
				fmt.Fprintf(&b, "**`%s`**\n\n", c.Name)
			}
			head := strings.TrimSpace(c.Failures[0].Message)
			if head == "" {
				head = firstNonEmptyLine(c.Failures[0].Body)
			}
			b.WriteString("<details><summary>Ошибка" + func() string {
				if head != "" {
					return ": " + head
				}
				return ""
			}() + "</summary>\n\n")
			b.WriteString("```\n" + clip(c.Failures[0].Body, 20, 3000) + "\n```\n\n")
			b.WriteString("</details>\n\n")
		}
	}

	// 2. Оглавление
	b.WriteString("<a name=\"toc\"></a>\n## Содержание\n\n")
	for _, path := range order {
		rows := files[path]
		fmt.Fprintf(&b, "<details>\n<summary><a href=\"#%s\"><code>%s</code></a> — %d тестов</summary>\n\n",
			anchor(path, ""), path, len(rows))
		for _, r := range rows {
			fmt.Fprintf(&b, "- [`%s`](#%s)\n", r.name, anchor(path, r.name))
		}
		b.WriteString("\n</details>\n")
	}

	// 3. Каталог: файлы по алфавиту, тесты в порядке объявления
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
