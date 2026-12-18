package adotransport

import (
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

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
