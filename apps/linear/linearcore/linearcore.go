// Package linearcore provides stdlib Linear GraphQL, ref parsing, plan sync, and guard cache logic.
package linearcore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// LinearGraphQLURL is the default Linear GraphQL endpoint.
	LinearGraphQLURL = "https://api.linear.app/graphql"
	issueGQL         = "query($id:String!){issue(id:$id){id identifier title description state{name type} parent{identifier title description state{name type}}}}"
	childrenPageGQL  = "query($id:String!,$after:String){issue(id:$id){children(after:$after){nodes{id identifier title description state{type} relations{nodes{type relatedIssue{id identifier}}} inverseRelations{nodes{type issue{id identifier}}}} pageInfo{hasNextPage endCursor}}}}"
	planSearchGQL    = "query($q:String!){issues(filter:{title:{contains:$q}}){nodes{id identifier title description state{type} team{id} children{nodes{id identifier title description state{type} relations{nodes{type relatedIssue{id identifier}}} inverseRelations{nodes{type issue{id identifier}}}} pageInfo{hasNextPage endCursor}}} pageInfo{hasNextPage endCursor}}}"
)

var (
	ignoredKeyPrefixes = map[string]bool{
		"UTF": true, "SHA": true, "ISO": true, "UCS": true, "MD": true, "AES": true, "RSA": true,
		"CRC": true, "BLAKE": true, "FIPS": true, "IEEE": true, "ECMA": true, "ASN": true, "TLS": true,
	}
	ignoredBranchPfxRe = regexp.MustCompile(`^(?:SHA|UTF|ISO|CRC|MD|AES|RSA)\d*$`)
	strictKeyRe        = regexp.MustCompile(`\b([A-Z][A-Z0-9]+-\d+)\b`)
	strictKeyFullRe    = regexp.MustCompile(`^[A-Z][A-Z0-9]+-\d+$`)
	branchKeyRe        = regexp.MustCompile(`\b([A-Za-z][A-Za-z0-9]+-\d+)\b`)
	checklistLineRe    = regexp.MustCompile(`^- \[( |x|X)\]\s+([^\s:]+):\s*(.*)$`)

	// MutatingFileTools lists file-mutating tools gated by the Linear guard.
	MutatingFileTools = map[string]bool{
		"slot_edit": true, "slot_write": true, "slot_put": true, "write_file": true, "edit_file": true,
		"write_to_file": true, "replace_file_content": true, "multi_replace_file_content": true,
		"delete_file": true, "move_file": true, "create_file": true, "notebook_edit": true,
	}
	knownToolsSorted = []string{
		"multi_replace_file_content", "replace_file_content", "write_to_file", "notebook_edit",
		"create_file", "delete_file", "save_issue", "slot_write", "write_file",
		"edit_file", "move_file", "slot_edit", "slot_put",
	}
)

// InfraError indicates a Linear infrastructure, auth, network, or HTTP failure.
type InfraError struct{ Msg string }

func (e *InfraError) Error() string { return e.Msg }

// NotFoundError indicates that Linear reported a missing entity.
type NotFoundError struct{ Msg string }

func (e *NotFoundError) Error() string { return e.Msg }

// IsInfraError reports whether err is an InfraError.
func IsInfraError(err error) bool { var t *InfraError; return errors.As(err, &t) }

// IsNotFoundError reports whether err is a NotFoundError.
func IsNotFoundError(err error) bool { var t *NotFoundError; return errors.As(err, &t) }

// Transport executes a Linear GraphQL query and returns the decoded response envelope.
type Transport func(query string, variables map[string]any) (map[string]any, error)

// Client communicates with the Linear GraphQL API or an injected Transport.
type Client struct {
	Endpoint   string
	HTTPClient *http.Client
	Transport  Transport
	Env        map[string]string
}

// FetchedTicket holds normalized state and metadata for a Linear issue.
type FetchedTicket struct {
	Open     bool
	RawState string
	Ticket   map[string]any
}

// AsMap returns v as a non-nil map or an empty map.
func AsMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

