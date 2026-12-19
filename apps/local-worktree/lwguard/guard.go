// Package lwguard implements shell parsing, path resolution, and write-guard evaluation for local-worktree.
package lwguard

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/apps/local-worktree/lwstate"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

// Token represents a single shell token and whether it was quoted or escaped.
type Token struct {
	Text   string
	Quoted bool
}

// Config carries app-level defaults used by guard evaluation.
type Config struct {
	DefaultStateDir string
	ConfiguredRoot  string
	WorktreesDir    string
}

func wordSet(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

var (
	mutatingTools    = wordSet("write_file edit_file write_to_file replace_file_content multi_replace_file_content delete_file move_file create_file notebook_edit")
	mutatingCmds     = wordSet("rm mv cp tee chmod chown ln touch mkdir rmdir truncate dd install patch mktemp")
	pwshMutatingCmds = wordSet("set-content add-content out-file new-item remove-item copy-item move-item rename-item clear-content tee-object")
	mutatingGit      = wordSet("add commit apply checkout switch restore reset clean rebase merge cherry-pick revert rm mv push")
	redirOps         = wordSet("> >> >| &> 1> 2> 1>> 2>>")
	shellOps         = map[string]bool{"&&": true, "||": true, ";": true, "|": true, "&": true, "\n": true}
	shellBins        = wordSet("sh bash dash zsh")
	pwshBins         = wordSet("pwsh powershell")
	redirPrefixRe    = regexp.MustCompile(`^(?:[12]?(?:>>|>\|)|&>>?|[12]?>)(\S.*)$`)
	fdDupRe          = regexp.MustCompile(`^[12]?>&\d+$`)
	pyBinRe          = regexp.MustCompile(`(?i)^python(?:3(?:\.\d+)?)?(?:\.exe)?$`)
	cmdArgKeys       = []string{"CommandLine", "commandLine", "command", "cmd", "argv"}
	pathArgKeys      = []string{"TargetFile", "target_file", "AbsolutePath", "Path", "path", "file_path", "DirectoryPath", "SearchPath", "target_path", "destination", "dest", "source", "src"}
	pyMutatingHints  = []string{"write", "open(", "unlink", "rmdir", "mkdir", "replace(", "rename(", "rmtree", "chmod"}
)

func baseLower(raw string) string {
	s := strings.ReplaceAll(raw, `\`, "/")
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 {
		s = s[idx+1:]
	}
	return strings.ToLower(s)
}

func posixNormPath(p string) string {
	doubleSlash := strings.HasPrefix(p, "//") && !strings.HasPrefix(p, "///")
	cleaned := path.Clean(p)
	if doubleSlash && !strings.HasPrefix(cleaned, "//") {
		return "/" + cleaned
	}
	return cleaned
}

func toStringSlice(v any, stringify bool) []string {
	switch s := v.(type) {
	case []string:
		return append([]string{}, s...)
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			} else if stringify && item != nil {
				out = append(out, fmt.Sprint(item))
			}
		}
		return out
	default:
		return nil
	}
}

func unquotedTokens(toks []string) []Token {
	out := make([]Token, len(toks))
	for i, t := range toks {
		out[i] = Token{Text: t}
	}
	return out
}

func strParam(m map[string]any, key string) string {
	if m == nil || m[key] == nil {
		return ""
	}
	return fmt.Sprint(m[key])
}

func sliceTail(cur []Token, i int) []Token {
	if i >= len(cur) {
		return nil
	}
	return cur[i:]
}

// TokenizeShell splits a shell command line into tokens with quoting flags.
func TokenizeShell(text string) []Token {
	var out []Token
	var buf []byte
	q, wp := false, false
	flush := func() {
		if len(buf) > 0 || q {
			out = append(out, Token{Text: string(buf), Quoted: q})
			buf = buf[:0]
			q, wp = false, false
		}
	}
	for i, n := 0, len(text); i < n; {
		ch := text[i]
		switch {
		case ch == ' ' || ch == '\t' || ch == '\r':
			flush()
			i++
		case ch == '\'' || ch == '"':
			q, i = true, i+1
			for i < n && text[i] != ch {
				if ch == '"' && text[i] == '\\' && i+1 < n && strings.ContainsRune("\"\\$`\n", rune(text[i+1])) {
					buf = append(buf, text[i+1])
					i += 2
				} else {
					buf = append(buf, text[i])
					i++
				}
			}
			if i < n {
				i++
			}
		case ch == '\\' && i+1 < n:
			isAlpha := len(buf) == 2 && ((buf[0] >= 'a' && buf[0] <= 'z') || (buf[0] >= 'A' && buf[0] <= 'Z'))
			if wp || (!q && isAlpha && buf[1] == ':') {
				wp, buf, i = true, append(buf, ch), i+1
			} else {
				q, buf, i = true, append(buf, text[i+1]), i+2
			}
		case ch == '\n' || ch == ';':
			flush()
			out = append(out, Token{Text: string(ch)})
			i++
		case ch == '&' || ch == '|':
			flush()
			op := string(ch)
			if ch == '&' && i+1 < n && text[i+1] == '>' {
				op = "&>"
			} else if i+1 < n && text[i+1] == ch {
				op = text[i : i+2]
			}
			out = append(out, Token{Text: op})
			i += len(op)
		case ch == '>':
			fd := ""
			if !q && (string(buf) == "1" || string(buf) == "2") {
				fd, buf = string(buf), buf[:0]
			} else {
				flush()
			}
			if i+1 < n && text[i+1] == '&' {
				j := i + 2
				for j < n && text[j] >= '0' && text[j] <= '9' {
					j++
				}
				out = append(out, Token{Text: fd + text[i:j]})
				i = j
			} else {
				op := ">"
				if i+1 < n && (text[i+1] == '>' || text[i+1] == '|') {
					op = text[i : i+2]
				}
				out = append(out, Token{Text: fd + op})
				i += len(op)
			}
		default:
			buf = append(buf, ch)
			i++
		}
	}
	flush()
	return out
}

