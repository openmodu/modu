package modutui

import (
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/x/ansi"
)

type streamTickMsg struct{}
type spinnerTickMsg struct{}
type streamRenderTickMsg struct{}
type autoScrollTickMsg struct{}
type copyHintExpired struct{}
type statusExpireMsg struct {
	status string
}
type clipboardImagesMsg struct {
	images []ImageAttachment
	err    error
}
type pastedImagesResolvedMsg struct {
	content string
	images  []ImageAttachment
	handled bool
	err     error
}
type slashCommandsLoadedMsg struct {
	commands []SlashCommand
}
type atFilesLoadedMsg struct {
	query string
	paths []string
}
type spellingCheckedMsg struct {
	id     uint64
	text   string
	issues []SpellingIssue
}
type spellingSuggestionsMsg struct {
	target      SpellingIssue
	suggestions []string
	err         error
}
type toolPermissionResolvedMsg struct {
	toolID     string
	permission ToolPermissionState
}
type toolArtifactLoadedMsg struct {
	path string
	text string
	err  string
}

const maxInputHistory = 100

// bottomFixedRowsBase counts the always-present rows below the viewport: a gap,
// the agent status line, the input top rule, the input bottom rule, and the
// footer. The input area itself adds inputRows() on top (1..maxInputRows).
const bottomFixedRowsBase = 5
const maxInputRows = 5
const minViewportRows = 1
const maxAutoScrollTicksWithoutDrag = 30

// streamRenderThrottle bounds how often a live-streaming entry (an
// in-progress assistant reply, rendered as markdown so it looks the same
// mid-stream as it will once finished) actually triggers a full rebuild.
// Deltas arrive far more often than this during a fast token stream;
// batching them keeps re-parsing markdown proportional to wall-clock time
// spent generating rather than to token count, while 100ms is far under
// the threshold a human would perceive as lag.
const streamRenderThrottle = 100 * time.Millisecond

type pendingApproval struct {
	expanded bool
	offset   int
	rows     []string
	request  ToolApprovalRequest
	respond  chan<- ToolApprovalDecision
}

type pendingHumanPrompt struct {
	request  HumanPromptRequest
	respond  chan<- string
	selected int
}

type pendingHumanText struct {
	request HumanTextRequest
	respond chan<- string
	input   InputBlock
}

type toolArtifactCacheEntry struct {
	text string
	err  string
}

type Model struct {
	width, height int

	transcriptModel
	composerModel
	overlayModel
	chromeModel

	disableMouse     bool
	nativeSelection  bool
	copyHint         string
	copyUntil        time.Time
	disableAltScreen bool
	services         Services
	intentHandler    func(Intent)
	initCmds         []tea.Cmd
}

func NewModel(options ...Options) Model {
	opts := Options{Width: 120, Height: 35, StatusHint: DefaultStatusHint, BlockGap: 1}
	if len(options) > 0 {
		if options[0].Width > 0 {
			opts.Width = options[0].Width
		}
		if options[0].Height > 0 {
			opts.Height = options[0].Height
		}
		opts.InitialEntries = make([]Entry, len(options[0].InitialEntries))
		for i := range options[0].InitialEntries {
			opts.InitialEntries[i] = cloneEntry(options[0].InitialEntries[i])
		}
		opts.InputHistory = append([]string(nil), options[0].InputHistory...)
		opts.Todos = append([]TodoItem(nil), options[0].Todos...)
		opts.StreamReply = options[0].StreamReply
		opts.Footer = options[0].Footer
		opts.InfoCardLines = append([]string(nil), options[0].InfoCardLines...)
		opts.DisableMouse = options[0].DisableMouse
		opts.DisableAltScreen = options[0].DisableAltScreen
		opts.ArrowKeysScroll = options[0].ArrowKeysScroll
		opts.Services = options[0].Services
		opts.IntentHandler = options[0].IntentHandler
		opts.BlockFactories = append([]EntryBlockFactory(nil), options[0].BlockFactories...)
		opts.SlashCommands = append([]SlashCommand(nil), options[0].SlashCommands...)
		if options[0].BlockGap > 0 {
			opts.BlockGap = options[0].BlockGap
		}
		if options[0].StatusHint != "" {
			opts.StatusHint = options[0].StatusHint
		}
	}
	m := Model{
		width:  opts.Width,
		height: opts.Height,
		transcriptModel: transcriptModel{
			follow:              true,
			selStart:            cell{line: -1},
			selEnd:              cell{line: -1},
			pendingToggle:       -1,
			infoCardLines:       cleanInfoCardLines(opts.InfoCardLines),
			blockFactories:      opts.BlockFactories,
			blockGap:            opts.BlockGap,
			toolArtifactCache:   make(map[string]toolArtifactCacheEntry),
			toolArtifactLoading: make(map[string]bool),
			loadToolArtifact:    opts.Services.LoadToolArtifact,
			blockRenderCache:    make(map[string]blockRenderCacheEntry),
			markdownRenderers:   make(map[int]*glamour.TermRenderer),
		},
		composerModel: composerModel{
			arrowKeysScroll:       opts.ArrowKeysScroll,
			slashCommands:         normalizeSlashCommands(opts.SlashCommands),
			slashCommandsProvider: opts.Services.SlashCommands,
			atFilesProvider:       opts.Services.ListFiles,
			spellingCheckID:       1,
			inputHistory:          normalizeInputHistory(opts.InputHistory),
		},
		chromeModel: chromeModel{
			streamReply: opts.StreamReply,
			statusHint:  opts.StatusHint,
			footer:      opts.Footer,
			todos:       normalizeTodos(opts.Todos),
		},
		disableMouse:     opts.DisableMouse,
		disableAltScreen: opts.DisableAltScreen,
		services:         opts.Services,
		intentHandler:    opts.IntentHandler,
	}
	m.historyIdx = len(m.inputHistory)
	for _, entry := range opts.InitialEntries {
		m.appendEntry(entry)
	}
	for _, entry := range m.entries {
		if cmd := m.toolPermissionCmd(entry); cmd != nil {
			m.initCmds = append(m.initCmds, cmd)
		}
	}
	m.initCmds = append(m.initCmds, m.loadExpandedToolArtifactsCmd())
	m.rebuild()
	return m
}

func (m Model) Init() tea.Cmd { return batchCmds(m.initCmds...) }

func (m Model) Lines() []string {
	return append([]string(nil), m.lines...)
}

// submitInput sends the composed input on Enter.
//
// While the agent is working the message is queued instead of sent: it waits
// in the pending region above the input, stays editable (Backspace on an empty
// input takes the last one back), and is delivered as its own turn once the
// agent goes idle. Nothing enters the transcript until it is actually sent, so
// a message typed mid-run can't appear interleaved with output that predates
// it. Slash commands are the exception — they act on the UI or the session
// right now, so they run immediately whether or not a turn is in flight.
func (m *Model) submitInput() tea.Cmd {
	v := strings.TrimSpace(m.input.ExpandedValue())
	images := m.input.ImageAttachments()
	if v == "" && len(images) == 0 {
		return nil
	}
	if len(m.slashMatches) > 0 && len(images) == 0 {
		v = m.slashMatches[clamp(m.slashIndex, 0, len(m.slashMatches)-1)].Name
	}

	trimmed := strings.TrimSpace(v)
	isSlash := len(images) == 0 && strings.HasPrefix(trimmed, "/")
	if (m.streaming || m.busy) && !isSlash {
		return m.enqueueInput(v)
	}

	display := strings.TrimSpace(m.input.DisplayValue())
	if isSlash {
		display = v
	}
	m.entries = append(m.entries, Entry{
		Role:  RoleUser,
		Nodes: []Node{TextNode{Text: display}},
	})
	historyCmd := m.appendInputHistory(v)
	m.resetComposer()
	m.follow = true
	m.unseen = 0
	m.rebuild()
	if isSlash {
		return batchCmds(historyCmd, m.emitIntent(SlashCommandIntent{Line: v}))
	}
	submitCmd := m.emitIntent(SubmitIntent{Event: SubmitEvent{Text: v, Images: images, Kind: SubmitKindPrompt}})
	if m.streamReply != "" {
		m.startStream()
		m.rebuild()
		return batchCmds(historyCmd, submitCmd, m.tick(), m.ensureSpinnerRunning())
	}
	return batchCmds(historyCmd, submitCmd)
}

// enqueueInput parks the composed message until the agent is idle. The whole
// InputBlock is snapshotted so popQueuedInput can restore pastes and image
// attachments exactly as they were typed.
func (m *Model) enqueueInput(expanded string) tea.Cmd {
	snapshot := m.input
	snapshot.Pastes = append([]inputPaste(nil), m.input.Pastes...)
	snapshot.Images = append([]ImageAttachment(nil), m.input.Images...)
	snapshot.Cursor = snapshot.Len()
	m.queued = append(m.queued, snapshot)
	historyCmd := m.appendInputHistory(expanded)
	m.resetComposer()
	m.clampScroll()
	return historyCmd
}

// popQueuedInput moves the most recently queued message back into the input
// for editing. It reports whether anything was taken back.
func (m *Model) popQueuedInput() bool {
	if len(m.queued) == 0 {
		return false
	}
	m.input = m.queued[len(m.queued)-1]
	m.queued = m.queued[:len(m.queued)-1]
	m.clampScroll()
	return true
}

// flushQueuedInput sends the oldest queued message now that the agent is idle.
// One per idle transition, not the whole queue at once: each message gets its
// own turn, so the transcript stays in prompt/reply order instead of showing a
// block of user messages followed by replies to the first one.
// It deliberately does not wait for an open overlay to close. An approval can
// only be pending inside a running turn, and a host wizard is already allowed
// to sit over a busy agent — whereas holding the queue until some overlay
// happens to close has no second trigger to fall back on, and would strand the
// messages with the region that shows them hidden behind the wizard.
func (m *Model) flushQueuedInput() tea.Cmd {
	if len(m.queued) == 0 || m.busy || m.streaming {
		return nil
	}
	next := m.queued[0]
	m.queued = m.queued[1:]
	text := strings.TrimSpace(next.ExpandedValue())
	images := next.ImageAttachments()
	if text == "" && len(images) == 0 {
		return nil
	}
	m.entries = append(m.entries, Entry{
		Role:  RoleUser,
		Nodes: []Node{TextNode{Text: strings.TrimSpace(next.DisplayValue())}},
	})
	m.follow = true
	m.unseen = 0
	m.rebuild()
	// SubmitKindFollowUp rather than Prompt: the host routes it through the
	// runtime's follow-up path, which starts a fresh turn when idle but falls
	// back to its own queue if a run slipped in between the idle update and
	// this send, instead of racing a second foreground run.
	return m.emitIntent(SubmitIntent{Event: SubmitEvent{Text: text, Images: images, Kind: SubmitKindFollowUp}})
}

func (m *Model) resetComposer() {
	m.input.Reset()
	m.historyIdx = len(m.inputHistory)
	m.historyHold = InputBlock{}
	m.clearCompletions()
	m.invalidateSpelling()
	m.clearSelection()
}

func (m Model) emitIntent(intent Intent) tea.Cmd {
	return intentCmd(m.intentHandler, intent)
}

func (m Model) handlesIntent(intent Intent) bool {
	return m.intentHandler != nil
}

func (m Model) toolPermissionCmd(entry Entry) tea.Cmd {
	node, _, ok := toolNodeFromEntry(entry)
	if !ok || node.Call.ID == "" || node.Permission != ToolPermissionUnknown || m.services.ToolPermission == nil {
		return nil
	}
	for _, current := range m.entries {
		currentNode, _, currentOK := toolNodeFromEntry(current)
		if currentOK && currentNode.Call.ID == node.Call.ID && currentNode.Permission != ToolPermissionUnknown {
			return nil
		}
	}
	resolve := m.services.ToolPermission
	return func() tea.Msg {
		return toolPermissionResolvedMsg{toolID: node.Call.ID, permission: resolve(node.Call)}
	}
}

func (m *Model) loadExpandedToolArtifactsCmd() tea.Cmd {
	if m.loadToolArtifact == nil {
		return nil
	}
	if m.toolArtifactCache == nil {
		m.toolArtifactCache = make(map[string]toolArtifactCacheEntry)
	}
	if m.toolArtifactLoading == nil {
		m.toolArtifactLoading = make(map[string]bool)
	}
	var cmds []tea.Cmd
	queued := make(map[string]bool)
	for _, entry := range m.entries {
		node, _, ok := toolNodeFromEntry(entry)
		if !ok {
			continue
		}
		path := strings.TrimSpace(node.Call.ArtifactPath)
		if node.Call.ArtifactRead || path == "" || (!node.Expanded && !node.Call.NoCollapse) || queued[path] {
			continue
		}
		queued[path] = true
		if entry, ok := m.toolArtifactCache[path]; ok {
			entry := entry
			cmds = append(cmds, func() tea.Msg {
				return toolArtifactLoadedMsg{path: path, text: entry.text, err: entry.err}
			})
			continue
		}
		if m.toolArtifactLoading[path] {
			continue
		}
		m.toolArtifactLoading[path] = true
		load := m.loadToolArtifact
		cmds = append(cmds, func() tea.Msg {
			text, err := load(path)
			errText := ""
			if err != nil {
				errText = err.Error()
			}
			return toolArtifactLoadedMsg{path: path, text: text, err: errText}
		})
	}
	return batchCmds(cmds...)
}

