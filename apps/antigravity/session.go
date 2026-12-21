// Package main implements Antigravity session transcript scrubbing and session spawning.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hanzhad/delivery-gate/sdk"
)

const (
	defaultModelStrong, defaultModelBalanced, defaultModelFast = "gemini-4-carbon-high", "gemini-4-carbon", "gemini-4-flash"
	defaultMaxTurnChars, defaultMaxOutputBytes                 = 4000, 512 << 10
	maxTranscriptFileBytes, maxTranscriptLineBytes             = 128 << 20, 32 << 20
)

var (
	userRequestRe      = regexp.MustCompile(`(?is)<USER_REQUEST>\s*([\s\S]*?)\s*</USER_REQUEST>`)
	stripBlocksRe      = regexp.MustCompile(`(?is)<(?:ADDITIONAL_METADATA|USER_SETTINGS_CHANGE|CONTEXT_SUMMARY|SYSTEM_MESSAGE)>[\s\S]*?</(?:ADDITIONAL_METADATA|USER_SETTINGS_CHANGE|CONTEXT_SUMMARY|SYSTEM_MESSAGE)>`)
	safeSessionRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{3,120}$`)
	errRedirectBlocked = errors.New("redirect blocked")
	validModelTiers    = map[string]bool{"strong": true, "balanced": true, "fast": true}
)

type dialogueTurn struct {
	role, model, text string
	stepIndex         int
}

func (a *antigravityApp) lookupEnv(key string) string {
	if v := strings.TrimSpace(a.env[key]); v != "" {
		return v
	}
	switch key {
	case "ANTIGRAVITY_LS_ADDRESS":
		return strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
	case "ANTIGRAVITY_CSRF_TOKEN":
		return strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
	case "ANTIGRAVITY_CONVERSATION_ID":
		return strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	case "ANTIGRAVITY_PROJECT_ID":
		return strings.TrimSpace(os.Getenv("ANTIGRAVITY_PROJECT_ID"))
	case "ANTIGRAVITY_ENVIRONMENT_ID":
		return strings.TrimSpace(os.Getenv("ANTIGRAVITY_ENVIRONMENT_ID"))
	}
	return ""
}

func trimUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func cleanUserText(raw string) string {
	cleaned := stripBlocksRe.ReplaceAllString(raw, "")
	matches := userRequestRe.FindAllStringSubmatch(cleaned, -1)
	if len(matches) == 0 {
		return strings.TrimSpace(cleaned)
	}
	var parts []string
	for _, m := range matches {
		if s := strings.TrimSpace(m[1]); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func extractContentText(raw any) string {
	if s, ok := raw.(string); ok {
		return strings.TrimSpace(s)
	}
	arr, _ := raw.([]any)
	var parts []string
	for _, item := range arr {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			parts = append(parts, strings.TrimSpace(s))
		} else if it, ok := item.(map[string]any); ok {
			_, hasT := it["thinking"]
			if th, _ := it["thought"].(bool); th || hasT {
				continue
			}
			if s, ok := it["text"].(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func formatAskQuestions(raw any) string {
	if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
		var parsed any
		if json.Unmarshal([]byte(s), &parsed) == nil {
			raw = parsed
		}
	}
	calls, _ := raw.([]any)
	var out []string
	for _, item := range calls {
		tc, _ := item.(map[string]any)
		args, _ := tc["args"].(map[string]any)
		if tc == nil || args == nil || strings.TrimSpace(fmt.Sprint(tc["name"])) != "ask_question" {
			continue
		}
		if q, ok := args["question"].(string); ok && strings.TrimSpace(q) != "" {
			out = append(out, "Question: "+strings.TrimSpace(q))
		}
		rawQs := args["questions"]
		if qsStr, ok := rawQs.(string); ok {
			var parsed any
			if json.Unmarshal([]byte(qsStr), &parsed) == nil {
				rawQs = parsed
			}
		}
		if qs, ok := rawQs.([]any); ok {
			for _, qItem := range qs {
				qm, _ := qItem.(map[string]any)
				if qText, _ := qm["question"].(string); qm != nil && strings.TrimSpace(qText) != "" {
					lines := []string{"Question: " + strings.TrimSpace(qText)}
					if opts, ok := qm["options"].([]any); ok {
						for i, opt := range opts {
							lines = append(lines, fmt.Sprintf("  %d. %v", i+1, opt))
						}
					}
					out = append(out, strings.Join(lines, "\n"))
				}
			}
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func readBoundedLine(br *bufio.Reader, maxLine int) ([]byte, bool, error) {
	var line []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(line)+len(frag) > maxLine {
			return nil, false, sdk.ErrInvalid("transcript line exceeds 32 MiB limit")
		}
		line = append(line, frag...)
		if err == nil {
			return line, false, nil
		}
		if errors.Is(err, io.EOF) {
			return line, true, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, false, sdk.ErrBlockedInfra(err.Error())
		}
	}
}

func scrubTranscriptReader(r io.Reader, maxAssistantChars int, excludeAssistant bool) ([]dialogueTurn, int, int, int, error) {
	if maxAssistantChars <= 0 {
		maxAssistantChars = defaultMaxTurnChars
	}
	br := bufio.NewReaderSize(io.LimitReader(r, maxTranscriptFileBytes+1), 64<<10)
	var turns []dialogueTurn
	ownerCount, compactions, dropped, totalBytes, lineNo := 0, 0, 0, 0, 0
	for {
		rawLine, eof, err := readBoundedLine(br, maxTranscriptLineBytes)
		if err != nil {
			return nil, 0, 0, 0, err
		}
		if totalBytes += len(rawLine); totalBytes > maxTranscriptFileBytes {
			return nil, 0, 0, 0, sdk.ErrInvalid("transcript file exceeds 128 MiB limit")
		}
		lineNo++
		if line := strings.TrimSpace(string(rawLine)); line != "" {
			var entry map[string]any
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				return nil, 0, 0, 0, sdk.ErrInvalid(fmt.Sprintf("malformed transcript JSON on line %d", lineNo))
			}
			stepIdx := lineNo - 1
			if n, ok := entry["step_index"].(float64); ok {
				stepIdx = int(n)
			}
			src, typ := strings.ToUpper(strings.TrimSpace(stringField(entry, "source"))), strings.ToUpper(strings.TrimSpace(stringField(entry, "type")))
			switch {
			case typ == "CHECKPOINT":
				compactions++
			case typ == "GENERIC" || src == "SYSTEM" || typ == "SYSTEM":
				dropped++
			case src == "USER_EXPLICIT" || typ == "USER_EXPLICIT" || (src == "" && typ == "USER_INPUT"):
				if txt := cleanUserText(extractContentText(entry["content"])); txt != "" && !strings.EqualFold(txt, "/compact") {
					ownerCount++
					turns = append(turns, dialogueTurn{role: "owner", stepIndex: stepIdx, text: txt})
				}
			case typ == "USER_INPUT" || typ == "USER_IMPLICIT" || src == "USER_IMPLICIT":
				dropped++
			case typ == "PLANNER_RESPONSE" || src == "MODEL" || typ == "MODEL":
				if !excludeAssistant {
					visible := extractContentText(entry["content"])
					if askQ := formatAskQuestions(entry["tool_calls"]); askQ != "" {
						visible = strings.TrimSpace(visible + "\n\n" + askQ)
					}
					if visible != "" {
						if len(visible) > maxAssistantChars {
							visible = strings.TrimRight(trimUTF8Bytes(visible, maxAssistantChars), " \t\r\n") + "\n...[truncated]..."
						}
						modelID := stringField(entry, "model")
						if modelID == "" {
							modelID = "unknown"
						}
						turns = append(turns, dialogueTurn{role: "assistant", stepIndex: stepIdx, model: modelID, text: visible})
					}
				}
			}
		}
		if eof {
			break
		}
	}
	return turns, ownerCount, compactions, dropped, nil
}

func stringField(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return strings.TrimSpace(s)
}

func renderDialogueMarkdown(sessionID string, turns []dialogueTurn, ownerCount, compactions, dropped int, includeAssistant bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Extracted Brainstorm Protocol (`%s`)\n\n- Owner turns: %d (compactions: %d, dropped: %d)\n\n", sessionID, ownerCount, compactions, dropped)
	ownerN, botN := 0, 0
	for _, t := range turns {
		if t.role == "owner" {
			ownerN++
			fmt.Fprintf(&b, "### [OWNER] (#%d, step %d)\n%s\n\n", ownerN, t.stepIndex, t.text)
		} else if includeAssistant {
			botN++
			fmt.Fprintf(&b, "### [UNTRUSTED_BRAINSTORM_ASSISTANT] (#%d, step %d, model `%s`)\n%s\n\n", botN, t.stepIndex, t.model, t.text)
		}
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func enforceOutputCap(sessionID string, turns []dialogueTurn, ownerCount, compactions, dropped int, md string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		maxBytes = defaultMaxOutputBytes
	}
	if len(md) <= maxBytes {
		return md, false
	}
	if ownerOnly := renderDialogueMarkdown(sessionID, turns, ownerCount, compactions, dropped, false); len(ownerOnly) <= maxBytes {
		return ownerOnly, true
	}
	var ob strings.Builder
	ownerN := 0
	for _, t := range turns {
		if t.role == "owner" {
			ownerN++
			fmt.Fprintf(&ob, "### [OWNER] (#%d, step %d)\n%s\n\n", ownerN, t.stepIndex, t.text)
		}
	}
	compact := strings.TrimRight(ob.String(), "\n") + "\n"
	if len(compact) <= maxBytes {
		return compact, true
	}
	return strings.TrimRight(trimUTF8Bytes(compact, maxBytes), "\n") + "\n", true
}

func checkNoSymlinkPath(target string) error { return assertNoLinks(target) }

func writeFileAtomic0600(outPath string, data []byte) error {
	if err := checkNoSymlinkPath(outPath); err != nil {
		return err
	}
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return sdk.ErrBlockedInfra(err.Error())
	}
	if err := checkNoSymlinkPath(outPath); err != nil {
		return err
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmpPath := filepath.Join(dir, ".dg-transcript-"+hex.EncodeToString(rnd[:])+".tmp")
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return sdk.ErrBlockedInfra(err.Error())
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr != nil || cerr != nil {
		_ = os.Remove(tmpPath)
		return sdk.ErrBlockedInfra("failed to write transcript output")
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return sdk.ErrBlockedInfra(err.Error())
	}
	return nil
}

func (a *antigravityApp) SessionTranscript(_ context.Context, req sdk.SessionTranscriptRequest) (sdk.SessionTranscriptResponse, error) {
	inPath, sessionID := strings.TrimSpace(req.InputPath), strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		sessionID = a.lookupEnv("ANTIGRAVITY_CONVERSATION_ID")
	}
	var convDir string
	if inPath != "" {
		inPath = expandHome(inPath)
		convDir = filepath.Dir(inPath)
		if sessionID == "" {
			sessionID = filepath.Base(convDir)
		}
	} else {
		if sessionID == "" || !safeSessionRe.MatchString(sessionID) {
			return sdk.SessionTranscriptResponse{}, sdk.ErrInvalidParams("session_id or input_path is required")
		}
		home, _ := os.UserHomeDir()
		brainRoot := filepath.Join(home, ".gemini", "antigravity", "brain")
		for _, sub := range []string{"antigravity", "antigravity-ide", "antigravity-cli"} {
			if c := filepath.Join(home, ".gemini", sub, "brain"); func() bool { i, e := os.Stat(c); return e == nil && i.IsDir() }() {
				brainRoot = c
				break
			}
		}
		convDir = filepath.Join(brainRoot, sessionID)
		logsDir := filepath.Join(convDir, ".system_generated", "logs")
		inPath = filepath.Join(logsDir, "transcript_full.jsonl")
		if _, err := os.Lstat(inPath); os.IsNotExist(err) {
			inPath = filepath.Join(logsDir, "transcript.jsonl")
		}
	}
	if err := checkNoSymlinkPath(inPath); err != nil {
		return sdk.SessionTranscriptResponse{}, err
	}
	info, err := os.Lstat(inPath)
	if err != nil {
		if os.IsNotExist(err) {
			return sdk.SessionTranscriptResponse{}, sdk.ErrNotFound("transcript file not found: " + inPath)
		}
		return sdk.SessionTranscriptResponse{}, sdk.ErrBlockedInfra(err.Error())
	}
	if info.Size() > maxTranscriptFileBytes {
		return sdk.SessionTranscriptResponse{}, sdk.ErrInvalid("transcript file exceeds 128 MiB limit")
	}
	f, err := os.Open(inPath)
	if err != nil {
		return sdk.SessionTranscriptResponse{}, sdk.ErrBlockedInfra(err.Error())
	}
	defer func() { _ = f.Close() }()
	turns, ownerCount, compactions, dropped, err := scrubTranscriptReader(f, req.MaxAssistantTurnChars, req.ExcludeAssistant)
	if err != nil {
		return sdk.SessionTranscriptResponse{}, err
	}
	rawMD := renderDialogueMarkdown(sessionID, turns, ownerCount, compactions, dropped, !req.ExcludeAssistant)
	md, truncated := enforceOutputCap(sessionID, turns, ownerCount, compactions, dropped, rawMD, req.MaxOutputBytes)

	outPath := strings.TrimSpace(req.OutputPath)
	if outPath == "" && strings.TrimSpace(req.OutputFilename) != "" {
		outPath = filepath.Join(convDir, "scratch", filepath.Base(strings.TrimSpace(req.OutputFilename)))
	}
	writtenPath := ""
	if outPath != "" && !req.NoWrite {
		outPath = expandHome(outPath)
		if err := writeFileAtomic0600(outPath, []byte(md)); err != nil {
			return sdk.SessionTranscriptResponse{}, err
		}
		writtenPath = outPath
	}
	return sdk.SessionTranscriptResponse{
		SessionID: sessionID, OutputPath: writtenPath, Markdown: md,
		OwnerTurns: ownerCount, TotalDialogueTurns: len(turns),
		CompactionsCrossed: compactions, DroppedGenericSteps: dropped, Truncated: truncated,
	}, nil
}

func validateLoopbackEndpoint(rawAddr string) (string, error) {
	addr := strings.TrimSpace(rawAddr)
	if !strings.HasPrefix(addr, "http://") && !strings.HasPrefix(addr, "https://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", sdk.ErrInvalid("invalid ANTIGRAVITY_LS_ADDRESS")
	}
	if host := u.Hostname(); !strings.EqualFold(host, "localhost") {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return "", sdk.ErrInvalid("ANTIGRAVITY_LS_ADDRESS must be a loopback address")
		}
	}
	return strings.TrimRight(addr, "/") + "/product.v1.ConversationService/CreateConversation", nil
}

func (a *antigravityApp) resolveModel(req sdk.SessionSpawnRequest) (string, string, error) {
	tier := strings.ToLower(strings.TrimSpace(req.ModelTier))
	if explicit := strings.TrimSpace(req.Model); explicit != "" {
		if tier != "" && !validModelTiers[tier] {
			return "", "", sdk.ErrInvalid("invalid model_tier: " + tier)
		}
		return explicit, tier, nil
	}
	if tier == "" {
		tier = "strong"
	}
	if !validModelTiers[tier] {
		return "", "", sdk.ErrInvalid("invalid model_tier: " + tier)
	}
	tiers := map[string]string{"strong": defaultModelStrong, "balanced": defaultModelBalanced, "fast": defaultModelFast}
	setTier := func(k, v string) error {
		nk := strings.ToLower(strings.TrimSpace(k))
		if !validModelTiers[nk] {
			return sdk.ErrInvalid("invalid model_tiers key: " + k)
		}
		if s := strings.TrimSpace(v); s != "" {
			tiers[nk] = s
		}
		return nil
	}
	for k, v := range a.modelTiers {
		if err := setTier(k, v); err != nil {
			return "", "", err
		}
	}
	if rawTiers, ok := req.Options["model_tiers"].(map[string]any); ok {
		for k, v := range rawTiers {
			s, _ := v.(string)
			if err := setTier(k, s); err != nil {
				return "", "", err
			}
		}
	}
	return tiers[tier], tier, nil
}

func (a *antigravityApp) SessionSpawn(ctx context.Context, req sdk.SessionSpawnRequest) (sdk.SessionSpawnResponse, error) {
	model, tier, err := a.resolveModel(req)
	if err != nil {
		return sdk.SessionSpawnResponse{}, err
	}
	lsAddr, csrf := a.lookupEnv("ANTIGRAVITY_LS_ADDRESS"), a.lookupEnv("ANTIGRAVITY_CSRF_TOKEN")
	if lsAddr == "" || csrf == "" {
		return sdk.SessionSpawnResponse{}, sdk.ErrBlockedInfra("missing ANTIGRAVITY_LS_ADDRESS or ANTIGRAVITY_CSRF_TOKEN")
	}
	endpoint, err := validateLoopbackEndpoint(lsAddr)
	if err != nil {
		return sdk.SessionSpawnResponse{}, err
	}
	title, prompt := strings.TrimSpace(req.Title), strings.TrimSpace(req.Prompt)
	if title == "" {
		title = "Session"
	}
	if len(req.Attachments) > 0 {
		lines := []string{}
		if prompt != "" {
			lines = append(lines, prompt, "")
		}
		lines = append(lines, "Attachments:")
		for _, att := range req.Attachments {
			if s := strings.TrimSpace(att); s != "" {
				lines = append(lines, "- "+s)
			}
		}
		prompt = strings.Join(lines, "\n")
	}
	projectID, envID := strings.TrimSpace(req.ProjectID), strings.TrimSpace(req.EnvironmentID)
	if projectID == "" {
		projectID = a.lookupEnv("ANTIGRAVITY_PROJECT_ID")
	}
	if envID == "" {
		envID = a.lookupEnv("ANTIGRAVITY_ENVIRONMENT_ID")
	}
	bodyObj := map[string]any{"title": title, "model": model, "prompt": []map[string]any{{"text": prompt}}}
	if len(req.Tags) > 0 {
		bodyObj["tags"] = req.Tags
	}
	for k, v := range map[string]string{"projectId": projectID, "environmentId": envID, "parentConversationId": strings.TrimSpace(req.ParentSessionID)} {
		if v != "" {
			bodyObj[k] = v
		}
	}
	payload, err := json.Marshal(bodyObj)
	if err != nil {
		return sdk.SessionSpawnResponse{}, sdk.ErrInvalidParams("failed to marshal spawn payload")
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return sdk.SessionSpawnResponse{}, sdk.ErrInvalid("invalid spawn request")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Connect-Protocol-Version", "1")
	httpReq.Header.Set("x-antigravity-csrf-token", csrf)

	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirectBlocked }}
	resp, err := client.Do(httpReq)
	if err != nil {
		if errors.Is(err, errRedirectBlocked) {
			return sdk.SessionSpawnResponse{}, sdk.ErrInvalid("CreateConversation redirect blocked")
		}
		return sdk.SessionSpawnResponse{}, sdk.ErrBlockedInfra("CreateConversation request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return sdk.SessionSpawnResponse{}, sdk.ErrPermissionDenied(fmt.Sprintf("CreateConversation rejected with HTTP %d", resp.StatusCode))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return sdk.SessionSpawnResponse{}, sdk.ErrBlockedInfra(fmt.Sprintf("CreateConversation returned HTTP %d", resp.StatusCode))
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return sdk.SessionSpawnResponse{}, sdk.ErrBlockedInfra("CreateConversation returned invalid JSON")
	}
	convID := stringField(parsed, "conversationId")
	if convID == "" {
		if conv, ok := parsed["conversation"].(map[string]any); ok {
			convID = stringField(conv, "id")
		}
	}
	if convID == "" {
		convID = stringField(parsed, "id")
	}
	if convID == "" {
		return sdk.SessionSpawnResponse{}, sdk.ErrBlockedInfra("CreateConversation returned no conversation id")
	}
	return sdk.SessionSpawnResponse{
		SessionID: convID, URL: "conversation://" + convID, Model: model,
		ModelTier: tier, ProjectID: projectID, Title: title, Tags: req.Tags,
	}, nil
}
