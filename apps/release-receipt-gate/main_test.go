package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk/sdktest"
)

func runRPC(t *testing.T, initParams map[string]any, requests []map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	errCh := make(chan error, 1)
	go func() {
		err := newApp().ServeStdio(inR, outW)
		_ = outW.Close()
		errCh <- err
	}()

	writeFrame := func(frame map[string]any) {
		b, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}

	br := bufio.NewReader(outR)
	readFrame := func() map[string]any {
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		var msg map[string]any
		if err := json.Unmarshal(line, &msg); err != nil {
			t.Fatalf("unmarshal frame %q: %v", string(line), err)
		}
		return msg
	}

	if initParams == nil {
		initParams = map[string]any{"app": "release-receipt-gate"}
	}
	writeFrame(map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": initParams})
	initResp := readFrame()
	if ok, _ := initResp["ok"].(bool); !ok {
		t.Fatalf("initialize failed: %#v", initResp)
	}

	responses := make([]map[string]any, 0, len(requests))
	for i, req := range requests {
		frame := map[string]any{"api_version": 1, "id": i + 2}
		for k, v := range req {
			frame[k] = v
		}
		writeFrame(frame)
		responses = append(responses, readFrame())
	}

	writeFrame(map[string]any{"api_version": 1, "id": len(requests) + 2, "method": "shutdown", "params": map[string]any{}})
	shutResp := readFrame()
	if ok, _ := shutResp["ok"].(bool); !ok {
		t.Fatalf("shutdown failed: %#v", shutResp)
	}
	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeStdio returned error: %v", err)
	}
	return initResp, responses
}

func receiptFilename(repo, headSHA string) string {
	sum := sha256.Sum256([]byte(repo + "\n" + headSHA))
	return hex.EncodeToString(sum[:]) + ".json"
}

func writeReceiptFile(t *testing.T, stateDir, subdir, repo, headSHA string, payload any) string {
	t.Helper()
	dir := filepath.Join(stateDir, subdir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	path := filepath.Join(dir, receiptFilename(repo, headSHA))
	var raw []byte
	switch v := payload.(type) {
	case string:
		raw = []byte(v)
	default:
		var err error
		raw, err = json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal receipt: %v", err)
		}
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write receipt %s: %v", path, err)
	}
	return path
}

func TestInitializeDescribeAndShutdown(t *testing.T) {
	initResp, resps := runRPC(t, nil, []map[string]any{
		{"method": "action.describe", "params": map[string]any{}},
	})
	initRes := initResp["result"].(map[string]any)
	if initRes["name"] != "release-receipt-gate" {
		t.Fatalf("unexpected app name: %#v", initRes)
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 1 || provides[0] != "hooks" {
		t.Fatalf("expected provides=[hooks], got %#v", provides)
	}
	meta := resps[0]["result"].(map[string]any)["actions"].(map[string]any)["verify_receipt"].(map[string]any)
	if meta["read_only"] != true || meta["mutating"] != false {
		t.Fatalf("unexpected verify_receipt metadata: %#v", meta)
	}
}

func TestVerifyReceiptPassesOnValidReceiptInReceiptsDir(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("PR_GATE_STATE_DIR", stateDir)
	repo := "acme/demo"
	headSHA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	writeReceiptFile(t, stateDir, "receipts", repo, headSHA, map[string]any{
		"schema":        1,
		"allow_release": true,
		"status":        "MERGED",
		"repo":          repo,
		"pr":            42,
		"head_sha":      headSHA,
		"base_ref":      "main",
		"recorded_at":   "2026-12-21T00:00:00Z",
	})

	_, resps := runRPC(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "verify_receipt",
				"event": map[string]any{
					"stage":    "release",
					"when":     "before",
					"repo":     repo,
					"branch":   "feat/42-demo",
					"head_sha": headSHA,
				},
			},
		},
	})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("expected ok response, got %#v", resps[0])
	}
	res := resps[0]["result"].(map[string]any)
	if res["decision"] != "continue" || res["verdict"] != nil {
		t.Fatalf("expected continue with valid receipt in receipts/, got %#v", res)
	}
}

func TestVerifyReceiptPassesOnValidReceiptInGateReceiptsDir(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("PR_GATE_STATE_DIR", stateDir)
	repo := "acme/demo"
	headSHA := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	writeReceiptFile(t, stateDir, "gate-receipts", repo, headSHA, map[string]any{
		"schema":        1,
		"allow_release": true,
		"status":        "READY_NO_MERGE",
		"repo":          repo,
		"pr":            43,
		"head_sha":      headSHA,
		"base_ref":      "main",
		"recorded_at":   "2026-12-21T00:00:00Z",
	})

	_, resps := runRPC(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "verify_receipt",
				"event": map[string]any{
					"stage":    "release",
					"when":     "before",
					"repo":     repo,
					"branch":   "feat/43-demo",
					"head_sha": headSHA,
				},
			},
		},
	})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("expected ok response, got %#v", resps[0])
	}
	res := resps[0]["result"].(map[string]any)
	if res["decision"] != "continue" || res["verdict"] != nil {
		t.Fatalf("expected continue with valid receipt in gate-receipts/, got %#v", res)
	}
}

