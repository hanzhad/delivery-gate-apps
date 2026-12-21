// Package main implements the delivery-gate human-approval reviewer app.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
)

var tsLayouts = []string{
	time.RFC3339Nano, time.RFC3339,
	"2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05Z07:00",
	"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05",
	"2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02",
}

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
	default:
		return true
	}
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

func lw(v any) string { return strings.ToLower(strings.TrimSpace(strVal(v))) }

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
	case bool:
		if x {
			return 1
		}
		return 0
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

func unwrap(src any) map[string]any {
	m := asMap(src)
	out := maps.Clone(asMap(m["options"]))
	for k, v := range m {
		if k != "options" {
			out[k] = v
		}
	}
	return out
}

func mergeOpts(base, ctx map[string]any, kind string) map[string]any {
	opts := unwrap(base)
	maps.Copy(opts, unwrap(ctx["options"]))
	if revs, ok := asMap(ctx["gates"])["reviewers"].([]any); ok {
		for _, item := range revs {
			if rev, ok := item.(map[string]any); ok && strVal(rev["kind"]) == kind {
				for k, v := range unwrap(rev) {
					if _, exists := opts[k]; k != "kind" && !exists {
						opts[k] = v
					}
				}
			}
		}
	}
	return opts
}

func parseTSKey(raw any) (int, int64) {
	s := strings.TrimSpace(strVal(raw))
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

func shaMatch(oid, head string) bool {
	if oid == "" || head == "" {
		return false
	}
	return oid == head || (len(oid) >= 7 && len(head) >= 7 && (strings.HasPrefix(head, oid) || strings.HasPrefix(oid, head)))
}

var (
	_ sdk.Reviewer    = (*humanApprovalApp)(nil)
	_ sdk.Initializer = (*humanApprovalApp)(nil)
)

type humanApprovalApp struct {
	initFn   func(context.Context, map[string]any) error
	healthFn func(context.Context, map[string]any) (map[string]any, error)
	evalFn   func(context.Context, map[string]any) (any, error)
}

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "human-approval", Version: "0.3.0", RunLast: true}
}
func appServeOpts(a *humanApprovalApp) []sdk.ServeOption {
	return []sdk.ServeOption{
		sdk.WithExtraHandler("reviewer.evaluate", a.evalFn),
		sdk.WithExtraHandler("reviewer.format_rollup_bypass_marker", func(_ context.Context, _ map[string]any) (any, error) {
			return map[string]any{"marker": nil}, nil
		}),
	}
}
func (a *humanApprovalApp) Initialize(ctx context.Context, p map[string]any) error {
	return a.initFn(ctx, p)
}
func (a *humanApprovalApp) Health(ctx context.Context, p map[string]any) (map[string]any, error) {
	return a.healthFn(ctx, p)
}
func (a *humanApprovalApp) Evaluate(ctx context.Context, p map[string]any) (sdk.ReviewerVerdict, error) {
	raw, err := a.evalFn(ctx, p)
	if err != nil {
		return sdk.ReviewerVerdict{}, err
	}
	m := asMap(raw)
	return sdk.ReviewerVerdict{Status: strVal(m["status"]), Reason: strVal(m["reason"]), Details: m}, nil
}

func newApp() *humanApprovalApp {
	app := &humanApprovalApp{}
	defaultOpts := map[string]any{}
	app.initFn = func(_ context.Context, params map[string]any) error {
		defaultOpts = maps.Clone(asMap(asMap(params["config"])["options"]))
		return nil
	}
	healthPayload := map[string]any{"human_approval": map[string]any{"registered": true, "enabled": true}}
	app.healthFn = func(_ context.Context, _ map[string]any) (map[string]any, error) { return healthPayload, nil }
	app.evalFn = func(_ context.Context, params map[string]any) (any, error) {
		pr, ok := params["pr"].(map[string]any)
		if !ok || pr == nil {
			return nil, sdk.ErrInvalidParams("missing pr")
		}
		ctx := asMap(params["context"])
		opts := mergeOpts(defaultOpts, ctx, "human-approval")
		head := lw(ctx["head_sha"])
		if head == "" {
			head = lw(pr["head_sha"])
		}
		prAuthor := lw(pr["author"])
		ignoreBots := boolOpt(opts, "ignore_bots", true)
		minApprovals := max(1, intOpt(opts, "min_approvals", 1))

		exclLogins := map[string]bool{}
		if rawLogins, ok := opts["exclude_logins"].([]any); ok {
			for _, x := range rawLogins {
				if l := lw(x); l != "" {
					exclLogins[l] = true
				}
			}
		}
		var markers []string
		switch rawMk := opts["exclude_body_markers"].(type) {
		case string:
			if rawMk != "" {
				markers = []string{rawMk}
			}
		case []any:
			for _, m := range rawMk {
				if s := strVal(m); s != "" {
					markers = append(markers, s)
				}
			}
		}

		var reviews []map[string]any
		if rawRevs, ok := pr["reviews"].([]any); ok {
			for _, item := range rawRevs {
				if r, ok := item.(map[string]any); ok && r != nil {
					reviews = append(reviews, r)
				}
			}
		}
		sort.SliceStable(reviews, func(i, j int) bool {
			vi, ni := parseTSKey(reviews[i]["submitted_at"])
			vj, nj := parseTSKey(reviews[j]["submitted_at"])
			if vi != vj {
				return vi < vj
			}
			return ni < nj
		})

		latest, findingSet := map[string]string{}, map[string]bool{}
		for _, rv := range reviews {
			login := lw(rv["author"])
			state := strings.ToUpper(strings.TrimSpace(strVal(rv["state"])))
			body, oid := strVal(rv["body"]), lw(rv["commit_oid"])
			if login == "" || (ignoreBots && (boolOpt(rv, "is_bot", false) || strings.HasSuffix(login, "[bot]"))) ||
				(prAuthor != "" && login == prAuthor) || exclLogins[login] ||
				slices.ContainsFunc(markers, func(m string) bool { return strings.Contains(body, m) }) {
				continue
			}
			switch state {
			case "CHANGES_REQUESTED":
				sha := oid
				if sha == "" {
					sha = head
				}
				if sha != "" {
					findingSet[sha] = true
				}
				latest[login] = "CHANGES_REQUESTED"
			case "APPROVED":
				if shaMatch(oid, head) {
					latest[login] = "APPROVED"
				}
			case "DISMISSED":
				delete(latest, login)
			}
		}

		fcs := make([]string, 0, len(findingSet))
		for sha := range findingSet {
			fcs = append(fcs, sha)
		}
		sort.Strings(fcs)

		approvals := 0
		for _, st := range latest {
			if st == "CHANGES_REQUESTED" {
				return map[string]any{"status": "FINDINGS", "reason": "changes requested", "finding_commits": fcs, "health": healthPayload}, nil
			}
			if st == "APPROVED" {
				approvals++
			}
		}
		if approvals >= minApprovals {
			return map[string]any{"status": "CLEAN", "reason": fmt.Sprintf("%d approved", approvals), "finding_commits": fcs, "health": healthPayload}, nil
		}
		return map[string]any{"status": "NEEDS_OWNER", "reason": "human approval required", "finding_commits": fcs, "health": healthPayload}, nil
	}
	return app
}

func main() {
	a := newApp()
	os.Exit(sdk.RunCLI(a, appMeta(), os.Args[1:], os.Stdin, os.Stdout, appServeOpts(a)...))
}
