package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openmodu/modu/pkg/providers"
)

func TestDeepSeekCacheUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		data := `{"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":80,"prompt_cache_miss_tokens":20},"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`
		if body["stream"] == true {
			data = "data: " + data + "\n\ndata: [DONE]\n\n"
		}
		w.Write([]byte(data))
	}))
	defer server.Close()
	p := New("deepseek", WithBaseURL(server.URL))
	req := &providers.ChatRequest{Model: "model"}
	res, err := p.Chat(context.Background(), req)
	if err != nil || res.Usage.CacheReadTokens != 80 {
		t.Errorf("chat %+v %v", res, err)
	}
	stream, err := p.Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for range stream.Events() {
	}
	msg, err := stream.Result()
	if err != nil || msg.Usage.CacheRead != 80 || msg.Usage.Input != 20 {
		t.Fatalf("stream %+v %v", msg, err)
	}
}

func TestNativeCacheKeyAndGatewayIsolation(t *testing.T) {
	for _, base := range []string{"https://api.openai.com/v1", "https://api.openai.com.example.org/v1"} {
		for _, responses := range []bool{false, true} {
			cfg := Config{baseURL: base}
			req := &providers.ChatRequest{Model: "m", Messages: []providers.Message{{Role: providers.RoleSystem, Content: "shared"}, {Role: providers.RoleUser, Content: "first"}}}
			body := func() map[string]any {
				var data []byte
				var err error
				if responses {
					data, err = (&responsesProvider{config: cfg}).buildBody(req, true)
				} else {
					data, err = (&openAIProvider{config: cfg}).buildBody(req, true)
				}
				var out map[string]any
				if err != nil || json.Unmarshal(data, &out) != nil {
					t.Fatal(err)
				}
				return out
			}
			if body()["prompt_cache_retention"] != nil {
				t.Error("default retention must remain unset")
			}
			req.CacheRetention = "24h"
			key := body()["prompt_cache_key"]
			if base == "https://api.openai.com/v1" {
				if body()["prompt_cache_retention"] != "24h" {
					t.Error("retention option lost")
				}
				req.Messages[1].Content = "next"
				if key == nil || key != body()["prompt_cache_key"] {
					t.Errorf("missing or unstable key: %v", key)
				}
			} else if key != nil || body()["prompt_cache_retention"] != nil {
				t.Errorf("unexpected gateway key %v", key)
			}
			cfg.extraBody = map[string]any{"prompt_cache_key": "manual", "prompt_cache_retention": "in_memory"}
			if b := body(); b["prompt_cache_key"] != "manual" || b["prompt_cache_retention"] != "in_memory" {
				t.Error("override lost")
			}
		}
	}
}