func TestVerifyReceiptTightensReceiptMissingWhenAbsent(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("PR_GATE_STATE_DIR", stateDir)

	_, resps := runRPC(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "verify_receipt",
				"event": map[string]any{
					"stage":    "release",
					"when":     "before",
					"repo":     "acme/demo",
					"branch":   "feat/44-missing",
					"head_sha": "cccccccccccccccccccccccccccccccccccccccc",
				},
			},
		},
	})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("expected ok RPC response, got %#v", resps[0])
	}
	res := resps[0]["result"].(map[string]any)
	if res["decision"] != "tighten" {
		t.Fatalf("expected tighten when receipt missing, got %#v", res)
	}
	verdict, _ := res["verdict"].(map[string]any)
	if verdict == nil || int(verdict["exit_code"].(float64)) != 3 || verdict["status"] != "RECEIPT_MISSING" || verdict["allow_admin"] != false {
		t.Fatalf("expected RECEIPT_MISSING verdict (exit_code=3), got %#v", verdict)
	}
}

func TestVerifyReceiptTightensReceiptInvalidOnMismatchOrDisallowed(t *testing.T) {
	repo := "acme/demo"
	headSHA := "dddddddddddddddddddddddddddddddddddddddd"

	cases := []struct {
		name    string
		payload any
	}{
		{
			name: "head_sha mismatch",
			payload: map[string]any{
				"schema":        1,
				"allow_release": true,
				"status":        "MERGED",
				"repo":          repo,
				"pr":            45,
				"head_sha":      "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
				"base_ref":      "main",
				"recorded_at":   "2026-12-21T00:00:00Z",
			},
		},
		{
			name: "repo mismatch",
			payload: map[string]any{
				"schema":        1,
				"allow_release": true,
				"status":        "MERGED",
				"repo":          "other/repo",
				"pr":            45,
				"head_sha":      headSHA,
				"base_ref":      "main",
				"recorded_at":   "2026-12-21T00:00:00Z",
			},
		},
		{
			name: "allow_release false",
			payload: map[string]any{
				"schema":        1,
				"allow_release": false,
				"status":        "MERGED",
				"repo":          repo,
				"pr":            45,
				"head_sha":      headSHA,
				"base_ref":      "main",
				"recorded_at":   "2026-12-21T00:00:00Z",
			},
		},
		{
			name:    "corrupt json",
			payload: "{not-json",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			t.Setenv("PR_GATE_STATE_DIR", stateDir)
			writeReceiptFile(t, stateDir, "receipts", repo, headSHA, tc.payload)

			_, resps := runRPC(t, nil, []map[string]any{
				{
					"method": "action.run",
					"params": map[string]any{
						"action": "verify_receipt",
						"event": map[string]any{
							"stage":    "release",
							"when":     "before",
							"repo":     repo,
							"branch":   "feat/45-invalid",
							"head_sha": headSHA,
						},
					},
				},
			})
			if ok, _ := resps[0]["ok"].(bool); !ok {
				t.Fatalf("expected ok RPC response, got %#v", resps[0])
			}
			res := resps[0]["result"].(map[string]any)
			if res["decision"] != "tighten" {
				t.Fatalf("expected tighten on %s, got %#v", tc.name, res)
			}
			verdict, _ := res["verdict"].(map[string]any)
			if verdict == nil || int(verdict["exit_code"].(float64)) != 3 || verdict["status"] != "RECEIPT_INVALID" || verdict["allow_admin"] != false {
				t.Fatalf("expected RECEIPT_INVALID verdict (exit_code=3), got %#v", verdict)
			}
		})
	}
}

func TestUnknownActionReturnsError(t *testing.T) {
	_, resps := runRPC(t, nil, []map[string]any{
		{"method": "action.run", "params": map[string]any{"action": "other", "event": map[string]any{}}},
		{"method": "action.run", "params": map[string]any{"action": "", "event": map[string]any{}}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); ok {
			t.Fatalf("case %d expected error, got %#v", i, r)
		}
		if r["error"].(map[string]any)["code"] != "UNKNOWN_ACTION" {
			t.Fatalf("case %d expected UNKNOWN_ACTION, got %#v", i, r["error"])
		}
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newApp()
	})
}
