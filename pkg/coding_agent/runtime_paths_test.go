package coding_agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimePathsDoesNotCreateRuntimeDirs(t *testing.T) {
	root := t.TempDir()
	agentDir := filepath.Join(root, "agent")
	cwd := filepath.Join(root, "repo")

	paths := (&engine{
		agentDir: agentDir,
		cwd:      cwd,
	}).RuntimePaths()
	if want := filepath.Join(cwd, ".modu", "memory"); paths.ProjectMemoryDir != want {
		t.Fatalf("project memory path = %q, want %q", paths.ProjectMemoryDir, want)
	}

	for _, path := range []string{
		paths.ToolResultsDir,
		paths.RuntimeDir,
		paths.AsyncSubagentRunsDir,
		paths.ProjectMemoryDir,
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be created lazily, stat err=%v", path, err)
		}
	}
}
