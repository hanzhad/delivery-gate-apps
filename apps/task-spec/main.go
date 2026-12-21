// Package main implements the delivery-gate task-spec reviewer and guard app.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	defaultRequiredSections = []string{"problem", "boundaries", "acceptance_criteria"}

	canonicalSynonyms = map[string][]string{
		"problem":             {"problem", "goal", "problem statement", "проблема", "назначение"},
		"boundaries":          {"boundaries", "non goals", "ограничения"},
		"acceptance_criteria": {"acceptance criteria", "критерии приемки", "критерии приёмки"},
	}

	inheritableSections = map[string]bool{
		"problem":    true,
		"boundaries": true,
	}

	placeholders = map[string]bool{
		"tbd": true, "todo": true, "n/a": true, "tba": true,
		"fixme": true, "...": true, "\u2026": true,
	}

	mutatingFileTools = map[string]bool{
		"slot_edit": true, "slot_write": true, "slot_put": true,
		"write_file": true, "edit_file": true, "write_to_file": true,
		"replace_file_content": true, "multi_replace_file_content": true,
		"delete_file": true, "move_file": true, "create_file": true,
		"notebook_edit": true,
	}

	pathArgKeys = []string{
		"TargetFile", "target_file", "AbsolutePath", "Path", "path",
		"file_path", "target_path", "destination", "dest", "source", "src",
		"notebook_path", "remote_path",
	}

	normSepRe     = regexp.MustCompile(`[\s_-]+`)
	punctOnlyRe   = regexp.MustCompile("^[.\u2026\\-_*~]+$")
	htmlCommentRe = regexp.MustCompile(`(?s)<!--.*?-->`)
	atxRe         = regexp.MustCompile(`^\s{0,3}#{1,6}\s+(.+?)\s*#*\s*$`)
	boldRe        = regexp.MustCompile(`^\s*\*\*([^*]+?)\*\*\s*:?\s*$`)
	colonRe       = regexp.MustCompile("^\\s*([^#*`>\\-+][^:\\n]{0,80}?):\\s*$")
	listItemRe    = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+(?:\[[ xX]\](?:\s+|$))?(.*)$`)

	knownToolsSorted = buildKnownToolsSorted()
)

func buildKnownToolsSorted() []string {
	out := make([]string, 0, len(mutatingFileTools)+2)
	for k := range mutatingFileTools {
		out = append(out, k)
	}
	out = append(out, "swarm", "invoke_subagent")
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func stringifyValue(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func firstNonEmptyStr(vals ...any) string {
	for _, v := range vals {
		if s := stringifyValue(v); s != "" {
			return s
		}
	}
	return ""
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	norm = strings.TrimSuffix(norm, "\n")
	if norm == "" {
		return nil
	}
	return strings.Split(norm, "\n")
}

func normHeading(raw string) string {
	s := strings.ToLower(strings.TrimSpace(strings.TrimRight(strings.TrimSpace(raw), ":")))
	return strings.TrimSpace(normSepRe.ReplaceAllString(s, " "))
}

func canonID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(strings.TrimRight(strings.TrimSpace(raw), ":")))
	return strings.Trim(normSepRe.ReplaceAllString(s, "_"), "_")
}

func stripFencedBlocks(text string) string {
	lines := splitLines(text)
	out := make([]string, 0, len(lines))
	inFence, fenceLen := false, 0
	for _, line := range lines {
		stripped := strings.TrimLeftFunc(line, unicode.IsSpace)
		if strings.HasPrefix(stripped, "```") {
			ticks := len(stripped) - len(strings.TrimLeft(stripped, "`"))
			rest := strings.TrimSpace(stripped[ticks:])
			if !inFence {
				inFence, fenceLen = true, ticks
				continue
			}
			if ticks >= fenceLen && rest == "" {
				inFence, fenceLen = false, 0
				continue
			}
		}
		if !inFence {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func isPlaceholder(text string) bool {
	s := strings.ToLower(strings.TrimSpace(text))
	if s == "" || placeholders[s] || placeholders[strings.TrimRight(s, ".:!")] {
		return true
	}
	return punctOnlyRe.MatchString(s)
}

func parseSections(text string, extraColonHeadings map[string]bool) map[string][]string {
	if text == "" {
		return map[string][]string{}
	}
	cleaned := htmlCommentRe.ReplaceAllString(stripFencedBlocks(text), "")
	sections := map[string][]string{}
	current := ""
	hasCurrent := false
	for _, line := range splitLines(cleaned) {
		matched := ""
		if m := atxRe.FindStringSubmatch(line); m != nil {
			matched = normHeading(m[1])
		} else if m := boldRe.FindStringSubmatch(line); m != nil {
			matched = normHeading(m[1])
		} else if !listItemRe.MatchString(line) {
			if m := colonRe.FindStringSubmatch(line); m != nil {
				cand := normHeading(m[1])
				if extraColonHeadings[cand] {
					matched = cand
				}
			}
		}
		if matched != "" {
			current = matched
			hasCurrent = true
			if _, exists := sections[current]; !exists {
				sections[current] = []string{}
			}
		} else if hasCurrent {
			sections[current] = append(sections[current], line)
		}
	}
	return sections
}

func sectionHasValidContent(reqID string, lines []string) bool {
	if reqID == "acceptance_criteria" {
		for _, ln := range lines {
			if m := listItemRe.FindStringSubmatch(ln); m != nil && !isPlaceholder(m[1]) {
				return true
			}
		}
		return false
	}
	for _, ln := range lines {
		if m := listItemRe.FindStringSubmatch(ln); m != nil {
			if !isPlaceholder(m[1]) {
				return true
			}
		} else if !isPlaceholder(ln) {
			return true
		}
	}
	return false
}

func knownColonHeadings(requiredSections []string) map[string]bool {
	known := map[string]bool{}
	for _, syns := range canonicalSynonyms {
		for _, syn := range syns {
			known[syn] = true
		}
	}
	for _, req := range requiredSections {
		if norm := normHeading(req); norm != "" {
			known[norm] = true
		}
	}
	return known
}

func satisfiesSection(req string, sections map[string][]string) bool {
	reqID := canonID(req)
	candidates, ok := canonicalSynonyms[reqID]
	if !ok {
		candidates = []string{normHeading(req)}
	}
	for _, key := range candidates {
		if lines, exists := sections[key]; exists && sectionHasValidContent(reqID, lines) {
			return true
		}
	}
	return false
}

func missingSectionsInText(text string, requiredSections []string) []string {
	sections := parseSections(text, knownColonHeadings(requiredSections))
	var missing []string
	for _, req := range requiredSections {
		if !satisfiesSection(req, sections) {
			missing = append(missing, req)
		}
	}
	return missing
}

func missingSectionsForTicket(ticket map[string]any, requiredSections []string, inheritFromEpic bool) []string {
	known := knownColonHeadings(requiredSections)
	ticketSecs := parseSections(stringifyValue(ticket["body"]), known)
	var parentSecs map[string][]string
	if inheritFromEpic {
		if parent, ok := ticket["parent"].(map[string]any); ok && parent != nil {
			if parentBody := stringifyValue(parent["body"]); parentBody != "" {
				parentSecs = parseSections(parentBody, known)
			}
		}
	}
	var missing []string
	for _, req := range requiredSections {
		if satisfiesSection(req, ticketSecs) {
			continue
		}
		if inheritFromEpic && len(parentSecs) > 0 && inheritableSections[canonID(req)] && satisfiesSection(req, parentSecs) {
			continue
		}
		missing = append(missing, req)
	}
	return missing
}

func lastToolSegment(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.LastIndex(s, ":"); idx >= 0 {
		s = s[idx+1:]
	}
	if idx := strings.LastIndex(s, "__"); idx >= 0 {
		s = s[idx+2:]
	}
	return s
}

func unwrapToolCall(toolName string, args any) (string, any) {
	tn := lastToolSegment(toolName)
	curArgs := args
	if tn == "call_mcp_tool" {
		if m, ok := curArgs.(map[string]any); ok && m != nil {
			if inner := strings.TrimSpace(firstNonEmptyStr(m["ToolName"], m["tool_name"], m["name"])); inner != "" {
				tn = lastToolSegment(inner)
			}
			ra, exists := m["Arguments"]
			if !exists {
				ra = m["arguments"]
			}
			if s, ok := ra.(string); ok {
				var parsed any
				if json.Unmarshal([]byte(s), &parsed) == nil {
					ra = parsed
				} else {
					ra = map[string]any{}
				}
			}
			curArgs = ra
		}
	}
	if strings.HasPrefix(tn, "mcp_") {
		matched := false
		for _, known := range knownToolsSorted {
			if strings.HasSuffix(tn, "_"+known) {
				tn = known
				matched = true
				break
			}
		}
		if !matched {
			if parts := strings.SplitN(tn, "_", 3); len(parts) == 3 && parts[2] != "" {
				tn = parts[2]
			}
		}
	}
	return tn, curArgs
}

func extractFilePaths(tokens []string, args any) []string {
	if m, ok := args.(map[string]any); ok && m != nil {
		var out []string
		for _, k := range pathArgKeys {
			if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		if rawPaths, ok := m["paths"].([]any); ok {
			for _, item := range rawPaths {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					out = append(out, strings.TrimSpace(s))
				}
			}
		}
		return out
	}
	var out []string
	for _, tok := range tokens {
		if t := strings.TrimSpace(tok); t != "" && !strings.HasPrefix(t, "-") {
			out = append(out, t)
		}
	}
	return out
}

func boolOpt(opts map[string]any, key string) bool {
	v, exists := opts[key]
	if !exists || v == nil {
		return true
	}
	switch b := v.(type) {
	case bool:
		return b
	case float64:
		return b != 0
	case int:
		return b != 0
	case string:
		return b != ""
	default:
		return true
	}
}

func resolveOptions(defaultOpts, ctxMap, params map[string]any) ([]string, bool, bool, bool) {
	opts := map[string]any{}
	maps.Copy(opts, defaultOpts)
	maps.Copy(opts, asMap(ctxMap["options"]))
	maps.Copy(opts, asMap(params["options"]))

	reqSecs := defaultRequiredSections
	if rawReq, ok := opts["required_sections"].([]any); ok && len(rawReq) > 0 {
		cleaned := make([]string, 0, len(rawReq))
		for _, item := range rawReq {
			if s := strings.TrimSpace(stringifyValue(item)); s != "" {
				cleaned = append(cleaned, s)
			}
		}
		if len(cleaned) > 0 {
			reqSecs = cleaned
		}
	}
	return reqSecs, boolOpt(opts, "inherit_from_epic"), boolOpt(opts, "enforce_boardless_subagents"), boolOpt(opts, "require_pr_spec_when_boardless")
}

func isOpenTicket(ticket map[string]any) bool {
	state := strings.TrimSpace(stringifyValue(ticket["state"]))
	if state == "" {
		state = "open"
	}
	return strings.ToLower(state) != "closed"
}

func boardContext(ctxMap map[string]any) (bool, []map[string]any) {
	roles := asMap(ctxMap["active_roles"])
	trackerCfg := asMap(roles["tracker"])
	trackerOn, _ := trackerCfg["enabled"].(bool)
	var tickets []map[string]any
	if rawTickets, ok := ctxMap["tickets"].([]any); ok {
		for _, item := range rawTickets {
			if m, ok := item.(map[string]any); ok && m != nil {
				tickets = append(tickets, m)
			}
		}
	}
	return trackerOn || len(tickets) > 0, tickets
}

func healthPayload() map[string]any {
	return map[string]any{
		"task_spec": map[string]any{
			"registered": true,
			"enabled":    true,
		},
	}
}

func findingsResult(reason, headSHA string, h map[string]any) map[string]any {
	commits := []string{}
	if headSHA != "" {
		commits = []string{headSHA}
	}
	return map[string]any{
		"status":          "FINDINGS",
		"reason":          reason,
		"finding_commits": commits,
		"health":          h,
	}
}

func cleanResult(reason string, h map[string]any) map[string]any {
	return map[string]any{
		"status":          "CLEAN",
		"reason":          reason,
		"finding_commits": []string{},
		"health":          h,
	}
}

var (
	_ sdk.Reviewer    = (*taskSpecApp)(nil)
	_ sdk.Guard       = (*taskSpecApp)(nil)
	_ sdk.Initializer = (*taskSpecApp)(nil)
)

type taskSpecApp struct {
	initFn  func(context.Context, map[string]any) error
	evalFn  func(context.Context, map[string]any) (any, error)
	guardFn func(context.Context, map[string]any) (sdk.GuardResult, error)
}

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "task-spec", Version: "0.1.0", CountsTowardBreaker: false}
}
func appServeOpts(a *taskSpecApp) []sdk.ServeOption {
	return []sdk.ServeOption{
		sdk.WithExtraHandler("reviewer.evaluate", a.evalFn),
		sdk.WithExtraHandler("reviewer.format_rollup_bypass_marker", func(_ context.Context, _ map[string]any) (any, error) {
			return map[string]any{"marker": nil}, nil
		}),
	}
}
func (a *taskSpecApp) Initialize(ctx context.Context, p map[string]any) error {
	return a.initFn(ctx, p)
}
func (a *taskSpecApp) Health(_ context.Context, _ map[string]any) (map[string]any, error) {
	return healthPayload(), nil
}
func (a *taskSpecApp) Evaluate(ctx context.Context, p map[string]any) (sdk.ReviewerVerdict, error) {
	raw, err := a.evalFn(ctx, p)
	if err != nil {
		return sdk.ReviewerVerdict{}, err
	}
	m := asMap(raw)
	return sdk.ReviewerVerdict{Status: stringifyValue(m["status"]), Reason: stringifyValue(m["reason"]), Details: m}, nil
}
func (a *taskSpecApp) Eval(ctx context.Context, p map[string]any) (sdk.GuardResult, error) {
	return a.guardFn(ctx, p)
}

