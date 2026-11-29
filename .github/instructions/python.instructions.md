---
name: "Python Environment & Coding Instructions"
description: "Use when working with Python code, environments, dependencies, or scripts in this project."
applyTo: "**/*.py"
---

# Python Environment & Execution Guidelines

- **Devcontainer Environment Isolation**: If a `.devcontainer` folder or `devcontainer.json` is present in the workspace, do **not** attempt to create or use a Python virtual environment (`venv`, `virtualenv`, etc.). The environment is already isolated at the container level. Install and execute Python packages directly using system/container Python (`pip3` / `python3`).
- **Dependencies**: Manage and install packages directly in the container environment without virtual environment wrappers when running inside a devcontainer.
- **Python Execution**: Run Python commands using the container's Python interpreter directly (`/usr/local/bin/python` or `python3`).
- **Persistent/Repeated Dependencies**: If you need to install a Python library for any repeated action (such as running tests, code diagnostics, linting, formatting, etc.), always add it permanently to either [pyproject.toml](../../pyproject.toml) or [.devcontainer/devcontainer.json](../../.devcontainer/devcontainer.json):
  - Choose `pyproject.toml` for standard project dependencies, dev dependencies, or test dependencies.
  - Choose `.devcontainer/devcontainer.json` for container setup/environment tooling.
  - **Decision Announcement**: Always announce to the user how and why you made the decision to add the library to that specific file.

# Code Style & Architecture Conventions

- **Type Safety**: Use modern Python type hints (`|` union syntax, explicit parameter and return types) for all public functions and class methods.
- **Logging over Printing**: Do not use `print()`. Always use the project logger via `from logging_utility import get_logger` and instantiate `_log = get_logger(__file__)`.
- **Exception Handling**: Log exceptions with `_log.exception("...")` inside `except` blocks to capture stack traces. Catch specific exceptions (e.g., Azure `ClientAuthenticationError`, `HttpResponseError`) before catching general `Exception`.
- **Concurrency & Event Loops**:
  - Use `threading.Event` for synchronization across threads (e.g., start/stop signals).
  - Mark background worker/publisher threads as `daemon=True`.
  - Always handle cleanup and thread joins inside `finally` blocks.
- **Testing**:
  - Write test cases using `pytest`.
  - Mark integration/end-to-end tests requiring external resources or Docker containers with `@pytest.mark.e2e`.
  - Mock external cloud services (e.g., Azure Blob Storage) at boundary methods during tests.
