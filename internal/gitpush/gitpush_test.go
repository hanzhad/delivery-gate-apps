package gitpush

import (
	"reflect"
	"testing"
)

func TestParseGitPush(t *testing.T) {
	t.Run("non_push_commands_return_false", func(t *testing.T) {
		cases := [][]string{
			nil,
			{},
			{"echo", "git", "push", "origin", "main"},
			{"git", "status"},
			{"git", "-C", "repo", "commit", "-m", "push"},
			{"git", "-c", "core.autocrlf=false", "fetch", "origin"},
		}
		for _, toks := range cases {
			if _, ok := ParseGitPush(toks); ok {
				t.Fatalf("ParseGitPush(%v) = true, want false", toks)
			}
		}
	})

	t.Run("global_flags_and_double_dash_before_subcommand", func(t *testing.T) {
		cases := []struct {
			name    string
			tokens  []string
			targets []string
		}{
			{"dash_C", []string{"git", "-C", "/tmp/repo", "push", "origin", "main"}, []string{"main"}},
			{"dash_c", []string{"git", "-c", "user.name=bot", "push", "origin", "main"}, []string{"main"}},
			{"git_dir_and_work_tree", []string{"git", "--git-dir", "/tmp/.git", "--work-tree", "/tmp/wt", "push", "origin", "main"}, []string{"main"}},
			{"git_dir_equals", []string{"git", "--git-dir=/tmp/.git", "--work-tree=/tmp/wt", "push", "origin", "release/1.0"}, []string{"release/1.0"}},
			{"double_dash_before_subcommand", []string{"git", "--", "push", "origin", "main"}, []string{"main"}},
			{"windows_git_exe", []string{`C:\Program Files\Git\bin\git.exe`, "push", "origin", "main"}, []string{"main"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p, ok := ParseGitPush(tc.tokens)
				if !ok {
					t.Fatalf("ParseGitPush(%v) = false, want true", tc.tokens)
				}
				if !reflect.DeepEqual(p.Targets, tc.targets) {
					t.Fatalf("ParseGitPush(%v).Targets = %v, want %v", tc.tokens, p.Targets, tc.targets)
				}
			})
		}
	})

	t.Run("explicit_repo_flag_forms", func(t *testing.T) {
		p1, ok := ParseGitPush([]string{"git", "push", "--repo", "origin", "main"})
		if !ok || !p1.HasExplicitRepo || p1.Implicit || !reflect.DeepEqual(p1.Targets, []string{"main"}) {
			t.Fatalf("--repo origin main: got %+v (ok=%v)", p1, ok)
		}

		p2, ok := ParseGitPush([]string{"git", "push", "--repo=origin", "main"})
		if !ok || !p2.HasExplicitRepo || p2.Implicit || !reflect.DeepEqual(p2.Targets, []string{"main"}) {
			t.Fatalf("--repo=origin main: got %+v (ok=%v)", p2, ok)
		}

		p3, ok := ParseGitPush([]string{"git", "push", "--repo=origin"})
		if !ok || !p3.HasExplicitRepo || !p3.Implicit || len(p3.Targets) != 0 {
			t.Fatalf("--repo=origin implicit: got %+v (ok=%v)", p3, ok)
		}

		p4, ok := ParseGitPush([]string{"git", "push", "-d", "--repo", "origin", "main"})
		if !ok || !p4.HasExplicitRepo || !p4.Delete || !reflect.DeepEqual(p4.Targets, []string{"main"}) {
			t.Fatalf("-d --repo origin main: got %+v (ok=%v)", p4, ok)
		}
	})

	t.Run("refspec_normalization_and_symbolic_targets", func(t *testing.T) {
		cases := []struct {
			name    string
			tokens  []string
			targets []string
		}{
			{"delete_colon_dst", []string{"git", "push", "origin", ":main"}, []string{"main"}},
			{"head_to_main", []string{"git", "push", "origin", "HEAD:main"}, []string{"main"}},
			{"main_to_feat", []string{"git", "push", "origin", "main:feat/x"}, []string{"feat/x"}},
			{"force_refs_heads", []string{"git", "push", "origin", "+HEAD:refs/heads/main"}, []string{"main"}},
			{"symbolic_at", []string{"git", "push", "origin", "@"}, []string{"@"}},
			{"symbolic_head", []string{"git", "push", "origin", "HEAD"}, []string{"HEAD"}},
			{"symbolic_head_colon", []string{"git", "push", "origin", "HEAD:"}, []string{"HEAD"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p, ok := ParseGitPush(tc.tokens)
				if !ok {
					t.Fatalf("ParseGitPush(%v) = false, want true", tc.tokens)
				}
				if !reflect.DeepEqual(p.Targets, tc.targets) {
					t.Fatalf("ParseGitPush(%v).Targets = %v, want %v", tc.tokens, p.Targets, tc.targets)
				}
			})
		}

		// Empty ":" refspec pushes matching branches and must not be treated as a safe single-branch push.
		pColon, ok := ParseGitPush([]string{"git", "push", "origin", ":"})
		if !ok {
			t.Fatalf("ParseGitPush(origin :) = false, want true")
		}
		if !pColon.All && !pColon.HasWildcard && !pColon.Implicit {
			t.Fatalf("ParseGitPush(origin :) must set All, HasWildcard, or Implicit, got %+v", pColon)
		}
	})

	t.Run("bulk_and_wildcard_flags", func(t *testing.T) {
		pAll, ok := ParseGitPush([]string{"git", "push", "--all", "origin"})
		if !ok || !pAll.All {
			t.Fatalf("--all: got %+v (ok=%v)", pAll, ok)
		}

		pBranches, ok := ParseGitPush([]string{"git", "push", "--branches", "origin"})
		if !ok || !pBranches.All {
			t.Fatalf("--branches: got %+v (ok=%v)", pBranches, ok)
		}

		pMirror, ok := ParseGitPush([]string{"git", "push", "--mirror", "origin"})
		if !ok || !pMirror.Mirror {
			t.Fatalf("--mirror: got %+v (ok=%v)", pMirror, ok)
		}

		pTags, ok := ParseGitPush([]string{"git", "push", "--tags"})
		if !ok || !pTags.Tags || !pTags.Implicit {
			t.Fatalf("--tags: got %+v (ok=%v)", pTags, ok)
		}

		for _, spec := range []string{"refs/heads/*:refs/heads/*", "release/v?", "release/[0-9]"} {
			pWild, ok := ParseGitPush([]string{"git", "push", "origin", spec})
			if !ok || !pWild.HasWildcard {
				t.Fatalf("wildcard %q: got %+v (ok=%v), want HasWildcard=true", spec, pWild, ok)
			}
		}
	})
}

