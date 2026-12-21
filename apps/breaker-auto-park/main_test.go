package main

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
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
		initParams = map[string]any{"app": "breaker-auto-park"}
	}
	writeFrame(map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": initParams})
	initResp := readFrame()
	if ok, _ := initResp["ok"].(bool); !ok {
		t.Fatalf("initialize failed: %#v", initResp)
	}

	var responses []map[string]any
	var callbacks []hostCallback
	for i, req := range requests {
		frame := map[string]any{"api_version": 1, "id": i + 2}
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
	if initRes["name"] != "breaker-auto-park" {
		t.Fatalf("unexpected app name: %#v", initRes)
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 1 || provides[0] != "hooks" {
		t.Fatalf("expected provides=[hooks], got %#v", provides)
	}
	meta := resps[0]["result"].(map[string]any)["actions"].(map[string]any)["park_on_breaker"].(map[string]any)
	if meta["read_only"] != false || meta["mutating"] != true {
		t.Fatalf("unexpected park_on_breaker metadata: %#v", meta)
	}
}

func TestParkOnBreakerCallsHostWorkspacePark(t *testing.T) {
	handler := func(method string, _ map[string]any) map[string]any {
		if method != "host.workspace_park" {
			t.Fatalf("unexpected host callback method: %q", method)
		}
		return map[string]any{"ok": true, "result": map[string]any{"parked": true}}
	}

	_, resps, cbs := runInteractive(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "park_on_breaker",
				"event": map[string]any{
					"stage":        "gate_evaluate",
					"when":         "after",
					"repo":         "acme/demo",
					"workspace_id": "slot-abc123",
					"pr_number":    42,
					"session_id":   "sess-001",
					"read_only":    false,
					"verdict": map[string]any{
						"exit_code": 5,
						"status":    "CIRCUIT_BREAKER",
						"reason":    "3 finding commits",
					},
				},
			},
		},
	}, handler)

	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("expected ok response, got %#v", resps[0])
	}
	res := resps[0]["result"].(map[string]any)
	if res["decision"] != "continue" || res["verdict"] != nil {
		t.Fatalf("expected continue with nil verdict, got %#v", res)
	}
	if len(cbs) != 1 {
		t.Fatalf("expected 1 host.workspace_park callback, got %#v", cbs)
	}
	if cbs[0].Method != "host.workspace_park" {
		t.Fatalf("expected host.workspace_park, got %q", cbs[0].Method)
	}
	if cbs[0].Params["workspace_id"] != "slot-abc123" {
		t.Fatalf("expected workspace_id=slot-abc123, got %#v", cbs[0].Params)
	}
	if cbs[0].Params["holder"] != "sess-001" {
		t.Fatalf("expected holder=sess-001, got %#v", cbs[0].Params)
	}
	reason, _ := cbs[0].Params["reason"].(string)
	if !strings.Contains(reason, "CIRCUIT_BREAKER") {
		t.Fatalf("expected park reason mentioning CIRCUIT_BREAKER, got %#v", cbs[0].Params)
	}
}

func TestParkOnBreakerNoOpsOnNonBreakerVerdictsOrMissingInputs(t *testing.T) {
	cases := []map[string]any{
		{
			"stage": "gate_evaluate", "when": "after", "workspace_id": "slot-1", "read_only": false,
			"verdict": map[string]any{"exit_code": 0, "status": "OK", "reason": "ok"},
		},
		{
			"stage": "gate_evaluate", "when": "after", "workspace_id": "slot-1", "read_only": false,
			"verdict": map[string]any{"exit_code": 3, "status": "FIX_FINDINGS", "reason": "findings"},
		},
		{
			"stage": "gate_evaluate", "when": "after", "workspace_id": "slot-1", "read_only": false,
			"verdict": map[string]any{"exit_code": 5, "status": "NEEDS_OWNER", "reason": "owner"},
		},
		{
			"stage": "gate_evaluate", "when": "after", "workspace_id": "slot-1", "read_only": false,
			"verdict": nil,
		},
		{
			"stage": "gate_evaluate", "when": "after", "workspace_id": "slot-1", "read_only": true,
			"verdict": map[string]any{"exit_code": 5, "status": "CIRCUIT_BREAKER", "reason": "tripped"},
		},
		{
			"stage": "gate_evaluate", "when": "after", "workspace_id": "", "read_only": false,
			"verdict": map[string]any{"exit_code": 5, "status": "CIRCUIT_BREAKER", "reason": "tripped"},
		},
	}

	requests := make([]map[string]any, 0, len(cases))
	for _, ev := range cases {
		requests = append(requests, map[string]any{
			"method": "action.run",
			"params": map[string]any{"action": "park_on_breaker", "event": ev},
		})
	}

	_, resps, cbs := runInteractive(t, nil, requests, nil)
	if len(cbs) != 0 {
		t.Fatalf("expected 0 callbacks for non-breaker or skipped events, got %#v", cbs)
	}
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); !ok {
			t.Fatalf("case %d failed: %#v", i, r)
		}
		res := r["result"].(map[string]any)
		if res["decision"] != "continue" || res["verdict"] != nil {
			t.Fatalf("case %d expected continue with nil verdict, got %#v", i, res)
		}
	}
}

func TestParkOnBreakerHostErrorDoesNotFailCircuitBreaker(t *testing.T) {
	_, resps, cbs := runInteractive(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "park_on_breaker",
				"event": map[string]any{
					"stage":        "gate_evaluate",
					"when":         "after",
					"repo":         "acme/demo",
					"workspace_id": "slot-err",
					"pr_number":    99,
					"read_only":    false,
					"verdict": map[string]any{
						"exit_code": 5,
						"status":    "CIRCUIT_BREAKER",
						"reason":    "tripped",
					},
				},
			},
		},
	}, func(_ string, _ map[string]any) map[string]any {
		return map[string]any{"ok": false, "error": map[string]any{"code": "BLOCKED_INFRA", "message": "park failed"}}
	})

	if len(cbs) != 1 {
		t.Fatalf("expected 1 callback attempt, got %#v", cbs)
	}
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("park error must not fail hook RPC: %#v", resps[0])
	}
	res := resps[0]["result"].(map[string]any)
	if res["decision"] != "continue" || res["verdict"] != nil {
		t.Fatalf("park error must continue without altering CIRCUIT_BREAKER verdict, got %#v", res)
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

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newApp()
	})
}
