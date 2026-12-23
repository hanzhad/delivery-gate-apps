// Package main implements the delivery-gate host-shell-exec-guard guard app.
package main

import (
	"context"
	"os"
	"regexp"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

const (
	actionNone     = 0
	actionAsk      = 1
	actionDeny     = 2
	maxUnwrapDepth = 3
)

var (
	execTools = toSet("bash run_command shell sh zsh terminal run_shell run_shell_command execute_command exec_command shell_exec powershell pwsh cmd")

	posixFetchRe  = regexp.MustCompile(`(?i)(?:^|[\s;&(/\\])(?:curl|wget)(?:\.exe)?(?:\s|$)`)
	pwshFetchRe   = regexp.MustCompile(`(?i)(?:^|[\s;&(/\\])(?:irm|iwr|invoke-restmethod|invoke-webrequest)(?:\s|$)`)
	curlOnlyRe    = regexp.MustCompile(`(?i)(?:^|[\s;&(/\\])curl(?:\.exe)?(?:\s|$)`)
	b64DecodeRe   = regexp.MustCompile(`(?i)\bbase64\b.*(?:\s-d\b|\s--decode\b)`)
	shellSinkRe   = regexp.MustCompile(`(?i)^\s*(?:(?:sudo|doas|env|command|exec|nohup)\s+)*(?:[/\\]\S*[/\\])?(?:sh|bash|zsh|dash|ksh|pwsh|powershell|cmd|python3?|node|perl|ruby)(?:\.exe)?(?:\s|$)`)
	pwshSinkRe    = regexp.MustCompile(`(?i)^\s*(?:iex|invoke-expression)(?:\s|$)`)
	pwshEncRe     = regexp.MustCompile(`(?i)\b(?:powershell|pwsh)(?:\.exe)?\b.*(?:\s-(?:enc|encodedcommand|ec)\b|\s-(?:exec|executionpolicy)\s+bypass\b)`)
	fromB64Re     = regexp.MustCompile(`(?i)(?:frombase64string|\bcertutil(?:\.exe)?\b.*(?:\s-urlcache\b|\s-decode\b))`)
	evalCmdRe     = regexp.MustCompile(`(?i)(?:^|[\s;&])eval(?:\s|$)`)
	evalNetRe     = regexp.MustCompile("(?i)\\beval\\b.*(?:\\$\\(|`)\\s*(?:curl|wget|base64)\\b")
	procSubNetRe  = regexp.MustCompile(`(?i)(?:^|[\s;&])(?:bash|sh|zsh|dash|source|\.)\s+<\(\s*(?:curl|wget)\b`)
	iexSubNetRe   = regexp.MustCompile(`(?i)\b(?:iex|invoke-expression)\s*\(\s*(?:irm|iwr|invoke-restmethod|invoke-webrequest)\b`)
	mshtaRe       = regexp.MustCompile(`(?i)(?:^|[\s;&])mshta(?:\.exe)?\s+(?:https?|javascript|vbscript):`)
	bitsadminRe   = regexp.MustCompile(`(?i)(?:^|[\s;&])bitsadmin(?:\.exe)?\b.*\s/transfer\b`)
	envPoisonRe   = regexp.MustCompile(`(?i)(?:^|[\s;&])(?:LD_PRELOAD|LD_LIBRARY_PATH|DYLD_INSERT_LIBRARIES|NODE_OPTIONS|PYTHONPATH|BASH_ENV)=`)
	shellMutateRe   = regexp.MustCompile(`(?i)(?:^|[\s;&])(?:export\s+PATH=|alias\s+|typeset\s+|declare\s+(?:-[^\s;&]*\s+)*-[a-zA-Z]*[xf]\b|set-item\s+env:)`)
	ambiguousRiskRe = regexp.MustCompile(`(?i)(?:\b(?:curl|wget|irm|iwr|invoke-restmethod|invoke-webrequest|iex|invoke-expression|eval|base64|frombase64string|certutil|mshta|bitsadmin)\b|(?:^|[\s;&])-(?:enc|encodedcommand|ec)\b|\b(?:LD_PRELOAD|LD_LIBRARY_PATH|DYLD_INSERT_LIBRARIES|NODE_OPTIONS|PYTHONPATH|BASH_ENV)\s*=)`)
)

type finding struct {
	rank   int
	reason string
}

type hostShellExecGuardApp struct{ initOptions map[string]any }

var (
	_ sdk.Guard       = (*hostShellExecGuardApp)(nil)
	_ sdk.Initializer = (*hostShellExecGuardApp)(nil)
)

func appMeta() sdk.AppMeta           { return sdk.AppMeta{Name: "host-shell-exec-guard", Version: "0.1.0"} }
func newApp() *hostShellExecGuardApp { return &hostShellExecGuardApp{} }

func (a *hostShellExecGuardApp) Initialize(_ context.Context, params map[string]any) error {
	if opts, ok := params["options"].(map[string]any); ok {
		a.initOptions = opts
	}
	return nil
}

type commandSegment struct {
	tokens      []string
	joinerAfter string
}

type evalContext struct {
	isExec          bool
	parseAmbiguous  bool
	parseStatus     string
	shellDialect    string
	execPipeline    []string
	commandSegments []commandSegment
}

func parseEvalContext(params map[string]any) evalContext {
	ctxMap := mapVal(params["context"])
	var out evalContext
	if v, ok := ctxMap["is_exec"]; ok {
		out.isExec = boolVal(v)
	} else {
		out.isExec = boolVal(params["is_exec"])
	}
	if v, ok := ctxMap["parse_ambiguous"]; ok {
		out.parseAmbiguous = boolVal(v)
	} else {
		out.parseAmbiguous = boolVal(params["parse_ambiguous"])
	}
	out.parseStatus = strings.ToLower(strings.TrimSpace(firstNonEmpty(strVal(ctxMap["parse_status"]), strVal(params["parse_status"]))))
	out.shellDialect = strings.ToLower(strings.TrimSpace(firstNonEmpty(strVal(ctxMap["shell_dialect"]), strVal(params["shell_dialect"]))))
	ctxPipes := stringSlice(ctxMap["exec_pipeline"])
	if len(ctxPipes) > 0 {
		out.execPipeline = append(out.execPipeline, ctxPipes...)
	} else {
		out.execPipeline = append(out.execPipeline, stringSlice(params["exec_pipeline"])...)
	}
	out.execPipeline = append(out.execPipeline, stringSlice(ctxMap["pipelines"])...)
	out.execPipeline = append(out.execPipeline, stringSlice(params["pipelines"])...)
	out.commandSegments = parseCommandSegments(ctxMap["command_segments"])
	if len(out.commandSegments) == 0 {
		out.commandSegments = parseCommandSegments(params["command_segments"])
	}
	return out
}

func parseCommandSegments(v any) []commandSegment {
	var out []commandSegment
	switch items := v.(type) {
	case []map[string]any:
		for _, m := range items {
			if seg := parseOneSegment(m); len(seg.tokens) > 0 {
				out = append(out, seg)
			}
		}
	case []any:
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				if seg := parseOneSegment(m); len(seg.tokens) > 0 {
					out = append(out, seg)
				}
			}
		}
	}
	return out
}

