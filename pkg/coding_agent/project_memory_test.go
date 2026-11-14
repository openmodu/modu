package coding_agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openmodu/modu/pkg/types"
)

func TestSessionProjectMemoryLifecycle(t *testing.T) {
	for _, migrate := range []bool{false, true} {
		name := "fresh"
		if migrate {
			name = "legacy"
		}
		t.Run(name, func(t *testing.T) {
			cwd, agentDir := t.TempDir(), t.TempDir()
			if migrate {
				legacy := filepath.Join(cwd, ".modu_code", "memory")
				if err := os.MkdirAll(legacy, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(legacy, "MEMORY.md"), []byte("existing project fact"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			session, err := NewCodingSession(CodingSessionOptions{
				Cwd: cwd, AgentDir: agentDir, Model: newTestModel(),
				GetAPIKey: func(string) (string, error) { return "", nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { session.Close("test") })
			memoryDir := filepath.Join(cwd, ".modu", "memory")
			if got := session.RuntimePaths().ProjectMemoryDir; got != memoryDir {
				t.Fatalf("runtime path = %q, want %q", got, memoryDir)
			}
			if migrate {
				if prompt := session.GetAgent().GetState().SystemPrompt; !strings.Contains(prompt, "existing project fact") {
					t.Fatal("migrated memory missing from session prompt")
				}
			} else if _, err := os.Stat(filepath.Join(cwd, ".modu")); !os.IsNotExist(err) {
				t.Fatalf("session initialization created project directory: %v", err)
			}
			var memo types.Tool
			for _, tool := range session.GetAgent().GetState().Tools {
				if tool.Name() == "memo" {
					memo = tool
				}
			}
			if memo == nil {
				t.Fatal("memo tool not registered")
			}
			for _, scope := range []string{"global", "project"} {
				if _, err := memo.Execute(context.Background(), "record-"+scope, map[string]any{
					"operation": "record_long_term", "scope": scope, "content": scope + " tool fact",
				}, nil); err != nil {
					t.Fatal(err)
				}
				if scope == "global" && !migrate {
					if _, err := os.Stat(filepath.Join(cwd, ".modu")); !os.IsNotExist(err) {
						t.Fatalf("global tool write created project directory: %v", err)
					}
				}
			}
			data, err := os.ReadFile(filepath.Join(memoryDir, "MEMORY.md"))
			if err != nil || !strings.Contains(string(data), "project tool fact") || strings.Contains(string(data), "global tool fact") {
				t.Fatalf("project tool write = %q, %v", data, err)
			}
			if migrate && !strings.Contains(string(data), "existing project fact") {
				t.Fatal("tool write lost migrated memory")
			}
			if _, err := os.Stat(filepath.Join(cwd, ".modu_code")); !os.IsNotExist(err) {
				t.Fatalf("legacy root remains: %v", err)
			}
		})
	}
}