// SplitShellPairs splits token sequences on unquoted shell control operators.
func SplitShellPairs(pairs []Token) [][]Token {
	var segs [][]Token
	var cur []Token
	for _, tok := range pairs {
		if !tok.Quoted && shellOps[tok.Text] {
			if len(cur) > 0 {
				segs, cur = append(segs, cur), nil
			}
		} else {
			cur = append(cur, tok)
		}
	}
	if len(cur) > 0 {
		segs = append(segs, cur)
	}
	return segs
}

// UnwrapSegPairs unwraps env, POSIX shell, and PowerShell command wrappers.
func UnwrapSegPairs(pairs []Token) ([]Token, [][]Token) {
	cur := append([]Token{}, pairs...)
	for range 8 {
		if len(cur) == 0 {
			return nil, nil
		}
		exe := baseLower(cur[0].Text)
		if exe == "env" {
			i, splitDone := 1, false
			for i < len(cur) && (strings.HasPrefix(cur[i].Text, "-") || (strings.Contains(cur[i].Text, "=") && !strings.HasPrefix(cur[i].Text, "="))) {
				tok := cur[i].Text
				if tok == "-u" || tok == "--unset" || tok == "-C" || tok == "--chdir" {
					i += 2
				} else if (tok == "-S" || tok == "--split-string") && i+1 < len(cur) {
					cur, splitDone = append(TokenizeShell(cur[i+1].Text), cur[i+2:]...), true
					break
				} else {
					i++
				}
			}
			if !splitDone {
				cur = sliceTail(cur, i)
			}
			continue
		}
		bin := strings.TrimSuffix(exe, ".exe")
		if shellBins[bin] {
			i := 1
			for i < len(cur) && cur[i].Text != "--" {
				tok := cur[i].Text
				if tok == "-o" || tok == "+o" {
					i += 2
				} else if strings.HasPrefix(tok, "-") && !strings.HasPrefix(tok, "--") && strings.Contains(tok[1:], "c") && i+1 < len(cur) {
					return nil, SplitShellPairs(TokenizeShell(cur[i+1].Text))
				} else if len(tok) > 1 && (tok[0] == '-' || tok[0] == '+') {
					i++
				} else {
					break
				}
			}
			if i < len(cur) && cur[i].Text == "--" {
				i++
			}
			cur = sliceTail(cur, i)
			continue
		}
		if pwshBins[bin] {
			i := 1
			for i < len(cur) {
				lo := strings.ToLower(cur[i].Text)
				if (lo == "-command" || lo == "-c") && i+1 < len(cur) {
					inner := cur[i+1].Text
					if i+2 != len(cur) {
						parts := make([]string, len(cur)-i-1)
						for j, t := range cur[i+1:] {
							parts[j] = t.Text
						}
						inner = strings.Join(parts, " ")
					}
					return nil, SplitShellPairs(TokenizeShell(inner))
				}
				if lo == "-file" || lo == "-f" {
					i++
					break
				}
				if lo == "-executionpolicy" || lo == "-ep" {
					i += 2
				} else if strings.HasPrefix(lo, "-") {
					i++
				} else {
					break
				}
			}
			cur = sliceTail(cur, i)
			continue
		}
		break
	}
	return cur, nil
}

