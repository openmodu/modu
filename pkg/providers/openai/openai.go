// Package openai provides OpenAI Responses and OpenAI-compatible Chat
// Completions providers.
package openai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/openmodu/modu/pkg/providers"
	"github.com/openmodu/modu/pkg/types"
)

// Config holds configuration for an OpenAI-compatible chat completions provider.
type Config struct {
	baseURL   string
	apiKey    string
	headers   map[string]string
	extraBody map[string]any
}

// Option is a functional option for Config.
type Option func(*Config)

// WithBaseURL sets the API endpoint base URL (required).
func WithBaseURL(url string) Option {
	return func(c *Config) { c.baseURL = url }
}

// WithAPIKey sets the bearer token used for authentication.
func WithAPIKey(key string) Option {
	return func(c *Config) { c.apiKey = key }
}

// WithHeaders sets additional HTTP headers to include in every request.
func WithHeaders(headers map[string]string) Option {
	return func(c *Config) { c.headers = headers }
}

// WithExtraBody sets extra top-level fields merged into every request body.
// This mirrors the OpenAI SDK's extra_body: provider-specific knobs such as
// DeepSeek's {"thinking": {"type": "disabled"}} or {"reasoning_effort": "..."}
// that have no first-class field in ChatRequest.
func WithExtraBody(extra map[string]any) Option {
	return func(c *Config) { c.extraBody = extra }
}

