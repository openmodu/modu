package modutui

import (
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
	osc52 "github.com/aymanbagabas/go-osc52/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

var writeLocalClipboard = clipboard.WriteAll

// maxOSC52ClipboardBytes caps how much text copySelection will emit as an
// OSC52 escape sequence. OSC52 has no acknowledgement, and some terminals —
// mobile SSH clients in particular — don't parse an oversized sequence and
// print its raw base64 payload as literal text instead of consuming it. A
// touch-drag selection that grows via edge auto-scroll (see onDrag) can span
// most of the scrollback, so an unbounded payload here is a real flood risk,
// not just a theoretical one.
const maxOSC52ClipboardBytes = 64 * 1024

type clipboardCopyResultMsg struct {
	chars  int
	copied bool
	text   string // only populated when OSC52 is needed
}

func (msg clipboardCopyResultMsg) terminalCmd() tea.Cmd {
	if msg.text == "" {
		return nil
	}
	raw := tea.Raw(clipboardSequence(msg.text))
	// A multiplexer can accept unwrapped OSC52 even when passthrough is off.
	if inMultiplexer() {
		return tea.Batch(tea.SetClipboard(msg.text), raw)
	}
	return raw
}

func (m *Model) selectionLines() []string {
	if m.panel != nil {
		return m.panelLines
	}
	return m.lines
}

func (m *Model) lineWidth(li int) int {
	if li < 0 || li >= len(m.selectionLines()) {
		return 0
	}
	return ansi.StringWidth(ansi.Strip(m.selectionLines()[li]))
}

func (m *Model) clampSelection() {
	if !m.hasSelection() {
		return
	}
	if len(m.selectionLines()) == 0 {
		m.clearSelection()
		return
	}
	clampCell := func(c cell) cell {
		c.line = clamp(c.line, 0, len(m.selectionLines())-1)
		c.col = clamp(c.col, 0, m.lineWidth(c.line))
		return c
	}
	m.selStart = clampCell(m.selStart)
	m.selEnd = clampCell(m.selEnd)
}

func (m *Model) highlightLine(li int) string {
	ln := m.selectionLines()[li]
	if !m.hasSelection() {
		return ln
	}
	lo, hi := m.selRange()
	if li < lo.line || li > hi.line {
		return ln
	}
	plain := ansi.Strip(ln)
	// Extend through the newline visually, leaving clipboard text untouched.
	if li < hi.line {
		plain = fitLine(plain, m.width)
	}
	from, to := 0, ansi.StringWidth(plain)
	if li == lo.line {
		from = lo.col
	}
	if li == hi.line {
		to = hi.col
	}
	if g := m.gutterAt(li); from < g {
		from = g
	}
	if to <= from {
		return ln
	}
	return cellSlice(plain, 0, from) + selStyle.Render(cellSlice(plain, from, to)) + cellSlice(plain, to, 1<<30)
}

func (m *Model) onPress(x, y int) tea.Cmd {
	h := m.vpHeight()
	statusRow := h + m.approvalPanelHeight() + m.humanPromptPanelHeight() + m.completionPanelHeight() + m.todoPanelHeight() + m.queuedPanelHeight() + 1
	if m.showJumpPanel() && y == statusRow {
		m.jumpToBottom()
		return nil
	}
	if y >= 0 && y < h {
		// A press on a collapsible block's header only *arms* the toggle: an
		// expanded block registers every one of its lines as a header, so
		// firing here would make its content impossible to select. Whether
		// this is a click (toggle) or a drag (selection) is decided on
		// release by resolvePendingToggle.
		m.pendingToggle = -1
		if idx, ok := m.headers[m.viewOffset()+y]; ok && m.panel == nil {
			m.pendingToggle = idx
		}
		m.selecting = true
		if m.panel == nil {
			m.follow = false
		}
		m.dragCol = max(0, x)
		m.autoScrollTicks = 0
		c := m.cellAt(m.viewOffset()+y, x)
		m.selStart, m.selEnd = c, c
		m.status = ""
	}
	return nil
}

// resolvePendingToggle fires an armed header toggle when the press never grew
// into a selection. It reports whether it handled the release, so the caller
// knows not to also run a copy.
func (m *Model) resolvePendingToggle() (tea.Cmd, bool) {
	idx := m.pendingToggle
	m.pendingToggle = -1
	if idx < 0 || idx >= len(m.entries) {
		return nil, false
	}
	if m.selStart != m.selEnd {
		// The pointer moved: this was a drag, so it selects text rather than
		// collapsing the block.
		return nil, false
	}
	setEntryExpanded(&m.entries[idx], !entryExpanded(m.entries[idx]))
	m.clearSelection()
	m.rebuild()
	return m.loadExpandedToolArtifactsCmd(), true
}

func (m *Model) onDrag(x, y int) tea.Cmd {
	h := m.vpHeight()
	yy := clamp(y, 0, h-1)
	m.dragCol = max(0, x)
	m.autoScrollTicks = 0
	m.selEnd = m.cellAt(m.viewOffset()+yy, x)
	switch {
	case y <= 0:
		m.autoScroll = -1
	case y >= h-1:
		m.autoScroll = 1
	default:
		m.autoScroll = 0
	}
	if m.autoScroll != 0 && !m.autoScrolling {
		m.autoScrolling = true
		return m.autoScrollTick()
	}
	return nil
}

func (m Model) autoScrollTick() tea.Cmd {
	return tea.Tick(80*time.Millisecond, func(time.Time) tea.Msg { return autoScrollTickMsg{} })
}

func (m *Model) copySelection() tea.Cmd {
	if !m.hasSelection() {
		return nil
	}
	return copyText(m.selectedText())
}

func copyText(text string) tea.Cmd {
	if text == "" {
		return nil
	}
	return func() tea.Msg {
		// SSH's local clipboard belongs to the server, not the user.
		localOK := !overSSH() && writeLocalClipboard(text) == nil
		result := clipboardCopyResultMsg{chars: len([]rune(text)), copied: localOK}
		if len(text) <= maxOSC52ClipboardBytes && (!localOK || inMultiplexer()) {
			result.text = text
		}
		return result
	}
}

func overSSH() bool {
	return os.Getenv("SSH_TTY") != "" || os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_CLIENT") != ""
}

func inMultiplexer() bool {
	return os.Getenv("TMUX") != "" || os.Getenv("STY") != "" || strings.HasPrefix(os.Getenv("TERM"), "screen") || strings.HasPrefix(os.Getenv("TERM"), "tmux")
}

func clipboardSequence(text string) string {
	seq := osc52.New(text)
	switch {
	case os.Getenv("TMUX") != "" || strings.HasPrefix(os.Getenv("TERM"), "tmux"):
		seq = seq.Tmux()
	case os.Getenv("STY") != "" || strings.HasPrefix(os.Getenv("TERM"), "screen"):
		// TERM=screen-* is ambiguous: it's GNU screen's TERM, but also tmux's
		// default TERM — and over SSH the multiplexer usually sits on the
		// local side, where TERM is forwarded but TMUX is not, so we can't
		// tell which one it is. Emit both wrappings: the matching multiplexer
		// unwraps its own format and the other is dropped as an unknown DCS.
		return seq.Screen().String() + seq.Tmux().String()
	}
	return seq.String()
}

func (m *Model) cellAt(line, x int) cell {
	line = clamp(line, 0, max(0, len(m.selectionLines())-1))
	w := 0
	if line < len(m.selectionLines()) {
		w = ansi.StringWidth(ansi.Strip(m.selectionLines()[line]))
	}
	return cell{line: line, col: clamp(x, 0, w)}
}

func (m *Model) hasSelection() bool { return m.selStart.line >= 0 && m.selEnd.line >= 0 }
func (m *Model) clearSelection() {
	m.selStart, m.selEnd, m.selecting = cell{line: -1}, cell{line: -1}, false
}

func (m *Model) selRange() (cell, cell) {
	if m.selEnd.before(m.selStart) {
		return m.selEnd, m.selStart
	}
	return m.selStart, m.selEnd
}

func (m *Model) selectedText() string {
	if !m.hasSelection() || len(m.selectionLines()) == 0 {
		return ""
	}
	lo, hi := m.selRange()
	lo.line = clamp(lo.line, 0, len(m.selectionLines())-1)
	hi.line = clamp(hi.line, 0, len(m.selectionLines())-1)
	lo.col = clamp(lo.col, 0, m.lineWidth(lo.line))
	hi.col = clamp(hi.col, 0, m.lineWidth(hi.line))
	var parts strings.Builder
	for line := lo.line; line <= hi.line; {
		if line > lo.line {
			if sep, ok := m.wrapSpaces[line]; ok && m.panel == nil {
				parts.WriteString(sep)
			} else {
				parts.WriteByte('\n')
			}
		}
		if copyBlock := m.copyBlockAt(line); copyBlock != "" {
			start, stop := m.copyBlockBounds(line)
			if line == start && m.selectionCoversCopyBlock(lo, hi, start, stop) {
				parts.WriteString(copyBlock)
				line = stop + 1
				continue
			}
		}
		from := m.gutterAt(line)
		to := m.lineWidth(line)
		if line == lo.line {
			from = max(from, lo.col)
		}
		if line == hi.line {
			to = hi.col
		}
		selected := cellSlice(ansi.Strip(m.selectionLines()[line]), from, to)
		// Rendered transcript rows may be padded to the terminal width so a
		// shorter redraw clears stale cells. That padding is layout, not text,
		// and must not enter the clipboard when a drag reaches the row's end.
		parts.WriteString(strings.TrimRight(selected, " "))
		line++
	}
	return parts.String()
}

func (m *Model) copyBlockAt(line int) string {
	if m.panel != nil || line < 0 || line >= len(m.copyBlocks) {
		return ""
	}
	return m.copyBlocks[line]
}

func (m *Model) copyBlockBounds(line int) (int, int) {
	copyBlock := m.copyBlockAt(line)
	if copyBlock == "" {
		return line, line
	}
	start, stop := line, line
	for start > 0 && m.copyBlockAt(start-1) == copyBlock {
		start--
	}
	for stop+1 < len(m.copyBlocks) && m.copyBlockAt(stop+1) == copyBlock {
		stop++
	}
	return start, stop
}

func (m *Model) selectionCoversCopyBlock(lo, hi cell, start, stop int) bool {
	startCovered := lo.line < start ||
		(lo.line == start && lo.col <= m.gutterAt(start))
	// A mouse coordinate points at a terminal cell, while selection slicing
	// uses an exclusive end column. Reaching the final visible cell therefore
	// counts as selecting the complete semantic block.
	lastCell := max(m.gutterAt(stop), m.lineWidth(stop)-1)
	stopCovered := hi.line > stop ||
		(hi.line == stop && hi.col >= lastCell)
	return startCovered && stopCovered
}

// Copy the source, never terminal padding, syntax colors or fence markers.
func (m *Model) copyLatestCode() tea.Cmd {
	for i := len(m.entries) - 1; i >= 0; i-- {
		entry := m.entries[i]
		if entry.Role != RoleAssistant || entry.Streaming {
			continue
		}
		for j := len(entry.Nodes) - 1; j >= 0; j-- {
			switch node := entry.Nodes[j].(type) {
			case CodeNode:
				if node.Code != "" {
					return copyText(node.Code)
				}
			case MarkdownNode:
				src := []byte(node.Text)
				doc := markdownTableParser.Parser().Parse(text.NewReader(src))
				var code string
				_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
					if entering && (n.Kind() == ast.KindFencedCodeBlock || n.Kind() == ast.KindCodeBlock) {
						code = string(n.Lines().Value(src))
					}
					return ast.WalkContinue, nil
				})
				if code != "" {
					return copyText(code)
				}
			}
		}
	}
	m.status = "No code block to copy"
	return nil
}
