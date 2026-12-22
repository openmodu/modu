package coding_agent

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/openmodu/modu/pkg/coding_agent/services/session"
	"github.com/openmodu/modu/pkg/types"
)

func TestCacheReportPrefixChangesAndResume(t *testing.T) {
	dir := t.TempDir()
	s := streamingTestSession(t, dir)
	defer s.Close("test")
	send := func() {
		t.Helper()
		if err := s.Prompt(context.Background(), "check"); err != nil {
			t.Fatal(err)
		}
	}
	send()
	send()
	s.promptBuilder.SetCustomPrompt("New instructions")
	send()
	s.SetActiveTools([]string{"read"})
	send()
	report := s.GetCacheReport()
	rows := report.Requests
	if len(rows) != 4 || !rows[1].PrefixKnown || rows[1].SystemChanged || rows[1].ToolsChanged || !rows[2].SystemChanged || rows[2].ToolsChanged || !rows[3].ToolsChanged {
		t.Fatalf("unexpected changes: %+v", rows)
	}
	restored := streamingTestSession(t, dir)
	defer restored.Close("test")
	if err := restored.ResumeByID(s.GetSessionID()); err != nil {
		t.Fatal(err)
	}
	if got := restored.GetCacheReport(); !reflect.DeepEqual(got, report) {
		t.Fatalf("restored report %+v, want %+v", got, report)
	}
}

func TestCacheReportCountsOnlyRecordedInputs(t *testing.T) {
	s := streamingTestSession(t, t.TempDir())
	defer s.Close("test")
	s.GetAgent().ReplaceMessages([]types.AgentMessage{
		types.UserMessage{}, (*types.AssistantMessage)(nil), types.AssistantMessage{},
		types.AssistantMessage{Model: "one", Usage: types.AgentUsage{CacheWrite: 10}},
		&types.AssistantMessage{Model: "two", Usage: types.AgentUsage{CacheRead: 90}},
	})
	if err := s.sessionManager.Append(session.NewEntry(session.EntryTypeCompaction, "", session.CompactionData{})); err != nil {
		t.Fatal(err)
	}
	report := s.GetCacheReport()
	if len(report.Requests) != 2 || report.Compactions != 1 || report.Requests[1].PrefixKnown || !report.Requests[1].ModelChanged {
		t.Fatalf("%+v", report)
	}
	if rate, ok := s.GetSessionStats().CacheHitRate(); !ok || rate != 0.9 {
		t.Fatalf("%v", rate)
	}
}

func TestSwitchUsesCompactedBranch(t *testing.T) {
	dir := t.TempDir()
	a := streamingTestSession(t, dir)
	defer a.Close("test")
	if err := a.Prompt(context.Background(), "old"); err != nil {
		t.Fatal(err)
	}
	if err := a.sessionManager.Append(session.NewEntry(session.EntryTypeCompaction, "", session.CompactionData{ReplacementMessages: []types.AgentMessage{types.UserMessage{Role: "user", Content: "summary"}}})); err != nil {
		t.Fatal(err)
	}
	b := streamingTestSession(t, dir)
	defer b.Close("test")
	if err := b.SwitchSession(a.GetSessionFile()); err != nil {
		t.Fatal(err)
	}
	if msgs := b.GetMessages(); len(msgs) != 1 || agentMessageText(msgs[0]) != "summary" {
		t.Fatalf("switch replayed pre-compaction history: %d", len(msgs))
	}
}

func TestAppendOnlyMemoryPreservesPrefix(t *testing.T) {
	dir := t.TempDir()
	var calls []string
	var prompts []string
	s, err := NewCodingSession(CodingSessionOptions{
		Cwd: dir, AgentDir: t.TempDir(), Model: newTestModel(), GetAPIKey: func(string) (string, error) { return "", nil },
		StreamFn: func(ctx context.Context, _ *types.Model, in *types.LLMContext, _ *types.SimpleStreamOptions) (types.EventStream, error) {
			var text string
			for _, m := range in.Messages {
				text += agentMessageText(m) + "\n"
			}
			calls = append(calls, text)
			prompts = append(prompts, in.SystemPrompt)
			stream := types.NewEventStream()
			go func() {
				defer stream.Close()
				msg := &types.AssistantMessage{Role: "assistant", StopReason: "stop", Usage: types.AgentUsage{Input: 10}, Content: []types.ContentBlock{&types.TextContent{Type: "text", Text: "ok"}}}
				stream.Push(types.StreamEvent{Type: types.EventDone, Reason: "stop", Message: msg})
				stream.Resolve(msg, nil)
			}()
			return stream, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close("test")
	for _, mem := range []string{"initial fact", "initial fact\n\nadded fact", "initial fact\n\nadded fact", "replacement fact", ""} {
		if err := s.memoryStore.WriteProjectLongTerm(mem); err != nil {
			t.Fatal(err)
		}
		if err := s.Prompt(context.Background(), "ask"); err != nil {
			t.Fatal(err)
		}
	}
	if prompts[0] != prompts[1] || prompts[1] != prompts[2] || !strings.Contains(prompts[0], "initial fact") {
		t.Error("append changed system prefix")
	}
	if strings.Count(calls[1], "added fact") != 1 || !strings.HasPrefix(calls[2], calls[1]) {
		t.Errorf("unstable memory update %q", calls)
	}
	if !strings.Contains(prompts[3], "replacement fact") || strings.Contains(prompts[4], "replacement fact") || strings.Contains(calls[3]+calls[4], "added fact") {
		t.Error("stale memory after edit or deletion")
	}
	for _, m := range s.GetMessages() {
		if strings.Contains(agentMessageText(m), "added fact") {
			t.Fatal("memory persisted as conversation")
		}
	}
}
