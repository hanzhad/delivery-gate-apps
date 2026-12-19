package lwstate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateGitArg(t *testing.T) {
	got, err := ValidateGitArg("feat/74-go-port", "branch")
	if err != nil || got != "feat/74-go-port" {
		t.Fatalf("ValidateGitArg valid = (%q, %v)", got, err)
	}
	for _, bad := range []string{"", "-flag", "--exec", "a b", "a\tb", "a\nb", "a\x00b", "a\x1fb", "a\x7fb"} {
		if _, err := ValidateGitArg(bad, "ref"); err == nil {
			t.Errorf("ValidateGitArg(%q) expected error, got nil", bad)
		}
	}
}

func TestUnquoteGitPath(t *testing.T) {
	if got := UnquoteGitPath("a/src/main.go\t2026-01-01", true); got != "src/main.go" {
		t.Fatalf("UnquoteGitPath plain = %q", got)
	}
	if got := UnquoteGitPath("b/src/main.go", false); got != "b/src/main.go" {
		t.Fatalf("UnquoteGitPath stripAB=false = %q", got)
	}
	got := UnquoteGitPath(`"a/caf\303\251 \"1\".txt"`, true)
	if got != `café "1".txt` {
		t.Fatalf("UnquoteGitPath quoted = %q, want %q", got, `café "1".txt`)
	}
}

func TestParseCommitLog(t *testing.T) {
	raw := "\x1e1111111111111111111111111111111111111111\x1f\x1froot commit\n\n" +
		"\x1e2222222222222222222222222222222222222222\x1f1111111111111111111111111111111111111111 3333333333333333333333333333333333333333\x1fmerge commit\r\n"
	commits := ParseCommitLog(raw)
	if len(commits) != 2 {
		t.Fatalf("len(commits) = %d, want 2", len(commits))
	}
	if commits[0]["sha"] != "1111111111111111111111111111111111111111" || commits[0]["message"] != "root commit" {
		t.Fatalf("commit[0] = %#v", commits[0])
	}
	p0, ok := commits[0]["parents"].([]string)
	if !ok || len(p0) != 0 {
		t.Fatalf("commit[0].parents = %#v", commits[0]["parents"])
	}
	p1, ok := commits[1]["parents"].([]string)
	if !ok || len(p1) != 2 {
		t.Fatalf("commit[1].parents = %#v", commits[1]["parents"])
	}
	if commits[1]["message"] != "merge commit" {
		t.Fatalf("commit[1].message = %q", commits[1]["message"])
	}
}

func TestParseUnifiedDiff(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/old.txt b/new.txt",
		"similarity index 90%",
		"rename from old.txt",
		"rename to new.txt",
		"--- a/old.txt",
		"+++ b/new.txt",
		"@@ -1,2 +1,2 @@",
		" keep",
		"-old",
		"+new line",
		"diff --git a/added.go b/added.go",
		"new file mode 100644",
		"--- /dev/null",
		"+++ b/added.go",
		"@@ -0,0 +1,2 @@",
		"+package x",
		"+var a = 1",
		"diff --git a/gone.txt b/gone.txt",
		"deleted file mode 100644",
		"--- a/gone.txt",
		"+++ /dev/null",
		"@@ -1 +0,0 @@",
		"-bye",
	}, "\n") + "\n"

	files := ParseUnifiedDiff(diff)
	if len(files) != 3 {
		t.Fatalf("len(files) = %d, want 3", len(files))
	}
	if files[0]["path"] != "new.txt" || files[0]["status"] != "renamed" || files[0]["previous_path"] != "old.txt" {
		t.Fatalf("file[0] = %#v", files[0])
	}
	if files[0]["additions"] != 1 || files[0]["deletions"] != 1 || files[0]["added_bytes"] != len("new line") {
		t.Fatalf("file[0] counts = %#v", files[0])
	}
	if files[1]["path"] != "added.go" || files[1]["status"] != "added" || files[1]["previous_path"] != nil {
		t.Fatalf("file[1] = %#v", files[1])
	}
	if files[1]["additions"] != 2 || files[1]["added_bytes"] != len("package x")+len("var a = 1") {
		t.Fatalf("file[1] counts = %#v", files[1])
	}
	if files[2]["path"] != "gone.txt" || files[2]["status"] != "removed" || files[2]["deletions"] != 1 {
		t.Fatalf("file[2] = %#v", files[2])
	}
}

func TestMatchGlob(t *testing.T) {
	cases := []struct {
		path, pat string
		want      bool
	}{
		{"a/b/main.go", "*.go", true},
		{"a/b/main.go", "**/*.go", true},
		{"main.go", "**/*.go", true},
		{"a/b/c.py", "a/**/c.py", true},
		{"a/c.py", "a/**/c.py", true},
		{"a/b/c.py", "a/*.py", false},
		{"a/b.txt", "a/?.txt", true},
		{"a/bc.txt", "a/?.txt", false},
	}
	for _, tc := range cases {
		if got := MatchGlob(tc.path, tc.pat); got != tc.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", tc.path, tc.pat, got, tc.want)
		}
	}
}

func TestGitRepoHelpersAndRunProc(t *testing.T) {
	repo := t.TempDir()
	if _, err := Git(repo, true, "init", "-b", "main"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if _, err := Git(repo, true, "config", "user.name", "Test"); err != nil {
		t.Fatalf("git config name: %v", err)
	}
	if _, err := Git(repo, true, "config", "user.email", "test@example.com"); err != nil {
		t.Fatalf("git config email: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}
	if _, err := Git(repo, true, "add", "a.txt"); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if _, err := Git(repo, true, "commit", "-m", "first"); err != nil {
		t.Fatalf("git commit 1: %v", err)
	}
	sha1Res, err := Git(repo, true, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse 1: %v", err)
	}
	sha1 := strings.TrimSpace(sha1Res.Stdout)

	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatalf("write b.txt: %v", err)
	}
	if _, err := Git(repo, true, "add", "b.txt"); err != nil {
		t.Fatalf("git add b: %v", err)
	}
	if _, err := Git(repo, true, "commit", "-m", "second"); err != nil {
		t.Fatalf("git commit 2: %v", err)
	}

	if br := Branch(repo); br != "main" {
		t.Fatalf("Branch = %q, want main", br)
	}
	if base := BaseRef(repo, "main"); base != "main" {
		t.Fatalf("BaseRef = %q, want main", base)
	}
	if !IsAncestor(repo, sha1, "HEAD") {
		t.Fatalf("IsAncestor(sha1, HEAD) = false, want true")
	}
	if IsAncestor(repo, "HEAD", sha1) {
		t.Fatalf("IsAncestor(HEAD, sha1) = true, want false")
	}

	files, err := LSFiles(repo)
	if err != nil {
		t.Fatalf("LSFiles: %v", err)
	}
	if len(files) != 2 || files[0] != "a.txt" || files[1] != "b.txt" {
		t.Fatalf("LSFiles = %v, want [a.txt b.txt]", files)
	}

	res, err := RunProc([]string{"sh", "-c", "printf out; printf err >&2; exit 3"}, repo, 5*time.Second)
	if err != nil {
		t.Fatalf("RunProc unexpected err: %v", err)
	}
	if res.ExitCode != 3 || res.Stdout != "out" || res.Stderr != "err" {
		t.Fatalf("RunProc = %+v", res)
	}
}

func TestRunProcTimeout(t *testing.T) {
	_, err := RunProc([]string{"sh", "-c", "sleep 5"}, t.TempDir(), 50*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunProc timeout err = %v, want context.DeadlineExceeded", err)
	}
}
