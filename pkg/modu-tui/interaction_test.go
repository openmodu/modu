package modutui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func pressTUI(m Model, code rune, mod tea.KeyMod) Model {
	n, _ := m.Update(tea.KeyPressMsg{Code: code, Mod: mod})
	return n.(Model)
}

func TestDraftProtection(t *testing.T) {
	interrupted := false
	m := NewModel(Options{Width: 80, Height: 22, InputHistory: []string{"previous"}, IntentHandler: func(i Intent) { _, interrupted = i.(InterruptIntent) }})
	m.input.InsertImage(ImageAttachment{Data: []byte{1}})
	n, c := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if c != nil || n.(Model).input.Value != "" {
		t.Error("Ctrl+C should clear attachment")
	}
	m.input.Insert("draft")
	m = pressTUI(pressTUI(m, tea.KeyUp, 0), tea.KeyDown, 0)
	if len(m.input.ImageAttachments()) != 1 {
		t.Error("lost draft image")
	}
	m.input.Reset()
	m.busy = true
	_, c = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if c != nil {
		c()
	}
	if !interrupted {
		t.Error("Ctrl+C did not interrupt")
	}
}

func TestComposerEditing(t *testing.T) {
	m := NewModel(Options{Width: 80, Height: 22, InputHistory: []string{"previous"}})
	m.input.Insert("中文abc")
	m = pressTUI(m, 'j', tea.ModCtrl)
	m.input.Insert("test")
	m = pressTUI(m, tea.KeyUp, 0)
	if m.input.Value != "中文abc\ntest" || m.input.Cursor != 2 {
		t.Fatalf("up: %+v", m.input)
	}
	m = pressTUI(m, 'k', tea.ModCtrl)
	m = pressTUI(m, tea.KeyDown, 0)
	m = pressTUI(m, tea.KeyLeft, 0)
	m = pressTUI(m, tea.KeyLeft, 0)
	m = pressTUI(m, 'u', tea.ModCtrl)
	if m.input.Value != "中文\nst" {
		t.Fatal(m.input.Value)
	}
	m.input.Reset()
	m.input.Insert("one two")
	m = pressTUI(m, tea.KeyLeft, tea.ModCtrl)
	if m.input.Cursor != 4 {
		t.Fatal(m.input.Cursor)
	}
	m = pressTUI(m, tea.KeyRight, tea.ModCtrl)
	if m.input.Cursor != 7 {
		t.Fatal(m.input.Cursor)
	}
}

func TestOverlayInputIsolation(t *testing.T) {
	m := NewModel(Options{Width: 60, Height: 18, InitialEntries: []Entry{testTextEntry(RoleAssistant, "private transcript")}})
	n, _ := m.Update(RequestToolApprovalMsg{Request: ToolApprovalRequest{ID: "call", ToolName: "bash", Detail: strings.Repeat("line\n", 30) + "last-command"}, Respond: make(chan ToolApprovalDecision, 1)})
	n, _ = n.Update(tea.PasteMsg{Content: "hidden-draft"})
	m = pressTUI(n.(Model), 'o', tea.ModCtrl)
	m = pressTUI(m, tea.KeyEnd, 0)
	if !strings.Contains(ansi.Strip(m.render()), "last-command") {
		t.Error("approval tail inaccessible")
	}
	m = pressTUI(m, tea.KeyEscape, 0)
	if m.input.Value != "" {
		t.Error("paste leaked into draft")
	}
	m.openHostPanel(Panel{ID: "test", Title: "Visible panel", Lines: []string{"visible text"}}, false)
	m.onPress(0, 0)
	m.onDrag(40, 3)
	if got := m.selectedText(); !strings.Contains(got, "visible text") || strings.Contains(got, "private") {
		t.Fatal(got)
	}
}

func TestSoftWrapCopy(t *testing.T) {
	const raw = "https://example.com/very/long/path/with/more/than/forty/characters"
	for _, node := range []Node{TextNode{Text: raw}, MarkdownNode{Text: raw}} {
		m := NewModel(Options{Width: 40, Height: 15, InitialEntries: []Entry{{Role: RoleAssistant, Nodes: []Node{node}}}})
		m.onPress(0, 0)
		m.onDrag(40, 5)
		if got := m.selectedText(); got != raw {
			t.Errorf("%T: %q", node, got)
		}
	}
}