func parseOneSegment(m map[string]any) commandSegment {
	return commandSegment{
		tokens:      stringSlice(m["tokens"]),
		joinerAfter: strings.TrimSpace(strVal(m["joiner_after"])),
	}
}

func (a *hostShellExecGuardApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	ctx := parseEvalContext(params)
	toolName, args := unwrapMCPTool(strings.TrimSpace(strVal(params["tool_name"])), mapVal(params["args"]))
	if !ctx.isExec && (toolName == "" || !execTools[strings.ToLower(toolName)]) {
		return sdk.GuardResult{}, nil
	}
	opts := mergeMaps(a.initOptions, mapVal(params["options"]))
	pipeRank := modeRank(strVal(opts["pipe_mode"]), actionDeny)
	obfRank := modeRank(strVal(opts["obfuscated_mode"]), actionDeny)
	evalRank := modeRank(strVal(opts["eval_mode"]), actionAsk)
	lolbinRank := modeRank(strVal(opts["lolbin_mode"]), actionDeny)
	envRank := modeRank(strVal(opts["env_mutation_mode"]), actionAsk)

	isPS := isPowerShellContext(ctx.shellDialect, toolName)
	var findings []finding
	cmd := firstNonEmpty(strVal(args["CommandLine"]), strVal(args["command"]), strVal(args["cmd"]), strVal(args["script"]))
	if strings.TrimSpace(cmd) == "" {
		cmd = strings.Join(stringSlice(params["tokens"]), " ")
	}
	if ctx.parseAmbiguous && hasAmbiguousRisk(cmd, isPS) {
		findings = append(findings, finding{actionAsk, "ambiguous shell parse requires confirmation (TH-311)"})
	}
	if ctx.parseStatus == "ok" && len(ctx.commandSegments) > 0 {
		findings = append(findings, evalCommandSegments(ctx.commandSegments, pipeRank, obfRank, evalRank, lolbinRank, envRank, isPS)...)
	} else if strings.TrimSpace(cmd) != "" {
		findings = append(findings, evalCommand(cmd, pipeRank, obfRank, evalRank, lolbinRank, envRank, isPS)...)
	}
	for _, pipe := range ctx.execPipeline {
		if strings.TrimSpace(pipe) != "" {
			findings = append(findings, evalPipeLine(pipe, pipeRank, obfRank, isPS)...)
		}
	}
	return mergeFindings(findings), nil
}

