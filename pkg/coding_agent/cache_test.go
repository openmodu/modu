package coding_agent

import (
	"context"
	"reflect"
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
