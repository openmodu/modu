package agent

import (
	"context"
	"testing"

	"github.com/openmodu/modu/pkg/types"
)

type orderedTool string

func (t orderedTool) Name() string        { return string(t) }
func (t orderedTool) Label() string       { return string(t) }
func (t orderedTool) Description() string { return string(t) + " description" }
func (t orderedTool) Parameters() any     { return map[string]any{"type": "object"} }
func (t orderedTool) Execute(context.Context, string, map[string]any, types.ToolUpdateCallback) (types.ToolResult, error) {
	return types.ToolResult{}, nil
}

func TestToolDefinitionsSortMCPToolsAfterOtherTools(t *testing.T) {
	definitions := toolDefinitions([]types.Tool{
		orderedTool("mcp__zeta__search"),
		orderedTool("write"),
		orderedTool("mcp__alpha__search"),
		orderedTool("read"),
	})

	want := []string{"read", "write", "mcp__alpha__search", "mcp__zeta__search"}
	for i, name := range want {
		if definitions[i].Name != name {
			t.Fatalf("tool %d = %q, want %q", i, definitions[i].Name, name)
		}
	}
}

func TestRequestPrefixUsesCanonicalToolDefinitions(t *testing.T) {
	a := toolDefinitions([]types.Tool{orderedTool("write"), orderedTool("read")})
	b := toolDefinitions([]types.Tool{orderedTool("read"), orderedTool("write")})
	first := requestPrefix("prompt", a)
	if first == nil || *first != *requestPrefix("prompt", b) {
		t.Fatal("tool discovery order changed prefix")
	}
	b[0].Parameters = map[string]any{"type": "string"}
	if first.Tools == requestPrefix("prompt", b).Tools {
		t.Fatal("schema change was missed")
	}
	if first.System == requestPrefix("updated", a).System {
		t.Fatal("system change was missed")
	}
}
