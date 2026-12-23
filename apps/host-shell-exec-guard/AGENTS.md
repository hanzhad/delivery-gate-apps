# host-shell-exec-guard Rules

`host-shell-exec-guard` guards agent `exec` calls against dangerous network one-liners, obfuscated execution, Windows LOLBins, and shell environment mutations.

## Rules

- Do not run pipe-to-shell network one-liners (`curl | sh`, `wget | bash`, `irm | iex`, `iwr | iex`) from agent exec tools (`TH-301`, `TH-302`, `TH-303`).
- Do not run obfuscated or encoded execution commands (`powershell -enc`, `base64 -d | sh`, `FromBase64String`) from agent exec tools (`TH-304`).
- Do not execute `eval "$(curl ...)"` or process-substitution remote scripts without owner confirmation (`TH-302`).
- Do not run `mshta` remote URLs or `bitsadmin /transfer` from agent exec tools (`TH-312`).
- Do not mutate `LD_PRELOAD`, `NODE_OPTIONS`, `export PATH=`, `alias`, `typeset`, `declare`, or `Set-Item Env:` without review (`TH-311`).
- Never return `rewrite` for network one-liners or obfuscated commands.
- Keep `exec_only` scoping strict so file edits, pull request descriptions, and docs never trigger findings.
- Read `HYGIENE.md` for out-of-scope OS and browser vectors (`Win+R` ClickFix, `TH-305`, `TH-306`, `TH-313`).
