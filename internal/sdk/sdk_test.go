package sdk

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func decodeLines(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
			t.Fatalf("failed to decode NDJSON line %q: %v", trimmed, err)
		}
		out = append(out, obj)
	}
	return out
}

func TestInitializeHandshakeOmitsEmptyOptionalFields(t *testing.T) {
	var initCalled bool
	app := NewApp(AppMeta{
		Name:     "demo-app",
		Version:  "0.1.0",
		Provides: []string{"reviewer"},
	})
	app.OnInitialize = func(params map[string]any) error {
		initCalled = true
		return nil
	}

	input := strings.Join([]string{
		`{"api_version":1,"id":1,"method":"initialize","params":{"app":"demo-alias","config":{"repo":"acme/demo"},"env":{"home_dir":"/tmp/dg"}}}`,
		`{"api_version":1,"id":2,"method":"shutdown","params":{}}`,
	}, "\n") + "\n"
	var out bytes.Buffer

	if err := app.ServeStdio(strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	if !initCalled {
		t.Fatalf("expected OnInitialize callback to run")
	}
	if app.AppAlias != "demo-alias" {
		t.Fatalf("AppAlias = %q, want %q", app.AppAlias, "demo-alias")
	}
	if app.Config["repo"] != "acme/demo" {
		t.Fatalf("Config[repo] = %v, want %q", app.Config["repo"], "acme/demo")
	}
	if app.Env["home_dir"] != "/tmp/dg" {
		t.Fatalf("Env[home_dir] = %q, want %q", app.Env["home_dir"], "/tmp/dg")
	}

	lines := decodeLines(t, out.String())
	if len(lines) != 2 {
		t.Fatalf("got %d responses, want 2", len(lines))
	}
	if ok, _ := lines[0]["ok"].(bool); !ok {
		t.Fatalf("initialize response ok=%v, want true", lines[0]["ok"])
	}
	res, _ := lines[0]["result"].(map[string]any)
	if res["name"] != "demo-app" || res["version"] != "0.1.0" {
		t.Fatalf("unexpected initialize metadata: %#v", res)
	}
	for _, omitted := range []string{"capabilities", "run_last", "counts_toward_breaker", "evaluates_on_findings", "priority"} {
		if _, exists := res[omitted]; exists {
			t.Fatalf("expected %q to be omitted from initialize result", omitted)
		}
	}
	if _, exists := res["actions"]; !exists {
		t.Fatalf("expected actions object in initialize result")
	}
	if _, exists := res["protected_path_globs"]; !exists {
		t.Fatalf("expected protected_path_globs list in initialize result")
	}
}

func TestInitializeHandshakeEmitsOptionalMetadataAndErrors(t *testing.T) {
	prio := 50
	app := NewApp(AppMeta{
		Name:                "capable-app",
		Version:             "1.2.0",
		Provides:            []string{"reviewer", "guard"},
		Capabilities:        []string{"diff_check", "plan_sync"},
		ProtectedPathGlobs:  []string{".protected/**"},
		Actions:             map[string]map[string]any{"check": {"read_only": true}},
		RunLast:             true,
		CountsTowardBreaker: true,
		EvaluatesOnFindings: true,
		Priority:            &prio,
	})

	input := `{"api_version":1,"id":"init-1","method":"initialize","params":{}}` + "\n"
	var out bytes.Buffer
	if err := app.ServeStdio(strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := decodeLines(t, out.String())
	if len(lines) != 1 {
		t.Fatalf("got %d responses, want 1", len(lines))
	}
	if lines[0]["id"] != "init-1" {
		t.Fatalf("id = %#v, want %q", lines[0]["id"], "init-1")
	}
	res, _ := lines[0]["result"].(map[string]any)
	caps, _ := res["capabilities"].([]any)
	if len(caps) != 2 || caps[0] != "diff_check" || caps[1] != "plan_sync" {
		t.Fatalf("capabilities = %#v, want [diff_check plan_sync]", res["capabilities"])
	}
	if res["run_last"] != true || res["counts_toward_breaker"] != true || res["evaluates_on_findings"] != true {
		t.Fatalf("expected boolean flags to be emitted: %#v", res)
	}
	if res["priority"] != float64(50) {
		t.Fatalf("priority = %#v, want 50", res["priority"])
	}

	failApp := NewApp(AppMeta{Name: "fail-init"})
	failApp.OnInitialize = func(params map[string]any) error {
		return ConfigError("invalid option", map[string]any{"field": "mode"})
	}
	var failOut bytes.Buffer
	if err := failApp.ServeStdio(strings.NewReader(input), &failOut); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	failLines := decodeLines(t, failOut.String())
	if ok, _ := failLines[0]["ok"].(bool); ok {
		t.Fatalf("expected initialize failure, got ok=true")
	}
	errObj, _ := failLines[0]["error"].(map[string]any)
	if errObj["code"] != ErrCodeConfigError {
		t.Fatalf("error code = %v, want %q", errObj["code"], ErrCodeConfigError)
	}
}

func TestRequestFramingValidationAndLargePayload(t *testing.T) {
	app := NewApp(AppMeta{Name: "echo-app"})
	app.Register("echo", func(params map[string]any) (any, error) {
		return map[string]any{"text": params["text"]}, nil
	})
	app.Register("empty", func(params map[string]any) (any, error) {
		return nil, nil
	})

	bigText := strings.Repeat("a", 80*1024)
	bigReq, err := json.Marshal(map[string]any{
		"api_version": APIVersion,
		"id":          7,
		"method":      "echo",
		"params":      map[string]any{"text": bigText},
	})
	if err != nil {
		t.Fatalf("marshal bigReq: %v", err)
	}

	input := strings.Join([]string{
		"",
		"   ",
		"{not-json",
		"[1,2,3]",
		`{"api_version":2,"id":1,"method":"echo","params":{}}`,
		`{"api_version":"1","id":2,"method":"echo","params":{}}`,
		`{"api_version":1,"id":3,"method":"   ","params":{}}`,
		`{"api_version":1,"id":4,"method":"echo","params":[1,2]}`,
		`{"api_version":1,"id":5,"method":"missing.method","params":{}}`,
		`{"api_version":1,"id":6,"method":"empty"}`,
		string(bigReq),
		`{"api_version":1,"id":"u1","method":"echo","params":{"text":"old → new"}}`,
	}, "\n")

	var out bytes.Buffer
	if err := app.ServeStdio(strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}

	lines := decodeLines(t, out.String())
	if len(lines) != 10 {
		t.Fatalf("got %d responses, want 10", len(lines))
	}

	wantErrCodes := []string{
		ErrCodeInvalidJSON,
		ErrCodeInvalidRequest,
		ErrCodeUnsupportedAPIVersion,
		ErrCodeUnsupportedAPIVersion,
		ErrCodeInvalidRequest,
		ErrCodeInvalidParams,
		ErrCodeMethodNotFound,
	}
	for i, wantCode := range wantErrCodes {
		if ok, _ := lines[i]["ok"].(bool); ok {
			t.Fatalf("line %d: got ok=true, want error %q", i, wantCode)
		}
		errObj, _ := lines[i]["error"].(map[string]any)
		if errObj["code"] != wantCode {
			t.Fatalf("line %d: error code = %v, want %q", i, errObj["code"], wantCode)
		}
	}

	emptyRes, _ := lines[7]["result"].(map[string]any)
	if emptyRes == nil || len(emptyRes) != 0 {
		t.Fatalf("empty handler result = %#v, want empty object", lines[7]["result"])
	}
	bigRes, _ := lines[8]["result"].(map[string]any)
	if got, _ := bigRes["text"].(string); got != bigText {
		t.Fatalf("large payload length = %d, want %d", len(got), len(bigText))
	}
	uniRes, _ := lines[9]["result"].(map[string]any)
	if uniRes["text"] != "old → new" {
		t.Fatalf("unicode text = %#v, want %q", uniRes["text"], "old → new")
	}
}

func TestStructuredErrorsSeparateBlockedInfraFromDomainErrors(t *testing.T) {
	infraErr := BlockedInfraError("network timeout", map[string]any{"status": 503})
	invalidErr := InvalidError("missing field", map[string]any{"field": "ref"})
	findingsErr := FindingsError("policy violation", map[string]any{"count": 2})
	cfgErr := ConfigError("bad config", nil)
	paramsErr := InvalidParamsError("bad param", nil)
	plainErr := errors.New("unexpected failure")

	if !IsBlockedInfra(infraErr) {
		t.Fatalf("expected IsBlockedInfra(infraErr) to be true")
	}
	for _, err := range []error{invalidErr, findingsErr, cfgErr, paramsErr, plainErr} {
		if IsBlockedInfra(err) {
			t.Fatalf("expected IsBlockedInfra(%v) to be false", err)
		}
	}

	app := NewApp(AppMeta{Name: "err-app"})
	app.Register("infra", func(params map[string]any) (any, error) { return nil, infraErr })
	app.Register("invalid", func(params map[string]any) (any, error) { return nil, invalidErr })
	app.Register("findings", func(params map[string]any) (any, error) { return nil, findingsErr })
	app.Register("config", func(params map[string]any) (any, error) { return nil, cfgErr })
	app.Register("plain", func(params map[string]any) (any, error) { return nil, plainErr })

	input := strings.Join([]string{
		`{"api_version":1,"id":1,"method":"infra","params":{}}`,
		`{"api_version":1,"id":2,"method":"invalid","params":{}}`,
		`{"api_version":1,"id":3,"method":"findings","params":{}}`,
		`{"api_version":1,"id":4,"method":"config","params":{}}`,
		`{"api_version":1,"id":5,"method":"plain","params":{}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := app.ServeStdio(strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := decodeLines(t, out.String())
	if len(lines) != 5 {
		t.Fatalf("got %d responses, want 5", len(lines))
	}

	want := []string{
		ErrCodeBlockedInfra,
		ErrCodeInvalid,
		ErrCodeFindings,
		ErrCodeConfigError,
		ErrCodeInternalError,
	}
	for i, code := range want {
		errObj, _ := lines[i]["error"].(map[string]any)
		if errObj["code"] != code {
			t.Fatalf("response %d: code = %v, want %q", i, errObj["code"], code)
		}
	}

	infraObj, _ := lines[0]["error"].(map[string]any)
	details, _ := infraObj["details"].(map[string]any)
	if details["status"] != float64(503) {
		t.Fatalf("infra details = %#v, want status=503", details)
	}
	cfgObj, _ := lines[3]["error"].(map[string]any)
	if _, exists := cfgObj["details"]; exists {
		t.Fatalf("expected nil details to be omitted, got %#v", cfgObj["details"])
	}

	verdict := BlockedInfraVerdict("upstream unavailable", map[string]any{"status": 502})
	if verdict["decision"] != "tighten" || verdict["reason"] != "upstream unavailable" {
		t.Fatalf("unexpected verdict envelope: %#v", verdict)
	}
	inner, _ := verdict["verdict"].(map[string]any)
	if inner["exit_code"] != 7 || inner["status"] != ErrCodeBlockedInfra || inner["allow_admin"] != false {
		t.Fatalf("unexpected inner verdict: %#v", inner)
	}
	emptyVerdict := BlockedInfraVerdict("missing tool", nil)
	emptyInner, _ := emptyVerdict["verdict"].(map[string]any)
	emptyDetails, ok := emptyInner["details"].(map[string]any)
	if !ok || len(emptyDetails) != 0 {
		t.Fatalf("expected non-nil empty details map, got %#v", emptyInner["details"])
	}
}

func TestGuardEvaluationHelpersAndRewrite(t *testing.T) {
	app := NewApp(AppMeta{Name: "guard-app", Provides: []string{"guard"}})
	app.Register("guard.eval", func(params map[string]any) (any, error) {
		mode, _ := params["tool_name"].(string)
		switch mode {
		case "allow":
			return GuardAllowResult("ok"), nil
		case "ask":
			return GuardAskResult("confirm action"), nil
		case "deny":
			return GuardDenyResult("blocked path"), nil
		case "rewrite":
			return GuardRewriteResult(
				"normalize command",
				"tool run --safe",
				map[string]any{"safe": true},
			), nil
		default:
			return GuardNoMatchResult(), nil
		}
	})

	input := strings.Join([]string{
		`{"api_version":1,"id":1,"method":"guard.eval","params":{"tool_name":"allow"}}`,
		`{"api_version":1,"id":2,"method":"guard.eval","params":{"tool_name":"ask"}}`,
		`{"api_version":1,"id":3,"method":"guard.eval","params":{"tool_name":"deny"}}`,
		`{"api_version":1,"id":4,"method":"guard.eval","params":{"tool_name":"rewrite"}}`,
		`{"api_version":1,"id":5,"method":"guard.eval","params":{"tool_name":"other"}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := app.ServeStdio(strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := decodeLines(t, out.String())
	if len(lines) != 5 {
		t.Fatalf("got %d responses, want 5", len(lines))
	}

	dec0 := lines[0]["result"].(map[string]any)["decision"].(map[string]any)
	if dec0["action"] != GuardAllow || dec0["reason"] != "ok" {
		t.Fatalf("allow decision = %#v", dec0)
	}
	dec1 := lines[1]["result"].(map[string]any)["decision"].(map[string]any)
	if dec1["action"] != GuardAsk || dec1["reason"] != "confirm action" {
		t.Fatalf("ask decision = %#v", dec1)
	}
	dec2 := lines[2]["result"].(map[string]any)["decision"].(map[string]any)
	if dec2["action"] != GuardDeny || dec2["reason"] != "blocked path" {
		t.Fatalf("deny decision = %#v", dec2)
	}
	dec3 := lines[3]["result"].(map[string]any)["decision"].(map[string]any)
	if dec3["action"] != GuardRewrite || dec3["rewritten_command"] != "tool run --safe" {
		t.Fatalf("rewrite decision = %#v", dec3)
	}
	rwArgs, _ := dec3["rewritten_args"].(map[string]any)
	if rwArgs["safe"] != true {
		t.Fatalf("rewritten_args = %#v, want safe=true", rwArgs)
	}
	if lines[4]["result"].(map[string]any)["decision"] != nil {
		t.Fatalf("no-match decision = %#v, want nil", lines[4]["result"])
	}
}

func TestCallHostCallbackRoundTripAndErrors(t *testing.T) {
	app := NewApp(AppMeta{Name: "cb-app"})
	if _, err := app.CallHost("host.sample", nil); err == nil {
		t.Fatalf("expected HOST_UNAVAILABLE when streams are unbound")
	} else {
		var pe *ProtoError
		if !errors.As(err, &pe) || pe.Code != ErrCodeHostUnavailable {
			t.Fatalf("got error %v, want %q", err, ErrCodeHostUnavailable)
		}
	}

	app.Register("run", func(params map[string]any) (any, error) {
		res, err := app.CallHost("host.sample", map[string]any{"key": "val"})
		if err != nil {
			return nil, err
		}
		return map[string]any{"host_res": res}, nil
	})

	input := strings.Join([]string{
		`{"api_version":1,"id":1,"method":"run","params":{}}`,
		`{"api_version":1,"id":"cb-1","ok":true,"result":{"items":[1,2]}}`,
		`{"api_version":1,"id":2,"method":"run","params":{}}`,
		`{"api_version":1,"id":"cb-2","ok":false,"error":{"code":"BLOCKED_INFRA","message":"host auth missing","details":{"provider":"remote"}}}`,
		`{"api_version":1,"id":3,"method":"run","params":{}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := app.ServeStdio(strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}

	lines := decodeLines(t, out.String())
	if len(lines) != 6 {
		t.Fatalf("got %d output frames, want 6: %s", len(lines), out.String())
	}
	if lines[0]["method"] != "host.sample" || lines[0]["id"] != "cb-1" {
		t.Fatalf("unexpected callback request frame: %#v", lines[0])
	}
	if ok, _ := lines[1]["ok"].(bool); !ok {
		t.Fatalf("expected ok=true for first run, got %#v", lines[1])
	}
	err2, _ := lines[3]["error"].(map[string]any)
	if err2["code"] != ErrCodeBlockedInfra || err2["message"] != "host auth missing" {
		t.Fatalf("unexpected host error propagation: %#v", err2)
	}
	err3, _ := lines[5]["error"].(map[string]any)
	if err3["code"] != ErrCodeHostEOF {
		t.Fatalf("expected HOST_EOF on callback EOF, got %#v", err3)
	}
}

func TestShutdownAndCleanEOFAndRunCLI(t *testing.T) {
	app := NewApp(AppMeta{Name: "life-app"})
	app.Register("ping", func(params map[string]any) (any, error) {
		return map[string]any{"pong": true}, nil
	})

	input := strings.Join([]string{
		`{"api_version":1,"id":1,"method":"ping","params":{}}`,
		`{"api_version":1,"id":2,"method":"shutdown","params":{}}`,
		`{"api_version":1,"id":3,"method":"ping","params":{}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	rc := RunCLI(app, []string{"--stdio"}, strings.NewReader(input), &out)
	if rc != 0 {
		t.Fatalf("RunCLI returned %d, want 0", rc)
	}

	lines := decodeLines(t, out.String())
	if len(lines) != 2 {
		t.Fatalf("got %d responses, want 2 (stop after shutdown)", len(lines))
	}
	stopRes, _ := lines[1]["result"].(map[string]any)
	if stopRes["stopped"] != true {
		t.Fatalf("shutdown result = %#v, want stopped=true", stopRes)
	}

	var emptyOut bytes.Buffer
	if err := app.ServeStdio(strings.NewReader(""), &emptyOut); err != nil {
		t.Fatalf("clean EOF returned error: %v", err)
	}
	if emptyOut.Len() != 0 {
		t.Fatalf("expected empty output on immediate EOF, got %q", emptyOut.String())
	}
}

func TestCallHostPipeRoundTripParityAndErrors(t *testing.T) {
	app := NewApp(AppMeta{Name: "parity-app"})
	app.Register("invoke", func(params map[string]any) (any, error) {
		var cbParams map[string]any
		if raw, ok := params["cb_params"].(map[string]any); ok {
			cbParams = raw
		}
		res, err := app.CallHost("host.echo", cbParams)
		if err != nil {
			return nil, err
		}
		return map[string]any{"reply": res}, nil
	})

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- app.ServeStdio(inR, outW)
		_ = outW.Close()
	}()

	reader := bufio.NewReader(outR)
	send := func(frame map[string]any) {
		t.Helper()
		b, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}
	recv := func() map[string]any {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		var obj map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(line), &obj); err != nil {
			t.Fatalf("decode frame %q: %v", string(line), err)
		}
		return obj
	}

	// 1. Nil params normalizes to empty object and omits top-level parent_id.
	send(map[string]any{"api_version": 1, "id": 1, "method": "invoke", "params": map[string]any{}})
	cb1 := recv()
	if cb1["api_version"] != float64(1) || cb1["id"] != "cb-1" || cb1["method"] != "host.echo" {
		t.Fatalf("unexpected cb-1 request frame: %#v", cb1)
	}
	if _, hasParent := cb1["parent_id"]; hasParent {
		t.Fatalf("CallHost frame must not inject top-level parent_id: %#v", cb1)
	}
	if len(cb1) != 4 {
		t.Fatalf("CallHost frame key count = %d, want 4: %#v", len(cb1), cb1)
	}
	cb1Params, ok := cb1["params"].(map[string]any)
	if !ok || len(cb1Params) != 0 {
		t.Fatalf("nil params must serialize as empty object, got %#v", cb1["params"])
	}
	send(map[string]any{"api_version": 1, "id": "cb-1", "ok": true, "result": map[string]any{"ok": true}})
	resp1 := recv()
	if okFlag, _ := resp1["ok"].(bool); !okFlag {
		t.Fatalf("expected ok=true for invoke 1, got %#v", resp1)
	}

	// 2. Host structured error preserves code, message, and details.
	send(map[string]any{
		"api_version": 1,
		"id":          2,
		"method":      "invoke",
		"params":      map[string]any{"cb_params": map[string]any{"repo": "acme/demo"}},
	})
	cb2 := recv()
	if cb2["id"] != "cb-2" {
		t.Fatalf("cb-2 id = %#v, want cb-2", cb2["id"])
	}
	send(map[string]any{
		"api_version": 1,
		"id":          "cb-2",
		"ok":          false,
		"error": map[string]any{
			"code":    ErrCodeInvalid,
			"message": "bad ticket ref",
			"details": map[string]any{"field": "ref"},
		},
	})
	resp2 := recv()
	errObj2, _ := resp2["error"].(map[string]any)
	if errObj2["code"] != ErrCodeInvalid || errObj2["message"] != "bad ticket ref" {
		t.Fatalf("unexpected error propagation: %#v", resp2)
	}
	det2, _ := errObj2["details"].(map[string]any)
	if det2["field"] != "ref" {
		t.Fatalf("error details = %#v, want field=ref", det2)
	}

	// 3. Mismatched callback id yields PROTOCOL_ERROR.
	send(map[string]any{"api_version": 1, "id": 3, "method": "invoke", "params": map[string]any{}})
	_ = recv()
	send(map[string]any{"api_version": 1, "id": "wrong-id", "ok": true, "result": map[string]any{}})
	resp3 := recv()
	errObj3, _ := resp3["error"].(map[string]any)
	if errObj3["code"] != ErrCodeProtocolError {
		t.Fatalf("mismatched callback id code = %v, want %q", errObj3["code"], ErrCodeProtocolError)
	}

	// 4. Clean shutdown closes ServeStdio without error.
	send(map[string]any{"api_version": 1, "id": 4, "method": "shutdown", "params": map[string]any{}})
	stopResp := recv()
	if okFlag, _ := stopResp["ok"].(bool); !okFlag {
		t.Fatalf("shutdown response failed: %#v", stopResp)
	}
	_ = inW.Close()
	if err := <-serveErr; err != nil {
		t.Fatalf("ServeStdio returned error: %v", err)
	}
}
