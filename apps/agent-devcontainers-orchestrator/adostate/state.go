// Package adostate provides diff parsing, receipt verification, lease normalization, and validation helpers for agent-devcontainers-orchestrator.
package adostate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

const (
	MaxDCFiles    = 256
	MaxDCBytes    = 1 << 20
	DCMissingHint = "Add .devcontainer/devcontainer.json (or run 'init'), or pass config_source='local', inline_json, or devcontainer_files."
)

var (
	SHA40Re    = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	hex64Re    = regexp.MustCompile(`\b[0-9a-fA-F]{64}\b`)
	leaseTokRe = regexp.MustCompile(`(?i)(["']?lease_token["']?\s*[:=]\s*["']?)([0-9a-fA-F]{64}|[^\s"',}]+)(["']?)`)
	winDriveRe = regexp.MustCompile(`^[a-zA-Z]:`)
	hunkRe     = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	gitHdrRe   = regexp.MustCompile(`^diff --git ("(?:[^"\\]|\\.)*"|a/.+?) ("(?:[^"\\]|\\.)*"|b/.+)$`)
	stateMap   = map[string]string{
		"active": "active", "creating": "active", "parked": "parked",
		"releasing": "released", "evicting": "released", "removed": "released", "failed": "released",
	}
)

func strVal(v any) string { s, _ := v.(string); return s }
func boolVal(v any) bool  { b, _ := v.(bool); return b }
func toSlice(v any) []any { s, _ := v.([]any); return s }
func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
func parseOrOne(s string) int {
	if s == "" {
		return 1
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return 1
}

// SHA256Hex returns the lowercase SHA-256 hex digest of s, or "" when s is empty.
func SHA256Hex(s string) string {
	if s == "" {
		return ""
	}
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// Redact removes lease_token values and 64-hex secrets from s.
func Redact(s string) string {
	return hex64Re.ReplaceAllString(leaseTokRe.ReplaceAllString(s, "${1}[REDACTED]${3}"), "[REDACTED]")
}

// MapState normalizes orchestrator slot states to active/parked/released.
func MapState(s string) string {
	if v, ok := stateMap[strings.ToLower(s)]; ok {
		return v
	}
	return "active"
}

// SlotMatch reports whether sid matches the requested workspace_id filter.
func SlotMatch(sid, wid string) bool {
	return wid == "" || sid == wid || strings.HasSuffix(sid, "-"+wid) || strings.Contains(sid, "-"+wid+"-")
}

// ValidateGitArg rejects empty, leading-dash, whitespace, or control-character git refs.
func ValidateGitArg(val, name string) error {
	if val == "" || strings.HasPrefix(val, "-") || strings.ContainsAny(val, " \t\r\n\x00") {
		return sdk.ErrInvalid("invalid "+name)
	}
	return nil
}

// FormatEngineError extracts an error code and redacted user-facing message with hints.
func FormatEngineError(e map[string]any) (string, string) {
	code := strings.TrimSpace(strVal(e["code"]))
	msg := strings.TrimSpace(strVal(e["message"]))
	key := strings.TrimSpace(strVal(e["key"]))
	hint := strings.TrimSpace(strVal(e["hint"]))
	if code == "ERR_RAM_LOCKED" && !strings.Contains(hint, "auth-unlock") {
		hint = fmt.Sprintf("Run 'devcontainer-orchestrator auth-unlock --key %s'.", firstNonEmpty(key, "<key>"))
	} else if code == "ERR_DEVCONTAINER_MISSING" && hint == "" {
		hint = DCMissingHint
	}
	head := firstNonEmpty(code, msg, "orchestrator error")
	if code != "" && msg != "" {
		head = code + ": " + msg
	}
	if hint != "" {
		head += " Hint: " + hint
	}
	return code, Redact(head)
}

// EnrichErrorText redacts secrets and appends recovery hints for known error codes.
func EnrichErrorText(msg string) string {
	out := Redact(strings.TrimSpace(msg))
	if strings.Contains(out, "ERR_RAM_LOCKED") && !strings.Contains(out, "auth-unlock") {
		return out + " Hint: Run 'devcontainer-orchestrator auth-unlock --key <key>'."
	}
	if strings.Contains(out, "ERR_DEVCONTAINER_MISSING") && !strings.Contains(out, "Hint:") {
		return out + " Hint: " + DCMissingHint
	}
	return out
}

// MapEngineError maps engine error codes to structured sdk.Error values.
func MapEngineError(code, msg string) error {
	if code == "ERR_READONLY_REPO" || code == "ERR_PATH_ESCAPE" || strings.Contains(msg, "ERR_READONLY_REPO") || strings.Contains(msg, "ERR_PATH_ESCAPE") {
		return sdk.NewError(sdk.ErrCodePermissionDenied, msg, nil)
	}
	return sdk.ErrBlockedInfra(msg)
}

// ValidateDCFiles validates devcontainer_files count, byte budget, paths, and secret rules.
func ValidateDCFiles(raw any) (map[string]string, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, sdk.ErrInvalid("devcontainer_files must be an object")
	}
	if len(m) > MaxDCFiles {
		return nil, sdk.ErrInvalid("devcontainer_files exceeds file limit")
	}
	out := make(map[string]string, len(m))
	seen := make(map[string]bool, len(m))
	total := 0
	for k, v := range m {
		s, ok := v.(string)
		if !ok || strings.ContainsRune(k, 0) {
			return nil, sdk.ErrInvalid("bad devcontainer_files entry")
		}
		total += len(k) + len(s)
		if total > MaxDCBytes {
			return nil, sdk.ErrInvalid("devcontainer_files exceeds 1 MiB")
		}
		rawNorm := strings.ReplaceAll(strings.TrimSpace(k), "\\", "/")
		cleaned := path.Clean(rawNorm)
		if rawNorm == "" || strings.HasPrefix(rawNorm, "/") || winDriveRe.MatchString(rawNorm) || strings.HasSuffix(rawNorm, "/") ||
			cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") ||
			slices.Contains(strings.Split(rawNorm, "/"), "..") || slices.Contains(strings.Split(strings.ToLower(cleaned), "/"), ".git") {
			return nil, sdk.ErrInvalid("unsafe devcontainer_files path: "+k)
		}
		base := strings.TrimRight(strings.ToLower(path.Base(cleaned)), ".")
		if base == ".env" || strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".env") || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") {
			return nil, sdk.ErrInvalid("forbidden secret file in devcontainer_files: "+k)
		}
		low := strings.ToLower(cleaned)
		if seen[low] {
			return nil, sdk.ErrInvalid("duplicate devcontainer_files path: "+k)
		}
		seen[low] = true
		out[cleaned] = s
	}
	return out, nil
}

