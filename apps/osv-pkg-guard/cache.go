package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

func cacheKey(pkgs []pkgSpec, o guardOptions, osvOnly bool) string {
	parts := make([]string, len(pkgs))
	for i, p := range pkgs {
		parts[i] = p.Ecosystem + ":" + p.Name + "@" + p.Version
	}
	sort.Strings(parts)
	sig := fmt.Sprintf("%v|%v|%v|%v|%s|%d|%d|%d|%d|%d|%v|%v|%v",
		osvOnly, parts, o.b("block_critical_cves", true), o.b("check_install_scripts", true),
		o.s("install_script_mode", "smart"), o.i("min_package_age_days", 14),
		o.i("min_weekly_downloads", 1000), o.i("smart_min_age_days", 30),
		o.i("smart_min_weekly_downloads", 10000), o.i("version_cooldown_hours", 72),
		o.b("check_typosquat", true), o.b("check_deprecated", true), o["allowlisted_packages"])
	sum := sha256.Sum256([]byte(sig))
	return hex.EncodeToString(sum[:])
}
func readCleanCache(stateDir, key string, ttlSec int) bool {
	var e struct{ CachedAt, Verdict string }
	if raw, err := os.ReadFile(filepath.Join(stateDir, "cache", "osv-pkg-guard", key+".json")); stateDir != "" && ttlSec > 0 && err == nil && json.Unmarshal(raw, &e) == nil && e.Verdict == "allow" {
		ts, ok := parseISO8601(e.CachedAt)
		return ok && time.Since(ts) < time.Duration(ttlSec)*time.Second
	}
	return false
}
func writeCleanCache(stateDir, key string, ttlSec int) {
	if p := filepath.Join(stateDir, "cache", "osv-pkg-guard", key+".json"); stateDir != "" && ttlSec > 0 && os.MkdirAll(filepath.Dir(p), 0o700) == nil {
		if raw, err := json.Marshal(map[string]string{"CachedAt": time.Now().UTC().Format(time.RFC3339), "Verdict": "allow"}); err == nil {
			_ = os.WriteFile(p, raw, 0o600)
		}
	}
}
