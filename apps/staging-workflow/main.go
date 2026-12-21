// Package main implements the delivery-gate staging-workflow hooks and guard app.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

type stagingRecord struct {
	Repo            string   `json:"repo"`
	StagingBranch   string   `json:"staging_branch"`
	DefaultBranch   string   `json:"default_branch"`
	BaseOID         string   `json:"base_oid"`
	VerifiedCommits []string `json:"verified_commits"`
}

type stagingApp struct{ stateDir, repo, defaultBranch string }

func newApp() *sdk.App {
	app := sdk.NewApp(sdk.AppMeta{Name: "staging-workflow", Version: "0.1.0", Provides: []string{"hooks", "guard"}})
	st := &stagingApp{defaultBranch: "main"}
	app.OnInitialize = func(_ map[string]any) error {
		st.repo, st.defaultBranch = strVal(app.Config["repo"]), firstNonEmpty(strVal(app.Config["default_branch"]), "main")
		if sd := firstNonEmpty(app.Env["state_dir"], app.Env["PR_GATE_STATE_DIR"], os.Getenv("PR_GATE_STATE_DIR")); sd != "" {
			st.stateDir = sd
		} else if dg := strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME")); dg != "" {
			st.stateDir = filepath.Join(dg, "state")
		} else {
			home, _ := os.UserHomeDir()
			st.stateDir = filepath.Join(firstNonEmpty(home, "."), ".delivery-gate", "state")
		}
		return nil
	}
	app.Register("action.describe", func(_ map[string]any) (any, error) {
		return map[string]any{"actions": map[string]any{
			"staging_init": map[string]any{"description": "Register a staging branch"}, "staging_check": map[string]any{"description": "Verify a staging branch"},
			"staging_record_merge": map[string]any{"description": "Record a verified merge commit"}, "staging_rollup_check": map[string]any{"description": "Verify staging rollup commits"},
		}}, nil
	})
	app.Register("action.run", st.actionRun)
	app.Register("guard.eval", st.guardEval)
	return app
}

func (a *stagingApp) recordPath(repo, branch string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo) + "\n" + branch))
	return filepath.Join(a.stateDir, "staging", hex.EncodeToString(sum[:16])+".json")
}

func (a *stagingApp) loadRecord(repo, branch string) (*stagingRecord, error) {
	raw, err := os.ReadFile(a.recordPath(repo, branch))
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var rec stagingRecord
	return &rec, json.Unmarshal(raw, &rec)
}

func (a *stagingApp) saveRecord(rec *stagingRecord) error {
	p := a.recordPath(rec.Repo, rec.StagingBranch)
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(p), 0o755)
	}
	if err == nil {
		err = os.WriteFile(p, append(raw, '\n'), 0o600)
	}
	return err
}

func (a *stagingApp) listBranches(repo string) map[string]bool {
	out := map[string]bool{}
	matches, _ := filepath.Glob(filepath.Join(a.stateDir, "staging", "*.json"))
	for _, p := range matches {
		var rec stagingRecord
		if raw, err := os.ReadFile(p); err == nil && json.Unmarshal(raw, &rec) == nil && rec.StagingBranch != "" && (repo == "" || strings.EqualFold(rec.Repo, repo)) {
			out[rec.StagingBranch] = true
		}
	}
	return out
}

