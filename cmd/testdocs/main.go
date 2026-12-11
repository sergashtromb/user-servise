package main

import (
	"encoding/xml"
	"fmt"
	"os"
	"strings"
)

// --- junit ---

type junitFailure struct {
	Message string `xml:"message,attr"`
	Body    string `xml:",chardata"`
}

type junitCase struct {
	Name     string         `xml:"name,attr"`
	Failures []junitFailure `xml:"failure"`
	Skipped  *struct{}      `xml:"skipped"`
}

type junitSuite struct {
	Name  string      `xml:"name,attr"`
	Cases []junitCase `xml:"testcase"`
}

type junitSuites struct {
	Suites []junitSuite `xml:"testsuite"`
}

func loadResults(path string) []junitSuite {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}

	var ws junitSuites
	if err := xml.Unmarshal(data, &ws); err == nil && len(ws.Suites) > 0 {
		return ws.Suites
	}

	var s junitSuite
	if err := xml.Unmarshal(data, &s); err == nil {
		return []junitSuite{s}
	}

	return nil
}

func main() {
	suites := loadResults("junit.xml")
	if len(suites) == 0 {
		return
	}

	var b strings.Builder

	// Заголовок
	b.WriteString("## Результаты тестов\n\n")

	// Таблица
	b.WriteString("| Suite | Tests | Passed ✅ | Skipped ⏭️ | Failed ❌ |\n")
	b.WriteString("|---|---|---|---|---|\n")

	for _, s := range suites {
		total := len(s.Cases)
		passed := 0
		skipped := 0
		failed := 0

		for _, c := range s.Cases {
			if c.Skipped != nil {
				skipped++
			} else if len(c.Failures) > 0 {
				failed++
			} else {
				passed++
			}
		}

		// Убираем префикс пути из имени сьюты
		name := s.Name
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}

		b.WriteString(fmt.Sprintf("| `%s` | %d | %d | %d | %d |\n",
			name, total, passed, skipped, failed))
	}

	// Если есть упавшие — показываем детали
	var hasFailures bool
	for _, s := range suites {
		for _, c := range s.Cases {
			if len(c.Failures) > 0 {
				hasFailures = true
				break
			}
		}
	}

	if hasFailures {
		b.WriteString("\n## 🔴 Упавшие тесты\n\n")
		for _, s := range suites {
			for _, c := range s.Cases {
				if len(c.Failures) == 0 {
					continue
				}
				base := c.Name
				if i := strings.Index(base, "/"); i >= 0 {
					base = base[:i]
				}

				b.WriteString(fmt.Sprintf("**`%s`**\n\n", c.Name))

				f := c.Failures[0]
				head := strings.TrimSpace(f.Message)
				if head == "" {
					for _, l := range strings.Split(f.Body, "\n") {
						if t := strings.TrimSpace(l); t != "" {
							head = t
							break
						}
					}
				}

				b.WriteString("<details><summary>Ошибка")
				if head != "" {
					// обрезаем длинные заголовки
					if len(head) > 200 {
						head = head[:200] + "…"
					}
					b.WriteString(": " + head)
				}
				b.WriteString("</summary>\n\n")

				// обрезаем тело ошибки
				body := strings.TrimRight(f.Body, "\n")
				lines := strings.Split(body, "\n")
				if len(lines) > 20 {
					lines = lines[:20]
					lines = append(lines, "…")
				}
				out := strings.Join(lines, "\n")
				if len(out) > 3000 {
					out = out[:3000] + "\n…"
				}

				b.WriteString("```\n" + out + "\n```\n\n")
				b.WriteString("</details>\n\n")
			}
		}
	}

	os.Stdout.WriteString(b.String())
}
