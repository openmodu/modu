[English](README.md) | [中文](README_zh.md)

# LLM Provider

`pkg/providers` 定义统一的 Chat、流式请求契约和进程级 Provider 注册表。各协议的实现位于子包；本包不会把所有厂商特性压缩成一组最小公共选项。

## 提示缓存

仅当地址为 `https://api.openai.com/v1` 时，OpenAI Chat 和 Responses 根据模型和系统提示的前 1024 字节生成路由键。显式 `extraBody` 字段优先。Chat 在标准命中数缺失或为零时读取 DeepSeek 的 `prompt_cache_hit_tokens`。可选的 `ChatRequest.CacheRetention` 对支持的 OpenAI 模型接受 `in_memory` 或 `24h`，对原生 Anthropic 适配器接受 `5m` 或 `1h`，其余值不发送。

## Provider 契约

```go
type Provider interface {
	ID() string
	Stream(ctx context.Context, req *ChatRequest) (types.EventStream, error)
	Chat(ctx context.Context, req *ChatRequest) (*ChatResponse, error)
}
```

`Chat` 返回一条完整响应。`Stream` 返回事件流，调用方必须持续消费，直到流关闭。

## 注册并调用 Provider

```go
import (
	"context"
	"fmt"
	"os"

	"github.com/openmodu/modu/pkg/providers"
	"github.com/openmodu/modu/pkg/providers/openai"
)

p := openai.NewResponses(
	"openai",
	openai.WithBaseURL("https://api.openai.com/v1"),
	openai.WithAPIKey(os.Getenv("OPENAI_API_KEY")),
)
providers.Register(p)

registered, ok := providers.Get("openai")
if !ok {
	return fmt.Errorf("provider not registered")
}

response, err := registered.Chat(context.Background(), &providers.ChatRequest{
	Model: "gpt-4o",
	Messages: []providers.Message{
		{Role: providers.RoleUser, Content: "Hello"},
	},
})
```

重复注册同一 ID 会替换原 Provider。`List` 返回全部已注册 Provider，不保证顺序。

## 实现

| 服务 | 构造函数 | 边界 |
|---|---|---|
| OpenAI Responses | `openai.NewResponses(id, options...)` | 支持文本、图片、自定义函数、reasoning summary、typed streaming 和 usage；默认 `store=false` |
| OpenAI 兼容 Chat Completions | `openai.New(id, options...)` | 必须设置 `WithBaseURL`；支持 API Key、自定义 Header 和额外请求字段 |
| Anthropic Messages API | `anthropic.New(apiKey, model)` | 使用独立的 Anthropic 协议 |
| DeepSeek | `deepseek.New(apiKey)` | 使用 DeepSeek 的 OpenAI 兼容端点；Key 为空时读取 `DEEPSEEK_API_KEY` |
| Gemini | `gemini.New(ctx, apiKey, id, model)` | 使用 Google Gen AI SDK；Key 为空时返回错误 |

Ollama 和 LM Studio 使用 `openai.New`，并传入各自的本地 OpenAI 兼容地址。

Responses provider 会把 API 返回的完整 output Items 放进
`AssistantMessage.ProviderMetadata`。后续请求会重放这些 Items，并附上匹配
`call_id` 的 `function_call_output`；因此本地 session 恢复后，stateless
reasoning 和函数调用仍能继续。本实现不使用 `previous_response_id` 或
Conversations API，也不开放 OpenAI 托管的 web search、file search 等工具。

## 流式响应

```go
events, err := registered.Stream(ctx, &providers.ChatRequest{
	Model: "gpt-4o",
	Messages: []providers.Message{
		{Role: providers.RoleUser, Content: "Hello"},
	},
})
if err != nil {
	return err
}

for event := range events.Events() {
	if event.Type == "text_delta" {
		fmt.Print(event.Delta)
	}
}
```

## 目录

```text
pkg/providers/
├── provider.go       # Provider 接口
├── provider_types.go # 请求、响应、消息、工具和用量
├── registry.go       # 进程级注册表
├── models.go         # 模型元数据注册表
├── sse.go            # 共用 SSE 扫描器
├── openai/           # OpenAI Responses 与兼容 Chat Completions
├── anthropic/        # Anthropic Messages 实现
├── deepseek/         # DeepSeek 构造函数
└── gemini/           # Gemini 实现
```