func (a *stagingApp) actionRun(params map[string]any) (any, error) {
	args, _ := params["args"].(map[string]any)
	event, _ := params["event"].(map[string]any)
	src := args
	if src == nil {
		src = event
	}
	switch act := strVal(params["action"]); act {
	case "staging_init":
		repo, br, def := firstNonEmpty(strVal(src["repo"]), a.repo), strVal(src["branch"]), firstNonEmpty(strVal(src["default_branch"]), a.defaultBranch, "main")
		if repo == "" || br == "" || br == def {
			return nil, sdk.InvalidParamsError("invalid repo or staging branch", nil)
		}
		rec := &stagingRecord{Repo: repo, StagingBranch: br, DefaultBranch: def, BaseOID: strVal(src["base_oid"]), VerifiedCommits: []string{}}
		if err := a.saveRecord(rec); err != nil {
			return nil, sdk.BlockedInfraError(err.Error(), nil)
		}
		return map[string]any{"ok": true, "repo": repo, "staging_branch": br, "default_branch": def, "base_oid": rec.BaseOID}, nil
	case "staging_check":
		repo, br, def := firstNonEmpty(strVal(src["repo"]), a.repo), strVal(src["branch"]), firstNonEmpty(strVal(src["default_branch"]), a.defaultBranch, "main")
		if br == "" || br == def {
			return map[string]any{"valid": false, "reason": "staging branch must not be empty or default_branch"}, nil
		}
		rec, err := a.loadRecord(repo, br)
		if err != nil {
			return nil, sdk.BlockedInfraError(err.Error(), nil)
		}
		if rec == nil {
			return map[string]any{"valid": false, "reason": "staging branch is not registered"}, nil
		}
		return map[string]any{"valid": true, "staging_branch": rec.StagingBranch, "base_oid": rec.BaseOID, "verified_commits": len(rec.VerifiedCommits)}, nil
	case "staging_record_merge":
		if event != nil {
			src = event
		}
		return a.handleRecordMerge(src)
	case "staging_rollup_check":
		if event != nil {
			src = event
		}
		return a.handleRollupCheck(src)
	default:
		return nil, sdk.NewError("UNKNOWN_ACTION", "unknown action: "+act, nil)
	}
}

func (a *stagingApp) handleRecordMerge(src map[string]any) (any, error) {
	repo, baseBr, sha := firstNonEmpty(strVal(src["repo"]), a.repo), strVal(src["base_branch"]), strVal(src["merge_commit_sha"])
	rec, err := a.loadRecord(repo, baseBr)
	if err != nil {
		return nil, sdk.BlockedInfraError(err.Error(), nil)
	}
	if rec == nil {
		return map[string]any{"decision": "continue", "recorded": false}, nil
	}
	if sha != "" && !slices.Contains(rec.VerifiedCommits, sha) {
		rec.VerifiedCommits = append(rec.VerifiedCommits, sha)
		if err := a.saveRecord(rec); err != nil {
			return nil, sdk.BlockedInfraError(err.Error(), nil)
		}
	}
	return map[string]any{"decision": "continue", "recorded": sha != "", "staging_branch": baseBr, "merge_commit_sha": sha}, nil
}

func (a *stagingApp) handleRollupCheck(src map[string]any) (any, error) {
	pr, _ := src["pr"].(map[string]any)
	if pr == nil {
		return map[string]any{"decision": "continue", "is_rollup": false}, nil
	}
	repo := firstNonEmpty(strVal(pr["repo"]), strVal(src["repo"]), a.repo)
	headRef, baseRef, baseSHA := strVal(pr["head_ref"]), strVal(pr["base_ref"]), strVal(pr["base_sha"])
	rec, err := a.loadRecord(repo, headRef)
	if err != nil {
		return nil, sdk.BlockedInfraError(err.Error(), nil)
	}
	if rec == nil {
		return map[string]any{"decision": "continue", "is_rollup": false}, nil
	}
	if rec.DefaultBranch != "" && baseRef != "" && baseRef != rec.DefaultBranch {
		return map[string]any{"decision": "tighten", "is_rollup": false, "reason": "staging rollup must target default branch"}, nil
	}
	verified, ancestors := map[string]bool{}, map[string]bool{rec.BaseOID: rec.BaseOID != "", baseSHA: baseSHA != ""}
	for _, c := range rec.VerifiedCommits {
		verified[c], ancestors[c] = true, true
	}
	rawCommits, _ := pr["commits"].([]any)
	for _, item := range rawCommits {
		cm, _ := item.(map[string]any)
		sha := strVal(cm["sha"])
		if sha == "" {
			continue
		}
		p := strSlice(cm["parents"])
		isBaseMerge := len(p) == 2 && baseSHA != "" && ((p[0] == baseSHA && ancestors[p[1]]) || (p[1] == baseSHA && ancestors[p[0]]))
		if verified[sha] || isBaseMerge {
			ancestors[sha] = true
			continue
		}
		return map[string]any{"decision": "tighten", "is_rollup": false, "reason": fmt.Sprintf("unverified commit %s on staging branch %s", sha, headRef)}, nil
	}
	return map[string]any{"decision": "continue", "is_rollup": true, "staging_branch": headRef}, nil
}

