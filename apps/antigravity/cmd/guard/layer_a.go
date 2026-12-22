package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

type shellTok struct {
	text   string
	quoted bool
}

var (
	pyRe         = regexp.MustCompile(`^python(?:3(?:\.\d+)?)?$`)
	redirRe      = regexp.MustCompile(`^(?:[12]?>>?|&>)\S`)
	fdDupRe      = regexp.MustCompile(`^[12]?>&\d+$`)
	gcRe         = regexp.MustCompile(`(?:^|[/\\'"(\s=])\.gemini/config/plugins/delivery-gate(?:[/\\'"\s)]|$)`)
	dgSubRe      = regexp.MustCompile(`(?:^|[/\\'"(\s=:])\.delivery-gate(?:[/\\]([^'"\s),;]+)|$|[/\\'"\s),;])`)
	envAssignRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	homeVarRe    = regexp.MustCompile(`(?i)\$\{HOME\}|\$HOME(?:/|\\|$)|\$env:USERPROFILE(?:/|\\|$)|%USERPROFILE%`)
	dgHomeVarRe  = regexp.MustCompile(`(?i)\$\{DELIVERY_GATE_HOME\}|\$DELIVERY_GATE_HOME(?:/|\\|$)|\$env:DELIVERY_GATE_HOME(?:/|\\|$)|%DELIVERY_GATE_HOME%`)
	multiSlashRe = regexp.MustCompile(`/+`)

	extList    = []string{".exe", ".cmd", ".bat", ".ps1", ".sh", ".py"}
	shSet      = setOf("bash", "sh", "dash", "zsh")
	pwSet      = setOf("pwsh", "powershell")
	opsSet     = setOf("&&", "||", ";", "|", "&", "\n")
	redirOps   = setOf(">", ">>", ">|", "&>", "1>", "2>", "1>>", "2>>")
	mutTools   = setOf("write_file", "edit_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "delete_file", "move_file", "create_file", "notebook_edit")
	pathKeys   = []string{"TargetFile", "target_file", "Path", "path", "file_path", "AbsolutePath", "DirectoryPath", "SearchPath", "SearchDirectory", "target_path", "destination", "dest", "source", "src"}
	mutCmds    = setOf("rm", "mv", "cp", "tee", "chmod", "chown", "ln", "touch", "mkdir", "rmdir", "truncate", "dd", "install", "patch", "mktemp", "set-content", "add-content", "out-file", "remove-item", "move-item", "copy-item", "new-item", "rename-item", "clear-content", "del", "erase", "rd", "copy", "move", "ren", "rename")
	mutGit     = setOf("add", "commit", "apply", "checkout", "switch", "restore", "reset", "clean", "rebase", "merge", "cherry-pick", "revert", "rm", "mv", "push")
	envOK      = setOf(".env.example", ".env.sample", ".env.template")
	pwValFlags = setOf("-executionpolicy", "-ep", "-windowstyle", "-w", "-outputformat", "-of", "-inputformat", "-if", "-workingdirectory", "-wd", "-configurationname", "-settingsfile", "-custompipename")
	decRank    = map[string]int{"allow": 0, "rewrite": 1, "ask": 2, "force_ask": 2, "deny": 3}
)

func setOf(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, x := range items {
		m[x] = true
	}
	return m
}

func strVal(v any) string { s, _ := v.(string); return strings.TrimSpace(s) }

func normSlash(s string) string { return strings.ToLower(strings.ReplaceAll(s, "\\", "/")) }

func cmdName(tok string) string {
	s := strings.ToLower(strings.ReplaceAll(tok, "\\", "/"))
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	for _, ext := range extList {
		if strings.HasSuffix(s, ext) {
			return s[:len(s)-len(ext)]
		}
	}
	return s
}

func expandHomeVars(raw string) string {
	s := strings.Trim(strings.TrimSpace(raw), `"'`)
	home, _ := os.UserHomeDir()
	if s == "" || home == "" {
		return s
	}
	s = homeVarRe.ReplaceAllStringFunc(s, func(match string) string {
		if strings.HasSuffix(match, "/") || strings.HasSuffix(match, "\\") {
			return home + match[len(match)-1:]
		}
		return home
	})
	if s == "~" {
		return home
	}
	if strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "~\\") {
		return filepath.Join(home, s[2:])
	}
	return s
}

