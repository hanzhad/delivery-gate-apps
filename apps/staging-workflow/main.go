// Package main implements the delivery-gate staging-workflow hooks and guard app.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

type stagingRecord struct {
	Repo            string   `json:"repo"`
	StagingBranch   string   `json:"staging_branch"`
	DefaultBranch   string   `json:"default_branch"`
	BaseOID         string   `json:"base_oid"`
	VerifiedCommits []string `json:"verified_commits"`
}

var stagingActions = map[string]any{
	"staging_init":         map[string]any{"description": "Register a staging branch"},
	"staging_check":        map[string]any{"description": "Verify a staging branch"},
	"staging_record_merge": map[string]any{"description": "Record a verified merge commit"},
	"staging_rollup_check": map[string]any{"description": "Verify staging rollup commits"},
	"staging_start":        map[string]any{"description": "Validate and start a staging branch"},
	"staging_status":       map[string]any{"description": "Inspect active staging branches"},
	"staging_sync":         map[string]any{"description": "Merge default branch into a staging branch"},
	"staging_promote":      map[string]any{"description": "Verify staging commits and open a rollup pull request"},
	"staging_close":        map[string]any{"description": "Remove a staging branch record and optionally delete the remote branch"},
}

type stagingApp struct {
	stateDir             string
	repo                 string
	defaultBranch        string
	requireOwnerOnRollup bool
	runGH                func(ctx context.Context, args ...string) (string, string, error)
}

var (
	_ sdk.Hooks       = (*stagingApp)(nil)
	_ sdk.Guard       = (*stagingApp)(nil)
	_ sdk.Initializer = (*stagingApp)(nil)
)

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "staging-workflow", Version: "1.0.0", Actions: stagingActions}
}

func newApp() *stagingApp {
	return &stagingApp{
		defaultBranch:        "main",
		requireOwnerOnRollup: true,
		runGH:                defaultRunGH,
	}
}

func (a *stagingApp) Initialize(_ context.Context, params map[string]any) error {
	cfg, _ := params["config"].(map[string]any)
	env, _ := params["env"].(map[string]any)
	a.repo = strVal(cfg["repo"])
	a.defaultBranch = firstNonEmpty(strVal(cfg["default_branch"]), "main")
	a.requireOwnerOnRollup = boolVal(cfg["require_owner_on_rollup"], true)
	if sd := firstNonEmpty(strVal(env["state_dir"]), strVal(env["PR_GATE_STATE_DIR"]), os.Getenv("PR_GATE_STATE_DIR")); sd != "" {
		a.stateDir = sd
	} else if dg := strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME")); dg != "" {
		a.stateDir = filepath.Join(dg, "state")
	} else {
		home, _ := os.UserHomeDir()
		a.stateDir = filepath.Join(firstNonEmpty(home, "."), ".delivery-gate", "state")
	}
	return nil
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

