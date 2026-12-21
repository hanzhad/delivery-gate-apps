// Package main implements the delivery-gate executors reviewer and hook app.
package main

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	execRe        = regexp.MustCompile(`(?s)<!--\s*EXECUTORS:START\s*-->(.+?)<!--\s*EXECUTORS:END\s*-->`)
	htmlCommentRe = regexp.MustCompile(`(?s)<!--.*?-->`)
	execActions   = map[string]any{
		"validate": map[string]any{
			"read_only":   true,
			"mutating":    false,
			"description": "Require a non-empty EXECUTORS block.",
		},
	}
)

func hasExecutors(body string) bool {
	m := execRe.FindStringSubmatch(body)
	if len(m) < 2 {
		return false
	}
	cleaned := htmlCommentRe.ReplaceAllString(m[1], "")
	for _, raw := range strings.Split(cleaned, "\n") {
		ln := strings.TrimSpace(raw)
		if ln != "" && !strings.HasPrefix(ln, "#") {
			return true
		}
	}
	return false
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

func healthPayload() map[string]any {
	return map[string]any{
		"executors": map[string]any{
			"registered": true,
			"enabled":    true,
		},
	}
}

func fixContractVerdict(reason string) sdk.HookOutcome {
	return sdk.HookOutcome{
		Decision: "tighten",
		Reason:   reason,
		Verdict: map[string]any{
			"exit_code":   3,
			"status":      "FIX_CONTRACT",
			"allow_admin": false,
			"reason":      reason,
			"details":     map[string]any{},
		},
	}
}

var (
	_ sdk.Reviewer = (*executorsApp)(nil)
	_ sdk.Hooks    = (*executorsApp)(nil)
)

type executorsApp struct {
	evalFn func(context.Context, map[string]any) (any, error)
	runFn  func(context.Context, string, map[string]any) (sdk.HookOutcome, error)
}

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "executors", Version: "0.3.0", Actions: execActions}
}
func appServeOpts(a *executorsApp) []sdk.ServeOption {
	return []sdk.ServeOption{
		sdk.WithExtraHandler("reviewer.evaluate", a.evalFn),
		sdk.WithExtraHandler("reviewer.format_rollup_bypass_marker", func(_ context.Context, _ map[string]any) (any, error) {
			return map[string]any{"marker": nil}, nil
		}),
	}
}
func (a *executorsApp) Health(_ context.Context, _ map[string]any) (map[string]any, error) {
	return healthPayload(), nil
}
func (a *executorsApp) Evaluate(ctx context.Context, p map[string]any) (sdk.ReviewerVerdict, error) {
	raw, err := a.evalFn(ctx, p)
	if err != nil {
		return sdk.ReviewerVerdict{}, err
	}
	m := asMap(raw)
	return sdk.ReviewerVerdict{Status: asStr(m["status"]), Reason: asStr(m["reason"]), Details: m}, nil
}
func (a *executorsApp) RunAction(ctx context.Context, act string, p map[string]any) (sdk.HookOutcome, error) {
	return a.runFn(ctx, act, p)
}

func newApp() *executorsApp {
	app := &executorsApp{}
	app.evalFn = func(_ context.Context, params map[string]any) (any, error) {
		pr, ok := params["pr"].(map[string]any)
		if !ok || pr == nil {
			return nil, sdk.ErrInvalidParams("missing pr")
		}
		h := healthPayload()
		if hasExecutors(asStr(pr["body"])) {
			return map[string]any{
				"status":          "CLEAN",
				"reason":          "ok",
				"finding_commits": []any{},
				"health":          h,
			}, nil
		}
		return map[string]any{
			"status":          "FINDINGS",
			"reason":          "no EXECUTORS",
			"finding_commits": []any{},
			"health":          h,
		}, nil
	}
	app.runFn = func(_ context.Context, action string, params map[string]any) (sdk.HookOutcome, error) {
		if action == "" {
			action = strings.TrimSpace(asStr(params["action"]))
		}
		if action == "" {
			action = "validate"
		}
		if _, ok := execActions[action]; !ok {
			return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
		}
		event := asMap(params["event"])
		pr, ok := event["pr"].(map[string]any)
		if !ok || pr == nil {
			return fixContractVerdict("missing pr"), nil
		}
		if !hasExecutors(asStr(pr["body"])) {
			return fixContractVerdict("no EXECUTORS"), nil
		}
		return sdk.HookOutcome{Decision: "continue", Reason: "ok", Extra: map[string]any{"verdict": nil}}, nil
	}
	return app
}

func main() {
	a := newApp()
	os.Exit(sdk.RunCLI(a, appMeta(), os.Args[1:], os.Stdin, os.Stdout, appServeOpts(a)...))
}