func isPowerShellContext(shellDialect, toolName string) bool {
	if shellDialect != "" {
		return shellDialect == "powershell" || shellDialect == "pwsh"
	}
	return pwshShells[baseCmdName(toolName)]
}

func hasAmbiguousRisk(cmd string, isPS bool) bool {
	if ambiguousRiskRe.MatchString(cmd) {
		return true
	}
	unquoted := stripQuoted(cmd, isPS)
	if segs := splitUnquotedPipes(cmd, isPS); len(segs) >= 2 {
		for _, seg := range segs[1:] {
			if shellSinkRe.MatchString(seg) || pwshSinkRe.MatchString(seg) {
				return true
			}
		}
	}
	return strings.Contains(unquoted, "<(")
}

func evalCommandSegments(segs []commandSegment, pipeRank, obfRank, evalRank, lolbinRank, envRank int, isPS bool) []finding {
	var out []finding
	var pipeGroup []commandSegment
	flushPipe := func() {
		if len(pipeGroup) >= 2 {
			out = append(out, evalPipeSegmentGroup(pipeGroup, pipeRank, obfRank)...)
		}
		pipeGroup = nil
	}
	for _, seg := range segs {
		if len(seg.tokens) == 0 {
			flushPipe()
			continue
		}
		out = append(out, evalSegmentTokens(seg.tokens, 0, pipeRank, obfRank, evalRank, lolbinRank, envRank, isPS)...)
		pipeGroup = append(pipeGroup, seg)
		if seg.joinerAfter != "|" {
			flushPipe()
		}
	}
	flushPipe()
	return out
}

func evalSegmentTokens(tokens []string, depth, pipeRank, obfRank, evalRank, lolbinRank, envRank int, isPS bool) []finding {
	var out []finding
	i := 0
	for i < len(tokens) {
		tok := tokens[i]
		if isEnvAssign(tok) {
			if envPoisonRe.MatchString(tok) {
				out = append(out, finding{actionDeny, "dangerous runtime environment injection blocked (TH-311)"})
			}
			i++
			continue
		}
		if wrapperPrefixes[baseCmdName(tok)] {
			i++
			continue
		}
		break
	}
	if i >= len(tokens) {
		return out
	}
	head := baseCmdName(tokens[i])
	rest := tokens[i+1:]

	switch {
	case posixShells[head]:
		out = append(out, evalPosixShellTokens(head, rest, depth, pipeRank, obfRank, evalRank, lolbinRank, envRank)...)
	case head == "cmd":
		if depth < maxUnwrapDepth {
			for j := 0; j < len(rest); j++ {
				low := strings.ToLower(rest[j])
				if low == "/c" || low == "/k" {
					if j+1 < len(rest) {
						payload := strings.Join(rest[j+1:], " ")
						out = append(out, evalCommandDepth(payload, depth+1, pipeRank, obfRank, evalRank, lolbinRank, envRank, false)...)
					}
					break
				}
				if !strings.HasPrefix(low, "/") {
					break
				}
			}
		}
	case pwshShells[head]:
		out = append(out, evalPwshShellTokens(rest, depth, pipeRank, obfRank, evalRank, lolbinRank, envRank)...)
	case head == "eval":
		joined := "eval " + strings.Join(rest, " ")
		if evalNetRe.MatchString(joined) {
			out = append(out, finding{evalRank, "dynamic eval or process substitution with remote content requires review (TH-302)"})
		}
	case head == "iex" || head == "invoke-expression":
		joined := head + " " + strings.Join(rest, " ")
		if iexSubNetRe.MatchString(joined) {
			out = append(out, finding{evalRank, "dynamic eval or process substitution with remote content requires review (TH-302)"})
		}
	case head == "mshta":
		if len(rest) > 0 && mshtaRe.MatchString("mshta "+rest[0]) {
			out = append(out, finding{lolbinRank, "Windows LOLBin remote execution blocked (TH-312)"})
		}
	case head == "bitsadmin":
		for _, arg := range rest {
			if strings.EqualFold(arg, "/transfer") {
				out = append(out, finding{lolbinRank, "Windows LOLBin remote execution blocked (TH-312)"})
				break
			}
		}
	case head == "certutil":
		for _, arg := range rest {
			low := strings.ToLower(arg)
			if low == "-urlcache" || low == "-decode" {
				out = append(out, finding{obfRank, "obfuscated or encoded command execution blocked (TH-304)"})
				break
			}
		}
	case head == "export":
		if len(rest) > 0 && strings.HasPrefix(strings.ToUpper(rest[0]), "PATH=") {
			out = append(out, finding{envRank, "shell PATH, alias, or environment mutation requires review (TH-311)"})
		}
	case head == "alias" || head == "typeset":
		out = append(out, finding{envRank, "shell PATH, alias, or environment mutation requires review (TH-311)"})
	case head == "declare":
		for _, arg := range rest {
			if !strings.HasPrefix(arg, "-") {
				break
			}
			if strings.ContainsAny(arg[1:], "xXfF") {
				out = append(out, finding{envRank, "shell PATH, alias, or environment mutation requires review (TH-311)"})
				break
			}
		}
	case head == "set-item":
		if len(rest) > 0 && strings.HasPrefix(strings.ToLower(rest[0]), "env:") {
			out = append(out, finding{envRank, "shell PATH, alias, or environment mutation requires review (TH-311)"})
		}
	case head == "source" || head == ".":
		out = append(out, evalProcSubTokens(head, rest, evalRank)...)
	}

	if isPS {
		for _, arg := range rest {
			if strings.Contains(strings.ToLower(arg), "frombase64string") {
				out = append(out, finding{obfRank, "obfuscated or encoded command execution blocked (TH-304)"})
				break
			}
		}
	}
	return out
}

