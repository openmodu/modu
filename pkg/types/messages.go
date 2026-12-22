package types

import "encoding/json"

// StopReason is the reason the model stopped generating.
type StopReason = string

const (
	RoleUser       = "user"
	RoleAssistant  = "assistant"
	RoleToolResult = "toolResult"
)

// AgentMessage is the interface for all message types in the conversation history.
type AgentMessage interface{}

// UserMessage is a message from the user.
type UserMessage struct {
	Role      string `json:"role"`
	Content   any    `json:"content"`
	Timestamp int64  `json:"timestamp"`
}

// AssistantMessage is a message from the assistant, containing rich content blocks.
type AssistantMessage struct {
	CachePrefix      *CachePrefix               `json:"cachePrefix,omitempty"`
	Role             string                     `json:"role"`
	Content          []ContentBlock             `json:"content"`
	ProviderID       string                     `json:"provider,omitempty"`
	Model            string                     `json:"model,omitempty"`
	ProviderMetadata map[string]json.RawMessage `json:"providerMetadata,omitempty"`
	Usage            AgentUsage                 `json:"usage"`
	StopReason       StopReason                 `json:"stopReason,omitempty"`
	ErrorMessage     string                     `json:"errorMessage,omitempty"`
	Timing           *MessageTiming             `json:"timing,omitempty"`
	Timestamp        int64                      `json:"timestamp"`
}

// CachePrefix fingerprints the common request inputs before provider encoding.
// These local diagnostics are not model instructions or a provider cache key.
type CachePrefix struct {
	System string `json:"system"`
	Tools  string `json:"tools"`
}

// MessageTiming records when a model call actually happened, in epoch
// milliseconds captured around the provider stream.
//
// Without it a persisted assistant message carries a single timestamp — the
// moment it was written, already complete — which cannot say how long the
// model waited before answering or how fast it decoded. FirstTokenMs is zero
// for a non-streaming reply, where no such moment exists to record.
type MessageTiming struct {
	RequestStartMs int64 `json:"requestStartMs,omitempty"`
	FirstTokenMs   int64 `json:"firstTokenMs,omitempty"`
	CompletedMs    int64 `json:"completedMs,omitempty"`
}

// ToolResultMessage carries the result of a tool call back to the model.
type ToolResultMessage struct {
	Role       string         `json:"role"`
	ToolCallID string         `json:"toolCallId"`
	ToolName   string         `json:"toolName"`
	Content    []ContentBlock `json:"content"`
	Details    any            `json:"details,omitempty"`
	BatchSize  int            `json:"batchSize,omitempty"`
	BatchID    string         `json:"batchId,omitempty"`
	IsError    bool           `json:"isError"`
	Timestamp  int64          `json:"timestamp"`
}

// ToolDefinition describes a tool available to the model.
type ToolDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

// LLMContext holds the full context passed to the LLM for a single turn.
type LLMContext struct {
	SystemPrompt string
	Messages     []AgentMessage
	Tools        []ToolDefinition
}