// StrVal converts v to a string, returning "" for nil.
func StrVal(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// FirstNonEmpty returns the first non-empty string among vals.
func FirstNonEmpty(vals ...string) string {
	for _, s := range vals {
		if s != "" {
			return s
		}
	}
	return ""
}

// NodesOf extracts a slice of map nodes from data[key]["nodes"].
func NodesOf(data map[string]any, key string) []map[string]any {
	raw, _ := AsMap(data[key])["nodes"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok && m != nil {
			out = append(out, m)
		}
	}
	return out
}

// EffectiveTeams resolves allowed team prefixes and the default team key.
func EffectiveTeams(opts map[string]any, baseTeams map[string]bool, baseDefault string) (map[string]bool, string) {
	teams := map[string]bool{}
	if rawTeams, ok := AsMap(opts)["teams"].([]any); ok {
		for _, item := range rawTeams {
			if s := strings.TrimSpace(StrVal(item)); s != "" {
				teams[strings.ToUpper(s)] = true
			}
		}
	} else {
		maps.Copy(teams, baseTeams)
	}
	if len(teams) == 0 {
		teams["*"] = true
	}
	defTeam := FirstNonEmpty(strings.TrimSpace(StrVal(AsMap(opts)["default_team"])), strings.TrimSpace(baseDefault))
	if defTeam == "" {
		var keys []string
		for k := range teams {
			if k != "*" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			defTeam = keys[0]
		}
	}
	return teams, strings.ToUpper(defTeam)
}

// ExtractRefs extracts Linear issue references from prose and branch names.
func ExtractRefs(text string, teams map[string]bool) []map[string]string {
	type entry struct{ key, raw string }
	seen := map[string]bool{}
	var ordered []entry
	add := func(k, raw string) {
		if !seen[k] {
			seen[k], ordered = true, append(ordered, entry{k, raw})
		}
	}
	for _, m := range strictKeyRe.FindAllStringSubmatch(text, -1) {
		add(m[1], m[1])
	}
	parts := []string{text}
	if strings.Contains(strings.TrimSpace(text), " ") {
		parts = nil
		for _, tok := range strings.Fields(text) {
			if strings.Contains(tok, "/") {
				parts = append(parts, tok)
			}
		}
	}
	for _, part := range parts {
		for _, m := range branchKeyRe.FindAllStringSubmatch(part, -1) {
			add(strings.ToUpper(m[1]), m[1])
		}
	}
	refs := []map[string]string{}
	for _, it := range ordered {
		pfx := strings.SplitN(it.key, "-", 2)[0]
		if teams[pfx] || (teams["*"] && !ignoredKeyPrefixes[pfx] && !ignoredBranchPfxRe.MatchString(pfx)) {
			refs = append(refs, map[string]string{"tracker_kind": "linear", "key": it.key, "raw": it.raw})
		}
	}
	return refs
}

// ParseRef validates a Linear issue key and checks team scope.
func ParseRef(rawRef any, teams map[string]bool) (string, string, string) {
	key := strings.TrimSpace(StrVal(rawRef))
	if m, ok := rawRef.(map[string]any); ok && m != nil {
		key = strings.TrimSpace(StrVal(m["key"]))
	}
	if !strictKeyFullRe.MatchString(key) {
		return "", "invalid", "invalid issue key"
	}
	if pfx := strings.SplitN(key, "-", 2)[0]; !teams["*"] && !teams[pfx] {
		return "", "out_of_scope", fmt.Sprintf("team %s not in allowed teams", pfx)
	}
	return key, "", ""
}

// NormState normalizes a Linear workflow state object to open/closed/unknown.
func NormState(stateObj any) (bool, string, string) {
	st := AsMap(stateObj)
	stType, stName := strings.ToLower(StrVal(st["type"])), StrVal(st["name"])
	closed := stType == "completed" || stType == "canceled"
	norm := "unknown"
	if closed {
		norm = "closed"
	} else if stType != "" {
		norm = "open"
	}
	return !closed, norm, FirstNonEmpty(stName, stType)
}

// GQL executes a Linear GraphQL request and returns the data object.
func (c *Client) GQL(query string, variables map[string]any) (map[string]any, error) {
	if variables == nil {
		variables = map[string]any{}
	}
	if c.Transport != nil {
		resp, err := c.Transport(query, variables)
		if err != nil {
			return nil, err
		}
		return AsMap(resp["data"]), nil
	}
	apiKey := FirstNonEmpty(strings.TrimSpace(c.Env["LINEAR_API_KEY"]), strings.TrimSpace(os.Getenv("LINEAR_API_KEY")))
	if apiKey == "" {
		return nil, &InfraError{Msg: "missing LINEAR_API_KEY"}
	}
	payload, _ := json.Marshal(map[string]any{"query": query, "variables": variables})
	req, err := http.NewRequest(http.MethodPost, FirstNonEmpty(c.Endpoint, LinearGraphQLURL), bytes.NewReader(payload))
	if err != nil {
		return nil, &InfraError{Msg: err.Error()}
	}
	req.Header.Set("Authorization", apiKey)
	req.Header.Set("Content-Type", "application/json")
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, &InfraError{Msg: err.Error()}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &InfraError{Msg: err.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &InfraError{Msg: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, http.StatusText(resp.StatusCode))}
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, &InfraError{Msg: fmt.Sprintf("invalid Linear JSON: %v", err)}
	}
	if errs, ok := decoded["errors"].([]any); ok && len(errs) > 0 {
		msg := FirstNonEmpty(StrVal(AsMap(errs[0])["message"]), fmt.Sprint(errs))
		if strings.Contains(strings.ToLower(msg), "not found") {
			return nil, &NotFoundError{Msg: msg}
		}
		return nil, &InfraError{Msg: msg}
	}
	return AsMap(decoded["data"]), nil
}

