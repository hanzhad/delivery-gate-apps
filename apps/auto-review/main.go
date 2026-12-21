// Package main implements the delivery-gate auto-review reviewer app.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	hexSHARe  = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	tsLayouts = []string{
		time.RFC3339Nano, time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05Z07:00",
		"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02",
	}
)

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

func strVal(v any) string {
	if !truthy(v) {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

func lw(v any) string { return strings.ToLower(strVal(v)) }

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func boolOpt(m map[string]any, key string, def bool) bool {
	if v, ok := m[key]; ok {
		return truthy(v)
	}
	return def
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func shaHit(sha, head string) bool {
	return sha != "" && head != "" && len(sha) >= 7 && (strings.HasPrefix(head, sha) || strings.HasPrefix(sha, head))
}

func isHexSHA(s string) bool {
	return hexSHARe.MatchString(s)
}

func parseTSKey(raw string) (int, int64) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, 0
	}
	if strings.HasSuffix(s, "z") || strings.HasSuffix(s, "Z") {
		s = s[:len(s)-1] + "+00:00"
	}
	for _, layout := range tsLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return 1, t.UTC().UnixNano()
		}
	}
	return 0, 0
}

func stringSet(raw any) map[string]bool {
	var items []any
	if s, ok := raw.(string); ok {
		items = []any{s}
	} else if arr, ok := raw.([]any); ok {
		items = arr
	}
	out := map[string]bool{}
	for _, x := range items {
		if s := strings.TrimSpace(lw(x)); s != "" {
			out[s] = true
		}
	}
	return out
}

func trustedSet(opts map[string]any) map[string]bool {
	raw := opts["trusted_logins"]
	if !truthy(raw) {
		raw = opts["trusted_authors"]
	}
	if !truthy(raw) {
		raw = opts["author"]
	}
	return stringSet(raw)
}

func passiveHealth() map[string]any {
	return map[string]any{
		"auto_review": map[string]any{
			"registered": true,
			"enabled":    true,
			"paused":     false,
		},
	}
}

var (
	_ sdk.Reviewer    = (*autoReviewApp)(nil)
	_ sdk.Initializer = (*autoReviewApp)(nil)
)

type autoReviewApp struct {
	defaultOpts map[string]any
	defaultRepo string
}

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "auto-review", Version: "0.3.0", CountsTowardBreaker: true}
}

func appServeOpts(a *autoReviewApp) []sdk.ServeOption {
	return []sdk.ServeOption{
		sdk.WithExtraHandler("reviewer.evaluate", a.evaluateRPC),
		sdk.WithExtraHandler("reviewer.format_rollup_bypass_marker", a.formatRollupBypassMarker),
	}
}

func newAutoReviewApp() *autoReviewApp {
	return &autoReviewApp{defaultOpts: map[string]any{}}
}

func (a *autoReviewApp) Initialize(_ context.Context, params map[string]any) error {
	cfg := asMap(params["config"])
	a.defaultRepo = strVal(cfg["repo"])
	a.defaultOpts = maps.Clone(asMap(cfg["options"]))
	return nil
}

func (a *autoReviewApp) mergeOpts(ctx map[string]any) map[string]any {
	opts := maps.Clone(a.defaultOpts)
	if opts == nil {
		opts = map[string]any{}
	}
	maps.Copy(opts, asMap(ctx["options"]))
	if revs, ok := asMap(ctx["gates"])["reviewers"].([]any); ok {
		for _, item := range revs {
			if rev, ok := item.(map[string]any); ok && strVal(rev["kind"]) == "auto-review" {
				for k, v := range rev {
					if _, exists := opts[k]; k != "kind" && !exists {
						opts[k] = v
					}
				}
			}
		}
	}
	return opts
}

func (a *autoReviewApp) Health(_ context.Context, _ map[string]any) (map[string]any, error) {
	return passiveHealth(), nil
}

func (a *autoReviewApp) Evaluate(ctx context.Context, params map[string]any) (sdk.ReviewerVerdict, error) {
	raw, err := a.evaluateRPC(ctx, params)
	if err != nil {
		return sdk.ReviewerVerdict{}, err
	}
	m := asMap(raw)
	return sdk.ReviewerVerdict{Status: strVal(m["status"]), Reason: strVal(m["reason"]), Details: m}, nil
}

func (a *autoReviewApp) fetchCommitTree(ctx context.Context, repo, sha string) (string, bool) {
	res, err := sdk.CallHost(ctx, "host.forge_commit_tree", map[string]any{
		"repo": repo,
		"sha":  sha,
	})
	if err != nil {
		return "", false
	}
	tree := strings.ToLower(strings.TrimSpace(strVal(asMap(res)["tree_sha"])))
	return tree, tree != ""
}

