// Package main implements the delivery-gate pr-policy reviewer and hook app.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	prManualRe    = regexp.MustCompile(`(?i)<!--\s*gate:\s*merge\s*=\s*manual\s*-->`)
	pathTokRe     = regexp.MustCompile(`\*\*/|\*\*|\*|\?|.`)
	branchTokRe   = regexp.MustCompile(`\*\*/|/\*\*|\*\*|\*|\?|.`)
	pathReCache   sync.Map
	branchReCache sync.Map

	mergePolicies = map[string]bool{
		"auto":         true,
		"staging_only": true,
		"manual":       true,
	}

	policyActions = map[string]any{
		"validate_staging_branch": map[string]any{
			"read_only":   true,
			"mutating":    false,
			"description": "Validate staging branch against default_branch and protected_branch_globs.",
		},
		"check_clean_worktree": map[string]any{
			"read_only":   true,
			"mutating":    false,
			"description": "Verify the working tree is clean with git status --porcelain.",
		},
	}

	defaultOptionKeys = map[string]bool{
		"merge_policy":                true,
		"manual_merge_labels":         true,
		"honor_body_manual_directive": true,
		"require_owner_labels":        true,
		"protected_path_globs":        true,
		"protected_branch_globs":      true,
		"max_review_rejections":       true,
		"require_verified_commits":    true,
		"require_clean":               true,
	}
)

type policyOpts struct {
	mergePolicy              string
	manualMergeLabels        []string
	honorBodyManualDirective bool
	requireOwnerLabels       []string
	protectedPathGlobs       []string
	protectedBranchGlobs     []string
	maxReviewRejections      *int
	requireVerifiedCommits   bool
	requireClean             bool
}

func normPath(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	for strings.HasPrefix(s, "./") {
		s = s[2:]
	}
	return strings.TrimLeft(s, "/")
}

func stripDotSlash(s string) string {
	out := strings.ReplaceAll(s, "\\", "/")
	for strings.HasPrefix(out, "./") {
		out = out[2:]
	}
	return out
}