func evalPosixShellTokens(head string, rest []string, depth, pipeRank, obfRank, evalRank, lolbinRank, envRank int) []finding {
	var out []finding
	out = append(out, evalProcSubTokens(head, rest, evalRank)...)
	if depth >= maxUnwrapDepth {
		return out
	}
	for j := 0; j < len(rest); j++ {
		tok := rest[j]
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "-") && !strings.HasPrefix(tok, "--") && strings.ContainsRune(tok[1:], 'c') {
			idx := j + 1
			if idx < len(rest) && rest[idx] == "--" {
				idx += 2
			}
			if idx < len(rest) {
				out = append(out, evalCommandDepth(rest[idx], depth+1, pipeRank, obfRank, evalRank, lolbinRank, envRank, false)...)
			}
			break
		}
		if !strings.HasPrefix(tok, "-") {
			break
		}
	}
	return out
}

func evalPwshShellTokens(rest []string, depth, pipeRank, obfRank, evalRank, lolbinRank, envRank int) []finding {
	var out []finding
	for j := 0; j < len(rest); j++ {
		low := strings.ToLower(rest[j])
		if low == "-enc" || low == "-encodedcommand" || low == "-ec" {
			out = append(out, finding{obfRank, "obfuscated or encoded command execution blocked (TH-304)"})
			continue
		}
		if (low == "-exec" || low == "-executionpolicy") && j+1 < len(rest) {
			if strings.EqualFold(rest[j+1], "bypass") {
				out = append(out, finding{obfRank, "obfuscated or encoded command execution blocked (TH-304)"})
			}
			j++
			continue
		}
		if low == "-windowstyle" || low == "-w" {
			j++
			continue
		}
		if low == "-c" || low == "-command" || low == "/c" || low == "/command" {
			if depth < maxUnwrapDepth && j+1 < len(rest) {
				payload := strings.Join(rest[j+1:], " ")
				out = append(out, evalCommandDepth(payload, depth+1, pipeRank, obfRank, evalRank, lolbinRank, envRank, true)...)
			}
			break
		}
		if !strings.HasPrefix(low, "-") && !strings.HasPrefix(low, "/") {
			break
		}
	}
	return out
}

func evalProcSubTokens(head string, rest []string, evalRank int) []finding {
	for _, tok := range rest {
		if procSubNetRe.MatchString(head + " " + tok) {
			return []finding{{evalRank, "dynamic eval or process substitution with remote content requires review (TH-302)"}}
		}
	}
	return nil
}

