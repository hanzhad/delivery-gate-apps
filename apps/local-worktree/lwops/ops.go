// Package lwops implements worktree filesystem and git RPC operations for local-worktree.
package lwops

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/apps/local-worktree/lwstate"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// ResolvePathBestEffort resolves symlinks for the deepest existing ancestor of p.
func ResolvePathBestEffort(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	for cur, tail := abs, []string{}; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(tail)
			return filepath.Clean(filepath.Join(append([]string{resolved}, tail...)...)), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// PathsEqual compares two paths after best-effort symlink resolution.
func PathsEqual(a, b string) bool {
	ra, ea := ResolvePathBestEffort(a)
	rb, eb := ResolvePathBestEffort(b)
	if ea != nil || eb != nil {
		return a == b
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ra, rb)
	}
	return ra == rb
}

// SplitLinesKeepEnds splits s into lines while retaining line endings.
func SplitLinesKeepEnds(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\r' || s[i] == '\n' {
			if s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			lines = append(lines, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func formatReadResult(rel string, data []byte, offsetLine, limitLines int) map[string]any {
	lines := SplitLinesKeepEnds(string(data))
	start := max(0, min(offsetLine-1, len(lines)))
	end := min(len(lines), start+max(0, limitLines))
	return map[string]any{
		"ok":          true,
		"path":        rel,
		"content":     strings.Join(lines[start:end], ""),
		"sha256":      lwstate.SHA256Bytes(data),
		"total_lines": len(lines),
	}
}

// FSReadMain reads a file slice from the repository base ref.
func FSReadMain(root, defaultBranch, rel string, offsetLine, limitLines int) (map[string]any, error) {
	parts, err := lwstate.Parts(rel)
	if err != nil {
		return nil, err
	}
	target := lwstate.BaseRef(root, defaultBranch) + ":" + strings.Join(parts, "/")
	proc, err := lwstate.RunProc([]string{"git", "-C", root, "show", target}, "", 0)
	if err != nil {
		return nil, err
	}
	if proc.ExitCode != 0 {
		return nil, sdk.NewError(sdk.ErrCodeNotFound, firstNonEmpty(strings.TrimSpace(proc.Stderr), rel), nil)
	}
	return formatReadResult(rel, proc.StdoutBytes, offsetLine, limitLines), nil
}

// FSReadWorktree reads a file slice from an active worktree.
func FSReadWorktree(wt, rel string, offsetLine, limitLines int) (map[string]any, error) {
	target, err := lwstate.SafePath(wt, rel, false)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, sdk.NewError(sdk.ErrCodeNotFound, err.Error(), nil)
	}
	if err != nil {
		return nil, err
	}
	return formatReadResult(rel, data, offsetLine, limitLines), nil
}

// FSGrepMain searches the repository base ref using git grep.
func FSGrepMain(root, defaultBranch, pattern, rel string) (map[string]any, error) {
	args := []string{"grep", "-nI", "-E", "-e", pattern, lwstate.BaseRef(root, defaultBranch)}
	if rel != "" {
		parts, err := lwstate.Parts(rel)
		if err != nil {
			return nil, err
		}
		args = append(args, "--", strings.Join(parts, "/"))
	}
	proc, err := lwstate.Git(root, false, args...)
	if err != nil {
		return nil, err
	}
	if proc.ExitCode > 1 {
		return nil, errors.New(firstNonEmpty(strings.TrimSpace(proc.Stderr), "grep error"))
	}
	matches := []map[string]any{}
	for _, ln := range strings.Split(strings.TrimSuffix(proc.Stdout, "\n"), "\n") {
		if parts := strings.SplitN(ln, ":", 4); len(parts) == 4 && lwstate.NotBlocked(parts[1]) {
			num, _ := strconv.Atoi(parts[2])
			matches = append(matches, map[string]any{"path": parts[1], "line": num, "text": parts[3]})
		}
	}
	return map[string]any{"ok": true, "matches": matches[:min(len(matches), 200)], "truncated": len(matches) > 200}, nil
}

// FSGrepWorktree searches non-binary files in an active worktree.
func FSGrepWorktree(wt, pattern, rel string) (map[string]any, error) {
	rx, err := regexp.Compile(pattern)
	if err != nil {
		return nil, sdk.InvalidError(err.Error(), nil)
	}
	var cands []string
	if rel != "" {
		sp, err := lwstate.SafePath(wt, rel, false)
		if err != nil {
			return nil, err
		}
		cands = []string{sp}
	} else {
		ls, err := lwstate.LSFiles(wt)
		if err != nil {
			return nil, err
		}
		for _, r := range ls {
			if lwstate.NotBlocked(r) {
				cands = append(cands, filepath.Join(wt, r))
			}
		}
	}
	matches := []map[string]any{}
	for _, fp := range cands {
		fi, err := os.Stat(fp)
		if err != nil || !fi.Mode().IsRegular() || lwstate.IsPathLink(fp) {
			continue
		}
		raw, err := os.ReadFile(fp)
		if err != nil || bytes.IndexByte(raw[:min(len(raw), 8000)], 0) >= 0 {
			continue
		}
		rp, _ := filepath.Rel(wt, fp)
		rp = filepath.ToSlash(rp)
		for i, line := range strings.Split(strings.ReplaceAll(strings.TrimSuffix(string(raw), "\n"), "\r\n", "\n"), "\n") {
			if rx.MatchString(line) {
				matches = append(matches, map[string]any{"path": rp, "line": i + 1, "text": line})
			}
		}
	}
	return map[string]any{"ok": true, "matches": matches[:min(len(matches), 200)], "truncated": len(matches) > 200}, nil
}

func filterGlob(raw []string, pattern string) map[string]any {
	matched := []string{}
	for _, p := range raw {
		if lwstate.NotBlocked(p) && lwstate.MatchGlob(p, pattern) {
			matched = append(matched, p)
		}
	}
	return map[string]any{"ok": true, "paths": matched[:min(len(matched), 500)], "truncated": len(matched) > 500}
}

// FSGlobMain lists files matching pattern in the repository base ref.
func FSGlobMain(root, defaultBranch, pattern string) (map[string]any, error) {
	res, err := lwstate.Git(root, true, "ls-tree", "-r", "--name-only", lwstate.BaseRef(root, defaultBranch))
	if err != nil {
		return nil, err
	}
	var raw []string
	if res.Stdout != "" {
		raw = strings.Split(strings.TrimSuffix(res.Stdout, "\n"), "\n")
	}
	return filterGlob(raw, pattern), nil
}

// FSGlobWorktree lists files matching pattern in an active worktree.
func FSGlobWorktree(wt, pattern string) (map[string]any, error) {
	raw, err := lwstate.LSFiles(wt)
	if err != nil {
		return nil, err
	}
	return filterGlob(raw, pattern), nil
}

// FSDiffWorktree returns the unified diff of an active worktree against baseRef.
func FSDiffWorktree(root, wt, baseRef, defaultBranch string) (map[string]any, error) {
	targetRef := firstNonEmpty(baseRef, lwstate.BaseRef(root, defaultBranch))
	res, err := lwstate.Git(wt, true, "diff", "-M", targetRef)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "diff": res.Stdout, "truncated": false}, nil
}

