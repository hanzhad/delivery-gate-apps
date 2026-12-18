package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type guardRunner func(bin, subcmd string, payload map[string]any) (map[string]any, error)

var (
	sidRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	snRe    = regexp.MustCompile(`\[Message\]\s+(?:[a-zA-Z_]+=\S+\s+)*sender=([A-Za-z0-9][A-Za-z0-9_-]{0,127})\b`)
	repoRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	roTools = setOf("read_file", "view_file", "grep_search", "find_by_name", "list_dir", "pr_gate_status", "gate_config_get")
	mcpSfx  = []string{"gate_override_set", "gate_config_set", "gate_config_get", "pr_gate_status", "gate_merge"}
)

func anyLink(paths ...string) bool {
	for _, p := range paths {
		if info, err := os.Lstat(p); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

func pickStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strVal(m[k]); s != "" {
			return s
		}
	}
	return ""
}

func resolveDGEnv() (string, string) {
	homeDir := expandHomeVars(os.Getenv("DELIVERY_GATE_HOME"))
	if homeDir == "" {
		h, _ := os.UserHomeDir()
		homeDir = filepath.Join(h, ".delivery-gate")
	}
	if stateDir := expandHomeVars(os.Getenv("PR_GATE_STATE_DIR")); stateDir != "" {
		return homeDir, stateDir
	}
	return homeDir, filepath.Join(homeDir, "state")
}

func resolveDeliveryGateBin() string {
	if v := strings.TrimSpace(os.Getenv("DELIVERY_GATE_BIN")); v != "" {
		return v
	}
	homeDir, _ := resolveDGEnv()
	exe := "delivery-gate"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if cand := filepath.Join(homeDir, "bin", exe); !anyLink(cand) {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	for _, name := range []string{"delivery-gate", "pr-gate"} {
		if found, err := exec.LookPath(name); err == nil {
			return found
		}
	}
	return ""
}

func readLine0(tp string) map[string]any {
	readOne := func(p string) map[string]any {
		data, err := os.ReadFile(p)
		var m map[string]any
		if p == "" || anyLink(p) || err != nil {
			return nil
		}
		if line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0]); line == "" || json.Unmarshal([]byte(line), &m) != nil || len(m) == 0 {
			return nil
		}
		if idx, ok := m["step_index"].(float64); ok && idx != 0 {
			return nil
		}
		return m
	}
	if d := readOne(tp); d != nil {
		return d
	}
	if filepath.Base(tp) == "transcript.jsonl" {
		return readOne(filepath.Join(filepath.Dir(tp), "transcript_full.jsonl"))
	}
	return nil
}

func msgSender(d map[string]any) string {
	if strings.ToUpper(strVal(d["source"])) != "SYSTEM" {
		return ""
	}
	if s := strVal(d["sender"]); sidRe.MatchString(s) {
		return s
	}
	if m := snRe.FindStringSubmatch(pickStr(d, "content", "text")); len(m) == 2 {
		return m[1]
	}
	return ""
}

func readCachedRoot(stateDir, sid string) string {
	sum := sha256.Sum256([]byte(sid))
	rootDir := filepath.Join(stateDir, "session-roots")
	p := filepath.Join(rootDir, hex.EncodeToString(sum[:])+".json")
	if stateDir == "" || sid == "" || anyLink(stateDir, rootDir, p) {
		return ""
	}
	var m map[string]any
	if data, err := os.ReadFile(p); err == nil && json.Unmarshal(data, &m) == nil {
		return strVal(m["root_session_id"])
	}
	return ""
}