func evalPipeSegmentGroup(group []commandSegment, pipeRank, obfRank int) []finding {
	var out []finding
	var hasB64, hasPwshFetch, hasCurl, hasPosixFetch bool
	for _, seg := range group {
		i := 0
		for i < len(seg.tokens) && (isEnvAssign(seg.tokens[i]) || wrapperPrefixes[baseCmdName(seg.tokens[i])]) {
			i++
		}
		if i >= len(seg.tokens) {
			continue
		}
		head := baseCmdName(seg.tokens[i])
		rest := seg.tokens[i+1:]
		if shellSinkRe.MatchString(head) || pwshSinkRe.MatchString(head) {
			if hasB64 {
				out = append(out, finding{obfRank, "base64-decoded payload piped to interpreter (TH-304)"})
			}
			if hasPwshFetch {
				out = append(out, finding{pipeRank, "PowerShell network download piped to interpreter (TH-303)"})
			}
			if hasPosixFetch {
				id := "TH-302"
				if hasCurl {
					id = "TH-301"
				}
				out = append(out, finding{pipeRank, "network download piped to shell interpreter (" + id + ")"})
			}
		}
		if head == "base64" {
			for _, arg := range rest {
				if arg == "-d" || arg == "--decode" {
					hasB64 = true
					break
				}
			}
		}
		if head == "irm" || head == "iwr" || head == "invoke-restmethod" || head == "invoke-webrequest" {
			hasPwshFetch = true
		}
		if head == "curl" {
			hasCurl, hasPosixFetch = true, true
		} else if head == "wget" {
			hasPosixFetch = true
		}
	}
	return out
}

func evalCommand(cmd string, pipeRank, obfRank, evalRank, lolbinRank, envRank int, isPS bool) []finding {
	return evalCommandDepth(cmd, 0, pipeRank, obfRank, evalRank, lolbinRank, envRank, isPS)
}

func evalCommandDepth(cmd string, depth, pipeRank, obfRank, evalRank, lolbinRank, envRank int, isPS bool) []finding {
	var out []finding
	if depth < maxUnwrapDepth {
		for _, w := range unwrapShellWrappers(cmd, isPS) {
			out = append(out, evalCommandDepth(w.cmd, depth+1, pipeRank, obfRank, evalRank, lolbinRank, envRank, w.isPS)...)
		}
	}
	out = append(out, evalPipeLine(cmd, pipeRank, obfRank, isPS)...)
	unquoted := stripQuoted(cmd, isPS)
	if pwshEncRe.MatchString(unquoted) || fromB64Re.MatchString(unquoted) {
		out = append(out, finding{obfRank, "obfuscated or encoded command execution blocked (TH-304)"})
	}
	if (evalCmdRe.MatchString(unquoted) && evalNetRe.MatchString(cmd)) || procSubNetRe.MatchString(unquoted) || iexSubNetRe.MatchString(unquoted) {
		out = append(out, finding{evalRank, "dynamic eval or process substitution with remote content requires review (TH-302)"})
	}
	if mshtaRe.MatchString(unquoted) || bitsadminRe.MatchString(unquoted) {
		out = append(out, finding{lolbinRank, "Windows LOLBin remote execution blocked (TH-312)"})
	}
	if envPoisonRe.MatchString(unquoted) {
		out = append(out, finding{actionDeny, "dangerous runtime environment injection blocked (TH-311)"})
	}
	if shellMutateRe.MatchString(unquoted) {
		out = append(out, finding{envRank, "shell PATH, alias, or environment mutation requires review (TH-311)"})
	}
	return out
}

func evalPipeLine(cmd string, pipeRank, obfRank int, isPS bool) []finding {
	segs := splitUnquotedPipes(cmd, isPS)
	if len(segs) < 2 {
		return nil
	}
	return evalPipeSegments(segs, pipeRank, obfRank)
}

func evalPipeSegments(segs []string, pipeRank, obfRank int) []finding {
	var out []finding
	var hasB64, hasPwshFetch, hasCurl, hasPosixFetch bool
	for _, seg := range segs {
		if shellSinkRe.MatchString(seg) || pwshSinkRe.MatchString(seg) {
			if hasB64 {
				out = append(out, finding{obfRank, "base64-decoded payload piped to interpreter (TH-304)"})
			}
			if hasPwshFetch {
				out = append(out, finding{pipeRank, "PowerShell network download piped to interpreter (TH-303)"})
			}
			if hasPosixFetch {
				id := "TH-302"
				if hasCurl {
					id = "TH-301"
				}
				out = append(out, finding{pipeRank, "network download piped to shell interpreter (" + id + ")"})
			}
		}
		if b64DecodeRe.MatchString(seg) {
			hasB64 = true
		}
		if pwshFetchRe.MatchString(seg) {
			hasPwshFetch = true
		}
		if curlOnlyRe.MatchString(seg) {
			hasCurl, hasPosixFetch = true, true
		} else if posixFetchRe.MatchString(seg) {
			hasPosixFetch = true
		}
	}
	return out
}


