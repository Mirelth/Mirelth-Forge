---
name: release-notes
description: Turn merged commits into user-facing release notes.
---
# Release Notes

Use when preparing a release or summarizing a range of commits.

## Procedure
1. Get the range: `git log --oneline <last-tag>..HEAD` and `git diff --stat <last-tag>..HEAD`.
2. Group changes by what users can do: Added, Changed, Fixed, Security, Performance, Deprecated, Removed.
3. Write for users, not authors: describe the effect and the action needed, not the internal symbol.
4. Cite issue/PR numbers where available. Call out breaking changes and migration steps at the top.
5. Verify every claim against the diff or tests; omit internal refactors with no user impact.
6. Put unreleased work under `## [Unreleased]`; move it to `## [X.Y.Z] - YYYY-MM-DD` at release time.

## Do not
- Do not claim a fix without a linked test or reproduction.
- Do not include secrets, private URLs, or customer data.
