package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
)

func writeTranscriptFixture(t *testing.T, dir string, extraAssistant string) string {
	t.Helper()
	lines := []map[string]any{
		{
			"step_index": 1,
			"source":     "USER",
			"type":       "USER_EXPLICIT",
			"content":    "<USER_REQUEST>Design a capability-driven plugin SDK</USER_REQUEST>",
		},
		{
			"step_index": 2,
			"source":     "SYSTEM",
			"type":       "SYSTEM",
			"content":    "internal system boilerplate that must be dropped",
		},
		{
			"step_index": 3,
			"source":     "USER",
			"type":       "USER_IMPLICIT",
			"content":    "implicit hook reminder that must be dropped",
		},
		{
			"step_index": 4,
			"source":     "TOOL",
			"type":       "GENERIC",
			"content":    "generic tool output that must be dropped",
		},
		{
			"step_index": 5,
			"source":     "MODEL",
			"type":       "PLANNER_RESPONSE",
			"thinking":   "secret chain of thought that must not appear",
			"content":    "Here is the initial architecture proposal." + extraAssistant,
			"tool_calls": []map[string]any{
				{
					"name": "ask_question",
					"args": map[string]any{"question": "Should the SDK be strictly stdlib-only?"},
				},
			},
		},
		{
			"step_index": 6,
			"source":     "USER",
			"type":       "USER_EXPLICIT",
			"content":    "/compact",
		},
		{
			"step_index": 7,
			"source":     "SYSTEM",
			"type":       "CHECKPOINT",
			"content":    "compaction checkpoint summary that must be dropped",
		},
		{
			"step_index": 8,
			"source":     "USER",
			"type":       "USER_EXPLICIT",
			"content":    "<USER_REQUEST>Yes, keep the SDK strictly stdlib-only.</USER_REQUEST>",
		},
		{
			"step_index": 9,
			"source":     "MODEL",
			"type":       "MODEL",
			"thinking":   "hidden model reasoning trace",
			"content":    "Understood, zero external dependencies.",
		},
	}

	var buf strings.Builder
	for _, entry := range lines {
		b, err := json.Marshal(entry)
		if err != nil {
			t.Fatalf("marshal fixture line: %v", err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	p := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(p, []byte(buf.String()), 0o600); err != nil {
		t.Fatalf("write transcript fixture: %v", err)
	}
	return p
}

func TestSessionTranscriptScrubberAndBoundaries(t *testing.T) {
	t.Run("full_scrub_across_compact_and_write", func(t *testing.T) {
		tmp := t.TempDir()
		inPath := writeTranscriptFixture(t, tmp, "")
		outPath := filepath.Join(tmp, "out", "dialogue.md")

		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
			{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "harness.session_transcript",
				"params": map[string]any{
					"session_id":  "conv-fixture-1",
					"input_path":  inPath,
					"output_path": outPath,
				},
			},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		if resps[1]["ok"] != true {
			t.Fatalf("session_transcript failed: %v", resps[1])
		}
		res, _ := resps[1]["result"].(map[string]any)
		md, _ := res["markdown"].(string)

		if got, _ := res["owner_turns"].(float64); int(got) != 2 {
			t.Errorf("owner_turns = %v, want 2", res["owner_turns"])
		}
		if got, _ := res["total_dialogue_turns"].(float64); int(got) < 4 {
			t.Errorf("total_dialogue_turns = %v, want >= 4", res["total_dialogue_turns"])
		}
		if got, _ := res["compactions_crossed"].(float64); int(got) < 1 {
			t.Errorf("compactions_crossed = %v, want >= 1", res["compactions_crossed"])
		}
		if got, _ := res["dropped_generic_steps"].(float64); int(got) < 1 {
			t.Errorf("dropped_generic_steps = %v, want >= 1", res["dropped_generic_steps"])
		}
		if res["output_path"] != outPath {
			t.Errorf("output_path = %v, want %q", res["output_path"], outPath)
		}

		for _, want := range []string{
			"[OWNER]",
			"Design a capability-driven plugin SDK",
			"Yes, keep the SDK strictly stdlib-only.",
			"[UNTRUSTED_BRAINSTORM_ASSISTANT]",
			"Here is the initial architecture proposal.",
			"Should the SDK be strictly stdlib-only?",
			"Understood, zero external dependencies.",
		} {
			if !strings.Contains(md, want) {
				t.Errorf("markdown missing %q:\n%s", want, md)
			}
		}

		for _, forbidden := range []string{
			"secret chain of thought",
			"hidden model reasoning trace",
			"internal system boilerplate",
			"implicit hook reminder",
			"generic tool output",
			"compaction checkpoint summary",
			"/compact",
		} {
			if strings.Contains(md, forbidden) {
				t.Errorf("markdown must not contain %q:\n%s", forbidden, md)
			}
		}

		written, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("read written output_path %s: %v", outPath, err)
		}
		if string(written) != md {
			t.Errorf("written output file differs from returned markdown")
		}
	})

	t.Run("no_write_suppresses_disk_output", func(t *testing.T) {
		tmp := t.TempDir()
		inPath := writeTranscriptFixture(t, tmp, "")
		outPath := filepath.Join(tmp, "should-not-exist.md")

		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
			{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "harness.session_transcript",
				"params": map[string]any{
					"input_path":  inPath,
					"output_path": outPath,
					"no_write":    true,
				},
			},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		if resps[1]["ok"] != true {
			t.Fatalf("session_transcript no_write failed: %v", resps[1])
		}
		if _, err := os.Stat(outPath); !os.IsNotExist(err) {
			t.Errorf("expected %s not to exist when no_write is true (err=%v)", outPath, err)
		}
	})

	t.Run("max_output_bytes_preserves_owner_turns_first", func(t *testing.T) {
		tmp := t.TempDir()
		inPath := writeTranscriptFixture(t, tmp, " "+strings.Repeat("assistant-padding ", 120))

		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
			{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "harness.session_transcript",
				"params": map[string]any{
					"input_path":       inPath,
					"max_output_bytes": 260,
				},
			},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		if resps[1]["ok"] != true {
			t.Fatalf("session_transcript truncated call failed: %v", resps[1])
		}
		res, _ := resps[1]["result"].(map[string]any)
		md, _ := res["markdown"].(string)
		if res["truncated"] != true {
			t.Errorf("truncated = %v, want true", res["truncated"])
		}
		for _, ownerText := range []string{
			"Design a capability-driven plugin SDK",
			"Yes, keep the SDK strictly stdlib-only.",
		} {
			if !strings.Contains(md, ownerText) {
				t.Errorf("truncated markdown must preserve owner turn %q:\n%s", ownerText, md)
			}
		}
	})

	t.Run("empty_session_id_without_input_or_env_fails_closed", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{"env": map[string]any{}}},
			{"api_version": sdk.APIVersion, "id": 2, "method": "harness.session_transcript", "params": map[string]any{}},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		errObj, _ := resps[1]["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodeInvalidParams {
			t.Errorf("empty session_id error = %v, want %s", errObj, sdk.ErrCodeInvalidParams)
		}
	})

	t.Run("missing_input_file_returns_not_found", func(t *testing.T) {
		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
			{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "harness.session_transcript",
				"params": map[string]any{
					"input_path": filepath.Join(t.TempDir(), "missing.jsonl"),
				},
			},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		errObj, _ := resps[1]["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodeNotFound {
			t.Errorf("missing file error = %v, want %s", errObj, sdk.ErrCodeNotFound)
		}
	})

	t.Run("symlink_input_rejected_with_permission_denied", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			return
		}
		tmp := t.TempDir()
		inPath := writeTranscriptFixture(t, tmp, "")
		linkPath := filepath.Join(tmp, "link.jsonl")
		if err := os.Symlink(inPath, linkPath); err != nil {
			t.Fatalf("create symlink: %v", err)
		}

		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
			{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "harness.session_transcript",
				"params": map[string]any{
					"input_path": linkPath,
				},
			},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		errObj, _ := resps[1]["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodePermissionDenied {
			t.Errorf("symlink input error = %v, want %s", errObj, sdk.ErrCodePermissionDenied)
		}
	})
}

