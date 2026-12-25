package contract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCatalogEnvAllowlistForbidsProtectedKeys(t *testing.T) {
	forbiddenKeys := []string{
		"DELIVERY_GATE_GUARDED",
		"DELIVERY_GATE_BYPASS",
	}

	pattern := filepath.Join(repoRootDir(t), "apps", "*", "app.json")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %s: %v", pattern, err)
	}
	if len(matches) == 0 {
		t.Fatalf("no app manifests matched %s", pattern)
	}

	for _, manifestPath := range matches {
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatalf("read %s: %v", manifestPath, err)
		}
		var mf struct {
			EnvAllowlist []string `json:"env_allowlist"`
		}
		if err := json.Unmarshal(raw, &mf); err != nil {
			t.Fatalf("parse %s: %v", manifestPath, err)
		}
		for _, key := range forbiddenKeys {
			if slices.Contains(mf.EnvAllowlist, key) {
				t.Errorf("%s env_allowlist = %v, must not contain forbidden key %q", manifestPath, mf.EnvAllowlist, key)
			}
		}
	}
}