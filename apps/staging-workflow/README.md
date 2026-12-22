# staging-workflow

Manages staging branch lifecycles, rollup pull request verification, and direct-push protection.

## Why It Helps

Lets teams merge related feature slices into a staging branch safely and verify every commit before promoting to the default branch.

## What It Provides

- MCP tools to start, inspect, sync, promote, and close staging branches.
- Merge-gate checks that block promotion when unverified commits appear.
- Push guards that prevent direct pushes, force pushes, `--all`, or `--mirror` to active staging branches.

## Install

```sh
delivery-gate app install staging-workflow
```
