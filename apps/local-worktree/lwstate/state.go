// Package lwstate provides atomic state storage, safe worktree paths, and git helpers for local-worktree.
package lwstate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

// SHA40Re matches a 40-character hexadecimal Git commit SHA.
var SHA40Re = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

var (
	blockedTop       = map[string]bool{".git": true, ".delivery-gate": true}
	badPrefixRe      = regexp.MustCompile(`(?i)^(?://wsl(?:\.localhost|\$)|/mnt/[a-zA-Z]/)`)
	safeSlugRe       = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	dotSlashPrefixRe = regexp.MustCompile(`^(?:\./)+`)
	hunkRe           = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	gitHdrRe         = regexp.MustCompile(`^diff --git ("(?:[^"\\]|\\.)*"|a/.+?) ("(?:[^"\\]|\\.)*"|b/.+)$`)
	gitEscRe         = regexp.MustCompile(`\\([0-7]{3}|[abfnrtv"\\])`)
	globTokRe        = regexp.MustCompile(`\*\*/|\*\*|\*|\?|.`)
	gitEscMap        = map[byte]byte{'a': '\a', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', 'v': '\v', '\\': '\\', '"': '"'}
	globTokMap       = map[string]string{"**/": "(?:.+/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
	globCache        sync.Map
)

func permErr(msg string) error { return sdk.NewError(sdk.ErrCodePermissionDenied, msg, nil) }
func strAny(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
func atoi1(s string) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return 1
}

// --- Hashing, slug, and path helpers ---

func SHA256Bytes(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func SHA256Str(text string) string {
	if text == "" {
		return ""
	}
	return SHA256Bytes([]byte(text))
}
func IsPathLink(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}
func Slug(value string) (string, error) {
	if c := strings.Trim(strings.ReplaceAll(safeSlugRe.ReplaceAllString(strings.TrimSpace(value), "__"), "..", "_"), "._"); c != "" {
		return c, nil
	}
	return "", sdk.InvalidError(fmt.Sprintf("bad key: %q", value), nil)
}
func NormPath(p string) string {
	return strings.TrimLeft(dotSlashPrefixRe.ReplaceAllString(strings.TrimSpace(strings.ReplaceAll(p, `\`, "/")), ""), "/")
}
func NormLower(p string) string {
	return strings.ToLower(strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/"))
}
func NotBlocked(p string) bool { return p != "" && !blockedTop[strings.SplitN(p, "/", 2)[0]] }
func IsMainWS(workspaceID string) bool {
	return workspaceID == "@main" || workspaceID == "main" || workspaceID == ""
}
func CleanRawRoot(raw string) (string, error) {
	norm := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	if norm == "" || badPrefixRe.MatchString(norm) || slices.Contains(strings.Split(norm, "/"), "..") {
		return "", sdk.InvalidError(fmt.Sprintf("disallowed path: %q", raw), nil)
	}
	return norm, nil
}
func Parts(rel string) ([]string, error) {
	raw := strings.Split(strings.ReplaceAll(strings.TrimSpace(rel), `\`, "/"), "/")
	if strings.HasPrefix(strings.TrimLeft(rel, " \t\r\n"), "/") || slices.Contains(raw, "..") {
		return nil, permErr(fmt.Sprintf("blocked path: %q", rel))
	}
	var ps []string
	for _, p := range raw {
		if p != "" && p != "." {
			ps = append(ps, p)
		}
	}
	if len(ps) == 0 || blockedTop[ps[0]] {
		return nil, permErr(fmt.Sprintf("blocked path: %q", rel))
	}
	return ps, nil
}
// RealPathBestEffort resolves symlinks for the deepest existing ancestor of p.
func RealPathBestEffort(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	for cur, tail := abs, []string{}; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(tail)
			return filepath.Clean(filepath.Join(append([]string{resolved}, tail...)...)), nil
		}
		if parent := filepath.Dir(cur); parent == cur {
			return filepath.Clean(abs), nil
		} else {
			tail, cur = append(tail, filepath.Base(cur)), parent
		}
	}
}
func SafePath(base, rel string, allowDir bool) (string, error) {
	ps, err := Parts(rel)
	if err != nil {
		return "", err
	}
	baseReal, err := RealPathBestEffort(base)
	if err != nil {
		return "", err
	}
	cur := base
	for _, part := range ps {
		if cur = filepath.Join(cur, part); IsPathLink(cur) {
			return "", permErr(fmt.Sprintf("symlink disallowed: %s", cur))
		}
	}
	targetReal, err := RealPathBestEffort(cur)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		baseReal, targetReal = strings.ToLower(baseReal), strings.ToLower(targetReal)
	}
	if !strings.HasPrefix(targetReal, baseReal+string(filepath.Separator)) && !(allowDir && targetReal == baseReal) {
		return "", permErr(fmt.Sprintf("path escapes worktree: %q", rel))
	}
	return cur, nil
}
func CASCheck(target, expectedSHA256 string) ([]byte, bool, error) {
	var cur []byte
	var exists bool
	if fi, err := os.Stat(target); err == nil && fi.Mode().IsRegular() {
		if cur, err = os.ReadFile(target); err != nil {
			return nil, false, err
		}
		exists = true
	}
	if expectedSHA256 != "" && (!exists || SHA256Bytes(cur) != strings.ToLower(expectedSHA256)) {
		return nil, exists, errors.New("CAS mismatch")
	}
	return cur, exists, nil
}
func atomicWrite(p string, data []byte, dirMode, fileMode os.FileMode, prefix string, fsync bool) error {
	parent := filepath.Dir(p)
	if err := os.MkdirAll(parent, dirMode); err != nil {
		return err
	}
	f, err := os.CreateTemp(parent, prefix)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Chmod(fileMode)
	_, wErr := f.Write(data)
	var sErr error
	if fsync {
		sErr = f.Sync()
	}
	if err := errors.Join(wErr, sErr, f.Close()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
func AtomicWriteBytes(p string, data []byte) error {
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(p); err == nil {
		mode = fi.Mode().Perm()
	}
	return atomicWrite(p, data, 0o755, mode, ".wt-*", false)
}
func NormalizeEdit(edit map[string]any) (string, string, bool) {
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := edit[k]; ok {
				return strAny(v)
			}
		}
		return ""
	}
	repAll, _ := edit["replace_all"].(bool)
	return pick("old_string", "old", "target"), pick("new_string", "new", "replacement"), repAll
}
func ExpandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"), `\`))
		}
	}
	return p
}
func DefaultStateDir(env map[string]string) string {
	if v := firstNonEmpty(env["state_dir"], os.Getenv("PR_GATE_STATE_DIR")); v != "" {
		return ExpandUser(v)
	}
	if h := firstNonEmpty(env["home_dir"], os.Getenv("DELIVERY_GATE_HOME")); h != "" {
		return filepath.Join(ExpandUser(h), "state")
	}
	uh, _ := os.UserHomeDir()
	return filepath.Join(uh, ".delivery-gate", "state")
}

// --- Atomic 0600 JSON lease, breaker, and receipt storage ---

// LocalState stores and reads 0600 atomic JSON leases, circuit breakers, and gate receipts.
type LocalState struct {
	StateDir, LocalLeasesDir, WorktreesDir, ReceiptsDir, BreakersDir string
}

func NewLocalState(stateDir string) *LocalState {
	return &LocalState{stateDir, filepath.Join(stateDir, "local-leases"), filepath.Join(stateDir, "worktrees"), filepath.Join(stateDir, "gate-receipts"), filepath.Join(stateDir, "circuit-breakers")}
}
func (s *LocalState) noLinks(paths ...string) error {
	for _, p := range paths {
		if IsPathLink(p) {
			return permErr(fmt.Sprintf("symlink disallowed: %s", p))
		}
	}
	return nil
}
func (s *LocalState) LocalLeasePath(workspaceID string) (string, error) {
	if sl, err := Slug(workspaceID); err != nil {
		return "", err
	} else {
		return filepath.Join(s.LocalLeasesDir, sl+".json"), nil
	}
}
func (s *LocalState) WorktreePath(repoKey, workspaceID string) (string, error) {
	rs, e1 := Slug(repoKey)
	ws, e2 := Slug(workspaceID)
	if err := errors.Join(e1, e2); err != nil {
		return "", err
	}
	return filepath.Join(s.WorktreesDir, rs, ws), nil
}
func (s *LocalState) ReadJSON(p string) (map[string]any, error) {
	if err := s.noLinks(s.StateDir, filepath.Dir(p), p); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(p); errors.Is(err, os.ErrNotExist) || (err == nil && !fi.Mode().IsRegular()) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil, sdk.InvalidError(fmt.Sprintf("corrupt state JSON: %s", p), nil)
	}
	return out, nil
}
func (s *LocalState) WriteJSON(p string, payload map[string]any) (string, error) {
	parent := filepath.Dir(p)
	if err := s.noLinks(s.StateDir, parent, p); err != nil {
		return "", err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(parent, 0o700)
	if err := s.noLinks(parent, p); err != nil {
		return "", err
	}
	return p, atomicWrite(p, append(raw, '\n'), 0o700, 0o600, ".t-*", true)
}
func (s *LocalState) ReadLocalLease(workspaceID string) (map[string]any, error) {
	if p, err := s.LocalLeasePath(workspaceID); err != nil {
		return nil, err
	} else {
		return s.ReadJSON(p)
	}
}
func (s *LocalState) SaveLocalLease(workspaceID string, data map[string]any) (string, error) {
	if p, err := s.LocalLeasePath(workspaceID); err != nil {
		return "", err
	} else {
		return s.WriteJSON(p, data)
	}
}
func (s *LocalState) DeleteLocalLease(workspaceID string) (bool, error) {
	p, err := s.LocalLeasePath(workspaceID)
	if err != nil {
		return false, err
	}
	if err := s.noLinks(s.StateDir, filepath.Dir(p), p); err != nil {
		return false, err
	}
	if err := os.Remove(p); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else {
		return err == nil, err
	}
}
func (s *LocalState) FindCircuitBreaker(repo, branch, workspaceID string) (map[string]any, error) {
	if fi, err := os.Stat(s.BreakersDir); err != nil || !fi.IsDir() {
		return nil, nil
	}
	if err := s.noLinks(s.StateDir, s.BreakersDir); err != nil {
		return nil, err
	}
	matches, _ := filepath.Glob(filepath.Join(s.BreakersDir, "*.json"))
	sort.Strings(matches)
	for _, p := range matches {
		rec, err := s.ReadJSON(p)
		if err != nil {
			return nil, err
		}
		if rec != nil && (repo == "" || strAny(rec["repo"]) == repo) && ((branch != "" && strAny(rec["branch"]) == branch) || (workspaceID != "" && strAny(rec["workspace_id"]) == workspaceID)) {
			return rec, nil
		}
	}
	return nil, nil
}
func (s *LocalState) HasValidReceipt(repo, branch, headSHA, holderSessionSHA256 string) (bool, error) {
	if repo == "" || !SHA40Re.MatchString(headSHA) {
		return false, nil
	}
	sh := strings.ToLower(headSHA)
	if branch != "" {
		if st, err := s.ReadJSON(filepath.Join(s.ReceiptsDir, "staging-"+SHA256Str(repo+"\n"+branch)+".json")); err != nil || st != nil {
			return st != nil && strings.ToLower(strAny(st["latest_verified_tip"])) == sh, err
		}
	}
	rec, err := s.ReadJSON(filepath.Join(s.ReceiptsDir, SHA256Str(repo+"\n"+headSHA)+".json"))
	if err != nil || rec == nil {
		return false, err
	}
	allow, _ := rec["allow_release"].(bool)
	st, ov := strAny(rec["status"]), strAny(rec["override_session_sha256"])
	return allow && strAny(rec["repo"]) == repo && strings.ToLower(strAny(rec["head_sha"])) == sh &&
		(st == "MERGED" || st == "READY_NO_MERGE" || st == "NEEDS_OWNER") && (ov == "" || ov == holderSessionSHA256), nil
}
func LeaseDict(workspaceID, projectRoot, holder, sessionSHA256, branch, state string, worktreePath *string) map[string]any {
	var wt any
	if worktreePath != nil {
		wt = *worktreePath
	}
	return map[string]any{"workspace_id": workspaceID, "project_root": projectRoot, "holder": holder, "session_sha256": sessionSHA256, "branch": branch, "state": state, "worktree_path": wt}
}

// --- Git subprocess, diff, commit-log, and glob helpers ---

// ProcResult holds the exit code and captured stdout/stderr of a subprocess.
type ProcResult struct {
	ExitCode                 int
	Stdout, Stderr           string
	StdoutBytes, StderrBytes []byte
}

func ValidateGitArg(val, name string) (string, error) {
	if val == "" || strings.HasPrefix(val, "-") || strings.ContainsFunc(val, func(r rune) bool { return r == 0 || unicode.IsSpace(r) || r < 32 || r == 127 }) {
		return "", sdk.InvalidError(fmt.Sprintf("invalid %s", name), nil)
	}
	return val, nil
}
func RunProc(cmd []string, cwd string, timeout time.Duration) (ProcResult, error) {
	if len(cmd) == 0 {
		return ProcResult{}, sdk.InvalidError("command must be non-empty", nil)
	}
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	c.Dir = cwd
	var outBuf, errBuf bytes.Buffer
	c.Stdout, c.Stderr = &outBuf, &errBuf
	err := c.Run()
	res := ProcResult{StdoutBytes: outBuf.Bytes(), StderrBytes: errBuf.Bytes(), Stdout: outBuf.String(), Stderr: errBuf.String()}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	}
	return res, err
}
func Git(cwd string, check bool, args ...string) (ProcResult, error) {
	res, err := RunProc(append([]string{"git", "-C", cwd}, args...), "", 0)
	if err != nil || !check || res.ExitCode == 0 {
		return res, err
	}
	return res, errors.New(firstNonEmpty(strings.TrimSpace(res.Stderr), strings.TrimSpace(res.Stdout), "git error"))
}
func Branch(wt string) string {
	if res, err := Git(wt, false, "symbolic-ref", "--short", "HEAD"); err == nil && res.ExitCode == 0 {
		return strings.TrimSpace(res.Stdout)
	}
	return ""
}
func IsAncestor(repo, anc, desc string) bool {
	res, err := Git(repo, false, "merge-base", "--is-ancestor", anc, desc)
	return err == nil && res.ExitCode == 0
}
func LSFiles(wt string) ([]string, error) {
	res, err := Git(wt, true, "ls-files", "-co", "--exclude-standard")
	if err != nil || res.Stdout == "" {
		return []string{}, err
	}
	return strings.Split(strings.ReplaceAll(strings.TrimSuffix(res.Stdout, "\n"), "\r\n", "\n"), "\n"), nil
}
func BaseRef(repo, defaultBranch string) string {
	for _, cand := range []string{"origin/" + defaultBranch, defaultBranch, "HEAD"} {
		if res, err := Git(repo, false, "rev-parse", "--verify", "--quiet", cand); err == nil && res.ExitCode == 0 {
			return cand
		}
	}
	return defaultBranch
}
func UnquoteGitPath(raw string, stripAB bool) string {
	text, _, _ := strings.Cut(strings.TrimSpace(raw), "\t")
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		text = string(gitEscRe.ReplaceAllFunc([]byte(text[1:len(text)-1]), func(m []byte) []byte {
			if len(m) == 4 {
				v, _ := strconv.ParseUint(string(m[1:]), 8, 8)
				return []byte{byte(v)}
			}
			return []byte{gitEscMap[m[1]]}
		}))
	}
	if stripAB && (strings.HasPrefix(text, "a/") || strings.HasPrefix(text, "b/")) {
		return text[2:]
	}
	return text
}
func ParseCommitLog(stdout string) []map[string]any {
	commits := []map[string]any{}
	for _, rec := range strings.Split(stdout, "\x1e") {
		if parts := strings.SplitN(rec, "\x1f", 3); len(parts) == 3 {
			if sha := strings.TrimSpace(parts[0]); sha != "" {
				commits = append(commits, map[string]any{"sha": sha, "message": strings.TrimRight(parts[2], "\r\n"), "parents": append([]string{}, strings.Fields(parts[1])...)})
			}
		}
	}
	return commits
}

type diffFile struct {
	ho, hn, oldP, newP, prev, st string
	add, del, addedBytes         int
	lines                        []string
}

func ParseUnifiedDiff(diffText string) []map[string]any {
	files := []map[string]any{}
	if diffText == "" {
		return files
	}
	var cur *diffFile
	inHunk, oldRem, newRem := false, 0, 0
	push := func(ho, hn string) *diffFile {
		if cur != nil {
			if p := firstNonEmpty(cur.newP, cur.oldP, cur.hn, cur.ho); p != "" {
				var prev any
				if cur.prev != "" {
					prev = NormPath(cur.prev)
				}
				files = append(files, map[string]any{"path": NormPath(p), "additions": cur.add, "deletions": cur.del, "added_bytes": cur.addedBytes, "status": cur.st, "previous_path": prev, "patch": strings.Join(cur.lines, "\n")})
			}
		}
		inHunk, oldRem, newRem, cur = false, 0, 0, &diffFile{ho: ho, hn: hn, st: "modified"}
		return cur
	}
	for _, line := range strings.Split(strings.TrimSuffix(diffText, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			var ho, hn string
			if m := gitHdrRe.FindStringSubmatch(line); m != nil {
				ho, hn = UnquoteGitPath(m[1], true), UnquoteGitPath(m[2], true)
			}
			cur = push(ho, hn)
		case strings.HasPrefix(line, "@@ ") && cur != nil:
			oldRem, newRem, inHunk = 1, 1, true
			if hm := hunkRe.FindStringSubmatch(line); hm != nil {
				oldRem, newRem = atoi1(hm[2]), atoi1(hm[4])
			}
		case inHunk && cur != nil:
			if strings.HasPrefix(line, "+") {
				cur.add, cur.addedBytes, newRem = cur.add+1, cur.addedBytes+len(line)-1, newRem-1
			} else if strings.HasPrefix(line, "-") {
				cur.del, oldRem = cur.del+1, oldRem-1
			} else if strings.HasPrefix(line, " ") || line == "" {
				oldRem, newRem = oldRem-1, newRem-1
			}
			inHunk = oldRem > 0 || newRem > 0
		case strings.HasPrefix(line, "--- "):
			if cur == nil || slices.ContainsFunc(cur.lines, func(l string) bool { return strings.HasPrefix(l, "@@ ") || strings.HasPrefix(l, "--- ") }) {
				cur = push("", "")
			}
			if raw := strings.TrimSpace(line[4:]); !strings.HasPrefix(raw, "/dev/null") {
				cur.oldP = UnquoteGitPath(raw, true)
			}
		case cur != nil:
			if strings.HasPrefix(line, "+++ ") {
				if raw := strings.TrimSpace(line[4:]); strings.HasPrefix(raw, "/dev/null") {
					cur.st = "removed"
				} else {
					cur.newP = UnquoteGitPath(raw, true)
				}
			} else if strings.HasPrefix(line, "new file mode ") {
				cur.st = "added"
			} else if strings.HasPrefix(line, "deleted file mode ") {
				cur.st = "removed"
			} else if parts := strings.SplitN(line, " ", 3); len(parts) == 3 && (parts[0] == "rename" || parts[0] == "copy") && (parts[1] == "from" || parts[1] == "to") {
				cur.st = map[string]string{"rename": "renamed", "copy": "copied"}[parts[0]]
				if parts[1] == "from" {
					cur.prev = UnquoteGitPath(parts[2], false)
				} else {
					cur.newP = UnquoteGitPath(parts[2], false)
				}
			}
		}
		if cur != nil {
			cur.lines = append(cur.lines, line)
		}
	}
	push("", "")
	return files
}
func MatchGlob(p, pattern string) bool {
	norm, pat := NormPath(p), NormPath(pattern)
	target := norm
	if !strings.Contains(pat, "/") {
		if idx := strings.LastIndexByte(norm, '/'); idx >= 0 {
			target = norm[idx+1:]
		}
	}
	rx, ok := globCache.Load(pat)
	if !ok {
		rx = regexp.MustCompile("^" + globTokRe.ReplaceAllStringFunc(pat, func(s string) string { return firstNonEmpty(globTokMap[s], regexp.QuoteMeta(s)) }) + "$")
		globCache.Store(pat, rx)
	}
	return rx.(*regexp.Regexp).MatchString(target)
}