func (a *stagingApp) deleteRecord(repo, branch string) error {
	err := os.Remove(a.recordPath(repo, branch))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (a *stagingApp) listRecords(repo string) []*stagingRecord {
	var out []*stagingRecord
	matches, _ := filepath.Glob(filepath.Join(a.stateDir, "staging", "*.json"))
	for _, p := range matches {
		var rec stagingRecord
		if raw, err := os.ReadFile(p); err == nil && json.Unmarshal(raw, &rec) == nil && rec.StagingBranch != "" && (repo == "" || strings.EqualFold(rec.Repo, repo)) {
			r := rec
			out = append(out, &r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].StagingBranch < out[j].StagingBranch
	})
	return out
}

func (a *stagingApp) listBranches(repo string) map[string]bool {
	out := map[string]bool{}
	for _, rec := range a.listRecords(repo) {
		out[rec.StagingBranch] = true
	}
	return out
}

func (a *stagingApp) RunAction(ctx context.Context, act string, params map[string]any) (sdk.HookOutcome, error) {
	args, _ := params["args"].(map[string]any)
	event, _ := params["event"].(map[string]any)
	src := args
	if src == nil {
		src = event
	}
	switch act = strings.TrimSpace(act); act {
	case "staging_init":
		repo, br, def := firstNonEmpty(strVal(src["repo"]), a.repo), strVal(src["branch"]), firstNonEmpty(strVal(src["default_branch"]), a.defaultBranch, "main")
		if repo == "" || br == "" || br == def {
			return sdk.HookOutcome{}, sdk.ErrInvalidParams("invalid repo or staging branch")
		}
		rec := &stagingRecord{Repo: repo, StagingBranch: br, DefaultBranch: def, BaseOID: strVal(src["base_oid"]), VerifiedCommits: []string{}}
		if err := a.saveRecord(rec); err != nil {
			return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
		}
		return sdk.HookOutcome{Extra: map[string]any{"ok": true, "repo": repo, "staging_branch": br, "default_branch": def, "base_oid": rec.BaseOID}}, nil
	case "staging_check":
		repo, br, def := firstNonEmpty(strVal(src["repo"]), a.repo), strVal(src["branch"]), firstNonEmpty(strVal(src["default_branch"]), a.defaultBranch, "main")
		if br == "" || br == def {
			return sdk.HookOutcome{Reason: "staging branch must not be empty or default_branch", Extra: map[string]any{"valid": false}}, nil
		}
		rec, err := a.loadRecord(repo, br)
		if err != nil {
			return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
		}
		if rec == nil {
			return sdk.HookOutcome{Reason: "staging branch is not registered", Extra: map[string]any{"valid": false}}, nil
		}
		return sdk.HookOutcome{Extra: map[string]any{"valid": true, "staging_branch": rec.StagingBranch, "base_oid": rec.BaseOID, "verified_commits": len(rec.VerifiedCommits)}}, nil
	case "staging_record_merge":
		if event != nil {
			src = event
		}
		return a.handleRecordMerge(src)
	case "staging_rollup_check":
		if event != nil {
			src = event
		}
		return a.handleRollupCheck(src, params)
	case "staging_start":
		return a.handleStart(ctx, src)
	case "staging_status":
		return a.handleStatus(ctx, src)
	case "staging_sync":
		return a.handleSync(ctx, src)
	case "staging_promote":
		return a.handlePromote(ctx, src)
	case "staging_close":
		return a.handleClose(ctx, src)
	default:
		return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", "unknown action: "+act, nil)
	}
}

func (a *stagingApp) handleRecordMerge(src map[string]any) (sdk.HookOutcome, error) {
	pr, _ := src["pr"].(map[string]any)
	repo := firstNonEmpty(strVal(src["repo"]), strVal(pr["repo"]), a.repo)
	baseBr := firstNonEmpty(strVal(src["base_branch"]), strVal(pr["base_ref"]))
	headBr := firstNonEmpty(strVal(src["branch"]), strVal(pr["head_ref"]))
	sha := strVal(src["merge_commit_sha"])

	if baseBr != "" {
		rec, err := a.loadRecord(repo, baseBr)
		if err != nil {
			return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
		}
		if rec != nil {
			if sha != "" && !slices.Contains(rec.VerifiedCommits, sha) {
				rec.VerifiedCommits = append(rec.VerifiedCommits, sha)
				if err := a.saveRecord(rec); err != nil {
					return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
				}
			}
			return sdk.HookOutcome{Decision: "continue", Extra: map[string]any{"recorded": sha != "", "staging_branch": baseBr, "merge_commit_sha": sha}}, nil
		}
	}

	if headBr != "" {
		headRec, err := a.loadRecord(repo, headBr)
		if err != nil {
			return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
		}
		if headRec != nil && (headRec.DefaultBranch == "" || baseBr == headRec.DefaultBranch) {
			if err := a.deleteRecord(repo, headBr); err != nil {
				return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
			}
			return sdk.HookOutcome{Decision: "continue", Extra: map[string]any{"recorded": false, "cleaned": true, "staging_branch": headBr}}, nil
		}
	}

	return sdk.HookOutcome{Decision: "continue", Extra: map[string]any{"recorded": false}}, nil
}

func (a *stagingApp) resolveRequireOwnerOnRollup(src, params map[string]any) bool {
	if opts, ok := src["options"].(map[string]any); ok {
		if _, exists := opts["require_owner_on_rollup"]; exists {
			return boolVal(opts["require_owner_on_rollup"], true)
		}
	}
	if opts, ok := params["options"].(map[string]any); ok {
		if _, exists := opts["require_owner_on_rollup"]; exists {
			return boolVal(opts["require_owner_on_rollup"], true)
		}
	}
	return a.requireOwnerOnRollup
}

func (a *stagingApp) handleRollupCheck(src, params map[string]any) (sdk.HookOutcome, error) {
	pr, _ := src["pr"].(map[string]any)
	if pr == nil {
		return sdk.HookOutcome{Decision: "continue", Extra: map[string]any{"is_rollup": false}}, nil
	}
	repo := firstNonEmpty(strVal(pr["repo"]), strVal(src["repo"]), a.repo)
	headRef, baseRef, baseSHA := strVal(pr["head_ref"]), strVal(pr["base_ref"]), strVal(pr["base_sha"])
	rec, err := a.loadRecord(repo, headRef)
	if err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
	}
	if rec == nil {
		return sdk.HookOutcome{Decision: "continue", Extra: map[string]any{"is_rollup": false}}, nil
	}
	if rec.DefaultBranch != "" && baseRef != "" && baseRef != rec.DefaultBranch {
		reason := "staging rollup must target default branch"
		return sdk.HookOutcome{
			Decision: "tighten",
			Reason:   reason,
			Verdict:  map[string]any{"exit_code": 3, "status": "FIX_CONTRACT", "reason": reason},
			Extra:    map[string]any{"is_rollup": false},
		}, nil
	}
	rawCommits, _ := pr["commits"].([]any)
	commits := make([]commitRef, 0, len(rawCommits))
	for _, item := range rawCommits {
		cm, _ := item.(map[string]any)
		sha := strVal(cm["sha"])
		if sha == "" {
			continue
		}
		commits = append(commits, commitRef{SHA: sha, Parents: strSlice(cm["parents"])})
	}
	if unverified := findUnverifiedCommits(rec, baseSHA, "", commits); len(unverified) > 0 {
		reason := fmt.Sprintf("unverified commit %s on staging branch %s", unverified[0], headRef)
		return sdk.HookOutcome{
			Decision: "tighten",
			Reason:   reason,
			Verdict:  map[string]any{"exit_code": 3, "status": "FIX_CONTRACT", "reason": reason},
			Extra:    map[string]any{"is_rollup": false},
		}, nil
	}
	if a.resolveRequireOwnerOnRollup(src, params) {
		target := firstNonEmpty(baseRef, rec.DefaultBranch, a.defaultBranch, "main")
		reason := fmt.Sprintf("staging rollup %s into %s requires owner confirmation", headRef, target)
		return sdk.HookOutcome{
			Decision: "tighten",
			Reason:   reason,
			Verdict:  map[string]any{"exit_code": 5, "status": "NEEDS_OWNER", "reason": reason},
			Extra:    map[string]any{"is_rollup": true, "staging_branch": headRef},
		}, nil
	}
	return sdk.HookOutcome{Decision: "continue", Extra: map[string]any{"is_rollup": true, "staging_branch": headRef}}, nil
}

func (a *stagingApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	ctxMap, _ := params["context"].(map[string]any)
	branches := a.listBranches(firstNonEmpty(strVal(ctxMap["repo"]), a.repo))
	pushArgs, ok := gitPushArgs(strSlice(params["tokens"]))
	if len(branches) == 0 || !ok {
		return sdk.GuardResult{}, nil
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
		return sdk.GuardResult{}, nil
	}
	if hasTags {
		return sdk.GuardResult{}, nil
	}
	if cur := strVal(ctxMap["branch"]); cur == "" {
		return sdk.GuardAskResult("implicit git push with unknown current branch while staging branches are active"), nil
	} else if branches[cur] {
		return sdk.GuardDenyResult("direct push to staging branch " + cur + " is blocked"), nil
	}
	return sdk.GuardResult{}, nil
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

func rawStrVal(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func boolVal(v any, def bool) bool {
	if v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	switch strings.ToLower(strings.TrimSpace(fmt.Sprint(v))) {
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	default:
		return def
	}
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

func main() { os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout)) }