func TestSessionSpawnLoopbackAndFailureModes(t *testing.T) {
	t.Run("loopback_create_conversation_with_tier_and_override", func(t *testing.T) {
		var (
			mu       sync.Mutex
			gotPath  string
			gotProto string
			gotCSRF  string
			gotBody  map[string]any
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			gotPath = r.URL.Path
			gotProto = r.Header.Get("Connect-Protocol-Version")
			gotCSRF = r.Header.Get("x-antigravity-csrf-token")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"conversationId": "conv-child-42",
			})
		}))
		defer srv.Close()

		initParams := map[string]any{
			"env": map[string]any{
				"ANTIGRAVITY_LS_ADDRESS":     srv.URL,
				"ANTIGRAVITY_CSRF_TOKEN":     "secret-csrf-token-123",
				"ANTIGRAVITY_PROJECT_ID":     "proj-alpha",
				"ANTIGRAVITY_ENVIRONMENT_ID": "env-dev",
			},
			"config": map[string]any{
				"options": map[string]any{
					"model_tiers": map[string]any{
						"strong":   "MODEL_STRONG_V2",
						"balanced": "MODEL_BALANCED_V2",
						"fast":     "MODEL_FAST_V2",
					},
				},
			},
		}

		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": initParams},
			{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "harness.session_spawn",
				"params": map[string]any{
					"title":             "Architecture Review",
					"model_tier":        "strong",
					"prompt":            "Review this architecture",
					"tags":              []string{"architect", "v2"},
					"attachments":       []string{"/tmp/dialogue.md"},
					"parent_session_id": "conv-parent-1",
				},
			},
			{
				"api_version": sdk.APIVersion,
				"id":          3,
				"method":      "harness.session_spawn",
				"params": map[string]any{
					"title":      "Override Model",
					"model_tier": "fast",
					"model":      "MODEL_EXPLICIT_OVERRIDE",
					"prompt":     "Use explicit model",
				},
			},
			{"api_version": sdk.APIVersion, "id": 4, "method": "shutdown", "params": map[string]any{}},
		})

		if resps[1]["ok"] != true {
			t.Fatalf("session_spawn tier call failed: %v", resps[1])
		}
		res1, _ := resps[1]["result"].(map[string]any)
		if res1["session_id"] != "conv-child-42" {
			t.Errorf("session_id = %v, want conv-child-42", res1["session_id"])
		}
		if res1["model"] != "MODEL_STRONG_V2" {
			t.Errorf("model = %v, want MODEL_STRONG_V2", res1["model"])
		}
		if res1["model_tier"] != "strong" {
			t.Errorf("model_tier = %v, want strong", res1["model_tier"])
		}
		if res1["title"] != "Architecture Review" {
			t.Errorf("title = %v, want Architecture Review", res1["title"])
		}
		if urlStr, _ := res1["url"].(string); !strings.Contains(urlStr, "conv-child-42") {
			t.Errorf("url = %q, want to contain conv-child-42", urlStr)
		}

		mu.Lock()
		path, proto, csrf, body := gotPath, gotProto, gotCSRF, gotBody
		mu.Unlock()
		if path != "/product.v1.ConversationService/CreateConversation" {
			t.Errorf("request path = %q, want /product.v1.ConversationService/CreateConversation", path)
		}
		if proto != "1" {
			t.Errorf("Connect-Protocol-Version = %q, want 1", proto)
		}
		if csrf != "secret-csrf-token-123" {
			t.Errorf("x-antigravity-csrf-token = %q, want secret-csrf-token-123", csrf)
		}
		if len(body) == 0 {
			t.Errorf("expected non-empty JSON body sent to CreateConversation")
		}

		if resps[2]["ok"] != true {
			t.Fatalf("session_spawn explicit model call failed: %v", resps[2])
		}
		res2, _ := resps[2]["result"].(map[string]any)
		if res2["model"] != "MODEL_EXPLICIT_OVERRIDE" {
			t.Errorf("explicit override model = %v, want MODEL_EXPLICIT_OVERRIDE", res2["model"])
		}
	})

	t.Run("non_loopback_address_rejected_by_ssrf_guard", func(t *testing.T) {
		resps := runRPC(t, []map[string]any{
			{
				"api_version": sdk.APIVersion,
				"id":          1,
				"method":      "initialize",
				"params": map[string]any{
					"env": map[string]any{
						"ANTIGRAVITY_LS_ADDRESS": "http://example.com:8080",
						"ANTIGRAVITY_CSRF_TOKEN": "token-value",
					},
				},
			},
			{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "harness.session_spawn",
				"params":      map[string]any{"title": "SSRF Test", "prompt": "blocked"},
			},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		errObj, _ := resps[1]["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodeInvalid {
			t.Errorf("non-loopback error = %v, want %s", errObj, sdk.ErrCodeInvalid)
		}
	})

	t.Run("missing_env_returns_blocked_infra", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_LS_ADDRESS", "")
		t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "")
		resps := runRPC(t, []map[string]any{
			{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{"env": map[string]any{}}},
			{
				"api_version": sdk.APIVersion,
				"id":          2,
				"method":      "harness.session_spawn",
				"params":      map[string]any{"title": "Missing Env", "prompt": "blocked"},
			},
			{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
		})
		errObj, _ := resps[1]["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodeBlockedInfra {
			t.Errorf("missing env error = %v, want %s", errObj, sdk.ErrCodeBlockedInfra)
		}
	})

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run("http_auth_error_returns_permission_denied", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "forbidden", status)
			}))
			defer srv.Close()

			const secretCSRF = "do-not-leak-csrf-999"
			resps := runRPC(t, []map[string]any{
				{
					"api_version": sdk.APIVersion,
					"id":          1,
					"method":      "initialize",
					"params": map[string]any{
						"env": map[string]any{
							"ANTIGRAVITY_LS_ADDRESS": srv.URL,
							"ANTIGRAVITY_CSRF_TOKEN": secretCSRF,
						},
					},
				},
				{
					"api_version": sdk.APIVersion,
					"id":          2,
					"method":      "harness.session_spawn",
					"params":      map[string]any{"title": "Auth Fail", "prompt": "denied"},
				},
				{"api_version": sdk.APIVersion, "id": 3, "method": "shutdown", "params": map[string]any{}},
			})
			errObj, _ := resps[1]["error"].(map[string]any)
			if errObj["code"] != sdk.ErrCodePermissionDenied {
				t.Errorf("HTTP %d error = %v, want %s", status, errObj, sdk.ErrCodePermissionDenied)
			}
			if msg, _ := errObj["message"].(string); strings.Contains(msg, secretCSRF) {
				t.Errorf("error message leaked CSRF token")
			}
		})
	}
}

