package config

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestConfigStructureDocExamplesLoad holds docs/config-structure.md's
// complete example configs (#1329) to what the daemon accepts: each one
// must load and validate, and carry no key the decoder would ignore. A
// beginner copies these verbatim, so an example that drifts from the
// config schema is a broken first run.
func TestConfigStructureDocExamplesLoad(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "config-structure.md"))
	if err != nil {
		t.Fatalf("read doc: %v", err)
	}
	blocks := regexp.MustCompile("(?s)```yaml\n(.*?)```").FindAllSubmatch(data, -1)
	if len(blocks) < 3 {
		t.Fatalf("found %d yaml examples, want at least 3", len(blocks))
	}
	dir := t.TempDir()
	for i, b := range blocks {
		body := b[1]
		if k := UnknownKeys(body); len(k) > 0 {
			t.Errorf("example %d: unknown keys %v", i+1, k)
		}
		path := filepath.Join(dir, "config.yaml")
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err != nil {
			t.Errorf("example %d does not load: %v", i+1, err)
		}
	}
}
