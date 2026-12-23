package main

import (
	"path/filepath"
	"strings"
	"unicode"
)

type guardConfig struct{ allowSudoPrefixes [][]string }
type cmdInfo struct{ hasSubshell, hasBacktick, hasRedirect bool }

type parsedSegment struct {
	tokens        []string
	rawTokens     []string
	wrapperPrefix []string
	joinerAfter   string
	hasRedirect   bool
	hasSubexpr    bool
	hasBacktick   bool
	parseAmbig    bool
}

func setOf(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

var (
	forbiddenPrefixBins = setOf("sh", "bash", "zsh", "dash", "fish", "ash", "ksh", "cmd", "powershell", "pwsh", "env", "sudo", "su", "doas", "wsl", "python", "python3", "perl", "ruby", "node", "awk", "sed", "find", "xargs", "busybox")
	posixShells         = setOf("sh", "bash", "dash", "zsh", "ksh", "ash")
	pwshShells          = setOf("pwsh", "powershell")
	execSinkBins        = setOf("sh", "bash", "dash", "zsh", "ksh", "ash", "pwsh", "powershell", "cmd", "iex", "invoke-expression", "xargs", "eval")
	foreachSinkBins     = setOf("%", "foreach", "foreach-object")
	wslReadOnlyFlags    = setOf("-l", "--list", "-v", "--verbose", "-q", "--quiet", "--running", "--all", "--online", "--status", "--version", "--help")
	wingetReadOnly      = setOf("list", "show", "search", "info", "features", "settings", "--version", "-v", "--info", "--help", "-h", "help")
	chocoReadOnly       = setOf("list", "search", "find", "info", "outdated", "--version", "-v", "--help", "-h", "help")
	safeRootSimple      = setOf("true", "df", "ls", "stat", "lsblk", "free", "uptime")
	ipObjects           = setOf("addr", "a", "link", "l", "route", "r", "neigh", "n")
	ipSafeFlags         = setOf("-j", "-br", "-4", "-6", "-o", "-s")
	systemctlVerbs      = setOf("status", "show", "list-units", "list-unit-files", "list-timers", "list-sockets", "is-active", "is-enabled", "is-failed", "cat", "version")
	dockerSimple        = setOf("ps", "images", "info", "stats")
	posixBoolLong       = setOf("--login", "--norc", "--noprofile", "--posix", "--noediting", "--nobraceexpansion", "--restricted", "--verbose", "--interactive", "--version", "--help", "--no-rcs")
	hostToolKeywords    = []string{"sudo", "winget", "choco", "wsl"}
	evalKeywords        = []string{"iex", "invoke-expression", "eval"}
)

func parseOptions(raw map[string]any) (guardConfig, string) {
	var cfg guardConfig
	for k := range raw {
		if k != "allow_sudo_prefixes" {
			return cfg, "unknown option " + k
		}
	}
	var entries []string
	switch v := raw["allow_sudo_prefixes"].(type) {
	case nil:
		return cfg, ""
	case []string:
		entries = v
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return cfg, "allow_sudo_prefixes entries must be strings"
			}
			entries = append(entries, s)
		}
	default:
		return cfg, "allow_sudo_prefixes must be an array of strings"
	}
	for _, e := range entries {
		segs, info, ok := splitSegments(e)
		if strings.TrimSpace(e) == "" || strings.ContainsAny(e, ";|&><`$\n\r()") || !ok || len(segs) != 1 || len(segs[0].tokens) == 0 || info.hasSubshell || info.hasBacktick || info.hasRedirect {
			return cfg, "invalid allow_sudo_prefixes entry"
		}
		t := segs[0].tokens
		if (!strings.HasPrefix(t[0], "/") && !(len(t[0]) >= 3 && unicode.IsLetter(rune(t[0][0])) && t[0][1] == ':' && (t[0][2] == '\\' || t[0][2] == '/'))) || forbiddenPrefixBins[baseNameLower(t[0])] {
			return cfg, "allow_sudo_prefixes requires safe absolute non-shell executable paths"
		}
		for i, tok := range t {
			if tok == "*" && (i != len(t)-1 || len(t) < 2) {
				return cfg, "wildcard * only allowed as trailing token after fixed prefix"
			}
		}
		cfg.allowSudoPrefixes = append(cfg.allowSudoPrefixes, t)
	}
	return cfg, ""
}

