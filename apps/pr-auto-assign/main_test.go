package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk/sdktest"
)

type hostCallback struct {
	Method string
	Params map[string]any
}

type hostHandler func(method string, params map[string]any) map[string]any

func runInteractive(t *testing.T, initParams map[string]any, requests []map[string]any, handler hostHandler) (map[string]any, []map[string]any, []hostCallback) {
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
		initParams = map[string]any{"app": "pr-auto-assign"}
	}
	writeFrame(map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": initParams})
	initResp := readFrame()
	if ok, _ := initResp["ok"].(bool); !ok {
		t.Fatalf("initialize failed: %#v", initResp)
	}

	var responses []map[string]any
	var callbacks []hostCallback
	for i, req := range requests {
		reqID := i + 2
		frame := map[string]any{"api_version": 1, "id": reqID}
		for k, v := range req {
			frame[k] = v
		}
		writeFrame(frame)
		for {
			msg := readFrame()
			if method, hasMethod := msg["method"].(string); hasMethod {
				cbParams, _ := msg["params"].(map[string]any)
				if cbParams == nil {
					cbParams = map[string]any{}
				}
				callbacks = append(callbacks, hostCallback{Method: method, Params: cbParams})
				var reply map[string]any
				if handler != nil {
					reply = handler(method, cbParams)
				} else {
					reply = map[string]any{"ok": false, "error": map[string]any{"code": "UNEXPECTED", "message": method}}
				}
				respFrame := map[string]any{"api_version": 1, "id": msg["id"]}
				for k, v := range reply {
					respFrame[k] = v
				}
				writeFrame(respFrame)
				continue
			}
			responses = append(responses, msg)
			break
		}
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
	return initResp, responses, callbacks
}

func TestInitializeDescribeAndShutdown(t *testing.T) {
	initResp, resps, cbs := runInteractive(t, nil, []map[string]any{
		{"method": "action.describe", "params": map[string]any{}},
	}, nil)
	if len(cbs) != 0 {
		t.Fatalf("expected 0 callbacks, got %#v", cbs)
	}
	initRes := initResp["result"].(map[string]any)
	if initRes["name"] != "pr-auto-assign" || initRes["version"] != "0.3.0" {
		t.Fatalf("unexpected init result: %#v", initRes)
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 1 || provides[0] != "hooks" {
		t.Fatalf("expected provides=[hooks], got %#v", provides)
	}
	assignMeta := resps[0]["result"].(map[string]any)["actions"].(map[string]any)["assign"].(map[string]any)
	if assignMeta["read_only"] != false || assignMeta["mutating"] != true {
		t.Fatalf("unexpected assign metadata: %#v", assignMeta)
	}
}

func TestAssignCallsHostForgeAssignAndMergesOptions(t *testing.T) {
	handler := func(method string, _ map[string]any) map[string]any {
		if method != "host.forge_assign" {
			t.Fatalf("unexpected host callback method: %q", method)
		}
		return map[string]any{"ok": true, "result": map[string]any{"assigned": true}}
	}
	initParams := map[string]any{
		"app":    "pr-auto-assign",
		"config": map[string]any{"options": map[string]any{"assignees": []any{"alice"}}},
	}
	requests := []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "assign",
				"event":  map[string]any{"repo": "acme/demo", "pr_number": 42, "read_only": false},
			},
		},
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "assign",
				"event": map[string]any{
					"repo":      "acme/demo",
					"pr_number": 42,
					"options":   map[string]any{"assignees": []any{"bob"}},
				},
			},
		},
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "assign",
				"event": map[string]any{
					"repo":      "acme/demo",
					"pr_number": 42,
					"options":   map[string]any{"assignees": []any{"bob"}},
				},
				"options": map[string]any{"assignees": []any{"carol", " dave "}},
			},
		},
	}

	_, resps, cbs := runInteractive(t, initParams, requests, handler)
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("response %d failed: %#v", i, r)
		}
		res := r["result"].(map[string]any)
		if res["decision"] != "continue" || res["reason"] != "assigned" || res["verdict"] != nil {
			t.Fatalf("response %d unexpected result: %#v", i, res)
		}
	}
	expected := []hostCallback{
		{Method: "host.forge_assign", Params: map[string]any{"repo": "acme/demo", "pr_number": float64(42), "assignees": []any{"alice"}}},
		{Method: "host.forge_assign", Params: map[string]any{"repo": "acme/demo", "pr_number": float64(42), "assignees": []any{"bob"}}},
		{Method: "host.forge_assign", Params: map[string]any{"repo": "acme/demo", "pr_number": float64(42), "assignees": []any{"carol", "dave"}}},
	}
	if !reflect.DeepEqual(cbs, expected) {
		t.Fatalf("callbacks mismatch:\ngot:  %#v\nwant: %#v", cbs, expected)
	}
}