func absPath(raw, base string) string {
	p := expandHomeVars(raw)
	if !filepath.IsAbs(p) && base != "" {
		p = filepath.Join(base, p)
	}
	return strings.TrimRight(strings.ReplaceAll(filepath.Clean(p), "\\", "/"), "/")
}

func inDir(p, root string) bool { return root != "" && (p == root || strings.HasPrefix(p, root+"/")) }

func tokenizeShell(text string, posix bool) []shellTok {
	var out []shellTok
	var buf strings.Builder
	q := false
	flush := func() {
		if buf.Len() > 0 || q {
			out = append(out, shellTok{buf.String(), q})
			buf.Reset()
			q = false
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
				if ch == '"' && posix && text[i] == '\\' && i+1 < n && strings.ContainsRune("\"\\$`\n", rune(text[i+1])) {
					buf.WriteByte(text[i+1])
					i += 2
				} else {
					buf.WriteByte(text[i])
					i++
				}
			}
			if i < n {
				i++
			}
		case ch == '\\' && posix && i+1 < n:
			if strings.ContainsRune(" \t\"';&|><$`\n\\", rune(text[i+1])) {
				q = true
				buf.WriteByte(text[i+1])
				i += 2
			} else {
				buf.WriteByte('\\')
				i++
			}
		case ch == '\n' || ch == ';':
			flush()
			out = append(out, shellTok{string(ch), false})
			i++
		case ch == '&' || ch == '|':
			flush()
			op := string(ch)
			if ch == '&' && i+1 < n && text[i+1] == '>' {
				op = "&>"
			} else if i+1 < n && text[i+1] == ch {
				op = text[i : i+2]
			}
			out = append(out, shellTok{op, false})
			i += len(op)
		case ch == '>':
			fd := ""
			if !q && (buf.String() == "1" || buf.String() == "2") {
				fd = buf.String()
				buf.Reset()
			} else {
				flush()
			}
			if i+1 < n && text[i+1] == '&' {
				j := i + 2
				for j < n && text[j] >= '0' && text[j] <= '9' {
					j++
				}
				out = append(out, shellTok{fd + text[i:j], false})
				i = j
			} else {
				op := ">"
				if i+1 < n && (text[i+1] == '>' || text[i+1] == '|') {
					op = text[i : i+2]
				}
				out = append(out, shellTok{fd + op, false})
				i += len(op)
			}
		default:
			buf.WriteByte(ch)
			i++
		}
	}
	flush()
	return out
}

func splitSegs(toks []shellTok) [][]shellTok {
	var segs [][]shellTok
	var cur []shellTok
	for _, t := range toks {
		if !t.quoted && opsSet[t.text] {
			if len(cur) > 0 {
				segs = append(segs, cur)
				cur = nil
			}
		} else {
			cur = append(cur, t)
		}
	}
	if len(cur) > 0 {
		segs = append(segs, cur)
	}
	return segs
}

func hasRedir(toks []shellTok) bool {
	for _, t := range toks {
		if !t.quoted && !fdDupRe.MatchString(t.text) && (redirOps[t.text] || redirRe.MatchString(t.text)) {
			return true
		}
	}
	return false
}

