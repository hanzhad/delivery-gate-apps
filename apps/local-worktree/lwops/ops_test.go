package lwops

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("line 1\nline 2\nline 3\n"), 0o644); err != nil {
		t.Fatalf("write hello.txt: %v", err)
	}
	runGit(t, repo, "add", "hello.txt")
	runGit(t, repo, "commit", "-m", "init")
	return repo
}

func TestSplitLinesKeepEndsAndResolvePath(t *testing.T) {
	lines := SplitLinesKeepEnds("a\nb\r\nc")
	if !slices.Equal(lines, []string{"a\n", "b\r\n", "c"}) {
		t.Fatalf("SplitLinesKeepEnds = %#v", lines)
	}
	if got := SplitLinesKeepEnds(""); len(got) != 0 {
		t.Fatalf("expected empty lines for empty string, got %#v", got)
	}

	tmp := t.TempDir()
	missing := filepath.Join(tmp, "sub", "missing.txt")
	resolved, err := ResolvePathBestEffort(missing)
	if err != nil || !strings.HasSuffix(filepath.ToSlash(resolved), "/sub/missing.txt") {
		t.Fatalf("ResolvePathBestEffort = %q, %v", resolved, err)
	}
	if !PathsEqual(missing, missing) {
		t.Fatalf("PathsEqual(%q, %q) = false", missing, missing)
	}
}

func TestFSReadWriteEditGrepGlobDiff(t *testing.T) {
	repo := initRepo(t)

	// Main read with offset and limit
	rMain, err := FSReadMain(repo, "main", "hello.txt", 2, 1)
	if err != nil {
		t.Fatalf("FSReadMain: %v", err)
	}
	if rMain["content"] != "line 2\n" || rMain["total_lines"] != 3 {
		t.Fatalf("unexpected FSReadMain: %#v", rMain)
	}

	// Main read missing file returns NOT_FOUND
	if _, err := FSReadMain(repo, "main", "nope.txt", 1, 10); err == nil {
		t.Fatalf("expected NOT_FOUND for missing file")
	} else if pe, ok := err.(*sdk.ProtoError); !ok || pe.Code != sdk.ErrCodeNotFound {
		t.Fatalf("expected NOT_FOUND ProtoError, got %#v", err)
	}

	// Worktree write + CAS edit + read + grep + glob + diff
	wr, err := FSWriteWorktree(repo, "notes.txt", "alpha\nbeta\n", "")
	if err != nil {
		t.Fatalf("FSWriteWorktree: %v", err)
	}
	ed, err := FSEditWorktree(repo, "notes.txt", []map[string]any{{"old_string": "beta", "new_string": "BETA"}}, wr["sha256"].(string))
	if err != nil || ed["replacements"] != 1 {
		t.Fatalf("FSEditWorktree: %#v, %v", ed, err)
	}
	rWt, err := FSReadWorktree(repo, "notes.txt", 1, 10)
	if err != nil || rWt["content"] != "alpha\nBETA\n" {
		t.Fatalf("FSReadWorktree: %#v, %v", rWt, err)
	}

	gMain, err := FSGrepMain(repo, "main", "line 2", "hello.txt")
	if err != nil || len(gMain["matches"].([]map[string]any)) != 1 {
		t.Fatalf("FSGrepMain: %#v, %v", gMain, err)
	}
	gWt, err := FSGrepWorktree(repo, "BETA", "")
	if err != nil || len(gWt["matches"].([]map[string]any)) != 1 {
		t.Fatalf("FSGrepWorktree: %#v, %v", gWt, err)
	}

	glMain, err := FSGlobMain(repo, "main", "*.txt")
	if err != nil || !slices.Contains(glMain["paths"].([]string), "hello.txt") {
		t.Fatalf("FSGlobMain: %#v, %v", glMain, err)
	}
	glWt, err := FSGlobWorktree(repo, "*.txt")
	if err != nil || !slices.Contains(glWt["paths"].([]string), "notes.txt") {
		t.Fatalf("FSGlobWorktree: %#v, %v", glWt, err)
	}

	if _, err := FSWriteWorktree(repo, "hello.txt", "line 1\nchanged\nline 3\n", ""); err != nil {
		t.Fatalf("update hello.txt: %v", err)
	}
	diffRes, err := FSDiffWorktree(repo, repo, "", "main")
	if err != nil || !strings.Contains(diffRes["diff"].(string), "+changed") {
		t.Fatalf("FSDiffWorktree: %#v, %v", diffRes, err)
	}
}

func TestGitOperations(t *testing.T) {
	tmp := t.TempDir()
	bare := filepath.Join(tmp, "remote.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatalf("mkdir bare: %v", err)
	}
	runGit(t, bare, "init", "--bare", "-b", "main")

	repo := initRepo(t)
	runGit(t, repo, "remote", "add", "origin", bare)
	runGit(t, repo, "push", "-u", "origin", "main")
	baseSHA := runGit(t, repo, "rev-parse", "HEAD")

	if _, err := Checkout(repo, "feat/ops", nil, true); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if _, err := FSWriteWorktree(repo, "hello.txt", "updated\n", ""); err != nil {
		t.Fatalf("FSWriteWorktree: %v", err)
	}
	runGit(t, repo, "add", "hello.txt")
	runGit(t, repo, "commit", "-m", "feat: update")
	headSHA := runGit(t, repo, "rev-parse", "HEAD")

	logRes, err := CommitLog(repo, &baseSHA)
	if err != nil || len(logRes["commits"].([]map[string]any)) != 1 {
		t.Fatalf("CommitLog: %#v, %v", logRes, err)
	}
	cmpRes, err := CompareCommits(repo, baseSHA, headSHA)
	if err != nil || len(cmpRes["files"].([]map[string]any)) != 1 {
		t.Fatalf("CompareCommits: %#v, %v", cmpRes, err)
	}
	ancRes, err := IsAncestor(repo, baseSHA, &headSHA)
	if err != nil || ancRes["is_ancestor"] != true {
		t.Fatalf("IsAncestor: %#v, %v", ancRes, err)
	}
	if _, err := Push(repo, nil, "feat/ops", false); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if _, err := Fetch(repo, nil, "main"); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	rebRes, err := Rebase(repo, "origin/main")
	if err != nil || rebRes["exit_code"] != 0 {
		t.Fatalf("Rebase: %#v, %v", rebRes, err)
	}
	if _, err := Checkout(repo, "--bad", nil, false); err == nil {
		t.Fatalf("expected error on leading '-' branch")
	}
}

func TestFSGrepWorktreeCRLF(t *testing.T) {
	repo := initRepo(t)
	if _, err := FSWriteWorktree(repo, "crlf.txt", "alpha\r\nbeta\r\n", ""); err != nil {
		t.Fatalf("FSWriteWorktree: %v", err)
	}
	res, err := FSGrepWorktree(repo, "^beta$", "crlf.txt")
	if err != nil {
		t.Fatalf("FSGrepWorktree CRLF: %v", err)
	}
	matches := res["matches"].([]map[string]any)
	if len(matches) != 1 || matches[0]["text"] != "beta" || matches[0]["line"] != 2 {
		t.Fatalf("unexpected CRLF grep matches: %#v", matches)
	}
}
