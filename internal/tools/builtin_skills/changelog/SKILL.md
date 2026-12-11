---
name: changelog
description: Maintain a Keep a Changelog style project changelog.
---
# Changelog Maintenance

Use when a change needs a changelog entry.

## Procedure
1. Read the top of `CHANGELOG.md` and match its existing style and language.
2. Decide the section: Added / Changed / Deprecated / Removed / Fixed / Security.
3. Write one bullet per user-visible change. Lead with the capability, then the concrete behavior.
4. Mention file paths only when they help a maintainer; do not paste diffs.
5. Link related issues/PRs if the project does so.
6. Keep `[Unreleased]` first; do not renumber released sections.
7. Run a Markdown sanity check (fenced blocks balanced, no broken links).

## Do not
- Do not add entries for pure test/chore changes.
- Do not rewrite history for already released versions.
