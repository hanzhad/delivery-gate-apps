package argv_test

import (
	"slices"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/argv"
)

func TestManagedToolsSortedAndCopied(t *testing.T) {
	want := []string{
		"bun", "bunx", "gh", "git", "npm", "npx", "pip", "pip3",
		"pnpm", "poetry", "uv", "uvx", "yarn",
	}
	got := argv.ManagedTools()
	if !slices.IsSorted(got) {
		t.Fatalf("ManagedTools() not sorted: %v", got)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ManagedTools() = %v, want %v", got, want)
	}

	got[0] = "tampered"
	again := argv.ManagedTools()
	if again[0] != "bun" {
		t.Fatalf("ManagedTools() leaked internal slice: %v", again)
	}
}

func TestShimSpec(t *testing.T) {
	cases := []struct {
		tool           string
		wantOK         bool
		alwaysGuarded  bool
		supportsWinCmd bool
	}{
		{tool: "bun", wantOK: true},
		{tool: "gh", wantOK: true},
		{tool: "git", wantOK: true},
		{tool: "pip", wantOK: true},
		{tool: "pip3", wantOK: true},
		{tool: "poetry", wantOK: true},
		{tool: "uv", wantOK: true},
		{tool: "npm", wantOK: true, supportsWinCmd: true},
		{tool: "pnpm", wantOK: true, supportsWinCmd: true},
		{tool: "yarn", wantOK: true, supportsWinCmd: true},
		{tool: "bunx", wantOK: true, alwaysGuarded: true, supportsWinCmd: true},
		{tool: "npx", wantOK: true, alwaysGuarded: true, supportsWinCmd: true},
		{tool: "uvx", wantOK: true, alwaysGuarded: true},
		{tool: "", wantOK: false},
		{tool: "curl", wantOK: false},
		{tool: "node", wantOK: false},
		{tool: "go", wantOK: false},
		{tool: "GIT", wantOK: false},
	}

	for _, tc := range cases {
		t.Run("tool="+tc.tool, func(t *testing.T) {
			spec, ok := argv.ShimSpec(tc.tool)
			if ok != tc.wantOK {
				t.Fatalf("ShimSpec(%q) ok = %v, want %v", tc.tool, ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if spec.Name != tc.tool {
				t.Errorf("spec.Name = %q, want %q", spec.Name, tc.tool)
			}
			if spec.AlwaysGuarded != tc.alwaysGuarded {
				t.Errorf("spec.AlwaysGuarded = %v, want %v", spec.AlwaysGuarded, tc.alwaysGuarded)
			}
			if spec.SupportsWinCmd != tc.supportsWinCmd {
				t.Errorf("spec.SupportsWinCmd = %v, want %v", spec.SupportsWinCmd, tc.supportsWinCmd)
			}
		})
	}
}

func TestClassifyFastPathPassthrough(t *testing.T) {
	cases := []struct {
		name     string
		tool     string
		args     []string
		wantNorm []string
	}{
		{name: "git status", tool: "git", args: []string{"status"}, wantNorm: []string{"git", "status"}},
		{name: "git version", tool: "git", args: []string{"--version"}, wantNorm: []string{"git"}},
		{name: "git short version", tool: "git", args: []string{"-v"}, wantNorm: []string{"git"}},
		{name: "git -C status", tool: "git", args: []string{"-C", "/tmp/repo", "status", "--short"}, wantNorm: []string{"git", "status", "--short"}},
		{name: "git attached -C log", tool: "git", args: []string{"-C/tmp/repo", "log", "-n", "5"}, wantNorm: []string{"git", "log", "-n", "5"}},
		{name: "git -c diff", tool: "git", args: []string{"-c", "core.pager=cat", "diff"}, wantNorm: []string{"git", "diff"}},
		{name: "git worktree flags", tool: "git", args: []string{"--git-dir", "/tmp/.git", "--work-tree", "/tmp/wt", "status"}, wantNorm: []string{"git", "status"}},
		{name: "git bare double dash", tool: "git", args: []string{"--"}, wantNorm: []string{"git"}},
		{name: "gh pr list", tool: "gh", args: []string{"pr", "list"}, wantNorm: []string{"gh", "pr", "list"}},
		{name: "gh -R pr view", tool: "gh", args: []string{"-R", "owner/repo", "pr", "view", "1"}, wantNorm: []string{"gh", "pr", "view", "1"}},
		{name: "gh attached -R issue list", tool: "gh", args: []string{"-Rowner/repo", "issue", "list"}, wantNorm: []string{"gh", "issue", "list"}},
		{name: "gh version", tool: "gh", args: []string{"--version"}, wantNorm: []string{"gh"}},
		{name: "npm version", tool: "npm", args: []string{"--version"}, wantNorm: []string{"npm"}},
		{name: "npm short version", tool: "npm", args: []string{"-v"}, wantNorm: []string{"npm"}},
		{name: "npm run test", tool: "npm", args: []string{"run", "test"}, wantNorm: []string{"npm", "run", "test"}},
		{name: "npm test", tool: "npm", args: []string{"test"}, wantNorm: []string{"npm", "test"}},
		{name: "npm bare init", tool: "npm", args: []string{"init"}, wantNorm: []string{"npm", "init"}},
		{name: "npm init flags only", tool: "npm", args: []string{"init", "--yes"}, wantNorm: []string{"npm", "init", "--yes"}},
		{name: "pnpm version", tool: "pnpm", args: []string{"--version"}, wantNorm: []string{"pnpm"}},
		{name: "pnpm test", tool: "pnpm", args: []string{"test"}, wantNorm: []string{"pnpm", "test"}},
		{name: "yarn version", tool: "yarn", args: []string{"--version"}, wantNorm: []string{"yarn"}},
		{name: "yarn short version", tool: "yarn", args: []string{"-v"}, wantNorm: []string{"yarn"}},
		{name: "yarn test", tool: "yarn", args: []string{"test"}, wantNorm: []string{"yarn", "test"}},
		{name: "bun version", tool: "bun", args: []string{"--version"}, wantNorm: []string{"bun"}},
		{name: "bun test", tool: "bun", args: []string{"test"}, wantNorm: []string{"bun", "test"}},
		{name: "pip version", tool: "pip", args: []string{"--version"}, wantNorm: []string{"pip"}},
		{name: "pip list", tool: "pip", args: []string{"list"}, wantNorm: []string{"pip", "list"}},
		{name: "pip3 freeze", tool: "pip3", args: []string{"freeze"}, wantNorm: []string{"pip3", "freeze"}},
		{name: "uv version", tool: "uv", args: []string{"--version"}, wantNorm: []string{"uv"}},
		{name: "uv run pytest", tool: "uv", args: []string{"run", "pytest"}, wantNorm: []string{"uv", "run", "pytest"}},
		{name: "uv run after double dash", tool: "uv", args: []string{"run", "--", "pytest", "--with", "foo"}, wantNorm: []string{"uv", "run", "--", "pytest", "--with", "foo"}},
		{name: "poetry version", tool: "poetry", args: []string{"--version"}, wantNorm: []string{"poetry"}},
		{name: "poetry run pytest", tool: "poetry", args: []string{"run", "pytest"}, wantNorm: []string{"poetry", "run", "pytest"}},
		{name: "unknown tool passthrough", tool: "curl", args: []string{"https://example.com"}, wantNorm: []string{"curl", "https://example.com"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := argv.Classify(tc.tool, tc.args)
			if got.Guarded {
				t.Fatalf("Classify(%q, %v).Guarded = true, want false (action=%q sub=%q)", tc.tool, tc.args, got.ActionKind, got.Subcommand)
			}
			if got.ActionKind != argv.ActionNone {
				t.Errorf("ActionKind = %q, want %q", got.ActionKind, argv.ActionNone)
			}
			if got.Tool != tc.tool {
				t.Errorf("Tool = %q, want %q", got.Tool, tc.tool)
			}
			wantRaw := append([]string{tc.tool}, tc.args...)
			if !slices.Equal(got.RawArgv, wantRaw) {
				t.Errorf("RawArgv = %v, want %v", got.RawArgv, wantRaw)
			}
			if !slices.Equal(got.NormalizedCmd, tc.wantNorm) {
				t.Errorf("NormalizedCmd = %v, want %v", got.NormalizedCmd, tc.wantNorm)
			}
		})
	}
}

func TestClassifyGuardedCommands(t *testing.T) {
	cases := []struct {
		name     string
		tool     string
		args     []string
		wantAct  argv.ActionKind
		wantSub  string
		wantNorm []string
		wantURL  string
		wantDest string
		wantOwn  string
	}{
		{
			name: "npx always guarded", tool: "npx", args: []string{"cowsay", "hi"},
			wantAct: argv.ActionExec, wantNorm: []string{"npx", "cowsay", "hi"},
		},
		{
			name: "bunx always guarded", tool: "bunx", args: []string{"vite"},
			wantAct: argv.ActionExec, wantNorm: []string{"bunx", "vite"},
		},
		{
			name: "uvx always guarded", tool: "uvx", args: []string{"ruff", "check"},
			wantAct: argv.ActionExec, wantNorm: []string{"uvx", "ruff", "check"},
		},
		{
			name: "git clone https with dest", tool: "git",
			args:    []string{"clone", "https://github.com/Acme/Repo.git", "dest"},
			wantAct: argv.ActionClone, wantSub: "clone",
			wantNorm: []string{"git", "clone", "https://github.com/Acme/Repo.git", "dest"},
			wantURL:  "https://github.com/Acme/Repo.git", wantDest: "dest", wantOwn: "github.com/acme",
		},
		{
			name: "git clone with global and clone flags", tool: "git",
			args:    []string{"-C", "/tmp", "clone", "--depth", "1", "-b", "main", "https://github.com/Foo/Bar.git"},
			wantAct: argv.ActionClone, wantSub: "clone",
			wantNorm: []string{"git", "clone", "--depth", "1", "-b", "main", "https://github.com/Foo/Bar.git"},
			wantURL:  "https://github.com/Foo/Bar.git", wantOwn: "github.com/foo",
		},
		{
			name: "git clone with equals flag and double dash", tool: "git",
			args:    []string{"clone", "--branch=dev", "--", "https://github.com/Org/Proj.git", "out"},
			wantAct: argv.ActionClone, wantSub: "clone",
			wantNorm: []string{"git", "clone", "--branch=dev", "--", "https://github.com/Org/Proj.git", "out"},
			wantURL:  "https://github.com/Org/Proj.git", wantDest: "out", wantOwn: "github.com/org",
		},
		{
			name: "git clone scp url", tool: "git",
			args:    []string{"clone", "git@github.com:MyOrg/MyRepo.git"},
			wantAct: argv.ActionClone, wantSub: "clone",
			wantNorm: []string{"git", "clone", "git@github.com:MyOrg/MyRepo.git"},
			wantURL:  "git@github.com:MyOrg/MyRepo.git", wantOwn: "github.com/myorg",
		},
		{
			name: "git clone local path", tool: "git",
			args:    []string{"clone", "/local/path/repo", "dest"},
			wantAct: argv.ActionClone, wantSub: "clone",
			wantNorm: []string{"git", "clone", "/local/path/repo", "dest"},
			wantURL:  "/local/path/repo", wantDest: "dest", wantOwn: "",
		},
		{
			name: "git submodule add", tool: "git",
			args:    []string{"submodule", "add", "-b", "main", "https://github.com/Sub/Mod.git", "vendor/mod"},
			wantAct: argv.ActionSubmodule, wantSub: "submodule",
			wantNorm: []string{"git", "submodule", "add", "-b", "main", "https://github.com/Sub/Mod.git", "vendor/mod"},
			wantURL:  "https://github.com/Sub/Mod.git", wantDest: "vendor/mod", wantOwn: "github.com/sub",
		},
		{
			name: "git submodule update", tool: "git",
			args:    []string{"submodule", "update", "--init"},
			wantAct: argv.ActionSubmodule, wantSub: "submodule",
			wantNorm: []string{"git", "submodule", "update", "--init"},
		},
		{
			name: "gh repo clone shorthand", tool: "gh",
			args:    []string{"repo", "clone", "owner/repo", "target"},
			wantAct: argv.ActionGHRepoClone, wantSub: "repo clone",
			wantNorm: []string{"gh", "repo", "clone", "owner/repo", "target"},
			wantURL:  "owner/repo", wantDest: "target", wantOwn: "github.com/owner",
		},
		{
			name: "gh repo clone with hostname and upstream", tool: "gh",
			args:    []string{"--hostname", "github.example.com", "repo", "clone", "-u", "upstream", "https://github.example.com/Team/App.git"},
			wantAct: argv.ActionGHRepoClone, wantSub: "repo clone",
			wantNorm: []string{"gh", "repo", "clone", "-u", "upstream", "https://github.example.com/Team/App.git"},
			wantURL:  "https://github.example.com/Team/App.git", wantOwn: "github.example.com/team",
		},
		{
			name: "npm install", tool: "npm", args: []string{"install", "lodash"},
			wantAct: argv.ActionInstall, wantSub: "install", wantNorm: []string{"npm", "install", "lodash"},
		},
		{
			name: "npm typo alias isntall", tool: "npm", args: []string{"isntall", "left-pad"},
			wantAct: argv.ActionInstall, wantSub: "isntall", wantNorm: []string{"npm", "isntall", "left-pad"},
		},
		{
			name: "npm prefix ci", tool: "npm", args: []string{"--prefix", "/app", "ci"},
			wantAct: argv.ActionInstall, wantSub: "ci", wantNorm: []string{"npm", "ci"},
		},
		{
			name: "npm exec", tool: "npm", args: []string{"exec", "eslint"},
			wantAct: argv.ActionExec, wantSub: "exec", wantNorm: []string{"npm", "exec", "eslint"},
		},
		{
			name: "npm create", tool: "npm", args: []string{"create", "vite@latest"},
			wantAct: argv.ActionExec, wantSub: "create", wantNorm: []string{"npm", "create", "vite@latest"},
		},
		{
			name: "npm init with package", tool: "npm", args: []string{"init", "react-app", "my-app"},
			wantAct: argv.ActionExec, wantSub: "init", wantNorm: []string{"npm", "init", "react-app", "my-app"},
		},
		{
			name: "pnpm add", tool: "pnpm", args: []string{"add", "zod"},
			wantAct: argv.ActionInstall, wantSub: "add", wantNorm: []string{"pnpm", "add", "zod"},
		},
		{
			name: "pnpm -C update", tool: "pnpm", args: []string{"-C", "/app", "update"},
			wantAct: argv.ActionInstall, wantSub: "update", wantNorm: []string{"pnpm", "update"},
		},
		{
			name: "pnpm dlx", tool: "pnpm", args: []string{"dlx", "cowsay"},
			wantAct: argv.ActionExec, wantSub: "dlx", wantNorm: []string{"pnpm", "dlx", "cowsay"},
		},
		{
			name: "yarn bare defaults to install", tool: "yarn", args: nil,
			wantAct: argv.ActionInstall, wantSub: "install", wantNorm: []string{"yarn"},
		},
		{
			name: "yarn cwd only defaults to install", tool: "yarn", args: []string{"--cwd", "/app"},
			wantAct: argv.ActionInstall, wantSub: "install", wantNorm: []string{"yarn"},
		},
		{
			name: "yarn add", tool: "yarn", args: []string{"add", "react"},
			wantAct: argv.ActionInstall, wantSub: "add", wantNorm: []string{"yarn", "add", "react"},
		},
		{
			name: "yarn dlx", tool: "yarn", args: []string{"dlx", "degit"},
			wantAct: argv.ActionExec, wantSub: "dlx", wantNorm: []string{"yarn", "dlx", "degit"},
		},
		{
			name: "bun add alias", tool: "bun", args: []string{"a", "h3"},
			wantAct: argv.ActionInstall, wantSub: "a", wantNorm: []string{"bun", "a", "h3"},
		},
		{
			name: "bun x", tool: "bun", args: []string{"x", "vite"},
			wantAct: argv.ActionExec, wantSub: "x", wantNorm: []string{"bun", "x", "vite"},
		},
		{
			name: "pip install", tool: "pip", args: []string{"install", "requests"},
			wantAct: argv.ActionInstall, wantSub: "install", wantNorm: []string{"pip", "install", "requests"},
		},
		{
			name: "pip index download", tool: "pip", args: []string{"-i", "https://pypi.org/simple", "download", "flask"},
			wantAct: argv.ActionInstall, wantSub: "download", wantNorm: []string{"pip", "download", "flask"},
		},
		{
			name: "pip3 wheel", tool: "pip3", args: []string{"wheel", "."},
			wantAct: argv.ActionInstall, wantSub: "wheel", wantNorm: []string{"pip3", "wheel", "."},
		},
		{
			name: "uv sync", tool: "uv", args: []string{"sync"},
			wantAct: argv.ActionInstall, wantSub: "sync", wantNorm: []string{"uv", "sync"},
		},
		{
			name: "uv pip install", tool: "uv", args: []string{"-p", "3.12", "pip", "install", "pytest"},
			wantAct: argv.ActionInstall, wantSub: "pip install", wantNorm: []string{"uv", "pip", "install", "pytest"},
		},
		{
			name: "uv tool install", tool: "uv", args: []string{"tool", "install", "black"},
			wantAct: argv.ActionInstall, wantSub: "tool install", wantNorm: []string{"uv", "tool", "install", "black"},
		},
		{
			name: "uv tool run", tool: "uv", args: []string{"tool", "run", "ruff"},
			wantAct: argv.ActionExec, wantSub: "tool run", wantNorm: []string{"uv", "tool", "run", "ruff"},
		},
		{
			name: "uv run with ephemeral dep", tool: "uv", args: []string{"run", "--with", "requests", "script.py"},
			wantAct: argv.ActionExec, wantSub: "run", wantNorm: []string{"uv", "run", "--with", "requests", "script.py"},
		},
		{
			name: "uv run with equals from", tool: "uv", args: []string{"run", "--from=pkg", "cmd"},
			wantAct: argv.ActionExec, wantSub: "run", wantNorm: []string{"uv", "run", "--from=pkg", "cmd"},
		},
		{
			name: "poetry -C add", tool: "poetry", args: []string{"-C", "/app", "add", "httpx"},
			wantAct: argv.ActionInstall, wantSub: "add", wantNorm: []string{"poetry", "add", "httpx"},
		},
		{
			name: "poetry directory update", tool: "poetry", args: []string{"--directory", "/app", "update"},
			wantAct: argv.ActionInstall, wantSub: "update", wantNorm: []string{"poetry", "update"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := argv.Classify(tc.tool, tc.args)
			if !got.Guarded {
				t.Fatalf("Classify(%q, %v).Guarded = false, want true", tc.tool, tc.args)
			}
			if got.ActionKind != tc.wantAct {
				t.Errorf("ActionKind = %q, want %q", got.ActionKind, tc.wantAct)
			}
			if got.Subcommand != tc.wantSub {
				t.Errorf("Subcommand = %q, want %q", got.Subcommand, tc.wantSub)
			}
			if !slices.Equal(got.NormalizedCmd, tc.wantNorm) {
				t.Errorf("NormalizedCmd = %v, want %v", got.NormalizedCmd, tc.wantNorm)
			}
			if got.CloneURL != tc.wantURL {
				t.Errorf("CloneURL = %q, want %q", got.CloneURL, tc.wantURL)
			}
			if got.CloneDestDir != tc.wantDest {
				t.Errorf("CloneDestDir = %q, want %q", got.CloneDestDir, tc.wantDest)
			}
			if got.Owner != tc.wantOwn {
				t.Errorf("Owner = %q, want %q", got.Owner, tc.wantOwn)
			}
		})
	}
}

func TestClassifyDoesNotMutateArgs(t *testing.T) {
	args := []string{"-C", "/tmp/repo", "clone", "https://github.com/Org/Repo.git", "out"}
	orig := slices.Clone(args)

	res := argv.Classify("git", args)
	if !slices.Equal(args, orig) {
		t.Fatalf("Classify mutated args: got %v, want %v", args, orig)
	}
	res.RawArgv[1] = "changed"
	if args[0] != "-C" {
		t.Fatalf("mutating RawArgv affected caller args: %v", args)
	}
}

func TestExtractOwner(t *testing.T) {
	cases := []struct {
		raw       string
		shorthand bool
		want      string
	}{
		{raw: "https://github.com/Acme/Repo.git", want: "github.com/acme"},
		{raw: "http://GitLab.Example.com:8443/Group/Project", want: "gitlab.example.com/group"},
		{raw: "ssh://git@github.com:22/Org/Service.git", want: "github.com/org"},
		{raw: "git://git.example.com/Team/Lib.git", want: "git.example.com/team"},
		{raw: "https://[::1]:8080/Local/Repo.git", want: "[::1]/local"},
		{raw: "git@github.com:Owner/Repo.git", want: "github.com/owner"},
		{raw: "git" + "@gitlab.example.com:/Group/Sub.git", want: "gitlab.example.com/group"},
		{raw: "  https://github.com/Space/Repo.git  ", want: "github.com/space"},
		{raw: "Owner/Repo", shorthand: true, want: "github.com/owner"},
		{raw: "Owner/Repo.git", shorthand: true, want: "github.com/owner"},
		{raw: "Owner/Repo", shorthand: false, want: ""},
		{raw: "/abs/local/repo", shorthand: true, want: ""},
		{raw: "./rel/repo", shorthand: true, want: ""},
		{raw: "../parent/repo", shorthand: true, want: ""},
		{raw: "~/home/repo", shorthand: true, want: ""},
		{raw: "", shorthand: true, want: ""},
		{raw: "https://github.com/bad url/repo", shorthand: true, want: ""},
		{raw: "file:///tmp/repo", shorthand: true, want: ""},
		{raw: "ftp://example.com/org/repo", shorthand: true, want: ""},
		{raw: "https://github.com", shorthand: true, want: ""},
		{raw: "https://github.com/onlyone", shorthand: true, want: ""},
		{raw: "git@github.com", shorthand: true, want: ""},
		{raw: "Owner/.git", shorthand: true, want: ""},
		{raw: "Owner/a/b", shorthand: true, want: ""},
		{raw: `Owner\Repo`, shorthand: true, want: ""},
	}

	for _, tc := range cases {
		got := argv.ExtractOwner(tc.raw, tc.shorthand)
		if got != tc.want {
			t.Errorf("ExtractOwner(%q, %v) = %q, want %q", tc.raw, tc.shorthand, got, tc.want)
		}
	}
}