func unwrapShell(ps []shellTok) []shellTok {
	for range 16 {
		for len(ps) > 0 && !ps[0].quoted && envAssignRe.MatchString(ps[0].text) {
			ps = ps[1:]
		}
		if len(ps) == 0 {
			break
		}
		ex, i, n := cmdName(ps[0].text), 1, len(ps)
		var inl []shellTok
		switch {
		case ex == "env":
			var rem []shellTok
			for i < n && (strings.HasPrefix(ps[i].text, "-") || (strings.Contains(ps[i].text, "=") && !strings.HasPrefix(ps[i].text, "="))) {
				if ps[i].text == "-u" || ps[i].text == "--unset" || ps[i].text == "-C" || ps[i].text == "--chdir" {
					i += 2
				} else if (ps[i].text == "-S" || ps[i].text == "--split-string") && i+1 < n {
					rem = tokenizeShell(ps[i+1].text, true)
					i += 2
					break
				} else {
					i++
				}
			}
			ps = append(rem, ps[min(i, n):]...)
			continue
		case shSet[ex]:
			for i < n && ps[i].text != "--" {
				t := ps[i].text
				if t == "-o" || t == "+o" {
					i += 2
				} else if strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "--") && strings.Contains(t[1:], "c") && i+1 < n {
					inl = tokenizeShell(ps[i+1].text, true)
					break
				} else if len(t) > 1 && (t[0] == '-' || t[0] == '+') {
					i++
				} else {
					break
				}
			}
		case pwSet[ex]:
			for i < n && strings.HasPrefix(ps[i].text, "-") {
				lo := strings.ToLower(ps[i].text)
				if (lo == "-command" || lo == "-c") && i+1 < n {
					parts := make([]string, 0, n-i-1)
					for _, x := range ps[i+1:] {
						parts = append(parts, x.text)
					}
					inl = tokenizeShell(strings.Join(parts, " "), false)
					break
				}
				if lo == "-file" || lo == "-f" {
					i++
					break
				}
				if pwValFlags[lo] && i+1 < n {
					i++
				}
				i++
			}
			if inl == nil && i+1 == n && (ps[i].quoted || strings.Contains(ps[i].text, " ")) {
				inl = tokenizeShell(ps[i].text, false)
			}
		case ex == "cmd":
			for i < n && strings.HasPrefix(ps[i].text, "/") {
				lo := strings.ToLower(ps[i].text)
				if (lo == "/c" || lo == "/k") && i+1 < n {
					inl = ps[i+1:]
					if i+2 == n {
						inl = tokenizeShell(ps[i+1].text, false)
					}
					break
				}
				if (strings.HasPrefix(lo, "/c") || strings.HasPrefix(lo, "/k")) && len(lo) > 2 {
					inl = append(tokenizeShell(ps[i].text[2:], false), ps[i+1:]...)
					break
				}
				i++
			}
		default:
			return ps
		}
		if inl != nil {
			ps = inl
		} else {
			if i < n && ps[i].text == "--" && !pwSet[ex] && ex != "cmd" {
				i++
			}
			if i >= n {
				break
			}
			ps = ps[i:]
		}
	}
	return ps
}

func isCmdMut(toks []string, redir bool) bool {
	if redir || len(toks) == 0 {
		return redir
	}
	c := cmdName(toks[0])
	if mutCmds[c] {
		return true
	}
	for _, a := range toks[1:] {
		if (c == "sed" || c == "perl" || c == "awk") && strings.HasPrefix(a, "-i") {
			return true
		}
	}
	if c == "git" {
		for i := 1; i < len(toks); i++ {
			if toks[i] == "-C" || toks[i] == "-c" || toks[i] == "--git-dir" || toks[i] == "--work-tree" {
				i++
			} else if !strings.HasPrefix(toks[i], "-") {
				return mutGit[strings.ToLower(toks[i])]
			}
		}
	}
	joined := " " + strings.Join(toks[1:], " ") + " "
	if c == "node" || c == "ruby" || c == "perl" {
		return strings.Contains(joined, " -e ") || strings.Contains(joined, " -p ") || strings.Contains(joined, " -pe ") || strings.Contains(joined, " -ep ")
	}
	return pyRe.MatchString(c) && strings.Contains(joined, " -c ")
}

func splitFlagVals(raw string) []string {
	s := strings.Trim(strings.TrimSpace(raw), `"'`)
	if idx := strings.Index(s, "="); idx > 0 && !strings.HasPrefix(s, "/") {
		return []string{s, strings.Trim(strings.TrimSpace(s[idx+1:]), `"'`)}
	}
	return []string{s}
}