func (m *Model) interruptRun() tea.Cmd {
	dropped := len(m.queued)
	m.queued = nil
	m.status = "interrupting"
	if dropped > 0 {
		m.status = fmt.Sprintf("interrupting · dropped %d queued messages", dropped)
	}
	return m.emitIntent(InterruptIntent{})
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.approval != nil && m.approval.expanded {
			m.wrapApproval()
		}
		m.rebuild()

	case tea.KeyPressMsg:
		if !m.disableMouse && (msg.String() == "ctrl+g" || m.nativeSelection && isEscKey(msg)) {
			m.nativeSelection = !m.nativeSelection
			m.copyHint = ""
			m.clearSelection()
			m.autoScroll = 0
			return m, nil
		}
		if m.search != nil {
			return m, m.searchKey(msg)
		}
		if m.approval != nil {
			return m.handleApprovalKey(msg)
		}
		if m.humanPrompt != nil {
			return m.handleHumanPromptKey(msg)
		}
		if m.humanText != nil {
			return m.handleHumanTextKey(msg)
		}
		if m.panel != nil {
			return m.handlePanelKey(msg)
		}
		switch {
		case isCtrlCKey(msg):
			if m.busy || m.streaming {
				return m, m.interruptRun()
			}
			if m.input.Value != "" {
				m.resetIMEState()
				m.input.Reset()
				m.clearHistorySelection()
				m.clearCompletions()
				m.invalidateSpelling()
				m.rebuild()
				return m, nil
			}
			return m, tea.Quit
		case msg.String() == "ctrl+r" || msg.String() == "ctrl+f":
			m.startSearch(msg.String() == "ctrl+r")
			return m, nil
		case msg.String() == "ctrl+y":
			return m, m.copyLatestCode()
		case isCtrlVKey(msg) && m.services.ReadClipboardImages != nil:
			m.resetIMEState()
			read := m.services.ReadClipboardImages
			return m, func() tea.Msg {
				images, err := read()
				return clipboardImagesMsg{images: images, err: err}
			}
		case msg.String() == "ctrl+o":
			m.resetIMEState()
			if m.toggleLatestToolExpansion() {
				m.rebuild()
				return m, m.loadExpandedToolArtifactsCmd()
			}
		case msg.String() == "ctrl+l":
			// Forces a full repaint without touching conversation history.
			// Inline (non-altscreen) rendering can leave stale glyphs on
			// screen under certain terminal/client conditions (narrow
			// mobile SSH clients are the common case); tea.ClearScreen is
			// bubbletea's own escape hatch for exactly this, per its doc
			// comment ("clear visual clutter when the alt screen is not
			// in use").
			m.resetIMEState()
			return m, func() tea.Msg { return tea.ClearScreen() }
		case isEscKey(msg):
			m.resetIMEState()
			if len(m.spellingSuggestions) > 0 {
				m.clearSpellingSuggestions()
			} else if len(m.slashMatches) > 0 {
				m.clearSlashMatches()
			} else if len(m.atMatches) > 0 {
				m.clearAtMatches()
			} else if m.streaming || m.busy {
				return m, m.interruptRun()
			}
		case msg.String() == "ctrl+end":
			m.resetIMEState()
			m.jumpToBottom()
		case msg.Code == tea.KeyPgUp:
			m.resetIMEState()
			m.scroll(-max(1, m.vpHeight()-1))
		case msg.Code == tea.KeyPgDown:
			m.resetIMEState()
			m.scroll(max(1, m.vpHeight()-1))
		case msg.String() == "ctrl+j" || msg.Text == "\x0a" || msg.Code == tea.KeyEnter && (msg.Mod.Contains(tea.ModShift) || msg.Mod.Contains(tea.ModAlt)):
			m.resetIMEState()
			m.input.InsertNewline()
			m.clearHistorySelection()
			return m, m.refreshCompletions()
		case msg.Code == tea.KeyEnter:
			m.resetIMEState()
			if len(m.spellingSuggestions) > 0 {
				return m, m.applySpellingSuggestion()
			}
			// With the file popup open, Enter accepts the highlighted path
			// rather than submitting a half-typed "@que" to the agent.
			// (Slash commands submit on Enter instead — submitInput already
			// substitutes the highlighted command.)
			if len(m.atMatches) > 0 && m.completeAtMatch() {
				m.rebuild()
				return m, m.refreshCompletions()
			}
			if cmd := m.submitInput(); cmd != nil {
				return m, cmd
			}
		case msg.String() == "ctrl+u" || msg.String() == "ctrl+k":
			m.resetIMEState()
			m.input.cutLine(msg.String() == "ctrl+u")
			m.clearHistorySelection()
			return m, m.refreshCompletions()
		case (msg.Code == tea.KeyLeft || msg.Code == tea.KeyRight) && (msg.Mod.Contains(tea.ModCtrl) || msg.Mod.Contains(tea.ModAlt)):
			m.resetIMEState()
			if msg.Code == tea.KeyLeft {
				m.input.moveWord(-1)
			} else {
				m.input.moveWord(1)
			}
			return m, m.refreshAtMatches()
		case msg.Code == tea.KeyLeft, msg.String() == "ctrl+b":
			m.resetIMEState()
			m.input.MoveLeft()
		case msg.Code == tea.KeyRight:
			m.resetIMEState()
			m.input.MoveRight()
		case msg.Code == tea.KeyHome, msg.String() == "ctrl+a":
			m.resetIMEState()
			m.input.MoveHome()
		case msg.Code == tea.KeyEnd, msg.String() == "ctrl+e":
			m.resetIMEState()
			m.input.MoveEnd()
		case msg.Code == tea.KeyBackspace, msg.String() == "ctrl+h":
			m.resetIMEState()
			// Backspace with nothing left to delete takes the last queued
			// message back for editing, so a queued message is never stuck.
			if m.input.Len() == 0 {
				m.popQueuedInput()
			} else {
				m.input.Backspace()
			}
			m.clearHistorySelection()
			return m, m.refreshCompletions()
		case isCtrlWKey(msg):
			m.resetIMEState()
			m.input.DeleteWordBackward()
			m.clearHistorySelection()
			return m, m.refreshCompletions()
		case msg.Code == tea.KeyDelete:
			m.resetIMEState()
			m.input.DeleteForward()
			m.clearHistorySelection()
			return m, m.refreshCompletions()
		case msg.Code == tea.KeyTab:
			m.resetIMEState()
			if m.completeSlashMatch() || m.completeAtMatch() {
				m.rebuild()
				return m, m.refreshSpelling()
			}
			if len(m.spellingSuggestions) == 0 {
				if _, ok := spellingIssueAtCursor(m.spellingIssues, m.input.Cursor); ok {
					return m, m.openSpellingSuggestions()
				}
			}
		case msg.Code == tea.KeyUp:
			m.resetIMEState()
			if len(m.spellingSuggestions) > 0 {
				m.spellingIndex = (m.spellingIndex - 1 + len(m.spellingSuggestions)) % len(m.spellingSuggestions)
			} else if len(m.slashMatches) > 0 {
				m.slashIndex = (m.slashIndex - 1 + len(m.slashMatches)) % len(m.slashMatches)
			} else if len(m.atMatches) > 0 {
				m.atIndex = (m.atIndex - 1 + len(m.atMatches)) % len(m.atMatches)
			} else if m.shouldArrowKeyScroll() {
				m.scroll(-1)
			} else {
				if m.historyIdx == len(m.inputHistory) && m.input.moveVisual(m.inputRenderWidth(), -1) {
					return m, m.refreshAtMatches()
				}
				return m, m.navigateInputHistory(-1)
			}
		case msg.Code == tea.KeyDown:
			m.resetIMEState()
			if len(m.spellingSuggestions) > 0 {
				m.spellingIndex = (m.spellingIndex + 1) % len(m.spellingSuggestions)
			} else if len(m.slashMatches) > 0 {
				m.slashIndex = (m.slashIndex + 1) % len(m.slashMatches)
			} else if len(m.atMatches) > 0 {
				m.atIndex = (m.atIndex + 1) % len(m.atMatches)
			} else if m.shouldArrowKeyScroll() {
				m.scroll(1)
			} else {
				if m.historyIdx == len(m.inputHistory) && m.input.moveVisual(m.inputRenderWidth(), 1) {
					return m, m.refreshAtMatches()
				}
				return m, m.navigateInputHistory(1)
			}
		case msg.Text != "":
			m.insertKeyText(msg.Text)
			m.clearHistorySelection()
			return m, m.refreshCompletions()
		}

	case tea.PasteMsg:
		if m.search != nil {
			m.search.query += normalizeInputText(ansi.Strip(msg.Content))
			m.findMatches()
			return m, nil
		}
		if m.panel != nil || m.humanPrompt != nil || m.approval != nil {
			return m, nil
		}
		if m.humanText != nil {
			m.humanText.input.InsertPaste(msg.Content)
			m.rebuild()
			return m, nil
		}
		m.resetIMEState()
		if m.services.ResolvePastedImages != nil {
			resolve := m.services.ResolvePastedImages
			content := msg.Content
			return m, func() tea.Msg {
				images, handled, err := resolve(content)
				return pastedImagesResolvedMsg{content: content, images: images, handled: handled, err: err}
			}
		}
		return m, m.insertPastedText(msg.Content)

	case pastedImagesResolvedMsg:
		if m.panel != nil || m.hasBlockingPrompt() {
			return m, nil
		}
		if !msg.handled {
			return m, m.insertPastedText(msg.content)
		}
		if msg.err != nil {
			m.status = "image paste failed: " + msg.err.Error()
			return m, nil
		}
		for _, image := range msg.images {
			m.input.InsertImage(image)
		}
		m.status = fmt.Sprintf("attached %d image(s)", len(msg.images))
		m.clearHistorySelection()
		m.clearCompletions()
		m.rebuild()
		return m, m.refreshSpelling()

	case slashCommandsLoadedMsg:
		m.slashCommands = normalizeSlashCommands(msg.commands)
		if m.hasBlockingPrompt() || m.panel != nil {
			return m, nil
		}
		m.updateSlashMatches()
		m.rebuild()
		return m, nil

	case atFilesLoadedMsg:
		if m.hasBlockingPrompt() || m.panel != nil {
			return m, nil
		}
		m.applyAtMatches(msg)
		m.rebuild()
		return m, nil

	case spellingCheckedMsg:
		if msg.id != m.spellingCheckID || msg.text != m.input.Value {
			return m, nil
		}
		m.spellingIssues = normalizeSpellingIssues(msg.text, msg.issues)
		m.rebuild()
		return m, nil

	case spellingSuggestionsMsg:
		if msg.err != nil {
			m.status = "spell suggestions failed: " + msg.err.Error()
			return m, nil
		}
		if !m.spellingIssueCurrent(msg.target) {
			return m, nil
		}
		m.spellingTarget = msg.target
		m.spellingSuggestions = append([]string(nil), msg.suggestions...)
		m.spellingIndex = 0
		if len(m.spellingSuggestions) == 0 {
			m.status = "没有拼写候选"
		}
		m.clearSlashMatches()
		m.clearAtMatches()
		m.rebuild()
		return m, nil

	case clipboardImagesMsg:
		if m.panel != nil || m.hasBlockingPrompt() {
			return m, nil
		}
		if msg.err != nil {
			m.status = "image paste failed: " + msg.err.Error()
			return m, nil
		}
		if len(msg.images) == 0 {
			m.status = "clipboard has no supported image"
			return m, nil
		}
		for _, image := range msg.images {
			m.input.InsertImage(image)
		}
		m.status = fmt.Sprintf("attached %d image(s)", len(msg.images))
		m.clearHistorySelection()
		m.clearCompletions()
		m.rebuild()
		return m, m.refreshSpelling()

	case clipboardCopyResultMsg:
		switch {
		case msg.text != "":
			m.copyHint = fmt.Sprintf("OSC52 sent · %d chars · Ctrl+G native copy", msg.chars)
		case msg.copied:
			m.copyHint = fmt.Sprintf("✓ copied %d chars (clipboard)", msg.chars)
		default:
			m.copyHint = "Selection too large · Ctrl+G native copy"
		}
		const ttl = 3 * time.Second
		m.copyUntil = time.Now().Add(ttl)
		return m, tea.Batch(msg.terminalCmd(), tea.Tick(ttl, func(time.Time) tea.Msg { return copyHintExpired{} }))
	case copyHintExpired:
		if !time.Now().Before(m.copyUntil) {
			m.copyHint = ""
		}
	case tea.MouseWheelMsg:
		if m.approval != nil && m.approval.expanded {
			if msg.Button == tea.MouseWheelUp {
				return m.handleApprovalKey(tea.KeyPressMsg{Code: tea.KeyUp})
			}
			if msg.Button == tea.MouseWheelDown {
				return m.handleApprovalKey(tea.KeyPressMsg{Code: tea.KeyDown})
			}
		}
		switch msg.Button {
		case tea.MouseWheelUp:
			m.scroll(-1)
		case tea.MouseWheelDown:
			m.scroll(1)
		}

	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			return m, m.onPress(msg.X, msg.Y)
		}

	case tea.MouseMotionMsg:
		if m.selecting {
			return m, m.onDrag(msg.X, msg.Y)
		}

	case tea.MouseReleaseMsg:
		if m.selecting {
			m.selecting = false
			m.autoScroll = 0
			m.autoScrollTicks = 0
			if cmd, handled := m.resolvePendingToggle(); handled {
				return m, cmd
			}
			return m, m.copySelection()
		}

	case autoScrollTickMsg:
		if m.selecting && m.autoScroll != 0 {
			m.autoScrollTicks++
			if m.autoScrollTicks > maxAutoScrollTicksWithoutDrag {
				m.autoScroll = 0
				m.autoScrolling = false
				m.clearSelection()
				return m, nil
			}
			m.scroll(m.autoScroll)
			edge := m.viewOffset()
			if m.autoScroll > 0 {
				edge = m.viewOffset() + m.vpHeight() - 1
			}
			m.selEnd = m.cellAt(edge, m.dragCol)
			return m, m.autoScrollTick()
		}
		m.autoScrolling = false

	case streamTickMsg:
		if m.streaming {
			m.streamIdx += 4
			if m.streamIdx >= len(m.streamRunes) {
				m.streamIdx = len(m.streamRunes)
				m.finishStream()
			}
			m.rebuild()
			if m.streaming {
				return m, m.tick()
			}
			return m, m.flushQueuedInput()
		}

	case spinnerTickMsg:
		if !m.busy && !m.streaming {
			m.spinnerRunning = false
			return m, nil
		}
		m.spinnerFrame++
		return m, m.spinnerTick()

	case streamRenderTickMsg:
		if m.streamRenderPending {
			wasAtBottom := m.atBottom()
			m.rebuild()
			m.streamRenderPending = false
			if wasAtBottom {
				m.follow = true
				m.unseen = 0
			}
			m.clampScroll()
		}
		if !m.busy {
			m.streamRenderTicking = false
			return m, nil
		}
		return m, m.streamRenderTick()

	case UpdateMsg:
		return m.applyHostUpdate(msg.Update)

	case statusExpireMsg:
		if m.status == msg.status && m.status == m.statusExpiresText && !m.statusExpiresAt.IsZero() && !time.Now().Before(m.statusExpiresAt) {
			m.status = ""
			m.statusExpiresAt = time.Time{}
			m.statusExpiresText = ""
		}

	case toolPermissionResolvedMsg:
		if msg.toolID == "" {
			return m, nil
		}
		changed := false
		for i := range m.entries {
			node, nodeIndex, ok := toolNodeFromEntry(m.entries[i])
			if ok && node.Call.ID == msg.toolID {
				node.Permission = msg.permission
				setEntryToolNode(&m.entries[i], nodeIndex, node)
				changed = true
			}
		}
		if changed {
			m.rebuild()
		}
		return m, nil

	case toolArtifactLoadedMsg:
		delete(m.toolArtifactLoading, msg.path)
		entry := toolArtifactCacheEntry{text: msg.text, err: msg.err}
		m.toolArtifactCache[msg.path] = entry
		changed := false
		for i := range m.entries {
			node, nodeIndex, ok := toolNodeFromEntry(m.entries[i])
			if ok && node.Call.ArtifactPath == msg.path {
				node.Call.ArtifactText = entry.text
				node.Call.ArtifactErr = entry.err
				node.Call.ArtifactRead = true
				setEntryToolNode(&m.entries[i], nodeIndex, node)
				changed = true
			}
		}
		if changed {
			m.rebuild()
		}
		return m, nil

	case RequestToolApprovalMsg:
		m.clearSelection()
		m.overlayModel.openApproval(pendingApproval{request: msg.Request, respond: msg.Respond})
		m.clearCompletions()
		m.follow = true
		m.unseen = 0
		m.rebuild()

	case CancelToolApprovalMsg:
		if m.overlayModel.cancelApproval(msg.ID) {
			m.rebuild()
		}

	case RequestHumanPromptMsg:
		req := normalizeHumanPromptRequest(msg.Request)
		selected := req.DefaultIndex
		if selected < 0 && len(req.Options) > 0 {
			selected = 0
		}
		m.clearSelection()
		m.overlayModel.openHumanPrompt(pendingHumanPrompt{request: req, respond: msg.Respond, selected: selected})
		m.clearCompletions()
		m.follow = true
		m.unseen = 0
		m.rebuild()

	case CancelHumanPromptMsg:
		if m.overlayModel.cancelHumanPrompt(msg.ID) {
			m.rebuild()
		}

	case RequestHumanTextMsg:
		req := normalizeHumanTextRequest(msg.Request)
		input := InputBlock{}
		if req.Default != "" {
			input.Insert(req.Default)
		}
		m.clearSelection()
		m.overlayModel.openHumanText(pendingHumanText{request: req, respond: msg.Respond, input: input})
		m.clearCompletions()
		m.follow = true
		m.unseen = 0
		m.rebuild()

	case CancelHumanTextMsg:
		if m.overlayModel.cancelHumanText(msg.ID) {
			m.rebuild()
		}
	}

	return m, nil
}

