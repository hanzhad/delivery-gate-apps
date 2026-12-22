# linear

Validates Linear issue references on pull requests and keeps staging plan tickets in sync.

## Why It Helps

Links pull requests directly to Linear issues so teams can track delivery without manual updates.

## Prerequisites

- Set `LINEAR_API_KEY` in your repository credentials file or environment.

## Common Options

- `teams`: allowed Linear team key prefixes (default `["*"]`).
- `default_team`: team key used when creating new plan tickets.
- `required`: require at least one valid open Linear issue reference (default `true`).

## Install

```sh
delivery-gate app install linear
```
