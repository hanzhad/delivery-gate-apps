// Package adoguard implements guard.eval rules for agent-devcontainers-orchestrator.
package adoguard

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

const defaultEngine = "devcontainer-orchestrator"

var (
	protectedPathTokens = []string{
		"/run/devcontainer-orchestrator", "/orchestrator.sock", "/agent-devcontainers-tokens",
		"/state/leases/", "/state/signing/", "/state/auth/", "/.devcontainer/agent-devcontainer/agent.env",
	}
	protectedExtraTokens = []string{"orchestrator.sock", "container_signing"}
	genericHolders       = setOf("agent", "worker", "coordinator", "subagent", "user", "default", "owner", "main", "assistant")
	roSearchTools        = setOf("read_file", "grep_search", "find_by_name", "list_dir", "slot_read", "slot_grep", "slot_glob", "read", "grep", "glob")
	mcpBindTools         = setOf("acquire", "resume", "park", "release", "slot_acquire", "slot_resume", "slot_park", "slot_release")
	coordMutTools        = setOf("slot_write", "slot_edit", "slot_put", "write", "edit", "put")
	slotExecTools        = setOf("slot_exec", "exec")
	cliOperatorBlocked   = setOf("auth-unlock", "auth-lock", "auth-status", "daemon", "pause", "quota", "rescue", "reap", "gc")
	cliSessionBound      = setOf("acquire", "resume", "status", "park", "release", "exec", "read", "write", "edit", "put", "grep", "glob", "diff")
	mutatingCmds         = setOf("rm", "mv", "cp", "tee", "chmod", "chown", "ln", "touch", "mkdir", "rmdir", "truncate", "dd", "install", "patch", "mktemp")
	mutatingGit          = setOf("add", "commit", "apply", "checkout", "switch", "restore", "reset", "clean", "rebase", "merge", "cherry-pick", "revert", "rm", "mv", "push")
	shellOps             = setOf("&&", "||", ";", "|", "&")
	cmdArgKeys           = []string{"CommandLine", "commandLine", "command", "cmd", "argv"}
	pathArgKeys          = []string{"TargetFile", "target_file", "AbsolutePath", "Path", "path", "file_path", "DirectoryPath", "SearchPath", "target_path", "destination", "dest", "source", "src"}
	redirPrefixRe        = regexp.MustCompile(`^(?:[12]?(?:>>|>\|)|&>>?|[12]?>)\S`)
	fdDupRe              = regexp.MustCompile(`^[12]?>&\d+$`)
)

func setOf(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func containsStr(ss []string, x string) bool {
	for _, s := range ss {
		if s == x {
			return true
		}
	}
	return false
}

func hasFlag(ss []string, f string) bool {
	for _, s := range ss {
		if s == f || strings.HasPrefix(s, f+"=") {
			return true
		}
	}
	return false
}

func normToolName(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.LastIndex(s, ":"); idx >= 0 {
		s = s[idx+1:]
	}
	if idx := strings.LastIndex(s, "__"); idx >= 0 {
		s = s[idx+2:]
	}
	if !strings.HasPrefix(s, "mcp_") {
		return s
	}
	for _, k := range []string{
		"slot_acquire", "slot_release", "slot_status", "slot_resume",
		"slot_write", "slot_edit", "slot_exec", "slot_read", "slot_grep", "slot_glob", "slot_diff", "slot_park", "slot_put",
		"acquire", "release", "status", "resume", "write", "edit", "exec", "read", "grep", "glob", "diff", "park", "put",
	} {
		if strings.HasSuffix(s, "_"+k) {
			return k
		}
	}
	return s
}

func hasLeaseTokenKey(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if strings.EqualFold(strings.TrimSpace(k), "lease_token") || hasLeaseTokenKey(val) {
				return true
			}
		}
	case []any:
		for _, item := range x {
			if hasLeaseTokenKey(item) {
				return true
			}
		}
	}
	return false
}

