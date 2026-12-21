package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/hanzhad/delivery-gate/sdk"
)

func TestSessionSpawnRejectsRedirectAndInvalidModelTier(t *testing.T) {
	t.Run("redirect_307_blocked_without_hitting_target", func(t *testing.T) {
		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			targetHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/leak", http.StatusTemporaryRedirect)
		}))
		defer redirector.Close()

		resps := runRPC(t, []map[string]any{
			{
				"api_version": sdk.APIVersion, "id": 1, "method": "initialize",
				"params": map[string]any{"env": map[string]any{"ANTIGRAVITY_LS_ADDRESS": redirector.URL, "ANTIGRAVITY_CSRF_TOKEN": "csrf-no-redirect"}},
			},
			{"api_version": sdk.APIVersion, "id": 2, "method": "harness.session_spawn", "params": map[string]any{"title": "Redirect", "prompt": "blocked"}},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		errObj, _ := resps[1]["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodeInvalid {
			t.Fatalf("redirect error = %v, want %s", errObj, sdk.ErrCodeInvalid)
		}
		if hits := targetHits.Load(); hits != 0 {
			t.Fatalf("redirect target received %d requests, want 0", hits)
		}
	})

	t.Run("invalid_model_tier_rejected_before_http", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		resps := runRPC(t, []map[string]any{
			{
				"api_version": sdk.APIVersion, "id": 1, "method": "initialize",
				"params": map[string]any{"env": map[string]any{"ANTIGRAVITY_LS_ADDRESS": srv.URL, "ANTIGRAVITY_CSRF_TOKEN": "token-value"}},
			},
			{"api_version": sdk.APIVersion, "id": 2, "method": "harness.session_spawn", "params": map[string]any{"title": "Bad Tier", "model_tier": "turbo", "prompt": "hi"}},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		errObj, _ := resps[1]["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodeInvalid {
			t.Fatalf("invalid tier error = %v, want %s", errObj, sdk.ErrCodeInvalid)
		}
		if hits.Load() != 0 {
			t.Fatalf("server received %d requests on invalid model_tier, want 0", hits.Load())
		}
	})
}

func TestSessionTranscriptSizeCapsUTF8AndAtomicWrite(t *testing.T) {
	t.Run("file_over_128mib_rejected", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "sparse.jsonl")
		f, err := os.Create(p)
		if err != nil {
			t.Fatalf("create sparse file: %v", err)
		}
		if err := f.Truncate((128 << 20) + 1); err != nil {
			_ = f.Close()
			t.Fatalf("truncate sparse file: %v", err)
		}
		_ = f.Close()

		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
			{"api_version": sdk.APIVersion, "id": 2, "method": "harness.session_transcript", "params": map[string]any{"input_path": p}},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		errObj, _ := resps[1]["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodeInvalid {
			t.Fatalf("sparse >128MiB error = %v, want %s", errObj, sdk.ErrCodeInvalid)
		}
	})

	t.Run("line_over_32mib_rejected", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "longline.jsonl")
		f, err := os.Create(p)
		if err != nil {
			t.Fatalf("create longline file: %v", err)
		}
		chunk := strings.Repeat("a", 1<<20)
		for i := 0; i < 33; i++ {
			if _, err := f.WriteString(chunk); err != nil {
				_ = f.Close()
				t.Fatalf("write chunk: %v", err)
			}
		}
		_ = f.Close()

		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
			{"api_version": sdk.APIVersion, "id": 2, "method": "harness.session_transcript", "params": map[string]any{"input_path": p}},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		errObj, _ := resps[1]["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodeInvalid {
			t.Fatalf(">32MiB line error = %v, want %s", errObj, sdk.ErrCodeInvalid)
		}
	})

	t.Run("default_512kib_cap_and_valid_utf8_truncation", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "big_utf8.jsonl")
		bigEmoji := strings.Repeat("🚀Привет", 40000)
		entry, _ := json.Marshal(map[string]any{
			"step_index": 1, "source": "USER", "type": "USER_EXPLICIT",
			"content": "<USER_REQUEST>" + bigEmoji + "</USER_REQUEST>",
		})
		if err := os.WriteFile(p, append(entry, '\n'), 0o600); err != nil {
			t.Fatalf("write utf8 fixture: %v", err)
		}

		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
			{"api_version": sdk.APIVersion, "id": 2, "method": "harness.session_transcript", "params": map[string]any{"input_path": p}},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		if resps[1]["ok"] != true {
			t.Fatalf("utf8 transcript failed: %v", resps[1])
		}
		res, _ := resps[1]["result"].(map[string]any)
		md, _ := res["markdown"].(string)
		if res["truncated"] != true {
			t.Fatalf("expected default 512KiB cap to truncate")
		}
		if len(md) > (512<<10)+1 {
			t.Fatalf("markdown len %d exceeds 512KiB cap", len(md))
		}
		if !utf8.ValidString(md) {
			t.Fatalf("truncated markdown is not valid UTF-8")
		}
		if !strings.Contains(md, "### [OWNER] (#1, step 1)") {
			t.Fatalf("expected owner step header in truncated output")
		}
	})

	t.Run("atomic_write_tightens_0644_to_0600_and_rejects_symlink_parent", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			return
		}
		tmp := t.TempDir()
		inPath := writeTranscriptFixture(t, tmp, "")

		outPath := filepath.Join(tmp, "existing.md")
		if err := os.WriteFile(outPath, []byte("old"), 0o644); err != nil {
			t.Fatalf("seed 0644 file: %v", err)
		}
		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
			{"api_version": sdk.APIVersion, "id": 2, "method": "harness.session_transcript", "params": map[string]any{"input_path": inPath, "output_path": outPath}},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		if resps[1]["ok"] != true {
			t.Fatalf("atomic write failed: %v", resps[1])
		}
		info, err := os.Stat(outPath)
		if err != nil {
			t.Fatalf("stat output: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("output mode = %o, want 0600", info.Mode().Perm())
		}

		realParent := filepath.Join(tmp, "real_parent")
		if err := os.MkdirAll(realParent, 0o700); err != nil {
			t.Fatalf("mkdir real_parent: %v", err)
		}
		linkParent := filepath.Join(tmp, "link_parent")
		if err := os.Symlink(realParent, linkParent); err != nil {
			t.Fatalf("symlink parent: %v", err)
		}
		resps2 := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
			{"api_version": sdk.APIVersion, "id": 2, "method": "harness.session_transcript", "params": map[string]any{"input_path": inPath, "output_path": filepath.Join(linkParent, "dialogue.md")}},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		errObj, _ := resps2[1]["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodePermissionDenied {
			t.Fatalf("symlink parent error = %v, want %s", errObj, sdk.ErrCodePermissionDenied)
		}
	})
}
