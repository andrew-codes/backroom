# 0076 - Status lives on one page, and the README serves people and agents

Status: accepted.

- Ask: a README whose status can be scanned, docs a reader can follow for their own OS, and no `AGENTS.md` link in the README.
- `docs/status/index.md`, titled "What works today", is the one place that says which host, backend and guest combinations work, with the known limits and what differs on a Windows guest. `installable_skills/README.md` keeps only the record of runs of the skill guides.
- The README shows a host by guest table that summarizes that page. Change both together.
- Verified means a run on a real host is on record, and the status page cites its date, release or commit and how it ran. A run of a stand-in, or a claim with no record, is Supported. Do not mark a combination Verified from code or documentation alone.
- The README is read by people and agents. It does not link `AGENTS.md`, which is for agents only. The contributor guide is the root `CONTRIBUTING.md`.
- The README has no install or quick start section, since it cannot cover three hosts well. Each host has its own guide under `docs/getting-started/`, and `getting-started/index.md` says how often each stage runs.
- Asides use GitHub alerts (`> [!NOTE]`). A static site built from `docs/` has to render them.