func newApp() *taskSpecApp {
	app := &taskSpecApp{}
	defaultOpts := map[string]any{}

	app.initFn = func(_ context.Context, params map[string]any) error {
		defaultOpts = map[string]any{}
		maps.Copy(defaultOpts, asMap(asMap(params["config"])["options"]))
		return nil
	}

	app.evalFn = func(_ context.Context, params map[string]any) (any, error) {
		pr, ok := params["pr"].(map[string]any)
		if !ok || pr == nil {
			return nil, sdk.ErrInvalidParams("missing pr")
		}
		ctxMap := asMap(params["context"])
		h := healthPayload()
		headSHA := firstNonEmptyStr(ctxMap["head_sha"], pr["head_sha"])
		reqSecs, inherit, _, requirePR := resolveOptions(defaultOpts, ctxMap, params)
		boardMode, tickets := boardContext(ctxMap)

		if boardMode {
			var openTickets []map[string]any
			for _, t := range tickets {
				if isOpenTicket(t) {
					openTickets = append(openTickets, t)
				}
			}
			if len(openTickets) == 0 {
				return findingsResult("No open ticket with valid task specification found.", headSHA, h), nil
			}
			failures := make([]string, 0, len(openTickets))
			for _, t := range openTickets {
				missing := missingSectionsForTicket(t, reqSecs, inherit)
				if len(missing) == 0 {
					return cleanResult("ok", h), nil
				}
				key := firstNonEmptyStr(t["key"], "ticket")
				failures = append(failures, fmt.Sprintf("%s: %s", key, strings.Join(missing, ", ")))
			}
			return findingsResult(fmt.Sprintf("Missing required ticket spec sections (%s).", strings.Join(failures, "; ")), headSHA, h), nil
		}

		if !requirePR {
			return cleanResult("boardless PR spec check disabled", h), nil
		}
		if missingPR := missingSectionsInText(stringifyValue(pr["body"]), reqSecs); len(missingPR) > 0 {
			return findingsResult(fmt.Sprintf("PR body missing required spec sections: %s.", strings.Join(missingPR, ", ")), headSHA, h), nil
		}
		return cleanResult("ok", h), nil
	}

	app.guardFn = func(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
		ctxMap := asMap(params["context"])
		reqSecs, inherit, enforceSub, _ := resolveOptions(defaultOpts, ctxMap, params)
		toolName, args := unwrapToolCall(stringifyValue(params["tool_name"]), params["args"])
		var tokens []string
		if rawToks, ok := params["tokens"].([]any); ok {
			for _, tok := range rawToks {
				tokens = append(tokens, stringifyValue(tok))
			}
		}
		boardMode, tickets := boardContext(ctxMap)

		if boardMode {
			if !mutatingFileTools[toolName] || len(extractFilePaths(tokens, args)) == 0 {
				return sdk.GuardAllowResult(""), nil
			}
			var openTickets []map[string]any
			for _, t := range tickets {
				if isOpenTicket(t) {
					openTickets = append(openTickets, t)
				}
			}
			if len(openTickets) == 0 {
				return sdk.GuardDenyResult("Board mode requires at least one open ticket with valid task-spec sections."), nil
			}
			failures := make([]string, 0, len(openTickets))
			for _, t := range openTickets {
				missing := missingSectionsForTicket(t, reqSecs, inherit)
				if len(missing) == 0 {
					return sdk.GuardAllowResult("valid open ticket spec"), nil
				}
				key := firstNonEmptyStr(t["key"], "ticket")
				failures = append(failures, fmt.Sprintf("%s: %s", key, strings.Join(missing, ", ")))
			}
			return sdk.GuardDenyResult(fmt.Sprintf("Open ticket missing required spec sections (%s).", strings.Join(failures, "; "))), nil
		}

		if !enforceSub {
			return sdk.GuardAllowResult("boardless subagent enforcement disabled"), nil
		}

		if toolName == "invoke_subagent" {
			if argsMap, ok := args.(map[string]any); ok && argsMap != nil {
				rawPrompt := argsMap["Prompt"]
				if rawPrompt == nil {
					rawPrompt = argsMap["prompt"]
				}
				if missing := missingSectionsInText(stringifyValue(rawPrompt), reqSecs); len(missing) > 0 {
					return sdk.GuardDenyResult(fmt.Sprintf("Subagent prompt missing required spec sections: %s.", strings.Join(missing, ", "))), nil
				}
				return sdk.GuardAllowResult("valid subagent spec"), nil
			}
		}

		if toolName == "swarm" {
			if argsMap, ok := args.(map[string]any); ok && argsMap != nil {
				action := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(argsMap["action"], argsMap["Action"])))
				if action != "add" {
					return sdk.GuardAllowResult(""), nil
				}
				rawBrief := argsMap["brief"]
				if rawBrief == nil {
					rawBrief = argsMap["Brief"]
				}
				if missing := missingSectionsInText(stringifyValue(rawBrief), reqSecs); len(missing) > 0 {
					return sdk.GuardDenyResult(fmt.Sprintf("Task brief missing required spec sections: %s.", strings.Join(missing, ", "))), nil
				}
				return sdk.GuardAllowResult("valid task brief spec"), nil
			}
		}

		return sdk.GuardAllowResult(""), nil
	}

	return app
}

func main() {
	a := newApp()
	os.Exit(sdk.RunCLI(a, appMeta(), os.Args[1:], os.Stdin, os.Stdout, appServeOpts(a)...))
}
