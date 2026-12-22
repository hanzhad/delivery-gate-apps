package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
)

func callActionRaw(t *testing.T, app *socketPkgGuardApp, stateDir, action string, args []string, cwd string, options map[string]any) map[string]any {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- sdk.Serve(context.Background(), app, appMeta(), inR, outW, serveOptions(app)...)
		_ = outW.Close()
	}()

	reader := bufio.NewReader(outR)
	send := func(frame map[string]any) map[string]any {
		t.Helper()
		b, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatalf("write frame: %v", err)
		}
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		var resp map[string]any
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatalf("unmarshal frame: %v", err)
		}
		return resp
	}

	initResp := send(map[string]any{
		"api_version": 1,
		"id":          1,
		"method":      "initialize",
		"params":      map[string]any{"env": map[string]any{"state_dir": stateDir}},
	})
	if initResp["ok"] != true {
		t.Fatalf("initialize failed: %#v", initResp)
	}

	if options == nil {
		options = map[string]any{}
	}
	reqParams := map[string]any{
		"action":  action,
		"options": options,
		"event": map[string]any{
			"cwd":       cwd,
			"state_dir": stateDir,
			"options":   options,
		},
	}
	if len(args) > 0 {
		reqParams["args"] = args
	}

	resp := send(map[string]any{
		"api_version": 1,
		"id":          2,
		"method":      "action.run",
		"params":      reqParams,
	})

	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("sdk.Serve exited with error: %v", err)
	}
	return resp
}

func TestActionCheckVerdictsAndErrors(t *testing.T) {
	t.Run("missing_key_returns_blocked_infra_with_missing_env", func(t *testing.T) {
		t.Setenv("SOCKET_API_KEY", "")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		app, stateDir := newTestApp(t, srv.URL)
		resp := callActionRaw(t, app, stateDir, "check", []string{"pkg:npm/lodash@4.17.21"}, t.TempDir(), nil)
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("expected error response, got %#v", resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if errObj["code"] != "BLOCKED_INFRA" {
			t.Fatalf("error.code = %v, want BLOCKED_INFRA (%#v)", errObj["code"], resp)
		}
		details, _ := errObj["details"].(map[string]any)
		missing, _ := details["missing_env"].([]any)
		if len(missing) != 1 || missing[0] != "SOCKET_API_KEY" {
			t.Fatalf("details.missing_env = %#v, want [SOCKET_API_KEY]", missing)
		}
	})

	t.Run("http_429_returns_blocked_infra", func(t *testing.T) {
		t.Setenv("SOCKET_API_KEY", testSocketKey)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		app, stateDir := newTestApp(t, srv.URL)
		resp := callActionRaw(t, app, stateDir, "check", []string{"pkg:npm/lodash@4.17.21"}, t.TempDir(), nil)
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("expected error response on 429, got %#v", resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if errObj["code"] != "BLOCKED_INFRA" {
			t.Fatalf("error.code = %v, want BLOCKED_INFRA", errObj["code"])
		}
	})

	t.Run("findings_warn_and_ok_verdicts", func(t *testing.T) {
		t.Setenv("SOCKET_API_KEY", testSocketKey)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			purls := decodePURLRequest(t, r)
			switch purls[0] {
			case "pkg:npm/evil@1.0.0":
				writeNDJSON(t, w, map[string]any{
					"name":   "evil",
					"alerts": []map[string]any{{"type": "malware", "severity": "critical", "category": "malware"}},
				})
			case "pkg:npm/risky@1.0.0":
				writeNDJSON(t, w, map[string]any{
					"name":   "risky",
					"alerts": []map[string]any{{"type": "installScripts", "severity": "middle", "category": "supplyChainRisk"}},
				})
			default:
				writeNDJSON(t, w, map[string]any{"name": "clean", "alerts": []any{}})
			}
		}))
		defer srv.Close()

		app, stateDir := newTestApp(t, srv.URL)

		findResp := callActionRaw(t, app, stateDir, "check", []string{"pkg:npm/evil@1.0.0"}, t.TempDir(), nil)
		if findResp["ok"] != true {
			t.Fatalf("expected protocol ok for findings result, got %#v", findResp)
		}
		findRes, _ := findResp["result"].(map[string]any)
		if findRes["ok"] != false || findRes["verdict"] != "FINDINGS" {
			t.Fatalf("findings result = %#v, want ok=false verdict=FINDINGS", findRes)
		}

		warnResp := callActionRaw(t, app, stateDir, "check", []string{"pkg:npm/risky@1.0.0"}, t.TempDir(), nil)
		warnRes, _ := warnResp["result"].(map[string]any)
		if warnRes["ok"] != true || warnRes["verdict"] != "WARN" {
			t.Fatalf("warn result = %#v, want ok=true verdict=WARN", warnRes)
		}

		okResp := callActionRaw(t, app, stateDir, "check", []string{"pkg:npm/clean@1.0.0"}, t.TempDir(), nil)
		okRes, _ := okResp["result"].(map[string]any)
		if okRes["ok"] != true || okRes["verdict"] != "OK" {
			t.Fatalf("clean result = %#v, want ok=true verdict=OK", okRes)
		}
	})
}

