package slash

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coding_agent "github.com/openmodu/modu/pkg/coding_agent"
	sessionpkg "github.com/openmodu/modu/pkg/coding_agent/services/session"
	"github.com/openmodu/modu/pkg/providers"
	"github.com/openmodu/modu/pkg/types"
)

type capturePrinter struct {
	lines []string
}

func (p *capturePrinter) PrintInfo(s string) {
	p.lines = append(p.lines, s)
}

func (p *capturePrinter) PrintError(err error) {
	p.lines = append(p.lines, err.Error())
}

func (p *capturePrinter) PrintSection(title string, lines []string) {
	p.lines = append(p.lines, title)
	p.lines = append(p.lines, lines...)
}

func (p *capturePrinter) String() string {
	return strings.Join(p.lines, "\n")
}

func handleLine(ctx context.Context, line string, session *coding_agent.CodingSession, printer Printer, model *types.Model) (bool, bool) {
	line = strings.TrimSpace(line)
	name, args, ok := strings.Cut(line, " ")
	if !ok {
		name = line
		args = ""
	}
	for _, definition := range CommandDefinitions() {
		names := append([]string{definition.Name}, definition.Aliases...)
		for _, candidate := range names {
			if strings.EqualFold(candidate, name) {
				return true, definition.Execute(ctx, name, args, session, printer, model)
			}
		}
	}
	return false, false
}

func TestCommandDefinitionsOwnUniqueOperations(t *testing.T) {
	names := make(map[string]struct{})
	operations := make(map[commandOperation]string)
	for _, definition := range CommandDefinitions() {
		if definition.operation == 0 {
			t.Fatalf("command %q has no operation", definition.Name)
		}
		for _, name := range append([]string{definition.Name}, definition.Aliases...) {
			name = strings.ToLower(name)
			if _, ok := names[name]; ok {
				t.Fatalf("duplicate command identity %q", name)
			}
			names[name] = struct{}{}
		}
		if existing, ok := operations[definition.operation]; ok {
			t.Fatalf("commands %q and %q share operation %d", existing, definition.Name, definition.operation)
		}
		operations[definition.operation] = definition.Name
	}
}

func TestHandleContextShowsPromptSources(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	if err := os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("project instructions"), 0o600); err != nil {
		t.Fatal(err)
	}
	model := &types.Model{
		ID:            "mimo-v2.5-pro",
		Name:          "MiMo V2.5 Pro",
		ProviderID:    "xiaomi-mimo",
		ContextWindow: 10000,
	}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  agentDir,
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/context", session, printer, model)

	if !handled || exit {
		t.Fatalf("expected /context to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{
		"Context",
		"model: MiMo V2.5 Pro (xiaomi-mimo / mimo-v2.5-pro)",
		"cwd: " + cwd,
		"context files (1):",
		"AGENTS.md",
		"prompt templates: none",
		"resource packages: none",
		"system prompt:",
		"memory: empty",
		"context remaining: 8000 tokens until compaction",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, output)
		}
	}
}