func saveCachedRoot(stateDir, sid, rootID string) {
	sum := sha256.Sum256([]byte(sid))
	hexSum := hex.EncodeToString(sum[:])
	rootDir := filepath.Join(stateDir, "session-roots")
	p := filepath.Join(rootDir, hexSum+".json")
	if stateDir == "" || sid == "" || rootID == "" || anyLink(stateDir, rootDir, p) || os.MkdirAll(rootDir, 0o700) != nil {
		return
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	tmp := filepath.Join(rootDir, fmt.Sprintf(".sr-%d-%s", os.Getpid(), hex.EncodeToString(rnd[:])))
	body, err := json.Marshal(map[string]any{"schema": 1, "session_sha256": hexSum, "root_session_id": rootID})
	if err != nil || os.WriteFile(tmp, append(body, '\n'), 0o600) != nil || os.Rename(tmp, p) != nil {
		_ = os.Remove(tmp)
	}
}

func extractRootID(m map[string]any) string {
	for _, k := range []string{"response", "conversationMetadata", "conversation", "metadata"} {
		if sub, ok := m[k].(map[string]any); ok {
			if r := extractRootID(sub); r != "" {
				return r
			}
		}
	}
	return strVal(m["rootConversationId"])
}

func resolveSessionLineage(tp, sid, stateDir string) (string, bool) {
	d0 := readLine0(tp)
	isUE := d0 != nil && strings.ToUpper(strVal(d0["source"])) == "USER_EXPLICIT"
	anc, miss := "", false
	if !isUE && d0 != nil && tp != "" {
		logsDir, sysDir := filepath.Dir(tp), filepath.Dir(filepath.Dir(tp))
		convDir, brain := filepath.Dir(sysDir), filepath.Dir(filepath.Dir(sysDir))
		if filepath.Base(logsDir) == "logs" && filepath.Base(sysDir) == ".system_generated" &&
			!anyLink(tp, logsDir, sysDir, convDir) && (sid == "" || filepath.Base(convDir) == sid) {
			seen, cur := map[string]bool{sid: true, filepath.Base(convDir): true}, d0
			for range 8 {
				pid := msgSender(cur)
				if pid == "" || seen[pid] {
					miss = pid == "" && anc != ""
					if seen[pid] {
						anc = ""
					}
					break
				}
				seen[pid] = true
				sib := filepath.Join(brain, pid, ".system_generated", "logs", "transcript.jsonl")
				if anyLink(sib, filepath.Dir(sib), filepath.Dir(filepath.Dir(sib)), filepath.Join(brain, pid)) {
					miss = anc != ""
					break
				}
				nd := readLine0(sib)
				if nd == nil {
					miss = anc != ""
					break
				}
				if strings.ToUpper(strVal(nd["source"])) == "USER_EXPLICIT" {
					return pid, false
				}
				anc, cur = pid, nd
			}
		}
	}
	if sid == "" {
		if miss && anc != "" {
			return anc, false
		}
		return "", isUE
	}
	if cached := readCachedRoot(stateDir, sid); cached != "" {
		return cached, isUE && cached == sid
	}
	if addr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS")); addr != "" {
		if !strings.HasPrefix(addr, "http://") && !strings.HasPrefix(addr, "https://") {
			addr = "http://" + addr
		}
		body, _ := json.Marshal(map[string]string{"conversationId": sid})
		if req, err := http.NewRequest(http.MethodPost, strings.TrimRight(addr, "/")+"/product.v1.ConversationService/GetConversation", bytes.NewReader(body)); err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Connect-Protocol-Version", "1")
			if csrf := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN")); csrf != "" {
				req.Header.Set("x-antigravity-csrf-token", csrf)
			}
			if resp, err := (&http.Client{Timeout: 300 * time.Millisecond}).Do(req); err == nil {
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				var parsed map[string]any
				if json.Unmarshal(raw, &parsed) == nil {
					if rootID := extractRootID(parsed); rootID != "" {
						saveCachedRoot(stateDir, sid, rootID)
						return rootID, isUE && rootID == sid
					}
				}
			}
		}
	}
	if miss && anc != "" {
		return anc, false
	}
	return sid, isUE
}

func normalizeMCPName(name string) string {
	c := strings.TrimSpace(name)
	for _, sep := range []string{":", "__"} {
		if i := strings.LastIndex(c, sep); i >= 0 {
			c = c[i+len(sep):]
		}
	}
	if !strings.HasPrefix(c, "mcp_") {
		return c
	}
	for _, sfx := range mcpSfx {
		if strings.HasSuffix(c, "_"+sfx) {
			return sfx
		}
	}
	if parts := strings.SplitN(c, "_", 3); len(parts) == 3 && parts[2] != "" {
		return parts[2]
	}
	return c
}