func (m Model) applyHostUpdate(update Update) (tea.Model, tea.Cmd) {
	switch update := update.(type) {
	case AppendEntryUpdate:
		return m.appendHostEntry(update.Entry)
	case UpsertEntryUpdate:
		if update.Entry.Streaming {
			// Update the data now (cheap) but defer the rebuild (which for a
			// markdown entry means a full glamour parse) to the next
			// streamRenderTickMsg, so a fast token stream doesn't reparse the
			// growing reply on every single delta. The final, non-streaming
			// upsert at message_end always takes the immediate path below.
			m.upsertEntry(update.Entry)
			m.streamRenderPending = true
			return m, m.ensureStreamRenderRunning()
		}
		wasAtBottom := m.atBottom()
		added := m.upsertEntry(update.Entry)
		m.rebuild()
		if wasAtBottom || m.follow {
			m.follow = true
			m.unseen = 0
		} else if added {
			m.unseen++
		}
		m.clampScroll()
		return m, nil
	case RemoveEntryUpdate:
		if m.removeEntry(update.ID) {
			m.rebuild()
			m.clampScroll()
		}
		return m, nil
	case ReplaceEntriesUpdate:
		if update.InfoCardLines != nil {
			m.infoCardLines = cleanInfoCardLines(update.InfoCardLines)
		}
		m.entries = nil
		m.clearSelection()
		for _, entry := range update.Entries {
			m.appendEntry(entry)
		}
		m.follow = true
		m.unseen = 0
		m.rebuild()
		m.clampScroll()
		return m, nil
	case ClearEntriesUpdate:
		m.entries = nil
		m.blockRenderCache = make(map[string]blockRenderCacheEntry)
		m.clearSelection()
		m.follow = true
		m.unseen = 0
		m.rebuild()
		return m, nil
	case SetTodoListUpdate:
		m.todos = normalizeTodos(update.Items)
		m.todosCurrent = (m.busy || m.streaming) && hasOutstandingTodos(m.todos)
		m.clampScroll()
		return m, nil
	case ShowPanelUpdate:
		m.openHostPanel(update.Panel, false)
		return m, nil
	case RefreshPanelUpdate:
		m.openHostPanel(update.Panel, true)
		return m, nil
	case ClosePanelUpdate:
		if m.overlayModel.closePanel(update.ID) {
			m.clearSelection()
			m.rebuild()
		}
		return m, nil
	case SetStatusUpdate:
		m.status = update.Status
		m.statusExpiresAt = time.Time{}
		m.statusExpiresText = ""
		if update.Status != "" && update.TTL > 0 {
			m.statusExpiresAt = time.Now().Add(update.TTL)
			m.statusExpiresText = update.Status
			return m, tea.Tick(update.TTL, func(time.Time) tea.Msg {
				return statusExpireMsg{status: update.Status}
			})
		}
		return m, nil
	case SetBusyUpdate:
		if update.Busy != m.busy {
			m.todosCurrent = false
		}
		m.busy = update.Busy
		m.clampScroll()
		return m, batchCmds(m.flushQueuedInput(), m.ensureSpinnerRunning())
	case SetFooterUpdate:
		m.footer = update.Footer
		return m, nil
	default:
		return m, nil
	}
}

func (m Model) appendHostEntry(entry Entry) (tea.Model, tea.Cmd) {
	entry = cloneEntry(entry)
	wasAtBottom := m.atBottom()
	added := m.appendEntry(entry)
	m.rebuild()
	if wasAtBottom || m.follow {
		m.follow = true
		m.unseen = 0
		m.clampScroll()
	} else {
		m.follow = false
		if added {
			m.unseen++
		}
		m.clampScroll()
	}
	return m, batchCmds(m.toolPermissionCmd(entry), m.loadExpandedToolArtifactsCmd())
}

func (m *Model) openHostPanel(panel Panel, refresh bool) {
	panel = normalizePanel(panel)
	if refresh {
		m.overlayModel.refreshPanel(panel)
	} else {
		m.overlayModel.openPanel(panel)
	}
	m.clearCompletions()
	m.clearSelection()
	m.rebuild()
	m.ensurePanelSelectionVisible()
	m.rebuild()
}

func (m *Model) insertPastedText(content string) tea.Cmd {
	m.input.InsertPaste(content)
	m.clearHistorySelection()
	cmd := m.refreshCompletions()
	m.rebuild()
	return cmd
}

func (m *Model) insertKeyText(text string) {
	text = normalizeInputText(text)
	if text == "" {
		return
	}
	if m.coalesceIMEText(text) {
		return
	}

	m.input.Insert(text)
	if isASCIICompositionText(text) {
		m.imeTail = text
		m.imeActive = utf8.RuneCountInString(text) > 1
		return
	}
	m.resetIMEState()
}

func (m *Model) coalesceIMEText(text string) bool {
	if m.imeTail == "" || m.input.Cursor != m.input.Len() || !strings.HasSuffix(m.input.Value, m.imeTail) {
		m.resetIMEState()
		return false
	}

	tail := m.imeTail
	switch {
	case isASCIICompositionText(tail) && isASCIICompositionText(text) && text != tail && hasPrefixEither(text, tail):
		m.input.ReplaceBeforeCursor(utf8.RuneCountInString(tail), text)
	case isASCIICompositionText(tail) && containsHan(text) && (m.imeActive || utf8.RuneCountInString(tail) > 1):
		m.input.ReplaceBeforeCursor(utf8.RuneCountInString(tail), text)
	case m.imeActive && containsHan(tail) && containsHan(text):
		if strings.HasPrefix(tail, text) {
			return true
		}
		m.input.ReplaceBeforeCursor(utf8.RuneCountInString(tail), text)
	default:
		m.resetIMEState()
		return false
	}

	m.imeTail = text
	m.imeActive = true
	return true
}

func (m *Model) resetIMEState() {
	m.imeTail = ""
	m.imeActive = false
}

func hasPrefixEither(a, b string) bool {
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func isASCIICompositionText(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r == '\'' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			continue
		}
		return false
	}
	return true
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func (m *Model) appendEntry(entry Entry) bool {
	entry = normalizeEntry(entry)
	node, _, isTool := toolNodeFromEntry(entry)
	if isTool && node.Call.ID != "" {
		for i := range m.entries {
			current, nodeIndex, ok := toolNodeFromEntry(m.entries[i])
			if ok && current.Call.ID == node.Call.ID {
				setEntryToolNode(&m.entries[i], nodeIndex, mergeToolNode(current, node))
				return false
			}
		}
	}
	m.entries = append(m.entries, entry)
	return true
}

func (m *Model) upsertEntry(entry Entry) bool {
	entry = normalizeEntry(entry)
	if entry.ID != "" {
		for i := range m.entries {
			if m.entries[i].ID == entry.ID {
				m.entries[i] = entry
				return false
			}
		}
	}
	return m.appendEntry(entry)
}

func (m *Model) removeEntry(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	for i := range m.entries {
		if m.entries[i].ID != id {
			continue
		}
		copy(m.entries[i:], m.entries[i+1:])
		m.entries = m.entries[:len(m.entries)-1]
		return true
	}
	return false
}

func (m *Model) toggleLatestToolExpansion() bool {
	for i := len(m.entries) - 1; i >= 0; i-- {
		node, _, ok := toolNodeFromEntry(m.entries[i])
		if !ok || node.Call.NoCollapse {
			continue
		}
		// A batched tool folds/unfolds as one group; toggle the group's first
		// message, whose Expanded flag is the group's collapse state.
		gi := m.batchGroupStart(i)
		setEntryExpanded(&m.entries[gi], !entryExpanded(m.entries[gi]))
		return true
	}
	return false
}

// batchGroupLen returns how many consecutive messages starting at idx belong to
// the same parallel batch (shared non-empty ToolBatchID). Returns 1 for a
// single (non-batched) tool or non-tool message.
func (m *Model) batchGroupLen(idx int) int {
	node, _, ok := toolNodeFromEntry(m.entries[idx])
	if !ok || node.Call.BatchID == "" {
		return 1
	}
	id := node.Call.BatchID
	n := 1
	for idx+n < len(m.entries) {
		next, _, nextOK := toolNodeFromEntry(m.entries[idx+n])
		if !nextOK || next.Call.BatchID != id {
			break
		}
		n++
	}
	return n
}

// batchGroupStart returns the index of the first message in idx's batch group,
// or idx itself when it is not part of a batch.
func (m *Model) batchGroupStart(idx int) int {
	node, _, ok := toolNodeFromEntry(m.entries[idx])
	if !ok || node.Call.BatchID == "" {
		return idx
	}
	id := node.Call.BatchID
	for idx > 0 {
		previous, _, previousOK := toolNodeFromEntry(m.entries[idx-1])
		if !previousOK || previous.Call.BatchID != id {
			break
		}
		idx--
	}
	return idx
}

func toolGroupBlockFrom(group []Entry) ToolGroupBlock {
	calls := make([]ToolCall, 0, len(group))
	for _, entry := range group {
		node, _, ok := toolNodeFromEntry(entry)
		if ok {
			calls = append(calls, node.Call)
		}
	}
	return ToolGroupBlock{Calls: calls, Expanded: entryExpanded(group[0])}
}

