---
name: python-packaging
description: Package, pin, and reproduce Python environments cleanly.
---
# Python Packaging

Use when adding dependencies, packaging a tool, or fixing environment drift.

## Procedure
1. Identify the target: application vs library, Python version range, OS support.
2. Declare dependencies in `pyproject.toml` with lower bounds and tested upper bounds where needed.
3. Separate runtime and dev dependencies; pin transitive versions with a lock file for applications.
4. Use a virtual environment (`python -m venv`) and never install into the system interpreter.
5. Build and test the wheel/sdist in a clean environment, not the dev checkout.
6. Check entry points, package data, and `__version__` consistency.
7. Run the test suite with `-I` when reading untrusted files, and avoid importing from the current directory accidentally.
8. Document install, upgrade, and rollback commands.

## Do not
- Do not commit virtualenvs, `.pyc`, or credentials.
- Do not use `pip install --break-system-packages` on a user machine.