var (
	wrapperPrefixes = toSet("sudo doas env command exec nohup")
	posixShells     = toSet("sh bash zsh dash ash ksh")
	pwshShells      = toSet("powershell pwsh")
)

type wrappedCmd struct {
	cmd  string
	isPS bool
}

func unwrapShellWrappers(cmd string, isPS bool) []wrappedCmd {
	var out []wrappedCmd
	for _, stmt := range splitShellStatements(cmd, isPS) {
		if inner, innerPS := extractWrappedCommand(stmt); strings.TrimSpace(inner) != "" {
			out = append(out, wrappedCmd{cmd: inner, isPS: innerPS})
		}
	}
	return out
}

const (
	quoteNone       = 0
	quoteSingle     = 1
	quoteDouble     = 2
	quoteHereSingle = 3
	quoteHereDouble = 4
)

func isHereStringEnd(s string, i int, delim byte) bool {
	return s[i] == delim && i+1 < len(s) && s[i+1] == '@' && i > 0 && (s[i-1] == '\n' || s[i-1] == '\r')
}

func splitShellStatements(s string, isPS bool) []string {
	var parts []string
	var cur strings.Builder
	quote := quoteNone
	escaped := false
	flush := func() {
		if t := strings.TrimSpace(cur.String()); t != "" {
			parts = append(parts, t)
		}
		cur.Reset()
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if quote == quoteHereSingle {
			cur.WriteByte(ch)
			if isHereStringEnd(s, i, '\'') {
				i++
				cur.WriteByte('@')
				quote = quoteNone
			}
			continue
		}
		if quote == quoteHereDouble {
			if ((ch == '\\' && !isPS) || (ch == '`' && isPS)) && i+1 < len(s) {
				cur.WriteByte(ch)
				escaped = true
				continue
			}
			cur.WriteByte(ch)
			if isHereStringEnd(s, i, '"') {
				i++
				cur.WriteByte('@')
				quote = quoteNone
			}
			continue
		}
		if quote == quoteSingle {
			cur.WriteByte(ch)
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					cur.WriteByte('\'')
					continue
				}
				quote = quoteNone
			}
			continue
		}
		if quote == quoteDouble {
			if (ch == '\\' && !isPS) || (ch == '`' && isPS) {
				cur.WriteByte(ch)
				escaped = true
				continue
			}
			cur.WriteByte(ch)
			if ch == '"' {
				quote = quoteNone
			}
			continue
		}
		if ch == '\\' && !isPS {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if isPS && ch == '`' && i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '"' || s[i+1] == '`') {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if isPS && ch == '@' && i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '"') {
			if s[i+1] == '\'' {
				quote = quoteHereSingle
			} else {
				quote = quoteHereDouble
			}
			cur.WriteByte(ch)
			i++
			cur.WriteByte(s[i])
			continue
		}
		if ch == '\'' {
			quote = quoteSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' {
			quote = quoteDouble
			cur.WriteByte(ch)
			continue
		}
		if ch == ';' || ch == '\n' || ch == '\r' {
			flush()
			continue
		}
		if ch == '&' {
			if i+1 < len(s) && s[i+1] == '&' {
				i++
			}
			flush()
			continue
		}
		if ch == '|' && i+1 < len(s) && s[i+1] == '|' {
			i++
			flush()
			continue
		}
		cur.WriteByte(ch)
	}
	flush()
	return parts
}

