package adostate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
)

func TestParseUnifiedDiffAndNormalizeCommits(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/a.go b/a.go",
		"new file mode 100644",
		"--- /dev/null",
		"+++ b/a.go",
		"@@ -0,0 +1,2 @@",
		"+package main",
		"+func f() {}",
		"diff --git a/old.go b/new.go",
		"rename from old.go",
		"rename to new.go",
		"--- a/old.go",
		"+++ b/new.go",
		"@@ -1 +1 @@",
		"-old",
		"+new",
	}, "\n") + "\n"

	files := ParseUnifiedDiff(diff)
	if len(files) != 2 {
		t.Fatalf("expected 2 files, got %d: %#v", len(files), files)
	}
	if files[0]["path"] != "a.go" || files[0]["status"] != "added" || files[0]["additions"] != 2 {
		t.Fatalf("unexpected file[0]: %#v", files[0])
	}
	if files[1]["path"] != "new.go" || files[1]["status"] != "renamed" || files[1]["previous_path"] != "old.go" || files[1]["deletions"] != 1 {
		t.Fatalf("unexpected file[1]: %#v", files[1])
	}

	commits := NormalizeCommits([]any{
		map[string]any{"SHA": "abc123", "Message": "feat: test\r\n", "parents": []any{"p1", " "}},
		map[string]any{"sha": ""},
	})
	if len(commits) != 1 || commits[0]["sha"] != "abc123" || commits[0]["message"] != "feat: test" {
		t.Fatalf("unexpected commits: %#v", commits)
	}

	noEOF := "diff --git a/f.txt b/f.txt\n--- a/f.txt\n+++ b/f.txt\n@@ -1 +1 @@\n-old\n\\ No newline at end of file\n+new\n\\ No newline at end of file\n"
	noEOFFiles := ParseUnifiedDiff(noEOF)
	if len(noEOFFiles) != 1 || noEOFFiles[0]["additions"] != 1 || noEOFFiles[0]["deletions"] != 1 || noEOFFiles[0]["added_bytes"] != 3 {
		t.Fatalf("unexpected no-newline diff parse: %#v", noEOFFiles)
	}
}

