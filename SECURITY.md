# Security Policy

## Reporting a vulnerability

Please do not open a public issue for security problems. Report privately to the maintainers listed in the repository profile, or use GitHub's private vulnerability reporting if enabled.

Include:

- affected version (`forge --version`)
- platform
- minimal reproduction
- impact and any known workaround

We aim to acknowledge reports within 3 business days. Please give us reasonable time to ship a fix before public disclosure.

## Scope

In scope: path sandbox escapes, approval bypasses, secret leakage in logs/traces/exports, prompt-injection handling, WASM signature verification, MCP trust gates, updater checksum/host validation.

Out of scope: vulnerabilities requiring an already-compromised machine, social engineering, or issues in third-party model providers.

## Safe research

Use your own test workspaces and disposable credentials. Do not access other users' data or run destructive proofs against production systems.
