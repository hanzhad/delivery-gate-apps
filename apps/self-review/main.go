// Package main implements the delivery-gate self-review hook app (api_version: 1).
package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	dbgRe         = regexp.MustCompile(`(?:\bbreakpoint\s*\(|\bi?pdb\.set_trace\b|\bconsole\.(?:log|debug)\s*\(|\bdebugger\s*;)`)
	emptyAssertRe = regexp.MustCompile(`(?:^\s*assert\s+(?:True|1\s*==\s*1|0\s*==\s*0)\s*$|\bself\.assertTrue\(\s*True\s*\))`)
	slashStarRe   = regexp.MustCompile(`^\s*\*(?:\s|$)`)
	hunkRe        = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	gitHdrRe      = regexp.MustCompile(`^diff --git (?:"([^"]+)"|(a/.+?)) (?:"([^"]+)"|(b/.+))$`)
	globTokRe     = regexp.MustCompile(`\*\*/|\*\*|\*|\?|.`)
	globCache     sync.Map

	slashExts  = fieldSet(".js .jsx .ts .tsx .mjs .cjs .rs .go .java .kt .c .h .cc .cpp .cs .swift .dart .php .scala .groovy")
	pyExts     = fieldSet(".py .pyi")
	validRules = fieldSet("debug_leftover empty_assertion max_files")
	gitEscapes = map[byte]byte{'n': '\n', 'r': '\r', 't': '\t', '\\': '\\', '"': '"'}
)

type patchEntry struct {
	Path  string
	Patch string
}

func fieldSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, f := range strings.Fields(s) {
		m[f] = true
	}
	return m
}
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}
func normPath(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	for strings.HasPrefix(s, "./") {
		s = s[2:]
	}
	return strings.TrimLeft(s, "/")
}
func matchGlob(p, pattern string) bool {
	norm, pat := normPath(p), normPath(pattern)
	if !strings.Contains(pat, "/") {
		norm = norm[strings.LastIndex(norm, "/")+1:]
	}
	if cached, ok := globCache.Load(pat); ok {
		return cached.(*regexp.Regexp).MatchString(norm)
	}
	toks := map[string]string{"**/": "(?:.+/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
	re := regexp.MustCompile("^" + globTokRe.ReplaceAllStringFunc(pat, func(s string) string {
		if rep, ok := toks[s]; ok {
			return rep
		}
		return regexp.QuoteMeta(s)
	}) + "$")
	globCache.Store(pat, re)
	return re.MatchString(norm)
}
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
func unquoteGitPath(raw string, stripAB bool) string {
	text := strings.TrimSpace(raw)
	if idx := strings.IndexByte(text, '\t'); idx >= 0 {
		text = text[:idx]
	}
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		inner := text[1 : len(text)-1]
		out := make([]byte, 0, len(inner))
		for i := 0; i < len(inner); i++ {
			if inner[i] != '\\' || i+1 >= len(inner) {
				out = append(out, inner[i])
				continue
			}
			if i+3 < len(inner) && inner[i+1] >= '0' && inner[i+1] <= '7' && inner[i+2] >= '0' && inner[i+2] <= '7' && inner[i+3] >= '0' && inner[i+3] <= '7' {
				if val, err := strconv.ParseUint(inner[i+1:i+4], 8, 8); err == nil {
					out = append(out, byte(val))
					i += 3
					continue
				}
			}
			if rep, ok := gitEscapes[inner[i+1]]; ok {
				out = append(out, rep)
				i++
			} else {
				out = append(out, inner[i])
			}
		}
		text = strings.ToValidUTF8(string(out), "\uFFFD")
	}
	if stripAB && (strings.HasPrefix(text, "a/") || strings.HasPrefix(text, "b/")) {
		return text[2:]
	}
	return text
}

