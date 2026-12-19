package adotransport

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") == "1" {
		runADOHelperProcess()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func readFixtureCompact(dir, name string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func loadADOFixture(t *testing.T, name string) string {
	t.Helper()
	s, err := readFixtureCompact("testdata", name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return s
}

func runADOHelperProcess() {
	fixtureDir := os.Getenv("ADO_TESTDATA_DIR")
	if fixtureDir == "" {
		fixtureDir = "testdata"
	}
	args := os.Args[1:]
	if len(args) >= 2 && args[0] == "operator" && args[1] == "status" {
		out, err := readFixtureCompact(fixtureDir, "status.json")
		if err != nil {
			fmt.Fprintf(os.Stderr, "helper failed to read status fixture: %v\n", err)
			os.Exit(2)
		}
		fmt.Println(out)
		os.Exit(0)
	}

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

	// Verify ExecIPC keeps stdin open until the helper writes the response line.
	runtime.Gosched()
	select {
	case <-eofCh:
		if out, fErr := readFixtureCompact(fixtureDir, "err_caller_cancelled.json"); fErr == nil {
			fmt.Println(out)
		}
		os.Exit(1)
	default:
	}

	method, _ := req["method"].(string)
	fixtureMap := map[string]struct {
		file string
		code int
	}{
		"acquire":          {"ipc_acquire.json", 0},
		"exec":             {"ipc_exec.json", 0},
		"release":          {"ipc_release.json", 0},
		"ram_locked":       {"err_ram_locked.json", 1},
		"readonly_repo":    {"err_readonly_repo.json", 1},
		"caller_cancelled": {"err_caller_cancelled.json", 1},
	}
	entry, ok := fixtureMap[method]
	if !ok {
		fmt.Fprintf(os.Stderr, "unexpected ipc method: %q\n", method)
		os.Exit(2)
	}
	out, err := readFixtureCompact(fixtureDir, entry.file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper failed to read fixture %s: %v\n", entry.file, err)
		os.Exit(2)
	}
	fmt.Println(out)

	// Block deterministically on stdin EOF closed by ExecIPC after reading the response line.
	<-eofCh
	os.Exit(entry.code)
}

// RunADOTransportContract verifies status, IPC roundtrips, and structured error mapping.
func RunADOTransportContract(t *testing.T, makeClient func(t *testing.T) *Client) {
	t.Helper()

	t.Run("Op_status", func(t *testing.T) {
		res, err := makeClient(t).Op([]string{"status", "--json"}, "", 0)
		if err != nil {
			t.Fatalf("Op(status) failed: %v", err)
		}
		slots, ok := res["slots"].([]any)
		if !ok || len(slots) != 1 {
			t.Fatalf("expected 1 slot in status fixture, got %#v", res)
		}
		slot0, _ := slots[0].(map[string]any)
		if slot0["slot_id"] != "slot-abc123" || slot0["state"] != "active" {
			t.Fatalf("unexpected slot entry: %#v", slot0)
		}
	})

	t.Run("IPC_acquire", func(t *testing.T) {
		pl, err := makeClient(t).IPC("acquire", map[string]any{"holder": "worker-1", "project": "acme/demo"}, 0)
		if err != nil {
			t.Fatalf("IPC(acquire) failed: %v", err)
		}
		if pl["slot_id"] != "slot-abc123" || pl["state"] != "active" {
			t.Fatalf("unexpected acquire payload: %#v", pl)
		}
	})

	t.Run("IPC_exec", func(t *testing.T) {
		pl, err := makeClient(t).IPC("exec", map[string]any{"slot_id": "slot-abc123", "command": []string{"go", "version"}}, 0)
		if err != nil {
			t.Fatalf("IPC(exec) failed: %v", err)
		}
		if pl["slot_id"] != "slot-abc123" || pl["exit_code"] != float64(0) || pl["stdout"] != "ok\n" {
			t.Fatalf("unexpected exec payload: %#v", pl)
		}
	})

	t.Run("IPC_release", func(t *testing.T) {
		pl, err := makeClient(t).IPC("release", map[string]any{"slot_id": "slot-abc123"}, 0)
		if err != nil {
			t.Fatalf("IPC(release) failed: %v", err)
		}
		if pl["slot_id"] != "slot-abc123" || pl["released"] != true || pl["state"] != "released" {
			t.Fatalf("unexpected release payload: %#v", pl)
		}
	})

	t.Run("Error_ERR_RAM_LOCKED", func(t *testing.T) {
		_, err := makeClient(t).IPC("ram_locked", map[string]any{}, 0)
		var pe *sdk.ProtoError
		if !errors.As(err, &pe) || pe.Code != sdk.ErrCodeBlockedInfra {
			t.Fatalf("expected BLOCKED_INFRA for ERR_RAM_LOCKED, got %#v", err)
		}
		if !strings.Contains(pe.Message, "ERR_RAM_LOCKED") || !strings.Contains(pe.Message, "auth-unlock --key github-token") {
			t.Fatalf("expected auth-unlock hint in ERR_RAM_LOCKED message, got %q", pe.Message)
		}
	})

	t.Run("Error_ERR_READONLY_REPO", func(t *testing.T) {
		_, err := makeClient(t).IPC("readonly_repo", map[string]any{}, 0)
		var pe *sdk.ProtoError
		if !errors.As(err, &pe) || pe.Code != sdk.ErrCodePermissionDenied {
			t.Fatalf("expected PERMISSION_DENIED for ERR_READONLY_REPO, got %#v", err)
		}
		if !strings.Contains(pe.Message, "ERR_READONLY_REPO") {
			t.Fatalf("expected ERR_READONLY_REPO in message, got %q", pe.Message)
		}
	})

	t.Run("Error_ERR_CALLER_CANCELLED", func(t *testing.T) {
		_, err := makeClient(t).IPC("caller_cancelled", map[string]any{}, 0)
		var pe *sdk.ProtoError
		if !errors.As(err, &pe) || pe.Code != sdk.ErrCodeBlockedInfra {
			t.Fatalf("expected BLOCKED_INFRA for ERR_CALLER_CANCELLED, got %#v", err)
		}
		if !strings.Contains(pe.Message, "ERR_CALLER_CANCELLED") {
			t.Fatalf("expected ERR_CALLER_CANCELLED in message, got %q", pe.Message)
		}
	})
}

func TestADOTransportContract_MockRunner(t *testing.T) {
	RunADOTransportContract(t, func(t *testing.T) *Client {
		c := New(func(cmd []string, stdin string, _ int) (int, string, string, error) {
			joined := strings.Join(cmd, " ")
			if strings.Contains(joined, "operator status") {
				return 0, loadADOFixture(t, "status.json"), "", nil
			}
			if !strings.Contains(joined, "ipc") {
				return 1, "", "unexpected cmd: " + joined, nil
			}
			var req map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(stdin)), &req); err != nil {
				return 1, "", "invalid ipc json: " + err.Error(), nil
			}
			switch req["method"] {
			case "acquire":
				return 0, loadADOFixture(t, "ipc_acquire.json"), "", nil
			case "exec":
				return 0, loadADOFixture(t, "ipc_exec.json"), "", nil
			case "release":
				return 0, loadADOFixture(t, "ipc_release.json"), "", nil
			case "ram_locked":
				return 1, loadADOFixture(t, "err_ram_locked.json"), "", nil
			case "readonly_repo":
				return 1, loadADOFixture(t, "err_readonly_repo.json"), "", nil
			case "caller_cancelled":
				return 1, loadADOFixture(t, "err_caller_cancelled.json"), "", nil
			default:
				return 1, "", "unexpected ipc method", nil
			}
		})
		if err := c.Configure(map[string]any{"transport": "ssh", "ssh_target": "devbox"}, nil); err != nil {
			t.Fatal(err)
		}
		return c
	})
}