func mergeToolNode(base, update ToolNode) ToolNode {
	if update.Call.Name != "" {
		base.Call.Name = update.Call.Name
	}
	if update.Call.Summary != "" && (!base.Call.Done || update.Call.Done) {
		base.Call.Summary = update.Call.Summary
	}
	if update.Call.Detail != "" {
		base.Call.Detail = update.Call.Detail
	}
	if update.Call.Input != "" {
		base.Call.Input = update.Call.Input
	}
	if update.Call.Output != "" {
		base.Call.Output = update.Call.Output
	}
	if update.Permission != ToolPermissionUnknown {
		base.Permission = update.Permission
	}
	if update.Call.ArtifactID != "" {
		base.Call.ArtifactID = update.Call.ArtifactID
	}
	if update.Call.ArtifactPath != "" {
		if base.Call.ArtifactPath != "" && base.Call.ArtifactPath != update.Call.ArtifactPath {
			base.Call.ArtifactText = ""
			base.Call.ArtifactErr = ""
			base.Call.ArtifactRead = false
		}
		base.Call.ArtifactPath = update.Call.ArtifactPath
	}
	if update.Call.ArtifactRead {
		base.Call.ArtifactText = update.Call.ArtifactText
		base.Call.ArtifactErr = update.Call.ArtifactErr
		base.Call.ArtifactRead = true
	}
	base.Call.Truncated = base.Call.Truncated || update.Call.Truncated
	if update.Call.BatchSize > 0 {
		base.Call.BatchSize = update.Call.BatchSize
	}
	if update.Call.BatchID != "" {
		base.Call.BatchID = update.Call.BatchID
	}
	if update.Call.Code != "" {
		base.Call.Code = update.Call.Code
	}
	if update.Call.Language != "" {
		base.Call.Language = update.Call.Language
	}
	base.Call.Error = base.Call.Error || update.Call.Error
	base.Call.Done = base.Call.Done || update.Call.Done
	base.Call.NoCollapse = base.Call.NoCollapse || update.Call.NoCollapse
	base.Expanded = base.Expanded || update.Expanded
	return base
}

func normalizeEntry(entry Entry) Entry {
	entry = cloneEntry(entry)
	if entry.ID == "" {
		if node, _, ok := toolNodeFromEntry(entry); ok {
			entry.ID = strings.TrimSpace(node.Call.ID)
		}
	}
	return entry
}

func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = !m.disableAltScreen
	if m.disableMouse || m.nativeSelection {
		v.MouseMode = tea.MouseModeNone
	} else {
		v.MouseMode = tea.MouseModeCellMotion
	}
	_, cursorRow, caretX := m.input.RenderSpelling(m.inputRenderWidth(), m.inputRows(), m.spellingIssues)
	if m.search != nil {
		caretX, cursorRow = min(m.width-1, 2+ansi.StringWidth(m.search.query)), 0
	} else if m.hasBlockingPrompt() {
		caretX, cursorRow = 0, 0
	}
	v.Cursor = tea.NewCursor(caretX, m.vpHeight()+m.approvalPanelHeight()+m.humanPromptPanelHeight()+m.completionPanelHeight()+m.todoPanelHeight()+m.queuedPanelHeight()+3+cursorRow)
	return v
}

// inputRows is the number of rows the input area currently occupies: the visual
// wrapped line count clamped to [1, maxInputRows]. Blocking prompt modes use a
// single placeholder line.
func (m *Model) inputRows() int {
	if m.hasBlockingPrompt() || m.panel != nil {
		return 1
	}
	return clamp(m.input.VisualLineCount(m.inputRenderWidth()), 1, maxInputRows)
}

func (m *Model) bottomFixedRows() int {
	return bottomFixedRowsBase + m.inputRows()
}

func (m *Model) vpHeight() int {
	return max(m.minViewportRows(), m.height-m.bottomFixedRows()-m.approvalPanelHeight()-m.humanPromptPanelHeight()-m.completionPanelHeight()-m.todoPanelHeight()-m.queuedPanelHeight())
}
func (m *Model) approvalPanelHeight() int {
	return len(m.approvalPanelLines())
}
func (m *Model) humanPromptPanelHeight() int {
	return len(m.humanPromptPanelLines())
}
func (m *Model) completionPanelHeight() int {
	return len(m.completionPanelLines())
}
func (m *Model) todoPanelHeight() int {
	return len(m.todoPanelLines())
}
func (m *Model) queuedPanelHeight() int {
	return len(m.queuedPanelLines())
}
func (m *Model) showJumpPanel() bool {
	if m.panel != nil {
		return false
	}
	if m.vpHeight() <= m.minViewportRows() {
		return false
	}
	return !m.atBottom()
}

func (m *Model) minViewportRows() int {
	if m.height <= m.bottomFixedRows() {
		return 0
	}
	return minViewportRows
}

func (m *Model) hasBlockingPrompt() bool {
	return m.search != nil || m.approval != nil || m.humanPrompt != nil || m.humanText != nil
}
func (m *Model) maxOffset() int {
	if m.panel != nil {
		return max(0, len(m.panelLines)-m.vpHeight())
	}
	return max(0, len(m.lines)-m.vpHeight())
}
func (m *Model) viewOffset() int {
	if m.panel != nil {
		return m.panelOffset
	}
	return m.yOffset
}
func (m *Model) atBottom() bool { return m.viewOffset() >= m.maxOffset() }

func (m *Model) scroll(n int) {
	if m.panel != nil {
		m.panelOffset = clamp(m.panelOffset+n, 0, m.maxOffset())
		// Keep Enter bound to a visible row when paging or using the wheel.
		if len(m.panel.Lines) == 0 && len(m.panelRowLines) > 0 {
			top := m.panelOffset - m.panelRowLines[0]
			selected := clamp(m.panelSelected, top, top+max(1, m.vpHeight())-1)
			selected = clamp(selected, 0, len(m.panelRowLines)-1)
			if selected != m.panelSelected {
				m.panelSelected = selected
				m.panelLines = m.buildPanelLines()
			}
		}
		return
	}
	before := m.yOffset
	m.yOffset = clamp(m.yOffset+n, 0, m.maxOffset())
	if m.yOffset < before {
		m.follow = false
	} else {
		m.follow = m.atBottom()
	}
	if m.follow {
		m.unseen = 0
	}
}

func (m *Model) jumpToBottom() {
	m.clearSelection()
	m.follow = true
	m.autoScroll = 0
	m.unseen = 0
	m.clampScroll()
}

func (m *Model) rebuild() {
	m.lines, m.gutters, m.copyBlocks, m.headers = m.buildTranscript()
	m.panelLines = m.buildPanelLines()
	if m.search != nil && !m.search.history {
		selected := -1
		if s := m.search; len(s.matches) > 0 {
			selected = s.matches[s.index]
		}
		m.findMatches()
		if selected >= 0 {
			for i, li := range m.search.matches {
				if li == selected {
					m.search.index = i
					m.showMatch()
					break
				}
			}
		}
	}
	m.clampSelection()
	m.clampScroll()
}

func (m *Model) gutterAt(li int) int {
	if m.panel != nil {
		return 0
	}
	if li >= 0 && li < len(m.gutters) {
		return m.gutters[li]
	}
	return 0
}

func (m *Model) clampScroll() {
	if m.panel != nil {
		m.panelOffset = clamp(m.panelOffset, 0, m.maxOffset())
		return
	}
	if m.follow && !m.selecting {
		m.yOffset = m.maxOffset()
	} else {
		m.yOffset = clamp(m.yOffset, 0, m.maxOffset())
	}
}

func (m *Model) buildTranscript() ([]string, []int, []string, map[int]int) {
	width := max(m.width, 1)
	contentWidth := max(1, width-2)
	ctx := RenderContext{ContentWidth: contentWidth, Markdown: m.markdownRendererForWidth(contentWidth)}
	var lines []string
	var gutters []int
	var copyBlocks []string
	m.wrapSpaces = make(map[int]string)
	addLine := func(line RenderedLine) {
		if line.SoftWrap {
			m.wrapSpaces[len(lines)] = line.WrapSpace
		}
		lines = append(lines, line.Text)
		gutters = append(gutters, line.Gutter)
		copyBlocks = append(copyBlocks, line.CopyBlock)
	}
	headers := map[int]int{}
	addGap := func() {
		for range m.blockGap {
			lines = append(lines, "")
			gutters = append(gutters, 0)
			copyBlocks = append(copyBlocks, "")
		}
	}

	if len(m.infoCardLines) > 0 {
		for _, line := range (CardBlock{Lines: m.infoCardLines}).RenderWidth(width) {
			lines = append(lines, line)
			gutters = append(gutters, 0)
			copyBlocks = append(copyBlocks, "")
		}
		if len(m.entries) > 0 || m.streaming {
			addGap()
		}
	}

	for idx := 0; idx < len(m.entries); {
		entry := m.entries[idx]
		startLine := len(lines)

		if groupLen := m.batchGroupLen(idx); groupLen > 1 {
			for offset, line := range m.renderGroupLines(idx, groupLen, ctx) {
				// Only the first (header) line is a header: clicking it toggles
				// the whole group via the group's first message.
				if offset == 0 {
					headers[startLine] = idx
				}
				addLine(line)
			}
			idx += groupLen
			if idx < len(m.entries) {
				addGap()
			}
			continue
		}

		rendered := m.renderEntryLines(entry, idx, ctx)
		tool, _, hasTool := toolNodeFromEntry(entry)
		_, _, hasThinking := thinkingNodeFromEntry(entry)
		expanded := entryExpanded(entry)
		for offset, line := range rendered {
			if (hasThinking || hasTool) && !tool.Call.NoCollapse && (offset == 0 || expanded) {
				headers[startLine+offset] = idx
			}
			addLine(line)
		}
		idx++
		if idx < len(m.entries) {
			addGap()
		}
	}
	if m.streaming {
		if len(lines) > 0 {
			addGap()
		}
		block := TextBlock{
			Marker: streamingAssistantMarkerStyle.Render("● "),
			Text:   string(m.streamRunes[:m.streamIdx]),
		}.Render(ctx)
		for _, line := range block.Lines {
			addLine(line)
		}
		lines, gutters = append(lines, "  "+dimStyle.Render("┄ streaming…")), append(gutters, 2)
		copyBlocks = append(copyBlocks, "")
	}
	for len(lines) > 0 && strings.TrimSpace(ansi.Strip(lines[len(lines)-1])) == "" {
		lines, gutters = lines[:len(lines)-1], gutters[:len(gutters)-1]
		copyBlocks = copyBlocks[:len(copyBlocks)-1]
	}
	return lines, gutters, copyBlocks, headers
}

func (m *Model) buildPanelLines() []string {
	if m.panel == nil {
		m.panelRowLines = nil
		return nil
	}
	m.panelRowLines = nil
	width := max(1, m.width)
	innerWidth := max(1, width-4)
	panel := *m.panel
	var body []string
	title := strings.TrimSpace(panel.Title)
	if title == "" {
		title = "Panel"
	}
	body = append(body, panelTitleStyle.Render(title))
	if subtitle := strings.TrimSpace(panel.Subtitle); subtitle != "" {
		body = append(body, dimStyle.Render(ansi.Truncate(subtitle, innerWidth, "…")))
	}
	if len(panel.Lines) > 0 {
		body = append(body, "")
	}
	body = append(body, panelBodyLines(panel.Lines, innerWidth, panel.Markdown)...)
	if len(panel.Rows) > 0 {
		if len(panel.Lines) > 0 {
			body = append(body, "")
		}
		for i, row := range panel.Rows {
			m.panelRowLines = append(m.panelRowLines, len(body)+1)
			body = append(body, panelRowLine(row, i, m.panelSelected, innerWidth))
		}
	}
	footer := strings.TrimSpace(panel.Footer)
	if footer == "" {
		if len(panel.Rows) > 0 {
			footer = "[up/down] select  [enter] open  [esc/q] close"
		} else {
			footer = "[esc/q] close  [up/down] scroll"
		}
	}
	body = append(body, "", dimStyle.Render(footer))
	return CardBlock{Lines: body}.RenderWidth(width)
}

func panelBodyLines(lines []string, width int, renderMarkdown bool) []string {
	width = max(1, width)
	var renderer MarkdownRenderer
	if renderMarkdown {
		renderer = markdownRenderer(width)
	}
	var out []string
	for i := 0; i < len(lines); {
		if strings.TrimSpace(lines[i]) == "" {
			out = append(out, "")
			i++
			continue
		}

		block := []string{lines[i]}
		if panelLineStartsCodeFence(lines[i]) {
			i++
			for i < len(lines) {
				block = append(block, lines[i])
				if panelLineStartsCodeFence(lines[i]) {
					i++
					break
				}
				i++
			}
		} else {
			i++
			for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
				block = append(block, lines[i])
				i++
			}
		}

		if renderMarkdown && panelBlockLooksMarkdown(block) {
			out = append(out, panelMarkdownLines(renderer, strings.Join(block, "\n"), width)...)
		} else {
			for _, raw := range block {
				out = append(out, panelPlainLines(raw, width)...)
			}
		}
	}
	return out
}

func panelPlainLines(raw string, width int) []string {
	raw = panelStylePlainLine(raw)
	wrapped := ansi.Wrap(raw, width, "")
	if wrapped == "" {
		return []string{""}
	}
	return strings.Split(strings.TrimSuffix(wrapped, "\n"), "\n")
}

func panelStylePlainLine(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return raw
	}
	if strings.HasPrefix(trimmed, "+-- ") {
		return panelSectionStyle.Render(raw)
	}
	if panelLooksLikeSectionHeading(raw) {
		return panelSectionStyle.Render(raw)
	}
	return raw
}

func panelLooksLikeSectionHeading(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed != raw {
		return false
	}
	if strings.ContainsAny(trimmed, ":|[]{}()") || strings.Contains(trimmed, "->") {
		return false
	}
	if strings.HasPrefix(trimmed, "#") || panelLineStartsMarkdownBlock(trimmed) {
		return false
	}
	words := strings.Fields(trimmed)
	return len(words) > 0 && len(words) <= 4 && len(trimmed) <= 48
}

func panelMarkdownLines(renderer MarkdownRenderer, source string, width int) []string {
	rendered, err := renderMarkdownWithBorderedTables(renderer, source, width)
	if err != nil {
		var out []string
		for _, line := range strings.Split(source, "\n") {
			out = append(out, panelPlainLines(line, width)...)
		}
		return out
	}
	rendered = strings.TrimRight(rendered, "\n")
	if rendered == "" {
		return nil
	}
	lines := strings.Split(rendered, "\n")
	for i, line := range lines {
		if heading, ok := panelMarkdownHeadingText(line); ok {
			lines[i] = panelSectionStyle.Render(heading)
		}
	}
	return lines
}