func parseUnifiedDiff(diffText string) []patchEntry {
	type curRec struct {
		ho, hn, old, newP string
		lines             []string
	}
	var files []patchEntry
	var cur *curRec
	inHunk, oldRem, newRem := false, 0, 0
	push := func(ho, hn string) *curRec {
		if cur != nil {
			if p := firstNonEmpty(cur.newP, cur.old, cur.hn, cur.ho); p != "" {
				files = append(files, patchEntry{Path: normPath(p), Patch: strings.Join(cur.lines, "\n")})
			}
		}
		inHunk, oldRem, newRem = false, 0, 0
		cur = &curRec{ho: ho, hn: hn}
		return cur
	}
	for _, line := range splitLines(diffText) {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			ho, hn := "", ""
			if m := gitHdrRe.FindStringSubmatch(line); m != nil {
				ho, hn = unquoteGitPath(firstNonEmpty(m[1], m[2]), true), unquoteGitPath(firstNonEmpty(m[3], m[4]), true)
			}
			rec := push(ho, hn)
			rec.lines = append(rec.lines, line)
		case strings.HasPrefix(line, "@@ ") && cur != nil:
			oldRem, newRem, inHunk = 1, 1, true
			if hm := hunkRe.FindStringSubmatch(line); hm != nil {
				if hm[2] != "" {
					oldRem, _ = strconv.Atoi(hm[2])
				}
				if hm[4] != "" {
					newRem, _ = strconv.Atoi(hm[4])
				}
			}
			cur.lines = append(cur.lines, line)
		case inHunk && cur != nil:
			cur.lines = append(cur.lines, line)
			switch {
			case strings.HasPrefix(line, "+"):
				newRem--
			case strings.HasPrefix(line, "-"):
				oldRem--
			case strings.HasPrefix(line, " ") || line == "":
				oldRem--
				newRem--
			}
			inHunk = oldRem > 0 || newRem > 0
		case strings.HasPrefix(line, "--- "):
			needPush := cur == nil
			for i := 0; !needPush && i < len(cur.lines); i++ {
				needPush = strings.HasPrefix(cur.lines[i], "@@ ") || strings.HasPrefix(cur.lines[i], "--- ")
			}
			if needPush {
				cur = push("", "")
			}
			if raw := strings.TrimSpace(line[4:]); !strings.HasPrefix(raw, "/dev/null") {
				cur.old = unquoteGitPath(raw, true)
			} else {
				cur.old = ""
			}
			cur.lines = append(cur.lines, line)
		case cur != nil:
			cur.lines = append(cur.lines, line)
			if strings.HasPrefix(line, "+++ ") {
				if raw := strings.TrimSpace(line[4:]); !strings.HasPrefix(raw, "/dev/null") {
					cur.newP = unquoteGitPath(raw, true)
				}
			} else if strings.HasPrefix(line, "rename to ") || strings.HasPrefix(line, "copy to ") {
				if parts := strings.SplitN(line, " ", 3); len(parts) == 3 {
					cur.newP = unquoteGitPath(parts[2], false)
				}
			}
		}
	}
	push("", "")
	return files
}

func gitDiff(projectRoot, explicitRef, baseBranch string) (string, error) {
	root := firstNonEmpty(projectRoot, ".")
	candidates := []string{"origin/" + baseBranch, baseBranch, "HEAD"}
	if explicitRef != "" {
		candidates = []string{explicitRef}
	}
	target := candidates[len(candidates)-1]
	for _, cand := range candidates {
		if exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", cand).Run() == nil {
			target = cand
			break
		}
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", "-C", root, "diff", "-M", target)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := firstNonEmpty(strings.TrimSpace(stderr.String()), strings.TrimSpace(stdout.String()), "git diff failed")
		return "", fmt.Errorf("%s", msg)
	}
	return stdout.String(), nil
}

func stripCommentsAndStrings(line, ext string, state *string) string {
	if *state != "" {
		closeTok := *state
		if closeTok == "/*" {
			closeTok = "*/"
		}
		idx := strings.Index(line, closeTok)
		if idx < 0 {
			return ""
		}
		*state = ""
		line = line[idx+len(closeTok):]
	}
	isSlash := slashExts[ext]
	if isSlash && slashStarRe.MatchString(line) {
		return ""
	}
	var out strings.Builder
	for i := 0; i < len(line); i++ {
		if line[i] == '/' && i+1 < len(line) && line[i+1] == '/' {
			out.WriteByte(' ')
			break
		}
		if line[i] == '/' && i+1 < len(line) && line[i+1] == '*' {
			out.WriteByte(' ')
			if j := strings.Index(line[i+2:], "*/"); j >= 0 {
				i += 2 + j + 1
				continue
			}
			*state = "/*"
			break
		}
		if !isSlash && line[i] == '#' {
			out.WriteByte(' ')
			break
		}
		if !isSlash && (strings.HasPrefix(line[i:], `"""`) || strings.HasPrefix(line[i:], `'''`)) {
			q := line[i : i+3]
			out.WriteByte(' ')
			if j := strings.Index(line[i+3:], q); j >= 0 {
				i += 3 + j + 2
				continue
			}
			*state = q
			break
		}
		if line[i] == '"' || line[i] == '\'' || line[i] == '`' {
			q := line[i]
			out.WriteByte(' ')
			for i++; i < len(line); i++ {
				if line[i] == '\\' && i+1 < len(line) {
					i++
					continue
				}
				if line[i] == q {
					break
				}
			}
			continue
		}
		out.WriteByte(line[i])
	}
	return out.String()
}

