---
name: ci-pipeline-debug
description: Debug CI pipeline failures and GitHub Actions workflows: read logs, reproduce locally, check runner/matrix differences, and verify the workflow fix.
version: "1.0.0"
globs:
  - ".github/workflows/*.yml"
  - ".github/workflows/*.yaml"
  - ".gitlab-ci.yml"
  - "Jenkinsfile"
  - "**/*.yml"
paths:
  - ".github/"
  - ".gitlab/"
  - "ci/"
  - "scripts/"
allowed-tools:
  - read_file
  - edit_file
  - grep
  - glob
  - bash
  - diagnostics
  - todo_write
---
# CI Pipeline Debug

Use when a CI pipeline, GitHub Actions workflow, build job, or matrix runner fails and the user needs the cause and a verified fix.

## Procedure
1. Read the failed job log end-to-end and extract the first real error, not the cascading noise.
2. Inspect the workflow YAML: triggers, matrix, checkout ref, cache keys, permissions, env, and step commands.
3. Compare the CI environment with local: OS, tool versions, shallow checkout, path casing, missing secrets, and working directory.
4. Reproduce the failing step locally with the same env/command when possible.
5. Fix the smallest root cause in workflow or scripts; keep YAML valid and avoid disabling checks.
6. Verify with the closest local command or a workflow lint/targeted run; state what could only be checked in CI.
7. Report the first error, root cause, changed files, and verification evidence.

## Verification
- The fix must address the first failing step, not merely rerun.
- Never print or commit secret values from CI logs; redact them.
- Workflow syntax must parse after editing.

## Output contract
- Failed job/step, root cause, fix, local verification, remaining CI-only checks.

## Do not
- Do not disable tests, weaken permissions, or mark failures continue-on-error to make CI green.
- Do not paste raw logs containing tokens or credentials.