func unwrapMCPCall(tn string, args map[string]any) (string, map[string]any, string, string) {
	if tn != "call_mcp_tool" {
		return normalizeMCPName(tn), args, "", ""
	}
	rn := pickStr(args, "ToolName", "tool_name", "name")
	if rn == "" {
		return tn, map[string]any{}, "", "missing ToolName"
	}
	ak, ra := "Arguments", args["Arguments"]
	if _, ok := args["Arguments"]; !ok {
		if v, okLower := args["arguments"]; okLower {
			ak, ra = "arguments", v
		}
	}
	switch v := ra.(type) {
	case nil:
		return normalizeMCPName(rn), map[string]any{}, ak, ""
	case string:
		var parsed map[string]any
		if json.Unmarshal([]byte(v), &parsed) != nil {
			return rn, map[string]any{}, ak, "malformed call_mcp_tool JSON"
		}
		return normalizeMCPName(rn), parsed, ak, ""
	case map[string]any:
		return normalizeMCPName(rn), maps.Clone(v), ak, ""
	default:
		return rn, map[string]any{}, ak, "non-dict call_mcp_tool Arguments"
	}
}

func walkRepoRoot(start string) string {
	if start == "" {
		return ""
	}
	d := filepath.Clean(start)
	if info, err := os.Stat(d); err == nil && !info.IsDir() {
		d = filepath.Dir(d)
	}
	for {
		if _, err := os.Lstat(filepath.Join(d, ".git")); hasDGCfg(d) || err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return ""
		}
		d = filepath.Dir(d)
	}
}

func targetRoot(args map[string]any, cwd string) string {
	for _, k := range []string{"project_root", "project"} {
		if s := strVal(args[k]); s != "" {
			if _, err := os.Stat(s); k == "project" && repoRe.MatchString(s) && err != nil {
				continue
			}
			return walkRepoRoot(absPath(s, cwd))
		}
	}
	if ps := extractPaths(args); len(ps) > 0 {
		for _, p := range ps {
			if r := walkRepoRoot(absPath(p, cwd)); r != "" {
				return r
			}
		}
		return walkRepoRoot(cwd)
	}
	var toks []string
	for _, k := range []string{"argv", "command", "cmd"} {
		if arr, ok := args[k].([]any); ok && len(arr) > 0 {
			for _, x := range arr {
				toks = append(toks, fmt.Sprint(x))
			}
			break
		}
	}
	if len(toks) == 0 {
		for _, t := range tokenizeShell(pickStr(args, "CommandLine", "commandLine", "command", "cmd"), true) {
			toks = append(toks, t.text)
		}
	}
	for i := len(toks) - 2; i >= 1; i-- {
		if toks[i] == "-C" && cmdName(toks[i-1]) == "git" {
			return walkRepoRoot(absPath(strings.TrimSpace(toks[i+1]), cwd))
		}
	}
	return walkRepoRoot(cwd)
}

func hasDGCfg(rt string) bool {
	if rt == "" {
		return false
	}
	dg, cfg := filepath.Join(rt, ".delivery-gate"), filepath.Join(rt, ".delivery-gate", "config.json")
	_, err := os.Stat(cfg)
	return anyLink(dg, cfg) || err == nil
}

func isPRGateRequired(rt string) bool {
	if !hasDGCfg(rt) {
		return false
	}
	dg, cfg := filepath.Join(rt, ".delivery-gate"), filepath.Join(rt, ".delivery-gate", "config.json")
	var m map[string]any
	if !anyLink(dg, cfg) {
		if data, err := os.ReadFile(cfg); err == nil && json.Unmarshal(data, &m) == nil {
			if v, ok := m["pr_gate_required"].(bool); ok && !v {
				return false
			}
		}
	}
	return true
}

func recoveryHint(text string) string {
	msg := strings.TrimSpace(text)
	var hints []string
	if strings.Contains(msg, "TAMPER_DETECTED") && !strings.Contains(msg, "delivery-gate app update") && !strings.Contains(msg, "delivery-gate app register") {
		hints = append(hints, "recover: run 'delivery-gate app update <name>', 'delivery-gate app register <src> --name <name> --confirm-owner', or 'delivery-gate preset update <provider>/<name>'")
	}
	if strings.Contains(msg, "BLOCKED_INFRA") && !strings.Contains(msg, "delivery-gate setup") && !strings.Contains(msg, "delivery-gate app install") {
		hints = append(hints, "recover: run 'delivery-gate setup' or 'delivery-gate app install <name>'")
	}
	if len(hints) == 0 {
		return msg
	}
	return fmt.Sprintf("%s (%s)", msg, strings.Join(hints, "; "))
}

