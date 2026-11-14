package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrateLegacyPreservesMemoryAndUnrelatedFiles(t *testing.T) {
	cwd := t.TempDir()
	legacyRoot := filepath.Join(cwd, ".modu_code")
	legacy := filepath.Join(legacyRoot, "memory")
	files := map[string]string{
		"MEMORY.md":            "project fact",
		"memory_summary.md":    "summary",
		"202611/20261114.md":   "daily note",
		".organize-state.json": `{"status":"succeeded"}`,
	}
	for name, content := range files {
		path := filepath.Join(legacy, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unrelated := filepath.Join(legacyRoot, "keep.txt")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacy(cwd); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		path := filepath.Join(cwd, ".modu", "memory", name)
		data, err := os.ReadFile(path)
		if err != nil || string(data) != content {
			t.Fatalf("migrated %s = %q, %v", name, data, err)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("permissions for %s: %v, %v", name, info, err)
		}
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy memory remains: %v", err)
	}
	if data, err := os.ReadFile(unrelated); err != nil || string(data) != "keep" {
		t.Fatalf("unrelated file changed: %q, %v", data, err)
	}
	if err := MigrateLegacy(cwd); err != nil {
		t.Fatalf("repeated migration: %v", err)
	}
}

func TestMigrateLegacyWithoutProjectMemoryDoesNotCreateDirectory(t *testing.T) {
	for _, state := range []string{"missing", "empty", "organizer_only"} {
		t.Run(state, func(t *testing.T) {
			cwd := t.TempDir()
			legacy := filepath.Join(cwd, ".modu_code", "memory")
			if state != "missing" {
				if err := os.MkdirAll(legacy, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if state == "organizer_only" {
				if err := os.WriteFile(filepath.Join(legacy, ".organize-state.json"), []byte(`{}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := MigrateLegacy(cwd); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(cwd, ".modu")); !os.IsNotExist(err) {
				t.Fatalf("migration created project directory: %v", err)
			}
			if state == "empty" {
				if _, err := os.Stat(filepath.Join(cwd, ".modu_code")); !os.IsNotExist(err) {
					t.Fatalf("empty legacy directory remains: %v", err)
				}
			}
		})
	}
}

func TestMigrateLegacyRefusesToOverwriteDestination(t *testing.T) {
	cwd := t.TempDir()
	for _, dir := range []string{".modu_code", ".modu"} {
		path := filepath.Join(cwd, dir, "memory")
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "MEMORY.md"), []byte(dir), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := MigrateLegacy(cwd); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("expected a migration conflict, got %v", err)
	}
	for _, dir := range []string{".modu_code", ".modu"} {
		data, err := os.ReadFile(filepath.Join(cwd, dir, "memory", "MEMORY.md"))
		if err != nil || string(data) != dir {
			t.Fatalf("conflict changed %s memory: %q, %v", dir, data, err)
		}
	}
}