func matchPathGlob(p, pattern string) bool {
	norm, pat := normPath(p), normPath(pattern)
	target := norm
	if !strings.Contains(pat, "/") {
		target = norm[strings.LastIndex(norm, "/")+1:]
	}
	if c, ok := pathReCache.Load(pat); ok {
		return c.(*regexp.Regexp).MatchString(target)
	}
	toks := map[string]string{"**/": "(?:.+/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
	re := regexp.MustCompile("^" + pathTokRe.ReplaceAllStringFunc(pat, func(s string) string {
		if r, ok := toks[s]; ok {
			return r
		}
		return regexp.QuoteMeta(s)
	}) + "$")
	pathReCache.Store(pat, re)
	return re.MatchString(target)
}

func matchBranchGlob(branch, pattern string) bool {
	norm, pat := stripDotSlash(branch), stripDotSlash(pattern)
	if c, ok := branchReCache.Load(pat); ok {
		return c.(*regexp.Regexp).MatchString(norm)
	}
	toks := map[string]string{"**/": "(?:.+/)?", "/**": "/.+", "**": ".*", "*": "[^/]*", "?": "[^/]"}
	re := regexp.MustCompile("^" + branchTokRe.ReplaceAllStringFunc(pat, func(s string) string {
		if r, ok := toks[s]; ok {
			return r
		}
		return regexp.QuoteMeta(s)
	}) + "$")
	branchReCache.Store(pat, re)
	return re.MatchString(norm)
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func asStr(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func unwrapOptions(src any) map[string]any {
	m, ok := src.(map[string]any)
	if !ok || m == nil {
		return map[string]any{}
	}
	out := map[string]any{}
	if nested, ok := m["options"].(map[string]any); ok && nested != nil {
		maps.Copy(out, nested)
	}
	for k, v := range m {
		if k != "options" {
			out[k] = v
		}
	}
	return out
}

func parseStringList(key string, raw any) ([]string, error) {
	switch v := raw.(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out, nil
	default:
		return nil, sdk.ErrInvalidParams(fmt.Sprintf("%s must be a list of strings", key))
	}
}

func parseMaxRejections(raw any) (*int, error) {
	if raw == nil {
		return nil, nil
	}
	switch v := raw.(type) {
	case bool:
		return nil, sdk.ErrInvalidParams("max_review_rejections must be a non-negative integer or null")
	case int:
		if v < 0 {
			return nil, sdk.ErrInvalidParams("max_review_rejections must be a non-negative integer or null")
		}
		n := v
		return &n, nil
	case int64:
		if v < 0 {
			return nil, sdk.ErrInvalidParams("max_review_rejections must be a non-negative integer or null")
		}
		n := int(v)
		return &n, nil
	case float64:
		if v < 0 || v != float64(int(v)) {
			return nil, sdk.ErrInvalidParams("max_review_rejections must be a non-negative integer or null")
		}
		n := int(v)
		return &n, nil
	default:
		return nil, sdk.ErrInvalidParams("max_review_rejections must be a non-negative integer or null")
	}
}

func resolveOpts(base map[string]any, layers ...any) (policyOpts, error) {
	merged := map[string]any{
		"merge_policy":                "auto",
		"manual_merge_labels":         []string{},
		"honor_body_manual_directive": true,
		"require_owner_labels":        []string{},
		"protected_path_globs":        []string{},
		"protected_branch_globs":      []string{},
		"max_review_rejections":       3,
		"require_verified_commits":    false,
		"require_clean":               true,
	}
	apply := func(src any) {
		for k, v := range unwrapOptions(src) {
			if defaultOptionKeys[k] {
				merged[k] = v
			}
		}
	}
	apply(base)
	for _, layer := range layers {
		apply(layer)
	}

	mp := strings.TrimSpace(asStr(merged["merge_policy"]))
	if !mergePolicies[mp] {
		return policyOpts{}, sdk.ErrInvalidParams(fmt.Sprintf("bad merge_policy: %q", merged["merge_policy"]))
	}
	honorDir := true
	if b, ok := merged["honor_body_manual_directive"].(bool); ok {
		honorDir = b
	} else if merged["honor_body_manual_directive"] == nil {
		honorDir = false
	}
	maxRej, err := parseMaxRejections(merged["max_review_rejections"])
	if err != nil {
		return policyOpts{}, err
	}
	mml, err := parseStringList("manual_merge_labels", merged["manual_merge_labels"])
	if err != nil {
		return policyOpts{}, err
	}
	rol, err := parseStringList("require_owner_labels", merged["require_owner_labels"])
	if err != nil {
		return policyOpts{}, err
	}
	ppg, err := parseStringList("protected_path_globs", merged["protected_path_globs"])
	if err != nil {
		return policyOpts{}, err
	}
	pbg, err := parseStringList("protected_branch_globs", merged["protected_branch_globs"])
	if err != nil {
		return policyOpts{}, err
	}
	reqVerified := false
	if b, ok := merged["require_verified_commits"].(bool); ok {
		reqVerified = b
	} else if merged["require_verified_commits"] != nil {
		return policyOpts{}, sdk.ErrInvalidParams("require_verified_commits must be a boolean")
	}
	reqClean := true
	if b, ok := merged["require_clean"].(bool); ok {
		reqClean = b
	} else if merged["require_clean"] != nil {
		return policyOpts{}, sdk.ErrInvalidParams("require_clean must be a boolean")
	}
	return policyOpts{
		mergePolicy:              mp,
		manualMergeLabels:        mml,
		honorBodyManualDirective: honorDir,
		requireOwnerLabels:       rol,
		protectedPathGlobs:       ppg,
		protectedBranchGlobs:     pbg,
		maxReviewRejections:      maxRej,
		requireVerifiedCommits:   reqVerified,
		requireClean:             reqClean,
	}, nil
}

func healthPayload(opts policyOpts) map[string]any {
	var maxRej any
	if opts.maxReviewRejections != nil {
		maxRej = *opts.maxReviewRejections
	}
	return map[string]any{
		"pr_policy": map[string]any{
			"registered":            true,
			"enabled":               true,
			"merge_policy":          opts.mergePolicy,
			"max_review_rejections": maxRej,
			"protected_path_globs":  len(opts.protectedPathGlobs),
		},
	}
}

func uniqueFindingCommits(raw any) []string {
	arr, _ := raw.([]any)
	seen := map[string]bool{}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s := strings.TrimSpace(asStr(item))
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func extractChangedPaths(raw any) []string {
	arr, _ := raw.([]any)
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		switch v := item.(type) {
		case map[string]any:
			out = append(out, asStr(v["path"]))
		default:
			out = append(out, asStr(v))
		}
	}
	return out
}

func lowerLabelSet(raw any) map[string]bool {
	arr, _ := raw.([]any)
	out := map[string]bool{}
	for _, item := range arr {
		if s := strings.ToLower(strings.TrimSpace(asStr(item))); s != "" {
			out[s] = true
		}
	}
	return out
}

func matchedLabels(prLabels map[string]bool, target []string) []string {
	seen := map[string]bool{}
	var hits []string
	for _, t := range target {
		lt := strings.ToLower(t)
		if prLabels[lt] && !seen[lt] {
			seen[lt] = true
			hits = append(hits, lt)
		}
	}
	sort.Strings(hits)
	return hits
}

func unverifiedCommits(raw any) []string {
	arr, _ := raw.([]any)
	var bad []string
	for _, item := range arr {
		cm, ok := item.(map[string]any)
		if !ok || cm == nil {
			continue
		}
		if v, ok := cm["verified"].(bool); ok && v {
			continue
		}
		sha := strings.TrimSpace(asStr(cm["sha"]))
		if len(sha) > 12 {
			sha = sha[:12]
		}
		if sha == "" {
			sha = "unknown"
		}
		verReason := strings.TrimSpace(asStr(cm["verification_reason"]))
		if verReason == "" {
			verReason = "unverified"
		}
		bad = append(bad, fmt.Sprintf("%s(%s)", sha, verReason))
	}
	return bad
}

func hasStringItem(raw any, target string) bool {
	switch v := raw.(type) {
	case []string:
		return slices.Contains(v, target)
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == target {
				return true
			}
		}
	}
	return false
}

func forgeApproveOnMerge(ctx map[string]any) bool {
	if forgeRole := asMap(asMap(ctx["active_roles"])["forge"]); len(forgeRole) > 0 {
		if b, ok := asMap(forgeRole["options"])["approve_on_merge"].(bool); ok {
			return b
		}
	}
	cfg := asMap(ctx["config"])
	checkBinding := func(raw any) (bool, bool) {
		b := asMap(raw)
		if len(b) == 0 {
			return false, false
		}
		if en, ok := b["enabled"].(bool); ok && !en {
			return false, false
		}
		if !hasStringItem(b["provides"], "forge") {
			return false, false
		}
		if aom, ok := asMap(b["options"])["approve_on_merge"].(bool); ok {
			return aom, true
		}
		return false, false
	}
	switch apps := cfg["apps"].(type) {
	case map[string]any:
		for _, raw := range apps {
			if aom, found := checkBinding(raw); found {
				return aom
			}
		}
	case []any:
		for _, raw := range apps {
			if aom, found := checkBinding(raw); found {
				return aom
			}
		}
	}
	return false
}

var (
	_ sdk.Reviewer    = (*prPolicyApp)(nil)
	_ sdk.Hooks       = (*prPolicyApp)(nil)
	_ sdk.Initializer = (*prPolicyApp)(nil)
)

type prPolicyApp struct {
	initFn   func(context.Context, map[string]any) error
	healthFn func(context.Context, map[string]any) (map[string]any, error)
	evalFn   func(context.Context, map[string]any) (any, error)
	runFn    func(context.Context, string, map[string]any) (sdk.HookOutcome, error)
}

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "pr-policy", Version: "0.3.0", Actions: policyActions, RunLast: true, EvaluatesOnFindings: true, Priority: 950}
}
func appServeOpts(a *prPolicyApp) []sdk.ServeOption {
	return []sdk.ServeOption{
		sdk.WithExtraHandler("reviewer.evaluate", a.evalFn),
		sdk.WithExtraHandler("reviewer.format_rollup_bypass_marker", func(_ context.Context, _ map[string]any) (any, error) {
			return map[string]any{"marker": nil}, nil
		}),
	}
}
func (a *prPolicyApp) Initialize(ctx context.Context, p map[string]any) error {
	return a.initFn(ctx, p)
}
func (a *prPolicyApp) Health(ctx context.Context, p map[string]any) (map[string]any, error) {
	return a.healthFn(ctx, p)
}
func (a *prPolicyApp) Evaluate(ctx context.Context, p map[string]any) (sdk.ReviewerVerdict, error) {
	raw, err := a.evalFn(ctx, p)
	if err != nil {
		return sdk.ReviewerVerdict{}, err
	}
	m := asMap(raw)
	re, _ := m["receipt_eligible"].(bool)
	return sdk.ReviewerVerdict{Status: asStr(m["status"]), Reason: asStr(m["reason"]), Details: asMap(m["details"]), ReceiptEligible: re}, nil
}
func (a *prPolicyApp) RunAction(ctx context.Context, act string, p map[string]any) (sdk.HookOutcome, error) {
	return a.runFn(ctx, act, p)
}

