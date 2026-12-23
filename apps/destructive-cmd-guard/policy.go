// Package main implements catastrophic command detection and wrapper unwrapping.
package main

import "strings"

const maxNestDepth = 10

var (
	posixShells     = toSet("sh bash zsh dash ksh")
	pwshShells      = toSet("pwsh powershell")
	adoBins         = toSet("ado devcontainer-orchestrator")
	wrapperValFlags = map[string]map[string]bool{
		"sudo":  toSet("-u -g -C -D -R -T -h -p -r -t -U --user --group --chdir --chroot --close-from --host --prompt --role --type --other-user"),
		"doas":  toSet("-C -u"),
		"env":   toSet("-u -C --unset --chdir"),
		"xargs": toSet("-a -d -E -e -I -L -l -n -P -s --arg-file --delimiter --eof --replace --max-lines --max-args --max-procs --max-chars"),
		"wsl":   toSet("-u --user -d --distribution --cd"),
		"ssh":   toSet("-b -c -D -E -e -F -I -i -J -L -l -m -O -o -p -Q -R -S -W -w"),
		"ado":   toSet("-slot --slot -session --session -cwd --cwd -env --env -timeout --timeout -profile --profile -holder --holder -s -w -e -t"),
	}
)

func detectCatastrophicCommand(cmdLine string, depth int) string {
	if depth > maxNestDepth || strings.TrimSpace(cmdLine) == "" {
		return ""
	}
	if r := detectForkBomb(cmdLine); r != "" {
		return r
	}
	segs, nested := splitShellSegments(cmdLine)
	for _, seg := range segs {
		if r := detectCatastrophicTokens(seg, depth); r != "" {
			return r
		}
	}
	for _, sub := range nested {
		if r := detectCatastrophicCommand(sub, depth+1); r != "" {
			return r
		}
	}
	return ""
}

func detectCatastrophicTokens(seg []string, depth int) string {
	if depth > maxNestDepth || len(seg) == 0 {
		return ""
	}
	cmdTok, rest, nestedCmd, nestedToks := unwrapCommandSegment(seg)
	if r := detectCatastrophicCommand(nestedCmd, depth+1); r != "" {
		return r
	}
	if r := detectCatastrophicTokens(nestedToks, depth+1); r != "" {
		return r
	}
	bin := normalizeBinaryName(cmdTok)
	if posixShells[bin] || pwshShells[bin] || bin == "cmd" {
		return detectCatastrophicCommand(extractShellPayload(bin, rest), depth+1)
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
		if adoBins[base] {
			if i+1 < len(seg) && strings.EqualFold(strings.TrimSpace(seg[i+1]), "exec") {
				next, _, _ := skipWrapperArgs(seg, i+2, wrapperValFlags["ado"], "ado")
				return "", nil, "", seg[next:]
			}
			return "", nil, "", nil
		}
		if flags, ok := wrapperValFlags[base]; ok {
			next, splitCmd, execToks := skipWrapperArgs(seg, i+1, flags, base)
			if splitCmd != "" || len(execToks) > 0 {
				return "", nil, splitCmd, execToks
			}
			if base == "ssh" {
				if next+1 >= len(seg) {
					return "", nil, "", nil
				}
				rem := seg[next+1:]
				return "", nil, strings.Join(rem, " "), rem
			}
			i = next
			continue
		}
		return tok, seg[i+1:], "", nil
	}
	return "", nil, "", nil
}

