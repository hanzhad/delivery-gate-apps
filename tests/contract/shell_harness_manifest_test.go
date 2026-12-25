package contract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestShellHarnessManifest(t *testing.T) {
	manifestPath := filepath.Join(repoRootDir(t), "apps", "shell-harness", "app.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}

	var mf struct {
		Name             string   `json:"name"`
		Kind             string   `json:"kind"`
		Provides         []string `json:"provides"`
		Scopes           []string `json:"scopes"`
		MinEngineVersion string   `json:"min_engine_version"`
		EnvAllowlist     []string `json:"env_allowlist"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("parse %s: %v", manifestPath, err)
	}

	if mf.Name != "shell-harness" {
		t.Errorf("name = %q, want %q", mf.Name, "shell-harness")
	}
	if mf.Kind != "harness" {
		t.Errorf("kind = %q, want %q", mf.Kind, "harness")
	}
	if want := []string{"harness"}; !slices.Equal(mf.Provides, want) {
		t.Errorf("provides = %v, want %v", mf.Provides, want)
	}
	if want := []string{"global"}; !slices.Equal(mf.Scopes, want) {
		t.Errorf("scopes = %v, want %v", mf.Scopes, want)
	}
	if mf.MinEngineVersion != "6.1.0" {
		t.Errorf("min_engine_version = %q, want %q", mf.MinEngineVersion, "6.1.0")
	}

	requiredEnv := []string{
		"DELIVERY_GATE_NON_INTERACTIVE",
	}
	for _, key := range requiredEnv {
		if !slices.Contains(mf.EnvAllowlist, key) {
			t.Errorf("env_allowlist = %v, missing %q", mf.EnvAllowlist, key)
		}
	}

	forbiddenEnv := []string{
		"DELIVERY_GATE_GUARDED",
		"DELIVERY_GATE_BYPASS",
	}
	for _, key := range forbiddenEnv {
		if slices.Contains(mf.EnvAllowlist, key) {
			t.Errorf("env_allowlist = %v, must not contain forbidden key %q", mf.EnvAllowlist, key)
		}
	}
}