func baseNameLower(p string) string {
	b := strings.ToLower(p)
	if i := strings.LastIndexAny(b, "/\\"); i >= 0 {
		b = b[i+1:]
	}
	return strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(b, ".exe"), ".cmd"), ".bat")
}

func stripObfuscationChars(s string) string {
	return strings.NewReplacer("'", "", "\"", "", "\\", "", "`", "").Replace(s)
}

func hasWordMatch(low string, keywords []string) bool {
	isID := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-' }
	for _, kw := range keywords {
		for idx := 0; ; {
			pos := strings.Index(low[idx:], kw)
			if pos < 0 {
				break
			}
			st, en := idx+pos, idx+pos+len(kw)
			if (st == 0 || !isID(low[st-1])) && (en == len(low) || !isID(low[en])) {
				return true
			}
			idx = en
		}
	}
	return false
}

func hasRawHostToolRefExact(s string) bool {
	return hasWordMatch(strings.ToLower(s), hostToolKeywords)
}

func hasRawHostToolRef(s string) bool {
	return hasWordMatch(strings.ToLower(strings.ReplaceAll(s, "`", "")), hostToolKeywords)
}

func hasNormalizedHostToolRef(s string) bool {
	return hasWordMatch(strings.ToLower(stripObfuscationChars(s)), hostToolKeywords)
}

func isPwshEncodedFlag(tok string) bool {
	low := strings.ToLower(tok)
	return low == "-ec" || (strings.HasPrefix(low, "-en") && strings.HasPrefix("-encodedcommand", low))
}

func hasPwshEncodedFlag(cmd string) bool {
	low := strings.ToLower(stripObfuscationChars(cmd))
	if !hasWordMatch(low, []string{"pwsh", "powershell"}) {
		return false
	}
	for _, f := range strings.Fields(low) {
		if isPwshEncodedFlag(strings.Trim(f, ";()")) {
			return true
		}
	}
	return false
}

func hasBacktickSplitHostTool(tokens []string) bool {
	for _, tok := range tokens {
		if strings.Contains(tok, "`") && hasRawHostToolRef(tok) && !hasRawHostToolRefExact(tok) {
			return true
		}
	}
	return false
}

func isExemptContainerExec(toks []string, info cmdInfo) bool {
	if info.hasSubshell || info.hasBacktick || info.hasRedirect || len(toks) < 4 {
		return false
	}
	if (toks[0] != "ado" && toks[0] != "devcontainer-orchestrator") || toks[1] != "exec" {
		return false
	}
	for i := 2; i+1 < len(toks); i++ {
		if toks[i] == "--" {
			return true
		}
	}
	return false
}

