// Package sdktest provides in-process contract harnesses for delivery-gate SDK apps.
package sdktest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

// GuardRunner simulates the Layer B delivery-gate guard subprocess in-process.
type GuardRunner func(bin, subcmd string, payload map[string]any) (map[string]any, error)

// GuardBridgeFunc invokes a guard bridge over raw stdin bytes using a fake Layer B runner.
type GuardBridgeFunc func(stdin []byte, runner GuardRunner, dgBin string) map[string]any

type appManifest struct {
	APIVersion int      `json:"api_version"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Provides   []string `json:"provides"`
}

type guardManifest struct {
	Guard struct {
		PayloadMapping struct {
			MCPWrapper struct {
				Tool string `json:"tool"`
			} `json:"mcp_wrapper"`
		} `json:"payload_mapping"`
		ResponseMapping map[string]map[string]string `json:"response_mapping"`
	} `json:"guard"`
}

type pipeSession struct {
	t        *testing.T
	inW      *io.PipeWriter
	reader   *bufio.Reader
	serveErr chan error
}

func startPipeSession(t *testing.T, app *sdk.App) *pipeSession {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- app.ServeStdio(inR, outW)
		_ = outW.Close()
	}()
	return &pipeSession{t: t, inW: inW, reader: bufio.NewReader(outR), serveErr: serveErr}
}

func (s *pipeSession) call(frame map[string]any) map[string]any {
	s.t.Helper()
	if _, err := s.inW.Write(append(mustMarshal(s.t, frame), '\n')); err != nil {
		s.t.Fatalf("write request: %v", err)
	}
	line, err := s.reader.ReadBytes('\n')
	if err != nil {
		s.t.Fatalf("read response: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
		s.t.Fatalf("decode response %q: %v", string(line), err)
	}
	return resp
}

func (s *pipeSession) closeAndWait() {
	s.t.Helper()
	_ = s.inW.Close()
	if err := <-s.serveErr; err != nil {
		s.t.Fatalf("ServeStdio returned error: %v", err)
	}
}

func rpcReq(id any, method string, params any) map[string]any {
	return map[string]any{"api_version": sdk.APIVersion, "id": id, "method": method, "params": params}
}

// RunSDKAppContract verifies an SDK app's api_version 1 stdio contract against its app.json manifest.
func RunSDKAppContract(t *testing.T, appDir string, makeApp func() *sdk.App) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(appDir, "app.json"))
	if err != nil {
		t.Fatalf("read app.json in %s: %v", appDir, err)
	}
	var mf appManifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("decode app.json in %s: %v", appDir, err)
	}
	if mf.APIVersion != sdk.APIVersion {
		t.Fatalf("manifest api_version = %d, want %d", mf.APIVersion, sdk.APIVersion)
	}
	if strings.TrimSpace(mf.Name) == "" {
		t.Fatalf("manifest name is empty in %s", appDir)
	}
	wantProvides := append([]string{}, mf.Provides...)
	if len(wantProvides) == 0 && mf.Kind != "" {
		wantProvides = []string{mf.Kind}
	}
	slices.Sort(wantProvides)

	t.Run("InitializeUnknownMethodAndShutdown", func(t *testing.T) {
		sess := startPipeSession(t, makeApp())

		initResp := sess.call(rpcReq(1, "initialize", map[string]any{"app": mf.Name}))
		if initResp["api_version"] != float64(sdk.APIVersion) {
			t.Fatalf("initialize api_version = %#v, want %d", initResp["api_version"], sdk.APIVersion)
		}
		if ok, _ := initResp["ok"].(bool); !ok {
			t.Fatalf("initialize failed: %#v", initResp)
		}
		res, ok := initResp["result"].(map[string]any)
		if !ok {
			t.Fatalf("initialize result is not an object: %#v", initResp["result"])
		}
		if res["name"] != mf.Name {
			t.Fatalf("initialize name = %#v, want %q", res["name"], mf.Name)
		}
		if ver, _ := res["version"].(string); strings.TrimSpace(ver) == "" {
			t.Fatalf("initialize version is empty: %#v", res)
		}
		gotProvides := toStringSlice(t, res["provides"])
		slices.Sort(gotProvides)
		if !slices.Equal(gotProvides, wantProvides) {
			t.Fatalf("initialize provides = %v, want %v (from app.json)", gotProvides, wantProvides)
		}
		if _, ok := res["actions"].(map[string]any); !ok {
			t.Fatalf("initialize actions must be an object, got %#v", res["actions"])
		}
		if _, ok := res["protected_path_globs"].([]any); !ok {
			t.Fatalf("initialize protected_path_globs must be a list, got %#v", res["protected_path_globs"])
		}

		// Unknown method must return METHOD_NOT_FOUND, never BLOCKED_INFRA.
		assertErrorCode(t, sess.call(rpcReq(2, "__sdktest__.unknown_method", map[string]any{})), sdk.ErrCodeMethodNotFound)

		// Unsupported api_version and non-object params must return protocol errors.
		badVer := map[string]any{"api_version": 99, "id": 3, "method": "initialize", "params": map[string]any{}}
		assertErrorCode(t, sess.call(badVer), sdk.ErrCodeUnsupportedAPIVersion)
		assertErrorCode(t, sess.call(rpcReq(4, "__sdktest__.unknown_method", []any{1, 2})), sdk.ErrCodeInvalidParams)

		// Verify read-only method registration parity for hooks and non-harness guards.
		if slices.Contains(wantProvides, "hooks") {
			if resp := sess.call(rpcReq(5, "action.describe", map[string]any{})); resp["ok"] != true {
				t.Fatalf("hooks app failed action.describe: %#v", resp)
			}
		}
		if slices.Contains(wantProvides, "guard") && !slices.Contains(wantProvides, "harness") {
			resp := sess.call(rpcReq(6, "guard.eval", map[string]any{"tool_name": "read_file", "tool_args": map[string]any{}}))
			if resp["ok"] != true {
				t.Fatalf("guard app failed read-only guard.eval: %#v", resp)
			}
		}

		// Clean shutdown exits ServeStdio with nil error.
		stopResp := sess.call(rpcReq(99, "shutdown", map[string]any{}))
		if ok, _ := stopResp["ok"].(bool); !ok {
			t.Fatalf("shutdown failed: %#v", stopResp)
		}
		if stopRes, _ := stopResp["result"].(map[string]any); stopRes["stopped"] != true {
			t.Fatalf("shutdown stopped = %#v, want true", stopRes["stopped"])
		}
		sess.closeAndWait()
	})

	t.Run("CleanEOFExit", func(t *testing.T) {
		sess := startPipeSession(t, makeApp())
		if resp := sess.call(rpcReq(1, "initialize", map[string]any{"app": mf.Name})); resp["ok"] != true {
			t.Fatalf("initialize before EOF failed: %#v", resp)
		}
		sess.closeAndWait()
	})
}

// RunGuardBridgeContract verifies guard bridge manifest mappings, BOM stripping, MCP rewrite, and fail-closed behavior.
func RunGuardBridgeContract(t *testing.T, manifestPath string, runBridge GuardBridgeFunc) {
	t.Helper()
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read guard manifest %s: %v", manifestPath, err)
	}
	var mf guardManifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("decode guard manifest %s: %v", manifestPath, err)
	}
	wantCheckAsk := mf.Guard.ResponseMapping["check"]["ask"]
	wantStopDeny := mf.Guard.ResponseMapping["stop"]["deny"]
	wantStopAllow := mf.Guard.ResponseMapping["stop"]["allow"]
	if wantCheckAsk != "force_ask" || wantStopDeny != "continue" || wantStopAllow != "allow" {
		t.Fatalf("unexpected response_mapping: %#v", mf.Guard.ResponseMapping)
	}
	if mf.Guard.PayloadMapping.MCPWrapper.Tool != "call_mcp_tool" {
		t.Fatalf("manifest mcp_wrapper.tool = %q, want call_mcp_tool", mf.Guard.PayloadMapping.MCPWrapper.Tool)
	}

	repo := t.TempDir()
	dgDir := filepath.Join(repo, ".delivery-gate")
	if err := os.MkdirAll(dgDir, 0o755); err != nil {
		t.Fatalf("mkdir .delivery-gate: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dgDir, "config.json"), []byte(`{"version": 3}`), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}

	// 1. Nested response_mapping: check.ask -> force_ask, with UTF-8 BOM stripped.
	bomCheck := append([]byte{0xEF, 0xBB, 0xBF}, mustMarshal(t, map[string]any{
		"conversationId": "s-check",
		"cwd":            repo,
		"toolCall":       map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "echo ok"}},
	})...)
	askRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		return map[string]any{"decision": "ask", "reason": "confirm action"}, nil
	}
	if res := runBridge(bomCheck, askRunner, "/fake/dg"); res["decision"] != wantCheckAsk {
		t.Fatalf("BOM check.ask decision = %#v, want %q", res, wantCheckAsk)
	}

	// 2. Nested response_mapping: stop.deny -> continue (mapped response and runner error).
	stopBytes := mustMarshal(t, map[string]any{"conversationId": "s-stop", "cwd": repo, "fullyIdle": true})
	stopDenyRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		return map[string]any{"decision": wantStopDeny, "reason": "active slot"}, nil
	}
	if res := runBridge(stopBytes, stopDenyRunner, "/fake/dg"); res["decision"] != wantStopDeny {
		t.Fatalf("stop.deny decision = %#v, want %q", res, wantStopDeny)
	}
	errRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		return nil, errors.New("layer B failed")
	}
	if res := runBridge(stopBytes, errRunner, "/fake/dg"); res["decision"] != wantStopDeny {
		t.Fatalf("stop error decision = %#v, want %q", res, wantStopDeny)
	}

	// 3. call_mcp_tool rewrite preserves existing args and merges rewritten_args.
	mcpBytes := mustMarshal(t, map[string]any{
		"conversationId": "s-mcp",
		"cwd":            repo,
		"toolCall": map[string]any{
			"name": "call_mcp_tool",
			"args": map[string]any{"ToolName": "gate_merge", "Arguments": map[string]any{"pr": 58}},
		},
	})
	rewriteRunner := func(bin, subcmd string, payload map[string]any) (map[string]any, error) {
		return map[string]any{
			"decision":       "rewrite",
			"reason":         "bind session",
			"rewritten_args": map[string]any{"session": "s-mcp"},
		}, nil
	}
	mcpRes := runBridge(mcpBytes, rewriteRunner, "/fake/dg")
	if mcpRes["decision"] != "allow" {
		t.Fatalf("call_mcp_tool rewrite decision = %#v, want allow", mcpRes)
	}
	ow, _ := mcpRes["overwrite"].(map[string]any)
	inner, _ := ow["Arguments"].(map[string]any)
	if inner["session"] != "s-mcp" || inner["pr"] != float64(58) {
		t.Fatalf("call_mcp_tool overwrite.Arguments = %#v, want session=s-mcp and pr=58", inner)
	}

	// 4. Fail-closed on malformed JSON, empty input, and mutating-tool runner error.
	if res := runBridge([]byte("{bad-json"), askRunner, "/fake/dg"); res["decision"] != "deny" {
		t.Fatalf("malformed JSON decision = %#v, want deny", res)
	}
	if res := runBridge([]byte("   "), askRunner, "/fake/dg"); res["decision"] != "deny" {
		t.Fatalf("empty stdin decision = %#v, want deny", res)
	}
	mutBytes := mustMarshal(t, map[string]any{
		"conversationId": "s-mut",
		"cwd":            repo,
		"toolCall":       map[string]any{"name": "write_file", "args": map[string]any{"TargetFile": filepath.Join(repo, "a.txt")}},
	})
	if res := runBridge(mutBytes, errRunner, "/fake/dg"); res["decision"] != "deny" {
		t.Fatalf("mutating runner error decision = %#v, want deny", res)
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return b
}

func assertErrorCode(t *testing.T, resp map[string]any, wantCode string) {
	t.Helper()
	if resp["api_version"] != float64(sdk.APIVersion) {
		t.Fatalf("error api_version = %#v, want %d", resp["api_version"], sdk.APIVersion)
	}
	if ok, _ := resp["ok"].(bool); ok {
		t.Fatalf("expected ok=false with error %q, got %#v", wantCode, resp)
	}
	errObj, _ := resp["error"].(map[string]any)
	if errObj["code"] != wantCode {
		t.Fatalf("error code = %#v, want %q (full response: %#v)", errObj["code"], wantCode, resp)
	}
}

func toStringSlice(t *testing.T, raw any) []string {
	t.Helper()
	items, ok := raw.([]any)
	if !ok {
		t.Fatalf("expected list of strings, got %#v", raw)
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		s, ok := it.(string)
		if !ok {
			t.Fatalf("expected string element in %#v", items)
		}
		out = append(out, s)
	}
	return out
}
