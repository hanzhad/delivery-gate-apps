package main

import (
	"path/filepath"
	"strings"
	"unicode"
)

type guardConfig struct{ allowSudoPrefixes [][]string }
type cmdInfo struct{ hasSubshell, hasBacktick, hasRedirect bool }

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
	pipeShells          = setOf("sh", "bash", "dash", "zsh", "ksh", "ash", "pwsh", "powershell", "cmd", "iex", "invoke-expression")
	readOnlyDiscovery   = setOf("where", "get-command", "which", "echo")
	wingetReadOnly      = setOf("list", "show", "search", "info", "features", "settings", "--version", "-v", "--info", "--help", "-h", "help")
	chocoReadOnly       = setOf("list", "search", "find", "info", "outdated", "--version", "-v", "--help", "-h", "help")
	safeRootSimple      = setOf("true", "df", "ls", "stat", "lsblk", "free", "uptime")
	ipObjects           = setOf("addr", "a", "link", "l", "route", "r", "neigh", "n")
	ipSafeFlags         = setOf("-j", "-br", "-4", "-6", "-o", "-s")
	systemctlVerbs      = setOf("status", "show", "list-units", "list-unit-files", "list-timers", "list-sockets", "is-active", "is-enabled", "is-failed", "cat", "version")
	dockerSimple        = setOf("ps", "images", "info", "stats")
	posixBoolLong       = setOf("--login", "--norc", "--noprofile", "--posix", "--noediting", "--nobraceexpansion", "--restricted", "--verbose", "--interactive")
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
		if strings.TrimSpace(e) == "" || strings.ContainsAny(e, ";|&><`$\n\r()") || !ok || len(segs) != 1 || len(segs[0]) == 0 || info.hasSubshell || info.hasBacktick || info.hasRedirect {
			return cfg, "invalid allow_sudo_prefixes entry"
		}
		t := segs[0]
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

func hasRawHostToolRef(s string) bool {
	low := strings.ToLower(strings.ReplaceAll(s, "`", ""))
	isID := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-' }
	for _, kw := range []string{"sudo", "winget", "choco", "wsl"} {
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

func splitSegments(cmd string) ([][]string, cmdInfo, bool) {
	var segs [][]string
	var cur []string
	var tok strings.Builder
	var info cmdInfo
	inTok, inSingle, inDouble := false, false, false
	flushTok := func() {
		if inTok {
			cur, inTok = append(cur, tok.String()), false
			tok.Reset()
		}
	}
	flushSeg := func() {
		flushTok()
		if len(cur) > 0 {
			segs, cur = append(segs, cur), nil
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
			} else {
				info.hasSubshell = info.hasSubshell || (c == '$' && i+1 < len(cmd) && cmd[i+1] == '(')
				info.hasBacktick = info.hasBacktick || c == '`'
				tok.WriteByte(c)
			}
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
			flushSeg()
		case '|', '&':
			if i+1 < len(cmd) && cmd[i+1] == c {
				i++
			}
			flushSeg()
		case '>', '<':
			info.hasRedirect = true
			flushTok()
		default:
			info.hasBacktick = info.hasBacktick || c == '`'
			info.hasSubshell = info.hasSubshell || (c == '$' && i+1 < len(cmd) && cmd[i+1] == '(')
			tok.WriteByte(c)
			inTok = true
		}
	}
	if inSingle || inDouble {
		return nil, info, false
	}
	flushSeg()
	return segs, info, true
}

func evalCommand(cmd string, cfg guardConfig, depth int) string {
	if depth > 4 {
		return "command nesting depth exceeded"
	}
	if strings.TrimSpace(cmd) == "" {
		return ""
	}
	segs, info, ok := splitSegments(cmd)
	if !ok {
		return "ambiguous or unclosed quote requires confirmation"
	}
	if (info.hasBacktick || info.hasSubshell) && hasRawHostToolRef(cmd) {
		return "substitution or backtick obfuscation with host tool requires confirmation"
	}
	if info.hasBacktick {
		if dSegs, _, dOK := splitSegments(strings.ReplaceAll(cmd, "`", "")); dOK {
			for _, ds := range dSegs {
				if r := evalSegment(ds, len(dSegs) == 1, info, cfg, depth+1); r != "" {
					return r
				}
			}
		}
	}
	single := len(segs) == 1
	if single && !info.hasSubshell && !info.hasBacktick && !info.hasRedirect && len(segs[0]) >= 4 && (segs[0][0] == "ado" || segs[0][0] == "devcontainer-orchestrator") && segs[0][1] == "exec" {
		for i := 2; i+1 < len(segs[0]); i++ {
			if segs[0][i] == "--" {
				return ""
			}
		}
	}
	for i, seg := range segs {
		if !single && i > 0 && pipeShells[baseNameLower(seg[0])] && hasRawHostToolRef(cmd) {
			return "piping host tool command into shell requires confirmation"
		}
		if r := evalSegment(seg, single, info, cfg, depth); r != "" {
			return r
		}
	}
	return ""
}

func evalSegment(toks []string, single bool, info cmdInfo, cfg guardConfig, depth int) string {
	if len(toks) == 0 {
		return ""
	}
	clean, bin := single && !info.hasSubshell && !info.hasBacktick && !info.hasRedirect, baseNameLower(toks[0])
	switch {
	case posixShells[bin]:
		foundC, args := false, toks[1:]
		for i := 0; i < len(args); i++ {
			a := args[i]
			if a == "--" {
				if foundC && i+1 < len(args) {
					return evalCommand(args[i+1], cfg, depth+1)
				}
				break
			}
			if strings.HasPrefix(a, "--") {
				if a == "--rcfile" || a == "--init-file" {
					if i+1 >= len(args) {
						return "confirm shell command with incomplete option"
					}
					i++
				} else if !posixBoolLong[a] {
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
				return evalCommand(a, cfg, depth+1)
			} else {
				break
			}
		}
	case pwshShells[bin]:
		for i := 1; i < len(toks); i++ {
			switch strings.ToLower(toks[i]) {
			case "-encodedcommand", "-enc", "-ec":
				return "PowerShell encoded command requires confirmation"
			case "-command", "-c":
				if i+1 < len(toks) {
					return evalCommand(strings.Join(toks[i+1:], " "), cfg, depth+1)
				}
			}
		}
	case readOnlyDiscovery[bin]:
		if !clean {
			return "confirm discovery command with chaining, piping, redirects, or substitution"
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
		return evalWSL(toks[1:], single, info, cfg, depth)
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

func evalWSL(args []string, single bool, info cmdInfo, cfg guardConfig, depth int) string {
	isRoot, i := false, 0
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
			i++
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
	if i < len(args) {
		return evalSegment(args[i:], single, info, cfg, depth+1)
	}
	return ""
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