func scanTextLines(filePath string, lines []string, ext string, disabled map[string]bool) []string {
	var out []string
	state := ""
	for _, line := range lines {
		cleaned := stripCommentsAndStrings(line, ext, &state)
		if !disabled["debug_leftover"] && dbgRe.MatchString(cleaned) {
			out = append(out, filePath+": debug leftover")
		} else if !disabled["empty_assertion"] && emptyAssertRe.MatchString(cleaned) {
			out = append(out, filePath+": empty assertion")
		}
	}
	return out
}

func scanPythonHunk(filePath string, added []string, disabled map[string]bool) []string {
	var out []string
	triple := ""
	for _, ln := range added {
		if triple == "" && strings.HasPrefix(strings.TrimLeft(ln, " \t"), "//") {
			continue
		}
		var buf strings.Builder
		for i := 0; i < len(ln); i++ {
			if triple != "" {
				if ln[i] == '\\' && i+1 < len(ln) {
					i++
					continue
				}
				if strings.HasPrefix(ln[i:], triple) {
					triple = ""
					i += 2
					buf.WriteByte(' ')
				}
				continue
			}
			if ln[i] == '#' {
				break
			}
			if strings.HasPrefix(ln[i:], `"""`) || strings.HasPrefix(ln[i:], `'''`) {
				triple = ln[i : i+3]
				i += 2
				buf.WriteByte(' ')
				continue
			}
			if ln[i] == '"' || ln[i] == '\'' {
				q := ln[i]
				buf.WriteByte(' ')
				for i++; i < len(ln); i++ {
					if ln[i] == '\\' && i+1 < len(ln) {
						i++
						continue
					}
					if ln[i] == q {
						break
					}
				}
				continue
			}
			buf.WriteByte(ln[i])
		}
		cleaned := buf.String()
		if !disabled["debug_leftover"] && dbgRe.MatchString(cleaned) {
			out = append(out, filePath+": debug leftover")
		}
		if !disabled["empty_assertion"] && emptyAssertRe.MatchString(cleaned) {
			out = append(out, filePath+": empty assertion")
		}
	}
	return out
}

func scanPatch(filePath, patch string, disabled map[string]bool) []string {
	ext := strings.ToLower(path.Ext(filePath))
	var hunks [][]string
	var cur []string
	for _, line := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "@@ ") {
			if len(cur) > 0 {
				hunks = append(hunks, cur)
				cur = nil
			}
			continue
		}
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			cur = append(cur, line[1:])
		}
	}
	if len(cur) > 0 {
		hunks = append(hunks, cur)
	}
	var findings []string
	for _, added := range hunks {
		if pyExts[ext] {
			findings = append(findings, scanPythonHunk(filePath, added, disabled)...)
		} else {
			findings = append(findings, scanTextLines(filePath, added, ext, disabled)...)
		}
	}
	return findings
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}
func asStr(v any) string { s, _ := v.(string); return s }
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int:
		return x != 0
	case float64:
		return x != 0
	case string:
		return x != ""
	default:
		return true
	}
}
func parseOptionalInt(v any, name string) (*int, error) {
	if v == nil {
		return nil, nil
	}
	switch n := v.(type) {
	case int:
		return &n, nil
	case int64:
		x := int(n)
		return &x, nil
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n {
			return nil, sdk.ErrInvalidParams(fmt.Sprintf("%s must be an integer", name))
		}
		x := int(n)
		return &x, nil
	default:
		return nil, sdk.ErrInvalidParams(fmt.Sprintf("%s must be an integer", name))
	}
}
func parseStrList(raw any, name string) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var items []any
	switch s := raw.(type) {
	case []string:
		items = make([]any, len(s))
		for i, v := range s {
			items[i] = v
		}
	case []any:
		items = s
	default:
		return nil, sdk.ErrInvalidParams(fmt.Sprintf("%s must be a list of strings", name))
	}
	out := make([]string, 0, len(items))
	for _, entry := range items {
		str, ok := entry.(string)
		if !ok || strings.TrimSpace(str) == "" {
			return nil, sdk.ErrInvalidParams(fmt.Sprintf("%s entries must be non-empty strings", name))
		}
		out = append(out, strings.TrimSpace(str))
	}
	return out, nil
}
func actionsMetadata() map[string]any {
	return map[string]any{
		"run": map[string]any{
			"read_only":   true,
			"mutating":    false,
			"description": "Scan unified diff hunks for debug leftovers, empty assertions, and changed-file limits.",
		},
	}
}