func isSymlink(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// FindCircuitBreaker locates an active circuit breaker record matching repo and workspace or branch.
func FindCircuitBreaker(sd, repo, wid, branch string) map[string]any {
	if sd == "" || isSymlink(sd) {
		return nil
	}
	bd := filepath.Join(sd, "circuit-breakers")
	if isSymlink(bd) {
		return nil
	}
	entries, err := os.ReadDir(bd)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		fp := filepath.Join(bd, e.Name())
		if isSymlink(fp) {
			continue
		}
		b, err := os.ReadFile(fp)
		var rec map[string]any
		if err != nil || json.Unmarshal(b, &rec) != nil || (repo != "" && strVal(rec["repo"]) != repo) {
			continue
		}
		if (wid != "" && strVal(rec["workspace_id"]) == wid) || (branch != "" && strVal(rec["branch"]) == branch) {
			return rec
		}
	}
	return nil
}

// HasValidReceipt reports whether a valid non-symlink gate receipt authorizes release.
func HasValidReceipt(sd, repo, branch, headSHA, holderSHA string) bool {
	if sd == "" || repo == "" || !SHA40Re.MatchString(headSHA) || isSymlink(sd) {
		return false
	}
	rdir := filepath.Join(sd, "gate-receipts")
	if isSymlink(rdir) {
		return false
	}
	sh := strings.ToLower(headSHA)
	readRec := func(name string) map[string]any {
		fp := filepath.Join(rdir, name)
		if isSymlink(fp) {
			return nil
		}
		b, err := os.ReadFile(fp)
		var m map[string]any
		if err != nil || json.Unmarshal(b, &m) != nil {
			return nil
		}
		return m
	}
	if branch != "" {
		if st := readRec("staging-" + SHA256Hex(repo+"\n"+branch) + ".json"); st != nil {
			return strings.ToLower(strVal(st["latest_verified_tip"])) == sh
		}
	}
	rec := readRec(SHA256Hex(repo+"\n"+headSHA) + ".json")
	if rec == nil && headSHA != sh {
		rec = readRec(SHA256Hex(repo+"\n"+sh) + ".json")
	}
	if rec == nil || !boolVal(rec["allow_release"]) || strVal(rec["repo"]) != repo || strings.ToLower(strVal(rec["head_sha"])) != sh {
		return false
	}
	st := strVal(rec["status"])
	if st != "MERGED" && st != "READY_NO_MERGE" && st != "NEEDS_OWNER" {
		return false
	}
	ov := strVal(rec["override_session_sha256"])
	return ov == "" || ov == holderSHA
}

