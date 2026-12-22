package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	modutui "github.com/openmodu/modu/pkg/modu-tui"
)

const resumePanelID = "resume-sessions"

func (e *moduTUICommandExecutor) resumeBusy() bool {
	return e.session.IsStreaming() || (e.keepAgentBusy != nil && e.keepAgentBusy())
}

func (e *moduTUICommandExecutor) openResumePanel(all bool) {
	list := e.session.ListSessionInfos
	scope, toggle := "This project", "All projects"
	if all {
		list = e.session.ListAllSessionInfos
		scope, toggle = toggle, scope
	}
	sessions, err := list()
	if err != nil {
		e.client.ClosePanel(resumePanelID)
		e.presenter.Text(modutui.RoleAssistant, "Cannot list sessions: "+err.Error())
		return
	}
	panel := modutui.Panel{
		ID:        resumePanelID,
		Subtitle:  "[up/down] select  [enter] resume  [a] " + toggle + "  [esc] cancel",
		Shortcuts: []modutui.PanelShortcut{{Key: "a", Label: toggle, Action: modutui.Action{ID: "scope", Payload: !all}}},
		Footer:    "Most recently updated first",
	}
	for _, info := range sessions {
		if info.Path == e.session.GetSessionFile() || info.MessageCount == 0 {
			continue
		}
		title := strings.TrimSpace(info.Name)
		if title == "" {
			title = info.FirstMessage
		}
		if all {
			title = ansi.Truncate(filepath.Base(info.Cwd), 18, "…") + " · " + title
		}
		title = strings.Join(strings.FieldsFunc(ansi.Strip(title), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
		title = ansi.Truncate(title, 60, "…")
		panel.Rows = append(panel.Rows, modutui.PanelRow{
			Label:  info.Modified.Local().Format("01-02 15:04") + "  " + title,
			Detail: fmt.Sprintf("msgs %d · %s", info.MessageCount, shortModuTUISessionID(info.ID)),
			Value:  info.Path,
		})
	}
	panel.Title = fmt.Sprintf("Resume session · %s (%d)", scope, len(panel.Rows))
	if len(panel.Rows) == 0 {
		panel.Lines = []string{"No other sessions with messages."}
		panel.Subtitle = "[a] " + toggle + "  [esc] close"
		panel.Footer = "The current session is hidden."
	}
	e.client.OpenPanel(panel)
}

func (e *moduTUICommandExecutor) handleResumeAction(ctx context.Context, action modutui.PanelAction) {
	if all, ok := action.Action.Payload.(bool); ok && action.Action.ID == "scope" {
		e.openResumePanel(all)
		return
	}
	e.client.ClosePanel(resumePanelID)
	if action.Row.Value == "" {
		return
	}
	if e.resumeBusy() {
		e.presenter.Text(modutui.RoleAssistant, "Wait for the current task to finish before switching sessions.")
		return
	}
	e.withActivity("/resume", func() {
		err := e.session.ResumeSessionWithCwdChoice(action.Row.Value, func(current, recorded string) (bool, error) {
			req := resumeCwdPromptRequest(current, recorded)
			req.DefaultIndex = -1
			choice, err := e.client.AskChoice(ctx, req)
			if err == nil && choice == "" {
				err = context.Canceled
			}
			return choice == recorded, err
		})
		if err == context.Canceled {
			return
		}
		if err != nil {
			e.presenter.Text(modutui.RoleAssistant, "Cannot resume session: "+err.Error())
			return
		}
		e.refreshSessionView()
		e.presenter.Text(modutui.RoleAssistant, "Resumed "+shortModuTUISessionID(e.session.GetSessionID()))
	})
}

func (e *moduTUICommandExecutor) refreshSessionView() {
	e.client.Apply(modutui.ReplaceEntriesUpdate{
		Entries:       moduTUITranscriptEntries(e.session, newModuTUIEventPresenter()),
		InfoCardLines: moduTUIInfoCardLines(e.session, e.session.GetModel()),
	})
	e.client.SetFooter(moduTUIFooter(e.session))
}
