# Agent transcript TUI

`pkg/modu-tui` provides the Bubble Tea v2 full-screen transcript and input shell used by `cmd/tuipoc2`. It renders messages and host-owned state, but it does not create coding-agent sessions, execute commands, or choose Agent policy; those responsibilities stay in higher-level packages such as `cmd/modu_code`.

The import path contains `modu-tui`; the Go package name is `modutui`.

The target encapsulation boundary and staged migration plan are documented in
[`docs/architecture/modu-tui.md`](../../docs/architecture/modu-tui.md). New
features must keep CodingSession and product-specific command/workflow types out
of this package.

## Create a model

```go
model := modutui.NewModel(modutui.Options{
	Width:  120,
	Height: 35,
	IntentHandler: func(intent modutui.Intent) {
		switch intent := intent.(type) {
		case modutui.SubmitIntent:
			// Route prompt, follow-up, or steering input to the host runtime.
		case modutui.InterruptIntent:
			// Cancel the host's active run.
		}
	},
})
```

`NewModel()` also works without options and uses a 120×35 initial size. Bubble Tea window-size messages replace those dimensions at runtime.

`IntentHandler` runs from a Bubble Tea command after `Model.Update` returns.
Host callbacks therefore do not block the event-loop goroutine. Hosts use
entries and updates for inbound data, intents for outbound actions, and
`Options.Services` for clipboard, pasted-image, slash-command, permission, and
artifact-loading queries.

## What the model owns

### Transcript and scrolling

- The mouse wheel and enabled scroll arrows move the transcript one row per event. PageUp/PageDown retain page navigation. Dragging at the viewport edge scrolls one row every 80 ms. Multiline selection highlights extend to the right edge without adding spaces to copied text.
- A single jump-to-bottom hint appears in the Agent status row when new content arrives off-screen.
- Every rendered row is padded to the current width, preventing shorter frames from leaving stale terminal content.
- Built-in status labels, queue notices, and keyboard hints use English. Busy/streaming status uses a single pulsing dot (`·` → `•` → `●` → `•`) at 180 ms per frame; it stops when idle. User and model text retain their original language.
- Expanded tool invocations use a static green text circle (`●`), avoiding emoji rendering that can override the terminal foreground color. The marker remains outside copied invocation/output text.
- Drag selection uses the local clipboard outside SSH. SSH skips the server clipboard and sends a single OSC52 request on direct connections. The three-second notice reports dispatch, since terminal writes have no acknowledgement. Ctrl+G temporarily releases the mouse for terminal-native copying. Esc or Ctrl+G restores application mouse handling. Right-side terminal render padding is omitted from copied lines while meaningful left indentation and internal spaces are preserved. SSH, tmux, and screen sessions use passthrough OSC52.
- Selecting a complete bordered table copies Markdown table source rather than terminal border glyphs. Partial table selections still copy the visible cells and borders.
- `DisableMouse` turns off terminal mouse reporting. `ArrowKeysScroll` lets Up/Down scroll when input and history navigation are both empty.

### Input and host intents

