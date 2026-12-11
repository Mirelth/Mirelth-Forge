---
name: api-design
description: Design or review a stable public API, CLI flag, or protocol surface.
---
# API Design

Use when adding an exported Go API, CLI command/flag, JSON schema, or protocol method.

## Procedure
1. Name the caller and the single job of the API. If either is unclear, stop and clarify.
2. Prefer the smallest surface: one function, one flag, one optional field. Avoid parallel ways to do the same thing.
3. Define behavior for zero values, errors, cancellation, and concurrent use.
4. Keep compatibility: additive fields only, documented deprecation window, no silent semantic changes.
5. Validate untrusted input at the boundary and return actionable errors.
6. Write godoc/help text with one runnable example and the failure modes.
7. Add table-driven tests for valid, invalid, and boundary inputs.

## Checklist
- [ ] Error messages say what to do next.
- [ ] Defaults are safe (deny by default for destructive operations).
- [ ] The API works offline or documents its network dependency.
- [ ] Names match existing project vocabulary.
