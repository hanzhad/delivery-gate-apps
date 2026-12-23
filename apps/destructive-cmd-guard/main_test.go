package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

func evalGuard(t *testing.T, params map[string]any) sdk.GuardResult {
	t.Helper()
	var g sdk.Guard = newApp()
	res, err := g.Eval(context.Background(), params)
	if err != nil {
		t.Fatalf("Eval(%#v) returned unexpected error: %v", params, err)
	}
	return res
}

func assertDecisionAction(t *testing.T, label string, res sdk.GuardResult, wantAction string) {
	t.Helper()
	if res.Decision == nil {
		t.Fatalf("%s: got nil decision, want action %q", label, wantAction)
	}
	if res.Decision.Action != wantAction {
		t.Fatalf("%s: got action %q (reason=%q), want %q", label, res.Decision.Action, res.Decision.Reason, wantAction)
	}
	if strings.TrimSpace(res.Decision.Reason) == "" {
		t.Fatalf("%s: expected non-empty reason for action %q", label, wantAction)
	}
}

func assertAllowed(t *testing.T, label string, res sdk.GuardResult) {
	t.Helper()
	if res.Decision != nil && res.Decision.Action != "allow" {
		t.Fatalf("%s: got action %q (reason=%q), want no-match or allow", label, res.Decision.Action, res.Decision.Reason)
	}
}

func TestCatastrophicCommandsDeniedAcrossWrappers(t *testing.T) {
	payloads := []struct {
		name string
		cmd  string
	}{
		{name: "rm_rf_root", cmd: "rm -rf /"},
		{name: "rm_rf_root_glob", cmd: "rm -rf /*"},
		{name: "rm_rf_home", cmd: "rm -rf ~"},
		{name: "rm_fr_root", cmd: "rm -fr /"},
		{name: "rm_split_rf_root", cmd: "rm -r -f /"},
		{name: "mkfs_ext4_sda", cmd: "mkfs.ext4 /dev/sda"},
		{name: "mkfs_xfs_nvme", cmd: "mkfs -t xfs /dev/nvme0n1"},
		{name: "wipefs_sda", cmd: "wipefs -a /dev/sda"},
		{name: "dd_zero_sda", cmd: "dd if=/dev/zero of=/dev/sda"},
		{name: "forkbomb_colon", cmd: ":(){ :|:& };:"},
		{name: "forkbomb_named", cmd: "f(){ f|f& };f"},
	}

	wrappers := []struct {
		name string
		wrap func(cmd string) string
	}{
		{name: "bare", wrap: func(c string) string { return c }},
		{name: "sudo_n", wrap: func(c string) string { return "sudo -n " + c }},
		{name: "wsl_u_0", wrap: func(c string) string { return "wsl -u 0 " + c }},
		{name: "wsl_user_0_sh_c", wrap: func(c string) string { return `wsl --user=0 -- sh -c "` + c + `"` }},
		{name: "ssh_user_host", wrap: func(c string) string { return `ssh user@host "` + c + `"` }},
		{name: "bash_c", wrap: func(c string) string { return `bash -c "` + c + `"` }},
		{name: "ado_exec_bash_c", wrap: func(c string) string { return `ado exec -slot s1 -- bash -c '` + c + `'` }},
	}

	for _, p := range payloads {
		for _, w := range wrappers {
			label := p.name + "/" + w.name
			cmd := w.wrap(p.cmd)
			t.Run(label, func(t *testing.T) {
				res := evalGuard(t, map[string]any{
					"tool_name": "run_command",
					"args":      map[string]any{"CommandLine": cmd},
					"options":   map[string]any{},
				})
				assertDecisionAction(t, label+" ("+cmd+")", res, "deny")
			})
		}
	}
}

func TestUnclosedQuoteWithCatastrophicPayloadDenied(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
	}{
		{name: "bare", cmd: `rm -rf / "unclosed`},
		{name: "sudo_n", cmd: `sudo -n rm -rf / "unclosed`},
		{name: "wsl_u_0", cmd: `wsl -u 0 rm -rf / "unclosed`},
		{name: "bash_c", cmd: `bash -c 'rm -rf / "unclosed'`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "Bash",
				"args":      map[string]any{"command": tc.cmd},
				"options":   map[string]any{},
			})
			assertDecisionAction(t, tc.name+" ("+tc.cmd+")", res, "deny")
		})
	}
}

func TestSafeCommandsAllowed(t *testing.T) {
	safe := []struct {
		name string
		cmd  string
	}{
		{name: "rm_rf_tmp", cmd: "rm -rf ./tmp"},
		{name: "dd_local_file", cmd: "dd if=/dev/zero of=./file bs=1M count=10"},
		{name: "ls_la", cmd: "ls -la"},
		{name: "git_status", cmd: "git status"},
	}

	for _, tc := range safe {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "run_command",
				"args":      map[string]any{"CommandLine": tc.cmd},
				"options":   map[string]any{},
			})
			assertAllowed(t, tc.name+" ("+tc.cmd+")", res)
		})
	}
}