func newApp() *prPolicyApp {
	app := &prPolicyApp{}
	defaultOpts := map[string]any{}
	defaultBranch := "main"

	app.initFn = func(_ context.Context, params map[string]any) error {
		cfg := asMap(params["config"])
		defaultBranch = firstNonEmpty(strings.TrimSpace(asStr(cfg["default_branch"])), "main")
		defaultOpts = maps.Clone(asMap(cfg["options"]))
		return nil
	}

	app.healthFn = func(_ context.Context, params map[string]any) (map[string]any, error) {
		ctx := params
		if c, ok := params["context"].(map[string]any); ok && c != nil {
			ctx = c
		}
		opts, err := resolveOpts(defaultOpts, ctx["options"])
		if err != nil {
			return nil, err
		}
		return healthPayload(opts), nil
	}

	app.evalFn = func(_ context.Context, params map[string]any) (any, error) {
		pr, ok := params["pr"].(map[string]any)
		if !ok || pr == nil {
			return nil, sdk.ErrInvalidParams("missing pr")
		}
		ctx := asMap(params["context"])
		opts, err := resolveOpts(defaultOpts, ctx["options"])
		if err != nil {
			return nil, err
		}
		h := healthPayload(opts)

		uniqueFC := uniqueFindingCommits(ctx["finding_commits"])
		if opts.maxReviewRejections != nil && len(uniqueFC) > *opts.maxReviewRejections {
			return map[string]any{
				"status":          "CIRCUIT_BREAKER",
				"reason":          fmt.Sprintf("%d finding commits exceeds max_review_rejections=%d", len(uniqueFC), *opts.maxReviewRejections),
				"finding_commits": uniqueFC,
				"health":          h,
				"details": map[string]any{
					"finding_rounds":          len(uniqueFC),
					"max_review_rejections":   *opts.maxReviewRejections,
					"classification_required": []string{"implementation_bug", "requirements_gap"},
					"next_actions": []string{
						"Classify root cause: implementation_bug vs requirements_gap",
						"Require owner confirmation on requirements_gap before updating spec/task",
						"Clear breaker with delivery-gate breaker clear before resuming",
					},
				},
			}, nil
		}

		type cause struct{ kind, reason string }
		var causes []cause
		paths := extractChangedPaths(pr["changed_files"])
		for _, g := range opts.protectedPathGlobs {
			hit := ""
			for _, p := range paths {
				if p != "" && matchPathGlob(p, g) {
					hit = p
					break
				}
			}
			if hit != "" {
				causes = append(causes, cause{"protected_paths", "protected:" + hit})
				break
			}
		}

		prLabels := lowerLabelSet(pr["labels"])
		if hits := matchedLabels(prLabels, opts.requireOwnerLabels); len(hits) > 0 {
			causes = append(causes, cause{"no_review_label", strings.Join(hits, ",")})
		}

		if opts.requireVerifiedCommits {
			if bad := unverifiedCommits(pr["commits"]); len(bad) > 0 {
				causes = append(causes, cause{"unverified_commits", "unverified_commits:" + strings.Join(bad, ",")})
			}
		}

		if strings.EqualFold(strings.TrimSpace(asStr(pr["review_decision"])), "REVIEW_REQUIRED") && !forgeApproveOnMerge(ctx) {
			causes = append(causes, cause{"review_required", "review_required"})
		}

		if len(causes) > 0 {
			ownerCauses := make([]string, 0, len(causes))
			reasons := make([]string, 0, len(causes))
			for _, c := range causes {
				ownerCauses = append(ownerCauses, c.kind)
				reasons = append(reasons, c.reason)
			}
			receiptEligible := !slices.Contains(ownerCauses, "no_review_label")
			return map[string]any{
				"status":           "NEEDS_OWNER",
				"reason":           strings.Join(reasons, ";"),
				"finding_commits":  []any{},
				"health":           h,
				"owner_causes":     ownerCauses,
				"receipt_eligible": receiptEligible,
				"details": map[string]any{
					"owner_causes":     ownerCauses,
					"receipt_eligible": receiptEligible,
				},
			}, nil
		}

		baseRef := strings.TrimSpace(asStr(pr["base_ref"]))
		defBranch := firstNonEmpty(strings.TrimSpace(asStr(ctx["default_branch"])), defaultBranch, "main")
		manualHit := len(matchedLabels(prLabels, opts.manualMergeLabels)) > 0 ||
			(opts.honorBodyManualDirective && prManualRe.MatchString(asStr(pr["body"])))

		if opts.mergePolicy == "manual" || (opts.mergePolicy == "staging_only" && baseRef == defBranch) || manualHit {
			effMP := opts.mergePolicy
			if manualHit {
				effMP = "manual"
			}
			return map[string]any{
				"status":           "READY_NO_MERGE",
				"reason":           effMP,
				"finding_commits":  []any{},
				"health":           h,
				"receipt_eligible": true,
				"details": map[string]any{
					"merge_policy":     effMP,
					"receipt_eligible": true,
				},
			}, nil
		}

		return map[string]any{
			"status":          "CLEAN",
			"reason":          "ok",
			"finding_commits": []any{},
			"health":          h,
		}, nil
	}

	app.runFn = func(callCtx context.Context, action string, params map[string]any) (sdk.HookOutcome, error) {
		if action == "" {
			action = strings.TrimSpace(asStr(params["action"]))
		}
		if action == "" {
			action = "validate_staging_branch"
		}
		if _, ok := policyActions[action]; !ok {
			return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
		}
		ev := asMap(params["event"])
		args := asMap(params["arguments"])
		opts, err := resolveOpts(defaultOpts, ev["options"], params["options"], args)
		if err != nil {
			return sdk.HookOutcome{}, err
		}
		if action == "check_clean_worktree" {
			if !opts.requireClean {
				return sdk.HookOutcome{
					Decision: "continue",
					Reason:   "ok",
					Extra:    map[string]any{"clean": true, "skipped": true, "verdict": nil},
				}, nil
			}
			cwd := firstNonEmpty(strings.TrimSpace(asStr(ev["cwd"])), strings.TrimSpace(asStr(params["cwd"])), strings.TrimSpace(asStr(args["cwd"])))
			cmd := exec.CommandContext(callCtx, "git", "status", "--porcelain")
			if cwd != "" {
				cmd.Dir = cwd
			}
			out, err := cmd.Output()
			if err != nil {
				reason := fmt.Sprintf("git status failed: %v", err)
				return sdk.HookOutcome{
					Decision: "tighten",
					Reason:   reason,
					Verdict: map[string]any{
						"exit_code":   4,
						"status":      "BLOCKED_INFRA",
						"allow_admin": false,
						"reason":      reason,
					},
					Extra: map[string]any{"clean": false},
				}, nil
			}
			var entries []string
			for _, line := range strings.Split(string(out), "\n") {
				if trimmed := strings.TrimSpace(line); trimmed != "" {
					entries = append(entries, trimmed)
				}
			}
			if len(entries) > 0 {
				reason := fmt.Sprintf("dirty working tree (%d entries)", len(entries))
				return sdk.HookOutcome{
					Decision: "tighten",
					Reason:   reason,
					Verdict: map[string]any{
						"exit_code":   3,
						"status":      "FIX_DIRTY_WORKTREE",
						"allow_admin": false,
						"reason":      reason,
						"details":     map[string]any{"dirty_entries": entries},
					},
					Extra: map[string]any{"clean": false, "dirty_entries": entries},
				}, nil
			}
			return sdk.HookOutcome{
				Decision: "continue",
				Reason:   "ok",
				Extra:    map[string]any{"clean": true, "dirty_entries": []string{}, "verdict": nil},
			}, nil
		}

		var rawBranch any
		if ev["branch"] != nil {
			rawBranch = ev["branch"]
		} else if params["branch"] != nil {
			rawBranch = params["branch"]
		} else {
			rawBranch = args["branch"]
		}
		branch := strings.TrimSpace(asStr(rawBranch))
		defBranch := firstNonEmpty(
			strings.TrimSpace(asStr(ev["base_branch"])),
			strings.TrimSpace(asStr(params["default_branch"])),
			defaultBranch,
			"main",
		)

		disallowed := branch == "" || branch == defBranch
		if !disallowed {
			for _, g := range opts.protectedBranchGlobs {
				if matchBranchGlob(branch, g) {
					disallowed = true
					break
				}
			}
		}

		if disallowed {
			reason := "empty staging branch"
			if branch != "" {
				reason = fmt.Sprintf("disallowed '%s'", branch)
			}
			return sdk.HookOutcome{
				Decision: "tighten",
				Reason:   reason,
				Verdict: map[string]any{
					"exit_code":   3,
					"status":      "FIX_CONTRACT",
					"allow_admin": false,
					"reason":      reason,
					"details":     map[string]any{"branch": branch},
				},
				Extra: map[string]any{"valid": false},
			}, nil
		}

		return sdk.HookOutcome{Decision: "continue", Reason: "ok", Extra: map[string]any{"valid": true, "verdict": nil}}, nil
	}

	return app
}

func main() {
	a := newApp()
	os.Exit(sdk.RunCLI(a, appMeta(), os.Args[1:], os.Stdin, os.Stdout, appServeOpts(a)...))
}
