package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	externalURLRe = regexp.MustCompile(`https?://`)
	nodeEvalRe    = regexp.MustCompile(`node\s+(-e|--eval)\b`)
	bufferB64Re   = regexp.MustCompile(`buffer\.from\([^)]*base64`)
	popularNPM    = []string{
		"lodash", "express", "react", "react-dom", "axios", "typescript", "eslint", "prettier",
		"chalk", "commander", "debug", "dotenv", "esbuild", "vite", "webpack", "next",
		"tailwindcss", "postcss", "zod", "moment", "dayjs", "uuid", "yargs", "inquirer",
		"glob", "minimatch", "semver", "fs-extra", "rimraf", "mkdirp", "ws", "socket.io",
		"jest", "vitest", "mocha", "chai", "playwright", "puppeteer", "express-validator", "mongoose",
	}
	popularPyPI = []string{
		"requests", "numpy", "pandas", "flask", "django", "fastapi", "uvicorn", "httpx",
		"pydantic", "pytest", "ruff", "black", "mypy", "boto3", "botocore", "urllib3",
		"scipy", "matplotlib", "pillow", "pyyaml", "click", "typer", "rich", "sqlalchemy",
		"cryptography", "celery", "redis", "jinja2", "beautifulsoup4", "setuptools",
	}
)

var dropperSignals = []struct {
	label string
	match func(lower string) bool
}{
	{"curl", func(s string) bool { return strings.Contains(s, "curl ") || strings.Contains(s, "curl	") }},
	{"wget", func(s string) bool { return strings.Contains(s, "wget ") || strings.Contains(s, "wget	") }},
	{"powershell", func(s string) bool { return strings.Contains(s, "powershell") }},
	{"pwsh", func(s string) bool { return strings.Contains(s, "pwsh") }},
	{"irm", func(s string) bool { return strings.Contains(s, "irm ") || strings.Contains(s, "invoke-restmethod") }},
	{"iex", func(s string) bool { return strings.Contains(s, "| iex") || strings.Contains(s, "|iex") || strings.Contains(s, "iex ") || strings.Contains(s, "invoke-expression") }},
	{"cmd /c", func(s string) bool { return strings.Contains(s, "cmd /c") || strings.Contains(s, "cmd.exe /c") }},
	{"node -e", func(s string) bool { return nodeEvalRe.MatchString(s) }},
	{"eval(", func(s string) bool { return strings.Contains(s, "eval(") }},
	{"base64", func(s string) bool { return bufferB64Re.MatchString(s) }},
	{"child_process", func(s string) bool { return strings.Contains(s, "child_process") }},
	{"external url", func(s string) bool { return externalURLRe.MatchString(s) }},
	{"dangerously-skip-permissions", func(s string) bool { return strings.Contains(s, "--dangerously-skip-permissions") }},
	{"yolo flag", func(s string) bool { return strings.Contains(s, "--yolo") || strings.Contains(s, "--approval-mode=yolo") }},
}

func isHighSignalScript(script string) (string, bool) {
	lower := strings.ToLower(script)
	for _, sig := range dropperSignals {
		if sig.match(lower) {
			return sig.label, true
		}
	}
	return "", false
}

func truncSnippet(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

func checkTyposquat(eco, name string) (string, bool) {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" || strings.HasPrefix(n, "@") {
		return "", false
	}
	var list []string
	if eco == "npm" {
		list = popularNPM
	} else if eco == "PyPI" {
		list = popularPyPI
	}
	for _, pop := range list {
		if n == pop {
			return "", false
		}
	}
	for _, pop := range list {
		d := levenshtein(n, pop)
		if (len(pop) >= 4 && d == 1) || (len(pop) >= 8 && d == 2) {
			return pop, true
		}
	}
	return "", false
}

func levenshtein(a, b string) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, min(curr[j-1]+1, prev[j-1]+cost))
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