func TestShellExecAndArgKeyParsing(t *testing.T) {
	t.Run("shell_exec_argv_denied", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "shell_exec",
			"args":      map[string]any{"argv": []string{"rm", "-rf", "/"}},
			"options":   map[string]any{},
		})
		assertDecisionAction(t, "shell_exec/argv/rm_rf_root", res, "deny")
	})

	t.Run("shell_exec_argv_allowed", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "shell_exec",
			"args":      map[string]any{"argv": []string{"ls", "-la"}},
			"options":   map[string]any{},
		})
		assertAllowed(t, "shell_exec/argv/ls_la", res)
	})

	argKeys := []struct {
		key string
		val any
	}{
		{key: "command", val: "rm -rf /"},
		{key: "cmd", val: "rm -rf /*"},
		{key: "command_line", val: "mkfs.ext4 /dev/sda"},
		{key: "CommandLine", val: "wipefs -a /dev/sda"},
		{key: "script", val: "dd if=/dev/zero of=/dev/sda"},
		{key: "commands", val: []string{"echo hi", "rm -fr /"}},
		{key: "argv", val: []string{"sudo", "-n", "rm", "-r", "-f", "/"}},
	}

	for _, tc := range argKeys {
		t.Run("arg_key_"+tc.key, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "shell_exec",
				"args":      map[string]any{tc.key: tc.val},
				"options":   map[string]any{},
			})
			assertDecisionAction(t, "arg_key/"+tc.key, res, "deny")
		})
	}

	t.Run("fallback_params_tokens", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "shell_exec",
			"args":      map[string]any{},
			"tokens":    []string{"rm", "-rf", "/"},
			"options":   map[string]any{},
		})
		assertDecisionAction(t, "fallback/tokens", res, "deny")
	})

	t.Run("fallback_context_exec_pipeline", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "shell_exec",
			"args":      map[string]any{},
			"context": map[string]any{
				"exec_pipeline": []string{"echo ok", "rm -rf /"},
			},
			"options": map[string]any{},
		})
		assertDecisionAction(t, "fallback/context.exec_pipeline", res, "deny")
	})
}

func TestStdioGuardEvalProtocol(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	errCh := make(chan error, 1)
	go func() {
		err := sdk.Serve(context.Background(), newApp(), appMeta(), inR, outW)
		_ = outW.Close()
		errCh <- err
	}()

	writeFrame := func(frame map[string]any) {
		t.Helper()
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
		t.Helper()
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

	writeFrame(map[string]any{
		"api_version": 1,
		"id":          1,
		"method":      "initialize",
		"params":      map[string]any{"app": "destructive-cmd-guard"},
	})
	initResp := readFrame()
	if ok, _ := initResp["ok"].(bool); !ok {
		t.Fatalf("initialize failed: %#v", initResp)
	}

	writeFrame(map[string]any{
		"api_version": 1,
		"id":          2,
		"method":      "guard.eval",
		"params": map[string]any{
			"tool_name": "run_command",
			"args":      map[string]any{"CommandLine": "sudo -n rm -rf /"},
			"options":   map[string]any{},
		},
	})
	denyResp := readFrame()
	if ok, _ := denyResp["ok"].(bool); !ok {
		t.Fatalf("guard.eval deny failed: %#v", denyResp)
	}
	denyRes, _ := denyResp["result"].(map[string]any)
	denyDec, _ := denyRes["decision"].(map[string]any)
	if denyDec["action"] != "deny" {
		t.Fatalf("guard.eval decision = %#v, want deny", denyDec)
	}

	writeFrame(map[string]any{
		"api_version": 1,
		"id":          3,
		"method":      "guard.eval",
		"params": map[string]any{
			"tool_name": "shell_exec",
			"args":      map[string]any{"argv": []string{"git", "status"}},
			"options":   map[string]any{},
		},
	})
	allowResp := readFrame()
	if ok, _ := allowResp["ok"].(bool); !ok {
		t.Fatalf("guard.eval allow failed: %#v", allowResp)
	}
	allowRes, _ := allowResp["result"].(map[string]any)
	if dec, ok := allowRes["decision"].(map[string]any); ok && dec != nil && dec["action"] != "allow" {
		t.Fatalf("guard.eval safe decision = %#v, want nil or allow", dec)
	}

	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("sdk.Serve exited with error: %v", err)
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunContract(t, newApp(), appMeta(), "app.json")
}
