package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openmodu/modu/pkg/providers"
	"github.com/openmodu/modu/pkg/types"
)

func TestBuildChatRequestEncodesImageBlocksAsOpenAIDataURLs(t *testing.T) {
	req := buildChatRequest(&types.Model{ID: "test-model"}, &types.LLMContext{
		Messages: []types.AgentMessage{
			types.UserMessage{Role: types.RoleUser, Content: []types.ContentBlock{
				&types.TextContent{Type: "text", Text: "inspect"},
				&types.ImageContent{Type: "image", MimeType: "image/png", Data: "cG5n"},
			}},
		},
	}, &types.SimpleStreamOptions{})

	raw, err := json.Marshal(req.Messages[0].Content)
	if err != nil {
		t.Fatal(err)
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || parts[0].Type != "text" || parts[0].Text != "inspect" {
		t.Fatalf("parts = %#v", parts)
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL.URL != "data:image/png;base64,cG5n" {
		t.Fatalf("image part = %#v", parts[1])
	}
}

func TestBuildChatRequestDropsUnknownToolCalls(t *testing.T) {
	req := buildChatRequest(&types.Model{ID: "test-model"}, &types.LLMContext{
		Tools: []types.ToolDefinition{{Name: "read"}},
		Messages: []types.AgentMessage{
			types.UserMessage{Role: types.RoleUser, Content: "commit it"},
			types.AssistantMessage{
				Role: types.RoleAssistant,
				Content: []types.ContentBlock{
					&types.ToolCallContent{Type: "toolCall", ID: "confirm-1", Name: "confirm", Arguments: map[string]any{"message": "确认提交？"}},
				},
				ProviderMetadata: map[string]json.RawMessage{
					"openai.responses.output": json.RawMessage(`[{"type":"function_call","call_id":"confirm-1","name":"confirm","arguments":"{}"}]`),
				},
			},
			types.ToolResultMessage{
				Role:       types.RoleToolResult,
				ToolCallID: "confirm-1",
				ToolName:   "confirm",
				Content:    []types.ContentBlock{&types.TextContent{Type: "text", Text: "Tool not found"}},
				IsError:    true,
			},
			types.UserMessage{Role: types.RoleUser, Content: "confirmed"},
		},
	}, &types.SimpleStreamOptions{})

	if len(req.Messages) != 2 {
		t.Fatalf("expected unknown tool call chain to be dropped, got %#v", req.Messages)
	}
	for _, msg := range req.Messages {
		if msg.Role == providers.RoleTool || len(msg.ToolCalls) > 0 || len(msg.ProviderMetadata) > 0 {
			t.Fatalf("expected no unknown tool message in request, got %#v", req.Messages)
		}
	}
}

func TestBuildChatRequestDropsOrphanToolResults(t *testing.T) {
	req := buildChatRequest(&types.Model{ID: "test-model"}, &types.LLMContext{
		Tools: []types.ToolDefinition{{Name: "read"}},
		Messages: []types.AgentMessage{
			types.UserMessage{Role: types.RoleUser, Content: "one"},
			types.ToolResultMessage{
				Role:       types.RoleToolResult,
				ToolCallID: "read-1",
				ToolName:   "read",
				Content:    []types.ContentBlock{&types.TextContent{Type: "text", Text: "file"}},
			},
		},
	}, &types.SimpleStreamOptions{})

	if len(req.Messages) != 1 {
		t.Fatalf("expected orphan tool result to be dropped, got %#v", req.Messages)
	}
	if req.Messages[0].Role != providers.RoleUser {
		t.Fatalf("expected user message only, got %#v", req.Messages)
	}
}

func TestBuildChatRequestKeepsOnlyCurrentTurnThinking(t *testing.T) {
	req := buildChatRequest(&types.Model{ID: "test-model"}, &types.LLMContext{
		Messages: []types.AgentMessage{
			types.UserMessage{Role: types.RoleUser, Content: "q1"},
			types.AssistantMessage{Role: types.RoleAssistant, Content: []types.ContentBlock{
				&types.ThinkingContent{Type: "thinking", Thinking: "old reasoning"},
				&types.TextContent{Type: "text", Text: "answer 1"},
			}},
			types.UserMessage{Role: types.RoleUser, Content: "q2"},
			types.AssistantMessage{Role: types.RoleAssistant, Content: []types.ContentBlock{
				&types.ThinkingContent{Type: "thinking", Thinking: "current reasoning"},
				&types.TextContent{Type: "text", Text: "answer 2"},
			}},
		},
	}, &types.SimpleStreamOptions{})

	var firstAssistant, lastAssistant *providers.Message
	for i := range req.Messages {
		if req.Messages[i].Role != providers.RoleAssistant {
			continue
		}
		if firstAssistant == nil {
			firstAssistant = &req.Messages[i]
		}
		lastAssistant = &req.Messages[i]
	}
	if firstAssistant == nil || lastAssistant == nil || firstAssistant == lastAssistant {
		t.Fatalf("expected two assistant messages, got %#v", req.Messages)
	}
	if firstAssistant.ReasoningContent != "" {
		t.Fatalf("expected historical thinking to be dropped, got %q", firstAssistant.ReasoningContent)
	}
	if lastAssistant.ReasoningContent != "current reasoning" {
		t.Fatalf("expected current-turn thinking to be kept, got %q", lastAssistant.ReasoningContent)
	}
}

func TestBuildChatRequestKeepsValidToolCallChain(t *testing.T) {
	req := buildChatRequest(&types.Model{ID: "test-model"}, &types.LLMContext{
		Tools: []types.ToolDefinition{{Name: "read"}},
		Messages: []types.AgentMessage{
			types.AssistantMessage{
				Role: types.RoleAssistant,
				Content: []types.ContentBlock{
					&types.ToolCallContent{Type: "toolCall", ID: "read-1", Name: "read", Arguments: map[string]any{"path": "README.md"}},
				},
				ProviderMetadata: map[string]json.RawMessage{
					"openai.responses.output": json.RawMessage(`[{"type":"function_call","call_id":"read-1","name":"read","arguments":"{}"}]`),
				},
			},
			types.ToolResultMessage{
				Role:       types.RoleToolResult,
				ToolCallID: "read-1",
				ToolName:   "read",
				Content:    []types.ContentBlock{&types.TextContent{Type: "text", Text: "content"}},
			},
		},
	}, &types.SimpleStreamOptions{})

	if len(req.Messages) != 2 {
		t.Fatalf("expected valid tool call chain, got %#v", req.Messages)
	}
	if len(req.Messages[0].ToolCalls) != 1 || req.Messages[1].Role != providers.RoleTool {
		t.Fatalf("expected assistant tool call plus tool result, got %#v", req.Messages)
	}
	if len(req.Messages[0].ProviderMetadata) == 0 {
		t.Fatal("expected complete tool chain to retain provider metadata")
	}
}

func TestBuildChatRequestDropsProviderMetadataForIncompleteToolChain(t *testing.T) {
	req := buildChatRequest(&types.Model{ID: "test-model"}, &types.LLMContext{
		Tools: []types.ToolDefinition{{Name: "read"}},
		Messages: []types.AgentMessage{
			types.AssistantMessage{
				Role: types.RoleAssistant,
				Content: []types.ContentBlock{
					&types.TextContent{Type: "text", Text: "Reading."},
					&types.ToolCallContent{Type: "toolCall", ID: "read-1", Name: "read", Arguments: map[string]any{"path": "README.md"}},
				},
				ProviderMetadata: map[string]json.RawMessage{
					"openai.responses.output": json.RawMessage(`[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Reading."}]},{"type":"function_call","call_id":"read-1","name":"read","arguments":"{}"}]`),
				},
			},
			types.UserMessage{Role: types.RoleUser, Content: "skip it"},
		},
	}, &types.SimpleStreamOptions{})

	if len(req.Messages) != 2 {
		t.Fatalf("unexpected messages: %#v", req.Messages)
	}
	assistant := req.Messages[0]
	if len(assistant.ToolCalls) != 0 || len(assistant.ProviderMetadata) != 0 || assistant.Content != "Reading." {
		t.Fatalf("incomplete tool chain retained provider state: %#v", assistant)
	}
}

func TestBuildChatRequestCarriesReasoningAndProviderMetadata(t *testing.T) {
	metadata := map[string]json.RawMessage{
		"openai.responses.output": json.RawMessage(`[{"type":"reasoning","encrypted_content":"opaque"}]`),
	}
	req := buildChatRequest(&types.Model{ID: "gpt-5"}, &types.LLMContext{
		Messages: []types.AgentMessage{
			types.AssistantMessage{
				Role:             types.RoleAssistant,
				Content:          []types.ContentBlock{&types.TextContent{Type: "text", Text: "answer"}},
				ProviderMetadata: metadata,
			},
		},
	}, &types.SimpleStreamOptions{Reasoning: types.ThinkingLevelHigh})

	if req.Reasoning != types.ThinkingLevelHigh {
		t.Fatalf("reasoning = %q, want high", req.Reasoning)
	}
	if len(req.Messages) != 1 {
		t.Fatalf("unexpected messages: %#v", req.Messages)
	}
	if got := string(req.Messages[0].ProviderMetadata["openai.responses.output"]); got != string(metadata["openai.responses.output"]) {
		t.Fatalf("provider metadata was not preserved: %q", got)
	}
}

func TestRepeatedLargeToolResultUsesEarlierCall(t *testing.T) {
	raw := strings.Repeat("log line\n", 650)
	var messages []providers.Message
	for _, id := range []string{"a", "b"} {
		messages = append(messages, providers.Message{Role: providers.RoleAssistant, ToolCalls: []providers.ToolCall{{ID: id}}}, providers.Message{Role: providers.RoleTool, ToolCallID: id, Name: "bash", Content: raw})
	}
	got := sanitizeProviderMessages(messages)
	if len(got) != 4 || got[1].Content != raw || got[3].ToolCallID != "b" || got[3].Content == raw || !strings.Contains(got[3].Content.(string), "call_id=a") {
		t.Fatal("repeated result not linked to original")
	}
	if messages[3].Content != raw || sanitizeProviderMessages(messages[2:])[1].Content != raw {
		t.Fatal("lost original after compaction")
	}
}
