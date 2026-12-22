package modutui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type inputSearch struct {
	history bool
	query   string
	matches []int
	index   int
	offset  int
	follow  bool
}

func (m *Model) startSearch(history bool) {
	m.resetIMEState()
	m.clearCompletions()
	m.clearSelection()
	m.search = &inputSearch{history: history, offset: m.yOffset, follow: m.follow}
	m.findMatches()
	m.clampScroll()
}

// Each hit points to its first screen row, even if the query spans a soft wrap.
func (m *Model) findMatches() {
	s := m.search
	s.matches = nil
	s.index = 0
	query := strings.ToLower(s.query)
	if s.history {
		for i := len(m.inputHistory) - 1; i >= 0; i-- {
			if strings.Contains(strings.ToLower(m.inputHistory[i]), query) {
				s.matches = append(s.matches, i)
			}
		}
	} else if query != "" {
		suffix := ""
		for i := len(m.lines) - 1; i >= 0; i-- {
			row := strings.ToLower(strings.TrimRight(ansi.Strip(m.lines[i]), " "))
			if _, wrapped := m.wrapSpaces[i]; wrapped {
				row = cellSlice(row, m.gutterAt(i), 1<<30)
			}
			if sep, ok := m.wrapSpaces[i+1]; ok {
				// Only a query-length prefix of the next row can participate.
				suffix = sep + suffix
				suffix = suffix[:min(len(suffix), len(query)-1)]
			} else {
				suffix = ""
			}
			suffix = row + suffix
			if strings.Contains(suffix, query) {
				s.matches = append(s.matches, i)
			}
		}
	}
	m.showMatch()
}

func (m *Model) showMatch() {
	s := m.search
	if !s.history && len(s.matches) > 0 {
		m.follow = false
		m.yOffset = clamp(s.matches[s.index]-m.vpHeight()/2, 0, m.maxOffset())
	}
}

func (m *Model) searchKey(msg tea.KeyPressMsg) tea.Cmd {
	s := m.search
	switch {
	case isEscKey(msg) || isCtrlCKey(msg):
		m.yOffset, m.follow = s.offset, s.follow
	case msg.Code == tea.KeyEnter:
		if len(s.matches) == 0 {
			return nil
		}
		if s.history {
			m.input = InputBlock{Value: m.inputHistory[s.matches[s.index]]}
			m.input.MoveEnd()
			m.clearHistorySelection()
		}
	case msg.Code == tea.KeyUp || msg.Code == tea.KeyDown || msg.String() == "ctrl+r" || msg.String() == "ctrl+f":
		if n := len(s.matches); n > 0 {
			delta := 1
			if msg.Code == tea.KeyDown {
				delta = -1
			}
			s.index = (s.index + delta + n) % n
			m.showMatch()
		}
		return nil
	default:
		if msg.Code == tea.KeyBackspace {
			r := []rune(s.query)
			if len(r) > 0 {
				s.query = string(r[:len(r)-1])
			}
		} else if msg.Text != "" {
			s.query += normalizeInputText(msg.Text)
		} else {
			return nil
		}
		m.findMatches()
		return nil
	}
	m.search = nil
	m.clampScroll()
	return m.refreshCompletions()
}

func (m *Model) searchStatus() string {
	s := m.search
	kind := "Find"
	if s.history {
		kind = "History"
	}
	if len(s.matches) == 0 {
		if s.query == "" {
			return kind + " · type to search"
		}
		return kind + " · no matches"
	}
	label := fmt.Sprintf("%s %d/%d", kind, s.index+1, len(s.matches))
	if s.history {
		label += "  " + normalizeInputText(ansi.Strip(m.inputHistory[s.matches[s.index]]))
	}
	return label
}
