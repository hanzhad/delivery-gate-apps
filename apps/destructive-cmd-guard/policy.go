// Package main implements catastrophic command detection and wrapper unwrapping.
package main

import (
	"strings"
)

const maxNestDepth = 10

var (
	posixShells = toSet("sh bash zsh dash ksh")
	pwshShells  = toSet("pwsh powershell")
	adoBins     = toSet("ado devcontainer-orchestrator")

	wrapperValFlags = map[string]map[string]bool{
		"sudo":  toSet("-u -g -C -D -R -T -h -p -r -t -U --user --group --chdir --chroot --close-from --host --prompt --role --type --other-user"),
		"doas":  toSet("-C -u"),
		"env":   toSet("-u -C --unset --chdir"),
		"xargs": toSet("-a -d -E -e -I -L -l -n -P -s --arg-file --delimiter --eof --replace --max-lines --max-args --max-procs --max-chars"),
	}
	wslValFlags = toSet("-u --user -d --distribution --cd")
	sshValFlags = toSet("-b -c -D -E -e -F -I -i -J -L -l -m -O -o -p -Q -R -S -W -w")
	adoValFlags = toSet("-slot --slot -session --session -cwd --cwd -env --env -timeout --timeout -profile --profile -holder --holder -s -w -e -t")
)

func detectCatastrophicCommand(cmdLine string, depth int) string {
	if depth > maxNestDepth || strings.TrimSpace(cmdLine) == "" {
		return ""
	}
	if reason := detectForkBomb(cmdLine); reason != "" {
		return reason
	}
	segments, nested := splitShellSegments(cmdLine)
	for _, seg := range segments {
		if reason := detectCatastrophicTokens(seg, depth); reason != "" {
			return reason
		}
	}
	for _, sub := range nested {
		if reason := detectCatastrophicCommand(sub, depth+1); reason != "" {
			return reason
		}
	}
	return ""
}

func detectCatastrophicTokens(seg []string, depth int) string {
	if depth > maxNestDepth || len(seg) == 0 {
		return ""
	}
	cmdTok, rest, nestedCmd, nestedToks := unwrapCommandSegment(seg)
	if nestedCmd != "" {
		if reason := detectCatastrophicCommand(nestedCmd, depth+1); reason != "" {
			return reason
		}
	}
	if len(nestedToks) > 0 {
		if reason := detectCatastrophicTokens(nestedToks, depth+1); reason != "" {
			return reason
		}
	}
	if cmdTok == "" {
		return ""
	}
	bin := normalizeBinaryName(cmdTok)
	if posixShells[bin] || pwshShells[bin] || bin == "cmd" {
		if payload := extractShellPayload(bin, rest); payload != "" {
			if reason := detectCatastrophicCommand(payload, depth+1); reason != "" {
				return reason
			}
		}
		return ""
	}
	return checkCatastrophicCommand(bin, rest)
}

func unwrapCommandSegment(seg []string) (string, []string, string, []string) {
	for i := 0; i < len(seg); {
		tok := strings.TrimSpace(seg[i])
		if tok == "" || isEnvAssignment(tok) {
			i++
			continue
		}
		base := normalizeBinaryName(tok)
		if flags, ok := wrapperValFlags[base]; ok {
			next, splitCmd := skipWrapperArgs(seg, i+1, flags, base == "env" || base == "sudo", base == "env")
			if splitCmd != "" {
				return "", nil, splitCmd, nil
			}
			i = next
			continue
		}
		if base == "wsl" {
			next, execToks := skipWSLArgs(seg, i+1)
			if len(execToks) > 0 {
				return "", nil, "", execToks
			}
			i = next
			continue
		}
		if base == "ssh" {
			cmdStr, cmdToks := extractSSHCommand(seg[i+1:])
			if cmdStr != "" || len(cmdToks) > 0 {
				return "", nil, cmdStr, cmdToks
			}
			return "", nil, "", nil
		}
		if adoBins[base] {
			if cmdToks := extractADOExecCommand(seg[i+1:]); len(cmdToks) > 0 {
				return "", nil, "", cmdToks
			}
			return "", nil, "", nil
		}
		return tok, seg[i+1:], "", nil
	}
	return "", nil, "", nil
}

