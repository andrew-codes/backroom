# 0004 - CLI output, docs split, CI

Status: accepted.

- CLI uses cobra. Global `--output json|text`; JSON is for agents and is a stable interface.
- Human docs in `docs/` use front matter (`title`, `order`) and relative links so a static site generator can consume them later. No site is built yet.
- Agent docs live in `agent-docs/`, with `AGENTS.md` as a short entry point and `CLAUDE.md` importing it.
- CI runs on pull requests to `main`. Workflow steps call `make` targets. Actions are pinned to commit SHAs.
- Coverage goes to Codecov using the `CODECOV_TOKEN` secret; the upload never fails a PR.
- MIT licensed.