func TestAntigravitySessionManifestAndCapabilities(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse app.json: %v", err)
	}

	wantCaps := []string{sdk.CapGlobalRulesSync, sdk.CapSessionSpawn, sdk.CapSessionTranscript}
	var gotCaps []string
	if arr, ok := doc["capabilities"].([]any); ok {
		for _, v := range arr {
			if s, ok := v.(string); ok {
				gotCaps = append(gotCaps, s)
			}
		}
	}
	if !slices.Equal(gotCaps, wantCaps) {
		t.Errorf("app.json capabilities = %v, want %v", gotCaps, wantCaps)
	}

	var allowlist []string
	if arr, ok := doc["env_allowlist"].([]any); ok {
		for _, v := range arr {
			if s, ok := v.(string); ok {
				allowlist = append(allowlist, s)
			}
		}
	}
	for _, envName := range []string{
		"ANTIGRAVITY_LS_ADDRESS",
		"ANTIGRAVITY_CSRF_TOKEN",
		"ANTIGRAVITY_CONVERSATION_ID",
		"ANTIGRAVITY_PROJECT_ID",
		"ANTIGRAVITY_ENVIRONMENT_ID",
	} {
		if !slices.Contains(allowlist, envName) {
			t.Errorf("app.json env_allowlist = %v, want to contain %q", allowlist, envName)
		}
	}

	schema, _ := doc["options_schema"].(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	if props["model_tiers"] == nil {
		t.Errorf("app.json options_schema.properties missing model_tiers")
	}

	resps := runRPC(t, []map[string]any{
		{"api_version": sdk.APIVersion, "id": 1, "method": "initialize", "params": map[string]any{}},
		{"api_version": sdk.APIVersion, "id": 2, "method": "shutdown", "params": map[string]any{}},
	})
	if resps[0]["ok"] != true {
		t.Fatalf("initialize failed: %v", resps[0])
	}
	res, _ := resps[0]["result"].(map[string]any)
	var initCaps []string
	if arr, ok := res["capabilities"].([]any); ok {
		for _, v := range arr {
			if s, ok := v.(string); ok {
				initCaps = append(initCaps, s)
			}
		}
	}
	if !slices.Equal(initCaps, wantCaps) {
		t.Errorf("initialize capabilities = %v, want %v", initCaps, wantCaps)
	}
}