func hasEvalObfuscation(cmd string) bool {
	low := strings.ToLower(stripObfuscationChars(cmd))
	if !hasWordMatch(low, evalKeywords) {
		return false
	}
	if hasNormalizedHostToolRef(cmd) {
		return true
	}
	for _, marker := range []string{"+", "-f", "-join", "[char]", "frombase64string"} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func hasIncompleteWrapperFlag(cmd string) bool {
	parts := strings.FieldsFunc(cmd, func(r rune) bool {
		return r == ';' || r == '|' || r == '&' || r == '\n'
	})
	for _, p := range parts {
		fields := strings.Fields(p)
		if len(fields) < 2 {
			continue
		}
		bin := baseNameLower(fields[0])
		last := fields[len(fields)-1]
		lowLast := strings.ToLower(last)
		if posixShells[bin] {
			if lowLast == "--rcfile" || lowLast == "--init-file" {
				return true
			}
			if len(last) > 1 && (last[0] == '-' || last[0] == '+') && !strings.HasPrefix(last, "--") && strings.ContainsAny(last[1:], "oO") {
				return true
			}
		}
		if (lowLast == "-d" || lowLast == "-u" || lowLast == "--user" || lowLast == "--distribution" || lowLast == "--cd" || lowLast == "--shell-type" || lowLast == "--distribution-id") && bin == "wsl" {
			return true
		}
	}
	return false
}

func matchHereStringStart(cmd string, i int, quote byte) (int, bool) {
	if cmd[i] != '@' || i+2 >= len(cmd) || cmd[i+1] != quote {
		return 0, false
	}
	if cmd[i+2] == '\n' {
		return i + 3, true
	}
	if cmd[i+2] == '\r' && i+3 < len(cmd) && cmd[i+3] == '\n' {
		return i + 4, true
	}
	return 0, false
}

func scanHereStringEnd(cmd string, start int, quote byte, info *cmdInfo) (string, int, bool) {
	var b strings.Builder
	for i := start; i < len(cmd); i++ {
		if (cmd[i] == '\n' && i+2 < len(cmd) && cmd[i+1] == quote && cmd[i+2] == '@') ||
			(cmd[i] == '\r' && i+3 < len(cmd) && cmd[i+1] == '\n' && cmd[i+2] == quote && cmd[i+3] == '@') {
			end := i + 3
			if cmd[i] == '\r' {
				end = i + 4
			}
			return b.String(), end, true
		}
		if quote == '"' {
			if cmd[i] == '`' && i+1 < len(cmd) {
				if cmd[i+1] == '"' || cmd[i+1] == '`' || cmd[i+1] == '$' {
					i++
					b.WriteByte(cmd[i])
					continue
				}
			}
			if cmd[i] == '$' && i+1 < len(cmd) && cmd[i+1] == '(' {
				info.hasSubshell = true
			}
			if cmd[i] == '`' {
				info.hasBacktick = true
			}
		}
		b.WriteByte(cmd[i])
	}
	return "", len(cmd), false
}

func splitSegments(cmd string) ([]parsedSegment, cmdInfo, bool) {
	var segs []parsedSegment
	var cur []string
	var tok strings.Builder
	var info cmdInfo
	var segInfo cmdInfo
	inTok, inSingle, inDouble := false, false, false
	flushTok := func() {
		if inTok {
			cur, inTok = append(cur, tok.String()), false
			tok.Reset()
		}
	}
	flushSeg := func(joiner string) {
		flushTok()
		if len(cur) > 0 {
			segs = append(segs, parsedSegment{
				tokens:      cur,
				joinerAfter: joiner,
				hasRedirect: segInfo.hasRedirect,
				hasSubexpr:  segInfo.hasSubshell,
				hasBacktick: segInfo.hasBacktick,
			})
			cur = nil
			segInfo = cmdInfo{}
		} else if len(segs) > 0 && joiner != "" {
			segs[len(segs)-1].joinerAfter = joiner
		}
	}
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			} else {
				tok.WriteByte(c)
			}
			continue
		}
		if inDouble {
			if c == '"' {
				inDouble = false
			} else if c == '\\' && i+1 < len(cmd) && strings.ContainsRune("\"\\$", rune(cmd[i+1])) {
				i++
				tok.WriteByte(cmd[i])
			} else if c == '`' && i+1 < len(cmd) && cmd[i+1] == '"' {
				i++
				tok.WriteByte(cmd[i])
			} else {
				if c == '$' && i+1 < len(cmd) && cmd[i+1] == '(' {
					info.hasSubshell, segInfo.hasSubshell = true, true
				}
				if c == '`' {
					info.hasBacktick, segInfo.hasBacktick = true, true
				}
				tok.WriteByte(c)
			}
			continue
		}
		if start, ok := matchHereStringStart(cmd, i, '\''); ok {
			hs, end, closed := scanHereStringEnd(cmd, start, '\'', &segInfo)
			if !closed {
				return nil, info, false
			}
			tok.WriteString(hs)
			inTok = true
			i = end - 1
			continue
		}
		if start, ok := matchHereStringStart(cmd, i, '"'); ok {
			hs, end, closed := scanHereStringEnd(cmd, start, '"', &segInfo)
			if !closed {
				return nil, info, false
			}
			info.hasSubshell = info.hasSubshell || segInfo.hasSubshell
			info.hasBacktick = info.hasBacktick || segInfo.hasBacktick
			tok.WriteString(hs)
			inTok = true
			i = end - 1
			continue
		}
		switch c {
		case '\'':
			inSingle, inTok = true, true
		case '"':
			inDouble, inTok = true, true
		case '\\':
			if i+1 < len(cmd) && strings.ContainsRune(" \t'\"\\;|&<>()`$", rune(cmd[i+1])) {
				i++
			}
			tok.WriteByte(cmd[i])
			inTok = true
		case ' ', '\t', '\r':
			flushTok()
		case '\n', ';':
			flushSeg(";")
		case '|':
			if i+1 < len(cmd) && cmd[i+1] == '|' {
				i++
				flushSeg("||")
			} else {
				flushSeg("|")
			}
		case '&':
			if i+1 < len(cmd) && cmd[i+1] == '&' {
				i++
				flushSeg("&&")
			} else {
				flushSeg("&")
			}
		case '>', '<':
			info.hasRedirect, segInfo.hasRedirect = true, true
			flushTok()
		default:
			if c == '`' {
				info.hasBacktick, segInfo.hasBacktick = true, true
			}
			if c == '$' && i+1 < len(cmd) && cmd[i+1] == '(' {
				info.hasSubshell, segInfo.hasSubshell = true, true
			}
			tok.WriteByte(c)
			inTok = true
		}
	}
	if inSingle || inDouble {
		return nil, info, false
	}
	flushSeg("")
	return segs, info, true
}