func TestAssignSkipsWhenReadOnlyOrMissingInputs(t *testing.T) {
	cases := []map[string]any{
		{"repo": "acme/demo", "pr_number": 1, "read_only": true, "options": map[string]any{"assignees": []any{"alice"}}},
		{"repo": "acme/demo", "pr_number": 1, "options": map[string]any{}},
		{"repo": "acme/demo", "pr_number": 1, "options": map[string]any{"assignees": []any{"", "   "}}},
		{"repo": "", "pr_number": 1, "options": map[string]any{"assignees": []any{"alice"}}},
		{"repo": "acme/demo", "pr_number": nil, "options": map[string]any{"assignees": []any{"alice"}}},
		{"repo": "acme/demo", "pr_number": true, "options": map[string]any{"assignees": []any{"alice"}}},
		{"repo": "acme/demo", "pr_number": " ", "options": map[string]any{"assignees": []any{"alice"}}},
	}
	requests := make([]map[string]any, 0, len(cases))
	for _, ev := range cases {
		requests = append(requests, map[string]any{
			"method": "action.run",
			"params": map[string]any{"action": "assign", "event": ev},
		})
	}
	_, resps, cbs := runInteractive(t, nil, requests, nil)
	if len(cbs) != 0 {
		t.Fatalf("expected 0 callbacks, got %#v", cbs)
	}
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("case %d failed: %#v", i, r)
		}
		res := r["result"].(map[string]any)
		if res["decision"] != "continue" || res["reason"] != "skipped" || res["verdict"] != nil {
			t.Fatalf("case %d expected skipped, got %#v", i, res)
		}
	}
}

func TestAssignHostErrorTightensBlockedInfra(t *testing.T) {
	_, resps, _ := runInteractive(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "assign",
				"event":  map[string]any{"repo": "acme/demo", "pr_number": 7, "options": map[string]any{"assignees": []any{"alice"}}},
			},
		},
	}, func(_ string, _ map[string]any) map[string]any {
		return map[string]any{"ok": false, "error": map[string]any{"code": "BLOCKED_INFRA", "message": "gh auth required"}}
	})
	res := resps[0]["result"].(map[string]any)
	verdict := res["verdict"].(map[string]any)
	if res["decision"] != "tighten" || res["reason"] != "gh auth required" {
		t.Fatalf("expected tighten with gh auth required, got %#v", res)
	}
	if int(verdict["exit_code"].(float64)) != 7 || verdict["status"] != "BLOCKED_INFRA" || verdict["allow_admin"] != false {
		t.Fatalf("unexpected BLOCKED_INFRA verdict: %#v", verdict)
	}
}

func TestUnknownActionReturnsError(t *testing.T) {
	_, resps, _ := runInteractive(t, nil, []map[string]any{
		{"method": "action.run", "params": map[string]any{"action": "other", "event": map[string]any{}}},
		{"method": "action.run", "params": map[string]any{"action": "", "event": map[string]any{}}},
	}, nil)
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); ok {
			t.Fatalf("case %d expected error, got %#v", i, r)
		}
		if r["error"].(map[string]any)["code"] != "UNKNOWN_ACTION" {
			t.Fatalf("case %d expected UNKNOWN_ACTION, got %#v", i, r["error"])
		}
	}
}

func TestManifestCleanEnv(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	if len(mf["env_allowlist"].([]any)) != 0 || len(mf["env_prefixes"].([]any)) != 0 {
		t.Fatalf("expected empty env_allowlist and env_prefixes: %#v", mf)
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newApp()
	})
}