// CollectCommandSegs extracts shell command segments from tokens or tool args.
func CollectCommandSegs(tokens []string, args any) [][]Token {
	if len(tokens) > 0 {
		return SplitShellPairs(unquotedTokens(tokens))
	}
	if argsMap, ok := args.(map[string]any); ok {
		for _, key := range cmdArgKeys {
			val := argsMap[key]
			if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
				return SplitShellPairs(TokenizeShell(s))
			}
			if sl := toStringSlice(val, false); len(sl) > 0 {
				return SplitShellPairs(unquotedTokens(sl))
			}
		}
	} else if sl := toStringSlice(args, false); len(sl) > 0 {
		return SplitShellPairs(unquotedTokens(sl))
	}
	return nil
}

// ExpandSegs recursively unwraps nested shell command segments up to depth 8.
func ExpandSegs(segs [][]Token, depth int) [][]Token {
	var out [][]Token
	if depth >= 8 {
		for _, s := range segs {
			if len(s) > 0 {
				out = append(out, append([]Token{}, s...))
			}
		}
		return out
	}
	for _, seg := range segs {
		if len(seg) == 0 {
			continue
		}
		cur, inner := UnwrapSegPairs(seg)
		if inner != nil {
			out = append(out, ExpandSegs(inner, depth+1)...)
		} else if len(cur) > 0 {
			out = append(out, cur)
		}
	}
	return out
}

// ExtractTokenPath returns the target path carried by a shell token, or empty.
func ExtractTokenPath(tok string) string {
	if tok == "" || strings.HasPrefix(tok, "-") || redirOps[tok] || fdDupRe.MatchString(tok) {
		return ""
	}
	if m := redirPrefixRe.FindStringSubmatch(tok); m != nil {
		return m[1]
	}
	return tok
}

// ExtractSegPaths extracts candidate filesystem paths from a command segment.
func ExtractSegPaths(seg []Token) []string {
	if len(seg) == 0 {
		return nil
	}
	cmd := strings.TrimSuffix(baseLower(seg[0].Text), ".exe")
	var inlineFlags []string
	if pyBinRe.MatchString(cmd) {
		inlineFlags = []string{"-c"}
	} else if cmd == "node" || cmd == "ruby" || cmd == "perl" {
		inlineFlags = []string{"-e", "-p", "--eval"}
	}
	var paths []string
	for i := 1; i < len(seg); {
		if len(inlineFlags) > 0 && slices.Contains(inlineFlags, seg[i].Text) && i+1 < len(seg) {
			i += 2
			continue
		}
		if p := ExtractTokenPath(seg[i].Text); p != "" {
			paths = append(paths, p)
		}
		i++
	}
	return paths
}

// ExtractGuardPaths gathers all candidate paths from command tokens and structured args.
func ExtractGuardPaths(tokens []string, args any) []string {
	var paths []string
	for _, seg := range ExpandSegs(CollectCommandSegs(tokens, args), 0) {
		paths = append(paths, ExtractSegPaths(seg)...)
	}
	if argsMap, ok := args.(map[string]any); ok {
		for _, key := range pathArgKeys {
			if s, ok := argsMap[key].(string); ok && strings.TrimSpace(s) != "" {
				paths = append(paths, s)
			}
		}
		for _, item := range toStringSlice(argsMap["paths"], false) {
			if strings.TrimSpace(item) != "" {
				paths = append(paths, item)
			}
		}
	}
	return paths
}

// GitSubcmd returns the lowercased git subcommand after skipping global git flags.
func GitSubcmd(tokens []string) string {
	for i := 1; i < len(tokens); {
		tok := tokens[i]
		if slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--exec-path"}, tok) && i+1 < len(tokens) {
			i += 2
		} else if strings.HasPrefix(tok, "-") {
			i++
		} else {
			return strings.ToLower(tok)
		}
	}
	return ""
}