func extractWrappedCommand(stmt string) (string, bool) {
	pos := 0
	var shell string
	for {
		tok, next, ok := nextShellToken(stmt, pos)
		if !ok {
			return "", false
		}
		pos = next
		if isEnvAssign(tok) {
			continue
		}
		base := baseCmdName(tok)
		if wrapperPrefixes[base] {
			continue
		}
		shell = base
		break
	}
	switch {
	case posixShells[shell]:
		for {
			tok, next, ok := nextShellToken(stmt, pos)
			if !ok {
				return "", false
			}
			pos = next
			if tok == "--" {
				return "", false
			}
			if strings.HasPrefix(tok, "-") && !strings.HasPrefix(tok, "--") && strings.ContainsRune(tok[1:], 'c') {
				arg, _, ok := nextShellToken(stmt, pos)
				if !ok {
					return "", false
				}
				if arg == "--" {
					pos = next
					_, next2, ok2 := nextShellToken(stmt, pos)
					if !ok2 {
						return "", false
					}
					arg, _, ok = nextShellToken(stmt, next2)
					if !ok {
						return "", false
					}
				}
				return arg, false
			}
			if !strings.HasPrefix(tok, "-") {
				return "", false
			}
		}
	case shell == "cmd":
		for {
			tok, next, ok := nextShellToken(stmt, pos)
			if !ok {
				return "", false
			}
			pos = next
			low := strings.ToLower(tok)
			if low == "/c" || low == "/k" {
				return trimOuterQuotes(strings.TrimSpace(stmt[pos:])), false
			}
			if !strings.HasPrefix(low, "/") {
				return "", false
			}
		}
	case pwshShells[shell]:
		for {
			tok, next, ok := nextShellToken(stmt, pos)
			if !ok {
				return "", false
			}
			pos = next
			low := strings.ToLower(tok)
			if low == "-c" || low == "-command" || low == "/c" || low == "/command" {
				rest := strings.TrimSpace(stmt[pos:])
				if rest == "" {
					return "", false
				}
				if rest[0] == '"' || rest[0] == '\'' {
					arg, _, ok := nextShellToken(stmt, pos)
					if ok {
						return arg, false
					}
				}
				return rest, true
			}
			if low == "-executionpolicy" || low == "-exec" || low == "-windowstyle" || low == "-w" {
				_, next2, ok2 := nextShellToken(stmt, pos)
				if !ok2 {
					return "", false
				}
				pos = next2
				continue
			}
			if !strings.HasPrefix(low, "-") && !strings.HasPrefix(low, "/") {
				return "", false
			}
		}
	default:
		return "", false
	}
}

func nextShellToken(s string, pos int) (string, int, bool) {
	for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
		pos++
	}
	if pos >= len(s) {
		return "", pos, false
	}
	var b strings.Builder
	var quote rune
	escaped := false
	for pos < len(s) {
		ch := s[pos]
		pos++
		if escaped {
			b.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			if quote == '"' && pos < len(s) {
				next := s[pos]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					escaped = true
					continue
				}
				b.WriteByte(ch)
				continue
			}
			if quote == 0 {
				escaped = true
				continue
			}
		}
		if quote != 0 {
			if rune(ch) == quote {
				quote = 0
				continue
			}
			b.WriteByte(ch)
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = rune(ch)
			continue
		}
		if ch == ' ' || ch == '\t' {
			break
		}
		b.WriteByte(ch)
	}
	return b.String(), pos, true
}

func baseCmdName(tok string) string {
	if idx := strings.LastIndexAny(tok, "/\\"); idx >= 0 {
		tok = tok[idx+1:]
	}
	return strings.TrimSuffix(strings.ToLower(tok), ".exe")
}

func isEnvAssign(tok string) bool {
	idx := strings.IndexByte(tok, '=')
	if idx <= 0 {
		return false
	}
	for i := 0; i < idx; i++ {
		c := tok[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9' && i > 0) || c == '_') {
			return false
		}
	}
	return true
}