func TestSlashEchoMatchesCommand(t *testing.T) {
	m := NewModel(Options{Width: 80, Height: 22, SlashCommands: []SlashCommand{{Name: "/help"}}})
	m.input.Insert("/he")
	m.updateSlashMatches()
	m.submitInput()
	if !strings.Contains(ansi.Strip(m.render()), "/help") {
		t.Error("missing completed command")
	}
}

func clearSSHEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"SSH_TTY", "SSH_CLIENT", "SSH_CONNECTION"} {
		t.Setenv(name, "")
	}
}

func TestSearchAndCodeCopy(t *testing.T) {
	clearSSHEnv(t)
	m := NewModel(Options{Width: 70, Height: 12, InputHistory: []string{"alpha", "Beta 1", "beta 2"}, InitialEntries: []Entry{
		testTextEntry(RoleAssistant, "hello world"),
		testTextEntry(RoleAssistant, strings.Repeat("middle\n", 16)),
		{Role: RoleAssistant, Nodes: []Node{MarkdownNode{Text: "~~~go\nfmt.Println(42)\n~~~"}}},
	}})
	m.input.Insert("draft")
	m = pressTUI(m, 'f', tea.ModCtrl)
	n, _ := m.Update(tea.KeyPressMsg{Text: "HELLO"})
	m = n.(Model)
	if !strings.Contains(ansi.Strip(m.render()), "hello world") {
		t.Error("not at match")
	}
	m = pressTUI(m, tea.KeyEscape, 0)
	if !m.atBottom() || m.input.Value != "draft" {
		t.Error("cancel lost position or draft")
	}
	m = pressTUI(m, 'r', tea.ModCtrl)
	n, _ = m.Update(tea.PasteMsg{Content: "beta"})
	m = pressTUI(n.(Model), tea.KeyUp, 0)
	m = pressTUI(m, tea.KeyEnter, 0)
	if m.input.Value != "Beta 1" {
		t.Errorf("history result %q", m.input.Value)
	}
	old := writeLocalClipboard
	defer func() { writeLocalClipboard = old }()
	var copied string
	writeLocalClipboard = func(s string) error { copied = s; return nil }
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	if cmd != nil {
		cmd()
	}
	if copied != "fmt.Println(42)\n" {
		t.Errorf("code %q", copied)
	}
}

func TestSearchAcrossWrapAndCopyHardBreaks(t *testing.T) {
	const raw = "one two three four five six seven eight nine ten\n中文第二行"
	m := NewModel(Options{Width: 21, Height: 16, InitialEntries: []Entry{testTextEntry(RoleAssistant, raw)}})
	m.onPress(0, 0)
	m.onDrag(21, 6)
	if got := m.selectedText(); got != raw {
		t.Errorf("copied %q", got)
	}
	m = pressTUI(m, 'f', tea.ModCtrl)
	n, _ := m.Update(tea.PasteMsg{Content: "four five six"})
	if len(n.(Model).search.matches) != 1 {
		t.Error("cannot search across a soft wrap")
	}
}

func TestApprovalDetailsResizeAndDeny(t *testing.T) {
	answers := make(chan ToolApprovalDecision, 1)
	var m tea.Model = NewModel(Options{Width: 80, Height: 23})
	m, _ = m.Update(RequestToolApprovalMsg{Request: ToolApprovalRequest{ToolName: "edit", Detail: strings.Repeat("长文本\n", 60) + "tail"}, Respond: answers})
	m = pressTUI(m.(Model), 'o', tea.ModCtrl)
	m = pressTUI(m.(Model), tea.KeyEnd, 0)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 43, Height: 16})
	m = pressTUI(m.(Model), tea.KeyEnd, 0)
	if got := ansi.Strip(m.View().Content); strings.Count(got, "\n") != 15 || !strings.Contains(got, "tail") {
		t.Fatalf("%q", got)
	}
	updateAndRunImmediate(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	select {
	case d := <-answers:
		if d != ToolApprovalDeny {
			t.Fatal(d)
		}
	default:
		t.Fatal("no response")
	}
}

func TestNativeSelectionToggle(t *testing.T) {
	m := NewModel(Options{Width: 66, Height: 15})
	m.input.Insert("draft")
	m = pressTUI(m, 'g', tea.ModCtrl)
	if m.View().MouseMode != tea.MouseModeNone || !strings.Contains(ansi.Strip(m.View().Content), "Ctrl+G") {
		t.Fatal("terminal selection not enabled")
	}
	m = pressTUI(m, tea.KeyEscape, 0)
	if m.View().MouseMode != tea.MouseModeCellMotion || m.input.Value != "draft" {
		t.Fatal("did not restore mouse and draft")
	}
}
