"""Tests for check_self_hosted_workflows.py. Run: python3 -m unittest discover -s runners/tools"""

import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).parent))
import check_self_hosted_workflows as check  # noqa: E402


def run(workflow: str) -> int:
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp) / ".github" / "workflows"
        directory.mkdir(parents=True)
        (directory / "w.yml").write_text(textwrap.dedent(workflow), encoding="utf-8")
        return check.main([tmp])


class CheckSelfHostedWorkflows(unittest.TestCase):
    def test_hosted_job_on_pull_request_passes(self):
        self.assertEqual(0, run("""
            on: pull_request
            jobs:
              test:
                runs-on: ubuntu-latest
                steps: [{run: echo hi}]
        """))

    def test_self_hosted_on_pull_request_fails(self):
        self.assertEqual(1, run("""
            on: pull_request
            jobs:
              test:
                runs-on: self-hosted
                steps: [{run: echo hi}]
        """))

    def test_self_hosted_label_in_list_fails(self):
        self.assertEqual(1, run("""
            on:
              pull_request:
                branches: [main]
            jobs:
              test:
                runs-on: [windows-latest, self-hosted, x64]
                steps: [{run: echo hi}]
        """))

    def test_backroom_runner_label_fails(self):
        self.assertEqual(1, run("""
            on: [push, pull_request]
            jobs:
              hyperv:
                runs-on: backroom-windows-hyperv
                steps: [{run: echo hi}]
        """))

    def test_pull_request_target_fails(self):
        self.assertEqual(1, run("""
            on: pull_request_target
            jobs:
              test:
                runs-on: {labels: [self-hosted]}
                steps: [{run: echo hi}]
        """))

    def test_runner_group_fails(self):
        self.assertEqual(1, run("""
            on: pull_request
            jobs:
              test:
                runs-on: {group: lab}
                steps: [{run: echo hi}]
        """))

    def test_expression_fails(self):
        self.assertEqual(1, run("""
            on: pull_request
            jobs:
              test:
                runs-on: ${{ matrix.os }}
                steps: [{run: echo hi}]
        """))

    def test_self_hosted_on_push_and_dispatch_passes(self):
        self.assertEqual(0, run("""
            on:
              push:
                branches: [main]
              workflow_dispatch:
            jobs:
              hyperv:
                runs-on: [self-hosted, backroom-windows-hyperv]
                steps: [{run: echo hi}]
        """))

    def test_matrix_of_hosted_labels_on_pull_request_passes(self):
        self.assertEqual(0, run("""
            on: pull_request
            jobs:
              test:
                runs-on: ${{ matrix.os }}
                strategy:
                  matrix:
                    os: [ubuntu-latest, macos-latest, windows-latest]
                steps: [{run: echo hi}]
        """))

    def test_matrix_containing_self_hosted_label_fails(self):
        self.assertEqual(1, run("""
            on: pull_request
            jobs:
              test:
                runs-on: ${{ matrix.os }}
                strategy:
                  matrix:
                    os: [ubuntu-latest]
                    include:
                      - os: backroom-windows-hyperv
                steps: [{run: echo hi}]
        """))

    def test_matrix_from_json_fails(self):
        self.assertEqual(1, run("""
            on: pull_request
            jobs:
              test:
                runs-on: ${{ matrix.os }}
                strategy:
                  matrix:
                    os: ${{ fromJSON(needs.plan.outputs.os) }}
                steps: [{run: echo hi}]
        """))

    def test_self_hosted_on_workflow_call_fails(self):
        self.assertEqual(1, run("""
            on: [push, workflow_call]
            jobs:
              hyperv:
                runs-on: [self-hosted, backroom-windows-hyperv]
                steps: [{run: echo hi}]
        """))

    def test_self_hosted_on_workflow_run_fails(self):
        self.assertEqual(1, run("""
            on: [push, workflow_run]
            jobs:
              hyperv:
                runs-on: [self-hosted, backroom-windows-hyperv]
                steps: [{run: echo hi}]
        """))

    def test_self_hosted_on_issue_comment_fails(self):
        self.assertEqual(1, run("""
            on: [push, issue_comment]
            jobs:
              hyperv:
                runs-on: [self-hosted, backroom-windows-hyperv]
                steps: [{run: echo hi}]
        """))

    def test_self_hosted_on_pull_request_review_fails(self):
        self.assertEqual(1, run("""
            on: [push, pull_request_review]
            jobs:
              hyperv:
                runs-on: [self-hosted, backroom-windows-hyperv]
                steps: [{run: echo hi}]
        """))

    def test_self_hosted_on_pull_request_review_comment_fails(self):
        self.assertEqual(1, run("""
            on: [push, pull_request_review_comment]
            jobs:
              hyperv:
                runs-on: [self-hosted, backroom-windows-hyperv]
                steps: [{run: echo hi}]
        """))

    def test_self_hosted_on_issues_fails(self):
        self.assertEqual(1, run("""
            on: [push, issues]
            jobs:
              hyperv:
                runs-on: [self-hosted, backroom-windows-hyperv]
                steps: [{run: echo hi}]
        """))

    def test_self_hosted_on_schedule_passes(self):
        self.assertEqual(0, run("""
            on:
              schedule:
                - cron: "0 0 * * *"
            jobs:
              hyperv:
                runs-on: [self-hosted, backroom-windows-hyperv]
                steps: [{run: echo hi}]
        """))

    def test_invalid_yaml_is_an_error(self):
        self.assertEqual(2, run("on: [unclosed"))


if __name__ == "__main__":
    unittest.main()