func translateLayerB(decB map[string]any, tn string, ea map[string]any, ak string) map[string]any {
	out := maps.Clone(decB)
	rwArgs, _ := out["rewritten_args"].(map[string]any)
	rwCmd, _ := out["rewritten_command"].(string)
	delete(out, "rewritten_args")
	delete(out, "rewritten_command")
	ow := map[string]any{}
	if existing, ok := out["overwrite"].(map[string]any); ok {
		ow = maps.Clone(existing)
	}
	wrapKey := ak
	if wrapKey == "" {
		wrapKey = "Arguments"
	}
	applyMut := func(mut func(map[string]any)) {
		if tn == "call_mcp_tool" {
			inner := maps.Clone(ea)
			if prev, ok := ow[wrapKey].(map[string]any); ok {
				inner = maps.Clone(prev)
			}
			mut(inner)
			ow[wrapKey] = inner
		} else {
			mut(ow)
		}
	}
	if len(rwArgs) > 0 {
		if tn != "call_mcp_tool" {
			merged := maps.Clone(ea)
			maps.Copy(merged, ow)
			ow = merged
		}
		applyMut(func(m map[string]any) { maps.Copy(m, rwArgs) })
	}
	if strings.TrimSpace(rwCmd) != "" {
		cmdKey := "command"
		if tn == "run_command" {
			cmdKey = "CommandLine"
		}
		for _, k := range []string{"CommandLine", "commandLine", "command", "cmd"} {
			if _, ok := ea[k].(string); ok {
				cmdKey = k
				break
			}
		}
		applyMut(func(m map[string]any) { m[cmdKey] = rwCmd })
	}
	if len(ow) > 0 {
		out["overwrite"] = ow
	}
	return out
}

func defaultGuardRunner(bin, subcmd string, payload map[string]any) (map[string]any, error) {
	timeoutSec := 30
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("DELIVERY_GATE_GUARD_TIMEOUT"))); err == nil {
		timeoutSec = max(5, min(120, v))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
	defer cancel()
	inp, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, "guard", subcmd, "--stdin-json", "--json")
	cmd.Stdin = bytes.NewReader(inp)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		for _, s := range []string{stderr.String(), stdout.String()} {
			if msg := strings.TrimSpace(s); msg != "" {
				return nil, fmt.Errorf("%s", msg)
			}
		}
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &out)
}

func evaluateHook(payload map[string]any, runner guardRunner, dgBin string) map[string]any {
	if payload == nil {
		return denyRes("guard failed closed: invalid payload")
	}
	if runner == nil {
		runner = defaultGuardRunner
	}
	if _, hasTC := payload["toolCall"]; hasTC {
		return handlePreTool(payload, runner, dgBin)
	}
	return handleStop(payload, runner, dgBin)
}

func denyRes(reason string) map[string]any {
	return map[string]any{"decision": "deny", "reason": reason}
}