// ParseUnifiedDiff parses a unified git diff into file change records.
func ParseUnifiedDiff(diffText string) []map[string]any {
	if diffText == "" {
		return []map[string]any{}
	}
	type rec struct {
		ho, hn, oldP, newP, prev, st string
		add, del, addBytes           int
		lines                        []string
	}
	var files []map[string]any
	var cur *rec
	inHunk, oldRem, newRem := false, 0, 0
	push := func(ho, hn string) *rec {
		if cur != nil {
			if p := firstNonEmpty(cur.newP, cur.oldP, cur.hn, cur.ho); p != "" {
				var prev any
				if cur.prev != "" {
					prev = strings.TrimLeft(cur.prev, "/")
				}
				files = append(files, map[string]any{
					"path": strings.TrimLeft(p, "/"), "additions": cur.add, "deletions": cur.del,
					"added_bytes": cur.addBytes, "status": cur.st, "previous_path": prev, "patch": strings.Join(cur.lines, "\n"),
				})
			}
		}
		inHunk, oldRem, newRem, cur = false, 0, 0, &rec{ho: ho, hn: hn, st: "modified"}
		return cur
	}
	for _, line := range strings.Split(strings.TrimSuffix(diffText, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			ho, hn := "", ""
			if m := gitHdrRe.FindStringSubmatch(line); len(m) == 3 {
				ho = strings.TrimPrefix(strings.Trim(m[1], `"`), "a/")
				hn = strings.TrimPrefix(strings.Trim(m[2], `"`), "b/")
			}
			push(ho, hn).lines = append(cur.lines, line)
		case strings.HasPrefix(line, "@@ ") && cur != nil:
			if m := hunkRe.FindStringSubmatch(line); len(m) == 5 {
				oldRem, newRem = parseOrOne(m[2]), parseOrOne(m[4])
			}
			inHunk, cur.lines = true, append(cur.lines, line)
		case inHunk && cur != nil:
			cur.lines = append(cur.lines, line)
			if strings.HasPrefix(line, "+") {
				cur.add, cur.addBytes, newRem = cur.add+1, cur.addBytes+len(line)-1, newRem-1
			} else if strings.HasPrefix(line, "-") {
				cur.del, oldRem = cur.del+1, oldRem-1
			} else if strings.HasPrefix(line, " ") || line == "" {
				oldRem, newRem = oldRem-1, newRem-1
			}
			inHunk = oldRem > 0 || newRem > 0
		case cur != nil:
			cur.lines = append(cur.lines, line)
			switch {
			case strings.HasPrefix(line, "new file mode "):
				cur.st = "added"
			case strings.HasPrefix(line, "deleted file mode "):
				cur.st = "removed"
			case strings.HasPrefix(line, "+++ "):
				if raw := strings.TrimSpace(line[4:]); strings.HasPrefix(raw, "/dev/null") {
					cur.st = "removed"
				} else {
					cur.newP = strings.TrimPrefix(strings.Trim(raw, `"`), "b/")
				}
			case strings.HasPrefix(line, "rename from "):
				cur.st, cur.prev = "renamed", strings.TrimSpace(line[12:])
			}
		}
	}
	push("", "")
	return files
}

// NormalizeCommits converts raw slotfs commit entries into canonical commit records.
func NormalizeCommits(raw any) []map[string]any {
	out := []map[string]any{}
	for _, it := range toSlice(raw) {
		m, ok := it.(map[string]any)
		sha := strings.TrimSpace(firstNonEmpty(strVal(m["sha"]), strVal(m["SHA"])))
		if !ok || sha == "" {
			continue
		}
		parents := []string{}
		for _, p := range toSlice(m["parents"]) {
			if ps := strings.TrimSpace(strVal(p)); ps != "" {
				parents = append(parents, ps)
			}
		}
		out = append(out, map[string]any{
			"sha":     sha,
			"message": strings.TrimRight(firstNonEmpty(strVal(m["message"]), strVal(m["Message"])), "\r\n"),
			"parents": parents,
		})
	}
	return out
}

// LeaseDict constructs a canonical workspace lease dictionary.
func LeaseDict(wid, root, holder, ssha, branch, state, repo string) map[string]any {
	return map[string]any{
		"workspace_id": wid, "project_root": root, "holder": holder, "session_sha256": ssha,
		"branch": branch, "state": state, "worktree_path": nil, "repo": repo,
	}
}