// FetchTicket retrieves and normalizes a Linear issue and its parent epic.
func (c *Client) FetchTicket(key string) (*FetchedTicket, error) {
	data, err := c.GQL(issueGQL, map[string]any{"id": key})
	if err != nil {
		return nil, err
	}
	issue, ok := data["issue"].(map[string]any)
	if !ok || issue == nil {
		return nil, nil
	}
	isOpen, normSt, rawSt := NormState(issue["state"])
	var parent any
	if rp, ok := issue["parent"].(map[string]any); ok && rp != nil {
		_, pNorm, _ := NormState(rp["state"])
		parent = map[string]any{"key": StrVal(rp["identifier"]), "title": StrVal(rp["title"]), "body": StrVal(rp["description"]), "state": pNorm}
	}
	return &FetchedTicket{
		Open: isOpen, RawState: rawSt,
		Ticket: map[string]any{"key": FirstNonEmpty(StrVal(issue["identifier"]), key), "title": StrVal(issue["title"]), "body": StrVal(issue["description"]), "state": normSt, "parent": parent},
	}, nil
}

// TrackerHit checks whether an issue field contains the marker or legacy required lines.
func TrackerHit(issue map[string]any, field, marker string, required []string, par bool) bool {
	lines, hasPfx := map[string]bool{}, false
	for _, ln := range strings.Split(strings.ReplaceAll(StrVal(issue[field]), "\r\n", "\n"), "\n") {
		s := strings.TrimSpace(ln)
		lines[s] = true
		if strings.HasPrefix(s, "<!-- ") || (par && strings.HasPrefix(s, "Part of ")) {
			hasPfx = true
		}
	}
	if lines[marker] {
		return true
	}
	if hasPfx {
		return false
	}
	for _, req := range required {
		if !lines[req] {
			return false
		}
	}
	return true
}

// MergeChecklistDescription updates checklist lines while preserving prose and checked boxes.
func MergeChecklistDescription(existingDesc, pm, sb, pid string, plan []map[string]any) string {
	checked, keep := map[string]bool{}, []string{pm, sb}
	if strings.TrimSpace(existingDesc) != "" {
		keep = nil
		for _, line := range strings.Split(strings.TrimSuffix(strings.ReplaceAll(existingDesc, "\r\n", "\n"), "\n"), "\n") {
			if m := checklistLineRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				if strings.ToLower(m[1]) == "x" {
					checked[m[2]] = true
				}
			} else {
				keep = append(keep, line)
			}
		}
	}
	out := append(make([]string, 0, len(keep)+len(plan)), keep...)
	for _, t := range plan {
		tid, box := StrVal(t["task_id"]), " "
		if checked[tid] {
			box = "x"
		}
		out = append(out, fmt.Sprintf("- [%s] %s: %s (Part of %s)", box, tid, StrVal(t["title"]), pid))
	}
	return strings.Join(out, "\n")
}

// CollectChildren paginates all non-canceled child issues of a parent ticket.
func (c *Client) CollectChildren(parent map[string]any, parentUUID string) ([]map[string]any, error) {
	conn := AsMap(parent["children"])
	nodes := NodesOf(map[string]any{"children": conn}, "children")
	for {
		pi := AsMap(conn["pageInfo"])
		hasNext, _ := pi["hasNextPage"].(bool)
		cursor := StrVal(pi["endCursor"])
		if !hasNext || cursor == "" {
			break
		}
		page, err := c.GQL(childrenPageGQL, map[string]any{"id": parentUUID, "after": cursor})
		if err != nil {
			return nil, err
		}
		conn = AsMap(AsMap(page["issue"])["children"])
		pageNodes := NodesOf(map[string]any{"children": conn}, "children")
		if len(pageNodes) == 0 {
			break
		}
		nodes = append(nodes, pageNodes...)
	}
	var active []map[string]any
	for _, n := range nodes {
		if !strings.EqualFold(StrVal(AsMap(n["state"])["type"]), "canceled") {
			active = append(active, n)
		}
	}
	return active, nil
}

