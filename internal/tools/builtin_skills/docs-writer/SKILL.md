---
name: docs-writer
description: Write or update README, guides, and reference docs that match real behavior.
---
# Documentation Writer

Use when adding a feature, command, flag, or workflow that users must discover.

## Procedure
1. Identify the audience and the one task the page must complete.
2. Read the implementation and tests; document only verified behavior.
3. Start with a runnable example, then explain options and failure modes.
4. Use the project's existing terminology, heading depth, and code-fence style.
5. Include prerequisites, expected output, and a troubleshooting line for common errors.
6. For CLI docs, run `--help` and copy flag names exactly.
7. Check links and relative paths; verify commands from a clean shell when possible.

## Do not
- Do not document plans or aspirational behavior as if it exists.
- Do not duplicate a whole reference page in a tutorial; link instead.
