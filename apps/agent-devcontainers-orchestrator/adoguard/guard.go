// Package adoguard implements guard.eval rules for agent-devcontainers-orchestrator.
package adoguard

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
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
	mcpBindTools         = setOf("acquire", "resume", "renew", "park", "release", "slot_acquire", "slot_resume", "slot_renew", "slot_park", "slot_release")
	mcpSessionTools      = setOf("exec", "write", "edit", "put", "read", "grep", "glob", "diff", "slot_exec", "slot_write", "slot_edit", "slot_put", "slot_read", "slot_grep", "slot_glob", "slot_diff", "slot_status")
	coordMutTools        = setOf("slot_write", "slot_edit", "slot_put", "write", "edit", "put")
	slotExecTools        = setOf("slot_exec", "exec")
	cliOperatorBlocked   = setOf("auth-unlock", "auth-lock", "auth-status", "core", "quiesce", "daemon", "pause", "quota", "rescue", "reap", "gc")
	cliSessionBound      = setOf("acquire", "resume", "renew", "status", "park", "release", "exec", "read", "write", "edit", "put", "grep", "glob", "diff")
	mutatingCmds         = setOf("rm", "mv", "cp", "tee", "chmod", "chown", "ln", "touch", "mkdir", "rmdir", "truncate", "dd", "install", "patch", "mktemp")
	mutatingGit          = setOf("add", "commit", "apply", "checkout", "switch", "restore", "reset", "clean", "rebase", "merge", "cherry-pick", "revert", "rm", "mv", "push")
	shellBins            = setOf("sh", "bash", "dash", "zsh")
	shellOps             = setOf("&&", "||", ";", "|", "&")
	execValFlags         = setOf("--session", "--holder", "--cwd", "--timeout", "--slot", "--project")
	cmdArgKeys           = []string{"CommandLine", "commandLine", "command", "cmd", "argv"}
	pathArgKeys          = []string{"TargetFile", "target_file", "AbsolutePath", "Path", "path", "file_path", "DirectoryPath", "SearchPath", "target_path", "destination", "dest", "source", "src"}
	redirPrefixRe        = regexp.MustCompile(`^(?:[12]?(?:>>|>\|)|&>>?|[12]?>)\S`)
	fdDupRe              = regexp.MustCompile(`^[12]?>&\d+$`)
	pyBinRe              = regexp.MustCompile(`(?i)^python(?:3(?:\.\d+)?)?$`)
)

func setOf(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func strVal(v any) string { s, _ := v.(string); return s }
func boolVal(v any) bool  { b, _ := v.(bool); return b }
func baseLower(t string) string {
	return strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(t, "\\", "/"))), ".exe")
}
func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
func hasFlag(ss []string, f string) bool {
	return slices.ContainsFunc(ss, func(s string) bool { return s == f || strings.HasPrefix(s, f+"=") })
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
		"slot_write", "slot_edit", "slot_exec", "slot_read", "slot_grep", "slot_glob", "slot_diff", "slot_park", "slot_put", "slot_renew",
		"acquire", "release", "status", "resume", "renew", "write", "edit", "exec", "read", "grep", "glob", "diff", "park", "put",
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
		return slices.ContainsFunc(x, hasLeaseTokenKey)
	}
	return false
}