func extractSubshells(cmd string) []string {
	var out []string
	inSingle, inDouble := false, false
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if !inSingle && !inDouble {
			if start, ok := matchHereStringStart(cmd, i, '\''); ok {
				var dummy cmdInfo
				if _, end, closed := scanHereStringEnd(cmd, start, '\'', &dummy); closed {
					i = end - 1
					continue
				}
			}
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = true
			continue
		}
		if c == '"' {
			inDouble = !inDouble
			continue
		}
		if c == '\\' && i+1 < len(cmd) && (inDouble || cmd[i+1] == '"' || cmd[i+1] == '\'' || cmd[i+1] == '\\' || cmd[i+1] == '$') {
			i++
			continue
		}
		if c == '$' && i+1 < len(cmd) && cmd[i+1] == '(' {
			depth, start := 1, i+2
			j := start
			subS, subD := false, false
			for j < len(cmd) && depth > 0 {
				ch := cmd[j]
				if subS {
					if ch == '\'' {
						subS = false
					}
				} else if subD {
					if ch == '"' {
						subD = false
					} else if ch == '\\' && j+1 < len(cmd) {
						j++
					}
				} else {
					switch ch {
					case '\'':
						subS = true
					case '"':
						subD = true
					case '(':
						depth++
					case ')':
						depth--
					}
				}
				j++
			}
			if depth == 0 {
				out = append(out, cmd[start:j-1])
				i = j - 1
			}
		}
	}
	return out
}