func skipWrapperArgs(seg []string, start int, valFlags map[string]bool, kind string) (int, string, []string) {
	for i := start; i < len(seg); {
		arg := strings.TrimSpace(seg[i])
		switch {
		case arg == "" || ((kind == "env" || kind == "sudo") && isEnvAssignment(arg)):
			i++
		case arg == "--":
			return i + 1, "", nil
		case kind == "wsl" && (arg == "-e" || arg == "--exec"):
			return len(seg), "", seg[i+1:]
		case kind == "env" && (arg == "-S" || arg == "--split-string") && i+1 < len(seg):
			return i + 2, seg[i+1], nil
		case kind == "env" && strings.HasPrefix(arg, "--split-string="):
			return i + 1, strings.TrimPrefix(arg, "--split-string="), nil
		case kind == "env" && strings.HasPrefix(arg, "-S") && len(arg) > 2:
			return i + 1, arg[2:], nil
		case !strings.HasPrefix(arg, "-") || arg == "-":
			return i, "", nil
		case strings.ContainsRune(arg, '=') && (strings.HasPrefix(arg, "--") || (kind == "ado" && strings.HasPrefix(arg, "-"))):
			i++
		case valFlags[arg]:
			i += 2
		default:
			i++
		}
	}
	return len(seg), "", nil
}

func extractShellPayload(shell string, args []string) string {
	for i := 0; i < len(args); i++ {
		arg, low := strings.TrimSpace(args[i]), strings.ToLower(strings.TrimSpace(args[i]))
		if (shell == "cmd" && (low == "/c" || low == "/k") || pwshShells[shell] && (low == "-c" || low == "-command")) && i+1 < len(args) {
			return strings.Join(args[i+1:], " ")
		}
		if posixShells[shell] && arg == "--" {
			return ""
		}
		if posixShells[shell] && strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsRune(arg[1:], 'c') {
			for j := i + 1; j < len(args); j++ {
				opt := strings.TrimSpace(args[j])
				if opt == "--" && j+1 < len(args) {
					return args[j+1]
				}
				if opt == "-o" || opt == "+o" || opt == "-O" || opt == "+O" {
					j++
					continue
				}
				if (strings.HasPrefix(opt, "-") || strings.HasPrefix(opt, "+")) && len(opt) > 1 {
					continue
				}
				return args[j]
			}
			return ""
		}
	}
	return ""
}

func checkCatastrophicCommand(bin string, args []string) string {
	switch {
	case bin == "rm" && isCatastrophicRM(args):
		return "blocked catastrophic rm targeting root or home directory"
	case (bin == "mkfs" || strings.HasPrefix(bin, "mkfs.")) && targetsBlockDevice(args, ""):
		return "blocked catastrophic mkfs targeting a block device"
	case bin == "wipefs" && targetsBlockDevice(args, ""):
		return "blocked catastrophic wipefs targeting a block device"
	case bin == "dd" && targetsBlockDevice(args, "of="):
		return "blocked catastrophic dd write to a block device"
	}
	return ""
}

func isCatastrophicRM(args []string) bool {
	rec, force, afterDD := false, false, false
	var targets []string
	for _, raw := range args {
		arg := strings.TrimSpace(raw)
		if arg == "" {
			continue
		}
		if !afterDD && arg == "--" {
			afterDD = true
		} else if !afterDD && (arg == "--recursive" || arg == "--force") {
			rec, force = rec || arg == "--recursive", force || arg == "--force"
		} else if !afterDD && strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 1 {
			rec, force = rec || strings.ContainsAny(arg[1:], "rR"), force || strings.ContainsRune(arg[1:], 'f')
		} else {
			targets = append(targets, arg)
		}
	}
	for _, raw := range targets {
		if !rec || !force {
			return false
		}
		if t := strings.Trim(strings.TrimSpace(raw), `"'`); t != "" && (t == "/*" || strings.TrimRight(t, "/") == "" || t == "~" || t == "~/" || t == "~/*" || t == "$HOME" || t == "$HOME/" || t == "$HOME/*" || t == "${HOME}" || t == "${HOME}/" || t == "${HOME}/*") {
			return true
		}
	}
	return false
}

func targetsBlockDevice(args []string, prefix string) bool {
	want := prefix + "/dev/"
	for _, raw := range args {
		if t := strings.Trim(strings.TrimSpace(raw), `"'`); len(t) > len(want) && strings.HasPrefix(strings.ToLower(t), want) {
			return true
		}
	}
	return false
}