func (a *autoReviewApp) fetchMergeBase(ctx context.Context, repo, base, head string) (string, bool) {
	res, err := sdk.CallHost(ctx, "host.forge_merge_base", map[string]any{
		"repo": repo,
		"base": base,
		"head": head,
	})
	if err != nil {
		return "", false
	}
	mb := strings.ToLower(strings.TrimSpace(strVal(asMap(res)["merge_base_sha"])))
	return mb, mb != ""
}

func (a *autoReviewApp) matchesTreeEquivalence(ctx context.Context, repo, base, reviewedSHA, headSHA string) bool {
	if !isHexSHA(base) || !isHexSHA(reviewedSHA) || !isHexSHA(headSHA) {
		return false
	}
	treeReviewed, ok := a.fetchCommitTree(ctx, repo, reviewedSHA)
	if !ok {
		return false
	}
	treeHead, ok := a.fetchCommitTree(ctx, repo, headSHA)
	if !ok || treeReviewed != treeHead {
		return false
	}
	mbReviewed, ok := a.fetchMergeBase(ctx, repo, base, reviewedSHA)
	if !ok {
		return false
	}
	mbHead, ok := a.fetchMergeBase(ctx, repo, base, headSHA)
	if !ok || mbReviewed != mbHead {
		return false
	}
	return true
}

func (a *autoReviewApp) evaluateReviews(
	ctx context.Context,
	pr map[string]any,
	opts map[string]any,
	repo, base, head, commitEquiv string,
	findingSet map[string]bool,
) string {
	trusted, prAuthor := trustedSet(opts), strings.TrimSpace(lw(pr["author"]))
	isTrusted := func(entry map[string]any) bool {
		login := strings.TrimSpace(lw(entry["author"]))
		if login == "" {
			return false
		}
		if len(trusted) > 0 {
			return trusted[login]
		}
		return (boolOpt(entry, "is_bot", false) || strings.HasSuffix(login, "[bot]")) && (prAuthor == "" || login != prAuthor)
	}

	type reviewItem struct{ ts, oid, state string }
	var items []reviewItem
	if revs, ok := pr["reviews"].([]any); ok {
		for _, x := range revs {
			rv, ok := x.(map[string]any)
			if !ok || rv == nil || !isTrusted(rv) {
				continue
			}
			stateUp := strings.ToUpper(strings.TrimSpace(strVal(rv["state"])))
			if stateUp == "DISMISSED" || stateUp == "PENDING" {
				continue
			}
			items = append(items, reviewItem{
				ts:    strVal(rv["submitted_at"]),
				oid:   strings.ToLower(strings.TrimSpace(strVal(rv["commit_oid"]))),
				state: stateUp,
			})
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		vi, ni := parseTSKey(items[i].ts)
		vj, nj := parseTSKey(items[j].ts)
		if vi != vj {
			return vi < vj
		}
		return ni < nj
	})

	exactVerdict := ""
	latestVerdict := ""
	latestOID := ""
	for _, it := range items {
		switch it.state {
		case "CHANGES_REQUESTED":
			if it.oid != "" {
				findingSet[it.oid] = true
			}
			latestVerdict = "FINDINGS"
			latestOID = it.oid
			if shaHit(it.oid, head) {
				exactVerdict = "FINDINGS"
			}
		case "APPROVED":
			latestVerdict = "CLEAN"
			latestOID = it.oid
			if shaHit(it.oid, head) {
				exactVerdict = "CLEAN"
			}
		}
	}
	if exactVerdict != "" {
		return exactVerdict
	}
	if latestVerdict == "CLEAN" && commitEquiv == "tree" && latestOID != "" {
		if a.matchesTreeEquivalence(ctx, repo, base, latestOID, head) {
			return "CLEAN"
		}
	}
	return "WAIT"
}

func evaluateCheckRuns(
	pr map[string]any,
	opts map[string]any,
	head string,
	findingSet map[string]bool,
) (string, bool) {
	checkName := strings.TrimSpace(lw(opts["check_run_name"]))
	trustedSlugs := stringSet(opts["trusted_app_slugs"])
	if checkName == "" || len(trustedSlugs) == 0 {
		return "WAIT", false
	}
	allowNeutral := boolOpt(opts, "allow_neutral", false)

	var hasCheck, hasFindings, hasInfra, hasNeedsOwner, hasWait, hasClean bool
	if rawChecks, ok := pr["checks"].([]any); ok {
		for _, item := range rawChecks {
			c, ok := item.(map[string]any)
			if !ok || c == nil || truthy(c["is_commit_status"]) {
				continue
			}
			if strings.TrimSpace(lw(c["name"])) != checkName {
				continue
			}
			slug := strings.TrimSpace(lw(c["app_slug"]))
			if slug == "" || !trustedSlugs[slug] {
				continue
			}
			hasCheck = true
			st := strings.TrimSpace(lw(c["status"]))
			conc := strings.TrimSpace(lw(c["conclusion"]))
			if st == "queued" || st == "in_progress" || (st != "completed" && st != "complete") {
				hasWait = true
				continue
			}
			switch conc {
			case "success":
				hasClean = true
			case "failure", "action_required":
				hasFindings = true
				if head != "" {
					findingSet[head] = true
				}
			case "neutral":
				if allowNeutral {
					hasClean = true
				} else {
					hasNeedsOwner = true
				}
			case "timed_out", "cancelled", "stale", "startup_failure":
				hasInfra = true
			default:
				hasWait = true
			}
		}
	}
	if !hasCheck {
		return "WAIT", false
	}
	switch {
	case hasFindings:
		return "FINDINGS", true
	case hasInfra:
		return "BLOCKED_INFRA", true
	case hasNeedsOwner:
		return "NEEDS_OWNER", true
	case hasWait:
		return "WAIT", true
	case hasClean:
		return "CLEAN", true
	default:
		return "WAIT", true
	}
}