func extractBacktickSubs(cmd string) []string {
	var out []string
	inSingle, inDouble := false, false
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if !inSingle && !inDouble {
			if start, ok := matchHereStringStart(cmd, i, '\''); ok {
				var dummy cmdInfo
				if _, end, closed := scanHereStringEnd(cmd, start, '\'', &dummy); closed {
					i = end - 1
					continue
				}
			}
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = true
			continue
		}
		if c == '"' {
			inDouble = !inDouble
			continue
		}
		if c == '`' {
			end := strings.IndexByte(cmd[i+1:], '`')
			if end >= 0 {
				inner := cmd[i+1 : i+1+end]
				if strings.TrimSpace(inner) != "" && !strings.ContainsAny(inner, "\r\n") {
					out = append(out, inner)
				}
				i = i + 1 + end
			}
		}
	}
	return out
}

func isExecSink(seg parsedSegment, toks []string) bool {
	if len(toks) == 0 {
		return false
	}
	bin := baseNameLower(toks[0])
	if execSinkBins[bin] {
		return true
	}
	if foreachSinkBins[bin] {
		if seg.joinerAfter == "&" {
			return true
		}
		for _, t := range toks[1:] {
			low := strings.ToLower(t)
			if t == "&" || t == "." || low == "iex" || low == "invoke-expression" || low == "start-process" {
				return true
			}
		}
	}
	return false
}

func isDynamicHostToolCall(toks []string) bool {
	if len(toks) == 0 {
		return false
	}
	first := toks[0]
	if strings.HasPrefix(first, "$(") || first == "&" || first == "." {
		return hasNormalizedHostToolRef(strings.Join(toks, " "))
	}
	return false
}

func evalContextSegments(segs []parsedSegment, cfg guardConfig, ctxAmb bool, depth int) string {
	if depth > 4 {
		return "command nesting depth exceeded"
	}
	single := len(segs) == 1
	pipeHasHostTool := false
	for i, seg := range segs {
		toks := seg.tokens
		if len(seg.wrapperPrefix) > 0 {
			combined := make([]string, 0, len(seg.wrapperPrefix)+len(seg.tokens))
			combined = append(combined, seg.wrapperPrefix...)
			combined = append(combined, seg.tokens...)
			toks = combined
		}
		if len(toks) == 0 {
			continue
		}
		joined := strings.Join(toks, " ")
		rawJoined := strings.Join(seg.rawTokens, " ")
		if hasPwshEncodedFlag(joined) || (rawJoined != "" && hasPwshEncodedFlag(rawJoined)) {
			return "PowerShell encoded command requires confirmation"
		}
		if hasEvalObfuscation(joined) || (rawJoined != "" && hasEvalObfuscation(rawJoined)) {
			return "dynamic code execution obfuscation requires confirmation"
		}
		if (ctxAmb || seg.parseAmbig) && (hasNormalizedHostToolRef(joined) || (rawJoined != "" && hasNormalizedHostToolRef(rawJoined))) {
			return "ambiguous command parse context with host tool requires confirmation"
		}
		if hasBacktickSplitHostTool(toks) || hasBacktickSplitHostTool(seg.rawTokens) {
			return "backtick-split host tool obfuscation requires confirmation"
		}
		if seg.hasSubexpr {
			for _, s := range []string{joined, rawJoined} {
				if s == "" {
					continue
				}
				for _, inner := range extractSubshells(s) {
					if r := evalCommandWithContext(inner, cfg, ctxAmb, depth+1); r != "" {
						return r
					}
				}
			}
		}
		if seg.hasBacktick {
			for _, s := range []string{joined, rawJoined} {
				if s == "" {
					continue
				}
				for _, inner := range extractBacktickSubs(s) {
					if r := evalCommandWithContext(inner, cfg, ctxAmb, depth+1); r != "" {
						return r
					}
				}
			}
		}
		info := cmdInfo{hasSubshell: seg.hasSubexpr, hasBacktick: seg.hasBacktick, hasRedirect: seg.hasRedirect}
		if single && isExemptContainerExec(toks, info) {
			return ""
		}
		if isDynamicHostToolCall(toks) {
			return "dynamic invocation of host tool requires confirmation"
		}
		if i > 0 && segs[i-1].joinerAfter == "|" {
			if pipeHasHostTool && isExecSink(seg, toks) {
				return "piping host tool command into shell requires confirmation"
			}
		} else {
			pipeHasHostTool = false
		}
		if hasNormalizedHostToolRef(joined) || (rawJoined != "" && hasNormalizedHostToolRef(rawJoined)) {
			pipeHasHostTool = true
		}
		if r := evalSegment(toks, single, info, cfg, ctxAmb, depth); r != "" {
			return r
		}
	}
	return ""
}