type selfReviewApp struct {
	config      map[string]any
	defaultOpts map[string]any
}

var (
	_ sdk.Hooks       = (*selfReviewApp)(nil)
	_ sdk.Initializer = (*selfReviewApp)(nil)
)

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "self-review", Version: "0.3.0", Actions: actionsMetadata()}
}

func newApp() *selfReviewApp {
	return &selfReviewApp{config: map[string]any{}, defaultOpts: map[string]any{}}
}

func (s *selfReviewApp) Initialize(_ context.Context, params map[string]any) error {
	s.config = maps.Clone(asMap(params["config"]))
	s.defaultOpts = maps.Clone(asMap(s.config["options"]))
	return nil
}

func (s *selfReviewApp) RunAction(_ context.Context, action string, params map[string]any) (sdk.HookOutcome, error) {
	if action = strings.TrimSpace(firstNonEmpty(action, "run")); action != "run" {
		return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
	}
	event := asMap(params["event"])
	opts := map[string]any{}
	maps.Copy(opts, s.defaultOpts)
	maps.Copy(opts, asMap(event["options"]))
	maps.Copy(opts, asMap(params["options"]))

	baseBranch := firstNonEmpty(asStr(event["base_branch"]), asStr(s.config["default_branch"]), "main")
	explicitRef := asStr(opts["diff_ref"])
	reqClean := true
	if v, ok := opts["require_clean"]; ok {
		reqClean = truthy(v)
	}
	maxFiles, err := parseOptionalInt(opts["max_files"], "max_files")
	if err != nil {
		return sdk.HookOutcome{}, err
	}
	ignorePaths, err := parseStrList(opts["ignore_paths"], "ignore_paths")
	if err != nil {
		return sdk.HookOutcome{}, err
	}
	rawDisabled, err := parseStrList(opts["disabled_rules"], "disabled_rules")
	if err != nil {
		return sdk.HookOutcome{}, err
	}
	disabled := map[string]bool{}
	var unknown []string
	for _, r := range rawDisabled {
		if !validRules[r] {
			unknown = append(unknown, r)
		} else {
			disabled[r] = true
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return sdk.HookOutcome{}, sdk.ErrInvalidParams("unknown disabled_rules: " + strings.Join(unknown, ", "))
	}

	var files []patchEntry
	if rawDiff, exists := params["diff_text"]; exists && rawDiff != nil {
		files = parseUnifiedDiff(fmt.Sprint(rawDiff))
	} else if pr, ok := event["pr"].(map[string]any); ok && pr != nil {
		if changed, ok := pr["changed_files"].([]any); ok {
			for _, item := range changed {
				if m, ok := item.(map[string]any); ok && m != nil {
					files = append(files, patchEntry{Path: normPath(asStr(m["path"])), Patch: asStr(m["patch"])})
				}
			}
		} else {
			diffText, err := gitDiff(firstNonEmpty(asStr(event["project_root"]), asStr(s.config["project_root"]), "."), explicitRef, baseBranch)
			if err != nil {
				return sdk.HookOutcome{}, err
			}
			files = parseUnifiedDiff(diffText)
		}
	} else {
		diffText, err := gitDiff(firstNonEmpty(asStr(event["project_root"]), asStr(s.config["project_root"]), "."), explicitRef, baseBranch)
		if err != nil {
			return sdk.HookOutcome{}, err
		}
		files = parseUnifiedDiff(diffText)
	}

	findings := []string{}
	if !disabled["max_files"] && maxFiles != nil && len(files) > *maxFiles {
		findings = append(findings, fmt.Sprintf("changed files %d exceeds max_files=%d", len(files), *maxFiles))
	}
	for _, f := range files {
		ignored := false
		for _, pat := range ignorePaths {
			if matchGlob(f.Path, pat) {
				ignored = true
				break
			}
		}
		if ignored {
			continue
		}
		findings = append(findings, scanPatch(f.Path, f.Patch, disabled)...)
	}

	limit := min(5, len(findings))
	reason := strings.Join(findings[:limit], "; ")
	if len(findings) > 0 && reqClean {
		return sdk.HookOutcome{
			Decision: "tighten", Reason: reason,
			Verdict: map[string]any{
				"exit_code": 3, "status": "FIX_FINDINGS", "allow_admin": false,
				"reason": reason, "details": map[string]any{"self_review_findings": findings},
			},
		}, nil
	}
	if reason == "" {
		reason = "clean"
	}
	return sdk.HookOutcome{Decision: "continue", Reason: reason, Extra: map[string]any{"findings": findings}}, nil
}

func main() { os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout)) }
