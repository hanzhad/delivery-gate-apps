# destructive-cmd-guard

Denies catastrophic destructive shell commands across nested wrappers and unclosed quotes.

## What It Blocks

- Recursive forced deletion of `/`, `/*`, or `~` (for example `rm -rf /`).
- Filesystem creation on block devices (`mkfs.*` or `mkfs -t ... /dev/...`).
- Filesystem signature wipes on block devices (`wipefs ... /dev/...`).
- Raw writes to block devices (`dd ... of=/dev/...`).
- Shell fork bombs with any function name.

## Install

```sh
delivery-gate app install -g destructive-cmd-guard
```