- Input grows from one to five rows and keeps up to 100 history entries. Up/Down moves between visual rows first, then traverses history. Returning to the draft restores attachments, collapsed pastes and the cursor.
- Ctrl+J inserts a newline. Ctrl+U/K delete to the start/end of the logical line. Ctrl or Alt with Left/Right moves by word.
- Ctrl+R searches input history. Ctrl+F searches rendered transcript text across soft wraps. Up/Down cycles through matching rows, Enter accepts the current match and Esc restores the original view. Accepting a history match edits it without submitting.
- Ctrl+Y copies the last completed assistant code block from its source. Drag selection uses the visible panel or transcript. Soft wraps in text and Markdown are joined on copy while explicit line breaks are preserved.
- During tool approval, Ctrl+O expands request details. Arrows, Page Up/Down, Home/End and the mouse wheel scroll the request. Pasting into an approval or choice panel leaves the composer untouched.
- `SubmitIntent` contains text plus referenced `ImageAttachment` values with `SubmitKindPrompt`, `SubmitKindFollowUp`, or `SubmitKindSteer`.
- When idle, Enter emits `SubmitKindPrompt`. While the host is busy, Enter parks the message in the model's own pending queue instead of emitting anything: it renders in a region above the input, Backspace on an empty input takes the newest one back with its pastes and attachments, and Esc while interrupting discards the queue. Each `SetBusyUpdate{Busy: false}` releases the oldest queued message as `SubmitKindFollowUp` and only then appends it to the transcript, so nothing appears above output that predates it. Slash commands bypass the queue and dispatch immediately. Shift+Enter inserts a newline.
- Optional `Services.CheckSpelling` results decorate misspelled input ranges with a red curly underline. With the cursor on an issue, Tab calls `Services.SuggestSpelling`; slash-command and `@` file completion take precedence. Up/Down selects a candidate, Enter replaces the word, and Esc closes the popup. The host owns dictionary policy and performs both callbacks through Bubble Tea commands rather than during rendering.
- Ctrl+V calls `Services.ReadClipboardImages` asynchronously. `Services.ResolvePastedImages` lets the host turn pasted or dragged file paths into attachments. The input renders `[Image #N]` tokens; Backspace/Delete removes the referenced attachment before submission.
- `InterruptIntent` reports Esc or Ctrl+C in the busy composer. Both drop queued messages. When idle, Ctrl+C clears a draft (including images) before it can quit.
- `Options.SlashCommands` or `Services.SlashCommands` supplies command suggestions. Tab completes a visible slash/file suggestion and never submits; Enter emits `SlashCommandIntent`.
- `Options.InputHistory` seeds history; `InputHistoryChangedIntent` lets the host persist the normalized list.

### Transcript entries

- Ordinary product output can use `Entry` with standard `TextNode`,
  `MarkdownNode`, `CodeNode`, `ThinkingNode`, `ToolNode`, `TableNode`,
  `ListNode`, `KeyValueNode`, and `ProgressNode` values. One entry can compose
  multiple nodes.
- A stable `Entry.ID` supports upsert and removal without rebuilding or parsing
  rendered text.
- Text, Markdown, tables, fenced code, thinking, Tool Calls, and host-defined blocks render independently.
- Markdown paragraph source lines reflow to the available terminal width, including break opportunities after Chinese separator, sentence-ending, and closing punctuation. Ordered and bulleted lists reserve the marker width before wrapping, including nested items. Continuations align with the item text.
- Unlabelled fenced code defaults to plaintext; explicit languages such as `go`, `json`, and `diff` keep syntax highlighting.
- Tool entries with the same `ToolCall.ID` merge into one block. Expanded blocks wrap input, output, code, and diffs instead of truncating them.
- Consecutive tool entries with the same non-empty `BatchID` render as one collapsible parallel group.
- `ToolNode` and `ThinkingNode` carry their lifecycle and expansion state
  directly; the transcript stores only `Entry` values.
- Tool permission and artifact services run through `tea.Cmd`; Render never invokes a host callback or reads an artifact file.
- Read-style results show `Read N lines` rather than dumping file contents.
- `ToolNoCollapse`, `ToolCode`, and `ToolLanguage` keep code or diffs expanded with syntax highlighting.
- Numbered write previews keep the line-number gutter outside the syntax lexer and use a four-column outer indent; selection metadata excludes the indent, line number, and separator from copied source. Idempotent existing-file writes infer the source language from the file path instead of treating full-file content as a diff.
- New-file numbered previews paint every source row with the added green background while preserving syntax foreground colors. Existing unchanged files remain untinted, and existing-file diffs keep green/red/gray per-row backgrounds.
- Numbered Update diff rows also mark their layout indent, change marker, and line number as non-copyable gutter, so dragging across changed rows copies source without `+`/`-` or file line numbers.
- `TextNode` preserves line layout. `Entry.Plain` omits user and Assistant markers.
- `Options.BlockFactories` can map an `Entry` to a custom `Block` before the built-in factory runs.

### Fixed panels and cards

