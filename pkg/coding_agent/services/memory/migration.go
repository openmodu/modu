package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MigrateLegacy moves existing project memory without overwriting a destination.
// Empty legacy storage is removed without creating the new project directory.
func MigrateLegacy(cwd string) error {
	legacyRoot := filepath.Join(cwd, ".modu_code")
	legacy := filepath.Join(legacyRoot, "memory")
	entries, err := os.ReadDir(legacy)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read legacy project memory: %w", err)
	}
	if len(entries) == 0 {
		_ = os.Remove(legacy)
		_ = os.Remove(legacyRoot) // Only removes the parent if it is also empty.
		return nil
	}
	// Organizer state alone is not project memory. Leave it untouched rather
	// than creating a project directory for global-only organization history.
	hasMemory := false
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".") {
			hasMemory = true
			break
		}
	}
	if !hasMemory {
		return nil
	}
	root := filepath.Join(cwd, ".modu")
	target := filepath.Join(root, "memory")
	if _, err := os.Lstat(target); err == nil {
		return fmt.Errorf("cannot migrate project memory: both %s and %s exist; merge them manually", legacy, target)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("check project memory destination: %w", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("create project memory directory: %w", err)
	}
	if err := os.Rename(legacy, target); err != nil {
		return fmt.Errorf("migrate project memory: %w", err)
	}
	_ = os.Remove(legacyRoot) // Preserve any unrelated legacy files.
	return nil
}
