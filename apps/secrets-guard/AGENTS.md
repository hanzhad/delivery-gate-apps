# secrets-guard Rules

`secrets-guard` is a declarative guard that blocks tool access to `.env`, `.env.*`, `*.pem`, and `*.key` files.

## Rules

- Do not read, edit, or print `.env`, `.env.local`, `.env.production`, `*.pem`, or `*.key` files.
- Use `.env.example`, `.env.sample`, and `.env.template` for non-secret template values.
- Ask the owner to manage secret files directly when local credential changes are required.
