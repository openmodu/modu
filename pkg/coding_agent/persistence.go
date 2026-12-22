package coding_agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/openmodu/modu/pkg/coding_agent/services/session"
	"github.com/openmodu/modu/pkg/types"
)

// messagesFilePath returns the path of the per-project messages snapshot.
// We use JSONL format to align with pi-mono.
func (s *engine) messagesFilePath() string {
	if s != nil && s.sessionManager != nil {
		return s.sessionManager.FilePath()
	}
	// Convert absolute path to a safe directory name: strip leading slash,
	// replace remaining slashes with underscores.
	dirName := strings.ReplaceAll(strings.TrimPrefix(s.cwd, "/"), "/", "_")
	if dirName == "" {
		dirName = "root"
	}
	return filepath.Join(s.agentDir, "sessions", dirName, "messages.jsonl")
}

// SaveMessages writes the current conversation messages to a JSONL file.
// It appends only new messages since the last save.
func (s *engine) SaveMessages() error {
	return nil
}

// RestoreMessages loads a previously saved message snapshot from JSONL.
// Returns (number_of_messages, error).
func (s *engine) RestoreMessages() (int, error) {
	msgs := messagesForPath(s.sessionTree.GetCurrentPath())
	if len(msgs) == 0 {
		return s.migrateOldMessagesJSON()
	}
	s.agent.ReplaceMessages(msgs)
	s.restoreTokenUsageFromMessages(msgs)
	s.lastSavedIndex = len(msgs)
	return len(msgs), nil
}

func messagesForPath(path []session.SessionEntry) []types.AgentMessage {
	var msgs []types.AgentMessage
	for _, entry := range path {
		if entry.Type == session.EntryTypeBranchSummary {
			if msg, ok := branchSummaryMessageFromSessionData(entry.Data); ok {
				msgs = append(msgs, msg)
			}
			continue
		}
		if entry.Type == session.EntryTypeCompaction {
			if replacement, ok := compactionReplacementMessages(entry.Data); ok {
				msgs = replacement
			}
			continue
		}
		if entry.Type != session.EntryTypeMessage {
			continue
		}
		msg, ok := agentMessageFromSessionData(entry.Data)
		if ok && msg != nil {
			msgs = append(msgs, msg)
		}
	}

	return msgs
}

func (s *engine) restoreTokenUsageFromMessages(msgs []types.AgentMessage) {
	if s == nil || s.ctxMgr == nil {
		return
	}
	s.ctxMgr.ResetUsage()
	lastUsage := 0
	for _, msg := range msgs {
		if tokens := agentMessageUsageTokens(msg); tokens > 0 {
			lastUsage = tokens
		}
	}
	if lastUsage > 0 {
		s.ctxMgr.RecordUsageSnapshot(lastUsage)
	}
}

func agentMessageUsageTokens(msg types.AgentMessage) int {
	switch m := msg.(type) {
	case types.AssistantMessage:
		return usageTokens(m.Usage)
	case *types.AssistantMessage:
		if m == nil {
			return 0
		}
		return usageTokens(m.Usage)
	default:
		return 0
	}
}

func usageTokens(usage types.AgentUsage) int {
	tokens := usage.TotalTokens
	if tokens == 0 {
		tokens = usage.Input + usage.Output + usage.CacheRead + usage.CacheWrite
	}
	if tokens < 0 {
		return 0
	}
	return tokens
}

func branchSummaryMessageFromSessionData(data any) (types.UserMessage, bool) {
	switch value := data.(type) {
	case session.BranchSummaryData:
		return (&BranchSummaryMessage{Summary: value.Summary, FromID: value.FromID, ToID: value.ToID}).ToLlmMessage(), true
	case map[string]any:
		summary, _ := value["summary"].(string)
		if strings.TrimSpace(summary) == "" {
			return types.UserMessage{}, false
		}
		fromID, _ := value["fromId"].(string)
		toID, _ := value["toId"].(string)
		return (&BranchSummaryMessage{Summary: summary, FromID: fromID, ToID: toID}).ToLlmMessage(), true
	default:
		return types.UserMessage{}, false
	}
}

