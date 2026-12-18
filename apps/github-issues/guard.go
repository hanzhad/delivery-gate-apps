package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

var (
	cmdArgKeys       = []string{"CommandLine", "commandLine", "command", "cmd", "argv"}
	shellOps         = map[string]bool{"&&": true, "||": true, ";": true, "|": true, "&": true, "\n": true}
	ghValFlags       = map[string]bool{"-R": true, "--repo": true, "--hostname": true}
	ghValPfxs        = []string{"-R", "--repo=", "--hostname="}
	mutatingFileTool = map[string]bool{
		"write": true, "edit": true, "put": true,
		"slot_edit": true, "slot_write": true, "slot_put": true,
		"write_file": true, "edit_file": true, "write_to_file": true,
		"replace_file_content": true, "multi_replace_file_content": true,
		"delete_file": true, "move_file": true, "create_file": true, "notebook_edit": true,
	}
)

func decRes(action, reason string) map[string]any {
	d := map[string]any{"action": action}
	if reason != "" {
		d["reason"] = reason
	}
	return map[string]any{"decision": d}
}

func isPathLink(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0
}

func resolveStateDir(env map[string]string, ctx map[string]any) string {
	for _, cand := range []string{strVal(ctx["state_dir"]), env["state_dir"], os.Getenv("PR_GATE_STATE_DIR")} {
		if s := strings.TrimSpace(cand); s != "" {
			return filepath.Clean(s)
		}
	}
	if h := firstNonEmpty(strings.TrimSpace(env["home_dir"]), strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME"))); h != "" {
		return filepath.Join(h, "state")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".delivery-gate", "state")
}

