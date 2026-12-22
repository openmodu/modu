package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"net"
	"strings"
	"time"

	"github.com/openmodu/modu/pkg/types"
)

const (
	defaultMaxRetries    = 3
	defaultBaseDelayMs   = 1000
	defaultMaxDelayMs    = 30000
	defaultRetryJitterMs = 500
)

type DefaultLLM struct{}

func (DefaultLLM) Complete(ctx context.Context, input types.LLMInput) (*types.AssistantMessage, error) {
	return completeWithRetry(ctx, input)
}

func completeWithRetry(ctx context.Context, input types.LLMInput) (*types.AssistantMessage, error) {
	maxDelayMs := defaultMaxDelayMs
	if input.Options.MaxRetryDelayMs > 0 {
		maxDelayMs = input.Options.MaxRetryDelayMs
	}

	var lastErr error
	for attempt := 0; attempt <= defaultMaxRetries; attempt++ {
		if attempt > 0 {
			if err := sleepBeforeRetry(ctx, attempt, maxDelayMs); err != nil {
				return nil, err
			}
		}
		msg, err := completeOnce(ctx, input)
		if err == nil {
			return msg, nil
		}
		lastErr = err
		if !isRetryableError(err) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("max retries (%d) exceeded: %w", defaultMaxRetries, lastErr)
}

func completeOnce(ctx context.Context, input types.LLMInput) (*types.AssistantMessage, error) {
	if err := requireModel(input.Options.Model); err != nil {
		return nil, err
	}
	streamFn := input.Options.StreamFn
	if streamFn == nil {
		streamFn = StreamDefault
	}

	messages := input.Context.Messages
	if input.Options.TransformContext != nil {
		next, err := input.Options.TransformContext(ctx, messages)
		if err != nil {
			return nil, err
		}
		messages = next
	}

	if input.Options.ConvertToLLM != nil {
		next, err := input.Options.ConvertToLLM(messages)
		if err != nil {
			return nil, err
		}
		messages = next
	} else {
		messages = defaultConvertToLLM(messages)
	}

	apiKey := input.Options.APIKey
	if input.Options.GetAPIKey != nil {
		key, err := input.Options.GetAPIKey(input.Options.Model.ProviderID)
		if err == nil && key != "" {
			apiKey = key
		}
	}

	tools := toolDefinitions(input.Context.Tools)
	prefix := requestPrefix(input.Context.SystemPrompt, tools)
	// Stamped before the provider call so the recorded wait includes connecting
	// and the model's own latency, not just what arrives on the stream.
	requestStart := time.Now()
	response, err := streamFn(ctx, input.Options.Model, &types.LLMContext{
		SystemPrompt: input.Context.SystemPrompt,
		Messages:     []types.AgentMessage(messages),
		Tools:        tools,
	}, &types.SimpleStreamOptions{
		StreamOptions: types.StreamOptions{
			Temperature:     input.Options.Temperature,
			MaxTokens:       input.Options.MaxTokens,
			APIKey:          apiKey,
			CacheRetention:  input.Options.CacheRetention,
			SessionID:       input.Options.SessionID,
			Headers:         input.Options.Headers,
			MaxRetryDelayMs: input.Options.MaxRetryDelayMs,
		},
		Reasoning:       input.Options.Reasoning,
		ThinkingBudgets: input.Options.ThinkingBudgets,
	})
	if err != nil {
		return nil, err
	}
	return collectAssistantMessage(response, input.Events, requestStart, prefix)
}

func requestPrefix(system string, tools []types.ToolDefinition) *types.CachePrefix {
	data, err := json.Marshal(tools)
	if err != nil {
		return nil
	}
	return &types.CachePrefix{
		System: fmt.Sprintf("%x", sha256.Sum256([]byte(system))),
		Tools:  fmt.Sprintf("%x", sha256.Sum256(data)),
	}
}

func defaultConvertToLLM(messages []types.AgentMessage) []types.AgentMessage {
	out := make([]types.AgentMessage, 0, len(messages))
	for _, message := range messages {
		switch roleOf(message) {
		case types.RoleUser, types.RoleAssistant, types.RoleToolResult:
			out = append(out, message)
		}
	}
	return out
}

func collectAssistantMessage(
	response types.EventStream, events types.EventSink, requestStart time.Time, prefix *types.CachePrefix,
) (*types.AssistantMessage, error) {
	if events == nil {
		events = discardEvents{}
	}
	addedStart := false
	// The first event carrying content is the first token. EventStart only
	// opens the message and carries none, so it must not count.
	var firstToken time.Time
	for event := range response.Events() {
		switch event.Type {
		case types.EventStart:
			if event.Partial != nil {
				addedStart = true
				events.Emit(types.Event{Type: types.EventTypeMessageStart, Message: *event.Partial})
			}
		case types.EventTextStart, types.EventTextDelta, types.EventTextEnd,
			types.EventThinkingStart, types.EventThinkingDelta, types.EventThinkingEnd,
			types.EventToolCallStart, types.EventToolCallDelta, types.EventToolCallEnd:
			if firstToken.IsZero() {
				firstToken = time.Now()
			}
			if event.Partial != nil {
				events.Emit(types.Event{Type: types.EventTypeMessageUpdate, Message: *event.Partial, StreamEvent: &event})
			}
		case types.EventDone, types.EventError:
			finalMessage, err := response.Result()
			if err != nil {
				return nil, err
			}
			if finalMessage == nil {
				return nil, fmt.Errorf("missing final message")
			}
			finalMessage.CachePrefix = prefix
			applyMessageTiming(finalMessage, requestStart, firstToken)
			if !addedStart {
				events.Emit(types.Event{Type: types.EventTypeMessageStart, Message: *finalMessage})
			}
			events.Emit(types.Event{Type: types.EventTypeMessageEnd, Message: *finalMessage})
			return finalMessage, nil
		}
	}

	finalMessage, err := response.Result()
	if err != nil {
		return nil, err
	}
	if finalMessage == nil {
		return nil, fmt.Errorf("missing final message")
	}
	finalMessage.CachePrefix = prefix
	applyMessageTiming(finalMessage, requestStart, firstToken)
	if !addedStart {
		events.Emit(types.Event{Type: types.EventTypeMessageStart, Message: *finalMessage})
	}
	events.Emit(types.Event{Type: types.EventTypeMessageEnd, Message: *finalMessage})
	return finalMessage, nil
}

// applyMessageTiming stamps the model call's real clock onto the reply. A
// provider that already reported timing keeps it.
func applyMessageTiming(message *types.AssistantMessage, requestStart, firstToken time.Time) {
	if message == nil || message.Timing != nil || requestStart.IsZero() {
		return
	}
	timing := types.MessageTiming{
		RequestStartMs: requestStart.UnixMilli(),
		CompletedMs:    time.Now().UnixMilli(),
	}
	if !firstToken.IsZero() {
		timing.FirstTokenMs = firstToken.UnixMilli()
	}
	message.Timing = &timing
}

func sleepBeforeRetry(ctx context.Context, attempt int, maxDelayMs int) error {
	baseDelay := float64(defaultBaseDelayMs) * math.Pow(2, float64(attempt-1))
	if baseDelay > float64(maxDelayMs) {
		baseDelay = float64(maxDelayMs)
	}
	jitter := rand.Float64() * float64(defaultRetryJitterMs)
	delay := time.Duration(baseDelay+jitter) * time.Millisecond

	select {
	case <-time.After(delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := err.(net.Error); ok {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, pattern := range []string{
		"429", "rate limit", "too many requests",
		"500", "internal server error",
		"502", "bad gateway",
		"503", "service unavailable", "overloaded",
		"504", "gateway timeout",
		"connection refused", "connection reset",
		"eof", "broken pipe",
		"timeout", "timed out",
		"temporary", "unavailable",
	} {
		if strings.Contains(lower, pattern) {
			return true
		}
	}
	return false
}
