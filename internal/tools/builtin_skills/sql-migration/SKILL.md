---
name: sql-migration
description: Change database schemas safely with reversible, online-friendly migrations.
---
# SQL Migration

Use for schema changes, index changes, or data backfills.

## Procedure
1. Identify the database engine and version; behavior differs (SQLite, PostgreSQL, MySQL).
2. Write forward and rollback migrations. Keep each migration small and single-purpose.
3. Use expand/contract for zero-downtime changes: add nullable column, backfill in batches, switch reads, then enforce.
4. Make backfills resumable and rate-limited. Log progress and failures.
5. Add indexes concurrently where the engine supports it; estimate lock time.
6. Test on a copy with production-like row counts; measure duration.
7. Verify constraints, defaults, and nullability match the application's expectations.
8. Never edit an already-applied migration in shared environments.

## Safety
- Take a backup or snapshot before destructive changes.
- Use transactions where supported; know which DDL auto-commits.
- Provide a query to detect partially migrated rows.