// SlotBranch returns the primary branch name from a slot status object.
func SlotBranch(s map[string]any) string {
	if br := strings.TrimSpace(strVal(s["branch"])); br != "" {
		return br
	}
	if m, ok := s["branches"].(map[string]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if br := strings.TrimSpace(strVal(m[k])); br != "" {
				return br
			}
		}
	}
	for _, r := range toSlice(s["repos"]) {
		if rm, ok := r.(map[string]any); ok && strings.TrimSpace(strVal(rm["branch"])) != "" {
			return strings.TrimSpace(strVal(rm["branch"]))
		}
	}
	return ""
}

var repoRootRe = regexp.MustCompile(`(?:^|/)projects/([^/\s]+)/([^/\s]+)/?$`)

func validRepoSeg(seg string) bool {
	return seg != "" && seg != "." && seg != ".."
}

func splitOwnerRepo(rawPath string) (string, bool) {
	p := strings.TrimSuffix(strings.Trim(rawPath, "/"), ".git")
	p = strings.Trim(p, "/")
	parts := strings.Split(p, "/")
	if len(parts) == 2 && validRepoSeg(parts[0]) && validRepoSeg(parts[1]) {
		return parts[0] + "/" + parts[1], true
	}
	return "", false
}

func normalizeRemoteRepo(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		return ""
	}
	if strings.Contains(u, "://") {
		parsed, err := url.Parse(u)
		if err != nil || strings.EqualFold(parsed.Scheme, "file") {
			return u
		}
		if slug, ok := splitOwnerRepo(parsed.Path); ok {
			return slug
		}
		return u
	}
	if at := strings.Index(u, "@"); at >= 0 {
		if colon := strings.Index(u[at+1:], ":"); colon >= 0 {
			if slug, ok := splitOwnerRepo(u[at+1+colon+1:]); ok {
				return slug
			}
		}
	}
	return u
}

// SlotRepo returns the normalized owner/repo (or raw remote_url) from a slot status object.
func SlotRepo(s map[string]any) string {
	if s == nil {
		return ""
	}
	if repo := strings.TrimSpace(strVal(s["repo"])); repo != "" {
		return repo
	}
	fallback := ""
	for _, r := range toSlice(s["repos"]) {
		rm, ok := r.(map[string]any)
		if !ok {
			continue
		}
		remote := strings.TrimSpace(strVal(rm["remote_url"]))
		if remote == "" {
			continue
		}
		norm := normalizeRemoteRepo(remote)
		if strings.EqualFold(strings.TrimSpace(strVal(rm["mode"])), "rw") {
			return norm
		}
		if fallback == "" {
			fallback = norm
		}
	}
	if fallback != "" {
		return fallback
	}
	if root := strings.ReplaceAll(strings.TrimSpace(strVal(s["repo_root"])), "\\", "/"); root != "" {
		if m := repoRootRe.FindStringSubmatch(root); len(m) == 3 && validRepoSeg(m[1]) && validRepoSeg(m[2]) {
			return m[1] + "/" + m[2]
		}
	}
	return ""
}

// SlotRepoHead returns the first non-empty repo head_sha from a slot status object.
func SlotRepoHead(s map[string]any) string {
	for _, r := range toSlice(s["repos"]) {
		if rm, ok := r.(map[string]any); ok && strings.TrimSpace(strVal(rm["head_sha"])) != "" {
			return strings.TrimSpace(strVal(rm["head_sha"]))
		}
	}
	return ""
}

func slotID(s map[string]any) string {
	return strings.TrimSpace(firstNonEmpty(strVal(s["slot_id"]), strVal(s["slot"]), strVal(s["id"])))
}

func statusSlots(d map[string]any) []map[string]any {
	if d == nil {
		return nil
	}
	if raw, ok := d["slots"].([]any); ok {
		out := make([]map[string]any, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(map[string]any); ok {
				out = append(out, s)
			}
		}
		return out
	}
	if slotID(d) != "" {
		return []map[string]any{d}
	}
	return nil
}

// CollectLeases extracts normalized lease dictionaries from a daemon status payload.
func CollectLeases(d map[string]any, root, targetWID string) []map[string]any {
	out := []map[string]any{}
	for _, s := range statusSlots(d) {
		sid := slotID(s)
		if sid == "" || !SlotMatch(sid, targetWID) {
			continue
		}
		out = append(out, LeaseDict(sid, firstNonEmpty(strVal(s["repo_root"]), root), strVal(s["holder"]), strVal(s["session_sha256"]), SlotBranch(s), MapState(strVal(s["state"])), SlotRepo(s)))
	}
	return out
}

// FindSlot returns the first slot entry matching wid, or nil.
func FindSlot(d map[string]any, wid string) map[string]any {
	for _, s := range statusSlots(d) {
		if sid := slotID(s); sid != "" && SlotMatch(sid, wid) {
			return s
		}
	}
	return nil
}
