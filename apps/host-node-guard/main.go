// Package main implements the delivery-gate host-node-guard executable guard app.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

const maxNestDepth = 8

var (
	defaultBinaries    = []string{"node", "npm", "npx", "yarn", "pnpm", "bun", "deno"}
	defaultExemptTools = []string{"exec", "slot_exec"}
	hostExecTools      = map[string]bool{
		"bash": true, "run_command": true, "shell": true, "sh": true,
		"zsh": true, "terminal": true, "run_shell": true, "run_shell_command": true,
		"execute_command": true, "exec_command": true, "powershell": true, "pwsh": true, "cmd": true,
	}
	nestedShells = map[string]bool{
		"sh": true, "bash": true, "zsh": true, "dash": true,
		"pwsh": true, "powershell": true, "cmd": true,
	}
	sudoValFlags = map[string]bool{
		"-u": true, "-g": true, "-C": true, "-D": true, "-R": true, "-T": true,
		"-h": true, "-p": true, "-r": true, "-t": true, "-U": true,
		"--user": true, "--group": true, "--chdir": true, "--chroot": true,
		"--close-from": true, "--host": true, "--prompt": true, "--role": true,
		"--type": true, "--other-user": true,
	}
	xargsValFlags = map[string]bool{
		"-a": true, "-d": true, "-E": true, "-e": true, "-I": true,
		"-L": true, "-l": true, "-n": true, "-P": true, "-s": true,
		"--arg-file": true, "--delimiter": true, "--eof": true, "--replace": true,
		"--max-lines": true, "--max-args": true, "--max-procs": true, "--max-chars": true,
	}
)

type hostNodeGuardApp struct {
	initOptions map[string]any
}

var (
	_ sdk.Guard       = (*hostNodeGuardApp)(nil)
	_ sdk.Initializer = (*hostNodeGuardApp)(nil)
)

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "host-node-guard", Version: "0.1.0"}
}

func newApp() *hostNodeGuardApp {
	return &hostNodeGuardApp{}
}

func (a *hostNodeGuardApp) Initialize(_ context.Context, params map[string]any) error {
	if opts, ok := params["options"].(map[string]any); ok {
		a.initOptions = opts
	}
	return nil
}

func (a *hostNodeGuardApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	toolName := strings.TrimSpace(strVal(params["tool_name"]))
	args := mapVal(params["args"])
	opts := mergeOptions(a.initOptions, mapVal(params["options"]))

	toolName, args = unwrapMCPTool(toolName, args)
	if toolName == "" {
		return sdk.GuardResult{}, nil
	}

	exempt := toLowerSet(stringListOption(opts, "exempt_tools", defaultExemptTools))
	toolLower := strings.ToLower(toolName)
	if strings.HasPrefix(toolLower, "mcp_") || exempt[toolLower] || !hostExecTools[toolLower] {
		return sdk.GuardResult{}, nil
	}

	mode := "ask"
	if strings.EqualFold(strings.TrimSpace(strVal(opts["mode"])), "deny") {
		mode = "deny"
	}

	binaries := normalizedBinarySet(stringListOption(opts, "binaries", defaultBinaries))
	if len(binaries) == 0 {
		return sdk.GuardResult{}, nil
	}

	cmdLine := firstNonEmpty(
		strVal(args["CommandLine"]),
		strVal(args["command"]),
		strVal(args["cmd"]),
		strVal(args["script"]),
	)
	var matched string
	if strings.TrimSpace(cmdLine) != "" {
		matched = findGuardedBinaryInCommand(cmdLine, binaries, 0)
	} else if toks := stringSlice(params["tokens"]); len(toks) > 0 {
		matched = findGuardedBinaryInSegment(toks, binaries, 0)
	}
	if matched == "" {
		return sdk.GuardResult{}, nil
	}
	if mode == "deny" {
		return sdk.GuardDenyResult(fmt.Sprintf("host-node-guard: %q is blocked on the host; run JavaScript runtimes inside an isolated container slot", matched)), nil
	}
	return sdk.GuardAskResult(fmt.Sprintf("host-node-guard: confirm host execution of %q or run inside an isolated container slot", matched)), nil
}

func unwrapMCPTool(toolName string, args map[string]any) (string, map[string]any) {
	if !strings.EqualFold(toolName, "call_mcp_tool") {
		return toolName, args
	}
	inner := firstNonEmpty(strVal(args["ToolName"]), strVal(args["tool_name"]), strVal(args["name"]))
	if inner == "" {
		return toolName, args
	}
	innerArgs := mapVal(args["Arguments"])
	if len(innerArgs) == 0 {
		innerArgs = mapVal(args["arguments"])
	}
	return strings.TrimSpace(inner), innerArgs
}

func findGuardedBinaryInCommand(cmdLine string, binaries map[string]bool, depth int) string {
	if depth > maxNestDepth || strings.TrimSpace(cmdLine) == "" {
		return ""
	}
	segments, nested := splitShellSegments(cmdLine)
	for _, seg := range segments {
		if bin := findGuardedBinaryInSegment(seg, binaries, depth); bin != "" {
			return bin
		}
	}
	for _, sub := range nested {
		if bin := findGuardedBinaryInCommand(sub, binaries, depth+1); bin != "" {
			return bin
		}
	}
	return ""
}

func findGuardedBinaryInSegment(seg []string, binaries map[string]bool, depth int) string {
	if depth > maxNestDepth || len(seg) == 0 {
		return ""
	}
	cmdTok, rest := unwrapCommandSegment(seg)
	if cmdTok == "" {
		return ""
	}
	bin := normalizeBinaryName(cmdTok)
	if binaries[bin] {
		return bin
	}
	if nestedShells[bin] {
		if payload := extractShellPayload(bin, rest); payload != "" {
			return findGuardedBinaryInCommand(payload, binaries, depth+1)
		}
	}
	return ""
}

