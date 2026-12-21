// Package main implements the delivery-gate auto-review reviewer app.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
)

const legacyMarker = "Automated review. Not an approval."

var (
	mkRe      = regexp.MustCompile(`(?s)<!--\s*auto-review:\s*(\{.*?\})\s*-->`)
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

func intOpt(m map[string]any, key string, def int) int {
	switch x := m[key].(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n
		}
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

func isPassingVerdict(v string) bool {
	return v == "clean" || v == "skipped_low_risk"
}

func gitOutput(dir string, args ...string) (string, bool) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(string(out))), true
}

func computeGitHeadTree(dir, head string) string {
	if !isHexSHA(head) {
		return ""
	}
	out, ok := gitOutput(dir, "rev-parse", "--verify", head+"^{tree}")
	if !ok {
		return ""
	}
	return out
}

func computeGitMergeBase(dir, a, b string) string {
	if !isHexSHA(a) || !isHexSHA(b) {
		return ""
	}
	out, ok := gitOutput(dir, "merge-base", a, b)
	if !ok {
		return ""
	}
	return out
}

func computeGitPatchID(dir, base, head string) string {
	if !isHexSHA(base) || !isHexSHA(head) {
		return ""
	}
	diffCmd := exec.Command("git", "-C", dir, "diff", "--no-ext-diff", "--no-textconv", base+"..."+head)
	diffOut, err := diffCmd.Output()
	if err != nil || len(bytes.TrimSpace(diffOut)) == 0 {
		return ""
	}
	pidCmd := exec.Command("git", "patch-id", "--stable")
	pidCmd.Stdin = bytes.NewReader(diffOut)
	pidOut, err := pidCmd.Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(pidOut))
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(fields[0])
}

