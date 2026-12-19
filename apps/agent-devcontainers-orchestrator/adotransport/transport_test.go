package adotransport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") == "1" {
		runIPCHelperProcess()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runIPCHelperProcess() {
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper failed to read request line: %v\n", err)
		os.Exit(2)
	}
	var req map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &req); err != nil {
		fmt.Fprintf(os.Stderr, "helper failed to parse request json: %v\n", err)
		os.Exit(2)
	}

	eofCh := make(chan error, 1)
	go func() {
		var buf [1]byte
		_, readErr := reader.Read(buf[:])
		eofCh <- readErr
	}()

	if req["method"] == "hang" {
		select {
		case <-eofCh:
			fmt.Println(`{"ok":false,"error":{"code":"ERR_CALLER_CANCELLED","message":"caller disconnected (stdin EOF)"}}`)
			os.Exit(1)
		case <-time.After(5 * time.Second):
			os.Exit(1)
		}
	}

	select {
	case <-eofCh:
		fmt.Println(`{"ok":false,"error":{"code":"ERR_CALLER_CANCELLED","message":"caller disconnected (stdin EOF)"}}`)
		os.Exit(1)
	case <-time.After(150 * time.Millisecond):
	}

	fmt.Println(`{"ok":true,"payload":{"slot_id":"slot-ipc-ok"}}`)

	select {
	case <-eofCh:
		os.Exit(0)
	case <-time.After(2 * time.Second):
		fmt.Fprintln(os.Stderr, "helper timed out waiting for stdin EOF after response")
		os.Exit(3)
	}
}

func TestConfigureTransportsAndValidation(t *testing.T) {
	c := New(nil)
	if err := c.Configure(map[string]any{"transport": "docker"}, map[string]string{"state_dir": "/tmp/dg"}); err != nil {
		t.Fatalf("docker configure failed: %v", err)
	}
	if c.Transport != "docker" || !strings.HasSuffix(strings.ReplaceAll(c.TokensDir, "\\", "/"), "/agent-devcontainers-tokens") {
		t.Fatalf("unexpected docker config: %+v", c)
	}

	if err := c.Configure(map[string]any{"transport": "bogus"}, nil); err == nil {
		t.Fatal("expected error for unsupported transport")
	}
	if err := c.Configure(map[string]any{"transport": "ssh", "ssh_target": "-bad"}, nil); err == nil {
		t.Fatal("expected error for leading-dash ssh_target")
	}
	if err := c.Configure(map[string]any{"transport": "docker", "engine_container": "bad container"}, nil); err == nil {
		t.Fatal("expected error for invalid engine_container")
	}
}

func TestResolveRootPrefersOwnerRepoSlugOnRemote(t *testing.T) {
	c := New(nil)
	c.Repo = "acme/demo"
	if err := c.Configure(map[string]any{"transport": "docker"}, nil); err != nil {
		t.Fatal(err)
	}

	for _, raw := range []string{"acme/demo", "/projects/demo", "/workspaces/demo", `D:\IdeaProjects\demo`, "."} {
		got, err := c.ResolveRoot(raw)
		if err != nil || got != "acme/demo" {
			t.Fatalf("ResolveRoot(%q) = %q, err=%v; want acme/demo", raw, got, err)
		}
	}
	if _, err := c.ResolveRoot("/projects/../etc/passwd"); err == nil {
		t.Fatal("expected error for path traversal")
	}
	if _, err := c.ResolveRoot("/mnt/c/work/demo"); err == nil {
		t.Fatal("expected error for /mnt/c prefix")
	}
}

