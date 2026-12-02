# 0020 - Installable skills folder

Status: accepted (captain intent for issue 3).

- Folder: `installable_skills/` at the repo root holds guides for agents that USE backroom. One folder per task: `test-desktop-app`, `parallel-guests`, `teardown`, `author-config`. Each has only a `SKILL.md` (front matter `name` and `description`, then runnable steps, then a `Verified on` section). A skill folder is self-contained because the `skills` package copies only that folder: nothing in it may link outside it or name a repo path such as `docs/` or `scripts/` (use an absolute GitHub URL), and a test enforces this.
- Why not `agent-docs/`: that tree is for contributors changing backroom. Installing it into another project would load contributor rules into the wrong agent.
- Why not `docs/`: `docs/` is the human site and must not carry agent material. The guides are linked from `docs/` only as a pointer, never copied.
- Why not `.claude/skills/` or `.agents/skills/`: those are skills used to develop backroom itself. Keeping them apart lets a user copy `installable_skills/<task>/` into their own project's skills directory without dragging along our development skills.
- Start here: `installable_skills/README.md` has the table of tasks. `llms.txt` at the repo root follows the llms.txt convention and links every guide by a relative path. A test or link check must keep those paths resolving.
- Each `SKILL.md` stands alone: it repeats the backend and guest matrix instead of linking a shared file, because a copied folder must still work. When a command or limit changes, update every `SKILL.md` that states it in the same commit.
- Accuracy rule: every command in a guide has been run against a real guest. Say in the PR what ran live and what did not (macOS guests, Windows guests and Hyper-V need images or a Windows host).
- Markdown in the folder is linted by `make docs-lint` (`.markdownlint-cli2.yaml` globs).
- Windows guests: the guides are Linux-first. Each `SKILL.md` has an "On a Windows guest" section, and each `SKILL.md` carries its own "Verified on" row, kept identical to the table in `installable_skills/README.md`. Rows stay `not yet verified` until a run of `scripts/verify-guides-windows.sh` against a real guest is pasted in.
