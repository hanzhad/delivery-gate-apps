package lwstate

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSHA256Helpers(t *testing.T) {
	if got := SHA256Str(""); got != "" {
		t.Fatalf("SHA256Str(\"\") = %q, want empty", got)
	}
	want := "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if got := SHA256Str("hello"); got != want {
		t.Fatalf("SHA256Str(\"hello\") = %q, want %q", got, want)
	}
	if got := SHA256Bytes([]byte("hello")); got != want {
		t.Fatalf("SHA256Bytes(\"hello\") = %q, want %q", got, want)
	}
}

func TestSlugAndPathNormalization(t *testing.T) {
	got, err := Slug("owner/repo..name ")
	if err != nil {
		t.Fatalf("Slug unexpected error: %v", err)
	}
	if got != "owner__repo_name" {
		t.Fatalf("Slug = %q, want %q", got, "owner__repo_name")
	}
	if _, err := Slug("...___"); err == nil {
		t.Fatalf("Slug(\"...___\") expected error, got nil")
	}

	if got := NormPath(` .\a\b\c.go `); got != "a/b/c.go" {
		t.Fatalf("NormPath = %q, want %q", got, "a/b/c.go")
	}
	if got := NormPath("././foo/bar"); got != "foo/bar" {
		t.Fatalf("NormPath(\"././foo/bar\") = %q, want %q", got, "foo/bar")
	}
	if got := NormPath("///foo/bar"); got != "foo/bar" {
		t.Fatalf("NormPath(\"///foo/bar\") = %q, want %q", got, "foo/bar")
	}
	if got := NormLower(`C:\Work\Demo\Repo\`); got != "c:/work/demo/repo" {
		t.Fatalf("NormLower = %q, want %q", got, "c:/work/demo/repo")
	}

	if !NotBlocked("src/main.go") || NotBlocked(".git/config") || NotBlocked(".delivery-gate/config.json") || NotBlocked("") {
		t.Fatalf("NotBlocked returned unexpected result")
	}
	if !IsMainWS("") || !IsMainWS("main") || !IsMainWS("@main") || IsMainWS("wt-1234") {
		t.Fatalf("IsMainWS returned unexpected result")
	}
}

func TestCleanRawRoot(t *testing.T) {
	got, err := CleanRawRoot(` /tmp/demo\repo `)
	if err != nil || got != "/tmp/demo/repo" {
		t.Fatalf("CleanRawRoot valid = (%q, %v), want (/tmp/demo/repo, nil)", got, err)
	}
	for _, bad := range []string{"", "  ", "/tmp/../etc", "//wsl$/Ubuntu/home", "//wsl.localhost/Ubuntu/home", "/mnt/c/Users/demo"} {
		if _, err := CleanRawRoot(bad); err == nil {
			t.Errorf("CleanRawRoot(%q) expected error, got nil", bad)
		}
	}
}

func TestPartsAndSafePath(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()

	if err := os.MkdirAll(filepath.Join(base, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(base, "sub", "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(base, "link.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "dirlink")); err != nil {
		t.Fatalf("dir symlink: %v", err)
	}

	got, err := SafePath(base, "sub/ok.txt", false)
	if err != nil {
		t.Fatalf("SafePath existing file failed: %v", err)
	}
	if got != filepath.Join(base, "sub", "ok.txt") {
		t.Fatalf("SafePath = %q, want %q", got, filepath.Join(base, "sub", "ok.txt"))
	}

	gotNew, err := SafePath(base, "newdir/nested/file.go", false)
	if err != nil {
		t.Fatalf("SafePath new nested file failed: %v", err)
	}
	if gotNew != filepath.Join(base, "newdir", "nested", "file.go") {
		t.Fatalf("SafePath new = %q", gotNew)
	}

	for _, bad := range []string{"", ".", "/etc/passwd", "../escape", "sub/../escape", ".git/HEAD", ".delivery-gate/config.json", "link.txt", "dirlink/secret.txt"} {
		if _, err := SafePath(base, bad, false); err == nil {
			t.Errorf("SafePath(%q) expected error, got nil", bad)
		}
	}
}

func TestCASCheckAndAtomicWriteAndNormalizeEdit(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "nested", "a.txt")

	cur, exists, err := CASCheck(fp, "")
	if err != nil || exists || cur != nil {
		t.Fatalf("CASCheck missing empty sha = (%v, %v, %v)", cur, exists, err)
	}
	if _, _, err := CASCheck(fp, SHA256Str("abc")); err == nil {
		t.Fatalf("CASCheck missing with expected sha should fail")
	}

	if err := AtomicWriteBytes(fp, []byte("hello")); err != nil {
		t.Fatalf("AtomicWriteBytes: %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(fp, 0o751); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}
	if err := AtomicWriteBytes(fp, []byte("world")); err != nil {
		t.Fatalf("AtomicWriteBytes overwrite: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(fp)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if fi.Mode().Perm() != 0o751 {
			t.Fatalf("preserved mode = %o, want 0751", fi.Mode().Perm())
		}
	}

	cur, exists, err = CASCheck(fp, SHA256Str("world"))
	if err != nil || !exists || string(cur) != "world" {
		t.Fatalf("CASCheck match = (%q, %v, %v)", string(cur), exists, err)
	}
	if _, _, err := CASCheck(fp, SHA256Str("wrong")); err == nil {
		t.Fatalf("CASCheck mismatch should fail")
	}

	o, n, all := NormalizeEdit(map[string]any{"old_string": "a", "new_string": "b", "replace_all": true})
	if o != "a" || n != "b" || !all {
		t.Fatalf("NormalizeEdit old_string = (%q, %q, %v)", o, n, all)
	}
	o, n, all = NormalizeEdit(map[string]any{"target": "x", "replacement": "y"})
	if o != "x" || n != "y" || all {
		t.Fatalf("NormalizeEdit target = (%q, %q, %v)", o, n, all)
	}
}

func TestDefaultStateDir(t *testing.T) {
	t.Setenv("PR_GATE_STATE_DIR", "/env/pr-gate-state")
	t.Setenv("DELIVERY_GATE_HOME", "/env/dg-home")

	if got := DefaultStateDir(map[string]string{"state_dir": "/explicit/state"}); got != "/explicit/state" {
		t.Fatalf("DefaultStateDir explicit = %q", got)
	}
	if got := DefaultStateDir(nil); got != "/env/pr-gate-state" {
		t.Fatalf("DefaultStateDir PR_GATE_STATE_DIR = %q", got)
	}
	t.Setenv("PR_GATE_STATE_DIR", "")
	if got := DefaultStateDir(map[string]string{"home_dir": "/cfg/home"}); got != filepath.Join("/cfg/home", "state") {
		t.Fatalf("DefaultStateDir home_dir = %q", got)
	}
	if got := DefaultStateDir(nil); got != filepath.Join("/env/dg-home", "state") {
		t.Fatalf("DefaultStateDir DELIVERY_GATE_HOME = %q", got)
	}
}

func TestLocalStateLeaseBreakerAndReceipt(t *testing.T) {
	stateDir := t.TempDir()
	st := NewLocalState(stateDir)

	lease := map[string]any{
		"workspace_id": "wt-abcd1234",
		"holder":       "agent-1",
		"state":        "active",
	}
	p, err := st.SaveLocalLease("wt-abcd1234", lease)
	if err != nil {
		t.Fatalf("SaveLocalLease: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat lease: %v", err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("lease mode = %o, want 0600", fi.Mode().Perm())
		}
	}

	got, err := st.ReadLocalLease("wt-abcd1234")
	if err != nil || got["holder"] != "agent-1" {
		t.Fatalf("ReadLocalLease = (%v, %v)", got, err)
	}

	outside := filepath.Join(t.TempDir(), "evil.json")
	if err := os.WriteFile(outside, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	symPath, _ := st.LocalLeasePath("wt-sym")
	if err := os.Symlink(outside, symPath); err != nil {
		t.Fatalf("symlink lease: %v", err)
	}
	if _, err := st.ReadLocalLease("wt-sym"); err == nil {
		t.Fatalf("ReadLocalLease on symlink should fail")
	}

	deleted, err := st.DeleteLocalLease("wt-abcd1234")
	if err != nil || !deleted {
		t.Fatalf("DeleteLocalLease = (%v, %v), want (true, nil)", deleted, err)
	}
	deletedAgain, err := st.DeleteLocalLease("wt-abcd1234")
	if err != nil || deletedAgain {
		t.Fatalf("DeleteLocalLease second = (%v, %v), want (false, nil)", deletedAgain, err)
	}

	cbPath := filepath.Join(st.BreakersDir, "cb1.json")
	if _, err := st.WriteJSON(cbPath, map[string]any{
		"repo":         "owner/repo",
		"branch":       "feat/x",
		"workspace_id": "wt-cb1",
		"pr":           42,
	}); err != nil {
		t.Fatalf("WriteJSON breaker: %v", err)
	}
	cb, err := st.FindCircuitBreaker("owner/repo", "feat/x", "")
	if err != nil || cb == nil || cb["workspace_id"] != "wt-cb1" {
		t.Fatalf("FindCircuitBreaker by branch = (%v, %v)", cb, err)
	}
	cbByWS, err := st.FindCircuitBreaker("owner/repo", "", "wt-cb1")
	if err != nil || cbByWS == nil {
		t.Fatalf("FindCircuitBreaker by ws = (%v, %v)", cbByWS, err)
	}
	cbMiss, err := st.FindCircuitBreaker("other/repo", "feat/x", "wt-cb1")
	if err != nil || cbMiss != nil {
		t.Fatalf("FindCircuitBreaker wrong repo = (%v, %v)", cbMiss, err)
	}

	sha := strings.Repeat("a", 40)
	rcKey := SHA256Str("owner/repo\n" + sha)
	if _, err := st.WriteJSON(filepath.Join(st.ReceiptsDir, rcKey+".json"), map[string]any{
		"repo":                    "owner/repo",
		"head_sha":                strings.ToUpper(sha),
		"allow_release":           true,
		"status":                  "MERGED",
		"override_session_sha256": "sess-hash-1",
	}); err != nil {
		t.Fatalf("WriteJSON receipt: %v", err)
	}
	ok, err := st.HasValidReceipt("owner/repo", "feat/x", sha, "sess-hash-1")
	if err != nil || !ok {
		t.Fatalf("HasValidReceipt direct match = (%v, %v)", ok, err)
	}
	okWrongSess, err := st.HasValidReceipt("owner/repo", "feat/x", sha, "sess-hash-2")
	if err != nil || okWrongSess {
		t.Fatalf("HasValidReceipt wrong session = (%v, %v)", okWrongSess, err)
	}
	okBadSHA, err := st.HasValidReceipt("owner/repo", "feat/x", "not-a-sha", "sess-hash-1")
	if err != nil || okBadSHA {
		t.Fatalf("HasValidReceipt bad sha = (%v, %v)", okBadSHA, err)
	}

	stKey := SHA256Str("owner/repo\nfeat/staging")
	if _, err := st.WriteJSON(filepath.Join(st.ReceiptsDir, "staging-"+stKey+".json"), map[string]any{
		"latest_verified_tip": sha,
	}); err != nil {
		t.Fatalf("WriteJSON staging receipt: %v", err)
	}
	okSt, err := st.HasValidReceipt("owner/repo", "feat/staging", sha, "")
	if err != nil || !okSt {
		t.Fatalf("HasValidReceipt staging match = (%v, %v)", okSt, err)
	}
	okStMiss, err := st.HasValidReceipt("owner/repo", "feat/staging", strings.Repeat("b", 40), "")
	if err != nil || okStMiss {
		t.Fatalf("HasValidReceipt staging mismatch = (%v, %v)", okStMiss, err)
	}

	wt := "/tmp/wt-1"
	d1 := LeaseDict("wt-1", "/repo", "h", "s", "main", "active", &wt)
	if d1["worktree_path"] != wt {
		t.Fatalf("LeaseDict worktree_path = %v", d1["worktree_path"])
	}
	d2 := LeaseDict("wt-1", "/repo", "h", "s", "main", "active", nil)
	if d2["worktree_path"] != nil {
		t.Fatalf("LeaseDict nil worktree_path = %v", d2["worktree_path"])
	}
}
