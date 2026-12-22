package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (a *osvPkgGuardApp) checkRegistry(ctx context.Context, p pkgSpec, o guardOptions, checkHeuristics bool) (string, string, error) {
	minDays, minAge := o.i("min_package_age_days", 14), time.Duration(o.i("min_package_age_days", 14))*24*time.Hour
	if p.Ecosystem == "npm" {
		var meta struct {
			DistTags map[string]string `json:"dist-tags"`
			Time     map[string]string
			Versions map[string]struct{ Scripts map[string]string }
		}
		if code, err := a.doJSON(ctx, http.MethodGet, strings.TrimRight(a.endpoints.NPMRegistryURL, "/")+"/"+url.PathEscape(p.Name), nil, &meta); err != nil || code == http.StatusNotFound {
			return p.Version, "", err
		}
		ver := firstStr(meta.DistTags[p.Version], meta.DistTags["latest"])
		if _, hasVer := meta.Versions[p.Version]; p.Version != "" && (hasVer || exactVerRe.MatchString(p.Version)) {
			ver = p.Version
		}
		if ver == "" {
			return "", fmt.Sprintf("npm package %s version %q could not be resolved", p.Name, p.Version), nil
		} else if checkHeuristics {
			for _, hook := range []string{"preinstall", "install", "postinstall"} {
				if o.b("check_install_scripts", true) && strings.TrimSpace(meta.Versions[ver].Scripts[hook]) != "" {
					return ver, fmt.Sprintf("npm package %s defines %s lifecycle script", p.Name, hook), nil
				}
			}
			if created, ok := parseISO8601(firstStr(meta.Time["created"], meta.Time[ver])); minAge > 0 && ok && time.Since(created) < minAge {
				return ver, fmt.Sprintf("npm package %s is younger than %d days", p.Name, minDays), nil
			}
			var dl struct{ Downloads int }
			if minDL := o.i("min_weekly_downloads", 1000); minDL > 0 {
				if code, err := a.doJSON(ctx, http.MethodGet, strings.TrimRight(a.endpoints.NPMDownloadsURL, "/")+"/downloads/point/last-week/"+url.PathEscape(p.Name), nil, &dl); err != nil || (code != http.StatusNotFound && dl.Downloads < minDL) {
					return ver, fmt.Sprintf("npm package %s has low weekly downloads (%d < %d)", p.Name, dl.Downloads, minDL), err
				}
			}
		}
		return ver, "", nil
	} else if p.Ecosystem == "PyPI" {
		var meta struct {
			Info struct {
				Version string
				Yanked  bool
			}
			Releases map[string][]struct {
				UploadTimeISO string `json:"upload_time_iso_8601"`
				Yanked        bool
			}
		}
		if code, err := a.doJSON(ctx, http.MethodGet, strings.TrimRight(a.endpoints.PyPIBaseURL, "/")+"/pypi/"+url.PathEscape(p.Name)+"/json", nil, &meta); err != nil || code == http.StatusNotFound {
			return p.Version, "", err
		}
		ver, earliest := meta.Info.Version, time.Time{}
		if _, ok := meta.Releases[p.Version]; p.Version != "" && (ok || exactVerRe.MatchString(p.Version)) {
			ver = p.Version
		}
		if ver == "" {
			return "", fmt.Sprintf("PyPI package %s version %q could not be resolved", p.Name, p.Version), nil
		} else if yanked := meta.Info.Yanked && (p.Version == "" || ver == meta.Info.Version); checkHeuristics {
			for relVer, files := range meta.Releases {
				for _, f := range files {
					yanked = yanked || (relVer == ver && f.Yanked)
					if t, ok := parseISO8601(f.UploadTimeISO); ok && (earliest.IsZero() || t.Before(earliest)) {
						earliest = t
					}
				}
			}
			if yanked {
				return ver, fmt.Sprintf("PyPI release %s==%s is yanked", p.Name, ver), nil
			} else if minAge > 0 && !earliest.IsZero() && time.Since(earliest) < minAge {
				return ver, fmt.Sprintf("PyPI package %s is younger than %d days", p.Name, minDays), nil
			}
		}
		return ver, "", nil
	}
	return p.Version, "", nil
}
func firstStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
func parseISO8601(raw string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, strings.TrimSpace(raw)); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