// ResolveGuardPath normalizes a raw path relative to cwd with tilde expansion.
func ResolveGuardPath(raw, cwd string) string {
	cleaned := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if cleaned == "~" || strings.HasPrefix(cleaned, "~/") {
		cleaned = strings.ReplaceAll(lwstate.ExpandUser(cleaned), `\`, "/")
	}
	isAbs := strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "~") || (len(cleaned) >= 2 && cleaned[1] == ':')
	joined := cleaned
	if !isAbs && cwd != "" {
		baseRaw := strings.TrimSpace(strings.ReplaceAll(cwd, `\`, "/"))
		if baseRaw == "~" || strings.HasPrefix(baseRaw, "~/") {
			baseRaw = strings.ReplaceAll(lwstate.ExpandUser(baseRaw), `\`, "/")
		}
		if base := strings.TrimRight(baseRaw, "/"); base != "" {
			joined = base + "/" + cleaned
		}
	}
	return strings.ToLower(strings.TrimRight(posixNormPath(joined), "/"))
}

// IsSegMutating reports whether a single unwrapped shell segment can mutate files.
func IsSegMutating(seg []Token) bool {
	if len(seg) == 0 {
		return false
	}
	for _, tok := range seg {
		if !tok.Quoted && (redirOps[tok.Text] || (!fdDupRe.MatchString(tok.Text) && redirPrefixRe.MatchString(tok.Text))) {
			return true
		}
	}
	cmd := strings.TrimSuffix(baseLower(seg[0].Text), ".exe")
	if mutatingCmds[cmd] || pwshMutatingCmds[cmd] {
		return true
	}
	if cmd == "sed" || cmd == "perl" || cmd == "awk" {
		if slices.ContainsFunc(seg[1:], func(t Token) bool {
			return strings.HasPrefix(t.Text, "-i") || t.Text == "--in-place" || strings.HasPrefix(t.Text, "--in-place=")
		}) {
			return true
		}
	}
	texts := make([]string, len(seg))
	for i, t := range seg {
		texts[i] = t.Text
	}
	if cmd == "git" {
		return mutatingGit[GitSubcmd(texts)]
	}
	if pyBinRe.MatchString(cmd) && slices.Contains(texts[1:], "-c") {
		joined := strings.Join(texts, " ")
		return slices.ContainsFunc(pyMutatingHints, func(h string) bool { return strings.Contains(joined, h) })
	}
	if cmd == "node" || cmd == "ruby" || cmd == "perl" {
		return slices.ContainsFunc(texts[1:], func(f string) bool { return f == "-e" || f == "-p" || f == "--eval" })
	}
	return false
}

// IsMutatingCall reports whether a tool call or command invocation can mutate files.
func IsMutatingCall(toolName string, tokens []string, args any) bool {
	tn := strings.TrimSpace(toolName)
	if idx := strings.LastIndexByte(tn, ':'); idx >= 0 {
		tn = tn[idx+1:]
	}
	if idx := strings.LastIndex(tn, "__"); idx >= 0 {
		tn = tn[idx+2:]
	}
	if mutatingTools[tn] {
		return true
	}
	return slices.ContainsFunc(ExpandSegs(CollectCommandSegs(tokens, args), 0), IsSegMutating)
}

// IsWorkspaceReleaseDiscard reports whether a segment runs workspace release with --discard.
func IsWorkspaceReleaseDiscard(seg []Token) bool {
	if len(seg) == 0 {
		return false
	}
	cmd := strings.TrimSuffix(baseLower(seg[0].Text), ".exe")
	if cmd != "delivery-gate" && cmd != "pr-gate" {
		return false
	}
	if !slices.ContainsFunc(seg[1:], func(t Token) bool { return t.Text == "--discard" || strings.HasPrefix(t.Text, "--discard=") }) {
		return false
	}
	var pos []string
	for i := 1; i < len(seg); {
		tok := seg[i].Text
		if slices.Contains([]string{"--config", "-c", "--repo", "--state-dir", "--home-dir", "--project-root"}, tok) {
			i += 2
		} else if strings.HasPrefix(tok, "-") {
			i++
		} else {
			pos = append(pos, tok)
			i++
		}
	}
	return len(pos) >= 2 && pos[0] == "workspace" && pos[1] == "release"
}

// Eval evaluates a guard.eval request against local-worktree security policies.
func Eval(cfg Config, params map[string]any) sdk.GuardResult {
	toolName := strParam(params, "tool_name")
	tokens := toStringSlice(params["tokens"], true)
	args := params["args"]
	ctxMap, _ := params["context"].(map[string]any)

	stateDirRaw := strParam(ctxMap, "state_dir")
	if stateDirRaw == "" {
		stateDirRaw = cfg.DefaultStateDir
	}
	stateDir := lwstate.ExpandUser(stateDirRaw)
	ld := lwstate.NormLower(filepath.Join(stateDir, "local-leases"))

	projRoot := strings.TrimSpace(strParam(ctxMap, "project_root"))
	if projRoot == "" {
		projRoot = strings.TrimSpace(cfg.ConfiguredRoot)
	}
	if projRoot == "~" || strings.HasPrefix(projRoot, "~/") || strings.HasPrefix(projRoot, `~\`) {
		projRoot = lwstate.ExpandUser(projRoot)
	}
	rd := ""
	if projRoot != "" {
		rd = lwstate.NormLower(projRoot)
	}

	cwdRaw := strings.TrimSpace(strParam(ctxMap, "cwd"))
	if cwdRaw == "~" || strings.HasPrefix(cwdRaw, "~/") || strings.HasPrefix(cwdRaw, `~\`) {
		cwdRaw = lwstate.ExpandUser(cwdRaw)
	}

	var wtRoots []string
	for _, cand := range []string{strParam(ctxMap, "worktrees_dir"), cfg.WorktreesDir, filepath.Join(stateDir, "worktrees")} {
		trimmed := strings.TrimSpace(cand)
		if trimmed == "" {
			continue
		}
		p := lwstate.ExpandUser(trimmed)
		isAbs := filepath.IsAbs(p) || strings.HasPrefix(trimmed, "/") || (len(p) >= 2 && p[1] == ':')
		if !isAbs && projRoot != "" {
			p = strings.TrimRight(strings.ReplaceAll(projRoot, `\`, "/"), "/") + "/" + strings.ReplaceAll(p, `\`, "/")
		}
		if normC := strings.ToLower(strings.TrimRight(posixNormPath(strings.ReplaceAll(p, `\`, "/")), "/")); normC != "" && !slices.Contains(wtRoots, normC) {
			wtRoots = append(wtRoots, normC)
		}
	}
	inWt := func(pathLower string) bool {
		return slices.ContainsFunc(wtRoots, func(w string) bool { return pathLower == w || strings.HasPrefix(pathLower, w+"/") })
	}

	mut := IsMutatingCall(toolName, tokens, args)
	isCoord, _ := ctxMap["is_coordinator"].(bool)
	paths := ExtractGuardPaths(tokens, args)
	for _, raw := range paths {
		lo := ResolveGuardPath(raw, cwdRaw)
		if (ld != "" && (lo == ld || strings.HasPrefix(lo, ld+"/") || strings.Contains(lo, ld))) || strings.Contains(lo, "/local-leases/") {
			return sdk.GuardDenyResult("protected: local-leases")
		}
		if mut && rd != "" && (lo == rd || strings.HasPrefix(lo, rd+"/")) && !inWt(lo) {
			return sdk.GuardDenyResult("read-only project checkout")
		}
		if isCoord && mut && inWt(lo) {
			return sdk.GuardDenyResult("coordinator barrier")
		}
	}
	if mut && len(paths) == 0 && cwdRaw != "" {
		cwdNorm := ResolveGuardPath(cwdRaw, "")
		if rd != "" && (cwdNorm == rd || strings.HasPrefix(cwdNorm, rd+"/")) && !inWt(cwdNorm) {
			return sdk.GuardDenyResult("read-only project checkout")
		}
		if isCoord && inWt(cwdNorm) {
			return sdk.GuardDenyResult("coordinator barrier")
		}
	}
	if slices.ContainsFunc(ExpandSegs(CollectCommandSegs(tokens, args), 0), IsWorkspaceReleaseDiscard) {
		return sdk.GuardAskResult("workspace release --discard")
	}
	return sdk.GuardNoMatchResult()
}