// detectForkBomb scans shell tokens for recursive fork-bomb definitions of any identifier name.
func detectForkBomb(cmd string) string {
	var toks []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			toks, cur = append(toks, cur.String()), strings.Builder{}
		}
	}
	for i := 0; i < len(cmd); i++ {
		switch ch := cmd[i]; ch {
		case ' ', '\t', '\r', '\n', '\'', '"':
			flush()
		case '(', ')', '{', '}', '|', '&', ';':
			flush()
			toks = append(toks, string(ch))
		default:
			cur.WriteByte(ch)
		}
	}
	flush()
	for i := 0; i < len(toks); i++ {
		name, j := toks[i], i+1
		if name == "function" && j < len(toks) && isForkBombIdent(toks[j]) {
			name, j = toks[j], j+1
		} else if !isForkBombIdent(name) {
			continue
		}
		if j+1 < len(toks) && toks[j] == "(" && toks[j+1] == ")" {
			j += 2
		} else if toks[i] != "function" {
			continue
		}
		if j >= len(toks) || toks[j] != "{" {
			continue
		}
		for k := j + 1; k+2 < len(toks) && toks[k] != "}"; k++ {
			if toks[k] == name && toks[k+1] == "|" && toks[k+2] == name {
				return "blocked catastrophic shell fork bomb"
			}
		}
	}
	return ""
}

func isForkBombIdent(tok string) bool {
	if tok == ":" {
		return true
	}
	for i := 0; i < len(tok); i++ {
		if c := tok[i]; !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || (i > 0 && ((c >= '0' && c <= '9') || c == ':' || c == '-'))) {
			return false
		}
	}
	return tok != ""
}

func splitShellSegments(cmdLine string) ([][]string, []string) {
	var segs [][]string
	var nested, curSeg []string
	var curTok strings.Builder
	hasTok, inS, inD := false, false, false
	flushTok := func() {
		if hasTok {
			curSeg, hasTok = append(curSeg, curTok.String()), false
			curTok.Reset()
		}
	}
	flushSeg := func() {
		flushTok()
		if len(curSeg) > 0 {
			segs, curSeg = append(segs, curSeg), nil
		}
	}
	for i, n := 0, len(cmdLine); i < n; i++ {
		ch := cmdLine[i]
		if !inS && ((ch == '$' && i+1 < n && cmdLine[i+1] == '(') || ch == '`') {
			sub, end := extractSubst(cmdLine, i)
			if strings.TrimSpace(sub) != "" {
				nested = append(nested, sub)
			}
			i = end
			continue
		}
		if inS || inD {
			if (inS && ch == '\'') || (inD && ch == '"') {
				inS, inD = false, false
			} else if inD && ch == '\\' && i+1 < n && cmdLine[i+1] == '"' {
				i++
				curTok.WriteByte('"')
			} else {
				curTok.WriteByte(ch)
			}
			hasTok = true
			continue
		}
		switch ch {
		case '\'', '"':
			inS, inD, hasTok = ch == '\'', ch == '"', true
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
	return segs, nested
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
	depth, inS, inD := 1, false, false
	for i := pos + 2; i < len(s); i++ {
		switch ch := s[i]; {
		case inS, inD && ch != '\\':
			inS, inD = inS && ch != '\'', inD && ch != '"'
		case ch == '\\' && i+1 < len(s):
			i++
		case ch == '\'', ch == '"':
			inS, inD = ch == '\'', ch == '"'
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
	for i := 0; i < eq; i++ {
		if c := tok[i]; !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || (i > 0 && c >= '0' && c <= '9')) {
			return false
		}
	}
	return eq > 0
}

func normalizeBinaryName(token string) string {
	t := strings.Trim(strings.TrimSpace(token), `"'`)
	if idx := strings.LastIndexAny(t, `/\`); idx >= 0 {
		t = t[idx+1:]
	}
	t = strings.ToLower(t)
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		t = strings.TrimSuffix(t, ext)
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