func splitShellSegments(cmdLine string) ([][]string, []string) {
	var segments [][]string
	var nested []string
	var curSeg []string
	var curTok strings.Builder
	hasTok := false

	flushTok := func() {
		if hasTok {
			curSeg = append(curSeg, curTok.String())
			curTok.Reset()
			hasTok = false
		}
	}
	flushSeg := func() {
		flushTok()
		if len(curSeg) > 0 {
			segments = append(segments, curSeg)
			curSeg = nil
		}
	}

	inSingle, inDouble := false, false
	n := len(cmdLine)
	for i := 0; i < n; i++ {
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
		if ch == '$' && i+1 < n && cmdLine[i+1] == '(' {
			sub, end := extractCmdSubst(cmdLine, i+2)
			if strings.TrimSpace(sub) != "" {
				nested = append(nested, sub)
			}
			i = end
			continue
		}
		if ch == '`' {
			sub, end := extractBacktick(cmdLine, i+1)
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
			inSingle = true
			hasTok = true
		case '"':
			inDouble = true
			hasTok = true
		case '\\':
			if i+1 < n && (cmdLine[i+1] == ' ' || cmdLine[i+1] == '"' || cmdLine[i+1] == '\'') {
				curTok.WriteByte(cmdLine[i+1])
				i++
			} else {
				curTok.WriteByte(ch)
			}
			hasTok = true
		case ' ', '\t', '\r':
			flushTok()
		case ';', '\n', '(', ')', '{', '}':
			flushSeg()
		case '&':
			if i+1 < n && cmdLine[i+1] == '&' {
				i++
			}
			flushSeg()
		case '|':
			if i+1 < n && cmdLine[i+1] == '|' {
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

func extractCmdSubst(s string, start int) (string, int) {
	depth := 1
	inSingle, inDouble := false, false
	for i := start; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < len(s) {
				i++
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '\\':
			if i+1 < len(s) {
				i++
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return s[start:i], i
			}
		}
	}
	return s[start:], len(s) - 1
}

func extractBacktick(s string, start int) (string, int) {
	for i := start; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '`' {
			return s[start:i], i
		}
	}
	return s[start:], len(s) - 1
}

func unwrapCommandSegment(seg []string) (string, []string) {
	i := 0
	for i < len(seg) {
		tok := strings.TrimSpace(seg[i])
		if tok == "" || isEnvAssignment(tok) {
			i++
			continue
		}
		base := normalizeBinaryName(tok)
		switch base {
		case "env":
			i = skipWrapperArgs(seg, i+1, map[string]bool{"-u": true, "-C": true, "-S": true, "--unset": true, "--chdir": true}, true)
		case "sudo":
			i = skipWrapperArgs(seg, i+1, sudoValFlags, true)
		case "xargs":
			i = skipWrapperArgs(seg, i+1, xargsValFlags, false)
		case "exec":
			i = skipWrapperArgs(seg, i+1, map[string]bool{"-a": true}, false)
		case "time":
			i = skipWrapperArgs(seg, i+1, map[string]bool{"-f": true, "-o": true, "--format": true, "--output": true}, false)
		case "nohup":
			i++
			if i < len(seg) && strings.TrimSpace(seg[i]) == "--" {
				i++
			}
		case "command":
			i++
			for i < len(seg) {
				arg := strings.TrimSpace(seg[i])
				if arg == "--" {
					i++
					break
				}
				if !strings.HasPrefix(arg, "-") || arg == "-" {
					break
				}
				if strings.ContainsAny(arg[1:], "vV") {
					return "", nil
				}
				i++
			}
		default:
			return tok, seg[i+1:]
		}
	}
	return "", nil
}

func skipWrapperArgs(seg []string, start int, valFlags map[string]bool, skipEnv bool) int {
	i := start
	for i < len(seg) {
		arg := strings.TrimSpace(seg[i])
		if arg == "" {
			i++
			continue
		}
		if arg == "--" {
			return i + 1
		}
		if skipEnv && isEnvAssignment(arg) {
			i++
			continue
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			return i
		}
		if valFlags[arg] {
			i += 2
			continue
		}
		i++
	}
	return i
}

func extractShellPayload(shell string, args []string) string {
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		low := strings.ToLower(arg)
		if shell == "cmd" {
			if (low == "/c" || low == "/k") && i+1 < len(args) {
				return strings.Join(args[i+1:], " ")
			}
			continue
		}
		if shell == "pwsh" || shell == "powershell" {
			if (low == "-c" || low == "-command") && i+1 < len(args) {
				return strings.Join(args[i+1:], " ")
			}
			continue
		}
		if arg == "--" {
			return ""
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsRune(arg[1:], 'c') {
			if i+1 < len(args) {
				return args[i+1]
			}
		}
	}
	return ""
}

func isEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for idx := 0; idx < eq; idx++ {
		c := tok[idx]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if (idx == 0 && !isLetter) || (!isLetter && !isDigit) {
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

func normalizedBinarySet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		if norm := normalizeBinaryName(item); norm != "" {
			out[norm] = true
		}
	}
	return out
}

func toLowerSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		if s := strings.ToLower(strings.TrimSpace(item)); s != "" {
			out[s] = true
		}
	}
	return out
}

func mergeOptions(base, override map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func stringListOption(opts map[string]any, key string, fallback []string) []string {
	raw, ok := opts[key]
	if !ok || raw == nil {
		return fallback
	}
	return stringSlice(raw)
}

func stringSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	default:
		return nil
	}
}

func mapVal(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func main() {
	os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout))
}
