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
	defaultExemptTools = []string{"exec", "slot_exec", "shell_exec"}
	hostExecTools      = toSet("bash run_command shell sh zsh terminal run_shell run_shell_command execute_command exec_command powershell pwsh cmd")
	nestedShells       = toSet("sh bash zsh dash pwsh powershell cmd")
	wrapperValFlags    = map[string]map[string]bool{
		"env":     toSet("-u -C --unset --chdir"),
		"sudo":    toSet("-u -g -C -D -R -T -h -p -r -t -U --user --group --chdir --chroot --close-from --host --prompt --role --type --other-user"),
		"xargs":   toSet("-a -d -E -e -I -L -l -n -P -s --arg-file --delimiter --eof --replace --max-lines --max-args --max-procs --max-chars"),
		"exec":    toSet("-a"),
		"time":    toSet("-f -o --format --output"),
		"timeout": toSet("-k --kill-after -s --signal"),
		"nice":    toSet("-n --adjustment"),
		"setsid":  {},
		"stdbuf":  toSet("-i --input -o --output -e --error"),
		"ionice":  toSet("-c --class -n --classdata -p --pid -P --pgid -u --uid"),
		"watch":   toSet("-n --interval"),
		"doas":    toSet("-C -u"),
		"strace":  toSet("-e -o -p -s -u -E -P -S -a -b -I -O"),
	}
)

type hostNodeGuardApp struct{ initOptions map[string]any }

var (
	_ sdk.Guard       = (*hostNodeGuardApp)(nil)
	_ sdk.Initializer = (*hostNodeGuardApp)(nil)
)

func appMeta() sdk.AppMeta      { return sdk.AppMeta{Name: "host-node-guard", Version: "0.1.0"} }
func newApp() *hostNodeGuardApp { return &hostNodeGuardApp{} }

func (a *hostNodeGuardApp) Initialize(_ context.Context, params map[string]any) error {
	if opts, ok := params["options"].(map[string]any); ok {
		a.initOptions = opts
	}
	return nil
}

func (a *hostNodeGuardApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	toolName, args := unwrapMCPTool(strings.TrimSpace(strVal(params["tool_name"])), mapVal(params["args"]))
	if toolName == "" {
		return sdk.GuardResult{}, nil
	}
	opts := map[string]any{}
	for k, v := range a.initOptions {
		opts[k] = v
	}
	for k, v := range mapVal(params["options"]) {
		opts[k] = v
	}
	exempt := mapSet(stringListOption(opts, "exempt_tools", defaultExemptTools), func(s string) string { return strings.ToLower(strings.TrimSpace(s)) })
	toolLower := strings.ToLower(toolName)
	if strings.HasPrefix(toolLower, "mcp_") || exempt[toolLower] || !hostExecTools[toolLower] {
		return sdk.GuardResult{}, nil
	}
	binaries := mapSet(stringListOption(opts, "binaries", defaultBinaries), normalizeBinaryName)
	if len(binaries) == 0 {
		return sdk.GuardResult{}, nil
	}
	cmdLine := firstNonEmpty(strVal(args["CommandLine"]), strVal(args["command"]), strVal(args["cmd"]), strVal(args["script"]))
	var matched string
	if strings.TrimSpace(cmdLine) != "" {
		matched = findGuardedInCmd(cmdLine, binaries, 0)
	} else if toks := stringSlice(params["tokens"]); len(toks) > 0 {
		matched = findGuardedInSeg(toks, binaries, 0)
	}
	if matched == "" {
		return sdk.GuardResult{}, nil
	}
	if strings.EqualFold(strings.TrimSpace(strVal(opts["mode"])), "deny") {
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
	if innerArgs := mapVal(args["Arguments"]); len(innerArgs) > 0 {
		return strings.TrimSpace(inner), innerArgs
	}
	return strings.TrimSpace(inner), mapVal(args["arguments"])
}

func findGuardedInCmd(cmdLine string, binaries map[string]bool, depth int) string {
	if depth > maxNestDepth || strings.TrimSpace(cmdLine) == "" {
		return ""
	}
	segments, nested := splitShellSegments(cmdLine)
	for _, seg := range segments {
		if bin := findGuardedInSeg(seg, binaries, depth); bin != "" {
			return bin
		}
	}
	for _, sub := range nested {
		if bin := findGuardedInCmd(sub, binaries, depth+1); bin != "" {
			return bin
		}
	}
	return ""
}

func findGuardedInSeg(seg []string, binaries map[string]bool, depth int) string {
	if depth > maxNestDepth || len(seg) == 0 {
		return ""
	}
	cmdTok, rest, nestedCmd := unwrapCommandSegment(seg)
	if nestedCmd != "" {
		return findGuardedInCmd(nestedCmd, binaries, depth+1)
	}
	if cmdTok == "" {
		return ""
	}
	bin := normalizeBinaryName(cmdTok)
	if binaries[bin] {
		return bin
	}
	if nestedShells[bin] {
		if payload := extractShellPayload(bin, rest); payload != "" {
			return findGuardedInCmd(payload, binaries, depth+1)
		}
	}
	return ""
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

func unwrapCommandSegment(seg []string) (string, []string, string) {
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
				return "", nil, splitCmd
			}
			i = next
			if base == "timeout" && i < len(seg) {
				i++
			} else if base == "watch" && i+1 == len(seg) {
				return "", nil, seg[i]
			}
			continue
		}
		if base == "nohup" {
			if i++; i < len(seg) && strings.TrimSpace(seg[i]) == "--" {
				i++
			}
			continue
		}
		if base == "command" {
			for i++; i < len(seg); i++ {
				arg := strings.TrimSpace(seg[i])
				if arg == "--" {
					i++
					break
				}
				if !strings.HasPrefix(arg, "-") || arg == "-" {
					break
				}
				if strings.ContainsAny(arg[1:], "vV") {
					return "", nil, ""
				}
			}
			continue
		}
		return tok, seg[i+1:], ""
	}
	return "", nil, ""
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
		case valFlags[arg]:
			i += 2
		default:
			i++
		}
	}
	return len(seg), ""
}

func extractShellPayload(shell string, args []string) string {
	for i := 0; i < len(args); i++ {
		arg, low := strings.TrimSpace(args[i]), strings.ToLower(strings.TrimSpace(args[i]))
		if shell == "cmd" && (low == "/c" || low == "/k") && i+1 < len(args) {
			return strings.Join(args[i+1:], " ")
		}
		if (shell == "pwsh" || shell == "powershell") && (low == "-c" || low == "-command") && i+1 < len(args) {
			return strings.Join(args[i+1:], " ")
		}
		if shell != "cmd" && shell != "pwsh" && shell != "powershell" {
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

func mapSet(items []string, fn func(string) string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		if s := fn(item); s != "" {
			out[s] = true
		}
	}
	return out
}

func stringListOption(opts map[string]any, key string, fallback []string) []string {
	if raw, ok := opts[key]; ok && raw != nil {
		return stringSlice(raw)
	}
	return fallback
}

func stringSlice(v any) []string {
	if s, ok := v.([]string); ok {
		return s
	}
	if s, ok := v.([]any); ok {
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}

func mapVal(v any) map[string]any { m, _ := v.(map[string]any); return m }
func strVal(v any) string         { s, _ := v.(string); return s }
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func main() { os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout)) }