func (c *Client) createIssue(fields map[string]any) (map[string]any, error) {
	res, err := c.GQL("mutation($i:IssueCreateInput!){issueCreate(input:$i){issue{id identifier}}}", map[string]any{"i": fields})
	if err != nil {
		return nil, err
	}
	return AsMap(AsMap(res["issueCreate"])["issue"]), nil
}

// EnsurePlanTickets creates or synchronizes staging plan tickets in checklist or sub_issues mode.
func (c *Client) EnsurePlanTickets(stagingBranch, defaultTeam string, plan []map[string]any) (map[string]any, error) {
	pm := fmt.Sprintf("<!-- plan:%s -->", stagingBranch)
	issuesRes, err := c.GQL(planSearchGQL, map[string]any{"q": stagingBranch})
	if err != nil {
		return nil, err
	}
	var parent map[string]any
	for _, n := range NodesOf(issuesRes, "issues") {
		if !strings.EqualFold(StrVal(AsMap(n["state"])["type"]), "canceled") && TrackerHit(n, "description", pm, []string{stagingBranch}, true) {
			parent = n
			break
		}
	}
	teamID := StrVal(AsMap(AsMap(parent)["team"])["id"])
	if parent == nil {
		td, err := c.GQL("query{teams{nodes{id key}}}", nil)
		if err != nil {
			return nil, err
		}
		teams := NodesOf(td, "teams")
		if len(teams) == 0 {
			return nil, &InfraError{Msg: "no team"}
		}
		chosen := teams[0]
		for _, tm := range teams {
			if strings.EqualFold(StrVal(tm["key"]), defaultTeam) {
				chosen = tm
				break
			}
		}
		teamID = StrVal(chosen["id"])
		if parent, err = c.createIssue(map[string]any{"teamId": teamID, "title": fmt.Sprintf("[%s] Plan", stagingBranch), "description": fmt.Sprintf("%s\n%s", pm, stagingBranch)}); err != nil {
			return nil, err
		}
	}
	pid, pu := StrVal(parent["identifier"]), StrVal(parent["id"])
	if len(plan) <= 3 {
		existingDesc := StrVal(parent["description"])
		if newDesc := MergeChecklistDescription(existingDesc, pm, stagingBranch, pid, plan); newDesc != existingDesc {
			if _, err := c.GQL("mutation($id:String!,$d:String!){issueUpdate(id:$id,input:{description:$d}){success}}", map[string]any{"id": pu, "d": newDesc}); err != nil {
				return nil, err
			}
		}
		sliceTickets := make(map[string]string, len(plan))
		for _, t := range plan {
			sliceTickets[StrVal(t["task_id"])] = pid
		}
		return map[string]any{"parent_id": pid, "slice_tickets": sliceTickets, "mode": "checklist"}, nil
	}
	existing, err := c.CollectChildren(parent, pu)
	if err != nil {
		return nil, err
	}
	type relPair struct{ src, dst string }
	blocks := map[relPair]bool{}
	for _, ch := range existing {
		cid := StrVal(ch["id"])
		for _, rel := range NodesOf(ch, "relations") {
			if dst := StrVal(AsMap(rel["relatedIssue"])["id"]); strings.EqualFold(StrVal(rel["type"]), "blocks") && cid != "" && dst != "" {
				blocks[relPair{cid, dst}] = true
			}
		}
		for _, inv := range NodesOf(ch, "inverseRelations") {
			if src := StrVal(AsMap(inv["issue"])["id"]); strings.EqualFold(StrVal(inv["type"]), "blocks") && src != "" && cid != "" {
				blocks[relPair{src, cid}] = true
			}
		}
	}
	uuids, ids := make(map[string]string, len(plan)), make(map[string]string, len(plan))
	for _, task := range plan {
		tid := StrVal(task["task_id"])
		cm := fmt.Sprintf("<!-- task:%s:%s -->", pid, tid)
		var child map[string]any
		for _, cn := range existing {
			if TrackerHit(cn, "description", cm, []string{"Part of " + pid, tid}, false) {
				child = cn
				break
			}
		}
		if child == nil {
			if child, err = c.createIssue(map[string]any{"teamId": teamID, "parentId": pu, "title": fmt.Sprintf("[%s] %s", tid, StrVal(task["title"])), "description": fmt.Sprintf("%s\nPart of %s\n%s", cm, pid, tid)}); err != nil {
				return nil, err
			}
		}
		uuids[tid], ids[tid] = StrVal(child["id"]), StrVal(child["identifier"])
	}
	for _, task := range plan {
		tid := StrVal(task["task_id"])
		deps, _ := task["depends_on"].([]any)
		for _, rawDep := range deps {
			if depUUID, ok := uuids[StrVal(rawDep)]; ok {
				if pair := (relPair{depUUID, uuids[tid]}); !blocks[pair] {
					if _, err := c.GQL("mutation($i:IssueRelationCreateInput!){issueRelationCreate(input:$i){success}}", map[string]any{"i": map[string]any{"type": "blocks", "issueId": pair.src, "relatedIssueId": pair.dst}}); err != nil {
						return nil, err
					}
					blocks[pair] = true
				}
			}
		}
	}
	return map[string]any{"parent_id": pid, "slice_tickets": ids, "mode": "sub_issues"}, nil
}

