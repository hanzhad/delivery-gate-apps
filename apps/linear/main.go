// Package main implements the delivery-gate linear tracker and guard app.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hanzhad/delivery-gate-apps/apps/linear/linearcore"
	"github.com/hanzhad/delivery-gate/sdk"
)

func trVal(valid bool, status, reason string, tickets []map[string]any) sdk.TrackerValidation {
	if tickets == nil {
		tickets = []map[string]any{}
	}
	return sdk.TrackerValidation{Valid: valid, Status: status, Reason: reason, Tickets: tickets}
}

func optsMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return nil
}

func sortedTeams(teams map[string]bool) []string {
	out := make([]string, 0, len(teams))
	for k := range teams {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type linearApp struct {
	meta        sdk.AppMeta
	client      *linearcore.Client
	env         map[string]string
	baseTeams   map[string]bool
	baseDefault string
}

var (
	_ sdk.Tracker         = (*linearApp)(nil)
	_ sdk.Guard           = (*linearApp)(nil)
	_ sdk.PlanSyncTracker = (*linearApp)(nil)
	_ sdk.Initializer     = (*linearApp)(nil)
)

func newApp(client *linearcore.Client) *linearApp {
	if client == nil {
		client = &linearcore.Client{}
	}
	return &linearApp{
		meta:      sdk.AppMeta{Name: "linear", Version: "0.3.0"},
		client:    client,
		env:       map[string]string{},
		baseTeams: map[string]bool{"*": true},
	}
}

func (a *linearApp) Initialize(_ context.Context, params map[string]any) error {
	a.env = map[string]string{}
	if rawEnv, ok := params["env"].(map[string]any); ok {
		for k, v := range rawEnv {
			if s, ok := v.(string); ok {
				a.env[k] = s
			}
		}
	}
	a.client.Env = maps.Clone(a.env)
	cfg, _ := params["config"].(map[string]any)
	a.baseTeams, a.baseDefault = linearcore.EffectiveTeams(optsMap(cfg["options"]), nil, "")
	return nil
}

func (a *linearApp) Health(_ context.Context, params map[string]any) (map[string]any, error) {
	teams, _ := linearcore.EffectiveTeams(optsMap(params["options"]), a.baseTeams, a.baseDefault)
	data, err := a.client.GQL("query{viewer{id}organization{id}teams{nodes{id key}}}", nil)
	if err != nil {
		return map[string]any{
			"ok":     false,
			"status": "BLOCKED_INFRA",
			"error":  err.Error(),
			"reason": err.Error(),
		}, nil
	}
	viewer := linearcore.AsMap(data["viewer"])
	org := linearcore.AsMap(data["organization"])
	return map[string]any{
		"ok":              true,
		"status":          "OK",
		"teams":           sortedTeams(teams),
		"viewer_id":       viewer["id"],
		"organization_id": org["id"],
	}, nil
}

func (a *linearApp) ExtractRefs(_ context.Context, params map[string]any) ([]sdk.TaskRef, error) {
	teams, _ := linearcore.EffectiveTeams(optsMap(params["options"]), a.baseTeams, a.baseDefault)
	rawRefs := linearcore.ExtractRefs(linearcore.StrVal(params["text"]), teams)
	out := make([]sdk.TaskRef, 0, len(rawRefs))
	for _, r := range rawRefs {
		out = append(out, sdk.TaskRef{TrackerKind: r["tracker_kind"], Key: r["key"], Raw: r["raw"]})
	}
	return out, nil
}

func (a *linearApp) ValidateOpen(_ context.Context, params map[string]any) (sdk.TrackerValidation, error) {
	teams, _ := linearcore.EffectiveTeams(optsMap(params["options"]), a.baseTeams, a.baseDefault)
	rawRef := params["ref"]
	if rawRef == nil {
		rawRef = params["key"]
	}
	key, errSt, errMsg := linearcore.ParseRef(rawRef, teams)
	if errSt != "" || key == "" {
		return trVal(false, "INVALID", linearcore.FirstNonEmpty(errMsg, errSt, "invalid issue key"), nil), nil
	}
	ft, err := a.client.FetchTicket(key)
	if err != nil {
		if linearcore.IsNotFoundError(err) {
			return trVal(false, "INVALID", err.Error(), nil), nil
		}
		return trVal(false, "BLOCKED_INFRA", err.Error(), nil), nil
	}
	if ft == nil {
		return trVal(false, "INVALID", "missing", nil), nil
	}
	if ft.Open {
		return trVal(true, "VALID", "", []map[string]any{ft.Ticket}), nil
	}
	return trVal(false, "INVALID", "state:"+ft.RawState, []map[string]any{ft.Ticket}), nil
}

func (a *linearApp) GetTickets(_ context.Context, params map[string]any) (sdk.TrackerValidation, error) {
	teams, _ := linearcore.EffectiveTeams(optsMap(params["options"]), a.baseTeams, a.baseDefault)
	rawRefs, ok := params["refs"].([]any)
	if !ok {
		return trVal(false, "INVALID", "", nil), nil
	}
	tickets := []map[string]any{}
	for _, rawRef := range rawRefs {
		key, errSt, _ := linearcore.ParseRef(rawRef, teams)
		if errSt != "" || key == "" {
			continue
		}
		ft, err := a.client.FetchTicket(key)
		if err != nil {
			if linearcore.IsNotFoundError(err) {
				continue
			}
			return trVal(false, "BLOCKED_INFRA", err.Error(), nil), nil
		}
		if ft != nil {
			tickets = append(tickets, ft.Ticket)
		}
	}
	anyOpen := slices.ContainsFunc(tickets, func(t map[string]any) bool {
		return linearcore.StrVal(t["state"]) == "open"
	})
	status := "INVALID"
	if anyOpen {
		status = "VALID"
	}
	return trVal(anyOpen, status, "", tickets), nil
}

func (a *linearApp) EnsurePlanTickets(_ context.Context, params map[string]any) (any, error) {
	rawPlan, ok := params["plan"].([]any)
	if !ok || len(rawPlan) == 0 {
		return nil, sdk.ErrInvalidParams("empty plan")
	}
	plan := make([]map[string]any, 0, len(rawPlan))
	for _, item := range rawPlan {
		if m, ok := item.(map[string]any); ok && m != nil {
			plan = append(plan, m)
		}
	}
	if len(plan) == 0 {
		return nil, sdk.ErrInvalidParams("empty plan")
	}
	_, defaultTeam := linearcore.EffectiveTeams(optsMap(params["options"]), a.baseTeams, a.baseDefault)
	res, err := a.client.EnsurePlanTickets(linearcore.StrVal(params["staging_branch"]), defaultTeam, plan)
	if err != nil {
		return nil, sdk.ErrBlockedInfra(err.Error())
	}
	return res, nil
}

func (a *linearApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	tool, args := linearcore.UnwrapTool(linearcore.StrVal(params["tool_name"]), params["args"])
	if tool == "save_issue" {
		return sdk.GuardAllowResult("ticket creation allowed"), nil
	}
	var toks []string
	if rawToks, ok := params["tokens"].([]any); ok {
		for _, tok := range rawToks {
			toks = append(toks, linearcore.StrVal(tok))
		}
	}
	ctx := linearcore.AsMap(params["context"])
	if roles, ok := ctx["active_roles"].(map[string]any); ok {
		if tr, ok := roles["tracker"].(map[string]any); ok {
			if en, ok := tr["enabled"].(bool); ok && !en {
				return sdk.GuardAllowResult("tracker role disabled"), nil
			}
		}
	}
	_, isMapArgs := args.(map[string]any)
	hasPosTok := slices.ContainsFunc(toks, func(t string) bool {
		s := strings.TrimSpace(t)
		return s != "" && !strings.HasPrefix(s, "-")
	})
	if !linearcore.MutatingFileTools[tool] || (!isMapArgs && !hasPosTok) {
		return sdk.GuardAllowResult(""), nil
	}
	if tkts, ok := ctx["tickets"].([]any); ok && len(tkts) > 0 {
		for _, item := range tkts {
			if m, ok := item.(map[string]any); ok && strings.EqualFold(linearcore.StrVal(m["state"]), "open") {
				return sdk.GuardAllowResult("open ticket in context"), nil
			}
		}
		return sdk.GuardDenyResult("no open issue in context"), nil
	}
	wsID, br := linearcore.StrVal(ctx["workspace_id"]), linearcore.StrVal(ctx["branch"])
	sd := linearcore.ResolveStateDir(a.env, ctx)
	cp := linearcore.GuardCachePath(sd, wsID, br)
	if linearcore.ReadGuardCache(sd, cp, wsID, br) {
		return sdk.GuardAllowResult("cached open issue"), nil
	}
	extOpts := optsMap(params["options"])
	if extOpts == nil {
		extOpts = optsMap(ctx["options"])
	}
	teams, _ := linearcore.EffectiveTeams(extOpts, a.baseTeams, a.baseDefault)
	var refs []map[string]string
	for _, cand := range []string{linearcore.StrVal(ctx["task_id"]), br} {
		if strings.TrimSpace(cand) == "" {
			continue
		}
		if found := linearcore.ExtractRefs(cand, teams); len(found) > 0 {
			refs = found
			break
		}
	}
	if len(refs) == 0 {
		return sdk.GuardDenyResult("no issue key in task_id or branch"), nil
	}
	key, errSt, errMsg := linearcore.ParseRef(refs[0]["key"], teams)
	if errSt != "" || key == "" {
		return sdk.GuardDenyResult(linearcore.FirstNonEmpty(errMsg, "invalid issue key")), nil
	}
	ft, err := a.client.FetchTicket(key)
	if err != nil {
		if linearcore.IsNotFoundError(err) {
			return sdk.GuardDenyResult("not found: " + err.Error()), nil
		}
		return sdk.GuardDenyResult("BLOCKED_INFRA: " + err.Error()), nil
	}
	if ft == nil {
		return sdk.GuardDenyResult(key + " not found"), nil
	}
	if !ft.Open {
		return sdk.GuardDenyResult(fmt.Sprintf("%s is %s", key, ft.RawState)), nil
	}
	linearcore.WriteGuardCache(sd, cp, map[string]any{
		"workspace_id": wsID,
		"branch":       br,
		"key":          ft.Ticket["key"],
		"state":        "open",
		"updated_at":   time.Now().UTC().Format(time.RFC3339),
	})
	return sdk.GuardAllowResult("open issue verified"), nil
}

func main() {
	app := newApp(nil)
	os.Exit(sdk.RunCLI(app, app.meta, os.Args[1:], os.Stdin, os.Stdout))
}
