package main

import ("bufio"; "bytes"; "context"; "encoding/json"; "errors"; "fmt"; "io"; "net"; "net/http"; "strings")

const (defaultSocketBaseURL = "https://api.socket.dev"; maxSocketBatchSize = 250)

type socketAlert struct{ Type, Severity, Category string }
type socketRecord struct{ Type, Name, Version string; Alerts []socketAlert `json:"alerts"` }
type socketFinding struct {
	Package   string `json:"package"`
	AlertType string `json:"alert_type"`
	Severity  string `json:"severity,omitempty"`
	Category  string `json:"category,omitempty"`
	Action    string `json:"action"`
}
type socketError struct{ Timeout bool; Msg string }

func (e *socketError) Error() string { return e.Msg }
func isTimeoutErr(err error) bool {
	var se *socketError; var ne net.Error
	return (errors.As(err, &se) && se.Timeout) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}
func querySocketPURLs(ctx context.Context, client *http.Client, baseURL, apiKey string, purls []string) ([]socketRecord, error) {
	var out []socketRecord
	for i := 0; i < len(purls); i += maxSocketBatchSize {
		recs, err := querySocketBatch(ctx, client, baseURL, apiKey, purls[i:min(i+maxSocketBatchSize, len(purls))])
		if err != nil { return nil, err }
		out = append(out, recs...)
	}
	return out, nil
}
func querySocketBatch(ctx context.Context, client *http.Client, baseURL, apiKey string, purls []string) ([]socketRecord, error) {
	comps := make([]map[string]string, 0, len(purls))
	for _, p := range purls { comps = append(comps, map[string]string{"purl": p}) }
	body, _ := json.Marshal(map[string]any{"components": comps})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/v0/purl", bytes.NewReader(body))
	if err != nil { return nil, &socketError{Msg: "failed to build Socket API request"} }
	req.Header.Set("Authorization", "Bearer "+apiKey); req.Header.Set("Content-Type", "application/json"); req.Header.Set("Accept", "application/x-ndjson, application/json")
	resp, err := client.Do(req)
	if err != nil { return nil, &socketError{Timeout: isTimeoutErr(err) || ctx.Err() != nil, Msg: "Socket API request failed"} }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, &socketError{Msg: fmt.Sprintf("Socket API returned HTTP %d", resp.StatusCode)}
	}
	var records []socketRecord
	sc := bufio.NewScanner(resp.Body); sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" { continue }
		var rec socketRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil { return nil, &socketError{Msg: "invalid JSON in Socket API response"} }
		if len(purls) > 0 && rec.Name == "" { return nil, &socketError{Msg: "incomplete record in Socket API response"} }
		records = append(records, rec)
	}
	if err := sc.Err(); err != nil { return nil, &socketError{Timeout: isTimeoutErr(err) || ctx.Err() != nil, Msg: "failed to read Socket API response"} }
	if len(purls) > 0 && len(records) < len(purls) { return nil, &socketError{Msg: fmt.Sprintf("Socket API returned %d records for %d packages", len(records), len(purls))} }
	return records, nil
}
func evaluateAlerts(records []socketRecord, opts guardOptions) (string, string, []socketFinding) {
	denySet, askSet := sliceToSet(opts.DenyAlertTypes), sliceToSet(opts.AskAlertTypes)
	var denyList, askList []socketFinding
	for _, rec := range records {
		pkg := rec.Name; if rec.Version != "" { pkg += "@" + rec.Version }
		for _, al := range rec.Alerts {
			if strings.EqualFold(al.Category, "malware") || denySet[al.Type] {
				denyList = append(denyList, socketFinding{pkg, al.Type, al.Severity, al.Category, "deny"})
			} else if askSet[al.Type] {
				askList = append(askList, socketFinding{pkg, al.Type, al.Severity, al.Category, "ask"})
			}
		}
	}
	all := append(denyList, askList...)
	if len(denyList) > 0 { return "deny", fmt.Sprintf("Socket.dev blocked %s (%s)", denyList[0].Package, denyList[0].AlertType), all }
	if len(askList) > 0 { return "ask", fmt.Sprintf("Socket.dev flagged %s (%s)", askList[0].Package, askList[0].AlertType), all }
	return "allow", "Socket.dev PURL check passed", nil
}