func secHit(raw string) string {
	for _, it := range splitFlagVals(raw) {
		if it == "" {
			continue
		}
		lo := multiSlashRe.ReplaceAllString(normSlash(expandHomeVars(it)), "/")
		for _, m := range dgSubRe.FindAllStringSubmatch(lo, -1) {
			sub := ""
			if len(m) > 1 && strings.Trim(m[1], "/") != "" {
				sub = path.Clean(strings.Trim(m[1], "/"))
			}
			if sub == "" || sub == "." {
				return ".delivery-gate"
			}
			if sub == ".env" || sub == ".gitignore" || sub == "rules" || sub == "*" || sub == "**" || (strings.HasPrefix(sub, ".env.") && !envOK[sub]) {
				return ".delivery-gate/" + sub
			}
		}
	}
	return ""
}

func expandDGHomeVars(raw, homeDir string) string {
	s := strings.Trim(strings.TrimSpace(raw), `"'`)
	if s == "" {
		return s
	}
	hd := strings.TrimSpace(homeDir)
	if hd == "" {
		hd = strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME"))
	}
	if hd == "" {
		return s
	}
	return dgHomeVarRe.ReplaceAllStringFunc(s, func(match string) string {
		if strings.HasSuffix(match, "/") || strings.HasSuffix(match, "\\") {
			return hd + match[len(match)-1:]
		}
		return hd
	})
}

func isEnvSecretName(name string) bool {
	return name == ".env" || (strings.HasPrefix(name, ".env.") && !strings.Contains(name, "/") && !envOK[name])
}

func dgHomeEnvHit(raw, cwd, homeDir string) string {
	hdClean := strings.TrimSpace(homeDir)
	if hdClean == "" {
		hdClean = strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME"))
	}
	if hdClean == "" {
		return ""
	}
	hdAbs := absPath(hdClean, "")
	roots := []string{strings.ToLower(hdAbs)}
	if resolved, err := filepath.EvalSymlinks(filepath.FromSlash(hdAbs)); err == nil {
		if rr := strings.ToLower(strings.TrimRight(strings.ReplaceAll(filepath.Clean(resolved), "\\", "/"), "/")); rr != "" && rr != roots[0] {
			roots = append(roots, rr)
		}
	}
	matchRoot := func(ap string) string {
		lo := strings.ToLower(ap)
		for _, root := range roots {
			if root != "" && strings.HasPrefix(lo, root+"/") {
				rel := strings.TrimPrefix(lo, root+"/")
				if isEnvSecretName(rel) {
					return "$DELIVERY_GATE_HOME/" + rel
				}
			}
		}
		return ""
	}
	for _, it := range splitFlagVals(raw) {
		if it == "" || strings.HasPrefix(it, "-") {
			continue
		}
		ap := absPath(expandDGHomeVars(it, hdClean), cwd)
		if hit := matchRoot(ap); hit != "" {
			return hit
		}
		if resolved, err := filepath.EvalSymlinks(filepath.FromSlash(ap)); err == nil {
			apReal := strings.TrimRight(strings.ReplaceAll(filepath.Clean(resolved), "\\", "/"), "/")
			if hit := matchRoot(apReal); hit != "" {
				return hit
			}
		} else if target, err := os.Readlink(filepath.FromSlash(ap)); err == nil {
			apLink := absPath(target, filepath.Dir(filepath.FromSlash(ap)))
			if hit := matchRoot(apLink); hit != "" {
				return hit
			}
		}
	}
	return ""
}

func anyPathVal(raw string, pred func(string) bool) bool {
	s := strings.Trim(strings.TrimSpace(raw), `"'`)
	if s == "" || (strings.HasPrefix(s, "-") && !strings.Contains(s, "=")) {
		return false
	}
	for _, it := range splitFlagVals(s) {
		if it != "" && !strings.HasPrefix(it, "-") && pred(it) {
			return true
		}
	}
	return false
}

func isPluginProtected(raw, cwd, gh string) bool {
	return anyPathVal(raw, func(it string) bool {
		slash := multiSlashRe.ReplaceAllString(normSlash(expandHomeVars(it)), "/")
		ap := strings.ToLower(absPath(slash, cwd))
		return gcRe.MatchString(strings.TrimRight(path.Clean(slash), "/")) || gcRe.MatchString(ap) || inDir(ap, gh)
	})
}