func skipWrapperArgs(seg []string, start int, valFlags map[string]bool, skipEnv, isEnv bool) (int, string) {
	for i := start; i < len(seg); {
		arg := strings.TrimSpace(seg[i])
		switch {
		case arg == "" || (skipEnv && isEnvAssignment(arg)):
			i++
		case arg == "--":
			return i + 1, ""
		case isEnv && (arg == "-S" || arg == "--split-string") && i+1 < len(seg):
			return i + 2, seg[i+1]
		case isEnv && strings.HasPrefix(arg, "--split-string="):
			return i + 1, strings.TrimPrefix(arg, "--split-string=")
		case isEnv && strings.HasPrefix(arg, "-S") && len(arg) > 2:
			return i + 1, arg[2:]
		case !strings.HasPrefix(arg, "-") || arg == "-":
			return i, ""
		case strings.HasPrefix(arg, "--") && strings.ContainsRune(arg, '='):
			i++
		case valFlags[arg]:
			i += 2
		default:
			i++
		}
	}
	return len(seg), ""
}

func skipWSLArgs(seg []string, start int) (int, []string) {
	for i := start; i < len(seg); {
		arg := strings.TrimSpace(seg[i])
		switch {
		case arg == "":
			i++
		case arg == "--":
			return i + 1, nil
		case arg == "-e" || arg == "--exec":
			return len(seg), seg[i+1:]
		case strings.HasPrefix(arg, "--") && strings.ContainsRune(arg, '='):
			i++
		case wslValFlags[arg]:
			i += 2
		case strings.HasPrefix(arg, "-") && arg != "-":
			i++
		default:
			return i, nil
		}
	}
	return len(seg), nil
}

func extractSSHCommand(args []string) (string, []string) {
	i := 0
	for i < len(args) {
		arg := strings.TrimSpace(args[i])
		switch {
		case arg == "":
			i++
		case arg == "--":
			i++
			goto destination
		case strings.HasPrefix(arg, "--") && strings.ContainsRune(arg, '='):
			i++
		case sshValFlags[arg]:
			i += 2
		case strings.HasPrefix(arg, "-") && arg != "-":
			i++
		default:
			goto destination
		}
	}
	return "", nil

destination:
	if i >= len(args) {
		return "", nil
	}
	// Skip destination (user@host or host).
	i++
	if i >= len(args) {
		return "", nil
	}
	rem := args[i:]
	if len(rem) == 1 {
		return rem[0], nil
	}
	return strings.Join(rem, " "), rem
}

func extractADOExecCommand(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(args[0]), "exec") {
		return nil
	}
	for i := 1; i < len(args); {
		arg := strings.TrimSpace(args[i])
		switch {
		case arg == "":
			i++
		case arg == "--":
			if i+1 < len(args) {
				return args[i+1:]
			}
			return nil
		case strings.HasPrefix(arg, "-") && strings.ContainsRune(arg, '='):
			i++
		case adoValFlags[arg]:
			i += 2
		case strings.HasPrefix(arg, "-") && arg != "-":
			i++
		default:
			return args[i:]
		}
	}
	return nil
}

func extractShellPayload(shell string, args []string) string {
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		low := strings.ToLower(arg)
		if shell == "cmd" && (low == "/c" || low == "/k") && i+1 < len(args) {
			return strings.Join(args[i+1:], " ")
		}
		if pwshShells[shell] && (low == "-c" || low == "-command") && i+1 < len(args) {
			return strings.Join(args[i+1:], " ")
		}
		if posixShells[shell] {
			if arg == "--" {
				return ""
			}
			if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsRune(arg[1:], 'c') && i+1 < len(args) {
				return args[i+1]
			}
		}
	}
	return ""
}