func TestActionScanLockfileChunksAndWarmsCache(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)
	dir := t.TempDir()
	var lines []string
	for i := 0; i < 260; i++ {
		lines = append(lines, fmt.Sprintf("pkg-%03d==1.0.0", i))
	}
	writeFixture(t, dir, "requirements.txt", strings.Join(lines, "\n")+"\n")

	var reqCount atomic.Int32
	var maxBatch atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		purls := decodePURLRequest(t, r)
		n := int32(len(purls))
		for {
			cur := maxBatch.Load()
			if n <= cur || maxBatch.CompareAndSwap(cur, n) {
				break
			}
		}
		recs := make([]map[string]any, 0, len(purls))
		for _, pu := range purls {
			recs = append(recs, map[string]any{"name": pu, "alerts": []any{}})
		}
		writeNDJSON(t, w, recs...)
	}))
	defer srv.Close()

	app, stateDir := newTestApp(t, srv.URL)
	resp := callActionRaw(t, app, stateDir, "scan-lockfile", []string{dir}, dir, nil)
	if resp["ok"] != true {
		t.Fatalf("scan-lockfile failed: %#v", resp)
	}
	resMap, _ := resp["result"].(map[string]any)
	if resMap["ok"] != true || resMap["verdict"] != "OK" {
		t.Fatalf("scan-lockfile result = %#v, want ok=true verdict=OK", resMap)
	}
	if reqCount.Load() < 2 {
		t.Fatalf("expected >= 2 chunked API requests for 260 PURLs, got %d", reqCount.Load())
	}
	if maxBatch.Load() > 250 {
		t.Fatalf("batch size %d exceeded 250 PURL limit", maxBatch.Load())
	}

	// Subsequent inline guard.eval should hit the warm lockfile cache with 0 extra HTTP calls.
	before := reqCount.Load()
	guardRes := evalSocketGuard(t, app, map[string]any{
		"tool_name": "Bash",
		"tokens":    []string{"pip", "install", "-r", "requirements.txt"},
		"args":      map[string]any{"command": "pip install -r requirements.txt"},
		"context":   map[string]any{"cwd": dir},
		"options":   map[string]any{"max_inline_packages": 250, "cache_ttl_sec": 900},
	})
	assertGuardAllowedOrNoMatch(t, "warm lockfile cache hit", guardRes)
	if reqCount.Load() != before {
		t.Fatalf("expected 0 extra HTTP calls on warm cache hit, got %d", reqCount.Load()-before)
	}
}