func combineStatuses(mode, reviewStatus, checkStatus string, hasCheck bool) string {
	switch mode {
	case "review":
		return reviewStatus
	case "check_run":
		return checkStatus
	case "both":
		switch {
		case reviewStatus == "FINDINGS" || checkStatus == "FINDINGS":
			return "FINDINGS"
		case reviewStatus == "BLOCKED_INFRA" || checkStatus == "BLOCKED_INFRA":
			return "BLOCKED_INFRA"
		case reviewStatus == "NEEDS_OWNER" || checkStatus == "NEEDS_OWNER":
			return "NEEDS_OWNER"
		case reviewStatus == "CLEAN" && checkStatus == "CLEAN":
			return "CLEAN"
		default:
			return "WAIT"
		}
	default: // "any"
		switch {
		case reviewStatus == "FINDINGS" || checkStatus == "FINDINGS":
			return "FINDINGS"
		case reviewStatus == "BLOCKED_INFRA" || checkStatus == "BLOCKED_INFRA":
			return "BLOCKED_INFRA"
		case reviewStatus == "NEEDS_OWNER" || checkStatus == "NEEDS_OWNER":
			return "NEEDS_OWNER"
		case hasCheck && checkStatus == "WAIT":
			return "WAIT"
		case reviewStatus == "CLEAN" || checkStatus == "CLEAN":
			return "CLEAN"
		default:
			return "WAIT"
		}
	}
}

func (a *autoReviewApp) evaluateRPC(ctx context.Context, params map[string]any) (any, error) {
	pr, ok := params["pr"].(map[string]any)
	if !ok || pr == nil {
		return nil, sdk.ErrInvalidParams("missing pr")
	}
	ctxMap := asMap(params["context"])
	opts := a.mergeOpts(ctxMap)
	repo := firstNonEmpty(strVal(ctxMap["repo"]), strVal(pr["repo"]), a.defaultRepo)
	head := strings.ToLower(strings.TrimSpace(firstNonEmpty(strVal(ctxMap["head_sha"]), strVal(pr["head_sha"]))))
	base := strings.ToLower(strings.TrimSpace(firstNonEmpty(strVal(ctxMap["base_sha"]), strVal(pr["base_sha"]))))

	mode := strings.ToLower(strings.TrimSpace(strVal(opts["mode"])))
	if mode == "" {
		mode = "any"
	}
	commitEquiv := strings.ToLower(strings.TrimSpace(strVal(opts["commit_equivalence"])))
	if commitEquiv == "" {
		commitEquiv = "tree"
	}

	findingSet := map[string]bool{}
	reviewStatus := "WAIT"
	if mode != "check_run" {
		reviewStatus = a.evaluateReviews(ctx, pr, opts, repo, base, head, commitEquiv, findingSet)
	}
	checkStatus, hasCheck := "WAIT", false
	if mode != "review" {
		checkStatus, hasCheck = evaluateCheckRuns(pr, opts, head, findingSet)
	}

	status := combineStatuses(mode, reviewStatus, checkStatus, hasCheck)
	fcs := make([]string, 0, len(findingSet))
	for sha := range findingSet {
		fcs = append(fcs, sha)
	}
	sort.Strings(fcs)

	reason := strings.ToLower(status)
	if status == "WAIT" {
		reason = "awaiting"
	}
	return map[string]any{
		"status":          status,
		"reason":          reason,
		"finding_commits": fcs,
		"health":          passiveHealth(),
	}, nil
}

func (a *autoReviewApp) formatRollupBypassMarker(_ context.Context, _ map[string]any) (any, error) {
	return map[string]any{"marker": nil}, nil
}

func main() {
	a := newAutoReviewApp()
	os.Exit(sdk.RunCLI(a, appMeta(), os.Args[1:], os.Stdin, os.Stdout, appServeOpts(a)...))
}
