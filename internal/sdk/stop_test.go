package sdk

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvalStopLeasesFailOpenOnEmptyOrUnwritableStateDir(t *testing.T) {
	openParams := map[string]any{
		"session_id":  "sess-unwritable",
		"head_sha":    "sha-1",
		"max_retries": 2,
		"events": []any{
			map[string]any{"workspace_id": "ws-1", "action": "acquire", "stop_status": ""},
		},
	}
	resEmpty := EvalStopLeases(openParams, "")
	if resEmpty.Decision == nil || resEmpty.Decision.Action != GuardAllow || !strings.Contains(strings.ToLower(resEmpty.Decision.Reason), "warning") {
		t.Fatalf("empty stateDir: expected allow with warning, got %#v", resEmpty.Decision)
	}
	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	resFile := EvalStopLeases(openParams, filePath)
	if resFile.Decision == nil || resFile.Decision.Action != GuardAllow || !strings.Contains(strings.ToLower(resFile.Decision.Reason), "warning") {
		t.Fatalf("unwritable stateDir: expected allow with warning, got %#v", resFile.Decision)
	}
}