func TestActionStatusNeverLeaksKey(t *testing.T) {
	t.Run("absent_key", func(t *testing.T) {
		t.Setenv("SOCKET_API_KEY", "")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		app, stateDir := newTestApp(t, srv.URL)
		resp := callActionRaw(t, app, stateDir, "status", nil, t.TempDir(), nil)
		if resp["ok"] != true {
			t.Fatalf("status without key failed: %#v", resp)
		}
		resMap, _ := resp["result"].(map[string]any)
		if resMap["present"] != false {
			t.Fatalf("status present = %v, want false (%#v)", resMap["present"], resMap)
		}
	})

	t.Run("present_key_never_echoed", func(t *testing.T) {
		t.Setenv("SOCKET_API_KEY", testSocketKey)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeNDJSON(t, w, map[string]any{"name": "ok", "alerts": []any{}})
		}))
		defer srv.Close()

		app, stateDir := newTestApp(t, srv.URL)
		resp := callActionRaw(t, app, stateDir, "status", nil, t.TempDir(), nil)
		if resp["ok"] != true {
			t.Fatalf("status with key failed: %#v", resp)
		}
		raw, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal status response: %v", err)
		}
		if strings.Contains(string(raw), testSocketKey) {
			t.Fatalf("status response leaked SOCKET_API_KEY")
		}
		resMap, _ := resp["result"].(map[string]any)
		if resMap["present"] != true {
			t.Fatalf("status present = %v, want true (%#v)", resMap["present"], resMap)
		}
	})
}

func TestActionScanLockfileFailsClosedOnMissingOrEmpty(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeNDJSON(t, w, map[string]any{"name": "ok", "alerts": []any{}})
	}))
	defer srv.Close()

	emptyDir := t.TempDir()
	zeroFileDir := t.TempDir()
	writeFixture(t, zeroFileDir, "requirements.txt", "# only comments\n")

	cases := []struct {
		name   string
		target string
	}{
		{name: "nonexistent_path", target: filepath.Join(t.TempDir(), "missing-dir")},
		{name: "empty_dir", target: emptyDir},
		{name: "zero_purls_lockfile", target: zeroFileDir},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app, stateDir := newTestApp(t, srv.URL)
			resp := callActionRaw(t, app, stateDir, "scan-lockfile", []string{tc.target}, tc.target, nil)
			if ok, _ := resp["ok"].(bool); ok {
				t.Fatalf("%s: expected BLOCKED_INFRA error, got %#v", tc.name, resp)
			}
			errObj, _ := resp["error"].(map[string]any)
			if errObj["code"] != "BLOCKED_INFRA" {
				t.Fatalf("%s: error.code = %v, want BLOCKED_INFRA", tc.name, errObj["code"])
			}
			cacheDir := filepath.Join(stateDir, "cache", "socket-pkg-guard")
			if entries, err := os.ReadDir(cacheDir); err == nil && len(entries) > 0 {
				t.Fatalf("%s: expected no cache files written, found %d", tc.name, len(entries))
			}
		})
	}
}

func TestActionCheckFailsClosedWhenNoPackagesSubmitted(t *testing.T) {
	t.Setenv("SOCKET_API_KEY", testSocketKey)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeNDJSON(t, w, map[string]any{"name": "ok", "alerts": []any{}})
	}))
	defer srv.Close()

	app, stateDir := newTestApp(t, srv.URL)

	cases := []struct {
		name string
		args []string
		opts map[string]any
	}{
		{name: "no_args", args: nil, opts: nil},
		{name: "only_allowlisted_purl", args: []string{"pkg:npm/esbuild"}, opts: map[string]any{"allowlisted_purls": []any{"pkg:npm/esbuild"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := callActionRaw(t, app, stateDir, "check", tc.args, t.TempDir(), tc.opts)
			if ok, _ := resp["ok"].(bool); ok {
				t.Fatalf("%s: expected error response, got %#v", tc.name, resp)
			}
			errObj, _ := resp["error"].(map[string]any)
			if errObj["code"] != "BLOCKED_INFRA" {
				t.Fatalf("%s: error.code = %v, want BLOCKED_INFRA", tc.name, errObj["code"])
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls when no packages submitted, got %d", calls.Load())
	}
}
