---
name: migration
description: Move data, APIs, or configuration between versions without losing information.
---
# Migration

Use for schema changes, config format changes, API version bumps, or data backfills.

## Procedure
1. Inventory every reader and writer of the old shape. Include tests, scripts, docs, and persisted files.
2. Choose expand/migrate/contract: add the new shape, dual-read/dual-write, backfill, then remove the old path.
3. Make migrations idempotent and restartable. Record a version marker.
4. Preserve unknown fields when rewriting JSON/YAML; never silently drop user data.
5. Add a dry-run mode and log counts (rows/files changed, skipped, failed).
6. Test: fresh install, upgrade from the immediately previous version, and a partially migrated state.
7. Document rollback steps and what is irreversible.

## Do not
- Do not rewrite user files in place without a backup or temp-file rename.
- Do not assume the migration runs exactly once.
