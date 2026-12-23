# host-shell-exec-guard

Guards agent `exec` calls against dangerous network one-liners, obfuscated execution, Windows LOLBins, and shell environment mutations.

## What It Protects

- Pipe-to-shell one-liners: `curl ... | sh`, `wget ... | bash`, `irm ... | iex`, and `iwr ... | iex` (`TH-301`, `TH-302`, `TH-303`).
- Obfuscated execution: `powershell -enc`, `-EncodedCommand`, `-ExecutionPolicy Bypass`, `FromBase64String`, `base64 -d | sh`, and `certutil -urlcache`/`-decode` (`TH-304`).
- Process substitution and `eval`: `eval "$(curl ...)"`, `bash <(curl ...)`, `source <(curl ...)`, and `iex (irm ...)` (`TH-302`).
- Windows LOLBins: `mshta` with remote URLs or script schemes, and `bitsadmin /transfer` (`TH-312`).
- Shell bypass and env poisoning: `LD_PRELOAD=`, `NODE_OPTIONS=`, `DYLD_INSERT_LIBRARIES=`, `export PATH=`, `alias`, `typeset`, `declare`, and `Set-Item Env:` (`TH-311`).
- Ambiguous parses: returns `ask` when `parse_ambiguous` is `true`.

## Out-of-Scope Vectors

See [HYGIENE.md](HYGIENE.md) for OS and browser vectors outside CLI guard scope (`Win+R` ClickFix, `TH-305`, `TH-306`, `TH-313`).

## Options

- `pipe_mode`: `"deny"` (default) or `"ask"`.
- `obfuscated_mode`: `"deny"` (default) or `"ask"`.
- `eval_mode`: `"ask"` (default) or `"deny"`.
- `lolbin_mode`: `"deny"` (default) or `"ask"`.
- `env_mutation_mode`: `"ask"` (default) or `"deny"`.

## Install

```sh
delivery-gate app install -g host-shell-exec-guard
```
