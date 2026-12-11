---
name: dependency-upgrade
description: Upgrade dependencies with a controlled diff and a verified rollback path.
---
# Dependency Upgrade

Use when bumping a library, toolchain, or transitive dependency.

## Procedure
1. Record the current version and why the upgrade is needed (security, feature, compatibility).
2. Read the upstream changelog for breaking changes and migration notes.
3. Upgrade one dependency at a time; keep the lock file diff reviewable.
4. Run the full test suite plus build and vet. Pay attention to deprecation warnings.
5. Check binary size and startup time if the dependency is on a hot path.
6. For Go, run `go mod tidy`, `go vet ./...`, and `go test ./...`; inspect `go mod graph` for unexpected major versions.
7. Document the new minimum version and any code changes required.
8. If tests fail, revert first, then isolate the incompatibility with a minimal reproduction.

## Do not
- Do not upgrade a major version without reading its migration guide.
- Do not mix a dependency bump with feature work in the same commit.
