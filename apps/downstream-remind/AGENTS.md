# downstream-remind Rules

`downstream-remind` emits an advisory reminder when changed files match configured glob patterns.

## Rules

- Configure `options.when_any_files_match` and `options.message` under `apps.downstream-remind.hooks`.
- Review the advisory reminder output after `open_pr` and update affected downstream consumers.
- Keep `downstream-remind` advisory; do not expect this hook to block pull requests.