func checkCatastrophicCommand(bin string, args []string) string {
	switch {
	case bin == "rm":
		if isCatastrophicRM(args) {
			return "blocked catastrophic rm targeting root or home directory"
		}
	case bin == "mkfs" || strings.HasPrefix(bin, "mkfs."):
		if targetsBlockDevice(args) {
			return "blocked catastrophic mkfs targeting a block device"
		}
	case bin == "wipefs":
		if targetsBlockDevice(args) {
			return "blocked catastrophic wipefs targeting a block device"
		}
	case bin == "dd":
		if ddTargetsBlockDevice(args) {
			return "blocked catastrophic dd write to a block device"
		}
	}
	return ""
}

func isCatastrophicRM(args []string) bool {
	recursive := false
	force := false
	afterDoubleDash := false
	var targets []string

	for _, raw := range args {
		arg := strings.TrimSpace(raw)
		if arg == "" {
			continue
		}
		if !afterDoubleDash {
			if arg == "--" {
				afterDoubleDash = true
				continue
			}
			if arg == "--recursive" {
				recursive = true
				continue
			}
			if arg == "--force" {
				force = true
				continue
			}
			if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 1 {
				for _, ch := range arg[1:] {
					if ch == 'r' || ch == 'R' {
						recursive = true
					}
					if ch == 'f' {
						force = true
					}
				}
				continue
			}
		}
		targets = append(targets, arg)
	}
	if !recursive || !force {
		return false
	}
	for _, target := range targets {
		if isRootOrHomeTarget(target) {
			return true
		}
	}
	return false
}

func isRootOrHomeTarget(target string) bool {
	t := strings.Trim(strings.TrimSpace(target), `"'`)
	if t == "" {
		return false
	}
	if t == "/*" || strings.TrimRight(t, "/") == "" {
		return true
	}
	if t == "~" || t == "~/" || t == "~/*" {
		return true
	}
	if t == "$HOME" || t == "$HOME/" || t == "$HOME/*" || t == "${HOME}" || t == "${HOME}/" || t == "${HOME}/*" {
		return true
	}
	return false
}

func targetsBlockDevice(args []string) bool {
	for _, raw := range args {
		t := strings.Trim(strings.TrimSpace(raw), `"'`)
		if strings.HasPrefix(t, "/dev/") && len(t) > len("/dev/") {
			return true
		}
	}
	return false
}

func ddTargetsBlockDevice(args []string) bool {
	for _, raw := range args {
		t := strings.Trim(strings.TrimSpace(raw), `"'`)
		if len(t) > 8 && strings.HasPrefix(strings.ToLower(t), "of=/dev/") {
			return true
		}
	}
	return false
}

// detectForkBomb scans shell tokens for recursive fork-bomb definitions of any identifier name.
func detectForkBomb(cmd string) string {
	tokens := tokenizeForkBomb(cmd)
	for i := 0; i < len(tokens); i++ {
		name := tokens[i]
		if !isForkBombIdent(name) {
			continue
		}
		start := i + 1
		if start+2 < len(tokens) && tokens[start] == "(" && tokens[start+1] == ")" && tokens[start+2] == "{" {
			if bodyHasRecursivePipe(tokens[start+3:], name) {
				return "blocked catastrophic shell fork bomb"
			}
		} else if name == "function" && i+1 < len(tokens) && isForkBombIdent(tokens[i+1]) {
			fnName := tokens[i+1]
			j := i + 2
			if j+1 < len(tokens) && tokens[j] == "(" && tokens[j+1] == ")" {
				j += 2
			}
			if j < len(tokens) && tokens[j] == "{" && bodyHasRecursivePipe(tokens[j+1:], fnName) {
				return "blocked catastrophic shell fork bomb"
			}
		}
	}
	return ""
}

func bodyHasRecursivePipe(tokens []string, name string) bool {
	var body []string
	closed := false
	for _, tok := range tokens {
		if tok == "}" {
			closed = true
			break
		}
		body = append(body, tok)
	}
	if !closed || len(body) < 3 {
		return false
	}
	for i := 0; i+2 < len(body); i++ {
		if body[i] == name && body[i+1] == "|" && body[i+2] == name {
			return true
		}
	}
	return false
}