// migrateOldMessagesJSON handles migration from older single JSON array to new JSONL.
func (s *engine) migrateOldMessagesJSON() (int, error) {
	oldPath := filepath.Join(filepath.Dir(s.messagesFilePath()), "messages.json")
	data, err := os.ReadFile(oldPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	// Read old format
	msgs, err := unmarshalAgentMessages(data)
	if err != nil {
		return 0, err
	}

	if len(msgs) == 0 {
		return 0, nil
	}

	// Set messages to memory and trigger save in new format
	s.agent.ReplaceMessages(msgs)
	s.restoreTokenUsageFromMessages(msgs)
	s.lastSavedIndex = 0 // force save all
	if err := s.SaveMessages(); err != nil {
		return 0, err
	}

	// Remove old file after successful migration
	_ = os.Remove(oldPath)

	return len(msgs), nil
}

// InputHistoryFile returns the path of the per-project input history file.
func (s *engine) InputHistoryFile() string {
	return filepath.Join(filepath.Dir(s.messagesFilePath()), "input_history")
}

// ClearSavedMessages deletes the messages snapshot for this project.
func (s *engine) ClearSavedMessages() error {
	s.lastSavedIndex = 0
	if s.sessionManager != nil {
		return s.sessionManager.Clear()
	}
	return nil
}

// ClearConversation clears both in-memory and persisted conversation context.
func (s *engine) ClearConversation() error {
	s.ClearSideThread()
	s.agent.Reset()
	s.resetMemoryPrefix()
	s.ctxMgr.ResetUsage()
	if s.rewindRecorder != nil {
		s.rewindRecorder.Reset()
	}
	return s.ClearSavedMessages()
}

// ── JSON marshaling ──────────────────────────────────────────────────────────

func unmarshalSingleAgentMessage(raw json.RawMessage) (types.AgentMessage, error) {
	var peek struct {
		Role string `json:"role"`
	}
	if err := json.Unmarshal(raw, &peek); err != nil {
		return nil, err
	}
	switch peek.Role {
	case "user":
		return unmarshalUserMessage(raw)
	case "assistant":
		return unmarshalAssistantMessage(raw)
	case "tool", types.RoleToolResult:
		return unmarshalToolResultMessage(raw)
	}
	return nil, fmt.Errorf("unknown role: %s", peek.Role)
}

func agentMessageFromSessionData(data any) (types.AgentMessage, bool) {
	switch v := data.(type) {
	case session.MessageData:
		switch msg := v.Content.(type) {
		case types.UserMessage, *types.UserMessage,
			types.AssistantMessage, *types.AssistantMessage,
			types.ToolResultMessage, *types.ToolResultMessage:
			return msg, true
		}
		switch v.Role {
		case types.RoleUser:
			return types.UserMessage{Role: "user", Content: v.Content}, true
		case types.RoleAssistant:
			if msg, ok := v.Content.(types.AssistantMessage); ok {
				return msg, true
			}
			if msg, ok := v.Content.(*types.AssistantMessage); ok {
				return msg, true
			}
			text, _ := v.Content.(string)
			return types.AssistantMessage{Role: "assistant", Content: []types.ContentBlock{&types.TextContent{Type: "text", Text: text}}}, true
		case types.RoleToolResult:
			if msg, ok := v.Content.(types.ToolResultMessage); ok {
				return msg, true
			}
			if msg, ok := v.Content.(*types.ToolResultMessage); ok {
				return msg, true
			}
		}
	case map[string]any:
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, false
		}
		msg, err := unmarshalSingleAgentMessage(raw)
		return msg, err == nil
	}
	return nil, false
}

