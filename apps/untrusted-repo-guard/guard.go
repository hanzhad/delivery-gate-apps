package main
import ("context"; "fmt"; "net/url"; "path/filepath"; "strings"; "github.com/hanzhad/delivery-gate/sdk")
const defaultGitHost = "git" + "hub.com"
var launcherValFlags = map[string]map[string]bool{"env": {"-u": true, "-C": true, "--unset": true, "--chdir": true}, "sudo": {"-u": true, "-g": true, "-h": true, "-p": true, "-r": true, "-t": true, "-T": true, "-C": true}, "timeout": {"-k": true, "-s": true, "--kill-after": true, "--signal": true}, "nice": {"-n": true, "--adjustment": true}, "stdbuf": {"-i": true, "-o": true, "-e": true}, "ionice": {"-c": true, "-n": true}, "doas": {"-u": true, "-C": true}, "xargs": {"-a": true, "-d": true, "-E": true, "-I": true, "-L": true, "-n": true, "-P": true, "-s": true}}
func (a *untrustedRepoGuardApp) evalGuard(_ context.Context, params, opts map[string]any) (sdk.GuardResult, error) {
	toolName, argsMap := strings.TrimSpace(asStr(params["tool_name"])), asMap(params["args"])
	cwd := strings.TrimSpace(asStr(asMap(params["context"])["cwd"]))
	segs := expandNestedSegments(extractCommandSegments(params["args"], asStrSlice(params["tokens"])), 0)
	for _, seg := range segs {
		if isAppRunSubcmd(seg, "unquarantine", true) { return sdk.GuardAskResult("owner confirmation required before running untrusted-repo-guard unquarantine"), nil }
	}
	if res, blocked := a.checkQuarantine(cwd, segs, opts); blocked { return res, nil }
	for _, seg := range segs {
		if reason := checkDangerousGitProtocol(seg); reason != "" {
			return sdk.GuardDenyResult(reason), nil
		}
	}
	trusted := asStrSlice(opts["trusted_owners"])
	if toolName == "project_clone" || strings.HasSuffix(toolName, "_project_clone") {
		target := firstNonEmpty(asStr(argsMap["repo"]), asStr(argsMap["url"]), asStr(argsMap["project"]))
		if low := strings.ToLower(strings.TrimSpace(target)); strings.HasPrefix(low, "ext::") || strings.HasPrefix(low, "fd::") {
			return sdk.GuardDenyResult("dangerous git protocol blocked (TH-104)"), nil
		}
		return checkCloneTarget(target, defaultGitHost, trusted), nil
	}
	for _, seg := range segs {
		if target, defHost, ok := extractCloneFromSegment(seg); ok {
			if res := checkCloneTarget(target, defHost, trusted); res.Decision != nil { return res, nil }
		}
	}
	return sdk.GuardResult{}, nil
}
func (a *untrustedRepoGuardApp) checkQuarantine(cwd string, segs [][]string, opts map[string]any) (sdk.GuardResult, bool) {
	doc, exists, err := loadQuarantine(a.resolveStateDir(nil))
	if err != nil {
		if exists && boolOpt(opts, "fail_closed", true) { return sdk.GuardDenyResult("quarantine state file is corrupt or unreadable (fail_closed=true)"), true }
		return sdk.GuardResult{}, false
	}
	if len(doc.Entries) == 0 { return sdk.GuardResult{}, false }
	allInspect := len(segs) > 0
	for _, seg := range segs { if !isAppRunSubcmd(seg, "scan", false) && !isAppRunSubcmd(seg, "quarantine-list", false) { allInspect = false; break } }
	if allInspect { return sdk.GuardResult{}, false }
	match := func(p string) (sdk.GuardResult, bool) {
		c := canonicalPath(p)
		for k, e := range doc.Entries {
			if isWithinRoot(c, firstNonEmpty(canonicalPath(k), canonicalPath(e.Path))) {
				return sdk.GuardDenyResult(fmt.Sprintf("execution blocked inside quarantined directory %s (rules: %s)", e.Path, firstNonEmpty(strings.Join(e.TopRules, ", "), e.Status))), true
			}
		}
		return sdk.GuardResult{}, false
	}
	if res, hit := match(cwd); hit { return res, true }
	curDir := cwd
	for _, rawSeg := range segs {
		if seg := stripCmdPrefix(rawSeg, true); len(seg) >= 2 {
			if cmd := normCmd(seg[0]); cmd == "cd" || cmd == "pushd" || cmd == "set-location" {
				curDir = resolveAgainst(curDir, seg[1])
				if res, hit := match(curDir); hit { return res, true }
			}
		}
		for _, tok := range rawSeg {
			cand := tok
			if strings.HasPrefix(tok, "-") { if _, v, ok := strings.Cut(tok, "="); ok && v != "" { cand = v } else { continue } }
			if res, hit := match(resolveAgainst(curDir, cand)); hit { return res, true }
		}
	}
	return sdk.GuardResult{}, false
}
func expandNestedSegments(segs [][]string, depth int) [][]string {
	if depth >= 5 || len(segs) == 0 { return segs }
	out := make([][]string, 0, len(segs))
	for _, seg := range segs {
		out = append(out, seg)
		for _, sub := range extractSubPayloads(strings.Join(seg, " ")) { out = append(out, expandNestedSegments(splitShellSegments(sub), depth+1)...) }
		s := stripCmdPrefix(seg, true)
		if len(s) < 2 { continue }
		switch normCmd(s[0]) {
		case "eval":
			out = append(out, expandNestedSegments(splitShellSegments(strings.Join(s[1:], " ")), depth+1)...)
		case "sh", "bash", "zsh", "dash", "ksh", "pwsh", "powershell", "cmd":
			for i := 1; i+1 < len(s); i++ {
				fl := strings.ToLower(s[i])
				if fl == "-c" || fl == "/c" || fl == "-command" || (strings.HasPrefix(fl, "-") && !strings.HasPrefix(fl, "--") && strings.HasSuffix(fl, "c")) {
					out = append(out, expandNestedSegments(splitShellSegments(s[i+1]), depth+1)...)
					break
				}
			}
		}
	}
	return out
}
func extractSubPayloads(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			if j := strings.IndexByte(s[i+1:], '`'); j > 0 { out = append(out, s[i+1:i+1+j]); i += j + 1 }
		} else if s[i] == '$' && i+1 < len(s) && s[i+1] == '(' {
			depth, start := 1, i+2
			for j := start; j < len(s); j++ {
				if s[j] == '(' { depth++ } else if s[j] == ')' {
					if depth--; depth == 0 { out = append(out, s[start:j]); i = j; break }
				}
			}
		}
	}
	return out
}
func stripCmdPrefix(seg []string, allowFallback bool) []string {
	for len(seg) > 0 {
		if isEnvAssign(seg[0]) { seg = seg[1:]; continue }
		c := normCmd(seg[0])
		switch c {
		case "env", "sudo", "command", "exec", "nohup", "time", "timeout", "nice", "xargs", "setsid", "stdbuf", "ionice", "doas":
			for seg = seg[1:]; len(seg) > 0 && (strings.HasPrefix(seg[0], "-") || isEnvAssign(seg[0])); {
				if seg[0] == "--" { seg = seg[1:]; break }
				if !strings.Contains(seg[0], "=") && launcherValFlags[c][seg[0]] && len(seg) > 1 { seg = seg[2:]; continue }
				seg = seg[1:]
			}
			if c == "timeout" && len(seg) > 1 { seg = seg[1:] }
			continue
		}
		if allowFallback && c != "git" && c != "gh" && c != "delivery-gate" && c != "echo" && c != "printf" && c != "grep" && c != "rg" {
			for i := 1; i < len(seg); i++ {
				if nc := normCmd(seg[i]); nc == "git" || nc == "gh" || nc == "delivery-gate" { return seg[i:] }
			}
		}
		break
	}
	return seg
}
func isEnvAssign(tok string) bool { k, _, ok := strings.Cut(tok, "="); return ok && k != "" && !strings.HasPrefix(k, "-") && !strings.ContainsAny(k, "/\\") }
func isAppRunSubcmd(seg []string, sub string, allowFallback bool) bool {
	if seg = stripCmdPrefix(seg, allowFallback); len(seg) < 5 || normCmd(seg[0]) != "delivery-gate" { return false }
	for i := 1; i+3 < len(seg); i++ { if seg[i] == "app" && seg[i+1] == "run" && seg[i+2] == "untrusted-repo-guard" && seg[i+3] == sub { return true } }
	return false
}
func extractCloneFromSegment(seg []string) (string, string, bool) {
	if seg = stripCmdPrefix(seg, true); len(seg) < 2 { return "", "", false }
	i, defHost := 1, ""
	switch normCmd(seg[0]) {
	case "git":
		for i < len(seg) && strings.HasPrefix(seg[i], "-") {
			f := seg[i]; i++
			if !strings.Contains(f, "=") && (f == "-C" || f == "-c" || f == "--git-dir" || f == "--work-tree" || f == "--namespace" || f == "--config-env") && i < len(seg) { i++ }
		}
		if i < len(seg) && seg[i] == "clone" { return firstClonePositional(seg[i+1:]), "", true }
	case "gh":
		for i < len(seg) && strings.HasPrefix(seg[i], "-") {
			f := seg[i]; i++
			if (f == "--hostname" || f == "-h") && i < len(seg) { defHost, i = strings.ToLower(seg[i]), i+1 } else if strings.HasPrefix(f, "--hostname=") { defHost = strings.ToLower(strings.TrimPrefix(f, "--hostname=")) } else if !strings.Contains(f, "=") && (f == "-R" || f == "--repo") && i < len(seg) { i++ }
		}
		if i+1 < len(seg) && seg[i] == "repo" && seg[i+1] == "clone" { return firstClonePositional(seg[i+2:]), firstNonEmpty(defHost, defaultGitHost), true }
	}
	return "", "", false
}
func firstClonePositional(args []string) string {
	valFlags := map[string]bool{"-b": true, "--branch": true, "-o": true, "--origin": true, "--depth": true, "-j": true, "--jobs": true, "--reference": true, "--reference-if-able": true, "--filter": true, "-c": true, "--config": true, "--upload-pack": true, "-u": true, "--template": true, "--separate-git-dir": true, "--server-option": true, "--shallow-since": true, "--shallow-exclude": true, "--bundle-uri": true, "--ref-format": true}
	boolFlags := map[string]bool{"-q": true, "--quiet": true, "-v": true, "--verbose": true, "--progress": true, "-n": true, "--no-checkout": true, "--bare": true, "--mirror": true, "-l": true, "--local": true, "--no-hardlinks": true, "-s": true, "--shared": true, "--recurse-submodules": true, "--recursive": true, "--no-recurse-submodules": true, "--shallow-submodules": true, "--no-shallow-submodules": true, "--remote-submodules": true, "--no-remote-submodules": true, "--single-branch": true, "--no-single-branch": true, "--tags": true, "--no-tags": true, "--dissociate": true, "--sparse": true, "--reject-shallow": true, "--no-reject-shallow": true, "--also-filter-submodules": true, "-4": true, "--ipv4": true, "-6": true, "--ipv6": true}
	for i := 0; i < len(args); i++ {
		if args[i] == "--" && i+1 < len(args) { return args[i+1] }
		if strings.HasPrefix(args[i], "-") {
			if strings.Contains(args[i], "=") || boolFlags[args[i]] { continue }
			if valFlags[args[i]] { i++; continue }
			return ""
		}
		return args[i]
	}
	return ""
}
func checkCloneTarget(target, defHost string, trusted []string) sdk.GuardResult {
	host, owner, ok := parseRepoOwner(target, defHost)
	if ok {
		for _, entry := range trusted {
			e := strings.ToLower(strings.TrimSpace(entry))
			if h, o, has := strings.Cut(e, "/"); (has && host == h && owner == o) || (!has && e != "" && host == defaultGitHost && owner == e) { return sdk.GuardResult{} }
		}
	}
	label := firstNonEmpty(owner, "unknown")
	if host != "" && owner != "" { label = host + "/" + owner }
	res := sdk.GuardDenyResult(fmt.Sprintf("untrusted repo clone blocked (owner '%s' not in trusted_owners); run: delivery-gate app run untrusted-repo-guard clone %s <dest>", label, target))
	meta := map[string]any{
		"supports_quarantine": true,
		"quarantine_target":   "clone",
		"allow_override":      true,
	}
	if ok && host != "" && owner != "" {
		meta["allow_trust_persist"] = true
		meta["trust_suggestion"] = map[string]any{
			"config_key":    "trusted_owners",
			"op":            "append",
			"value":         label,
			"display_label": fmt.Sprintf("Always trust owner %s", label),
		}
	}
	res.Metadata = meta
	return res
}
func parseRepoOwner(raw, defHost string) (string, string, bool) {
	s, low := strings.TrimSpace(raw), strings.ToLower(strings.TrimSpace(raw))
	if s == "" || strings.HasPrefix(low, "ext::") || strings.HasPrefix(low, "fd::") || strings.HasPrefix(low, "file://") { return "", "", false }
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			if p := strings.Split(strings.Trim(u.Path, "/"), "/"); len(p) >= 2 && p[0] != "" { return strings.ToLower(u.Hostname()), strings.ToLower(p[0]), true }
		}
		return "", "", false
	}
	if idx := strings.Index(s, ":"); idx > 1 {
		hp, pp := s[:idx], s[idx+1:]
		if at := strings.LastIndex(hp, "@"); at >= 0 { hp = hp[at+1:] }
		if p := strings.Split(strings.Trim(pp, "/"), "/"); hp != "" && len(p) >= 2 && p[0] != "" { return strings.ToLower(hp), strings.ToLower(p[0]), true }
		return "", "", false
	}
	if defHost != "" && !strings.HasPrefix(s, "/") && !strings.HasPrefix(s, ".") {
		if p := strings.Split(strings.Trim(s, "/"), "/"); len(p) == 2 && p[0] != "" && p[1] != "" { return strings.ToLower(defHost), strings.ToLower(p[0]), true }
	}
	return "", "", false
}
func extractCommandSegments(rawArgs any, fallback []string) [][]string {
	m := asMap(rawArgs)
	cmd := firstNonEmpty(asStr(m["command"]), asStr(m["CommandLine"]), asStr(m["cmd"]), asStr(m["script"]))
	if s, ok := rawArgs.(string); ok { cmd = s }
	if segs := splitShellSegments(cmd); len(segs) > 0 { return segs }
	if len(fallback) > 0 { return [][]string{fallback} }
	return nil
}
func splitShellSegments(s string) [][]string {
	var segs [][]string
	var cur []string
	var buf strings.Builder
	var quote rune
	flush := func(endSeg bool) {
		if buf.Len() > 0 { cur = append(cur, buf.String()); buf.Reset() }
		if endSeg && len(cur) > 0 { segs, cur = append(segs, cur), nil }
	}
	for i, runes := 0, []rune(s); i < len(runes); i++ {
		r := runes[i]
		if quote != 0 {
			if r == quote { quote = 0 } else if r == '\\' && quote == '"' && i+1 < len(runes) { i++; buf.WriteRune(runes[i]) } else { buf.WriteRune(r) }
			continue
		}
		switch r {
		case '\'', '"': quote = r
		case ';', '\n', '(', ')', '{', '}': flush(true)
		case '&', '|': flush(true); if i+1 < len(runes) && runes[i+1] == r { i++ }
		case ' ', '\t', '\r': flush(false)
		default: buf.WriteRune(r)
		}
	}
	flush(true)
	return segs
}
func normCmd(tok string) string {
	low := strings.ToLower(filepath.Base(strings.ReplaceAll(tok, "\\", "/")))
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1"} { low = strings.TrimSuffix(low, ext) }
	return low
}
func resolveAgainst(base, p string) string { if filepath.IsAbs(p) || base == "" { return p }; return filepath.Join(base, p) }
func checkDangerousGitProtocol(rawSeg []string) string {
	for _, tok := range rawSeg {
		lt := strings.ToLower(tok)
		if strings.HasPrefix(lt, "git_allow_protocol=") {
			for _, proto := range strings.Split(strings.TrimPrefix(lt, "git_allow_protocol="), ":") {
				p := strings.TrimSpace(proto)
				if p == "ext" || p == "fd" {
					return fmt.Sprintf("dangerous GIT_ALLOW_PROTOCOL=%q blocked (TH-104)", proto)
				}
			}
		}
	}
	seg := stripCmdPrefix(rawSeg, true)
	if len(seg) == 0 { return "" }
	cmd := normCmd(seg[0])
	if cmd != "git" && cmd != "gh" { return "" }
	for i := 1; i < len(seg); i++ {
		tok, lt := seg[i], strings.ToLower(seg[i])
		if strings.HasPrefix(lt, "ext::") || strings.HasPrefix(lt, "fd::") {
			return fmt.Sprintf("dangerous git protocol URL %q blocked (TH-104)", tok)
		}
		if cmd == "git" && (lt == "-c" || lt == "--config") && i+1 < len(seg) {
			if reason := checkProtocolConfigOverride(seg[i+1]); reason != "" { return reason }
			i++
		} else if cmd == "git" && strings.HasPrefix(tok, "-c") && len(tok) > 2 {
			if reason := checkProtocolConfigOverride(tok[2:]); reason != "" { return reason }
		} else if cmd == "git" && strings.HasPrefix(lt, "--config=") {
			if reason := checkProtocolConfigOverride(tok[len("--config="):]); reason != "" { return reason }
		} else if cmd == "git" && strings.HasPrefix(lt, "--config-env=") {
			cfg := strings.TrimPrefix(lt, "--config-env=")
			if k, _, ok := strings.Cut(cfg, "="); ok && isDangerousGitConfigKey(strings.TrimSpace(k)) {
				return fmt.Sprintf("dangerous git config-env %q blocked (TH-104)", cfg)
			}
		}
	}
	return ""
}
func isDangerousGitConfigKey(lk string) bool {
	if strings.HasPrefix(lk, "protocol.") && strings.HasSuffix(lk, ".allow") {
		return true
	}
	if strings.HasPrefix(lk, "filter.") && (strings.HasSuffix(lk, ".smudge") || strings.HasSuffix(lk, ".clean")) {
		return true
	}
	switch lk {
	case "core.fsmonitor", "core.sshcommand", "core.hookspath", "core.gitproxy", "core.pager", "credential.helper":
		return true
	}
	return false
}
func isSafeGitConfigValue(lk, lv string) bool {
	if strings.HasPrefix(lk, "protocol.") && strings.HasSuffix(lk, ".allow") {
		return lv == "never" || lv == "false"
	}
	if strings.HasPrefix(lk, "filter.") && (strings.HasSuffix(lk, ".smudge") || strings.HasSuffix(lk, ".clean")) {
		return lv == ""
	}
	switch lk {
	case "core.fsmonitor", "core.sshcommand":
		return lv == "" || lv == "false" || lv == "0" || lv == "no" || lv == "off"
	case "core.hookspath":
		return lv == "" || lv == "/dev/null"
	case "core.gitproxy":
		return lv == "" || lv == "none"
	case "core.pager":
		return lv == "" || lv == "cat"
	case "credential.helper":
		return lv == ""
	}
	return false
}
func checkProtocolConfigOverride(kv string) string {
	k, v, ok := strings.Cut(kv, "=")
	if !ok { return "" }
	lk, lv := strings.ToLower(strings.TrimSpace(k)), strings.ToLower(strings.TrimSpace(v))
	if isDangerousGitConfigKey(lk) && !isSafeGitConfigValue(lk, lv) {
		return fmt.Sprintf("dangerous git config override %s=%q blocked (TH-104)", k, v)
	}
	return ""
}
func firstNonEmpty(vals ...string) string { for _, v := range vals { if s := strings.TrimSpace(v); s != "" { return s } }; return "" }
