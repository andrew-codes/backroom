#!/usr/bin/env python3
"""Fail if a workflow that fork code can reach runs a job on a self-hosted runner.

Self-hosted runners on a public repository must never run code from a fork.
Only `push`, `workflow_dispatch` and `schedule` are safe triggers. Any other
trigger (pull_request, pull_request_target, workflow_call, workflow_run,
issue_comment, ...) can be started or reached by fork activity, so a self-hosted
job in a workflow with any other trigger is an error.

A job is treated as self-hosted when its `runs-on`:
  * contains the label `self-hosted`, or any label listed in SELF_HOSTED_LABELS
    (the labels backroom registers its own runners with), or
  * uses a `group:` key (runner groups only contain self-hosted or larger runners), or
  * is a `${{ ... }}` expression, because that cannot be proven hosted. The one
    exception is `${{ matrix.<key> }}` with literal values in the job's own
    matrix: each value is checked as if it were written in `runs-on`.

Exit status is 0 when clean, 1 when violations were found, 2 on a usage or
parse error.
"""

from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path
from typing import Any, Iterable

try:
    import yaml
except ImportError:  # pragma: no cover - exercised only on a bare interpreter
    sys.stderr.write("PyYAML is required: python3 -m pip install pyyaml\n")
    raise SystemExit(2)

# Triggers that fork activity cannot start. Every other trigger is treated as fork-reachable.
SAFE_TRIGGERS = frozenset({"push", "workflow_dispatch", "schedule"})

# Labels that identify backroom's own runners, in addition to `self-hosted`.
SELF_HOSTED_LABELS = ("self-hosted", "backroom-windows-hyperv", "backroom-linux-kvm", "backroom-macos-applevz")

EXPRESSION = re.compile(r"\$\{\{.*?\}\}", re.DOTALL)
MATRIX_REFERENCE = re.compile(r"^\$\{\{\s*matrix\.([A-Za-z_][A-Za-z0-9_-]*)\s*\}\}$")


def matrix_values(job: dict[Any, Any], key: str) -> list[str] | None:
    """Return every value `matrix.<key>` can take, or None if it cannot be known statically."""
    strategy = job.get("strategy")
    matrix = strategy.get("matrix") if isinstance(strategy, dict) else None
    if not isinstance(matrix, dict):
        return None
    values: list[str] = []
    axis = matrix.get(key)
    if isinstance(axis, list):
        values.extend(str(item) for item in axis)
    elif axis is not None:
        return None  # an expression such as fromJSON(...) cannot be resolved
    for entry in matrix.get("include") or []:
        if isinstance(entry, dict) and key in entry:
            values.append(str(entry[key]))
    return values or None


def triggers(workflow: dict[Any, Any]) -> set[str]:
    """Return trigger names. PyYAML reads the key `on` as the boolean True."""
    on = workflow.get("on", workflow.get(True))
    if isinstance(on, str):
        return {on}
    if isinstance(on, list):
        return {str(item) for item in on}
    if isinstance(on, dict):
        return {str(key) for key in on}
    return set()


def labels_of(runs_on: Any) -> tuple[list[str], bool]:
    """Return (labels, uses_group_or_expression) for a runs-on value."""
    if runs_on is None:
        return [], False
    if isinstance(runs_on, str):
        return [runs_on], False
    if isinstance(runs_on, list):
        return [str(item) for item in runs_on], False
    if isinstance(runs_on, dict):
        labels = runs_on.get("labels", [])
        if isinstance(labels, str):
            labels = [labels]
        return [str(item) for item in labels], "group" in runs_on
    return [str(runs_on)], False


def job_problem(job: Any) -> str | None:
    if not isinstance(job, dict):
        return None
    labels, has_group = labels_of(job.get("runs-on"))
    if has_group:
        return "runs-on uses a runner group"
    for label in labels:
        if EXPRESSION.search(label):
            reference = MATRIX_REFERENCE.match(label.strip())
            resolved = matrix_values(job, reference.group(1)) if reference else None
            if resolved is None:
                return f"runs-on is an expression ({label.strip()}), which cannot be proven hosted"
            for value in resolved:
                if value.strip().lower() in SELF_HOSTED_LABELS or EXPRESSION.search(value):
                    return f"runs-on matrix value '{value.strip()}' targets a self-hosted runner"
        elif label.strip().lower() in SELF_HOSTED_LABELS:
            return f"runs-on targets the self-hosted label '{label.strip()}'"
    return None


def check_file(path: Path) -> list[str]:
    try:
        workflow = yaml.safe_load(path.read_text(encoding="utf-8"))
    except yaml.YAMLError as error:
        raise ValueError(f"{path}: invalid YAML: {error}") from error
    if not isinstance(workflow, dict):
        return []

    reachable = sorted(triggers(workflow) - SAFE_TRIGGERS)
    if not reachable:
        return []

    violations = []
    jobs = workflow.get("jobs") or {}
    for name, job in jobs.items():
        problem = job_problem(job)
        if problem:
            violations.append(
                f"{path}: job '{name}' {problem}, but the workflow runs on {', '.join(reachable)}. "
                "Self-hosted jobs must only run on push to protected branches or workflow_dispatch."
            )
    return violations


def workflow_files(root: Path) -> Iterable[Path]:
    directory = root / ".github" / "workflows"
    if not directory.is_dir():
        return []
    return sorted([*directory.glob("*.yml"), *directory.glob("*.yaml")])


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("root", nargs="?", default=".", help="repository root (default: current directory)")
    args = parser.parse_args(argv)

    violations: list[str] = []
    try:
        files = list(workflow_files(Path(args.root)))
        for path in files:
            violations.extend(check_file(path))
    except ValueError as error:
        sys.stderr.write(f"{error}\n")
        return 2

    for violation in violations:
        sys.stderr.write(f"ERROR {violation}\n")
    if violations:
        return 1
    print(f"OK: {len(files)} workflow file(s) checked, no self-hosted job is reachable from a fork pull request.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