func handlePreTool(payload map[string]any, runner guardRunner, dgBin string) map[string]any {
	tc, ok := payload["toolCall"].(map[string]any)
	if !ok || strVal(tc["name"]) == "" {
		return denyRes("guard failed closed: invalid toolCall")
	}
	tn, args := strVal(tc["name"]), map[string]any{}
	if rawArgs := tc["args"]; rawArgs != nil {
		if m, ok := rawArgs.(map[string]any); ok {
			args = maps.Clone(m)
		} else {
			return denyRes("guard failed closed: invalid toolCall")
		}
	}
	ts, ea, ak, unwrapErr := unwrapMCPCall(tn, args)
	if unwrapErr != "" {
		return denyRes(unwrapErr)
	}
	sid, cwd := pickStr(payload, "conversationId", "sessionId", "session_id"), strVal(payload["cwd"])
	homeDir, stateDir := resolveDGEnv()
	rootSID, isCoord := resolveSessionLineage(strVal(payload["transcriptPath"]), sid, stateDir)
	rt := targetRoot(ea, cwd)
	hasCfg := hasDGCfg(rt)

	if isPRGateRequired(rt) {
		if tn == "swarm" && strings.ToLower(pickStr(args, "action", "Action")) == "add" {
			if ws := strings.ToLower(pickStr(args, "workspace", "Workspace")); ws == "share" || ws == "branch" {
				return denyRes("swarm workspace must be 'inherit'")
			}
		} else if tn == "invoke_subagent" {
			if ws := strings.ToLower(pickStr(args, "Workspace", "workspace")); ws == "share" || ws == "branch" {
				return denyRes("invoke_subagent Workspace must be 'inherit'")
			}
		}
	}

	decA := evalLayerA(ts, ea, cwd, homeDir, stateDir, hasCfg)
	if decA["decision"] == "deny" || !hasCfg {
		return decA
	}
	failPre := func(msg string) map[string]any {
		if !roTools[ts] {
			return denyRes(recoveryHint(msg))
		}
		return decA
	}
	if dgBin == "" {
		dgBin = resolveDeliveryGateBin()
	}
	if dgBin == "" {
		return failPre("BLOCKED_INFRA: delivery-gate binary missing for Layer B")
	}
	layerB := maps.Clone(payload)
	layerB["session_id"], layerB["root_session_id"], layerB["is_coordinator"] = sid, rootSID, isCoord
	layerB["project_root"], layerB["home_dir"], layerB["state_dir"] = rt, homeDir, stateDir
	decB, err := runner(dgBin, "check", layerB)
	if err != nil {
		return failPre(fmt.Sprintf("Layer B guard error: %v", err))
	}
	if reason := strVal(decB["reason"]); reason != "" {
		decB["reason"] = recoveryHint(reason)
	}
	return mergeDecision(decA, translateLayerB(decB, tn, ea, ak))
}

func handleStop(payload map[string]any, runner guardRunner, dgBin string) map[string]any {
	if v, ok := payload["fullyIdle"].(bool); ok && !v {
		return map[string]any{}
	}
	sid := pickStr(payload, "conversationId", "sessionId", "session_id")
	if v, ok := payload["continuationActive"].(bool); (ok && v) || sid == "" {
		return map[string]any{}
	}
	homeDir, stateDir := resolveDGEnv()
	rootSID, _ := resolveSessionLineage(pickStr(payload, "transcriptPath", "fullTranscriptPath", "transcriptFullPath"), sid, stateDir)
	if rootSID == "" {
		rootSID = sid
	}
	hasCfg := hasDGCfg(targetRoot(payload, strVal(payload["cwd"])))
	failStop := func(msg string) map[string]any {
		if hasCfg {
			return map[string]any{"decision": "continue", "reason": recoveryHint(msg)}
		}
		return map[string]any{}
	}
	if dgBin == "" {
		dgBin = resolveDeliveryGateBin()
	}
	if dgBin == "" {
		return failStop("BLOCKED_INFRA: delivery-gate binary missing for Layer B")
	}
	stopPayload := maps.Clone(payload)
	stopPayload["session_id"], stopPayload["root_session_id"], stopPayload["home_dir"], stopPayload["state_dir"] = sid, rootSID, homeDir, stateDir
	res, err := runner(dgBin, "stop", stopPayload)
	if err != nil {
		return failStop(fmt.Sprintf("Layer B guard error: %v", err))
	}
	return res
}

func main() {
	raw, err := io.ReadAll(os.Stdin)
	out := map[string]any{"decision": "deny", "reason": "empty stdin"}
	if err == nil && len(bytes.TrimSpace(raw)) > 0 {
		var payload map[string]any
		if uerr := json.Unmarshal(bytes.TrimSpace(raw), &payload); uerr != nil {
			out["reason"] = fmt.Sprintf("guard failed closed: %v", uerr)
		} else {
			out = evaluateHook(payload, nil, "")
		}
	}
	encoded, _ := json.Marshal(out)
	_, _ = os.Stdout.Write(append(encoded, '\n'))
}