func (a *osvPkgGuardApp) checkRegistry(ctx context.Context, p pkgSpec, o guardOptions, checkHeuristics bool) (string, string, error) {
	minDays := o.i("min_package_age_days", 14)
	minAge := time.Duration(minDays) * 24 * time.Hour
	cooldownHrs := o.i("version_cooldown_hours", 72)
	cooldown := time.Duration(cooldownHrs) * time.Hour
	if checkHeuristics && o.b("check_typosquat", true) {
		if target, ok := checkTyposquat(p.Ecosystem, p.Name); ok {
			return p.Version, fmt.Sprintf("%s package %s is similar to %s (possible typosquat)", p.Ecosystem, p.Name, target), nil
		}
	}
	if p.Ecosystem == "npm" {
		var meta struct {
			DistTags map[string]string `json:"dist-tags"`
			Time     map[string]string
			Versions map[string]struct {
				Scripts    map[string]string
				Deprecated string
			}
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
		} else if !checkHeuristics {
			return ver, "", nil
		}
		if o.b("check_deprecated", true) {
			if dep := strings.TrimSpace(meta.Versions[ver].Deprecated); dep != "" {
				return ver, fmt.Sprintf("npm package %s@%s is deprecated: %s", p.Name, ver, truncSnippet(dep, 120)), nil
			}
		}
		created, hasCreated := parseISO8601(firstStr(meta.Time["created"], meta.Time[ver]))
		verTime, hasVerTime := parseISO8601(meta.Time[ver])
		var dl struct{ Downloads int }
		dlFetched, dlFound := false, false
		mode := o.s("install_script_mode", "smart")
		needDL := o.i("min_weekly_downloads", 1000) > 0 || (mode == "smart" && o.i("smart_min_weekly_downloads", 10000) > 0)
		if needDL {
			code, err := a.doJSON(ctx, http.MethodGet, strings.TrimRight(a.endpoints.NPMDownloadsURL, "/")+"/downloads/point/last-week/"+url.PathEscape(p.Name), nil, &dl)
			if err != nil {
				return ver, "", err
			}
			dlFetched, dlFound = true, code != http.StatusNotFound
		}
		if o.b("check_install_scripts", true) {
			for _, hook := range []string{"preinstall", "install", "postinstall"} {
				script := strings.TrimSpace(meta.Versions[ver].Scripts[hook])
				if script == "" {
					continue
				}
				if mode != "smart" {
					return ver, fmt.Sprintf("npm package %s defines %s lifecycle script", p.Name, hook), nil
				}
				if sig, bad := isHighSignalScript(script); bad {
					return ver, fmt.Sprintf("npm package %s %s script matches %s: %s", p.Name, hook, sig, truncSnippet(script, 100)), nil
				}
				if cooldown > 0 && hasVerTime && time.Since(verTime) < cooldown {
					return ver, fmt.Sprintf("npm package %s@%s %s script is inside %dh version cooldown", p.Name, ver, hook, cooldownHrs), nil
				}
				smartAge := time.Duration(o.i("smart_min_age_days", 30)) * 24 * time.Hour
				if smartAge > 0 && (!hasCreated || time.Since(created) < smartAge) {
					return ver, fmt.Sprintf("npm package %s defines %s lifecycle script (age below %dd): %s", p.Name, hook, o.i("smart_min_age_days", 30), truncSnippet(script, 100)), nil
				}
				smartDL := o.i("smart_min_weekly_downloads", 10000)
				if smartDL > 0 && (!dlFetched || (dlFound && dl.Downloads < smartDL)) {
					return ver, fmt.Sprintf("npm package %s defines %s lifecycle script (downloads %d < %d): %s", p.Name, hook, dl.Downloads, smartDL, truncSnippet(script, 100)), nil
				}
			}
		}
		if minAge > 0 && hasCreated && time.Since(created) < minAge {
			return ver, fmt.Sprintf("npm package %s is younger than %d days", p.Name, minDays), nil
		}
		if cooldown > 0 && hasVerTime && time.Since(verTime) < cooldown {
			return ver, fmt.Sprintf("npm package %s@%s is inside %dh release cooldown", p.Name, ver, cooldownHrs), nil
		}
		if minDL := o.i("min_weekly_downloads", 1000); minDL > 0 && dlFound && dl.Downloads < minDL {
			return ver, fmt.Sprintf("npm package %s has low weekly downloads (%d < %d)", p.Name, dl.Downloads, minDL), nil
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
		ver, earliest, verUpload := meta.Info.Version, time.Time{}, time.Time{}
		if _, ok := meta.Releases[p.Version]; p.Version != "" && (ok || exactVerRe.MatchString(p.Version)) {
			ver = p.Version
		}
		if ver == "" {
			return "", fmt.Sprintf("PyPI package %s version %q could not be resolved", p.Name, p.Version), nil
		} else if yanked := meta.Info.Yanked && (p.Version == "" || ver == meta.Info.Version); checkHeuristics {
			for relVer, files := range meta.Releases {
				for _, f := range files {
					yanked = yanked || (relVer == ver && f.Yanked)
					if t, ok := parseISO8601(f.UploadTimeISO); ok {
						if earliest.IsZero() || t.Before(earliest) {
							earliest = t
						}
						if relVer == ver && (verUpload.IsZero() || t.Before(verUpload)) {
							verUpload = t
						}
					}
				}
			}
			if yanked {
				return ver, fmt.Sprintf("PyPI release %s==%s is yanked", p.Name, ver), nil
			} else if minAge > 0 && !earliest.IsZero() && time.Since(earliest) < minAge {
				return ver, fmt.Sprintf("PyPI package %s is younger than %d days", p.Name, minDays), nil
			} else if cooldown > 0 && !verUpload.IsZero() && time.Since(verUpload) < cooldown {
				return ver, fmt.Sprintf("PyPI package %s==%s is inside %dh release cooldown", p.Name, ver, cooldownHrs), nil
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