func matchesTreeOrPatchID(projectRoot, base, head, markSHA, markTree, markPatchID string) bool {
	if projectRoot == "" || !isHexSHA(base) || !isHexSHA(head) {
		return false
	}
	if markTree != "" && isHexSHA(markTree) && isHexSHA(markSHA) {
		mbMark := computeGitMergeBase(projectRoot, base, markSHA)
		mbHead := computeGitMergeBase(projectRoot, base, head)
		if mbMark != "" && mbMark == mbHead {
			if curTree := computeGitHeadTree(projectRoot, head); curTree != "" && curTree == markTree {
				return true
			}
		}
	}
	if markPatchID != "" && isHexSHA(markPatchID) {
		if curPatchID := computeGitPatchID(projectRoot, base, head); curPatchID != "" && curPatchID == markPatchID {
			return true
		}
	}
	return false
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

func trustedSet(opts map[string]any) map[string]bool {
	raw := opts["trusted_logins"]
	if !truthy(raw) {
		raw = opts["trusted_authors"]
	}
	if !truthy(raw) {
		raw = opts["author"]
	}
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
	defaultOpts        map[string]any
	defaultRepo        string
	defaultProjectRoot string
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
	a.defaultProjectRoot = strVal(cfg["project_root"])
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

func (a *autoReviewApp) evaluateRPC(_ context.Context, params map[string]any) (any, error) {
	pr, ok := params["pr"].(map[string]any)
	if !ok || pr == nil {
		return nil, sdk.ErrInvalidParams("missing pr")
	}
	ctxMap := asMap(params["context"])
	opts := a.mergeOpts(ctxMap)
	head := strings.ToLower(firstNonEmpty(strVal(ctxMap["head_sha"]), strVal(pr["head_sha"])))
	base := strings.ToLower(firstNonEmpty(strVal(ctxMap["base_sha"]), strVal(pr["base_sha"])))
	projectRoot := firstNonEmpty(
		strVal(ctxMap["project_root"]),
		strVal(asMap(ctxMap["config"])["project_root"]),
		a.defaultProjectRoot,
	)
	allowSkippedLowRisk := boolOpt(opts, "allow_skipped_low_risk", false)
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

	type reviewItem struct{ ts, body, oid, rstate string }
	var items []reviewItem
	if revs, ok := pr["reviews"].([]any); ok {
		for _, x := range revs {
			if rv, ok := x.(map[string]any); ok && rv != nil {
				stateUp := strings.ToUpper(strVal(rv["state"]))
				if isTrusted(rv) && stateUp != "DISMISSED" {
					items = append(items, reviewItem{strVal(rv["submitted_at"]), strVal(rv["body"]), strVal(rv["commit_oid"]), stateUp})
				}
			}
		}
	}
	if cms, ok := pr["comments"].([]any); ok {
		for _, x := range cms {
			if cm, ok := x.(map[string]any); ok && cm != nil && isTrusted(cm) {
				items = append(items, reviewItem{ts: strVal(cm["created_at"]), body: strVal(cm["body"])})
			}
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

	type parsedMark struct {
		hasMarker bool
		sha       string
		tree      string
		patchID   string
		verdict   string
		rstate    string
	}
	findingSet, latest := map[string]bool{}, ""
	var latestMark *parsedMark
	for _, it := range items {
		m, hasMarker, data := mkRe.FindStringSubmatch(it.body), false, map[string]any{}
		if len(m) > 1 {
			var parsed map[string]any
			if json.Unmarshal([]byte(m[1]), &parsed) == nil && parsed != nil {
				data, hasMarker = parsed, true
			}
		}
		sha := strings.ToLower(firstNonEmpty(strVal(data["sha"]), it.oid))
		verdict := ""
		if hasMarker {
			verdict = lw(data["verdict"])
		} else if it.rstate == "CHANGES_REQUESTED" && strings.Contains(it.body, legacyMarker) {
			verdict = "findings"
		}
		nonBlocking, _ := data["non_blocking"].(bool)
		if !(hasMarker && nonBlocking) && (verdict == "findings" || (it.rstate == "CHANGES_REQUESTED" && hasMarker)) && sha != "" {
			findingSet[sha] = true
		}
		if verdict != "" {
			pm := parsedMark{
				hasMarker: hasMarker,
				sha:       sha,
				verdict:   verdict,
				rstate:    it.rstate,
			}
			if hasMarker {
				pm.tree = strings.ToLower(strings.TrimSpace(strVal(data["tree"])))
				pm.patchID = strings.ToLower(strings.TrimSpace(strVal(data["patch_id"])))
			}
			latestMark = &pm
			if shaHit(sha, head) {
				latest = verdict
			}
		}
	}
	if latest == "" && latestMark != nil && latestMark.hasMarker && latestMark.rstate != "CHANGES_REQUESTED" && isPassingVerdict(latestMark.verdict) {
		if matchesTreeOrPatchID(projectRoot, base, head, latestMark.sha, latestMark.tree, latestMark.patchID) {
			latest = latestMark.verdict
		}
	}

	fcs := make([]string, 0, len(findingSet))
	for sha := range findingSet {
		fcs = append(fcs, sha)
	}
	sort.Strings(fcs)

	status := "WAIT"
	switch latest {
	case "clean":
		status = "CLEAN"
	case "skipped_low_risk":
		if allowSkippedLowRisk {
			status = "CLEAN"
		} else {
			status = "NEEDS_OWNER"
		}
	case "findings":
		status = "FINDINGS"
	case "refused_size":
		status = "REFUSED_SIZE"
	}
	return map[string]any{
		"status":          status,
		"reason":          firstNonEmpty(latest, "awaiting"),
		"finding_commits": fcs,
		"health":          passiveHealth(),
	}, nil
}

func (a *autoReviewApp) formatRollupBypassMarker(_ context.Context, params map[string]any) (any, error) {
	marker := fmt.Sprintf(`<!-- auto-review: {"sha":"%s","verdict":"clean","source":"pr-gate-rollup","slices":%d} -->`, strVal(params["head_sha"]), intOpt(params, "slice_count", 0))
	return map[string]any{"marker": marker}, nil
}

func main() {
	a := newAutoReviewApp()
	os.Exit(sdk.RunCLI(a, appMeta(), os.Args[1:], os.Stdin, os.Stdout, appServeOpts(a)...))
}