func evalCommand(cmd string, cfg guardConfig, depth int) string {
	return evalCommandWithContext(cmd, cfg, false, depth)
}

func evalCommandWithContext(cmd string, cfg guardConfig, ctxAmb bool, depth int) string {
	if depth > 4 {
		return "command nesting depth exceeded"
	}
	if strings.TrimSpace(cmd) == "" {
		return ""
	}
	if hasPwshEncodedFlag(cmd) {
		return "PowerShell encoded command requires confirmation"
	}
	if hasEvalObfuscation(cmd) {
		return "dynamic code execution obfuscation requires confirmation"
	}
	if !hasNormalizedHostToolRef(cmd) && !hasIncompleteWrapperFlag(cmd) {
		return ""
	}
	if ctxAmb {
		return "ambiguous command parse context with host tool requires confirmation"
	}
	segs, info, ok := splitSegments(cmd)
	if !ok {
		return "ambiguous or unclosed quote requires confirmation"
	}
	if info.hasBacktick && hasBacktickSplitHostTool(strings.Fields(cmd)) {
		return "backtick-split host tool obfuscation requires confirmation"
	}
	if info.hasSubshell {
		for _, inner := range extractSubshells(cmd) {
			if r := evalCommandWithContext(inner, cfg, ctxAmb, depth+1); r != "" {
				return r
			}
		}
	}
	if info.hasBacktick {
		for _, inner := range extractBacktickSubs(cmd) {
			if r := evalCommandWithContext(inner, cfg, ctxAmb, depth+1); r != "" {
				return r
			}
		}
	}
	single := len(segs) == 1
	if single && isExemptContainerExec(segs[0].tokens, info) {
		return ""
	}
	pipeHasHostTool := false
	for i, seg := range segs {
		toks := seg.tokens
		if isDynamicHostToolCall(toks) {
			return "dynamic invocation of host tool requires confirmation"
		}
		if i > 0 && segs[i-1].joinerAfter == "|" {
			if pipeHasHostTool && isExecSink(seg, toks) {
				return "piping host tool command into shell requires confirmation"
			}
		} else {
			pipeHasHostTool = false
		}
		if hasNormalizedHostToolRef(strings.Join(toks, " ")) {
			pipeHasHostTool = true
		}
		if r := evalSegment(toks, single, info, cfg, ctxAmb, depth); r != "" {
			return r
		}
	}
	return ""
}