func splitCmdLine(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	esc := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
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
			flush()
			continue
		}
		if r == ';' || r == '|' || r == '&' {
			flush()
			if (r == '&' || r == '|') && len(out) > 0 && out[len(out)-1] == string(r) {
				out[len(out)-1] = string(r) + string(r)
			} else {
				out = append(out, string(r))
			}
			continue
		}
		cur.WriteRune(r)
	}
	flush()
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
	asStrings := func(raw []any) []string {
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	if raw, ok := params["tokens"].([]any); ok && len(raw) > 0 {
		if out := asStrings(raw); len(out) > 0 {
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
				if out := asStrings(v); len(out) > 0 {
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
	if slices.ContainsFunc(protectedPathTokens, func(tok string) bool { return strings.Contains(lo, tok) }) {
		return true
	}
	base := lo[strings.LastIndex(lo, "/")+1:]
	return lo == "orchestrator.sock" || strings.HasSuffix(lo, "/orchestrator.sock") ||
		strings.Contains(lo, ".devcontainer/agent-devcontainer/agent.env") ||
		strings.HasSuffix(lo, "/state/leases") || strings.HasSuffix(lo, "/state/signing") ||
		strings.HasSuffix(lo, "/state/auth") || strings.HasSuffix(lo, "/agent-devcontainers-tokens") ||
		(strings.HasPrefix(base, "container_signing.") && (strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".pem")))
}

func splitShellSegs(toks []string) ([][]string, []string) {
	var segs [][]string
	var ops, cur []string
	for _, t := range toks {
		if shellOps[t] {
			segs, ops, cur = append(segs, cur), append(ops, t), nil
		} else {
			cur = append(cur, t)
		}
	}
	return append(segs, cur), ops
}

func unwrapSeg(toks []string) ([]string, [][]string) {
	cur := append([]string{}, toks...)
	for range 8 {
		if len(cur) == 0 {
			return nil, nil
		}
		exe := baseLower(cur[0])
		if exe == "env" {
			i := 1
			for i < len(cur) && (strings.HasPrefix(cur[i], "-") || (strings.Contains(cur[i], "=") && !strings.HasPrefix(cur[i], "="))) {
				if cur[i] == "-u" || cur[i] == "--unset" || cur[i] == "-C" || cur[i] == "--chdir" {
					i += 2
				} else if (cur[i] == "-S" || cur[i] == "--split-string") && i+1 < len(cur) {
					cur, i = append(splitCmdLine(cur[i+1]), cur[i+2:]...), -1
					break
				} else {
					i++
				}
			}
			if i >= 0 {
				cur = cur[min(i, len(cur)):]
			}
			continue
		}
		if shellBins[exe] {
			i := 1
			for i < len(cur) && cur[i] != "--" {
				if cur[i] == "-o" || cur[i] == "+o" {
					i += 2
				} else if strings.HasPrefix(cur[i], "-") && !strings.HasPrefix(cur[i], "--") && strings.Contains(cur[i][1:], "c") && i+1 < len(cur) {
					inner, _ := splitShellSegs(splitCmdLine(cur[i+1]))
					return nil, inner
				} else if len(cur[i]) > 1 && (cur[i][0] == '-' || cur[i][0] == '+') {
					i++
				} else {
					break
				}
			}
			if i < len(cur) && cur[i] == "--" {
				i++
			}
			cur = cur[min(i, len(cur)):]
			continue
		}
		break
	}
	return cur, nil
}

func isSegMutating(toks []string) bool {
	s, inner := unwrapSeg(toks)
	if inner != nil {
		return slices.ContainsFunc(inner, isSegMutating)
	}
	if len(s) == 0 {
		return false
	}
	if slices.ContainsFunc(s, func(t string) bool {
		return t == ">" || t == ">>" || t == ">|" || t == "&>" || (!fdDupRe.MatchString(t) && redirPrefixRe.MatchString(t))
	}) {
		return true
	}
	cmd := baseLower(s[0])
	if mutatingCmds[cmd] {
		return true
	}
	if (cmd == "sed" || cmd == "perl" || cmd == "awk") && slices.ContainsFunc(s[1:], func(a string) bool { return strings.HasPrefix(a, "-i") }) {
		return true
	}
	if cmd == "git" {
		for i := 1; i < len(s); i++ {
			if s[i] == "-C" || s[i] == "-c" {
				i++
			} else if !strings.HasPrefix(s[i], "-") {
				return mutatingGit[strings.ToLower(s[i])]
			}
		}
	}
	if pyBinRe.MatchString(cmd) && slices.Contains(s[1:], "-c") {
		joined := strings.Join(s, " ")
		return slices.ContainsFunc([]string{"write", "open(", "unlink", "rmdir", "mkdir", "replace(", "rename(", "rmtree", "chmod"}, func(k string) bool { return strings.Contains(joined, k) })
	}
	return (cmd == "node" || cmd == "ruby" || cmd == "perl") && (slices.Contains(s[1:], "-e") || slices.Contains(s[1:], "-p"))
}

func isMutatingTokens(toks []string) bool {
	segs, _ := splitShellSegs(toks)
	return slices.ContainsFunc(segs, isSegMutating)
}

func execInnerTokens(rest []string, sepIdx int) []string {
	if sepIdx < len(rest) {
		return rest[sepIdx+1:]
	}
	skippedSlot := false
	for i := 0; i < len(rest); i++ {
		if rest[i] == "--slot" || strings.HasPrefix(rest[i], "--slot=") {
			skippedSlot = true
		}
		if execValFlags[rest[i]] {
			i++
		} else if !strings.HasPrefix(rest[i], "-") {
			if !skippedSlot {
				skippedSlot = true
			} else {
				return rest[i:]
			}
		}
	}
	return nil
}

func isCLIBin(tok string) bool { b := baseLower(tok); return b == defaultEngine || b == "ado" }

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
		if isProtectedPath(lo) || (!isRO && slices.ContainsFunc(protectedExtraTokens, func(tok string) bool { return strings.Contains(lo, tok) })) {
			return sdk.GuardDenyResult("protected engine state")
		}
	}

	isCoord := boolVal(ctx["is_coordinator"])
	if isCoord && (coordMutTools[ts] || (slotExecTools[ts] && isMutatingTokens(tokens))) {
		return sdk.GuardDenyResult("coordinator barrier")
	}

	if mcpBindTools[ts] || mcpSessionTools[ts] || strings.HasPrefix(ts, "slot_") {
		argMap, _ := args.(map[string]any)
		eff := strings.TrimSpace(firstNonEmpty(strVal(ctx["root_session_id"]), strVal(ctx["session_id"])))
		ctxSID := strings.TrimSpace(strVal(ctx["session_id"]))
		if eff == "" {
			return sdk.GuardDenyResult("missing root_session_id for " + ts)
		}
		fields := []string{"session_id"}
		if mcpBindTools[ts] {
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
		if (ts == "acquire" || ts == "slot_acquire") && strings.EqualFold(strings.TrimSpace(strVal(argMap["slot_class"])), "dedicated") {
			return sdk.GuardAskResult("dedicated slot acquisition requires owner approval")
		}
		if len(rw) > 0 {
			return guardRewriteResult("bind "+ts+" to session", "", rw)
		}
	}

	segs, ops := splitShellSegs(tokens)
	rebuilt := make([][]string, len(segs))
	anyRewrite := false
	var firstAsk *sdk.GuardDecision
	for idx, seg := range segs {
		rebuilt[idx] = seg
		res, rwSeg := evalCLISegment(seg, ctx, isCoord)
		if res.Decision == nil {
			continue
		}
		switch res.Decision.Action {
		case "deny":
			return res
		case "ask":
			if firstAsk == nil {
				firstAsk = res.Decision
			}
		case "rewrite":
			anyRewrite, rebuilt[idx] = true, rwSeg
		}
	}
	if firstAsk != nil {
		return sdk.GuardResult{Decision: firstAsk}
	}
	if anyRewrite {
		var parts []string
		for i, seg := range rebuilt {
			parts = append(parts, JoinShell(seg))
			if i < len(ops) {
				parts = append(parts, ops[i])
			}
		}
		return guardRewriteResult("inject --session", strings.Join(parts, " "), nil)
	}
	return sdk.GuardResult{}
}

func evalCLISegment(tokens []string, ctx map[string]any, isCoord bool) (sdk.GuardResult, []string) {
	di := slices.IndexFunc(tokens, isCLIBin)
	if di >= 0 && di+1 < len(tokens) && isCLIBin(tokens[di+1]) {
		di++
	}
	if di < 0 || di+1 >= len(tokens) {
		return sdk.GuardResult{}, tokens
	}
	subIdx := di + 1
	if tokens[subIdx] == "operator" && subIdx+1 < len(tokens) {
		subIdx++
	}
	sub, rest := strings.ToLower(tokens[subIdx]), tokens[subIdx+1:]
	if cliOperatorBlocked[sub] {
		return sdk.GuardDenyResult("operator subcommand blocked: " + sub), tokens
	}
	sepIdx := slices.Index(rest, "--")
	if sepIdx < 0 {
		sepIdx = len(rest)
	}
	if isCoord && (sub == "write" || sub == "edit" || sub == "put" || (sub == "exec" && isMutatingTokens(execInnerTokens(rest, sepIdx)))) {
		return sdk.GuardDenyResult("coordinator barrier"), tokens
	}
	if sub == "exec" && hasFlag(rest[:sepIdx], "--lease-token") {
		return sdk.GuardDenyResult("secret (lease_token)"), tokens
	}
	var pendingRewrite []string
	if cliSessionBound[sub] {
		ctxSID, rootSID := strings.TrimSpace(strVal(ctx["session_id"])), strings.TrimSpace(strVal(ctx["root_session_id"]))
		workerSID, holderSID := firstNonEmpty(ctxSID, rootSID), firstNonEmpty(rootSID, ctxSID)
		if workerSID == "" {
			return sdk.GuardDenyResult("missing session_id for " + sub), tokens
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
					val, j = rest[j+1], j+1
				}
				sessVals = append(sessVals, strings.TrimSpace(val))
			case strings.HasPrefix(tk, "--session="):
				sessVals = append(sessVals, strings.TrimSpace(tk[10:]))
			case tk == "--holder":
				holdStart = j
				val := ""
				if j+1 < sepIdx {
					val, j = rest[j+1], j+1
				}
				holdEnd, hasHoldSpan = j+1, true
				holdVals = append(holdVals, strings.TrimSpace(val))
			case strings.HasPrefix(tk, "--holder="):
				holdStart, holdEnd, hasHoldSpan = j, j+1, true
				holdVals = append(holdVals, strings.TrimSpace(tk[9:]))
			}
		}
		if len(sessVals) > 1 {
			return sdk.GuardDenyResult("duplicate --session in " + sub), tokens
		}
		if len(sessVals) == 1 && sessVals[0] != workerSID && sessVals[0] != holderSID {
			return sdk.GuardDenyResult("spoofed --session"), tokens
		}
		rewriteHolder := false
		if sub == "acquire" {
			if len(holdVals) > 1 {
				return sdk.GuardDenyResult("duplicate --holder in acquire"), tokens
			}
			if len(holdVals) == 1 && holdVals[0] != holderSID {
				if holdVals[0] == "" || (ctxSID != "" && holdVals[0] == ctxSID) || genericHolders[strings.ToLower(holdVals[0])] {
					rewriteHolder = true
				} else {
					return sdk.GuardDenyResult("foreign --holder in acquire"), tokens
				}
			}
		}
		if len(sessVals) == 0 || rewriteHolder {
			flagPart := append([]string{}, rest[:sepIdx]...)
			if rewriteHolder && hasHoldSpan {
				flagPart = append(append([]string{}, rest[:holdStart]...), append([]string{"--holder", holderSID}, rest[holdEnd:sepIdx]...)...)
			}
			if len(sessVals) == 0 {
				flagPart = append(flagPart, "--session", workerSID)
			}
			pendingRewrite = append(append([]string{}, tokens[:subIdx+1]...), flagPart...)
			if sepIdx < len(rest) {
				pendingRewrite = append(pendingRewrite, rest[sepIdx:]...)
			}
		}
	}
	if sub == "acquire" {
		for j := 0; j < sepIdx; j++ {
			tk := rest[j]
			if tk == "--slot-class" && j+1 < sepIdx && strings.EqualFold(strings.TrimSpace(rest[j+1]), "dedicated") {
				return sdk.GuardAskResult("dedicated slot acquisition requires owner approval"), tokens
			}
			if strings.HasPrefix(tk, "--slot-class=") && strings.EqualFold(strings.TrimSpace(tk[13:]), "dedicated") {
				return sdk.GuardAskResult("dedicated slot acquisition requires owner approval"), tokens
			}
		}
	}
	if sub == "release" && slices.Contains(rest[:sepIdx], "--discard") {
		return sdk.GuardAskResult("release --discard"), tokens
	}
	if sub == "park" && !hasFlag(rest[:sepIdx], "--reason") {
		return sdk.GuardAskResult("park without --reason"), tokens
	}
	if len(pendingRewrite) > 0 {
		return guardRewriteResult("inject --session", JoinShell(pendingRewrite), nil), pendingRewrite
	}
	return sdk.GuardResult{}, tokens
}

func guardRewriteResult(reason, rewrittenCmd string, rewrittenArgs map[string]any) sdk.GuardResult {
	d := &sdk.GuardDecision{Action: "rewrite", Reason: reason, RewrittenArgs: rewrittenArgs}
	if rewrittenCmd != "" {
		d.RewrittenCommand = &rewrittenCmd
	}
	return sdk.GuardResult{Decision: d}
}