func TestADOTransportContract_HelperProcess(t *testing.T) {
	absTestdata, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatalf("abs testdata: %v", err)
	}
	t.Setenv("GO_WANT_HELPER_PROCESS", "1")
	t.Setenv("ADO_TESTDATA_DIR", absTestdata)
	RunADOTransportContract(t, func(t *testing.T) *Client {
		c := New(nil)
		if err := c.Configure(map[string]any{"transport": "local"}, nil); err != nil {
			t.Fatal(err)
		}
		c.EngineBin = os.Args[0]
		return c
	})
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

func TestSSHPOSIXQuotingLocalHomeExpansionAndCancellation(t *testing.T) {
	var seenCmds [][]string
	c := New(func(cmd []string, _ string, _ int) (int, string, string, error) {
		seenCmds = append(seenCmds, cmd)
		return 0, loadADOFixture(t, "status.json"), "", nil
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
	if len(seenCmds[0]) < 5 || seenCmds[0][0] != "ssh" || !strings.Contains(seenCmds[0][len(seenCmds[0])-1], "docker exec -i") {
		t.Fatalf("unexpected ssh cmd: %v", seenCmds[0])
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

	// Deterministic instant cancellation via channel barrier instead of wall-clock sleeps.
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(context.DeadlineExceeded)
	canceledCh := make(chan struct{})
	close(canceledCh)

	cancelClient := New(func(_ []string, _ string, _ int) (int, string, string, error) {
		<-canceledCh
		return 1, "", "", context.Cause(ctx)
	})
	if err := cancelClient.Configure(map[string]any{"transport": "local"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = cancelClient.Exec([]string{"status"}, "", 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded from Exec, got %v", err)
	}
	_, err = cancelClient.IPC("acquire", map[string]any{}, 1)
	var pe *sdk.ProtoError
	if !errors.As(err, &pe) || pe.Code != sdk.ErrCodeBlockedInfra {
		t.Fatalf("expected BLOCKED_INFRA on cancelled IPC call, got %#v", err)
	}
}

func TestIPCKeepsStdinOpenUntilResponseLine(t *testing.T) {
	absTestdata, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatalf("abs testdata: %v", err)
	}
	t.Setenv("GO_WANT_HELPER_PROCESS", "1")
	t.Setenv("ADO_TESTDATA_DIR", absTestdata)
	c := New(nil)
	if err := c.Configure(map[string]any{"transport": "local"}, nil); err != nil {
		t.Fatal(err)
	}
	c.EngineBin = os.Args[0]

	pl, err := c.IPC("acquire", map[string]any{"holder": "worker-1"}, 0)
	if err != nil {
		t.Fatalf("IPC(acquire) failed: %v", err)
	}
	if pl["slot_id"] != "slot-abc123" {
		t.Fatalf("IPC(acquire) payload = %#v, want slot_id=slot-abc123", pl)
	}
}
