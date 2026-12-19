// Package main implements the delivery-gate linear tracker and guard app.
package main

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hanzhad/delivery-gate-apps/apps/linear/linearcore"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func trRes(valid bool, status, state string, errVal any, tickets []map[string]any) map[string]any {
	if tickets == nil {
		tickets = []map[string]any{}
	}
	return map[string]any{
		"valid":   valid,
		"status":  status,
		"state":   state,
		"error":   errVal,
		"tickets": tickets,
	}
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

func newApp(client *linearcore.Client) *sdk.App {
	if client == nil {
		client = &linearcore.Client{}
	}
	app := sdk.NewApp(sdk.AppMeta{
		Name:         "linear",
		Version:      "0.3.0",
		Provides:     []string{"tracker", "guard"},
		Capabilities: []string{"plan_sync"},
	})
	baseTeams := map[string]bool{"*": true}
	baseDefault := ""

	app.OnInitialize = func(_ map[string]any) error {
		client.Env = maps.Clone(app.Env)
		baseTeams, baseDefault = linearcore.EffectiveTeams(optsMap(app.Config["options"]), nil, "")
		return nil
	}

	app.Register("tracker.health", func(params map[string]any) (any, error) {
		teams, _ := linearcore.EffectiveTeams(optsMap(params["options"]), baseTeams, baseDefault)
		data, err := client.GQL("query{viewer{id}organization{id}teams{nodes{id key}}}", nil)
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
	})

	app.Register("tracker.extract_refs", func(params map[string]any) (any, error) {
		teams, _ := linearcore.EffectiveTeams(optsMap(params["options"]), baseTeams, baseDefault)
		return map[string]any{
			"refs": linearcore.ExtractRefs(linearcore.StrVal(params["text"]), teams),
		}, nil
	})

	app.Register("tracker.validate_open", func(params map[string]any) (any, error) {
		teams, _ := linearcore.EffectiveTeams(optsMap(params["options"]), baseTeams, baseDefault)
		rawRef := params["ref"]
		if rawRef == nil {
			rawRef = params["key"]
		}
		key, errSt, errMsg := linearcore.ParseRef(rawRef, teams)
		if errSt != "" || key == "" {
			return trRes(false, "INVALID", linearcore.FirstNonEmpty(errSt, "invalid"), linearcore.FirstNonEmpty(errMsg, "invalid issue key"), nil), nil
		}
		ft, err := client.FetchTicket(key)
		if err != nil {
			if linearcore.IsNotFoundError(err) {
				return trRes(false, "INVALID", "not_found", err.Error(), nil), nil
			}
			return trRes(false, "BLOCKED_INFRA", "error", err.Error(), nil), nil
		}
		if ft == nil {
			return trRes(false, "INVALID", "not_found", "missing", nil), nil
		}
		if ft.Open {
			return trRes(true, "VALID", ft.RawState, nil, []map[string]any{ft.Ticket}), nil
		}
		return trRes(false, "INVALID", ft.RawState, "state:"+ft.RawState, []map[string]any{ft.Ticket}), nil
	})

	app.Register("tracker.get_tickets", func(params map[string]any) (any, error) {
		teams, _ := linearcore.EffectiveTeams(optsMap(params["options"]), baseTeams, baseDefault)
		rawRefs, ok := params["refs"].([]any)
		if !ok {
			return map[string]any{"valid": false, "status": "INVALID", "tickets": []map[string]any{}}, nil
		}
		tickets := []map[string]any{}
		for _, rawRef := range rawRefs {
			key, errSt, _ := linearcore.ParseRef(rawRef, teams)
			if errSt != "" || key == "" {
				continue
			}
			ft, err := client.FetchTicket(key)
			if err != nil {
				if linearcore.IsNotFoundError(err) {
					continue
				}
				return trRes(false, "BLOCKED_INFRA", "error", err.Error(), nil), nil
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
		return map[string]any{"valid": anyOpen, "status": status, "tickets": tickets}, nil
	})

	app.Register("tracker.ensure_plan_tickets", func(params map[string]any) (any, error) {
		rawPlan, ok := params["plan"].([]any)
		if !ok || len(rawPlan) == 0 {
			return nil, sdk.InvalidParamsError("empty plan", nil)
		}
		plan := make([]map[string]any, 0, len(rawPlan))
		for _, item := range rawPlan {
			if m, ok := item.(map[string]any); ok && m != nil {
				plan = append(plan, m)
			}
		}
		if len(plan) == 0 {
			return nil, sdk.InvalidParamsError("empty plan", nil)
		}
		_, defaultTeam := linearcore.EffectiveTeams(optsMap(params["options"]), baseTeams, baseDefault)
		res, err := client.EnsurePlanTickets(linearcore.StrVal(params["staging_branch"]), defaultTeam, plan)
		if err != nil {
			return nil, sdk.BlockedInfraError(err.Error(), nil)
		}
		return res, nil
	})

	app.Register("guard.eval", func(params map[string]any) (any, error) {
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
		sd := linearcore.ResolveStateDir(app.Env, ctx)
		cp := linearcore.GuardCachePath(sd, wsID, br)
		if linearcore.ReadGuardCache(sd, cp, wsID, br) {
			return sdk.GuardAllowResult("cached open issue"), nil
		}
		extOpts := optsMap(params["options"])
		if extOpts == nil {
			extOpts = optsMap(ctx["options"])
		}
		teams, _ := linearcore.EffectiveTeams(extOpts, baseTeams, baseDefault)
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
		ft, err := client.FetchTicket(key)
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
	})

	return app
}

func main() {
	os.Exit(sdk.RunCLI(newApp(nil), os.Args[1:], os.Stdin, os.Stdout))
}