func unmarshalUserMessage(raw json.RawMessage) (types.UserMessage, error) {
	var wire struct {
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		Timestamp int64           `json:"timestamp"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return types.UserMessage{}, err
	}

	var text string
	if err := json.Unmarshal(wire.Content, &text); err == nil {
		return types.UserMessage{Role: wire.Role, Content: text, Timestamp: wire.Timestamp}, nil
	}

	var contentRaws []json.RawMessage
	if err := json.Unmarshal(wire.Content, &contentRaws); err == nil {
		blocks, err := unmarshalContentBlocks(contentRaws)
		if err != nil {
			return types.UserMessage{}, err
		}
		return types.UserMessage{Role: wire.Role, Content: blocks, Timestamp: wire.Timestamp}, nil
	}

	var content any
	if err := json.Unmarshal(wire.Content, &content); err != nil {
		return types.UserMessage{}, err
	}
	return types.UserMessage{Role: wire.Role, Content: content, Timestamp: wire.Timestamp}, nil
}

func compactionReplacementMessages(data any) ([]types.AgentMessage, bool) {
	switch value := data.(type) {
	case session.CompactionData:
		if len(value.ReplacementMessages) > 0 {
			return cloneMessages(value.ReplacementMessages), true
		}
		if len(value.ReplacementMessageRaws) > 0 {
			return unmarshalAgentMessageRaws(value.ReplacementMessageRaws), true
		}
	case map[string]any:
		raw, ok := value["replacementMessages"]
		if !ok {
			return nil, false
		}
		data, err := json.Marshal(raw)
		if err != nil {
			return nil, false
		}
		var raws []json.RawMessage
		if err := json.Unmarshal(data, &raws); err != nil {
			return nil, false
		}
		return unmarshalAgentMessageRaws(raws), true
	}
	return nil, false
}

func cloneMessages(messages []types.AgentMessage) []types.AgentMessage {
	cloned := make([]types.AgentMessage, len(messages))
	copy(cloned, messages)
	return cloned
}

// unmarshalAgentMessages deserializes messages previously produced by old json array format.
func unmarshalAgentMessages(data []byte) ([]types.AgentMessage, error) {
	var raws []json.RawMessage
	if err := json.Unmarshal(data, &raws); err != nil {
		return nil, err
	}

	return unmarshalAgentMessageRaws(raws), nil
}

func unmarshalAgentMessageRaws(raws []json.RawMessage) []types.AgentMessage {
	msgs := make([]types.AgentMessage, 0, len(raws))
	for _, raw := range raws {
		msg, err := unmarshalSingleAgentMessage(raw)
		if err == nil && msg != nil {
			msgs = append(msgs, msg)
		}
	}
	return msgs
}

// unmarshalAssistantMessage reconstructs an AssistantMessage from raw JSON,
// dispatching on each content block's "type" field.
func unmarshalAssistantMessage(raw json.RawMessage) (types.AssistantMessage, error) {
	var wire struct {
		CachePrefix      *types.CachePrefix         `json:"cachePrefix,omitempty"`
		Role             string                     `json:"role"`
		Content          []json.RawMessage          `json:"content"`
		ProviderID       string                     `json:"provider,omitempty"`
		Model            string                     `json:"model,omitempty"`
		ProviderMetadata map[string]json.RawMessage `json:"providerMetadata,omitempty"`
		Usage            types.AgentUsage           `json:"usage"`
		StopReason       string                     `json:"stopReason,omitempty"`
		ErrorMessage     string                     `json:"errorMessage,omitempty"`
		Timing           *types.MessageTiming       `json:"timing,omitempty"`
		Timestamp        int64                      `json:"timestamp"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return types.AssistantMessage{}, err
	}
	blocks, err := unmarshalContentBlocks(wire.Content)
	if err != nil {
		return types.AssistantMessage{}, err
	}
	return types.AssistantMessage{
		Role:             wire.Role,
		Content:          blocks,
		ProviderID:       wire.ProviderID,
		Model:            wire.Model,
		ProviderMetadata: wire.ProviderMetadata,
		CachePrefix:      wire.CachePrefix,
		Usage:            wire.Usage,
		StopReason:       wire.StopReason,
		ErrorMessage:     wire.ErrorMessage,
		Timing:           wire.Timing,
		Timestamp:        wire.Timestamp,
	}, nil
}

// unmarshalToolResultMessage reconstructs a ToolResultMessage from raw JSON.
func unmarshalToolResultMessage(raw json.RawMessage) (types.ToolResultMessage, error) {
	var wire struct {
		Role       string            `json:"role"`
		ToolCallID string            `json:"toolCallId"`
		ToolName   string            `json:"toolName"`
		Content    []json.RawMessage `json:"content"`
		Details    any               `json:"details,omitempty"`
		BatchSize  int               `json:"batchSize,omitempty"`
		BatchID    string            `json:"batchId,omitempty"`
		IsError    bool              `json:"isError"`
		Timestamp  int64             `json:"timestamp"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return types.ToolResultMessage{}, err
	}
	blocks, err := unmarshalContentBlocks(wire.Content)
	if err != nil {
		return types.ToolResultMessage{}, err
	}
	return types.ToolResultMessage{
		Role:       wire.Role,
		ToolCallID: wire.ToolCallID,
		ToolName:   wire.ToolName,
		Content:    blocks,
		Details:    wire.Details,
		BatchSize:  wire.BatchSize,
		BatchID:    wire.BatchID,
		IsError:    wire.IsError,
		Timestamp:  wire.Timestamp,
	}, nil
}

// unmarshalContentBlocks dispatches each raw block on the "type" field.
func unmarshalContentBlocks(raws []json.RawMessage) ([]types.ContentBlock, error) {
	blocks := make([]types.ContentBlock, 0, len(raws))
	for _, raw := range raws {
		var peek struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &peek); err != nil {
			continue
		}
		switch peek.Type {
		case "text":
			var b types.TextContent
			if err := json.Unmarshal(raw, &b); err == nil {
				blocks = append(blocks, &b)
			}
		case "thinking":
			var b types.ThinkingContent
			if err := json.Unmarshal(raw, &b); err == nil {
				blocks = append(blocks, &b)
			}
		case "toolCall":
			var b types.ToolCallContent
			if err := json.Unmarshal(raw, &b); err == nil {
				blocks = append(blocks, &b)
			}
		case "image":
			var b types.ImageContent
			if err := json.Unmarshal(raw, &b); err == nil {
				blocks = append(blocks, &b)
			}
		}
	}
	return blocks, nil
}