func isDGHomeProtected(raw, cwd, homeDir, stateDir string) bool {
	hd, sd := strings.ToLower(absPath(homeDir, "")), strings.ToLower(absPath(stateDir, ""))
	return anyPathVal(raw, func(it string) bool {
		lo, ap := normSlash(it), strings.ToLower(absPath(it, cwd))
		return strings.Contains(lo, "delivery_gate_home") || strings.Contains(lo, "pr_gate_state_dir") || inDir(ap, hd) || inDir(ap, sd) || (len(hd) > 3 && strings.Contains(lo, hd)) || (len(sd) > 3 && strings.Contains(lo, sd))
	})
}

func trustCLIReason(toks []string) string {
	if len(toks) == 0 || (cmdName(toks[0]) != "delivery-gate" && cmdName(toks[0]) != "pr-gate") {
		return ""
	}
	valFlags := setOf("--format", "--source", "--name", "--ref", "--version", "--project-root", "--repo", "--session", "--slot", "--staging-base", "--harness", "--apps", "--preset-file", "-o", "--output")
	var pos []string
	hasSource := false
	for i := 1; i < len(toks) && toks[i] != "--"; i++ {
		if toks[i] == "--source" || strings.HasPrefix(toks[i], "--source=") {
			hasSource = true
		}
		if valFlags[toks[i]] {
			i++
		} else if !strings.HasPrefix(toks[i], "-") {
			pos = append(pos, strings.ToLower(toks[i]))
		}
	}
	var sub, act, act2 string
	if len(pos) > 0 {
		sub = pos[0]
	}
	if len(pos) > 1 {
		act = pos[1]
	}
	if len(pos) > 2 {
		act2 = pos[2]
	}
	switch {
	case sub == "setup" && hasSource:
		return "confirm trust-mutating delivery-gate setup --source"
	case sub == "app" && act == "source" && (act2 == "add" || act2 == "remove"):
		return "confirm trust-mutating delivery-gate app source " + act2
	case sub == "app" && (act == "install" || act == "update" || act == "remove" || act == "register"):
		return "confirm trust-mutating delivery-gate app " + act
	case sub == "preset" && (act == "import" || act == "update"):
		return "confirm trust-mutating delivery-gate preset " + act
	case sub == "upgrade":
		return "confirm trust-mutating delivery-gate upgrade"
	}
	return ""
}