func panelBlockLooksMarkdown(lines []string) bool {
	for _, line := range lines {
		if panelLineStartsMarkdownBlock(line) || panelLineHasInlineMarkdown(line) {
			return true
		}
	}
	return false
}

func panelLineStartsMarkdownBlock(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "> ") || panelLineStartsCodeFence(trimmed) {
		return true
	}
	if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
		return true
	}
	if len(trimmed) >= 3 && trimmed[0] >= '0' && trimmed[0] <= '9' {
		for i := 1; i < len(trimmed); i++ {
			if trimmed[i] == '.' && i+1 < len(trimmed) && trimmed[i+1] == ' ' {
				return true
			}
			if trimmed[i] < '0' || trimmed[i] > '9' {
				break
			}
		}
	}
	if strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") {
		return true
	}
	return false
}

func panelLineStartsCodeFence(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "```")
}

func panelLineHasInlineMarkdown(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	return strings.Contains(trimmed, "**") ||
		strings.Contains(trimmed, "__") ||
		strings.Contains(trimmed, "`") ||
		strings.Contains(trimmed, "](")
}

func panelMarkdownHeadingText(line string) (string, bool) {
	trimmed := strings.TrimSpace(ansi.Strip(line))
	if !strings.HasPrefix(trimmed, "#") {
		return "", false
	}
	markers := 0
	for markers < len(trimmed) && trimmed[markers] == '#' {
		markers++
	}
	if markers == 0 || markers > 6 || markers >= len(trimmed) || trimmed[markers] != ' ' {
		return "", false
	}
	text := strings.TrimSpace(trimmed[markers:])
	return text, text != ""
}

func panelRowLine(row PanelRow, idx, selected, width int) string {
	label := strings.TrimSpace(row.Label)
	if label == "" {
		label = strings.TrimSpace(row.Value)
	}
	if label == "" {
		label = fmt.Sprintf("item %d", idx+1)
	}
	prefix := "  "
	if idx == selected {
		prefix = "> "
	}
	line := prefix + label
	if detail := strings.TrimSpace(row.Detail); detail != "" {
		space := max(1, width-ansi.StringWidth(ansi.Strip(line))-ansi.StringWidth(detail))
		line += strings.Repeat(" ", space) + detail
	}
	line = ansi.Truncate(line, max(1, width), "…")
	if idx == selected {
		return selStyle.Render(fitLine(line, width))
	}
	return line
}

func (m *Model) blockFromEntry(entry Entry) Block {
	for _, factory := range m.blockFactories {
		if block, ok := factory(entry); ok {
			return block
		}
	}
	return defaultBlockFromEntry(entry)
}

// renderEntryLines renders entry, reusing the last rendered lines from
// blockRenderCache when neither the entry's content nor the content width
// have changed since. Streaming entries skip the cache entirely since their
// content is expected to change on every call.
func (m *Model) renderEntryLines(entry Entry, idx int, ctx RenderContext) []RenderedLine {
	if entry.Streaming {
		return m.blockFromEntry(entry).Render(ctx).Lines
	}
	key := entry.ID
	if key == "" {
		key = "idx:" + strconv.Itoa(idx)
	}
	return m.cachedRenderLines(key, ctx.ContentWidth, []Entry{entry}, func() []RenderedLine {
		return m.blockFromEntry(entry).Render(ctx).Lines
	})
}

// renderGroupLines renders the batched-tool-call group m.entries[idx:idx+groupLen]
// as one block, going through the same cache as renderEntryLines.
func (m *Model) renderGroupLines(idx, groupLen int, ctx RenderContext) []RenderedLine {
	group := m.entries[idx : idx+groupLen]
	key := "group:" + group[0].ID
	if group[0].ID == "" {
		key = "group:idx:" + strconv.Itoa(idx)
	}
	return m.cachedRenderLines(key, ctx.ContentWidth, group, func() []RenderedLine {
		return toolGroupBlockFrom(group).Render(ctx).Lines
	})
}

// cachedRenderLines returns render() reused from blockRenderCache when the
// last render under key used the same content width and an equal (by
// reflect.DeepEqual) snapshot of entries — a structural comparison rather
// than hand-picked fields, so it stays correct as Node kinds gain new
// fields, and it's cheaper than serializing entries to a string on every
// check since there's no string to build or escape.
//
// The snapshot stored on a miss must be cloned via cloneEntry, not just a
// shallow slice copy: Entry.Nodes is itself a slice, and expand/collapse
// mutates it in place (entry.Nodes[index] = tool, see setEntryExpanded) — a
// shallow copy would keep sharing that backing array, so the "old" snapshot
// would silently pick up the mutation too and DeepEqual would never see a
// difference.
func (m *Model) cachedRenderLines(key string, width int, entries []Entry, render func() []RenderedLine) []RenderedLine {
	if cached, ok := m.blockRenderCache[key]; ok && cached.width == width && reflect.DeepEqual(cached.entries, entries) {
		return cached.lines
	}
	lines := render()
	snapshot := make([]Entry, len(entries))
	for i, entry := range entries {
		snapshot[i] = cloneEntry(entry)
	}
	m.blockRenderCache[key] = blockRenderCacheEntry{
		entries: snapshot,
		width:   width,
		lines:   lines,
	}
	return lines
}

// markdownRendererForWidth memoizes markdownRenderer by content width so
// buildTranscript doesn't reconstruct a glamour.TermRenderer (style config +
// chroma lexer setup) on every redraw.
func (m *Model) markdownRendererForWidth(width int) *glamour.TermRenderer {
	if r, ok := m.markdownRenderers[width]; ok {
		return r
	}
	r := markdownRenderer(width)
	m.markdownRenderers[width] = r
	return r
}

func (m *Model) render() string {
	h := m.vpHeight()
	sourceLines := m.lines
	offset := m.yOffset
	if m.panel != nil {
		sourceLines = m.panelLines
		offset = m.panelOffset
	}
	window := make([]string, 0, h)
	for i := range h {
		li := offset + i
		if li < len(sourceLines) {
			line := sourceLines[li]
			if s := m.search; s != nil && !s.history && len(s.matches) > 0 && li == s.matches[s.index] {
				line = selStyle.Render(ansi.Strip(line))
			} else if m.hasSelection() {
				line = m.highlightLine(li)
			}
			window = append(window, fitLine(line, m.width))
		} else {
			window = append(window, fitLine("", m.width))
		}
	}
	view := strings.Join(window, "\n")

	inputLines, _, _ := m.input.RenderSpelling(m.inputRenderWidth(), m.inputRows(), m.spellingIssues)
	if m.search != nil {
		q := m.search.query
		if w := ansi.StringWidth(q); w > m.width-3 {
			q = ansi.TruncateLeft(q, w-m.width+3, "")
		}
		inputLines = []string{"/ " + q}
	} else if m.approval != nil {
		inputLines = []string{fitLine(dimStyle.Render(" approval pending "), m.inputRenderWidth())}
	} else if m.panel != nil {
		inputLines = []string{fitLine(dimStyle.Render(" panel open "), m.inputRenderWidth())}
	} else if m.humanPrompt != nil || m.humanText != nil {
		inputLines = []string{fitLine(dimStyle.Render(" human input pending "), m.inputRenderWidth())}
	}
	for i := range inputLines {
		inputLines[i] = clearToEndOfLine(inputLines[i])
	}
	state := "○ idle"
	if m.streaming {
		state = m.spinnerGlyph() + " streaming"
	} else if m.approval != nil {
		state = "● approval"
	} else if m.panel != nil {
		state = "● panel"
	} else if m.humanPrompt != nil || m.humanText != nil {
		state = "● input"
	} else if m.busy {
		state = m.spinnerGlyph() + " running"
	}
	inner := agentStatusText(state, m.status)
	if m.panel != nil {
		inner = agentStatusText(state, panelStatusText(m.panel, m.panelOffset, m.maxOffset()))
	} else if (m.busy || m.streaming) && !m.hasBlockingPrompt() && !m.showJumpPanel() && runStatusAllowsHint(m.status) {
		inner += "  ·  " + runningInputHint
	}
	status := m.statusLine(inner)
	footer := fitLine(dimStyle.Render(m.footer+" "), m.width)

	if m.search != nil {
		status = fitLine(ansi.Truncate(m.searchStatus(), m.width, "…"), m.width)
		footer = fitLine(dimStyle.Render("↑/↓ matches · Enter select · Esc cancel"), m.width)
	} else if m.approval != nil && m.approval.request.Detail != "" {
		hint := "Ctrl+O expand details"
		if m.approval.expanded {
			hint = "↑/↓ PgUp/PgDn scroll · Ctrl+O collapse"
		}
		footer = fitLine(dimStyle.Render(hint), m.width)
	} else if !m.hasBlockingPrompt() && m.panel == nil && !m.busy && !m.streaming && !m.showJumpPanel() && runStatusAllowsHint(m.status) {
		hint := "Ctrl+R history · Ctrl+F find · Ctrl+Y copy code"
		if m.input.Value != "" {
			hint = "Ctrl+J newline · Ctrl+U/K cut · Ctrl+C clear"
		}
		if len(m.slashMatches) > 0 || len(m.atMatches) > 0 {
			hint = "↑/↓ select · Tab complete · Esc dismiss"
		}
		if ansi.StringWidth(inner)+5+ansi.StringWidth(hint) <= m.width {
			status = m.statusLine(inner + "  ·  " + hint)
		}
	}
	if m.nativeSelection {
		footer = fitLine(dimStyle.Render("Ctrl+G/Esc exit · drag & copy in terminal"), m.width)
	} else if m.copyHint != "" {
		status = fitLine(dimStyle.Render(m.copyHint), m.width)
	}
	parts := []string{view}
	if panel := m.approvalPanelLines(); len(panel) > 0 {
		parts = append(parts, panel...)
	}
	if panel := m.humanPromptPanelLines(); len(panel) > 0 {
		parts = append(parts, panel...)
	}
	if panel := m.completionPanelLines(); len(panel) > 0 {
		parts = append(parts, panel...)
	}
	if panel := m.todoPanelLines(); len(panel) > 0 {
		parts = append(parts, panel...)
	}
	if panel := m.queuedPanelLines(); len(panel) > 0 {
		parts = append(parts, panel...)
	}
	parts = append(parts,
		fitLine("", m.width),
		status,
		m.inputTopRuleLine(),
	)
	parts = append(parts, inputLines...)
	parts = append(parts,
		ruleStyle.Render(strings.Repeat("─", max(0, m.width))),
		footer,
	)
	return strings.Join(parts, "\n")
}

// runningInputHint is shown in the agent status line while a task is running
// so the operator knows what typing does. There is only one thing Enter can do
// mid-run now — queue — so the hint names that and the way out (Esc). Once
// something is actually queued the pending region takes over explaining
// itself, including how to take a message back.
const runningInputHint = "Enter queue · Esc interrupt"

// StatusInterjected and StatusQueued are the transient statuses a host sets
// after a message is accepted mid-run. They say when the message takes
// effect rather than which queue it entered, and are exported so the host
// and this package cannot drift apart on the wording.
const (
	StatusInterjected = "↩ Interjected, applies at the next step"
	StatusQueued      = "⏳ Queued, runs after this turn"
)

// TransientStatusTTL is how long those statuses stay before the status line
// falls back to the key hint. Long enough to read, short enough that the
// hint is not hidden for the rest of the turn.
const TransientStatusTTL = 4 * time.Second

// runStatusAllowsHint reports whether the running-state hint should be appended,
// i.e. only during the plain running state, not while a transient status
// (interrupting / interjected / queued / completed) is being shown.
func runStatusAllowsHint(status string) bool {
	switch strings.TrimSpace(status) {
	case "", "running", "idle":
		return true
	default:
		return false
	}
}

func agentStatusText(state, status string) string {
	status = strings.TrimSpace(status)
	switch {
	case status == "", status == "idle", status == "running":
		return state
	case strings.HasPrefix(status, "✓"):
		return status
	default:
		return state + " · " + status
	}
}

func panelStatusText(panel *Panel, offset, maxOffset int) string {
	if panel == nil {
		return ""
	}
	title := strings.TrimSpace(panel.Title)
	if title == "" {
		title = "panel"
	}
	if maxOffset > 0 {
		return fmt.Sprintf("%s · %d/%d · esc closes", title, offset+1, maxOffset+1)
	}
	return title + " · esc closes"
}

// statusLine renders the agent-status row flush against the left edge, at
// the same column as the input row's "❯" prefix below it — no leading
// space, so the status icon lines up with the prompt instead of looking
// indented relative to it.
func (m *Model) statusLine(inner string) string {
	if m.showJumpPanel() {
		jump := m.jumpHint()
		jumpWidth := ansi.StringWidth(jump)
		if jumpWidth >= m.width {
			return fitLine(jump, m.width)
		}
		jumpStart := max(0, (m.width-jumpWidth)/2)
		left := ansi.Truncate(inner+" ", jumpStart, "…")
		return fitLine(fitLine(dimStyle.Render(left), jumpStart)+jump, m.width)
	}
	return fitLine(dimStyle.Render(inner+" "), m.width)
}

func (m *Model) inputRenderWidth() int {
	if m.width <= 1 {
		return max(1, m.width)
	}
	return m.width - 1
}

func clearToEndOfLine(line string) string {
	return line + "\x1b[K"
}