func tokenizeForkBomb(s string) []string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch ch {
		case ' ', '\t', '\r', '\n':
			flush()
		case '(', ')', '{', '}', '|', '&', ';':
			flush()
			tokens = append(tokens, string(ch))
		case '\'', '"':
			flush()
		default:
			cur.WriteByte(ch)
		}
	}
	flush()
	return tokens
}

func isForkBombIdent(tok string) bool {
	if tok == "" {
		return false
	}
	if tok == ":" {
		return true
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit && c != ':' && c != '-' {
			return false
		}
	}
	return true
}

func splitShellSegments(cmdLine string) ([][]string, []string) {
	var segments [][]string
	var nested, curSeg []string
	var curTok strings.Builder
	hasTok, inSingle, inDouble := false, false, false
	flushTok := func() {
		if hasTok {
			curSeg, hasTok = append(curSeg, curTok.String()), false
			curTok.Reset()
		}
	}
	flushSeg := func() {
		flushTok()
		if len(curSeg) > 0 {
			segments, curSeg = append(segments, curSeg), nil
		}
	}
	for i, n := 0, len(cmdLine); i < n; i++ {
		ch := cmdLine[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				curTok.WriteByte(ch)
			}
			hasTok = true
			continue
		}
		if (ch == '$' && i+1 < n && cmdLine[i+1] == '(') || ch == '`' {
			sub, end := extractSubst(cmdLine, i)
			if strings.TrimSpace(sub) != "" {
				nested = append(nested, sub)
			}
			i = end
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < n && cmdLine[i+1] == '"' {
				curTok.WriteByte('"')
				i++
			} else if ch == '"' {
				inDouble = false
			} else {
				curTok.WriteByte(ch)
			}
			hasTok = true
			continue
		}
		switch ch {
		case '\'':
			inSingle, hasTok = true, true
		case '"':
			inDouble, hasTok = true, true
		case '\\':
			if i+1 < n && (cmdLine[i+1] == ' ' || cmdLine[i+1] == '"' || cmdLine[i+1] == '\'') {
				i++
			}
			curTok.WriteByte(cmdLine[i])
			hasTok = true
		case ' ', '\t', '\r':
			flushTok()
		case ';', '\n', '(', ')', '{', '}':
			flushSeg()
		case '&', '|':
			if i+1 < n && cmdLine[i+1] == ch {
				i++
			}
			flushSeg()
		default:
			curTok.WriteByte(ch)
			hasTok = true
		}
	}
	flushSeg()
	return segments, nested
}

func extractSubst(s string, pos int) (string, int) {
	if s[pos] == '`' {
		for i := pos + 1; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
			} else if s[i] == '`' {
				return s[pos+1 : i], i
			}
		}
		return s[pos+1:], len(s) - 1
	}
	depth, inSingle, inDouble := 1, false, false
	for i := pos + 2; i < len(s); i++ {
		ch := s[i]
		switch {
		case inSingle:
			inSingle = ch != '\''
		case inDouble && ch == '\\' && i+1 < len(s):
			i++
		case inDouble:
			inDouble = ch != '"'
		case ch == '\'':
			inSingle = true
		case ch == '"':
			inDouble = true
		case ch == '\\' && i+1 < len(s):
			i++
		case ch == '(':
			depth++
		case ch == ')':
			if depth--; depth == 0 {
				return s[pos+2 : i], i
			}
		}
	}
	return s[pos+2:], len(s) - 1
}

func isEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		if (i == 0 && !isAlpha) || (!isAlpha && (c < '0' || c > '9')) {
			return false
		}
	}
	return true
}

func normalizeBinaryName(token string) string {
	t := strings.Trim(strings.TrimSpace(token), `"'`)
	if idx := strings.LastIndexAny(t, `/\`); idx >= 0 {
		t = t[idx+1:]
	}
	t = strings.ToLower(t)
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		if strings.HasSuffix(t, ext) {
			return strings.TrimSuffix(t, ext)
		}
	}
	return t
}

func toSet(words string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.Fields(words) {
		out[f] = true
	}
	return out
}