// FSWriteWorktree atomically writes content to a safe path inside wt with optional CAS check.
func FSWriteWorktree(wt, rel, content, expectedSHA256 string) (map[string]any, error) {
	target, err := lwstate.SafePath(wt, rel, false)
	if err != nil {
		return nil, err
	}
	if _, _, err := lwstate.CASCheck(target, expectedSHA256); err != nil {
		return nil, err
	}
	raw := []byte(content)
	if err := lwstate.AtomicWriteBytes(target, raw); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "path": rel, "sha256": lwstate.SHA256Bytes(raw), "bytes": len(raw)}, nil
}

// FSEditWorktree applies exact string replacements to a safe path inside wt with optional CAS check.
func FSEditWorktree(wt, rel string, edits []map[string]any, expectedSHA256 string) (map[string]any, error) {
	if len(edits) == 0 {
		return nil, sdk.InvalidError("empty edits", nil)
	}
	target, err := lwstate.SafePath(wt, rel, false)
	if err != nil {
		return nil, err
	}
	cur, exists, err := lwstate.CASCheck(target, expectedSHA256)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, sdk.NewError(sdk.ErrCodeNotFound, rel, nil)
	}
	txt, total := string(cur), 0
	for _, edit := range edits {
		oldStr, newStr, repAll := lwstate.NormalizeEdit(edit)
		cnt := strings.Count(txt, oldStr)
		if oldStr == "" || cnt == 0 || (cnt > 1 && !repAll) {
			return nil, fmt.Errorf("edit count=%d", cnt)
		}
		if repAll {
			txt, total = strings.ReplaceAll(txt, oldStr, newStr), total+cnt
		} else {
			txt, total = strings.Replace(txt, oldStr, newStr, 1), total+1
		}
	}
	raw := []byte(txt)
	if err := lwstate.AtomicWriteBytes(target, raw); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "path": rel, "sha256": lwstate.SHA256Bytes(raw), "replacements": total}, nil
}

