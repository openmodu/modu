package slash

import (
	"fmt"
	"strings"

	"github.com/openmodu/modu/pkg/coding_agent"
)

func printCache(s *coding_agent.CodingSession, p Printer) {
	report := s.GetCacheReport()
	rows := report.Requests
	if len(rows) == 0 {
		p.PrintInfo("No input usage recorded yet.")
		return
	}
	rate := func(read, fresh int) string {
		if read+fresh == 0 {
			return "n/a"
		}
		return fmt.Sprintf("%.2f%%", 100*float64(read)/float64(read+fresh))
	}
	var read, fresh, writes, zero, system, tools, models int
	for _, r := range rows {
		read += r.Read
		fresh += r.Uncached
		writes += r.Writes
		if r.Read == 0 {
			zero++
		}
		if r.SystemChanged {
			system++
		}
		if r.ToolsChanged {
			tools++
		}
		if r.ModelChanged {
			models++
		}
	}
	first, last := rows[0], rows[len(rows)-1]
	lines := []string{
		fmt.Sprintf("Overall: %s   After first: %s   Latest: %s", rate(read, fresh), rate(read-first.Read, fresh-first.Uncached), rate(last.Read, last.Uncached)),
		fmt.Sprintf("Input: %d   cached %d   uncached %d (includes writes %d)", read+fresh, read, fresh, writes),
		fmt.Sprintf("Requests: %d   Zero reads: %d   Branch compactions: %d", len(rows), zero, report.Compactions),
		fmt.Sprintf("Observed changes: system %d   tools %d   model/provider %d", system, tools, models),
		"", "Recent requests · hit rate / uncached tokens / observed changes",
	}
	for i := max(0, len(rows)-8); i < len(rows); i++ {
		r := rows[i]
		var changes []string
		if i == 0 {
			changes = append(changes, "first")
		} else if !r.PrefixKnown {
			changes = append(changes, "prefix unknown")
		}
		if r.SystemChanged {
			changes = append(changes, "system")
		}
		if r.ToolsChanged {
			changes = append(changes, "tools")
		}
		if r.ModelChanged {
			changes = append(changes, "model/provider")
		}
		if len(changes) == 0 {
			changes = append(changes, "—")
		}
		lines = append(lines, fmt.Sprintf("#%d  %s  %d  %s", i+1, rate(r.Read, r.Uncached), r.Uncached, strings.Join(changes, ", ")))
	}
	p.PrintSection("Prompt cache · retained messages", lines)
}
