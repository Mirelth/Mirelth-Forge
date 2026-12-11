---
name: typescript-types
description: Make TypeScript types precise without fighting the compiler.
---
# TypeScript Types

Use when adding or fixing types in a TS/JS codebase.

## Procedure
1. Turn on the strictest settings the project supports; do not add `any` to silence errors.
2. Model states so invalid combinations are unrepresentable: discriminated unions over optional bags.
3. Use `unknown` at boundaries and narrow with type guards or schema validation.
4. Keep generics constrained and inferable; avoid gratuitous type parameters.
5. Prefer `readonly` and immutable updates for shared data.
6. Handle `undefined` explicitly; enable `noUncheckedIndexedAccess` when feasible.
7. Run `tsc --noEmit`, lint, and tests. Fix the root type, not the call site.
8. When migrating JS, add types gradually from the leaves inward; keep runtime behavior identical.

## Do not
- Do not use non-null assertions to bypass a real nullability bug.
- Do not export internal implementation types as public API by accident.