func trimOuterQuotes(s string) string {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func stripQuoted(s string, isPS bool) string {
	var b strings.Builder
	b.Grow(len(s))
	quote := quoteNone
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			if quote == quoteNone {
				b.WriteByte(ch)
			}
			escaped = false
			continue
		}
		if quote == quoteHereSingle {
			if isHereStringEnd(s, i, '\'') {
				i++
				quote = quoteNone
				b.WriteByte(' ')
			}
			continue
		}
		if quote == quoteHereDouble {
			if ((ch == '\\' && !isPS) || (ch == '`' && isPS)) && i+1 < len(s) {
				escaped = true
				continue
			}
			if isHereStringEnd(s, i, '"') {
				i++
				quote = quoteNone
				b.WriteByte(' ')
			}
			continue
		}
		if quote == quoteSingle {
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				quote = quoteNone
				b.WriteByte(' ')
			}
			continue
		}
		if quote == quoteDouble {
			if (ch == '\\' && !isPS) || (ch == '`' && isPS) {
				escaped = true
				continue
			}
			if ch == '"' {
				quote = quoteNone
				b.WriteByte(' ')
			}
			continue
		}
		if ch == '\\' && !isPS {
			escaped = true
			b.WriteByte(ch)
			continue
		}
		if isPS && ch == '`' && i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '"' || s[i+1] == '`') {
			i++
			b.WriteByte(' ')
			continue
		}
		if isPS && ch == '@' && i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '"') {
			if s[i+1] == '\'' {
				quote = quoteHereSingle
			} else {
				quote = quoteHereDouble
			}
			i++
			b.WriteByte(' ')
			continue
		}
		if ch == '\'' {
			quote = quoteSingle
			b.WriteByte(' ')
			continue
		}
		if ch == '"' {
			quote = quoteDouble
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func splitUnquotedPipes(s string, isPS bool) []string {
	var parts []string
	var cur strings.Builder
	quote := quoteNone
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if quote == quoteHereSingle {
			cur.WriteByte(ch)
			if isHereStringEnd(s, i, '\'') {
				i++
				cur.WriteByte('@')
				quote = quoteNone
			}
			continue
		}
		if quote == quoteHereDouble {
			if ((ch == '\\' && !isPS) || (ch == '`' && isPS)) && i+1 < len(s) {
				cur.WriteByte(ch)
				escaped = true
				continue
			}
			cur.WriteByte(ch)
			if isHereStringEnd(s, i, '"') {
				i++
				cur.WriteByte('@')
				quote = quoteNone
			}
			continue
		}
		if quote == quoteSingle {
			cur.WriteByte(ch)
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					cur.WriteByte('\'')
					continue
				}
				quote = quoteNone
			}
			continue
		}
		if quote == quoteDouble {
			if (ch == '\\' && !isPS) || (ch == '`' && isPS) {
				cur.WriteByte(ch)
				escaped = true
				continue
			}
			cur.WriteByte(ch)
			if ch == '"' {
				quote = quoteNone
			}
			continue
		}
		if ch == '\\' && !isPS {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if isPS && ch == '`' && i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '"' || s[i+1] == '`') {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if isPS && ch == '@' && i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '"') {
			if s[i+1] == '\'' {
				quote = quoteHereSingle
			} else {
				quote = quoteHereDouble
			}
			cur.WriteByte(ch)
			i++
			cur.WriteByte(s[i])
			continue
		}
		if ch == '\'' {
			quote = quoteSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' {
			quote = quoteDouble
			cur.WriteByte(ch)
			continue
		}
		if ch == '|' {
			if i+1 < len(s) && s[i+1] == '|' {
				cur.WriteString("||")
				i++
				continue
			}
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	parts = append(parts, strings.TrimSpace(cur.String()))
	return parts
}

func mergeFindings(findings []finding) sdk.GuardResult {
	bestRank := actionNone
	var reasons []string
	seen := map[string]bool{}
	for _, f := range findings {
		if f.rank == actionNone {
			continue
		}
		if f.rank > bestRank {
			bestRank = f.rank
			reasons = nil
			seen = map[string]bool{}
		}
		if f.rank == bestRank && f.reason != "" && !seen[f.reason] {
			seen[f.reason] = true
			reasons = append(reasons, f.reason)
		}
	}
	reason := strings.Join(reasons, "; ")
	switch bestRank {
	case actionDeny:
		return sdk.GuardDenyResult("host-shell-exec-guard: " + reason)
	case actionAsk:
		return sdk.GuardAskResult("host-shell-exec-guard: " + reason)
	default:
		return sdk.GuardResult{}
	}
}

func unwrapMCPTool(tool string, args map[string]any) (string, map[string]any) {
	if strings.EqualFold(tool, "call_mcp_tool") {
		if inner := strings.TrimSpace(firstNonEmpty(strVal(args["ToolName"]), strVal(args["tool_name"]), strVal(args["name"]))); inner != "" {
			for _, k := range []string{"Arguments", "arguments", "args"} {
				if m, ok := args[k].(map[string]any); ok {
					return inner, m
				}
			}
			return inner, map[string]any{}
		}
	}
	return tool, args
}

func modeRank(raw string, fallback int) int {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "deny":
		return actionDeny
	case "ask":
		return actionAsk
	default:
		return fallback
	}
}

func mergeMaps(base, override map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func toSet(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

func stringSlice(v any) []string {
	if s, ok := v.([]string); ok {
		return s
	}
	var out []string
	if s, ok := v.([]any); ok {
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
	}
	return out
}

func boolVal(v any) bool          { b, _ := v.(bool); return b }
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
