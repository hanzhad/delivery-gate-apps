package adostate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func TestParseUnifiedDiffAndNormalizeCommits(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/a.go b/a.go",
		"new file mode 100644",
		"--- /dev/null",
		"+++ b/a.go",
		"@@ -0,0 +1,2 @@",
		"+package main",
		"+func f() {}",
		"diff --git a/old.go b/new.go",
		"rename from old.go",
		"rename to new.go",
		"--- a/old.go",
		"+++ b/new.go",
		"@@ -1 +1 @@",
		"-old",
		"+new",
	}, "\n") + "\n"

	files := ParseUnifiedDiff(diff)
	if len(files) != 2 {
		t.Fatalf("expected 2 files, got %d: %#v", len(files), files)
	}
	if files[0]["path"] != "a.go" || files[0]["status"] != "added" || files[0]["additions"] != 2 {
		t.Fatalf("unexpected file[0]: %#v", files[0])
	}
	if files[1]["path"] != "new.go" || files[1]["status"] != "renamed" || files[1]["previous_path"] != "old.go" || files[1]["deletions"] != 1 {
		t.Fatalf("unexpected file[1]: %#v", files[1])
	}

	commits := NormalizeCommits([]any{
		map[string]any{"SHA": "abc123", "Message": "feat: test\r\n", "parents": []any{"p1", " "}},
		map[string]any{"sha": ""},
	})
	if len(commits) != 1 || commits[0]["sha"] != "abc123" || commits[0]["message"] != "feat: test" {
		t.Fatalf("unexpected commits: %#v", commits)
	}

	noEOF := "diff --git a/f.txt b/f.txt\n--- a/f.txt\n+++ b/f.txt\n@@ -1 +1 @@\n-old\n\\ No newline at end of file\n+new\n\\ No newline at end of file\n"
	noEOFFiles := ParseUnifiedDiff(noEOF)
	if len(noEOFFiles) != 1 || noEOFFiles[0]["additions"] != 1 || noEOFFiles[0]["deletions"] != 1 || noEOFFiles[0]["added_bytes"] != 3 {
		t.Fatalf("unexpected no-newline diff parse: %#v", noEOFFiles)
	}
}

func TestCircuitBreakerAndGateReceipts(t *testing.T) {
	sd := t.TempDir()
	repo := "acme/demo"
	headSHA := strings.Repeat("a", 40)

	// No receipt initially.
	if HasValidReceipt(sd, repo, "feat/x", headSHA, "") {
		t.Fatal("expected false when receipt missing")
	}

	// Write valid receipt.
	rdir := filepath.Join(sd, "gate-receipts")
	if err := os.MkdirAll(rdir, 0o755); err != nil {
		t.Fatal(err)
	}
	recBytes, _ := json.Marshal(map[string]any{
		"allow_release": true,
		"repo":          repo,
		"head_sha":      headSHA,
		"status":        "MERGED",
	})
	if err := os.WriteFile(filepath.Join(rdir, SHA256Hex(repo+"\n"+headSHA)+".json"), recBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasValidReceipt(sd, repo, "feat/x", headSHA, "") {
		t.Fatal("expected valid receipt")
	}

	// Override session mismatch rejected.
	ovBytes, _ := json.Marshal(map[string]any{
		"allow_release":           true,
		"repo":                    repo,
		"head_sha":                headSHA,
		"status":                  "NEEDS_OWNER",
		"override_session_sha256": "want-sha",
	})
	if err := os.WriteFile(filepath.Join(rdir, SHA256Hex(repo+"\n"+headSHA)+".json"), ovBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if HasValidReceipt(sd, repo, "feat/x", headSHA, "other-sha") {
		t.Fatal("expected false on override_session_sha256 mismatch")
	}
	if !HasValidReceipt(sd, repo, "feat/x", headSHA, "want-sha") {
		t.Fatal("expected true on matching override_session_sha256")
	}

	// Circuit breaker detection.
	cbDir := filepath.Join(sd, "circuit-breakers")
	if err := os.MkdirAll(cbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cbBytes, _ := json.Marshal(map[string]any{"repo": repo, "workspace_id": "slot-1", "pr": 42})
	if err := os.WriteFile(filepath.Join(cbDir, "cb.json"), cbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	cb := FindCircuitBreaker(sd, repo, "slot-1", "")
	if cb == nil || int(cb["pr"].(float64)) != 42 {
		t.Fatalf("expected circuit breaker pr=42, got %#v", cb)
	}
}

func TestValidateDCFilesErrorsAndLeases(t *testing.T) {
	okFiles, err := ValidateDCFiles(map[string]any{"devcontainer.json": `{"image":"golang:1.24"}`})
	if err != nil || okFiles["devcontainer.json"] == "" {
		t.Fatalf("expected valid devcontainer_files, got %#v err=%v", okFiles, err)
	}
	for _, badKey := range []string{".env", "sub/.env.local", "key.pem", "secret.key", "../escape.json", "/abs.json"} {
		if _, err := ValidateDCFiles(map[string]any{badKey: "x"}); err == nil {
			t.Fatalf("expected error for forbidden devcontainer_files key %q", badKey)
		}
	}

	secret := strings.Repeat("e", 64)
	redacted := Redact("lease_token=" + secret)
	if strings.Contains(redacted, secret) || !strings.Contains(redacted, "[REDACTED]") {
		t.Fatalf("expected redacted secret, got %q", redacted)
	}

	code, msg := FormatEngineError(map[string]any{"code": "ERR_RAM_LOCKED", "message": "locked", "key": "forge"})
	if code != "ERR_RAM_LOCKED" || !strings.Contains(msg, "auth-unlock --key forge") {
		t.Fatalf("unexpected formatted error: code=%q msg=%q", code, msg)
	}
	if pe := MapEngineError("ERR_READONLY_REPO", "ro").(*sdk.ProtoError); pe.Code != sdk.ErrCodePermissionDenied {
		t.Fatalf("expected PERMISSION_DENIED, got %#v", pe)
	}
	if err := ValidateGitArg("--evil", "ref"); err == nil {
		t.Fatal("expected error for leading dash git arg")
	}

	leases := CollectLeases(map[string]any{
		"slots": []any{
			map[string]any{"slot_id": "slot-7", "holder": "h1", "state": "creating", "branch": "feat/a", "repo": "acme/demo"},
		},
	}, "/projects/demo", "slot-7")
	if len(leases) != 1 || leases[0]["state"] != "active" || leases[0]["branch"] != "feat/a" {
		t.Fatalf("unexpected leases: %#v", leases)
	}
}