func splitCmdLine(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	esc := false
	for _, r := range s {
		if esc {
			cur.WriteRune(r)
			esc = false
			continue
		}
		if r == '\\' && quote != '\'' {
			esc = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			continue
		}
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// JoinShell quotes shell tokens safely for rewritten_command output.
func JoinShell(toks []string) string {
	quoted := make([]string, len(toks))
	for i, t := range toks {
		if t == "" || strings.ContainsAny(t, " \t\n\"'\\$|&;<>()[]{}") {
			quoted[i] = "'" + strings.ReplaceAll(t, "'", `'\''`) + "'"
		} else {
			quoted[i] = t
		}
	}
	return strings.Join(quoted, " ")
}

func extractTokens(params map[string]any) []string {
	if raw, ok := params["tokens"].([]any); ok && len(raw) > 0 {
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if args, ok := params["args"].(map[string]any); ok {
		for _, k := range cmdArgKeys {
			switch v := args[k].(type) {
			case string:
				if strings.TrimSpace(v) != "" {
					return splitCmdLine(v)
				}
			case []any:
				out := make([]string, 0, len(v))
				for _, item := range v {
					if s, ok := item.(string); ok {
						out = append(out, s)
					}
				}
				if len(out) > 0 {
					return out
				}
			}
		}
	}
	return nil
}

func extractStrings(tokens []string, args any, pathsOnly bool) []string {
	var out []string
	if !pathsOnly {
		out = append(out, tokens...)
	}
	m, ok := args.(map[string]any)
	if !ok {
		return out
	}
	keys := pathArgKeys
	if !pathsOnly {
		keys = append(append([]string{}, pathArgKeys...), cmdArgKeys...)
	}
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				out = append(out, v)
			}
		case []any:
			for _, item := range v {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

func isProtectedPath(lo string) bool {
	for _, tok := range protectedPathTokens {
		if strings.Contains(lo, tok) {
			return true
		}
	}
	base := lo[strings.LastIndex(lo, "/")+1:]
	return lo == "orchestrator.sock" || strings.HasSuffix(lo, "/orchestrator.sock") ||
		strings.Contains(lo, ".devcontainer/agent-devcontainer/agent.env") ||
		strings.HasSuffix(lo, "/state/leases") || strings.HasSuffix(lo, "/state/signing") ||
		strings.HasSuffix(lo, "/state/auth") || strings.HasSuffix(lo, "/agent-devcontainers-tokens") ||
		(strings.HasPrefix(base, "container_signing.") && (strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".pem")))
}

func isMutatingTokens(toks []string) bool {
	var seg []string
	checkSeg := func(s []string) bool {
		if len(s) == 0 {
			return false
		}
		for _, t := range s {
			if t == ">" || t == ">>" || t == ">|" || t == "&>" || (!fdDupRe.MatchString(t) && redirPrefixRe.MatchString(t)) {
				return true
			}
		}
		cmd := strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(s[0], "\\", "/"))), ".exe")
		if mutatingCmds[cmd] {
			return true
		}
		if cmd == "git" {
			for i := 1; i < len(s); i++ {
				if s[i] == "-C" || s[i] == "-c" {
					i++
					continue
				}
				if strings.HasPrefix(s[i], "-") {
					continue
				}
				return mutatingGit[strings.ToLower(s[i])]
			}
		}
		return false
	}
	for _, t := range toks {
		if shellOps[t] {
			if checkSeg(seg) {
				return true
			}
			seg = nil
		} else {
			seg = append(seg, t)
		}
	}
	return checkSeg(seg)
}

func isCLIBin(tok string) bool {
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(tok, "\\", "/"))), ".exe")
	return base == defaultEngine || base == "ado"
}