func isPathLink(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0
}

// ResolveStateDir resolves the delivery-gate state directory from context, env, or home.
func ResolveStateDir(env map[string]string, ctx map[string]any) string {
	for _, cand := range []string{StrVal(ctx["state_dir"]), env["state_dir"], os.Getenv("PR_GATE_STATE_DIR")} {
		if s := strings.TrimSpace(cand); s != "" {
			return filepath.Clean(s)
		}
	}
	if h := FirstNonEmpty(strings.TrimSpace(env["home_dir"]), strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME"))); h != "" {
		return filepath.Join(h, "state")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".delivery-gate", "state")
}

// GuardCachePath computes the cache file path for a workspace and branch.
func GuardCachePath(sd, wsID, br string) string {
	sum := sha256.Sum256([]byte(wsID + "\n" + br))
	return filepath.Join(sd, "linear_guard", hex.EncodeToString(sum[:])+".json")
}

// ReadGuardCache returns true when a valid, non-symlinked open-issue cache entry matches.
func ReadGuardCache(sd, p, ws, br string) bool {
	if isPathLink(sd) || isPathLink(filepath.Dir(p)) || isPathLink(p) {
		return false
	}
	b, err := os.ReadFile(p)
	var d map[string]any
	return err == nil && json.Unmarshal(b, &d) == nil && StrVal(d["workspace_id"]) == ws && StrVal(d["branch"]) == br && StrVal(d["state"]) == "open"
}

// WriteGuardCache atomically persists a guard cache entry while rejecting symlinks.
func WriteGuardCache(sd, p string, payload map[string]any) {
	par := filepath.Dir(p)
	b, err := json.Marshal(payload)
	if err != nil || isPathLink(sd) || isPathLink(par) || isPathLink(p) || os.MkdirAll(par, 0o755) != nil || isPathLink(par) || isPathLink(p) {
		return
	}
	if tmp, err := os.CreateTemp(par, ".ling-*"); err == nil {
		tp := tmp.Name()
		_, wErr := tmp.Write(b)
		_ = tmp.Chmod(0o600)
		_ = tmp.Close()
		if wErr != nil || os.Rename(tp, p) != nil {
			_ = os.Remove(tp)
		}
	}
}

func stripToolPrefix(name string) string {
	tn := strings.TrimSpace(name)
	if i := strings.LastIndex(tn, ":"); i >= 0 {
		tn = tn[i+1:]
	}
	if i := strings.LastIndex(tn, "__"); i >= 0 {
		tn = tn[i+2:]
	}
	return tn
}

// UnwrapTool unwraps MCP namespaces and call_mcp_tool envelopes into a canonical tool name and args.
func UnwrapTool(toolName string, args any) (string, any) {
	tn, cur := stripToolPrefix(toolName), args
	if tn == "call_mcp_tool" {
		if m, ok := cur.(map[string]any); ok && m != nil {
			if inner := stripToolPrefix(FirstNonEmpty(StrVal(m["ToolName"]), StrVal(m["tool_name"]), StrVal(m["name"]))); inner != "" {
				tn = inner
			}
			ra, hasA := m["Arguments"]
			if !hasA {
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
			cur = ra
		}
	}
	if strings.HasPrefix(tn, "mcp_") {
		for _, known := range knownToolsSorted {
			if strings.HasSuffix(tn, "_"+known) {
				return known, cur
			}
		}
		if parts := strings.SplitN(tn, "_", 3); len(parts) == 3 && parts[2] != "" {
			tn = parts[2]
		}
	}
	return tn, cur
}