func (m *Model) inputTopRuleLine() string {
	width := max(0, m.width)
	hint := m.inputHistoryHint()
	if hint == "" || width <= 0 {
		return ruleStyle.Render(strings.Repeat("─", width))
	}
	label := " " + hint + " "
	labelWidth := ansi.StringWidth(label)
	if labelWidth >= width {
		return dimStyle.Render(ansi.Truncate(label, width, ""))
	}
	leftWidth := min(3, width-labelWidth)
	rightWidth := max(0, width-labelWidth-leftWidth)
	return ruleStyle.Render(strings.Repeat("─", leftWidth)) +
		dimStyle.Render(label) +
		ruleStyle.Render(strings.Repeat("─", rightWidth))
}

// completionPanelLines renders whichever completion popup is active — slash
// commands or "@" file mentions. Both use the same card UI and the same
// layout budget, and only one can be active at a time (an "@" token can't be
// inside a slash command's own name), so they share one panel.
func (m *Model) completionPanelLines() []string {
	if m.hasBlockingPrompt() {
		return nil
	}
	commands := make([]SlashCommand, 0, len(m.spellingSuggestions))
	for _, suggestion := range m.spellingSuggestions {
		commands = append(commands, SlashCommand{Name: suggestion, Description: "拼写建议"})
	}
	selected := m.spellingIndex
	if len(commands) == 0 {
		commands = m.slashMatches
		selected = m.slashIndex
	}
	if len(commands) == 0 {
		if len(m.atMatches) == 0 {
			return nil
		}
		commands = make([]SlashCommand, 0, len(m.atMatches))
		for _, path := range m.atMatches {
			commands = append(commands, SlashCommand{Name: path})
		}
		selected = m.atIndex
	}
	available := m.height - m.bottomFixedRows() - m.minViewportRows() - m.approvalPanelHeight() - m.humanPromptPanelHeight()
	if available < 3 {
		return nil
	}
	selected = clamp(selected, 0, len(commands)-1)
	maxRows := max(1, available-2)
	if len(commands) > maxRows {
		if available == 3 {
			commands = []SlashCommand{commands[selected]}
			selected = 0
		} else {
			maxRows = max(1, available-3)
		}
	}
	return SlashCommandBlock{
		Commands: commands,
		Selected: selected,
		MaxRows:  min(8, maxRows),
	}.RenderWidth(m.width)
}

func (m *Model) todoPanelLines() []string {
	if m.hasBlockingPrompt() || (!m.busy && !m.streaming) || !m.todosCurrent {
		return nil
	}
	budget := m.height - m.bottomFixedRows() - m.minViewportRows() - m.approvalPanelHeight() - m.humanPromptPanelHeight() - m.completionPanelHeight()
	if budget < 3 {
		return nil
	}
	maxRows := max(1, min(todoBlockMaxRows, budget-2))
	return (TodoBlock{Items: m.todos, MaxRows: maxRows}).RenderWidth(m.width)
}

// queuedPanelLines renders the pending messages directly above the input, the
// place the user is already looking when deciding whether to type another one.
func (m *Model) queuedPanelLines() []string {
	if len(m.queued) == 0 || m.hasBlockingPrompt() {
		return nil
	}
	budget := m.height - m.bottomFixedRows() - m.minViewportRows() - m.approvalPanelHeight() - m.humanPromptPanelHeight() - m.completionPanelHeight() - m.todoPanelHeight()
	if budget < 2 {
		return nil
	}
	messages := make([]string, 0, len(m.queued))
	for _, queued := range m.queued {
		messages = append(messages, strings.TrimSpace(queued.DisplayValue()))
	}
	maxRows := max(1, min(queuedBlockMaxRows, budget-1))
	return QueuedBlock{Messages: messages, MaxRows: maxRows}.RenderWidth(m.width)
}

// refreshCompletions re-resolves both completion popups after the input
// text or cursor moved. Only one can end up with matches (an "@" token
// can't sit inside a slash command's name), so they're refreshed together
// rather than the caller having to decide which applies.
func (m *Model) refreshCompletions() tea.Cmd {
	m.clearSpellingSuggestions()
	return batchCmds(m.refreshSlashMatches(), m.refreshAtMatches(), m.refreshSpelling())
}

func (m *Model) refreshSlashMatches() tea.Cmd {
	if m.slashCommandsProvider == nil {
		m.updateSlashMatches()
		return nil
	}
	provider := m.slashCommandsProvider
	return func() tea.Msg {
		return slashCommandsLoadedMsg{commands: provider()}
	}
}

func (m *Model) updateSlashMatches() {
	matches := matchSlashCommands(m.input.Value, m.slashCommands)
	if len(matches) == 0 {
		m.clearSlashMatches()
		m.clampScroll()
		return
	}
	if m.slashIndex >= len(matches) {
		m.slashIndex = len(matches) - 1
	}
	m.slashMatches = matches
	m.clampScroll()
}

func (m *Model) clearSlashMatches() {
	m.slashMatches = nil
	m.slashIndex = 0
}

func (m *Model) completeSlashMatch() bool {
	if len(m.slashMatches) == 0 {
		return false
	}
	chosen := m.slashMatches[clamp(m.slashIndex, 0, len(m.slashMatches)-1)]
	m.input.Value = chosen.Name + " "
	m.input.Cursor = m.input.Len()
	m.clearCompletions()
	m.invalidateSpelling()
	return true
}

// refreshAtMatches asks the host to resolve the "@query" token under the
// cursor, if there is one. The query is captured here and echoed back in
// atFilesLoadedMsg so a slow lookup that resolves after the user kept typing
// can be discarded rather than replacing newer results.
func (m *Model) refreshAtMatches() tea.Cmd {
	if m.atFilesProvider == nil {
		return nil
	}
	_, query, ok := inputAtTokenStart([]rune(m.input.Value), m.input.Cursor)
	if !ok {
		m.clearAtMatches()
		return nil
	}
	provider := m.atFilesProvider
	return func() tea.Msg {
		return atFilesLoadedMsg{query: query, paths: provider(query)}
	}
}

func (m *Model) applyAtMatches(msg atFilesLoadedMsg) {
	_, query, ok := inputAtTokenStart([]rune(m.input.Value), m.input.Cursor)
	if !ok || query != msg.query {
		// The input moved on while the host was resolving; these results
		// describe a token that no longer exists.
		return
	}
	if len(msg.paths) == 0 {
		m.clearAtMatches()
		m.clampScroll()
		return
	}
	m.atMatches = msg.paths
	if m.atIndex >= len(m.atMatches) {
		m.atIndex = len(m.atMatches) - 1
	}
	m.clampScroll()
}

func (m *Model) clearAtMatches() {
	m.atMatches = nil
	m.atIndex = 0
}

// clearCompletions dismisses both completion popups. Used wherever the
// composer is reset or covered outright (submit, clear, overlay opened) —
// unlike Esc, which dismisses them one at a time.
func (m *Model) clearCompletions() {
	m.clearSlashMatches()
	m.clearAtMatches()
	m.clearSpellingSuggestions()
}

func (m *Model) refreshSpelling() tea.Cmd {
	m.invalidateSpelling()
	check := m.services.CheckSpelling
	text := m.input.Value
	if check == nil || strings.TrimSpace(text) == "" {
		return nil
	}
	id := m.spellingCheckID
	return func() tea.Msg {
		return spellingCheckedMsg{id: id, text: text, issues: check(text)}
	}
}

func (m *Model) invalidateSpelling() {
	m.spellingCheckID++
	m.spellingIssues = nil
	m.clearSpellingSuggestions()
}

func (m *Model) clearSpellingSuggestions() {
	m.spellingSuggestions = nil
	m.spellingIndex = 0
	m.spellingTarget = SpellingIssue{}
}

func (m *Model) openSpellingSuggestions() tea.Cmd {
	target, ok := spellingIssueAtCursor(m.spellingIssues, m.input.Cursor)
	if !ok {
		m.status = "光标处没有拼写错误"
		m.clearSpellingSuggestions()
		return nil
	}
	suggest := m.services.SuggestSpelling
	if suggest == nil {
		m.status = "拼写建议不可用"
		return nil
	}
	m.spellingTarget = target
	m.clearSlashMatches()
	m.clearAtMatches()
	return func() tea.Msg {
		words, err := suggest(target.Word, 5)
		return spellingSuggestionsMsg{target: target, suggestions: words, err: err}
	}
}

func (m *Model) applySpellingSuggestion() tea.Cmd {
	if len(m.spellingSuggestions) == 0 || !m.spellingIssueCurrent(m.spellingTarget) {
		m.clearSpellingSuggestions()
		return nil
	}
	replacement := m.spellingSuggestions[clamp(m.spellingIndex, 0, len(m.spellingSuggestions)-1)]
	runes := []rune(m.input.Value)
	start := clamp(m.spellingTarget.Start, 0, len(runes))
	end := clamp(m.spellingTarget.End, start, len(runes))
	replaced := make([]rune, 0, len(runes)-(end-start)+len([]rune(replacement)))
	replaced = append(replaced, runes[:start]...)
	replaced = append(replaced, []rune(replacement)...)
	replaced = append(replaced, runes[end:]...)
	m.input.Value = string(replaced)
	m.input.Cursor = start + len([]rune(replacement))
	m.clearHistorySelection()
	return m.refreshCompletions()
}

func (m *Model) spellingIssueCurrent(issue SpellingIssue) bool {
	runes := []rune(m.input.Value)
	if issue.Start < 0 || issue.End <= issue.Start || issue.End > len(runes) {
		return false
	}
	return string(runes[issue.Start:issue.End]) == issue.Word
}

func spellingIssueAtCursor(issues []SpellingIssue, cursor int) (SpellingIssue, bool) {
	for _, issue := range issues {
		if issue.Start <= cursor && cursor <= issue.End {
			return issue, true
		}
	}
	return SpellingIssue{}, false
}

func normalizeSpellingIssues(text string, issues []SpellingIssue) []SpellingIssue {
	runes := []rune(text)
	issues = append([]SpellingIssue(nil), issues...)
	sort.SliceStable(issues, func(i, j int) bool { return issues[i].Start < issues[j].Start })
	out := make([]SpellingIssue, 0, len(issues))
	lastEnd := 0
	for _, issue := range issues {
		if issue.Start < lastEnd || issue.Start < 0 || issue.End <= issue.Start || issue.End > len(runes) {
			continue
		}
		word := string(runes[issue.Start:issue.End])
		if word == "" || word != issue.Word {
			continue
		}
		out = append(out, issue)
		lastEnd = issue.End
	}
	return out
}

// completeAtMatch replaces the "@query" token under the cursor with the
// selected path, leaving a trailing space so the next word starts cleanly.
func (m *Model) completeAtMatch() bool {
	if len(m.atMatches) == 0 {
		return false
	}
	_, query, ok := inputAtTokenStart([]rune(m.input.Value), m.input.Cursor)
	if !ok {
		m.clearAtMatches()
		return false
	}
	chosen := m.atMatches[clamp(m.atIndex, 0, len(m.atMatches)-1)]
	// +1 for the '@' itself, which is replaced along with the query.
	m.input.ReplaceBeforeCursor(len([]rune(query))+1, "@"+chosen+" ")
	m.clearAtMatches()
	m.invalidateSpelling()
	return true
}

func (m *Model) shouldArrowKeyScroll() bool {
	return m.arrowKeysScroll && strings.TrimSpace(m.input.ExpandedValue()) == "" && len(m.inputHistory) == 0
}

func (m *Model) appendInputHistory(line string) tea.Cmd {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil
	}
	m.inputHistory = append(m.inputHistory, line)
	m.inputHistory = trimInputHistory(m.inputHistory)
	m.historyIdx = len(m.inputHistory)
	m.historyHold = InputBlock{}
	return m.emitIntent(InputHistoryChangedIntent{History: append([]string(nil), m.inputHistory...)})
}

func (m *Model) navigateInputHistory(delta int) tea.Cmd {
	if len(m.inputHistory) == 0 {
		return nil
	}
	if m.historyIdx == len(m.inputHistory) {
		m.historyHold = m.input
	}
	next := clamp(m.historyIdx+delta, 0, len(m.inputHistory))
	m.historyIdx = next
	if m.historyIdx == len(m.inputHistory) {
		m.input = m.historyHold
	} else {
		m.input = InputBlock{Value: m.inputHistory[m.historyIdx]}
		m.input.MoveEnd()
	}
	return m.refreshCompletions()
}

func (m *Model) clearHistorySelection() {
	m.historyIdx = len(m.inputHistory)
	m.historyHold = InputBlock{}
}

func (m *Model) inputHistoryHint() string {
	if len(m.inputHistory) == 0 || m.historyIdx < 0 || m.historyIdx >= len(m.inputHistory) {
		return ""
	}
	return fmt.Sprintf("History %d/%d", m.historyIdx+1, len(m.inputHistory))
}

func normalizeSlashCommands(commands []SlashCommand) []SlashCommand {
	out := make([]SlashCommand, 0, len(commands))
	seen := map[string]struct{}{}
	for _, cmd := range commands {
		name := strings.TrimSpace(cmd.Name)
		if name == "" {
			continue
		}
		if !strings.HasPrefix(name, "/") {
			name = "/" + name
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, SlashCommand{Name: name, Description: strings.TrimSpace(cmd.Description)})
	}
	return out
}

func normalizeInputHistory(history []string) []string {
	out := make([]string, 0, min(len(history), maxInputHistory))
	for _, item := range history {
		item = strings.TrimSpace(item)
		if item != "" {
			out = append(out, item)
		}
	}
	return trimInputHistory(out)
}

func trimInputHistory(history []string) []string {
	if len(history) <= maxInputHistory {
		return history
	}
	return append([]string(nil), history[len(history)-maxInputHistory:]...)
}

func cleanInfoCardLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func (m *Model) approvalPanelLines() []string {
	if m.approval == nil {
		return nil
	}
	width := max(1, m.width)
	innerWidth := max(1, width-2)
	req := m.approval.request
	if a := m.approval; a.expanded && len(a.rows) > 0 && m.approvalPanelBudget() >= 5 {
		end := min(len(a.rows), a.offset+m.approvalPageSize())
		body := []string{fmt.Sprintf("Approval · %s · %d-%d/%d", req.ToolName, a.offset+1, end, len(a.rows))}
		body = append(body, a.rows[a.offset:end]...)
		body = append(body, ApprovalBlock{Request: req}.ActionsLine())
		return CardBlock{Lines: body, BorderStyle: approvalBorderStyle}.RenderWidth(width)
	}
	title := strings.TrimSpace(req.Summary)
	if title == "" {
		title = "Tool approval"
	}
	if req.ToolName != "" && !strings.Contains(strings.ToLower(title), strings.ToLower(req.ToolName)) {
		title += ": " + req.ToolName
	}

	var body []string
	body = append(body, botStyle.Render("Approval required")+" "+dimStyle.Render("for "+toolDisplayName(req.ToolName)))
	detail := strings.TrimSpace(ansi.Strip(req.Detail))
	if detail != "" {
		body = append(body, dimStyle.Render(toolDisplayName(req.ToolName)+" command:"))
		body = append(body, approvalDetailLines(detail, innerWidth-2, m.maxApprovalDetailLines())...)
	}
	body = append(body, "")
	body = append(body, ApprovalBlock{Request: req}.ActionsLine())

	for i, line := range body {
		if i == 0 && title != "" {
			body[i] = line + dimStyle.Render(" · "+title)
		}
	}
	lines := CardBlock{Lines: body, BorderStyle: approvalBorderStyle}.RenderWidth(width)
	budget := m.approvalPanelBudget()
	if budget <= 0 {
		return nil
	}
	if len(lines) <= budget {
		return lines
	}
	return compactApprovalPanelLines(req, width, budget)
}

func (m *Model) humanPromptPanelLines() []string {
	if m.humanText != nil {
		return m.humanTextPanelLines()
	}
	if m.humanPrompt == nil {
		return nil
	}
	width := max(1, m.width)
	innerWidth := max(1, width-4)
	req := m.humanPrompt.request
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Input required"
	}
	var body []string
	body = append(body, botStyle.Render("Human input required")+" "+dimStyle.Render(title))
	if text := strings.TrimSpace(req.Body); text != "" {
		body = append(body, limitedWrappedLines(text, innerWidth, m.maxApprovalDetailLines())...)
	}
	if len(req.Options) > 0 {
		body = append(body, "")
		body = append(body, humanPromptOptionLines(req, m.humanPrompt.selected, innerWidth)...)
		body = append(body, "")
		body = append(body, humanPromptActionsLine(req, m.humanPrompt.selected))
	}
	lines := CardBlock{Lines: body, BorderStyle: approvalBorderStyle}.RenderWidth(width)
	budget := m.humanPromptPanelBudget()
	if budget <= 0 {
		return nil
	}
	if len(lines) <= budget {
		return lines
	}
	if budget < 3 {
		return nil
	}
	bodyCap := max(1, budget-2)
	compact := []string{botStyle.Render("Human input required") + " " + dimStyle.Render(ansi.Truncate(title, max(1, innerWidth), "…"))}
	if len(req.Options) > 0 && bodyCap >= 2 {
		options := humanPromptOptionLines(req, m.humanPrompt.selected, innerWidth)
		if len(options) > 0 {
			compact = append(compact, options[0])
		}
		compact = append(compact, humanPromptActionsLine(req, m.humanPrompt.selected))
	}
	for len(compact) > bodyCap {
		compact = compact[:len(compact)-1]
	}
	return CardBlock{Lines: compact, BorderStyle: approvalBorderStyle}.RenderWidth(width)
}

func (m *Model) humanPromptPanelBudget() int {
	return m.height - m.bottomFixedRows() - m.minViewportRows() - m.approvalPanelHeight()
}

func (m *Model) humanTextPanelLines() []string {
	if m.humanText == nil {
		return nil
	}
	width := max(1, m.width)
	innerWidth := max(1, width-4)
	req := m.humanText.request
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Input required"
	}
	value := m.humanText.input.ExpandedValue()
	display := value
	if req.Secret && display != "" {
		display = strings.Repeat("*", len([]rune(display)))
	}
	if strings.TrimSpace(display) == "" {
		display = dimStyle.Render(fallbackString(req.Placeholder, "type value"))
	}
	var body []string
	body = append(body, botStyle.Render("Human input required")+" "+dimStyle.Render(title))
	if text := strings.TrimSpace(req.Body); text != "" {
		body = append(body, limitedWrappedLines(text, innerWidth, m.maxApprovalDetailLines())...)
	}
	body = append(body, "")
	body = append(body, fitLine("  "+display, innerWidth))
	body = append(body, "")
	body = append(body, dimStyle.Render("[enter] save  [esc] cancel"))
	lines := CardBlock{Lines: body, BorderStyle: approvalBorderStyle}.RenderWidth(width)
	budget := m.humanPromptPanelBudget()
	if budget <= 0 {
		return nil
	}
	if len(lines) <= budget {
		return lines
	}
	if budget < 3 {
		return nil
	}
	compact := []string{
		botStyle.Render("Human input required") + " " + dimStyle.Render(ansi.Truncate(title, max(1, innerWidth), "…")),
		fitLine("  "+display, innerWidth),
		dimStyle.Render("[enter] save  [esc] cancel"),
	}
	for len(compact) > max(1, budget-2) {
		compact = compact[:len(compact)-1]
	}
	return CardBlock{Lines: compact, BorderStyle: approvalBorderStyle}.RenderWidth(width)
}

const humanPromptMaxVisibleOptions = 9

func humanPromptActionsLine(req HumanPromptRequest, selected int) string {
	if len(req.Options) == 0 {
		return dimStyle.Render("[enter] continue  [esc] cancel")
	}
	actions := "[up/down] select  [enter] choose  [1-9] quick  [esc] cancel"
	if len(req.Options) > humanPromptMaxVisibleOptions {
		start, end := humanPromptOptionWindow(len(req.Options), selected)
		actions = fmt.Sprintf("%d-%d of %d  %s", start+1, end, len(req.Options), actions)
	}
	return dimStyle.Render(actions)
}

func humanPromptOptionLines(req HumanPromptRequest, selected int, width int) []string {
	if len(req.Options) == 0 {
		return nil
	}
	start, end := humanPromptOptionWindow(len(req.Options), selected)
	lines := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		option := req.Options[i]
		label := strings.TrimSpace(option.Label)
		if label == "" {
			label = strings.TrimSpace(option.Value)
		}
		if label == "" {
			label = fmt.Sprintf("Option %d", i+1)
		}
		prefix := fmt.Sprintf("  %d. ", i+1)
		if i == selected {
			prefix = "> " + strconv.Itoa(i+1) + ". "
		}
		line := ansi.Truncate(prefix+label, max(1, width), "…")
		if i == selected {
			line = selStyle.Render(line)
		} else {
			line = dimStyle.Render(line)
		}
		lines = append(lines, line)
	}
	return lines
}

func humanPromptOptionWindow(optionCount, selected int) (int, int) {
	if optionCount <= 0 {
		return 0, 0
	}
	selected = clamp(selected, 0, optionCount-1)
	start := selected / humanPromptMaxVisibleOptions * humanPromptMaxVisibleOptions
	return start, min(start+humanPromptMaxVisibleOptions, optionCount)
}

func normalizeHumanPromptRequest(req HumanPromptRequest) HumanPromptRequest {
	if req.DefaultIndex < 0 || req.DefaultIndex >= len(req.Options) {
		req.DefaultIndex = -1
	}
	for i := range req.Options {
		req.Options[i].Label = strings.TrimSpace(req.Options[i].Label)
		req.Options[i].Value = strings.TrimSpace(req.Options[i].Value)
		if req.Options[i].Value == "" {
			req.Options[i].Value = req.Options[i].Label
		}
		if req.Options[i].Label == "" {
			req.Options[i].Label = req.Options[i].Value
		}
	}
	return req
}

func (m *Model) maxApprovalDetailLines() int {
	return max(1, min(4, m.height-7))
}

func (m *Model) approvalPanelBudget() int {
	return m.height - m.bottomFixedRows() - m.minViewportRows()
}

func compactApprovalPanelLines(req ToolApprovalRequest, width int, budget int) []string {
	if budget < 3 {
		return nil
	}
	bodyCap := max(1, budget-2)
	body := []string{
		botStyle.Render("Approval required") + " " + dimStyle.Render("for "+toolDisplayName(req.ToolName)),
	}
	actions := ApprovalBlock{Request: req}.ActionsLine()
	detail := strings.TrimSpace(ansi.Strip(req.Detail))
	if bodyCap >= 3 && detail != "" {
		body = append(body, dimStyle.Render(ansi.Truncate(detail, max(1, width-4), "…")))
	}
	if bodyCap >= 4 {
		body = append(body, "")
	}
	if bodyCap >= 2 {
		body = append(body, actions)
	}
	for len(body) > bodyCap {
		body = body[:len(body)-1]
	}
	return CardBlock{Lines: body, BorderStyle: approvalBorderStyle}.RenderWidth(width)
}

func limitedWrappedLines(text string, width int, limit int) []string {
	width = max(1, width)
	var out []string
	for _, raw := range strings.Split(text, "\n") {
		wrapped := ansi.Wrap(raw, width, "")
		if wrapped == "" {
			wrapped = "\n"
		}
		for _, line := range strings.Split(strings.TrimSuffix(wrapped, "\n"), "\n") {
			if limit > 0 && len(out) == limit {
				out[limit-1] = ansi.Truncate(out[limit-1], width+1, "") + "…"
				return out
			}
			out = append(out, "  "+line)
		}
	}
	return out
}

func approvalDetailLines(text string, width int, limit int) []string {
	lines := limitedWrappedLines(text, width, limit)
	for i, line := range lines {
		lines[i] = toolExpandedLine(width+2, strings.TrimPrefix(line, "  "))
	}
	return lines
}

func normalizeHumanTextRequest(req HumanTextRequest) HumanTextRequest {
	req.ID = strings.TrimSpace(req.ID)
	req.Title = strings.TrimSpace(req.Title)
	req.Body = strings.TrimSpace(req.Body)
	req.Placeholder = strings.TrimSpace(req.Placeholder)
	req.Default = normalizeInputText(req.Default)
	return req
}

func fallbackString(value, fallback string) string {
	if strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}

// preserveRowSelection keeps the cursor on the same logical row across a
// panel refresh even when the row's position shifts (e.g. a cockpit list
// re-sorted by last-updated time). It matches by PanelRow.Value, which
// callers use as a stable row identity (run ID, phase title, agent ID),
// falling back to clamping the old index when the row can't be found.
func preserveRowSelection(oldRows []PanelRow, oldSelected int, newRows []PanelRow) int {
	if oldSelected >= 0 && oldSelected < len(oldRows) {
		if key := oldRows[oldSelected].Value; key != "" {
			for i, row := range newRows {
				if row.Value == key {
					return i
				}
			}
		}
	}
	return clamp(oldSelected, 0, max(0, len(newRows)-1))
}

func normalizePanel(panel Panel) Panel {
	panel.ID = strings.TrimSpace(panel.ID)
	panel.Title = strings.TrimSpace(panel.Title)
	panel.Subtitle = strings.TrimSpace(panel.Subtitle)
	panel.Footer = strings.TrimSpace(panel.Footer)
	panel.Lines = append([]string(nil), panel.Lines...)
	panel.Rows = append([]PanelRow(nil), panel.Rows...)
	panel.Shortcuts = append([]PanelShortcut(nil), panel.Shortcuts...)
	for i := range panel.Rows {
		panel.Rows[i].Label = strings.TrimSpace(panel.Rows[i].Label)
		panel.Rows[i].Detail = strings.TrimSpace(panel.Rows[i].Detail)
		panel.Rows[i].Value = strings.TrimSpace(panel.Rows[i].Value)
		panel.Rows[i].Command = strings.TrimSpace(panel.Rows[i].Command)
		panel.Rows[i].Action.ID = strings.TrimSpace(panel.Rows[i].Action.ID)
	}
	for i := range panel.Shortcuts {
		panel.Shortcuts[i].Key = strings.TrimSpace(panel.Shortcuts[i].Key)
		panel.Shortcuts[i].Label = strings.TrimSpace(panel.Shortcuts[i].Label)
		panel.Shortcuts[i].Command = strings.TrimSpace(panel.Shortcuts[i].Command)
		panel.Shortcuts[i].Action.ID = strings.TrimSpace(panel.Shortcuts[i].Action.ID)
	}
	panel.Selected = clamp(panel.Selected, 0, max(0, len(panel.Rows)-1))
	return panel
}

