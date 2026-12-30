---
name: frontend-ui-verify
description: Implement and verify frontend UI changes in a real browser: render checks, interaction clicks, accessibility, responsive layout, and screenshots.
version: "1.0.0"
globs:
  - "**/*.tsx"
  - "**/*.jsx"
  - "**/*.vue"
  - "**/*.svelte"
  - "**/*.css"
  - "**/*.scss"
  - "**/*.html"
paths:
  - "web/"
  - "frontend/"
  - "ui/"
  - "src/components/"
allowed-tools:
  - read_file
  - edit_file
  - multi_edit
  - write_file
  - grep
  - glob
  - bash
  - diagnostics
  - browser_open
  - browser_screenshot
  - browser_observe
  - browser_click
  - browser_type
---
# Frontend UI Verify

Use when changing frontend UI, CSS, layout, components, or when the user asks to verify a page renders and works in the browser.

## Procedure
1. Identify the route, component, and user-visible behavior changed; read the component and its styles.
2. Implement the smallest change consistent with existing design tokens and component patterns.
3. Start or reuse the local dev server and open the page in the browser.
4. Observe the rendered DOM and take screenshots at desktop and narrow mobile widths.
5. Exercise the primary interaction: click, type, submit, open/close, keyboard focus, and disabled/loading states.
6. Check console/runtime errors, accessibility basics (labels, focus order, contrast), and loading/empty/error states.
7. Run the frontend test/build checks and report screenshots, interactions verified, and remaining visual risks.

## Verification
- Verify in a real browser; a successful build alone is not visual proof.
- Confirm no horizontal overflow, clipped text, or broken focus on narrow widths.
- Capture evidence for both the changed state and at least one edge state.

## Output contract
- Changed files, browser checks performed, screenshot/observation evidence, test/build results.

## Do not
- Do not claim a UI renders correctly without loading it in the browser.
- Do not hardcode secrets or user-specific URLs into frontend code.