func (a *stagingApp) guardEval(params map[string]any) (any, error) {
	ctxMap, _ := params["context"].(map[string]any)
	branches := a.listBranches(firstNonEmpty(strVal(ctxMap["repo"]), a.repo))
	pushArgs, ok := gitPushArgs(strSlice(params["tokens"]))
	if len(branches) == 0 || !ok {
		return sdk.GuardNoMatchResult(), nil
	}
	var pos []string
	hasTags := false
	for i := 0; i < len(pushArgs); i++ {
		switch tok := pushArgs[i]; tok {
		case "--all", "--mirror":
			return sdk.GuardDenyResult("direct push with " + tok + " is blocked while staging branches are active"), nil
		case "--tags":
			hasTags = true
		case "--repo", "-o", "--push-option", "--receive-pack", "--exec":
			i++
		default:
			if !strings.HasPrefix(tok, "-") {
				pos = append(pos, tok)
			}
		}
	}
	if len(pos) >= 2 {
		cur, pendingAsk := strVal(ctxMap["branch"]), false
		for _, spec := range pos[1:] {
			clean := strings.TrimPrefix(spec, "+")
			src, dest := clean, clean
			if idx := strings.LastIndex(clean, ":"); idx >= 0 {
				src, dest = clean[:idx], clean[idx+1:]
				if dest == "" {
					dest = src
				}
			}
			dest = strings.TrimPrefix(dest, "refs/heads/")
			if strings.ContainsAny(dest, "*?[") {
				return sdk.GuardDenyResult("wildcard refspec push is blocked while staging branches are active"), nil
			}
			if dest == "HEAD" || dest == "@" {
				if cur == "" {
					pendingAsk = true
					continue
				}
				dest = cur
			}
			if branches[dest] {
				return sdk.GuardDenyResult("direct push to staging branch " + dest + " is blocked"), nil
			}
		}
		if pendingAsk {
			return sdk.GuardAskResult("symbolic git push with unknown current branch while staging branches are active"), nil
		}
		return sdk.GuardNoMatchResult(), nil
	}
	if hasTags {
		return sdk.GuardNoMatchResult(), nil
	}
	if cur := strVal(ctxMap["branch"]); cur == "" {
		return sdk.GuardAskResult("implicit git push with unknown current branch while staging branches are active"), nil
	} else if branches[cur] {
		return sdk.GuardDenyResult("direct push to staging branch " + cur + " is blocked"), nil
	}
	return sdk.GuardNoMatchResult(), nil
}

func gitPushArgs(tokens []string) ([]string, bool) {
	if len(tokens) < 2 || strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(tokens[0], "\\", "/"))), ".exe") != "git" {
		return nil, false
	}
	for i := 1; i < len(tokens); i++ {
		if tok := tokens[i]; tok == "-C" || tok == "-c" || tok == "--git-dir" || tok == "--work-tree" {
			i++
		} else if !strings.HasPrefix(tok, "-") {
			return tokens[i+1:], tok == "push"
		}
	}
	return nil, false
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}
func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if t := strings.TrimSpace(s); t != "" {
			return t
		}
	}
	return ""
}
func strSlice(v any) []string {
	if s, ok := v.([]string); ok {
		return append([]string{}, s...)
	}
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, it := range raw {
		if it != nil {
			out = append(out, strVal(it))
		}
	}
	return out
}

func main() { os.Exit(sdk.RunCLI(newApp(), os.Args[1:], os.Stdin, os.Stdout)) }
