// Package main implements the delivery-gate check-run reviewer app.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	failConclusions = map[string]bool{
		"failure": true, "failed": true, "timed_out": true, "action_required": true,
		"cancelled": true, "startup_failure": true, "stale": true,
	}
	doneStatuses = map[string]bool{"completed": true, "complete": true}
	lintRe       = regexp.MustCompile(`(?i)\blint(?:er|ing)?\b`)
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

func allowCommitStatusOpt(opts, gates map[string]any) bool {
	if v, ok := opts["allow_commit_status"]; ok {
		return truthy(v)
	}
	return truthy(gates["allow_commit_status"])
}

func dedupeNames(rawNames []any) []string {
	seen, out := map[string]bool{}, []string{}
	for _, item := range rawNames {
		if s := strings.TrimSpace(strVal(item)); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func collectRawNames(v any) []any {
	if s, ok := v.(string); ok {
		return []any{s}
	}
	if arr, ok := v.([]any); ok {
		return arr
	}
	return nil
}

func excludedSet(v any) map[string]bool {
	out := map[string]bool{}
	for _, item := range collectRawNames(v) {
		if s := lw(item); s != "" {
			out[s] = true
		}
	}
	return out
}

func checkState(chk map[string]any) string {
	st, conc := lw(chk["status"]), lw(chk["conclusion"])
	if failConclusions[conc] {
		return "failed"
	}
	if !doneStatuses[st] || conc == "" || conc == "pending" {
		return "pending"
	}
	if conc == "skipped" || conc == "neutral" {
		return "skipped"
	}
	return "success"
}

func matchingSteps(checks []map[string]any, match func(any) bool) []map[string]any {
	var out []map[string]any
	for _, c := range checks {
		if steps, ok := c["steps"].([]any); ok {
			for _, item := range steps {
				if s, ok := item.(map[string]any); ok && s != nil && match(s["name"]) {
					st := s["status"]
					if !truthy(st) {
						if truthy(s["conclusion"]) {
							st = "completed"
						} else {
							st = "in_progress"
						}
					}
					out = append(out, map[string]any{"status": st, "conclusion": s["conclusion"]})
				}
			}
		}
	}
	return out
}

func evalStates(states []string, label, emptyReason string) (string, string, string, bool) {
	if slices.Contains(states, "failed") {
		return "FINDINGS", "FIX_CI", label + " fail", true
	}
	if slices.Contains(states, "pending") {
		return "WAIT", "WAIT_CI", label + " wait", true
	}
	if slices.Contains(states, "success") {
		return "", "", "", false
	}
	return "FINDINGS", "FIX_CI", emptyReason, true
}

var (
	_ sdk.Reviewer    = (*checkRunApp)(nil)
	_ sdk.Initializer = (*checkRunApp)(nil)
)

type checkRunApp struct {
	initFn   func(context.Context, map[string]any) error
	healthFn func(context.Context, map[string]any) (map[string]any, error)
	evalFn   func(context.Context, map[string]any) (any, error)
}

func appMeta() sdk.AppMeta { return sdk.AppMeta{Name: "check-run", Version: "0.3.0", Priority: 20} }
func appServeOpts(a *checkRunApp) []sdk.ServeOption {
	return []sdk.ServeOption{
		sdk.WithExtraHandler("reviewer.evaluate", a.evalFn),
		sdk.WithExtraHandler("reviewer.format_rollup_bypass_marker", func(_ context.Context, _ map[string]any) (any, error) {
			return map[string]any{"marker": nil}, nil
		}),
	}
}
func (a *checkRunApp) Initialize(ctx context.Context, p map[string]any) error {
	return a.initFn(ctx, p)
}
func (a *checkRunApp) Health(ctx context.Context, p map[string]any) (map[string]any, error) {
	return a.healthFn(ctx, p)
}
func (a *checkRunApp) Evaluate(ctx context.Context, p map[string]any) (sdk.ReviewerVerdict, error) {
	raw, err := a.evalFn(ctx, p)
	if err != nil {
		return sdk.ReviewerVerdict{}, err
	}
	m := asMap(raw)
	return sdk.ReviewerVerdict{Status: strVal(m["status"]), Reason: strVal(m["reason"]), Details: m}, nil
}

func newApp() *checkRunApp {
	app := &checkRunApp{}
	defaultOpts := map[string]any{}
	app.initFn = func(_ context.Context, params map[string]any) error {
		defaultOpts = maps.Clone(asMap(asMap(params["config"])["options"]))
		return nil
	}
	buildHealth := func(params map[string]any) map[string]any {
		ctx := asMap(params)
		if nested, ok := ctx["context"].(map[string]any); ok && nested != nil {
			ctx = nested
		}
		opts := mergeOpts(defaultOpts, ctx, "check-run")
		raw := append(collectRawNames(opts["names"]), opts["name"])
		return map[string]any{
			"check_run": map[string]any{
				"registered": true, "enabled": true,
				"require_ci":          truthy(opts["require_ci"]),
				"require_lint":        truthy(opts["require_lint"]),
				"names":               dedupeNames(raw),
				"exclude_names":       dedupeNames(collectRawNames(opts["exclude_names"])),
				"allow_commit_status": allowCommitStatusOpt(opts, asMap(ctx["gates"])),
			},
		}
	}
	app.healthFn = func(_ context.Context, params map[string]any) (map[string]any, error) {
		return buildHealth(params), nil
	}
	app.evalFn = func(_ context.Context, params map[string]any) (any, error) {
		pr, ok := params["pr"].(map[string]any)
		if !ok || pr == nil {
			return nil, sdk.ErrInvalidParams("missing pr")
		}
		ctx := asMap(params["context"])
		opts := mergeOpts(defaultOpts, ctx, "check-run")
		allowStatus := allowCommitStatusOpt(opts, asMap(ctx["gates"]))
		h := buildHealth(ctx)

		excluded := excludedSet(opts["exclude_names"])
		var checks []map[string]any
		if rawChecks, ok := pr["checks"].([]any); ok {
			for _, item := range rawChecks {
				if c, ok := item.(map[string]any); ok && c != nil && (allowStatus || !truthy(c["is_commit_status"])) {
					if excluded[lw(c["name"])] {
						continue
					}
					checks = append(checks, c)
				}
			}
		}

		requireCI, requireLint := truthy(opts["require_ci"]), truthy(opts["require_lint"])
		lintCheck := strings.TrimSpace(strVal(opts["lint_check"]))
		verdict := func(status, vstatus, reason string) map[string]any {
			return map[string]any{"status": status, "verdict_status": vstatus, "reason": reason, "finding_commits": []string{}, "health": h}
		}

		if requireCI {
			states := make([]string, 0, len(checks))
			for _, c := range checks {
				states = append(states, checkState(c))
			}
			if st, vs, rsn, hit := evalStates(states, "CI", "ci: no successful check"); hit {
				return verdict(st, vs, rsn), nil
			}
		}

		if requireLint {
			tgt := strings.ToLower(lintCheck)
			matchName := func(n any) bool {
				if tgt != "" {
					return lw(n) == tgt
				}
				return lintRe.MatchString(strVal(n))
			}
			var lintStates []string
			for _, c := range checks {
				if matchName(c["name"]) {
					lintStates = append(lintStates, checkState(c))
				}
			}
			for _, s := range matchingSteps(checks, matchName) {
				lintStates = append(lintStates, checkState(s))
			}
			if st, vs, rsn, hit := evalStates(lintStates, "lint", "lint: no matching check"); hit {
				return verdict(st, vs, rsn), nil
			}
		}

		rawNames := append(collectRawNames(opts["names"]), opts["name"])
		if !requireLint {
			rawNames = append(rawNames, lintCheck)
		}
		if reqNames := dedupeNames(rawNames); len(reqNames) > 0 {
			var waiting []string
			for _, req := range reqNames {
				tgt := strings.ToLower(req)
				var hits []map[string]any
				for _, c := range checks {
					if lw(c["name"]) == tgt {
						hits = append(hits, c)
					}
				}
				if len(hits) == 0 {
					hits = matchingSteps(checks, func(n any) bool { return lw(n) == tgt })
				}
				if len(hits) == 0 {
					waiting = append(waiting, req)
					continue
				}
				hasFail, hasPending := false, false
				for _, c := range hits {
					switch checkState(c) {
					case "failed":
						hasFail = true
					case "pending":
						hasPending = true
					}
				}
				if hasFail {
					return verdict("FINDINGS", "FIX_CI", "failed:"+req), nil
				}
				if hasPending {
					waiting = append(waiting, req)
				}
			}
			if len(waiting) > 0 {
				return verdict("WAIT", "WAIT_CI", "wait:"+strings.Join(waiting, ",")), nil
			}
			return map[string]any{"status": "CLEAN", "reason": "ok", "finding_commits": []string{}, "health": h}, nil
		}

		if !requireCI && !requireLint {
			if len(checks) == 0 {
				return verdict("WAIT", "WAIT_CI", "wait:no checks"), nil
			}
			var failed, pending []string
			for _, c := range checks {
				name := strVal(c["name"])
				if name == "" {
					name = "check"
				}
				switch checkState(c) {
				case "failed":
					failed = append(failed, name)
				case "pending":
					pending = append(pending, name)
				}
			}
			if len(failed) > 0 {
				return verdict("FINDINGS", "FIX_CI", "failed:"+strings.Join(failed, ",")), nil
			}
			if len(pending) > 0 {
				return verdict("WAIT", "WAIT_CI", "wait:"+strings.Join(pending, ",")), nil
			}
		}
		return map[string]any{"status": "CLEAN", "reason": "ok", "finding_commits": []string{}, "health": h}, nil
	}
	return app
}

func main() {
	a := newApp()
	os.Exit(sdk.RunCLI(a, appMeta(), os.Args[1:], os.Stdin, os.Stdout, appServeOpts(a)...))
}
