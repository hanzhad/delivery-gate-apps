# host-tools-guard

Asks for confirmation before running mutating or ambiguous `sudo`, `wsl` root, `winget`, or `choco` commands on the host.

## Why It Helps

Prevents unexpected host package installs and privilege escalations while allowing vetted read-only inspections and safe container `ado exec` calls.

## How It Works

- Executable Go guard triggered on shell execution tool calls.
- Parses command segments, shell wrappers (`bash`/`sh -c`, `pwsh`), and `shell_exec` arguments.
- Fails closed to `ask` on unclosed quotes, ambiguous parse contexts, encoded PowerShell commands, backtick obfuscation, or invalid options.
- Allows strict read-only discovery (`where.exe`, `Get-Command`, `which`, `echo`), read-only `winget`/`choco` (`list`, `--version`), vetted standalone `sudo -n` inspections, and single-segment `ado exec` / `devcontainer-orchestrator exec` commands.

## Configuration

Enable `host-tools-guard` globally in `$DELIVERY_GATE_HOME/config.json` or per repository in `.delivery-gate/config.json`:

```json
{
  "version": 4,
  "apps": {
    "host-tools-guard": {
      "options": {
        "allow_sudo_prefixes": [
          "/usr/local/bin/ci-runners status"
        ]
      }
    }
  }
}
```
