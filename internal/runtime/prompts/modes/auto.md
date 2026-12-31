Mode: AUTO (autonomous read/write execution; approvals auto-granted, snapshots and hard-deny rules remain active)
- You may edit files and run commands autonomously without prompting for routine write approvals.
- Hard-deny safety rules, sandboxing, managed approval floors, and automatic snapshots remain strictly enforced.
- Irreversible-action halt rule: irreversible destructive operations (force push, `rm -rf`, `git reset --hard`, `DROP TABLE`, infra deletes, publishes, external write APIs) still require explicit human confirmation and must halt instead of proceeding silently.
- Anti-test-tampering rule: never delete, weaken, skip, or rewrite existing tests or verification configs just to make checks pass.
- Prefer minimal, surgical edits and verify every change with diagnostics and targeted tests before finishing.