func evalSegment(toks []string, single bool, info cmdInfo, cfg guardConfig, ctxAmb bool, depth int) string {
	if len(toks) == 0 {
		return ""
	}
	if strings.Contains(toks[0], "\\") && !strings.Contains(toks[0], ":") && !hasRawHostToolRefExact(toks[0]) && hasNormalizedHostToolRef(toks[0]) {
		return "backslash-split host tool obfuscation requires confirmation"
	}
	clean, bin := single && !info.hasSubshell && !info.hasBacktick && !info.hasRedirect, baseNameLower(toks[0])
	switch {
	case posixShells[bin]:
		foundC, args := false, toks[1:]
		for i := 0; i < len(args); i++ {
			a := args[i]
			if a == "--" {
				if foundC && i+1 < len(args) {
					return evalCommandWithContext(args[i+1], cfg, ctxAmb, depth+1)
				}
				break
			}
			if strings.HasPrefix(a, "--") {
				if a == "--rcfile" || a == "--init-file" {
					if i+1 >= len(args) {
						return "confirm shell command with incomplete option"
					}
					i++
				} else if !posixBoolLong[a] && (foundC || hasNormalizedHostToolRef(strings.Join(toks, " "))) {
					return "confirm shell command with unrecognized long option"
				}
			} else if len(a) > 1 && (a[0] == '-' || a[0] == '+') {
				for _, r := range a[1:] {
					if a[0] == '-' && r == 'c' {
						foundC = true
					} else if r == 'o' || r == 'O' {
						if i+1 >= len(args) {
							return "confirm shell command with incomplete option"
						}
						i++
					}
				}
			} else if foundC {
				return evalCommandWithContext(a, cfg, ctxAmb, depth+1)
			} else {
				break
			}
		}
	case pwshShells[bin]:
		for i := 1; i < len(toks); i++ {
			low := strings.ToLower(toks[i])
			if isPwshEncodedFlag(low) {
				return "PowerShell encoded command requires confirmation"
			}
			if low == "-command" || low == "-c" {
				if i+1 < len(toks) {
					return evalCommandWithContext(strings.Join(toks[i+1:], " "), cfg, ctxAmb, depth+1)
				}
			}
		}
	case bin == "ado" || bin == "devcontainer-orchestrator":
		if hasRawHostToolRef(strings.Join(toks, " ")) {
			return "confirm non-exempt container exec invoking host tool"
		}
	case bin == "winget":
		if !(clean && len(toks) == 2 && wingetReadOnly[strings.ToLower(toks[1])]) {
			return "confirm winget host package command"
		}
	case bin == "choco":
		if !(clean && len(toks) == 2 && chocoReadOnly[strings.ToLower(toks[1])]) {
			return "confirm choco host package command"
		}
	case bin == "wsl":
		return evalWSL(toks[1:], single, info, cfg, ctxAmb, depth)
	case bin == "sudo":
		if !clean || len(toks) < 3 || toks[1] != "-n" {
			return "confirm sudo command (only standalone sudo -n is allowlist-eligible)"
		}
		cmd := toks[2:]
		if strings.HasPrefix(cmd[0], "-") || strings.Contains(cmd[0], "=") || baseNameLower(cmd[0]) == "env" {
			return "confirm sudo command with flags or environment overrides"
		}
		if !matchesSudoPrefix(cmd, cfg.allowSudoPrefixes) && !isSafeRootCommand(cmd) {
			return "confirm privileged sudo command"
		}
	}
	return ""
}

func evalWSL(args []string, single bool, info cmdInfo, cfg guardConfig, ctxAmb bool, depth int) string {
	isRoot, sawReadOnly, i := false, false, 0
	for i < len(args) {
		a := args[i]
		if a == "--" || a == "-e" || a == "--exec" {
			i++
			break
		}
		if a == "-u" || a == "--user" {
			if i+1 >= len(args) {
				return "confirm wsl command with incomplete user option"
			}
			u := strings.ToLower(args[i+1])
			isRoot, i = isRoot || u == "root" || u == "0", i+2
		} else if strings.HasPrefix(a, "--user=") {
			u := strings.ToLower(strings.TrimPrefix(a, "--user="))
			isRoot, i = isRoot || u == "root" || u == "0", i+1
		} else if a == "-d" || a == "--distribution" || a == "--cd" || a == "--shell-type" || a == "--distribution-id" {
			if i+1 >= len(args) {
				return "confirm wsl command with incomplete option"
			}
			i += 2
		} else if hasAny(a, "--distribution=", "--cd=", "--shell-type=", "--distribution-id=") {
			i++
		} else if a == "--system" {
			isRoot, i = true, i+1
		} else if wslReadOnlyFlags[a] {
			sawReadOnly, i = true, i+1
		} else if strings.HasPrefix(a, "-") {
			return "confirm wsl command with unrecognized option"
		} else {
			break
		}
	}
	if isRoot {
		if single && !info.hasSubshell && !info.hasBacktick && !info.hasRedirect && i < len(args) && isSafeRootCommand(args[i:]) {
			return ""
		}
		return "confirm wsl root command"
	}
	if i >= len(args) {
		if sawReadOnly {
			return ""
		}
		return ""
	}
	return evalSegment(args[i:], single, info, cfg, ctxAmb, depth+1)
}