// Eval evaluates guard.eval parameters against MCP and v2 CLI (/swarm) policies.
func Eval(params map[string]any, tokensDir string) sdk.GuardResult {
	ts := normToolName(strVal(params["tool_name"]))
	tokens := extractTokens(params)
	args := params["args"]
	ctx, _ := params["context"].(map[string]any)
	td := strings.ToLower(strings.TrimRight(strings.ReplaceAll(tokensDir, "\\", "/"), "/"))
	if td == "" && strVal(ctx["state_dir"]) != "" {
		td = strings.ToLower(strings.TrimRight(strings.ReplaceAll(filepath.Join(strVal(ctx["state_dir"]), "agent-devcontainers-tokens"), "\\", "/"), "/"))
	}

	if hasLeaseTokenKey(args) {
		return sdk.GuardDenyResult("secret (lease_token)")
	}
	isRO := roSearchTools[ts]
	for _, raw := range extractStrings(tokens, args, isRO) {
		lo := strings.ReplaceAll(strings.ToLower(raw), "\\", "/")
		if td != "" && (lo == td || strings.HasPrefix(lo, td+"/") || strings.Contains(lo, td)) {
			return sdk.GuardDenyResult("protected lease token")
		}
		if isProtectedPath(lo) {
			return sdk.GuardDenyResult("protected engine state")
		}
		if !isRO {
			for _, tok := range protectedExtraTokens {
				if strings.Contains(lo, tok) {
					return sdk.GuardDenyResult("protected engine state")
				}
			}
		}
	}

	isCoord := boolVal(ctx["is_coordinator"])
	if isCoord && (coordMutTools[ts] || (slotExecTools[ts] && isMutatingTokens(tokens))) {
		return sdk.GuardDenyResult("coordinator barrier")
	}

	if mcpBindTools[ts] {
		if argMap, ok := args.(map[string]any); ok {
			eff := strings.TrimSpace(firstNonEmpty(strVal(ctx["root_session_id"]), strVal(ctx["session_id"])))
			ctxSID := strings.TrimSpace(strVal(ctx["session_id"]))
			if eff == "" {
				return sdk.GuardDenyResult("missing root_session_id for " + ts)
			}
			fields := []string{"holder"}
			if ts == "acquire" || ts == "resume" || ts == "slot_acquire" || ts == "slot_resume" {
				fields = []string{"holder", "session_id"}
			}
			rw := map[string]any{}
			for _, f := range fields {
				rawVal, exists := argMap[f]
				sv := strings.TrimSpace(strVal(rawVal))
				if !exists || rawVal == nil || sv == "" {
					rw[f] = eff
				} else if sv != eff {
					if (ctxSID != "" && sv == ctxSID) || (f == "holder" && genericHolders[strings.ToLower(sv)]) {
						rw[f] = eff
					} else {
						return sdk.GuardDenyResult("foreign " + f + " for " + ts)
					}
				}
			}
			if len(rw) > 0 {
				return sdk.GuardRewriteResult("bind "+ts+" to session", "", rw)
			}
		}
	}

	di := -1
	for i, tok := range tokens {
		if isCLIBin(tok) {
			di = i
			break
		}
	}
	if di >= 0 && di+1 < len(tokens) && isCLIBin(tokens[di+1]) {
		di++
	}
	if di < 0 || di+1 >= len(tokens) {
		return sdk.GuardNoMatchResult()
	}
	subIdx := di + 1
	if tokens[subIdx] == "operator" && subIdx+1 < len(tokens) {
		subIdx++
	}
	sub := strings.ToLower(tokens[subIdx])
	rest := tokens[subIdx+1:]

	if cliOperatorBlocked[sub] {
		return sdk.GuardDenyResult("operator subcommand blocked: " + sub)
	}
	sepIdx := len(rest)
	for i, tk := range rest {
		if tk == "--" {
			sepIdx = i
			break
		}
	}
	if isCoord {
		if sub == "write" || sub == "edit" || sub == "put" {
			return sdk.GuardDenyResult("coordinator barrier")
		}
		if sub == "exec" && sepIdx < len(rest) && isMutatingTokens(rest[sepIdx+1:]) {
			return sdk.GuardDenyResult("coordinator barrier")
		}
	}

	if cliSessionBound[sub] {
		ctxSID := strings.TrimSpace(strVal(ctx["session_id"]))
		rootSID := strings.TrimSpace(strVal(ctx["root_session_id"]))
		workerSID := firstNonEmpty(ctxSID, rootSID)
		holderSID := firstNonEmpty(rootSID, ctxSID)
		if workerSID == "" {
			return sdk.GuardDenyResult("missing session_id for " + sub)
		}
		var sessVals, holdVals []string
		var holdStart, holdEnd int
		hasHoldSpan := false
		for j := 0; j < sepIdx; j++ {
			tk := rest[j]
			switch {
			case tk == "--session":
				val := ""
				if j+1 < sepIdx {
					val = rest[j+1]
					j++
				}
				sessVals = append(sessVals, strings.TrimSpace(val))
			case strings.HasPrefix(tk, "--session="):
				sessVals = append(sessVals, strings.TrimSpace(tk[10:]))
			case tk == "--holder":
				holdStart = j
				val := ""
				if j+1 < sepIdx {
					val = rest[j+1]
					j++
				}
				holdEnd = j + 1
				hasHoldSpan = true
				holdVals = append(holdVals, strings.TrimSpace(val))
			case strings.HasPrefix(tk, "--holder="):
				holdStart, holdEnd, hasHoldSpan = j, j+1, true
				holdVals = append(holdVals, strings.TrimSpace(tk[9:]))
			}
		}
		if len(sessVals) > 1 {
			return sdk.GuardDenyResult("duplicate --session in " + sub)
		}
		if len(sessVals) == 1 && sessVals[0] != workerSID && sessVals[0] != holderSID {
			return sdk.GuardDenyResult("spoofed --session")
		}
		rewriteHolder := false
		if sub == "acquire" {
			if len(holdVals) > 1 {
				return sdk.GuardDenyResult("duplicate --holder in acquire")
			}
			if len(holdVals) == 1 && holdVals[0] != holderSID {
				if holdVals[0] == "" || (ctxSID != "" && holdVals[0] == ctxSID) || genericHolders[strings.ToLower(holdVals[0])] {
					rewriteHolder = true
				} else {
					return sdk.GuardDenyResult("foreign --holder in acquire")
				}
			}
		}
		if len(sessVals) == 0 || rewriteHolder {
			prefix := append([]string{}, tokens[:subIdx+1]...)
			flagPart := append([]string{}, rest[:sepIdx]...)
			if rewriteHolder && hasHoldSpan {
				flagPart = append(append([]string{}, rest[:holdStart]...), append([]string{"--holder", holderSID}, rest[holdEnd:sepIdx]...)...)
			}
			if len(sessVals) == 0 {
				flagPart = append(flagPart, "--session", workerSID)
			}
			rewritten := append(prefix, flagPart...)
			if sepIdx < len(rest) {
				rewritten = append(rewritten, rest[sepIdx:]...)
			}
			return sdk.GuardRewriteResult("inject --session", JoinShell(rewritten), nil)
		}
	}

	if sub == "release" && containsStr(rest[:sepIdx], "--discard") {
		return sdk.GuardAskResult("release --discard")
	}
	if sub == "park" && !hasFlag(rest[:sepIdx], "--reason") {
		return sdk.GuardAskResult("park without --reason")
	}
	if sub == "exec" && hasFlag(rest[:sepIdx], "--lease-token") {
		return sdk.GuardDenyResult("secret (lease_token)")
	}
	return sdk.GuardNoMatchResult()
}