func readGuardCache(sd, p, ws, br string) bool {
	if isPathLink(sd) || isPathLink(filepath.Dir(p)) || isPathLink(p) {
		return false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	var d map[string]any
	if json.Unmarshal(b, &d) != nil {
		return false
	}
	return strVal(d["workspace_id"]) == ws && strVal(d["branch"]) == br && strVal(d["state"]) == "open"
}

func writeGuardCache(sd, p string, payload map[string]any) {
	par := filepath.Dir(p)
	if isPathLink(sd) || isPathLink(par) || isPathLink(p) {
		return
	}
	if err := os.MkdirAll(par, 0o755); err != nil || isPathLink(par) || isPathLink(p) {
		return
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(par, ".ghig-*")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	_ = tmp.Chmod(0o600)
	_ = tmp.Close()
	if err := os.Rename(tmpPath, p); err != nil {
		_ = os.Remove(tmpPath)
	}
}

func stripToolPrefix(name string) string {
	tn := strings.TrimSpace(name)
	if idx := strings.LastIndex(tn, ":"); idx >= 0 {
		tn = tn[idx+1:]
	}
	if idx := strings.LastIndex(tn, "__"); idx >= 0 {
		tn = tn[idx+2:]
	}
	return tn
}

func unwrapTool(toolName string, args any) (string, any) {
	tn, cur := stripToolPrefix(toolName), args
	if tn == "call_mcp_tool" {
		if m, ok := cur.(map[string]any); ok {
			if inner := stripToolPrefix(firstNonEmpty(strVal(m["ToolName"]), strVal(m["tool_name"]), strVal(m["name"]))); inner != "" {
				tn = inner
			}
			ra, hasA := m["Arguments"]
			if !hasA {
				ra = m["arguments"]
			}
			if s, ok := ra.(string); ok {
				var parsed any
				if json.Unmarshal([]byte(s), &parsed) == nil {
					ra = parsed
				} else {
					ra = map[string]any{}
				}
			}
			cur = ra
		}
	}
	if strings.HasPrefix(tn, "mcp_") {
		for k := range mutatingFileTool {
			if strings.HasSuffix(tn, "_"+k) {
				return k, cur
			}
		}
		for _, ex := range []string{"slot_exec", "exec"} {
			if strings.HasSuffix(tn, "_"+ex) {
				return ex, cur
			}
		}
		if parts := strings.SplitN(tn, "_", 3); len(parts) == 3 && parts[2] != "" {
			tn = parts[2]
		}
	}
	return tn, cur
}

func splitShellArgs(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	esc := false
	for _, r := range s {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\' && quote != '\'':
			esc = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
		case unicode.IsSpace(r):
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func baseExeLower(tok string) string {
	s := strings.ReplaceAll(tok, `\`, "/")
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	return strings.TrimSuffix(strings.ToLower(s), ".exe")
}

func isGHIssueCreate(tokens []string, args any) bool {
	toks := tokens
	if len(toks) == 0 {
		if m, ok := args.(map[string]any); ok {
			for _, k := range cmdArgKeys {
				switch v := m[k].(type) {
				case string:
					if strings.TrimSpace(v) != "" {
						toks = splitShellArgs(v)
					}
				case []any:
					for _, x := range v {
						if s, ok := x.(string); ok {
							toks = append(toks, s)
						}
					}
				}
				if len(toks) > 0 {
					break
				}
			}
		}
	}
	var segs [][]string
	var cur []string
	for _, t := range toks {
		if shellOps[t] {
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
	for _, seg := range segs {
		if len(seg) == 0 {
			continue
		}
		if b := baseExeLower(seg[0]); b == "sh" || b == "bash" || b == "dash" || b == "zsh" {
			lim := min(4, len(seg))
			if idx := slices.Index(seg[1:lim], "-c"); idx >= 0 {
				if ci := idx + 1; ci+1 < len(seg) {
					seg = splitShellArgs(seg[ci+1])
				} else {
					continue
				}
			}
		}
		if len(seg) == 0 || baseExeLower(seg[0]) != "gh" {
			continue
		}
		var words []string
		for i := 1; i < len(seg) && len(words) < 2; {
			tok := seg[i]
			if tok == "--" {
				for _, rem := range seg[i+1:] {
					words = append(words, strings.ToLower(rem))
					if len(words) >= 2 {
						break
					}
				}
				break
			}
			if ghValFlags[tok] {
				i += 2
				continue
			}
			isFlag := tok != "-" && strings.HasPrefix(tok, "-")
			for _, pfx := range ghValPfxs {
				if strings.HasPrefix(tok, pfx) && len(tok) > len(pfx) {
					isFlag = true
					break
				}
			}
			if isFlag {
				i++
				continue
			}
			words = append(words, strings.ToLower(tok))
			i++
		}
		if len(words) >= 2 && words[0] == "issue" && words[1] == "create" {
			return true
		}
	}
	return false
}

func (a *ghIssuesApp) guardEval(params map[string]any) (any, error) {
	tool, args := unwrapTool(strVal(params["tool_name"]), params["args"])
	var toks []string
	if rawToks, ok := params["tokens"].([]any); ok {
		for _, t := range rawToks {
			toks = append(toks, fmt.Sprint(t))
		}
	}
	if isGHIssueCreate(toks, args) {
		return decRes("allow", "ticket creation allowed"), nil
	}
	ctx, _ := params["context"].(map[string]any)
	if roles, ok := ctx["active_roles"].(map[string]any); ok {
		if tr, ok := roles["tracker"].(map[string]any); ok {
			if en, ok := tr["enabled"].(bool); ok && !en {
				return decRes("allow", "tracker role disabled"), nil
			}
		}
	}
	_, isMapArgs := args.(map[string]any)
	hasPosTok := slices.ContainsFunc(toks, func(t string) bool { s := strings.TrimSpace(t); return s != "" && !strings.HasPrefix(s, "-") })
	if !mutatingFileTool[tool] || (!isMapArgs && !hasPosTok) {
		return decRes("allow", ""), nil
	}
	if tkts, ok := ctx["tickets"].([]any); ok && len(tkts) > 0 {
		for _, t := range tkts {
			if m, ok := t.(map[string]any); ok && strings.EqualFold(strVal(m["state"]), "open") {
				return decRes("allow", "open ticket in context"), nil
			}
		}
		return decRes("deny", "no open issue in context"), nil
	}
	wsID, br := strVal(ctx["workspace_id"]), strVal(ctx["branch"])
	sd := resolveStateDir(a.sdkApp.Env, ctx)
	sum := sha256.Sum256([]byte(wsID + "\n" + br))
	cp := filepath.Join(sd, "github_issues_guard", hex.EncodeToString(sum[:])+".json")
	if readGuardCache(sd, cp, wsID, br) {
		return decRes("allow", "cached open issue"), nil
	}
	extOpts, _ := params["options"].(map[string]any)
	if extOpts == nil {
		extOpts, _ = ctx["options"].(map[string]any)
	}
	var refs []map[string]string
	for _, cand := range []string{strVal(ctx["task_id"]), br} {
		if strings.TrimSpace(cand) == "" {
			continue
		}
		rRes, _ := a.extractRefs(map[string]any{"text": cand, "options": extOpts})
		if list, ok := rRes.(map[string]any)["refs"].([]map[string]string); ok && len(list) > 0 {
			refs = list
			break
		}
	}
	if len(refs) == 0 {
		return decRes("deny", "no issue ref in task_id or branch"), nil
	}
	repos := a.effectiveRepos(map[string]any{"options": extOpts})
	repo, num, errSt, errMsg := a.parseRef(refs[0]["key"], repos)
	if errSt != "" {
		return decRes("deny", firstNonEmpty(errMsg, "invalid issue ref")), nil
	}
	ok, st, errVal, ticket, err := a.fetchTicket(repo, num, repos, false)
	if err != nil {
		var te *trackerError
		if errors.As(err, &te) && te.notFound {
			return decRes("deny", "not found: "+err.Error()), nil
		}
		return decRes("deny", "BLOCKED_INFRA: "+err.Error()), nil
	}
	if !ok || ticket == nil {
		return decRes("deny", fmt.Sprintf("%s#%s is %s (%v)", repo, num, st, errVal)), nil
	}
	writeGuardCache(sd, cp, map[string]any{
		"workspace_id": wsID, "branch": br, "key": ticket["key"], "state": "open",
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	return decRes("allow", "open issue verified"), nil
}