- `CardBlock` provides one border style for approval, slash-command, todo, and human-input cards.
- `Client.AskToolApproval` opens a blocking approval card and returns allow/deny decisions. `ToolApprovalDecisionIntent` reports the result to the host.
- `Client.AskChoice` and `Client.AskText` collect host-requested choices or text without exposing response channels to business flows. Choice cards keep at most nine options visible at once; up/down or j/k navigation pages through the complete option list.
- `SetTodoListUpdate` updates the current run's active todos. Empty, completed-only, idle, and previous-run lists remain hidden; approval cards take precedence when vertical space is limited.
- `ShowPanelUpdate`, `RefreshPanelUpdate`, and `ClosePanelUpdate` manage a host-owned main-view panel. Rows and shortcuts emit `PanelActionIntent`; closing emits `PanelClosedIntent`.

### Host updates

The host feeds runtime state into the model with the closed `Update` protocol:

| Update | Effect |
|---|---|
| `AppendEntryUpdate` | Append one standard transcript entry |
| `UpsertEntryUpdate` / `RemoveEntryUpdate` | Replace or remove one stable entry |
| `ReplaceEntriesUpdate` / `ClearEntriesUpdate` | Replace or clear the transcript. Set `InfoCardLines` on replacement to refresh the session header in the same update. A nil slice keeps the existing header. |
| `SetStatusUpdate` | Update Agent status; `TTL` clears a temporary notice |
| `SetFooterUpdate` | Update model, context, or working-directory metadata below input |
| `SetBusyUpdate` | Mark the host runtime busy or idle |
| `SetTodoListUpdate` | Replace current todo state |
| `ShowPanelUpdate` / `RefreshPanelUpdate` / `ClosePanelUpdate` | Open, update, or close a host panel |

Wrap the running program in a `Client`. All semantic Client methods call
`Client.Apply`, defensively copy the standard data, and send one `UpdateMsg`
transport envelope to Bubble Tea:

```go
client := modutui.NewClient(func(msg any) { program.Send(msg) })
entry := modutui.Entry{
	ID:   "job-42",
	Role: modutui.RoleAssistant,
	Nodes: []modutui.Node{
		modutui.ProgressNode{Label: "Index", Current: 2, Total: 5},
	},
}
client.AppendEntry(entry)
client.UpsertEntry(entry)
client.SetStatus("running", 0)
client.Apply(modutui.SetTodoListUpdate{Items: todos})
choice, err := client.AskChoice(ctx, request)
```

Business packages must not construct `UpdateMsg`, call `tea.Program.Send`, or
send the deprecated concrete message types directly. The single adapter that
constructs `Client` owns that Bubble Tea boundary. Dialog request/response
methods remain a separate protocol because they wait for a typed result and
honor context cancellation.

Panel rows and shortcuts can carry `Action{ID, Payload}`. The payload is opaque
to the kernel and returns unchanged in `PanelActionIntent`; use immutable value
payloads. `Command` remains available during migration.

## Component map

| Component | Responsibility |
|---|---|
| `InputBlock` | Editing, cursor placement, pasted-text/image tokens, and IME replacement |
| `TextBlock` / `MarkdownBlock` / `TableBlock` | Transcript text and tables |
| `ThinkingBlock` | Independently collapsible reasoning content |
| `ToolCallBlock` / `ToolGroupBlock` | Tool state, output, code, diffs, and batching |
| `CodeBlock` | Fenced code and syntax highlighting |
| `CardBlock` | Shared fixed-card rendering |
| `TodoBlock` / `SlashCommandBlock` / `ApprovalBlock` | Fixed interaction cards |
| `Block` / `BlockRender` | Extension contract for custom message rendering |
| `Entry` / `Node` / `Update` | Data-only host presentation and incremental state protocol |

`Model` owns spacing between transcript blocks. Individual blocks should not add trailing blank lines; the default gap is one blank row.

Full-screen rendering requires Bubble Tea v2.0.8 or newer. Its Ultraviolet
renderer keeps the terminal cursor synchronized when CJK text or emoji widths
differ between the server and terminal. Hosts can set
`Options.DisableAltScreen` for clients that do not correctly implement
full-screen scroll-region commands; the `modu_code` host uses this inline mode
for every SSH session by default.