func TestExecOpIPCAndStructuredErrors(t *testing.T) {
	var seenCmd []string
	var seenStdin string
	c := New(func(cmd []string, stdin string, _ int) (int, string, string, error) {
		seenCmd = cmd
		seenStdin = stdin
		joined := strings.Join(cmd, " ")
		switch {
		case strings.Contains(joined, "operator status"):
			return 0, `{"slots":[]}`, "", nil
		case strings.Contains(joined, "ipc"):
			return 0, `{"ok":true,"payload":{"slot_id":"slot-1"}}`, "", nil
		case strings.Contains(joined, "operator fail"):
			return 1, `{"ok":false,"error":{"code":"ERR_READONLY_REPO","message":"read only"}}`, "", nil
		default:
			return 1, "", "ERR_RAM_LOCKED", nil
		}
	})
	if err := c.Configure(map[string]any{"transport": "ssh", "ssh_target": "devbox"}, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Op([]string{"status", "--json"}, "", 0); err != nil {
		t.Fatalf("Op(status) failed: %v", err)
	}
	if len(seenCmd) < 5 || seenCmd[0] != "ssh" || !strings.Contains(seenCmd[len(seenCmd)-1], "docker exec -i") {
		t.Fatalf("unexpected ssh cmd: %v", seenCmd)
	}

	pl, err := c.IPC("acquire", map[string]any{"holder": "h1"}, 0)
	if err != nil || pl["slot_id"] != "slot-1" || !strings.Contains(seenStdin, `"method":"acquire"`) {
		t.Fatalf("IPC(acquire) failed: pl=%#v err=%v stdin=%s", pl, err, seenStdin)
	}

	if _, err := c.Op([]string{"fail"}, "", 0); err == nil || err.(*sdk.ProtoError).Code != sdk.ErrCodePermissionDenied {
		t.Fatalf("expected PERMISSION_DENIED, got %#v", err)
	}
	if _, err := c.Op([]string{"locked"}, "", 0); err == nil || !strings.Contains(err.Error(), "auth-unlock") {
		t.Fatalf("expected auth-unlock hint, got %#v", err)
	}
}

func TestSSHPOSIXQuotingLocalHomeExpansionAndTimeout(t *testing.T) {
	var seenCmds [][]string
	c := New(func(cmd []string, _ string, _ int) (int, string, string, error) {
		seenCmds = append(seenCmds, cmd)
		return 0, `{"ok":true}`, "", nil
	})
	if err := c.Configure(map[string]any{"transport": "ssh", "ssh_target": "devbox"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Op([]string{"grep", "--pattern", "#TODO", "--json"}, "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Op([]string{"glob", "*.go"}, "", 0); err != nil {
		t.Fatal(err)
	}
	if got := seenCmds[0][len(seenCmds[0])-1]; !strings.Contains(got, "'#TODO'") {
		t.Fatalf("expected single-quoted '#TODO' in ssh cmd, got %q", got)
	}
	if got := seenCmds[1][len(seenCmds[1])-1]; !strings.Contains(got, "'*.go'") {
		t.Fatalf("expected single-quoted '*.go' in ssh cmd, got %q", got)
	}

	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Fatalf("UserHomeDir failed: %v", err)
	}
	loc := New(nil)
	if err := loc.Configure(map[string]any{"transport": "local"}, nil); err != nil {
		t.Fatal(err)
	}
	resolved, err := loc.ResolveRoot("demo")
	if err != nil {
		t.Fatal(err)
	}
	wantLocal := filepath.Join(home, "Projects", "demo")
	if resolved != wantLocal || strings.HasPrefix(resolved, "~") {
		t.Fatalf("ResolveRoot(\"demo\") = %q, want %q", resolved, wantLocal)
	}

	if runtime.GOOS == "windows" {
		loc.EngineBin = "ping"
		_, _, _, err = loc.Exec([]string{"-n", "5", "127.0.0.1"}, "", 1)
	} else {
		loc.EngineBin = "sleep"
		_, _, _, err = loc.Exec([]string{"5"}, "", 1)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestIPCKeepsStdinOpenUntilResponseLine(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_PROCESS", "1")
	c := New(nil)
	if err := c.Configure(map[string]any{"transport": "local"}, nil); err != nil {
		t.Fatal(err)
	}
	c.EngineBin = os.Args[0]

	pl, err := c.IPC("acquire", map[string]any{"holder": "h1"}, 5)
	if err != nil {
		t.Fatalf("IPC(acquire) failed: %v", err)
	}
	if pl["slot_id"] != "slot-ipc-ok" {
		t.Fatalf("IPC(acquire) payload = %#v, want slot_id=slot-ipc-ok", pl)
	}

	_, err = c.IPC("hang", map[string]any{}, 1)
	if err == nil {
		t.Fatal("expected timeout error for hanging IPC call")
	}
	var pe *sdk.ProtoError
	if !errors.As(err, &pe) || pe.Code != sdk.ErrCodeBlockedInfra {
		t.Fatalf("expected BLOCKED_INFRA on IPC timeout, got %#v", err)
	}
}