// CommitLog returns commits from baseRef..HEAD (or HEAD when baseRef is nil).
func CommitLog(cwd string, baseRef *string) (map[string]any, error) {
	rev := "HEAD"
	if baseRef != nil {
		b, err := lwstate.ValidateGitArg(*baseRef, "base_ref")
		if err != nil {
			return nil, err
		}
		rev = b + "..HEAD"
	}
	res, err := lwstate.Git(cwd, true, "log", "--reverse", "--format=%x1e%H%x1f%P%x1f%B", rev, "--")
	if err != nil {
		return nil, err
	}
	return map[string]any{"commits": lwstate.ParseCommitLog(res.Stdout)}, nil
}

// CompareCommits returns parsed unified diff entries between baseOID and headOID.
func CompareCommits(cwd, baseOID, headOID string) (map[string]any, error) {
	b, err := lwstate.ValidateGitArg(baseOID, "base_oid")
	if err != nil {
		return nil, err
	}
	h, err := lwstate.ValidateGitArg(headOID, "head_oid")
	if err != nil {
		return nil, err
	}
	res, err := lwstate.Git(cwd, true, "diff", "-M", "--no-color", "--no-ext-diff", b, h, "--")
	if err != nil {
		return nil, err
	}
	return map[string]any{"files": lwstate.ParseUnifiedDiff(res.Stdout)}, nil
}

// Fetch runs git fetch for remote (default origin) and ref.
func Fetch(cwd string, remote *string, ref string) (map[string]any, error) {
	rem := "origin"
	if remote != nil {
		var err error
		if rem, err = lwstate.ValidateGitArg(*remote, "remote"); err != nil {
			return nil, err
		}
	}
	r, err := lwstate.ValidateGitArg(ref, "ref")
	if err != nil {
		return nil, err
	}
	if _, err := lwstate.Git(cwd, true, "fetch", "--", rem, r); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// Checkout checks out or creates a branch inside cwd.
func Checkout(cwd, branch string, startPoint *string, create bool) (map[string]any, error) {
	br, err := lwstate.ValidateGitArg(branch, "branch")
	if err != nil {
		return nil, err
	}
	args := []string{"checkout"}
	if create {
		args = append(args, "-B")
	}
	args = append(args, br)
	if startPoint != nil {
		sp, err := lwstate.ValidateGitArg(*startPoint, "start_point")
		if err != nil {
			return nil, err
		}
		args = append(args, sp)
	}
	if _, err := lwstate.Git(cwd, true, args...); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "branch": br}, nil
}

// IsAncestor checks whether ancestorRef is an ancestor of descendantRef (default HEAD).
func IsAncestor(cwd, ancestorRef string, descendantRef *string) (map[string]any, error) {
	anc, err := lwstate.ValidateGitArg(ancestorRef, "ancestor_ref")
	if err != nil {
		return nil, err
	}
	desc := "HEAD"
	if descendantRef != nil {
		if desc, err = lwstate.ValidateGitArg(*descendantRef, "descendant_ref"); err != nil {
			return nil, err
		}
	}
	res, err := lwstate.Git(cwd, false, "merge-base", "--is-ancestor", anc, desc)
	if err != nil {
		return nil, err
	}
	if res.ExitCode == 0 || res.ExitCode == 1 {
		return map[string]any{"is_ancestor": res.ExitCode == 0}, nil
	}
	return nil, errors.New(firstNonEmpty(strings.TrimSpace(res.Stderr), strings.TrimSpace(res.Stdout), "git merge-base failed"))
}

// Rebase runs git rebase onto ontoRef and returns its exit code and output.
func Rebase(cwd, ontoRef string) (map[string]any, error) {
	onto, err := lwstate.ValidateGitArg(ontoRef, "onto_ref")
	if err != nil {
		return nil, err
	}
	res, err := lwstate.Git(cwd, false, "rebase", onto)
	if err != nil {
		return nil, err
	}
	return map[string]any{"exit_code": res.ExitCode, "stdout": res.Stdout, "stderr": res.Stderr}, nil
}

// Push runs git push for remote (default origin) and branch.
func Push(cwd string, remote *string, branch string, forceWithLease bool) (map[string]any, error) {
	rem := "origin"
	if remote != nil {
		var err error
		if rem, err = lwstate.ValidateGitArg(*remote, "remote"); err != nil {
			return nil, err
		}
	}
	br, err := lwstate.ValidateGitArg(branch, "branch")
	if err != nil {
		return nil, err
	}
	args := []string{"push"}
	if forceWithLease {
		args = append(args, "--force-with-lease")
	}
	if _, err := lwstate.Git(cwd, true, append(args, "--", rem, br)...); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}
