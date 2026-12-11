---
name: git-hygiene
description: Keep commits reviewable and the working tree recoverable.
---
# Git Hygiene

Use before committing, rebasing, or cleaning a messy worktree.

## Procedure
1. Inspect: `git status --short`, `git diff`, `git diff --cached`, `git log --oneline -5`.
2. Separate unrelated changes. Each commit should have one reason to exist and a message that explains why.
3. Never commit secrets: check `.env`, credentials, tokens, private keys, local config.
4. Before destructive commands (`reset --hard`, `clean -fd`, `checkout --`), identify what would be lost.
5. Prefer a new commit over amending a published commit.
6. Verify the tree after commit: `git status` clean, tests still pass.
7. For branches: keep the base up to date, resolve conflicts by understanding both sides, re-run tests.

## Commit message shape
`type(scope): imperative summary` then a short body explaining the why and verification.

## Do not
- Do not force-push a shared branch without explicit approval.
- Do not rewrite history to hide a mistake that others may have pulled.