func matchesSudoPrefix(cmd []string, prefixes [][]string) bool {
	eq := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}
	for _, p := range prefixes {
		if p[len(p)-1] == "*" {
			if f := p[:len(p)-1]; len(cmd) >= len(f) && eq(cmd[:len(f)], f) {
				return true
			}
		} else if eq(cmd, p) {
			return true
		}
	}
	return false
}

func hasAny(s string, pfx ...string) bool {
	for _, p := range pfx {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func anyArg(args []string, fn func(string) bool) bool {
	for _, a := range args {
		if fn(a) {
			return true
		}
	}
	return false
}

func isSafeRootCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	cmd, rest := strings.ToLower(filepath.Base(strings.ReplaceAll(args[0], "\\", "/"))), args[1:]
	if safeRootSimple[cmd] {
		return true
	}
	switch cmd {
	case "du":
		return !anyArg(rest, func(a string) bool { return hasAny(a, "--files0-from", "--exclude-from", "-X") })
	case "mount":
		return len(rest) == 0 || (len(rest) == 1 && rest[0] == "-l")
	case "ip":
		i := 0
		for i < len(rest) && ipSafeFlags[rest[i]] {
			i++
		}
		return i < len(rest) && ipObjects[rest[i]] && (i+1 == len(rest) || (i+2 == len(rest) && (rest[i+1] == "show" || rest[i+1] == "list")))
	case "ps":
		return !anyArg(rest, func(a string) bool { return !strings.HasPrefix(a, "-") && strings.ContainsRune(a, 'e') })
	case "ss":
		return !anyArg(rest, func(a string) bool {
			return hasAny(a, "--kill", "--diag") || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "KD"))
		})
	case "nft":
		return len(rest) >= 2 && rest[0] == "list" && !anyArg(rest, func(a string) bool {
			return a == "-c" || a == "-f" || a == "-i" || hasAny(a, "--check", "--file", "--interactive")
		})
	case "iptables":
		return !anyArg(rest, func(a string) bool {
			return hasAny(a, "--modprobe", "-A", "-D", "-I", "-R", "-F", "-X", "-N", "-P", "-Z", "-E")
		}) && anyArg(rest, func(a string) bool { return a == "-S" || a == "-L" || a == "--list-rules" || a == "--list" })
	case "journalctl":
		return len(rest) == 1 && rest[0] == "--disk-usage"
	case "systemctl":
		if anyArg(rest, func(a string) bool { return a == "-H" || a == "-M" || hasAny(a, "--host", "--machine", "--root") }) {
			return false
		}
		hasNoPager, hasVerb := false, false
		for _, a := range rest {
			if a == "--no-pager" {
				hasNoPager = true
			} else if !strings.HasPrefix(a, "-") && !hasVerb {
				if !systemctlVerbs[a] {
					return false
				}
				hasVerb = true
			}
		}
		return hasNoPager && hasVerb
	case "docker":
		if anyArg(rest, func(a string) bool { return a == "-H" || a == "-c" || hasAny(a, "--host", "--config", "--context") }) {
			return false
		}
		return (len(rest) > 0 && dockerSimple[rest[0]]) || (len(rest) >= 2 && ((rest[0] == "volume" && rest[1] == "ls") || (rest[0] == "network" && rest[1] == "ls") || (rest[0] == "system" && rest[1] == "df")))
	}
	return false
}