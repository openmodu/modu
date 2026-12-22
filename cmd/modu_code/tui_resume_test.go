package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openmodu/modu/pkg/coding_agent"
	modutui "github.com/openmodu/modu/pkg/modu-tui"
	"github.com/openmodu/modu/pkg/types"
)

func TestResumePicker(t *testing.T) {
	cwd, dir := t.TempDir(), t.TempDir()
	s, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{Cwd: cwd, AgentDir: dir, Model: &types.Model{ID: "test", ProviderID: "test"}, GetAPIKey: func(string) (string, error) { return "", nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close("test")
	initial := s.GetSessionFile()
	var panel modutui.Panel
	var replay modutui.ReplaceEntriesUpdate
	client := modutui.NewClient(func(msg any) {
		envelope, ok := msg.(modutui.UpdateMsg)
		if !ok {
			return
		}
		switch u := envelope.Update.(type) {
		case modutui.ShowPanelUpdate:
			panel = u.Panel
		case modutui.ReplaceEntriesUpdate:
			replay = u
		}
	})
	busy := false
	e, err := newModuTUICommandExecutor(moduTUICommandExecutorOptions{Session: s, Client: client, KeepAgentBusy: func() bool { return busy }})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	e.Execute(ctx, "/resume")
	if panel.ID == "" || len(panel.Rows) != 0 || len(panel.Lines) == 0 {
		t.Fatal("empty picker should explain how to find sessions")
	}
	path, _ := craftSavedSession(t, dir, cwd, "", "查看日志\n第二行")
	craftSavedSession(t, dir, t.TempDir(), "other project", "elsewhere")
	e.Execute(ctx, "/resume")
	if len(panel.Rows) != 1 || !strings.Contains(panel.Rows[0].Label, "查看日志 第二行") || strings.Contains(panel.Rows[0].Label, dir) || s.GetSessionFile() != initial {
		t.Fatalf("bad picker %+v", panel)
	}
	choice := modutui.PanelAction{PanelID: panel.ID, Row: panel.Rows[0]}
	e.handleResumeAction(ctx, modutui.PanelAction{PanelID: panel.ID, Action: panel.Shortcuts[0].Action})
	if len(panel.Rows) != 2 {
		t.Fatalf("all projects: %+v", panel.Rows)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	e.handleResumeAction(ctx, choice)
	if s.GetSessionFile() != initial {
		t.Fatal("missing file switched session")
	}
	old, id := craftSavedSession(t, dir, cwd, "saved name", "saved prompt")
	e.Execute(ctx, "/resume")
	if len(panel.Rows) != 1 || !strings.Contains(panel.Rows[0].Label, "saved name") {
		t.Fatal(panel.Rows)
	}
	choice.Row = panel.Rows[0]
	busy = true
	e.handleResumeAction(ctx, choice)
	if s.GetSessionFile() != initial {
		t.Fatal("switched while busy")
	}
	busy = false
	e.handleResumeAction(ctx, choice)
	if s.GetSessionFile() != old || len(replay.Entries) == 0 || !strings.Contains(strings.Join(replay.InfoCardLines, " "), id[:8]) {
		t.Fatalf("failed to replay %s: %+v", old, replay)
	}
}

func TestResumePickerCancelDirectory(t *testing.T) {
	dir, cwd, other := t.TempDir(), t.TempDir(), t.TempDir()
	path, _ := craftSavedSession(t, dir, other, "remote", "hello")
	s, err := coding_agent.NewCodingSession(coding_agent.CodingSessionOptions{Cwd: cwd, AgentDir: dir, Model: &types.Model{ID: "test", ProviderID: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close("test")
	initial := s.GetSessionFile()
	asked := false
	client := modutui.NewClient(func(msg any) {
		if req, ok := msg.(modutui.RequestHumanPromptMsg); ok {
			asked = true
			if req.Request.DefaultIndex != -1 {
				t.Error("escape should cancel")
			}
			for _, option := range req.Request.Options {
				if !strings.Contains(option.Label, filepath.Base(option.Value)) {
					t.Errorf("directory name missing in %q", option.Label)
				}
			}
			req.Respond <- ""
		}
	})
	e, err := newModuTUICommandExecutor(moduTUICommandExecutorOptions{Session: s, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	e.handleResumeAction(context.Background(), modutui.PanelAction{PanelID: resumePanelID, Row: modutui.PanelRow{Value: path}})
	if !asked || s.Cwd() != cwd || s.GetSessionFile() != initial {
		t.Fatal("cancel changed directory or session")
	}
}