func TestCircuitBreakerAndGateReceipts(t *testing.T) {
	sd := t.TempDir()
	repo := "acme/demo"
	headSHA := strings.Repeat("a", 40)

	// No receipt initially.
	if HasValidReceipt(sd, repo, "feat/x", headSHA, "") {
		t.Fatal("expected false when receipt missing")
	}

	// Write valid receipt.
	rdir := filepath.Join(sd, "gate-receipts")
	if err := os.MkdirAll(rdir, 0o755); err != nil {
		t.Fatal(err)
	}
	recBytes, _ := json.Marshal(map[string]any{
		"allow_release": true,
		"repo":          repo,
		"head_sha":      headSHA,
		"status":        "MERGED",
	})
	if err := os.WriteFile(filepath.Join(rdir, SHA256Hex(repo+"\n"+headSHA)+".json"), recBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasValidReceipt(sd, repo, "feat/x", headSHA, "") {
		t.Fatal("expected valid receipt")
	}

	// Override session mismatch rejected.
	ovBytes, _ := json.Marshal(map[string]any{
		"allow_release":           true,
		"repo":                    repo,
		"head_sha":                headSHA,
		"status":                  "NEEDS_OWNER",
		"override_session_sha256": "want-sha",
	})
	if err := os.WriteFile(filepath.Join(rdir, SHA256Hex(repo+"\n"+headSHA)+".json"), ovBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if HasValidReceipt(sd, repo, "feat/x", headSHA, "other-sha") {
		t.Fatal("expected false on override_session_sha256 mismatch")
	}
	if !HasValidReceipt(sd, repo, "feat/x", headSHA, "want-sha") {
		t.Fatal("expected true on matching override_session_sha256")
	}

	// Circuit breaker detection.
	cbDir := filepath.Join(sd, "circuit-breakers")
	if err := os.MkdirAll(cbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cbBytes, _ := json.Marshal(map[string]any{"repo": repo, "workspace_id": "slot-1", "pr": 42})
	if err := os.WriteFile(filepath.Join(cbDir, "cb.json"), cbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	cb := FindCircuitBreaker(sd, repo, "slot-1", "")
	if cb == nil || int(cb["pr"].(float64)) != 42 {
		t.Fatalf("expected circuit breaker pr=42, got %#v", cb)
	}
}

func TestValidateDCFilesErrorsAndLeases(t *testing.T) {
	okFiles, err := ValidateDCFiles(map[string]any{"devcontainer.json": `{"image":"golang:1.24"}`})
	if err != nil || okFiles["devcontainer.json"] == "" {
		t.Fatalf("expected valid devcontainer_files, got %#v err=%v", okFiles, err)
	}
	for _, badKey := range []string{".env", "sub/.env.local", "key.pem", "secret.key", "../escape.json", "/abs.json"} {
		if _, err := ValidateDCFiles(map[string]any{badKey: "x"}); err == nil {
			t.Fatalf("expected error for forbidden devcontainer_files key %q", badKey)
		}
	}

	secret := strings.Repeat("e", 64)
	redacted := Redact("lease_token=" + secret)
	if strings.Contains(redacted, secret) || !strings.Contains(redacted, "[REDACTED]") {
		t.Fatalf("expected redacted secret, got %q", redacted)
	}

	code, msg := FormatEngineError(map[string]any{"code": "ERR_RAM_LOCKED", "message": "locked", "key": "forge"})
	if code != "ERR_RAM_LOCKED" || !strings.Contains(msg, "auth-unlock --key forge") {
		t.Fatalf("unexpected formatted error: code=%q msg=%q", code, msg)
	}
	if pe := MapEngineError("ERR_READONLY_REPO", "ro").(*sdk.Error); pe.Code != sdk.ErrCodePermissionDenied {
		t.Fatalf("expected PERMISSION_DENIED, got %#v", pe)
	}
	if err := ValidateGitArg("--evil", "ref"); err == nil {
		t.Fatal("expected error for leading dash git arg")
	}

	leases := CollectLeases(map[string]any{
		"slots": []any{
			map[string]any{"slot_id": "slot-7", "holder": "h1", "state": "creating", "branch": "feat/a", "repo": "acme/demo"},
		},
	}, "/projects/demo", "slot-7")
	if len(leases) != 1 || leases[0]["state"] != "active" || leases[0]["branch"] != "feat/a" {
		t.Fatalf("unexpected leases: %#v", leases)
	}
}

func TestSlotRepoAndCollectLeasesRealPayloads(t *testing.T) {
	cases := []struct {
		name string
		slot map[string]any
		want string
	}{
		{name: "nil slot", slot: nil, want: ""},
		{name: "empty slot", slot: map[string]any{}, want: ""},
		{
			name: "top-level repo wins",
			slot: map[string]any{
				"repo":      "acme/top",
				"repo_root": "/projects/acme/root",
				"repos": []any{
					map[string]any{"mode": "rw", "remote_url": "https://github.com/acme/remote.git"},
				},
			},
			want: "acme/top",
		},
		{
			name: "https remote_url normalized",
			slot: map[string]any{
				"repos": []any{
					map[string]any{"mode": "rw", "remote_url": "https://github.com/hanzhad/delivery-gate-apps.git"},
				},
			},
			want: "hanzhad/delivery-gate-apps",
		},
		{
			name: "https remote_url trailing slash without .git",
			slot: map[string]any{
				"repos": []any{
					map[string]any{"mode": "rw", "remote_url": "https://github.com/hanzhad/handbook/"},
				},
			},
			want: "hanzhad/handbook",
		},
		{
			name: "ssh scheme remote_url normalized",
			slot: map[string]any{
				"repos": []any{
					map[string]any{"mode": "rw", "remote_url": "ssh://git@github.com/acme/ssh-repo.git"},
				},
			},
			want: "acme/ssh-repo",
		},
		{
			name: "scp-style git remote_url normalized",
			slot: map[string]any{
				"repos": []any{
					map[string]any{"mode": "rw", "remote_url": "git@github.com:acme/scp-repo.git"},
				},
			},
			want: "acme/scp-repo",
		},
		{
			name: "rw preferred over preceding ro",
			slot: map[string]any{
				"repos": []any{
					map[string]any{"mode": "ro", "remote_url": "https://github.com/acme/readonly.git"},
					map[string]any{"mode": "rw", "remote_url": "https://github.com/acme/writable.git"},
				},
			},
			want: "acme/writable",
		},
		{
			name: "rw with empty remote falls back to ro remote",
			slot: map[string]any{
				"repos": []any{
					map[string]any{"mode": "rw", "remote_url": "   "},
					map[string]any{"mode": "ro", "remote_url": "https://github.com/acme/fallback-ro.git"},
				},
			},
			want: "acme/fallback-ro",
		},
		{
			name: "unnormalizable remote returns raw url",
			slot: map[string]any{
				"repos": []any{
					map[string]any{"mode": "rw", "remote_url": "https://gitlab.example.com/group/sub/repo.git"},
				},
			},
			want: "https://gitlab.example.com/group/sub/repo.git",
		},
		{
			name: "repo_root fallback matches projects owner repo",
			slot: map[string]any{
				"repo_root": "/projects/hanzhad/delivery-gate-apps",
				"repos":     []any{map[string]any{"mode": "rw"}},
			},
			want: "hanzhad/delivery-gate-apps",
		},
		{
			name: "repo_root single segment does not match owner repo",
			slot: map[string]any{
				"repo_root": "/projects/pin-vault",
			},
			want: "",
		},
		{
			name: "repo_root traversal segment ignored",
			slot: map[string]any{
				"repo_root": "/projects/../secret",
			},
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SlotRepo(tc.slot); got != tc.want {
				t.Fatalf("SlotRepo() = %q, want %q", got, tc.want)
			}
		})
	}

	leases := CollectLeases(map[string]any{
		"slots": []any{
			map[string]any{
				"slot_id":   "slot-real-1",
				"holder":    "worker-1",
				"state":     "active",
				"repo_root": "/projects/hanzhad/delivery-gate-apps",
				"repos": []any{
					map[string]any{"mode": "ro", "remote_url": "https://github.com/hanzhad/handbook.git", "branch": "main"},
					map[string]any{"mode": "rw", "remote_url": "https://github.com/hanzhad/delivery-gate-apps.git", "branch": "fix/ado"},
				},
			},
			map[string]any{
				"slot_id":   "slot-real-2",
				"holder":    "worker-2",
				"state":     "parked",
				"repo_root": "/projects/hanzhad/handbook/",
			},
		},
	}, "/projects/fallback", "")
	if len(leases) != 2 {
		t.Fatalf("expected 2 leases, got %#v", leases)
	}
	if leases[0]["repo"] != "hanzhad/delivery-gate-apps" {
		t.Fatalf("expected rw repo normalized in lease[0], got %#v", leases[0])
	}
	if leases[1]["repo"] != "hanzhad/handbook" {
		t.Fatalf("expected repo_root fallback in lease[1], got %#v", leases[1])
	}
}

func TestCollectLeasesAndFindSlotSingleSlotPayloads(t *testing.T) {
	cases := []struct {
		name      string
		payload   map[string]any
		targetWID string
		wantCount int
		wantWID   string
		wantRoot  string
		wantState string
		wantBr    string
		wantRepo  string
		wantFound bool
	}{
		{
			name: "wrapped slots list",
			payload: map[string]any{
				"slots": []any{
					map[string]any{
						"slot_id":        "slot-wrap-1",
						"holder":         "h-wrap",
						"session_sha256": "sha-wrap",
						"state":          "parked",
						"branch":         "feat/wrap",
						"repo":           "acme/wrap",
					},
				},
			},
			targetWID: "slot-wrap-1",
			wantCount: 1,
			wantWID:   "slot-wrap-1",
			wantRoot:  "/projects/fallback",
			wantState: "parked",
			wantBr:    "feat/wrap",
			wantRepo:  "acme/wrap",
			wantFound: true,
		},
		{
			name: "top-level slot_id with flat fields",
			payload: map[string]any{
				"slot_id":        "slot-top-1",
				"holder":         "h-1",
				"session_sha256": "sha-1",
				"state":          "creating",
				"branch":         "feat/single",
				"repo":           "hanzhad/delivery-gate-apps",
			},
			targetWID: "slot-top-1",
			wantCount: 1,
			wantWID:   "slot-top-1",
			wantRoot:  "/projects/fallback",
			wantState: "active",
			wantBr:    "feat/single",
			wantRepo:  "hanzhad/delivery-gate-apps",
			wantFound: true,
		},
		{
			name: "top-level slot alias with nested branches and repos",
			payload: map[string]any{
				"slot":           "slot-top-2",
				"holder":         "h-2",
				"session_sha256": "sha-2",
				"state":          "active",
				"repo_root":      "/projects/hanzhad/delivery-gate-apps",
				"branches":       map[string]any{"delivery-gate-apps": "fix/single-slot"},
				"repos": []any{
					map[string]any{"mode": "ro", "remote_url": "https://github.com/hanzhad/handbook.git", "branch": "main"},
					map[string]any{"mode": "rw", "remote_url": "https://github.com/hanzhad/delivery-gate-apps.git", "branch": "fix/single-slot"},
				},
			},
			targetWID: "slot-top-2",
			wantCount: 1,
			wantWID:   "slot-top-2",
			wantRoot:  "/projects/hanzhad/delivery-gate-apps",
			wantState: "active",
			wantBr:    "fix/single-slot",
			wantRepo:  "hanzhad/delivery-gate-apps",
			wantFound: true,
		},
		{
			name: "top-level id alias with repo_root fallback",
			payload: map[string]any{
				"id":        "slot-top-3",
				"holder":    "h-3",
				"state":     "active",
				"repo_root": "/projects/hanzhad/delivery-gate",
				"repos": []any{
					map[string]any{"mode": "rw", "branch": "fix/id-alias"},
				},
			},
			targetWID: "",
			wantCount: 1,
			wantWID:   "slot-top-3",
			wantRoot:  "/projects/hanzhad/delivery-gate",
			wantState: "active",
			wantBr:    "fix/id-alias",
			wantRepo:  "hanzhad/delivery-gate",
			wantFound: true,
		},
		{
			name: "top-level slot_id when slots key is null",
			payload: map[string]any{
				"slots":   nil,
				"slot_id": "slot-null-slots",
				"holder":  "h-4",
				"state":   "active",
				"branch":  "feat/null",
				"repo":    "acme/null",
			},
			targetWID: "slot-null-slots",
			wantCount: 1,
			wantWID:   "slot-null-slots",
			wantRoot:  "/projects/fallback",
			wantState: "active",
			wantBr:    "feat/null",
			wantRepo:  "acme/null",
			wantFound: true,
		},
		{
			name: "top-level slot_id does not match targetWID",
			payload: map[string]any{
				"slot_id": "slot-other",
				"holder":  "h-5",
				"state":   "active",
				"branch":  "feat/other",
				"repo":    "acme/other",
			},
			targetWID: "slot-want",
			wantCount: 0,
			wantFound: false,
		},
		{
			name: "explicit empty slots slice does not fall back to root id",
			payload: map[string]any{
				"slots": []any{},
				"id":    "req-meta-1",
			},
			targetWID: "req-meta-1",
			wantCount: 0,
			wantFound: false,
		},
		{
			name: "whitespace slot_id ignored",
			payload: map[string]any{
				"slot_id": "   ",
				"holder":  "h-6",
				"state":   "active",
			},
			targetWID: "",
			wantCount: 0,
			wantFound: false,
		},
		{
			name: "metadata-only payload without slots or slot id",
			payload: map[string]any{
				"version": "v1",
				"paused":  false,
			},
			targetWID: "",
			wantCount: 0,
			wantFound: false,
		},
		{
			name:      "nil payload",
			payload:   nil,
			targetWID: "",
			wantCount: 0,
			wantFound: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			leases := CollectLeases(tc.payload, "/projects/fallback", tc.targetWID)
			if len(leases) != tc.wantCount {
				t.Fatalf("CollectLeases() len = %d, want %d (%#v)", len(leases), tc.wantCount, leases)
			}
			if tc.wantCount == 1 {
				got := leases[0]
				if got["workspace_id"] != tc.wantWID {
					t.Errorf("workspace_id = %#v, want %q", got["workspace_id"], tc.wantWID)
				}
				if got["project_root"] != tc.wantRoot {
					t.Errorf("project_root = %#v, want %q", got["project_root"], tc.wantRoot)
				}
				if got["state"] != tc.wantState {
					t.Errorf("state = %#v, want %q", got["state"], tc.wantState)
				}
				if got["branch"] != tc.wantBr {
					t.Errorf("branch = %#v, want %q", got["branch"], tc.wantBr)
				}
				if got["repo"] != tc.wantRepo {
					t.Errorf("repo = %#v, want %q", got["repo"], tc.wantRepo)
				}
			}

			found := FindSlot(tc.payload, tc.targetWID)
			if (found != nil) != tc.wantFound {
				t.Fatalf("FindSlot() found = %v, want %v (%#v)", found != nil, tc.wantFound, found)
			}
			if tc.wantFound {
				gotID := strings.TrimSpace(firstNonEmpty(strVal(found["slot_id"]), strVal(found["slot"]), strVal(found["id"])))
				if gotID != tc.wantWID {
					t.Errorf("FindSlot() id = %q, want %q", gotID, tc.wantWID)
				}
				if gotBr := SlotBranch(found); gotBr != tc.wantBr {
					t.Errorf("FindSlot() branch = %q, want %q", gotBr, tc.wantBr)
				}
				if gotRepo := SlotRepo(found); gotRepo != tc.wantRepo {
					t.Errorf("FindSlot() repo = %q, want %q", gotRepo, tc.wantRepo)
				}
			}
		})
	}
}
