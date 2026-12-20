# ssh-guard Rules

`ssh-guard` is a declarative guard that blocks tool access to `~/.ssh/**` and `.ssh/**` paths.

## Rules

- Do not read, edit, copy, or inspect private keys or configuration files inside `~/.ssh` or `.ssh`.
- Plain `ssh` CLI invocations remain allowed when they do not reference `~/.ssh` or `.ssh` paths directly.
- Ask the owner to perform any required SSH key or configuration changes directly.