func TestExtractSegments(t *testing.T) {
	t.Run("prefers_command_segments", func(t *testing.T) {
		params := map[string]any{
			"tokens": []any{"cd", "repo"},
			"command_segments": []any{
				[]any{"cd", "repo"},
				[]any{"git", "push", "origin", "main"},
			},
		}
		got := ExtractSegments(params)
		want := [][]string{
			{"cd", "repo"},
			{"git", "push", "origin", "main"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ExtractSegments = %#v, want %#v", got, want)
		}
	})

	t.Run("falls_back_to_tokens", func(t *testing.T) {
		params := map[string]any{
			"tokens": []string{"git", "push", "origin", "feat/1"},
		}
		got := ExtractSegments(params)
		want := [][]string{{"git", "push", "origin", "feat/1"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ExtractSegments fallback = %#v, want %#v", got, want)
		}
	})

	t.Run("empty_returns_empty", func(t *testing.T) {
		if got := ExtractSegments(map[string]any{}); len(got) != 0 {
			t.Fatalf("ExtractSegments({}) = %#v, want empty", got)
		}
	})
}

func TestMatchBranchGlob(t *testing.T) {
	cases := []struct {
		branch  string
		pattern string
		want    bool
	}{
		{"main", "main", true},
		{"master", "main", false},
		{"release/1.0", "release/*", true},
		{"release/1.0/hotfix", "release/*", false},
		{"release/1.0/hotfix", "release/**", true},
		{"release/1.0", "release/**", true},
		{"release", "release/**", false},
		{"v1", "v?", true},
		{"v10", "v?", false},
		{"a/b/main", "**/main", true},
		{"main", "**/main", true},
	}
	for _, tc := range cases {
		if got := MatchBranchGlob(tc.branch, tc.pattern); got != tc.want {
			t.Fatalf("MatchBranchGlob(%q, %q) = %v, want %v", tc.branch, tc.pattern, got, tc.want)
		}
	}
}