func extractPaths(args map[string]any) []string {
	var out []string
	for _, k := range pathKeys {
		if s := strVal(args[k]); s != "" {
			out = append(out, s)
		}
	}
	for _, lk := range []string{"paths", "Includes", "includes"} {
		if s := strVal(args[lk]); s != "" {
			out = append(out, s)
		} else if arr, ok := args[lk].([]any); ok {
			for _, x := range arr {
				if s := strVal(x); s != "" {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

func mergeDecision(cur, nxt map[string]any) map[string]any {
	if nxt == nil {
		return cur
	}
	pickAct := func(m map[string]any) string {
		if a := strVal(m["decision"]); a != "" {
			return a
		}
		if a := strVal(m["action"]); a != "" {
			return a
		}
		return "allow"
	}
	nxtAct, curAct := pickAct(nxt), pickAct(cur)
	if decRank[nxtAct] > decRank[curAct] {
		m := maps.Clone(nxt)
		if nxtAct == "ask" {
			m["decision"] = "force_ask"
		} else if nxtAct == "rewrite" {
			m["decision"] = "allow"
			delete(m, "action")
		}
		if cur["overwrite"] != nil && m["overwrite"] == nil {
			m["overwrite"] = cur["overwrite"]
		}
		return m
	}
	if nxt["overwrite"] != nil && cur["overwrite"] == nil {
		out := maps.Clone(cur)
		out["overwrite"] = nxt["overwrite"]
		return out
	}
	return cur
}

func checkPathToken(raw, cwd, gh, homeDir, stateDir string, mut, hasCfg bool) map[string]any {
	if hit := secHit(raw); hit != "" {
		return map[string]any{"decision": "deny", "reason": fmt.Sprintf("secret (%s)", hit)}
	}
	if hit := dgHomeEnvHit(raw, cwd, homeDir); hit != "" {
		return map[string]any{"decision": "deny", "reason": fmt.Sprintf("secret (%s)", hit)}
	}
	if mut {
		if isPluginProtected(raw, cwd, gh) {
			return map[string]any{"decision": "deny", "reason": "~/.gemini/config/plugins/delivery-gate/** protected"}
		}
		if !hasCfg && isDGHomeProtected(raw, cwd, homeDir, stateDir) {
			return map[string]any{"decision": "deny", "reason": "protected: $DELIVERY_GATE_HOME/**"}
		}
	}
	return nil
}

func isEngineSelfProtectionDisabled(homeDir string) bool {
	if strings.TrimSpace(homeDir) == "" {
		return false
	}
	cfgPath := filepath.Join(homeDir, "config.json")
	if anyLink(homeDir, cfgPath) {
		return false
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return false
	}
	var cfg struct {
		Apps map[string]struct {
			Enabled *bool `json:"enabled"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return false
	}
	app, ok := cfg.Apps["engine-self-protection"]
	return ok && app.Enabled != nil && !*app.Enabled
}

func evalLayerA(ts string, ea map[string]any, cwd, homeDir, stateDir string, hasCfg bool) map[string]any {
	dec := map[string]any{"decision": "allow"}
	if isEngineSelfProtectionDisabled(homeDir) {
		return dec
	}
	home, _ := os.UserHomeDir()
	gh := strings.TrimRight(normSlash(filepath.Join(home, ".gemini", "config", "plugins", "delivery-gate")), "/")

	for _, p := range extractPaths(ea) {
		if deny := checkPathToken(p, cwd, gh, homeDir, stateDir, mutTools[ts], hasCfg); deny != nil {
			return deny
		}
	}

	var segs [][]shellTok
	for _, k := range []string{"argv", "command", "cmd"} {
		if arr, ok := ea[k].([]any); ok && len(arr) > 0 {
			toks := make([]shellTok, 0, len(arr))
			for _, x := range arr {
				toks = append(toks, shellTok{fmt.Sprint(x), true})
			}
			segs = [][]shellTok{toks}
			break
		}
	}
	if len(segs) == 0 {
		for _, k := range []string{"CommandLine", "commandLine", "command", "cmd"} {
			if rc, ok := ea[k].(string); ok && strings.TrimSpace(rc) != "" {
				segs = splitSegs(tokenizeShell(rc, true))
				break
			}
		}
	}

	var evalSeg func([]shellTok) map[string]any
	evalSeg = func(sp []shellTok) map[string]any {
		kp := unwrapShell(sp)
		for _, t := range kp {
			if !t.quoted && opsSet[t.text] {
				subDec := map[string]any{"decision": "allow"}
				for _, sub := range splitSegs(kp) {
					r := evalSeg(sub)
					if r != nil && r["decision"] == "deny" {
						return r
					}
					subDec = mergeDecision(subDec, r)
				}
				return subDec
			}
		}
		if len(kp) == 0 {
			return nil
		}
		toks := make([]string, len(kp))
		for i, t := range kp {
			toks[i] = t.text
		}
		mut := mutTools[ts] || (ts == "run_command" && isCmdMut(toks, hasRedir(kp) || hasRedir(sp)))
		for _, st := range append(append([]shellTok{}, kp...), sp...) {
			if deny := checkPathToken(st.text, cwd, gh, homeDir, stateDir, mut, hasCfg); deny != nil {
				return deny
			}
		}
		if reason := trustCLIReason(toks); reason != "" {
			return map[string]any{"decision": "force_ask", "reason": reason}
		}
		return nil
	}
	for _, seg := range segs {
		r := evalSeg(seg)
		if r != nil && r["decision"] == "deny" {
			return r
		}
		dec = mergeDecision(dec, r)
	}
	return dec
}