type chatUsage struct {
	PromptTokens         int `json:"prompt_tokens"`
	CompletionTokens     int `json:"completion_tokens"`
	TotalTokens          int `json:"total_tokens"`
	PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
	PromptTokensDetails  struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

func (u chatUsage) cachedTokens() int {
	// Some DeepSeek gateways supply only prompt_cache_hit_tokens.
	if u.PromptTokensDetails.CachedTokens > 0 {
		return u.PromptTokensDetails.CachedTokens
	}
	return u.PromptCacheHitTokens
}

// Never send OpenAI-only fields to compatible gateways unless explicitly
// configured through extraBody. The key groups a shared instruction prefix
// across sessions without exposing the prompt or user text.
func (c Config) applyPromptCache(payload map[string]any, req *providers.ChatRequest) {
	if strings.TrimRight(c.baseURL, "/") != "https://api.openai.com/v1" {
		return
	}
	if req.CacheRetention == "in_memory" || req.CacheRetention == "24h" {
		payload["prompt_cache_retention"] = req.CacheRetention
	}
	if len(req.Messages) == 0 || req.Messages[0].Role != providers.RoleSystem {
		return
	}
	system, _ := req.Messages[0].Content.(string)
	if system != "" {
		prefix := system[:min(len(system), 1024)]
		payload["prompt_cache_key"] = fmt.Sprintf("%x", sha256.Sum256([]byte(req.Model+"\x00"+prefix)))
	}
}

type openAIProvider struct {
	id     string
	config Config
}

// New creates a provider that speaks the OpenAI chat completions protocol.
// id identifies the provider (e.g. "openai", "lmstudio").
func New(id string, opts ...Option) providers.Provider {
	var cfg Config
	for _, o := range opts {
		o(&cfg)
	}
	return &openAIProvider{id: id, config: cfg}
}

func (p *openAIProvider) ID() string { return p.id }

func (p *openAIProvider) Chat(ctx context.Context, req *providers.ChatRequest) (*providers.ChatResponse, error) {
	body, err := p.buildBody(req, false)
	if err != nil {
		return nil, err
	}
	resp, err := p.doRequest(ctx, body)
	if err != nil {
		return nil, err
	}
	resp, err = p.retryWithoutReasoninglessAssistant(ctx, req, false, resp)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("%s: %s: %s", p.id, resp.Status, strings.TrimSpace(string(data)))
	}

	var raw struct {
		ID      string    `json:"id"`
		Model   string    `json:"model"`
		Usage   chatUsage `json:"usage"`
		Choices []struct {
			Message      providers.Message `json:"message"`
			FinishReason string            `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%s: decode response: %w", p.id, err)
	}
	out := &providers.ChatResponse{
		ID:    raw.ID,
		Model: raw.Model,
		Usage: providers.Usage{
			PromptTokens:     raw.Usage.PromptTokens,
			CompletionTokens: raw.Usage.CompletionTokens,
			TotalTokens:      raw.Usage.TotalTokens,
			CacheReadTokens:  raw.Usage.cachedTokens(),
		},
	}
	if len(raw.Choices) > 0 {
		out.Message = raw.Choices[0].Message
		out.FinishReason = raw.Choices[0].FinishReason
		out.ToolCalls = raw.Choices[0].Message.ToolCalls
	}
	return out, nil
}

func (p *openAIProvider) Stream(ctx context.Context, req *providers.ChatRequest) (types.EventStream, error) {
	body, err := p.buildBody(req, true)
	if err != nil {
		return nil, err
	}
	resp, err := p.doRequest(ctx, body)
	if err != nil {
		return nil, err
	}
	resp, err = p.retryWithoutReasoninglessAssistant(ctx, req, true, resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %s: %s", p.id, resp.Status, strings.TrimSpace(string(data)))
	}

	stream := types.NewEventStream()
	go p.readSSE(resp.Body, stream)
	return stream, nil
}

func (p *openAIProvider) retryWithoutReasoninglessAssistant(ctx context.Context, req *providers.ChatRequest, stream bool, resp *http.Response) (*http.Response, error) {
	if resp == nil || resp.StatusCode < 400 {
		return resp, nil
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if !strings.Contains(string(data), "reasoning_content") {
		resp.Body = io.NopCloser(bytes.NewReader(data))
		return resp, nil
	}
	retryReq, ok := requestWithoutReasoninglessAssistant(req)
	if !ok {
		resp.Body = io.NopCloser(bytes.NewReader(data))
		return resp, nil
	}
	body, err := p.buildBody(retryReq, stream)
	if err != nil {
		return nil, err
	}
	return p.doRequest(ctx, body)
}

func requestWithoutReasoninglessAssistant(req *providers.ChatRequest) (*providers.ChatRequest, bool) {
	if req == nil {
		return nil, false
	}
	out := *req
	out.Messages = make([]providers.Message, 0, len(req.Messages))
	changed := false
	skipToolResults := false
	for _, msg := range req.Messages {
		if msg.Role == providers.RoleAssistant && msg.ReasoningContent == "" {
			changed = true
			skipToolResults = len(msg.ToolCalls) > 0
			continue
		}
		if skipToolResults && msg.Role == providers.RoleTool {
			changed = true
			continue
		}
		skipToolResults = false
		out.Messages = append(out.Messages, msg)
	}
	return &out, changed
}

// readSSE parses an SSE stream in a separate goroutine and pushes granular events.
func (p *openAIProvider) readSSE(body io.ReadCloser, stream *types.EventStreamImpl) {
	defer body.Close()
	defer stream.Close()

	partial := &types.AssistantMessage{
		Role:       "assistant",
		Content:    []types.ContentBlock{},
		ProviderID: p.id,
	}
	stream.Push(types.StreamEvent{Type: types.EventStart, Partial: partial})

	textStarted := false
	thinkingStarted := false
	nextIndex := 0
	textIndex := -1
	thinkingIndex := -1

	type tcAcc struct {
		id       string
		name     string
		argsJSON strings.Builder
	}
	toolAccs := map[int]*tcAcc{}

	if err := providers.ScanSSEData(body, func(data string) bool {
		var chunk struct {
			ID      string     `json:"id"`
			Model   string     `json:"model"`
			Usage   *chatUsage `json:"usage"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function *struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return true
		}

		if chunk.Error != nil {
			partial.ErrorMessage = chunk.Error.Message
			partial.StopReason = "error"
			err := fmt.Errorf("%s", chunk.Error.Message)
			stream.Push(types.StreamEvent{
				Type:         types.EventError,
				Reason:       "error",
				ErrorMessage: partial,
				Error:        err,
			})
			stream.Resolve(partial, err)
			return false
		}

		if partial.Model == "" && chunk.Model != "" {
			partial.Model = chunk.Model
		}
		if chunk.Usage != nil {
			// prompt_tokens counts the whole input including any cache-hit
			// tokens, so subtract the cached portion to keep Input as the
			// fresh (billed-as-new) input and report the reuse under
			// CacheRead. Without this the same context is counted as new
			// input on every step and continuation turn.
			cached := chunk.Usage.cachedTokens()
			input := max(chunk.Usage.PromptTokens-cached, 0)
			partial.Usage = types.AgentUsage{
				Input:       input,
				Output:      chunk.Usage.CompletionTokens,
				CacheRead:   cached,
				TotalTokens: chunk.Usage.TotalTokens,
			}
		}
		if len(chunk.Choices) == 0 {
			return true
		}
		choice := chunk.Choices[0]
		if choice.FinishReason != "" {
			partial.StopReason = types.StopReason(choice.FinishReason)
		}

		delta := choice.Delta

		if rc := delta.ReasoningContent; rc != "" {
			if !thinkingStarted {
				thinkingStarted = true
				thinkingIndex = nextIndex
				nextIndex++
				ensureContentIndex(partial, thinkingIndex)
				partial.Content[thinkingIndex] = &types.ThinkingContent{Type: "thinking", Thinking: ""}
				stream.Push(types.StreamEvent{
					Type:         types.EventThinkingStart,
					ContentIndex: thinkingIndex,
					Partial:      partial,
				})
			}
			if tc, ok := getThinkingAt(partial, thinkingIndex); ok {
				tc.Thinking += rc
			}
			stream.Push(types.StreamEvent{
				Type:         types.EventThinkingDelta,
				ContentIndex: thinkingIndex,
				Delta:        rc,
				Partial:      partial,
			})
		}

		if content := delta.Content; content != "" {
			if thinkingStarted && !textStarted {
				contentStr := ""
				if tc, ok := getThinkingAt(partial, thinkingIndex); ok {
					contentStr = tc.Thinking
				}
				stream.Push(types.StreamEvent{
					Type:         types.EventThinkingEnd,
					ContentIndex: thinkingIndex,
					Content:      contentStr,
					Partial:      partial,
				})
			}
			if !textStarted {
				textStarted = true
				textIndex = nextIndex
				nextIndex++
				ensureContentIndex(partial, textIndex)
				partial.Content[textIndex] = &types.TextContent{Type: "text", Text: ""}
				stream.Push(types.StreamEvent{
					Type:         types.EventTextStart,
					ContentIndex: textIndex,
					Partial:      partial,
				})
			}
			if tc, ok := getTextAt(partial, textIndex); ok {
				tc.Text += content
			}
			stream.Push(types.StreamEvent{
				Type:         types.EventTextDelta,
				ContentIndex: textIndex,
				Delta:        content,
				Partial:      partial,
			})
		}

		for _, tc := range delta.ToolCalls {
			acc, ok := toolAccs[tc.Index]
			if !ok {
				acc = &tcAcc{}
				toolAccs[tc.Index] = acc
				ensureContentIndex(partial, nextIndex+tc.Index)
				name := ""
				if tc.Function != nil {
					name = tc.Function.Name
				}
				partial.Content[nextIndex+tc.Index] = &types.ToolCallContent{
					Type:      "toolCall",
					ID:        tc.ID,
					Name:      name,
					Arguments: map[string]any{},
				}
				stream.Push(types.StreamEvent{
					Type:         types.EventToolCallStart,
					ContentIndex: nextIndex + tc.Index,
					Partial:      partial,
				})
			}
			if tc.ID != "" {
				acc.id = tc.ID
			}
			if tc.Function != nil {
				if tc.Function.Name != "" {
					acc.name = tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					acc.argsJSON.WriteString(tc.Function.Arguments)
					stream.Push(types.StreamEvent{
						Type:         types.EventToolCallDelta,
						ContentIndex: nextIndex + tc.Index,
						Delta:        tc.Function.Arguments,
						Partial:      partial,
					})
				}
			}
		}
		return true
	}); err != nil {
		partial.ErrorMessage = err.Error()
		partial.StopReason = "error"
		stream.Push(types.StreamEvent{
			Type:         types.EventError,
			Reason:       "error",
			ErrorMessage: partial,
			Error:        err,
		})
		stream.Resolve(partial, err)
		return
	}

	if thinkingStarted && !textStarted {
		contentStr := ""
		if tc, ok := getThinkingAt(partial, thinkingIndex); ok {
			contentStr = tc.Thinking
		}
		stream.Push(types.StreamEvent{
			Type:         types.EventThinkingEnd,
			ContentIndex: thinkingIndex,
			Content:      contentStr,
			Partial:      partial,
		})
	}

	if textStarted {
		contentStr := ""
		if tc, ok := getTextAt(partial, textIndex); ok {
			contentStr = tc.Text
		}
		stream.Push(types.StreamEvent{
			Type:         types.EventTextEnd,
			ContentIndex: textIndex,
			Content:      contentStr,
			Partial:      partial,
		})
	}

	for i := 0; i < len(toolAccs); i++ {
		acc, ok := toolAccs[i]
		if !ok {
			continue
		}
		idx := nextIndex
		nextIndex++

		var args map[string]any
		if acc.argsJSON.Len() > 0 {
			_ = json.Unmarshal([]byte(acc.argsJSON.String()), &args)
		}
		if args == nil {
			args = map[string]any{}
		}

		tcc := &types.ToolCallContent{
			Type:      "toolCall",
			ID:        acc.id,
			Name:      acc.name,
			Arguments: args,
		}

		ensureContentIndex(partial, idx)
		partial.Content[idx] = tcc

		stream.Push(types.StreamEvent{
			Type:         types.EventToolCallEnd,
			ContentIndex: idx,
			ToolCall:     tcc,
			Partial:      partial,
		})
	}

	stream.Push(types.StreamEvent{
		Type:    types.EventDone,
		Reason:  partial.StopReason,
		Message: partial,
	})
	stream.Resolve(partial, nil)
}