func TestHandleContextShowsDisabledMemory(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(`{"features":{"memoryTool":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  agentDir,
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/context", session, printer, model)

	if !handled || exit {
		t.Fatalf("expected /context to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	if output := printer.String(); !strings.Contains(output, "memory: disabled") {
		t.Fatalf("expected disabled memory in /context output, got:\n%s", output)
	}
}

func TestHandleContextShowsMemorySummaryMode(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  agentDir,
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	memoryDir := filepath.Join(cwd, ".modu", "memory")
	if err := os.MkdirAll(memoryDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memoryDir, "memory_summary.md"), []byte("summary memory fact"), 0o600); err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/context", session, printer, model)

	if !handled || exit {
		t.Fatalf("expected /context to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	if output := printer.String(); !strings.Contains(output, "memory: summary (") {
		t.Fatalf("expected memory summary mode in /context output, got:\n%s", output)
	}
}

func TestHandleCompactReportsNoop(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test", ContextWindow: 10000}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  filepath.Join(cwd, ".coding_agent"),
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/compact", session, printer, model)

	if !handled || exit {
		t.Fatalf("expected /compact to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	if !strings.Contains(output, "context unchanged: not enough messages to compact") {
		t.Fatalf("expected no-op compact message, got:\n%s", output)
	}
	if strings.Contains(output, "context compacted") {
		t.Fatalf("no-op compact should not report compacted, got:\n%s", output)
	}
}

func TestHandleMemoryShowsOrganizationStatus(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  filepath.Join(cwd, ".coding_agent"),
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/memory status", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /memory to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{"Memory organization", "status: idle", "running: false"} {
		if !strings.Contains(output, want) {
			t.Fatalf("memory status missing %q:\n%s", want, output)
		}
	}
}

func TestHandlePromptsListsPromptTemplates(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	promptDir := filepath.Join(cwd, ".coding_agent", "prompts")
	if err := os.MkdirAll(promptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(promptDir, "review.md"), []byte("---\ndescription: review target\n---\nReview {{input}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	model := &types.Model{
		ID:         "mimo-v2.5-pro",
		Name:       "MiMo V2.5 Pro",
		ProviderID: "xiaomi-mimo",
	}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  agentDir,
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/prompts", session, printer, model)

	if !handled || exit {
		t.Fatalf("expected /prompts to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{
		"available prompt templates (1):",
		"/review",
		"review target",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, output)
		}
	}
}

func TestHandlePromptsEmptyShowsConcreteExample(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	model := &types.Model{
		ID:         "mimo-v2.5-pro",
		Name:       "MiMo V2.5 Pro",
		ProviderID: "xiaomi-mimo",
	}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  agentDir,
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/prompts", session, printer, model)

	if !handled || exit {
		t.Fatalf("expected /prompts to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{
		"no prompt templates found",
		"mkdir -p .coding_agent/prompts",
		".coding_agent/prompts/review.md",
		"description: Review code changes",
		"$ARGUMENTS",
		"/reload",
		"/review cmd/modu_code",
		"~/.modu/prompts/",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, output)
		}
	}
}

func TestHandleLeavesTUIOnlyCommandsUnhandled(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  filepath.Join(cwd, ".coding_agent"),
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, cmd := range []string{"/settings", "/scoped-models", "/retry", "/hotkeys"} {
		t.Run(cmd, func(t *testing.T) {
			printer := &capturePrinter{}
			handled, exit := handleLine(context.Background(), cmd, session, printer, model)
			if handled || exit {
				t.Fatalf("expected %s to be left to TUI, handled=%v exit=%v output=%q", cmd, handled, exit, printer.String())
			}
		})
	}
}

func TestHandleLeavesChannelConfigurationToTUI(t *testing.T) {
	for _, line := range []string{"/channel", "/telegram", "/feishu"} {
		handled, exit := handleLine(context.Background(), line, nil, &capturePrinter{}, nil)
		if handled || exit {
			t.Fatalf("%s = handled %v exit %v, want TUI-owned/unhandled", line, handled, exit)
		}
	}
}

func TestHandleSessionCommands(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	model := &types.Model{
		ID:         "mimo-v2.5-pro",
		Name:       "MiMo V2.5 Pro",
		ProviderID: "xiaomi-mimo",
	}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  agentDir,
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/session name demo", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /session name to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	if session.GetSessionName() != "demo" {
		t.Fatalf("expected session name demo, got %q", session.GetSessionName())
	}

	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/session", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /session to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{
		"Session",
		"name: demo",
		"cwd: " + cwd,
		"model: MiMo V2.5 Pro (xiaomi-mimo / mimo-v2.5-pro)",
		"messages: 0",
		"tokens: 0",
		"duration:",
		"plan mode: off",
		"worktree: none",
		"context files:",
		"skills:",
		"prompt templates:",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected session output to contain %q, got:\n%s", want, output)
		}
	}

	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/sessions", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /sessions to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	if output := printer.String(); !strings.Contains(output, "Sessions (1)") || !strings.Contains(output, "demo") {
		t.Fatalf("expected sessions output with demo, got:\n%s", output)
	}

	other, err := sessionpkg.NewManager(agentDir, filepath.Join(cwd, "other"))
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Append(sessionpkg.NewEntry(sessionpkg.EntryTypeMessage, "", sessionpkg.MessageData{Role: "user", Content: "other"})); err != nil {
		t.Fatal(err)
	}
	otherPath := other.FilePath()
	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/sessions delete "+otherPath, session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /sessions delete to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	if _, err := os.Stat(otherPath); !os.IsNotExist(err) {
		t.Fatalf("expected other session deleted, stat err=%v output=%s", err, printer.String())
	}

	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/session delete "+session.GetSessionFile(), session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /session delete active to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	if output := printer.String(); !strings.Contains(output, "refusing to delete the active session") {
		t.Fatalf("expected active delete refusal, got:\n%s", output)
	}
}

func TestHandleWorktreeStatusShowsLifecycle(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	cwd := t.TempDir()
	initSlashGitRepo(t, cwd)
	agentDir := filepath.Join(cwd, ".coding_agent")
	model := &types.Model{
		ID:         "mimo-v2.5-pro",
		Name:       "MiMo V2.5 Pro",
		ProviderID: "xiaomi-mimo",
	}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  agentDir,
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/worktree status", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /worktree status handled without exit, handled=%v exit=%v", handled, exit)
	}
	if output := printer.String(); !strings.Contains(output, "Worktree") || !strings.Contains(output, "active: no") || !strings.Contains(output, "cwd: "+cwd) {
		t.Fatalf("expected inactive worktree status, got:\n%s", output)
	}

	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/worktree on", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /worktree on handled without exit, handled=%v exit=%v", handled, exit)
	}
	active := session.WorktreeStatus()
	if !active.Active {
		t.Fatal("expected active worktree")
	}

	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/worktree status", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected active /worktree status handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{
		"Worktree",
		"active: yes",
		"path: " + active.Path,
		"cwd: " + active.Cwd,
		"original cwd: " + cwd,
		"exists: yes",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected active worktree status to contain %q, got:\n%s", want, output)
		}
	}

	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/worktree list", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /worktree list handled without exit, handled=%v exit=%v", handled, exit)
	}
	output = printer.String()
	for _, want := range []string{
		"Worktrees",
		"active exists=yes " + active.Path,
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected worktree list to contain %q, got:\n%s", want, output)
		}
	}

	stalePath := filepath.Join(agentDir, "worktrees", "wt-stale")
	if err := os.MkdirAll(stalePath, 0o755); err != nil {
		t.Fatal(err)
	}
	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/worktree cleanup", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /worktree cleanup handled without exit, handled=%v exit=%v", handled, exit)
	}
	output = printer.String()
	if !strings.Contains(output, "Worktree cleanup") || !strings.Contains(output, "removed "+stalePath) {
		t.Fatalf("expected worktree cleanup output, got:\n%s", output)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("expected stale worktree removed, stat err=%v", err)
	}
	if _, err := os.Stat(active.Path); err != nil {
		t.Fatalf("expected active worktree kept: %v", err)
	}

	if err := os.WriteFile(filepath.Join(active.Path, "README.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/worktree diff", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /worktree diff handled without exit, handled=%v exit=%v", handled, exit)
	}
	output = printer.String()
	for _, want := range []string{
		"Worktree diff",
		"README.md",
		"changed",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected worktree diff to contain %q, got:\n%s", want, output)
		}
	}
}

func TestHandlePlanStatusShowsArtifactAndTodos(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	model := &types.Model{
		ID:         "mimo-v2.5-pro",
		Name:       "MiMo V2.5 Pro",
		ProviderID: "xiaomi-mimo",
	}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  agentDir,
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	session.EnterPlanMode()
	session.ExitPlanMode("approved slash plan", []string{"first", "second"})

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/plan status", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /plan status handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{
		"Plan",
		"active: no",
		"latest plan: yes",
		"revisions: 1",
		"todos: total=2 pending=2 in_progress=0 completed=0",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected plan status to contain %q, got:\n%s", want, output)
		}
	}

	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/plan show", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /plan show handled without exit, handled=%v exit=%v", handled, exit)
	}
	output = printer.String()
	if !strings.Contains(output, "Plan") || !strings.Contains(output, "approved slash plan") {
		t.Fatalf("expected plan show output with plan content, got:\n%s", output)
	}

	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/plan history", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /plan history handled without exit, handled=%v exit=%v", handled, exit)
	}
	output = printer.String()
	if !strings.Contains(output, "Plan history") || !strings.Contains(output, "plan-") {
		t.Fatalf("expected plan history output with revision, got:\n%s", output)
	}

	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/plan clear", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /plan clear handled without exit, handled=%v exit=%v", handled, exit)
	}
	if output := printer.String(); !strings.Contains(output, "cleared latest plan and todos") {
		t.Fatalf("expected plan clear output, got:\n%s", output)
	}
	if status := session.PlanStatus(); status.PlanExists || status.TodoTotal != 0 {
		t.Fatalf("expected cleared plan status, got %#v", status)
	}
}

func TestHandleTreeAndForkCommands(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	model := &types.Model{
		ID:         "mimo-v2.5-pro",
		Name:       "MiMo V2.5 Pro",
		ProviderID: "xiaomi-mimo",
	}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  agentDir,
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
		StreamFn: func(ctx context.Context, _ *types.Model, _ *types.LLMContext, _ *types.SimpleStreamOptions) (types.EventStream, error) {
			stream := types.NewEventStream()
			go func() {
				defer stream.Close()
				msg := &types.AssistantMessage{
					Role:       "assistant",
					ProviderID: model.ProviderID,
					Model:      model.ID,
					StopReason: "stop",
					Content:    []types.ContentBlock{&types.TextContent{Type: "text", Text: "ok"}},
					Timestamp:  time.Now().UnixMilli(),
				}
				stream.Push(types.StreamEvent{Type: "done", Reason: "stop", Message: msg})
				stream.Resolve(msg, nil)
			}()
			return stream, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Prompt(context.Background(), "first forkable message"); err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/tree", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /tree to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	if !strings.Contains(output, "Forkable Messages") || !strings.Contains(output, "first forkable message") {
		t.Fatalf("expected forkable messages output, got:\n%s", output)
	}

	msgs := session.GetForkMessages()
	if len(msgs) != 1 {
		t.Fatalf("expected one fork message, got %#v", msgs)
	}
	printer = &capturePrinter{}
	handled, exit = handleLine(context.Background(), "/fork "+msgs[0].EntryID, session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /fork to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	if output := printer.String(); !strings.Contains(output, "forked from entry") {
		t.Fatalf("expected fork output, got:\n%s", output)
	}
}

func TestHandleExportCommand(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  filepath.Join(cwd, ".coding_agent"),
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	session.GetAgent().AppendMessage(types.UserMessage{Role: "user", Content: "export this"})

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/export exports/session.html", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /export to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	outPath := filepath.Join(cwd, "exports", "session.html")
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("expected export file: %v", err)
	}
	if !strings.Contains(string(data), "export this") {
		t.Fatalf("expected exported message, got %s", string(data))
	}
	if !strings.Contains(printer.String(), outPath) {
		t.Fatalf("expected output path, got %s", printer.String())
	}
}

func TestHandleCopyCommand(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  filepath.Join(cwd, ".coding_agent"),
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	session.GetAgent().AppendMessage(types.AssistantMessage{
		Role:    "assistant",
		Content: []types.ContentBlock{&types.TextContent{Type: "text", Text: "copy me"}},
	})

	oldCopy := copyTextToClipboard
	defer func() { copyTextToClipboard = oldCopy }()
	var copied string
	copyTextToClipboard = func(text string) error {
		copied = text
		return nil
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/copy", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /copy to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	if copied != "copy me" {
		t.Fatalf("expected copied assistant text, got %q", copied)
	}
	if !strings.Contains(printer.String(), "copied last assistant message") {
		t.Fatalf("expected copy confirmation, got %s", printer.String())
	}
}

func TestHandleChangelogCommand(t *testing.T) {
	cwd := t.TempDir()
	runGit(t, cwd, "init")
	runGit(t, cwd, "config", "user.email", "test@example.com")
	runGit(t, cwd, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(cwd, "README.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, cwd, "add", "README.md")
	runGit(t, cwd, "commit", "-m", "initial changelog entry")

	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  filepath.Join(cwd, ".coding_agent"),
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/changelog", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /changelog to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	if output := printer.String(); !strings.Contains(output, "Changelog") || !strings.Contains(output, "initial changelog entry") {
		t.Fatalf("expected changelog output, got:\n%s", output)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out))
	}
}

func TestHandleDoctorShowsDiagnostics(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	model := &types.Model{
		ID:         "mimo-v2.5-pro",
		Name:       "MiMo V2.5 Pro",
		ProviderID: "test-unregistered-doctor",
		BaseURL:    server.URL + "/v1",
	}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:             cwd,
		AgentDir:        agentDir,
		Model:           model,
		ModelConfigPath: filepath.Join(agentDir, "config.json"),
		GetAPIKey:       func(string) (string, error) { return "secret", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/doctor", session, printer, model)

	if !handled || exit {
		t.Fatalf("expected /doctor to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{
		"Doctor",
		"model config: " + filepath.Join(agentDir, "config.json"),
		"model: MiMo V2.5 Pro (test-unregistered-doctor / mimo-v2.5-pro)",
		"baseUrl: " + server.URL + "/v1",
		"baseUrl status: reachable (HTTP 404)",
		"provider registered: no",
		"api key: set",
		"problems (1):",
		"provider is not registered: test-unregistered-doctor",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, output)
		}
	}
}

func TestHandleDoctorReportsUnreachableBaseURL(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	baseURL := server.URL
	server.Close()
	model := &types.Model{
		ID:         "mimo-v2.5-pro",
		Name:       "MiMo V2.5 Pro",
		ProviderID: "test-unreachable-doctor",
		BaseURL:    baseURL,
	}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  agentDir,
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "secret", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/doctor", session, printer, model)

	if !handled || exit {
		t.Fatalf("expected /doctor to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{
		"baseUrl: " + baseURL,
		"baseUrl status:",
		"baseUrl not reachable:",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, output)
		}
	}
}

func TestHandleModelSwitchReportsClearedContext(t *testing.T) {
	cwd := t.TempDir()
	agentDir := filepath.Join(cwd, ".coding_agent")
	providers.Models["slash-model-feedback"] = map[string]*types.Model{
		"model-a": {ID: "model-a", Name: "Slash Model A", ProviderID: "slash-model-feedback"},
		"model-b": {ID: "model-b", Name: "Slash Model B", ProviderID: "slash-model-feedback"},
	}
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:          cwd,
		AgentDir:     agentDir,
		Model:        providers.Models["slash-model-feedback"]["model-a"],
		ScopedModels: []string{"model-a", "model-b"},
		GetAPIKey:    func(string) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	session.GetAgent().AppendMessage(types.UserMessage{Role: "user", Content: "old context"})

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/model Slash Model B", session, printer, session.GetModel())

	if !handled || exit {
		t.Fatalf("expected /model to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{
		"switched model: Slash Model B (slash-model-feedback / model-b)",
		"active entry: Slash Model B",
		"conversation context cleared",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, output)
		}
	}
	if got := len(session.GetMessages()); got != 0 {
		t.Fatalf("expected model switch to clear messages, got %d", got)
	}
}

func initSlashGitRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "init")
}

// trajectorySession returns a session whose model answers with a single tool
// call and then a final message, so the projected trajectory has two steps.
func trajectorySession(t *testing.T, cwd string, model *types.Model) *coding_agent.CodingSession {
	t.Helper()
	turn := 0
	session, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{
		Cwd:       cwd,
		AgentDir:  filepath.Join(cwd, ".coding_agent"),
		Model:     model,
		GetAPIKey: func(string) (string, error) { return "", nil },
		StreamFn: func(ctx context.Context, _ *types.Model, _ *types.LLMContext, _ *types.SimpleStreamOptions) (types.EventStream, error) {
			turn++
			stream := types.NewEventStream()
			content := []types.ContentBlock{&types.TextContent{Type: "text", Text: "done"}}
			reason := "stop"
			if turn == 1 {
				content = []types.ContentBlock{&types.ToolCallContent{
					Type: "toolCall", ID: "call-1", Name: "ls", Arguments: map[string]any{"path": "."},
				}}
				reason = "tool_calls"
			}
			go func() {
				defer stream.Close()
				msg := &types.AssistantMessage{
					Role:       "assistant",
					ProviderID: model.ProviderID,
					Model:      model.ID,
					StopReason: reason,
					Content:    content,
					Usage:      types.AgentUsage{Input: 100, Output: 10, TotalTokens: 110},
					Timestamp:  time.Now().UnixMilli(),
				}
				stream.Push(types.StreamEvent{Type: "done", Reason: reason, Message: msg})
				stream.Resolve(msg, nil)
			}()
			return stream, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestHandleTrajectoryCommand(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session := trajectorySession(t, cwd, model)
	if err := session.Prompt(context.Background(), "list the files"); err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/trajectory", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /trajectory to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	output := printer.String()
	for _, want := range []string{"Trajectory", "turns: 1", "Turns", "Tools", "ls", "list the files"} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected %q in trajectory output, got:\n%s", want, output)
		}
	}
	// The model resumed after the tool result, which opens a second step.
	if !strings.Contains(output, "steps: 2") {
		t.Fatalf("expected two model steps, got:\n%s", output)
	}
}

func TestHandleTrajectoryHTMLCommand(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session := trajectorySession(t, cwd, model)
	if err := session.Prompt(context.Background(), "list the files"); err != nil {
		t.Fatal(err)
	}

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/trajectory html reports/run.html", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /trajectory html to be handled without exit, handled=%v exit=%v", handled, exit)
	}
	outPath := filepath.Join(cwd, "reports", "run.html")
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("expected trajectory export: %v", err)
	}
	for _, want := range []string{"trajectory-data", "list the files", `"schemaVersion":1`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected %q in exported page", want)
		}
	}
	if !strings.Contains(printer.String(), outPath) {
		t.Fatalf("expected output path, got %s", printer.String())
	}
}

func TestHandleTrajectoryRejectsUnknownSubcommand(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session := trajectorySession(t, cwd, model)

	printer := &capturePrinter{}
	handleLine(context.Background(), "/trajectory bogus", session, printer, model)
	output := printer.String()
	for _, want := range []string{"/trajectory html [path]", "/trajectory task <id>"} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected %q in the usage hint, got:\n%s", want, output)
		}
	}
}

func TestHandleTrajectoryOnEmptySession(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session := trajectorySession(t, cwd, model)

	printer := &capturePrinter{}
	handleLine(context.Background(), "/trajectory", session, printer, model)
	if !strings.Contains(printer.String(), "no trajectory yet") {
		t.Fatalf("expected empty-session message, got:\n%s", printer.String())
	}
}

func TestHandleTrajectoryTaskRoutesToTheSubagent(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session := trajectorySession(t, cwd, model)

	printer := &capturePrinter{}
	handled, exit := handleLine(context.Background(), "/trajectory task nope", session, printer, model)
	if !handled || exit {
		t.Fatalf("expected /trajectory task to be handled, handled=%v exit=%v", handled, exit)
	}
	// An unknown id must name itself and say why, not report an empty run.
	output := printer.String()
	if !strings.Contains(output, "nope") || !strings.Contains(output, "no background task") {
		t.Fatalf("expected an explained failure, got:\n%s", output)
	}
}

func TestHandleTrajectoryTaskRequiresAnID(t *testing.T) {
	cwd := t.TempDir()
	model := &types.Model{ID: "test", Name: "Test", ProviderID: "test"}
	session := trajectorySession(t, cwd, model)

	printer := &capturePrinter{}
	handleLine(context.Background(), "/trajectory task", session, printer, model)
	if !strings.Contains(printer.String(), "/trajectory task <id>") {
		t.Fatalf("expected usage, got:\n%s", printer.String())
	}
}

func TestCacheCommand(t *testing.T) {
	s := trajectorySession(t, t.TempDir(), &types.Model{ID: "test", ProviderID: "test"})
	defer s.Close("test")
	check := func(wants ...string) {
		t.Helper()
		p := &capturePrinter{}
		handled, exit := handleLine(context.Background(), "/cache", s, p, nil)
		if !handled || exit {
			t.Fatal("missing /cache")
		}
		for _, want := range wants {
			if !strings.Contains(p.String(), want) {
				t.Errorf("missing %q in %s", want, p.String())
			}
		}
	}
	check("No input usage")
	s.GetAgent().AppendMessage(types.AssistantMessage{Usage: types.AgentUsage{Input: 70, CacheWrite: 30}})
	check("After first: n/a", "Zero reads: 1")
	s.GetAgent().AppendMessage(&types.AssistantMessage{Usage: types.AgentUsage{Input: 20, CacheRead: 180}})
	check("Overall: 60.00%", "After first: 90.00%", "Latest: 90.00%", "Input: 300", "uncached 120", "writes 30", "Requests: 2", "#2", "unknown")
	if rate, ok := s.GetSessionStats().CacheHitRate(); !ok || rate != 0.6 {
		t.Fatalf("footer rate %v", rate)
	}
	for range 7 {
		s.GetAgent().AppendMessage(types.AssistantMessage{Usage: types.AgentUsage{CacheRead: 100}})
	}
	p := &capturePrinter{}
	handleLine(context.Background(), "/cache", s, p, nil)
	if strings.Contains(p.String(), "#1 ") || !strings.Contains(p.String(), "#2 ") || !strings.Contains(p.String(), "#9 ") || !strings.Contains(p.String(), "Input: 1000") {
		t.Fatalf("recent rows must not truncate totals: %s", p.String())
	}

}