func (m Model) handlePanelKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if isCtrlCKey(msg) || isEscKey(msg) || strings.EqualFold(strings.TrimSpace(msg.Text), "q") {
		panelID := ""
		if m.panel != nil {
			panelID = m.panel.ID
		}
		m.closePanel()
		m.rebuild()
		return m, m.emitIntent(PanelClosedIntent{PanelID: panelID})
	}
	if m.panel != nil && len(m.panel.Shortcuts) > 0 {
		if shortcut, ok := panelShortcutForKey(m.panel.Shortcuts, msg); ok {
			action := PanelAction{
				PanelID: m.panel.ID,
				Index:   -1,
				Row: PanelRow{
					Label:   shortcut.Label,
					Command: shortcut.Command,
					Action:  shortcut.Action,
				},
				Command: strings.TrimSpace(shortcut.Command),
				Action:  shortcut.Action,
			}
			// Leave the panel showing until the host replaces or clears it via
			// panel updates — closing eagerly here forces a render
			// with no panel in between, which flickers on every navigation.
			intent := PanelActionIntent{Action: action}
			if m.handlesIntent(intent) {
				return m, m.emitIntent(intent)
			} else {
				m.closePanel()
				m.rebuild()
			}
			return m, nil
		}
	}
	if m.panel != nil && len(m.panel.Rows) > 0 {
		switch {
		case msg.Code == tea.KeyUp || strings.TrimSpace(msg.Text) == "k":
			m.panelSelected = (m.panelSelected - 1 + len(m.panel.Rows)) % len(m.panel.Rows)
			m.ensurePanelSelectionVisible()
			m.rebuild()
			return m, nil
		case msg.Code == tea.KeyDown || strings.TrimSpace(msg.Text) == "j":
			m.panelSelected = (m.panelSelected + 1) % len(m.panel.Rows)
			m.ensurePanelSelectionVisible()
			m.rebuild()
			return m, nil
		case msg.Code == tea.KeyEnter:
			row := m.panel.Rows[clamp(m.panelSelected, 0, len(m.panel.Rows)-1)]
			action := PanelAction{
				PanelID: m.panel.ID,
				Index:   m.panelSelected,
				Row:     row,
				Command: strings.TrimSpace(row.Command),
				Action:  row.Action,
			}
			// See the shortcut case above: don't close eagerly, or every
			// drill-down flickers through a no-panel frame.
			intent := PanelActionIntent{Action: action}
			if m.handlesIntent(intent) {
				return m, m.emitIntent(intent)
			} else {
				m.closePanel()
				m.rebuild()
			}
			return m, nil
		}
	}
	switch {
	case msg.Code == tea.KeyUp || strings.TrimSpace(msg.Text) == "k":
		m.scroll(-1)
	case msg.Code == tea.KeyDown || strings.TrimSpace(msg.Text) == "j":
		m.scroll(1)
	case msg.Code == tea.KeyPgUp:
		m.scroll(-max(1, m.vpHeight()-1))
	case msg.Code == tea.KeyPgDown:
		m.scroll(max(1, m.vpHeight()-1))
	case msg.Code == tea.KeyHome:
		m.panelOffset = 0
		if len(m.panel.Lines) == 0 {
			m.panelSelected = 0
		}
	case msg.Code == tea.KeyEnd || msg.String() == "ctrl+end":
		m.panelOffset = m.maxOffset()
		if len(m.panel.Lines) == 0 && len(m.panel.Rows) > 0 {
			m.panelSelected = len(m.panel.Rows) - 1
		}
	}
	m.rebuild()
	return m, nil
}

func panelShortcutForKey(shortcuts []PanelShortcut, msg tea.KeyPressMsg) (PanelShortcut, bool) {
	text := strings.TrimSpace(msg.Text)
	if text == "" || msg.Mod != 0 {
		return PanelShortcut{}, false
	}
	for _, shortcut := range shortcuts {
		if strings.EqualFold(strings.TrimSpace(shortcut.Key), text) &&
			(strings.TrimSpace(shortcut.Command) != "" || strings.TrimSpace(shortcut.Action.ID) != "") {
			return shortcut, true
		}
	}
	return PanelShortcut{}, false
}

func (m *Model) closePanel() {
	m.clearSelection()
	m.overlayModel.closePanel("")
}

func (m *Model) ensurePanelSelectionVisible() {
	if m.panel == nil || len(m.panelRowLines) == 0 || m.panelSelected < 0 || m.panelSelected >= len(m.panelRowLines) {
		return
	}
	line := m.panelRowLines[m.panelSelected]
	if line < m.panelOffset {
		m.panelOffset = line
		return
	}
	bottom := m.panelOffset + max(1, m.vpHeight()) - 1
	if line > bottom {
		m.panelOffset = line - max(1, m.vpHeight()) + 1
	}
	m.panelOffset = clamp(m.panelOffset, 0, m.maxOffset())
}

func (m *Model) approvalPageSize() int { return max(1, m.approvalPanelBudget()-4) }

func (m *Model) wrapApproval() {
	a := m.approval
	a.rows = limitedWrappedLines(ansi.Strip(a.request.Detail), max(1, m.width-6), 0)
	a.offset = clamp(a.offset, 0, max(0, len(a.rows)-m.approvalPageSize()))
}

func (m Model) handleApprovalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	a := m.approval
	if msg.String() == "ctrl+o" && a.request.Detail != "" {
		a.expanded = !a.expanded
		if a.expanded {
			m.wrapApproval()
		}
		m.clampScroll()
		return m, nil
	}
	if a.expanded {
		page := m.approvalPageSize()
		switch msg.Code {
		case tea.KeyUp:
			a.offset--
		case tea.KeyDown:
			a.offset++
		case tea.KeyPgUp:
			a.offset -= page
		case tea.KeyPgDown:
			a.offset += page
		case tea.KeyHome:
			a.offset = 0
		case tea.KeyEnd:
			a.offset = len(a.rows)
		}
		a.offset = clamp(a.offset, 0, max(0, len(a.rows)-page))
	}
	if isCtrlCKey(msg) || isEscKey(msg) {
		return m.resolveApproval(ToolApprovalDeny)
	}
	switch msg.String() {
	case "y", "Y":
		return m.resolveApproval(ToolApprovalAllow)
	case "a", "A":
		return m.resolveApproval(ToolApprovalAllowAlways)
	case "n", "N":
		return m.resolveApproval(ToolApprovalDeny)
	case "d", "D":
		return m.resolveApproval(ToolApprovalDenyAlways)
	}
	return m, nil
}

func (m Model) handleHumanPromptKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if isCtrlCKey(msg) {
		return m, tea.Quit
	}
	if isEscKey(msg) {
		return m.resolveHumanPrompt(m.defaultHumanPromptValue())
	}
	if m.humanPrompt != nil && len(m.humanPrompt.request.Options) > 0 {
		switch msg.String() {
		case "up":
			return m.moveHumanPromptSelection(-1), nil
		case "down":
			return m.moveHumanPromptSelection(1), nil
		}
		switch strings.TrimSpace(msg.Text) {
		case "k":
			return m.moveHumanPromptSelection(-1), nil
		case "j":
			return m.moveHumanPromptSelection(1), nil
		}
	}
	if msg.Code == tea.KeyEnter {
		return m.resolveHumanPrompt(m.selectedHumanPromptValue())
	}
	if idx, ok := humanPromptOptionIndex(msg); ok && m.humanPrompt != nil {
		options := m.humanPrompt.request.Options
		if idx >= 0 && idx < len(options) {
			return m.resolveHumanPrompt(options[idx].Value)
		}
	}
	return m, nil
}

func (m Model) moveHumanPromptSelection(delta int) Model {
	if m.humanPrompt == nil || len(m.humanPrompt.request.Options) == 0 {
		return m
	}
	n := len(m.humanPrompt.request.Options)
	if n <= 0 {
		return m
	}
	selected := m.humanPrompt.selected
	if selected < 0 || selected >= n {
		selected = 0
	}
	m.humanPrompt.selected = (selected + delta + n) % n
	m.rebuild()
	return m
}

func (m Model) handleHumanTextKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.humanText == nil {
		return m, nil
	}
	if isCtrlCKey(msg) {
		return m, tea.Quit
	}
	if isEscKey(msg) {
		return m.resolveHumanText("")
	}
	switch {
	case msg.Code == tea.KeyEnter:
		value := m.humanText.input.ExpandedValue()
		if m.humanText.request.Required && strings.TrimSpace(value) == "" {
			m.status = "input required"
			m.rebuild()
			return m, nil
		}
		return m.resolveHumanText(value)
	case msg.Code == tea.KeyLeft, msg.String() == "ctrl+b":
		m.humanText.input.MoveLeft()
	case msg.Code == tea.KeyRight:
		m.humanText.input.MoveRight()
	case msg.Code == tea.KeyHome, msg.String() == "ctrl+a":
		m.humanText.input.MoveHome()
	case msg.Code == tea.KeyEnd, msg.String() == "ctrl+e":
		m.humanText.input.MoveEnd()
	case msg.Code == tea.KeyBackspace, msg.String() == "ctrl+h":
		m.humanText.input.Backspace()
	case isCtrlWKey(msg):
		m.humanText.input.DeleteWordBackward()
	case msg.Code == tea.KeyDelete:
		m.humanText.input.DeleteForward()
	case msg.Text != "":
		m.humanText.input.Insert(msg.Text)
	}
	m.rebuild()
	return m, nil
}

func (m Model) resolveHumanText(value string) (tea.Model, tea.Cmd) {
	if m.humanText == nil {
		return m, nil
	}
	prompt := m.humanText
	m.humanText = nil
	if strings.TrimSpace(value) == "" {
		m.status = "input cancelled"
	} else {
		m.status = "input received"
	}
	m.rebuild()
	return m, responseCmd(prompt.respond, value)
}

func humanPromptOptionIndex(msg tea.KeyPressMsg) (int, bool) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		text = strings.TrimSpace(msg.String())
	}
	if len(text) != 1 || text[0] < '1' || text[0] > '9' {
		return 0, false
	}
	return int(text[0] - '1'), true
}

func (m Model) defaultHumanPromptValue() string {
	if m.humanPrompt == nil {
		return ""
	}
	req := m.humanPrompt.request
	if req.DefaultIndex >= 0 && req.DefaultIndex < len(req.Options) {
		return req.Options[req.DefaultIndex].Value
	}
	return ""
}

func (m Model) selectedHumanPromptValue() string {
	if m.humanPrompt == nil {
		return ""
	}
	req := m.humanPrompt.request
	idx := m.humanPrompt.selected
	if idx >= 0 && idx < len(req.Options) {
		return req.Options[idx].Value
	}
	return m.defaultHumanPromptValue()
}

func isCtrlCKey(msg tea.KeyPressMsg) bool {
	key := msg.Key()
	return msg.String() == "ctrl+c" || key.Text == "\x03" || (key.Code == 'c' && key.Mod.Contains(tea.ModCtrl))
}

func isCtrlWKey(msg tea.KeyPressMsg) bool {
	key := msg.Key()
	return msg.String() == "ctrl+w" || key.Text == "\x17" || (key.Code == 'w' && key.Mod.Contains(tea.ModCtrl))
}

func isCtrlVKey(msg tea.KeyPressMsg) bool {
	key := msg.Key()
	return msg.String() == "ctrl+v" || key.Text == "\x16" || (key.Code == 'v' && key.Mod.Contains(tea.ModCtrl))
}

func isEscKey(msg tea.KeyPressMsg) bool {
	key := msg.Key()
	return msg.String() == "esc" || key.Text == "\x1b" || key.Code == tea.KeyEsc || key.Code == tea.KeyEscape || (key.Code == '[' && key.Mod.Contains(tea.ModCtrl))
}

func (m Model) resolveApproval(decision ToolApprovalDecision) (tea.Model, tea.Cmd) {
	if m.approval == nil {
		return m, nil
	}
	approval := m.approval
	result := ToolApprovalResult{Request: approval.request, Decision: decision}
	m.status = "approval: " + string(decision)
	m.approval = nil
	m.rebuild()
	return m, batchCmds(
		responseCmd(approval.respond, decision),
		m.emitIntent(ToolApprovalDecisionIntent{Result: result}),
	)
}

func (m Model) resolveHumanPrompt(value string) (tea.Model, tea.Cmd) {
	if m.humanPrompt == nil {
		return m, nil
	}
	prompt := m.humanPrompt
	if value == "" {
		m.status = "input cancelled"
	} else {
		m.status = "input received"
	}
	m.humanPrompt = nil
	m.rebuild()
	return m, responseCmd(prompt.respond, value)
}

func (m *Model) startStream() {
	m.streaming = true
	m.streamRunes = []rune(m.streamReply)
	m.streamIdx = 0
}

func (m *Model) finishStream() {
	m.streaming = false
	m.todosCurrent = false
	m.entries = append(m.entries, Entry{
		Role:  RoleAssistant,
		Nodes: []Node{MarkdownNode{Text: m.streamReply}},
	})
	m.streamRunes, m.streamIdx = nil, 0
}

func (m Model) tick() tea.Cmd {
	return tea.Tick(40*time.Millisecond, func(time.Time) tea.Msg { return streamTickMsg{} })
}

// spinnerFrames pulses a single dot without rotating or changing its cell width.
var spinnerFrames = []string{"·", "•", "●", "•"}

// spinnerGlyph returns the current animation frame for the status line.
func (m *Model) spinnerGlyph() string {
	return spinnerFrames[m.spinnerFrame%len(spinnerFrames)]
}

func (m Model) spinnerTick() tea.Cmd {
	return tea.Tick(180*time.Millisecond, func(time.Time) tea.Msg { return spinnerTickMsg{} })
}

// ensureSpinnerRunning arms the spinner tick loop if the model is busy or
// streaming and no loop is already running. Safe to call from multiple entry
// points (SetBusyUpdate, startStream) — spinnerRunning prevents a second
// concurrent chain from doubling the animation rate.
func (m *Model) ensureSpinnerRunning() tea.Cmd {
	if m.spinnerRunning || (!m.busy && !m.streaming) {
		return nil
	}
	m.spinnerRunning = true
	return m.spinnerTick()
}

func (m Model) streamRenderTick() tea.Cmd {
	return tea.Tick(streamRenderThrottle, func(time.Time) tea.Msg { return streamRenderTickMsg{} })
}

// ensureStreamRenderRunning arms the streamRenderTickMsg loop that flushes
// throttled streaming-entry rebuilds (see streamRenderThrottle) if not
// already running. streamRenderTicking prevents a second concurrent chain
// from halving the effective throttle interval.
func (m *Model) ensureStreamRenderRunning() tea.Cmd {
	if m.streamRenderTicking {
		return nil
	}
	m.streamRenderTicking = true
	return m.streamRenderTick()
}