func (p *openAIProvider) buildBody(req *providers.ChatRequest, stream bool) ([]byte, error) {
	if req.Model == "" {
		return nil, fmt.Errorf("%s: model must be specified in the request", p.id)
	}
	payload := map[string]any{
		"model":    req.Model,
		"messages": req.Messages,
		"stream":   stream,
	}
	if stream {
		payload["stream_options"] = map[string]any{"include_usage": true}
	}
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.MaxTokens != nil {
		payload["max_tokens"] = *req.MaxTokens
	}
	p.config.applyPromptCache(payload, req)
	// Merge provider-specific extra body fields (e.g. DeepSeek's thinking
	// toggle). Structural keys are protected so a stray config value can't
	// corrupt the request shape.
	for k, v := range p.config.extraBody {
		switch k {
		case "model", "messages", "stream", "stream_options":
			continue
		}
		payload[k] = v
	}
	return json.Marshal(payload)
}

func (p *openAIProvider) doRequest(ctx context.Context, body []byte) (*http.Response, error) {
	if p.config.baseURL == "" {
		return nil, fmt.Errorf("%s: BaseURL must be set", p.id)
	}
	url := strings.TrimRight(p.config.baseURL, "/") + "/chat/completions"

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.config.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.config.apiKey)
	}
	for k, v := range p.config.headers {
		httpReq.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 10 * time.Minute}
	return client.Do(httpReq)
}

// Helpers for array bounds protection and casting

func ensureContentIndex(msg *types.AssistantMessage, index int) {
	for len(msg.Content) <= index {
		msg.Content = append(msg.Content, nil)
	}
}

func getTextAt(msg *types.AssistantMessage, index int) (*types.TextContent, bool) {
	if index >= len(msg.Content) {
		return nil, false
	}
	tc, ok := msg.Content[index].(*types.TextContent)
	return tc, ok
}

func getThinkingAt(msg *types.AssistantMessage, index int) (*types.ThinkingContent, bool) {
	if index >= len(msg.Content) {
		return nil, false
	}
	tc, ok := msg.Content[index].(*types.ThinkingContent)
	return tc, ok
}
