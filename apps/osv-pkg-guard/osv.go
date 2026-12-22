package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type osvFinding struct {
	Pkg               pkgSpec
	VulnID            string
	Malware, Critical bool
}

func (a *osvPkgGuardApp) doJSON(ctx context.Context, method, rawURL string, reqBody, dst any) (int, error) {
	var body io.Reader
	if reqBody != nil {
		b, _ := json.Marshal(reqBody)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound && method == http.MethodGet {
		return resp.StatusCode, nil
	} else if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("http %d", resp.StatusCode)
	}
	return resp.StatusCode, json.NewDecoder(resp.Body).Decode(dst)
}
func (a *osvPkgGuardApp) queryOSV(ctx context.Context, pkgs []pkgSpec, blockCritical bool) ([]osvFinding, error) {
	queries := make([]map[string]any, len(pkgs))
	for i, p := range pkgs {
		if queries[i] = map[string]any{"package": map[string]string{"name": p.Name, "ecosystem": p.Ecosystem}}; p.Version != "" {
			queries[i]["version"] = p.Version
		}
	}
	var batch struct {
		Results []struct{ Vulns []struct{ ID string } }
	}
	if _, err := a.doJSON(ctx, http.MethodPost, strings.TrimRight(a.endpoints.OSVBaseURL, "/")+"/v1/querybatch", map[string]any{"queries": queries}, &batch); err != nil {
		return nil, err
	}
	var findings, hydrate []osvFinding
	for i, r := range batch.Results {
		for _, v := range r.Vulns {
			if i < len(pkgs) && strings.HasPrefix(v.ID, "MAL-") {
				return []osvFinding{{pkgs[i], v.ID, true, false}}, nil
			} else if i < len(pkgs) && blockCritical && pkgs[i].Version != "" && v.ID != "" {
				hydrate = append(hydrate, osvFinding{Pkg: pkgs[i], VulnID: v.ID})
			}
		}
	}
	for _, h := range hydrate {
		var d struct {
			DatabaseSpecific struct{ Severity string } `json:"database_specific"`
			Severity         []struct{ Score string }
		}
		if code, err := a.doJSON(ctx, http.MethodGet, strings.TrimRight(a.endpoints.OSVBaseURL, "/")+"/v1/vulns/"+url.PathEscape(h.VulnID), nil, &d); err != nil {
			return nil, err
		} else if h.Critical = code != http.StatusNotFound && strings.EqualFold(strings.TrimSpace(d.DatabaseSpecific.Severity), "CRITICAL"); !h.Critical {
			for _, s := range d.Severity {
				if score, err := strconv.ParseFloat(strings.TrimSpace(s.Score), 64); err == nil && score >= 9.0 {
					h.Critical = true
				}
			}
		}
		if h.Critical {
			findings = append(findings, h)
		}
	}
	return findings, nil
}
