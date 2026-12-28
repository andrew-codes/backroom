# 0082 - One open winget request at a time

Status: accepted. Refines 0056.

- Ask: releases do not pile up requests with the winget-pkgs moderators.
- Cause: the winget job ran `wingetcreate submit` on every release and never looked for an earlier request. With 1.3.0 still in review, the 1.3.1 release opened a second one.
- Decision: right before the send, `scripts/find-open-winget-request.sh` searches winget-pkgs for open pull requests with `andrew-codes.backroom` in the title. If it finds one, the job skips the send, succeeds and writes a notice with the links and the way to send that version later.
- Any open request counts, whoever opened it: a second one waits for the same moderators.
- The filter compares whole names, because GitHub's title search also returns longer ones (`Zen-Team.Zen-Browser` finds `Zen-Team.Zen-Browser.Twilight`). All 300 of the newest titles read on 2026-12-27 named their package.
- A failed or unfinished search fails the job before the send. Re-running that job is safe; a wrong "none open" adds to the pile.
- A skipped version is not queued. The next release, or a manual store run once no request is open, sends one.
- The search needs no key and runs in the no-key test of `windows-packages.yml`, so a change to it meets the real GitHub answer.

## Not chosen

- Listing the open pull requests: winget-pkgs had 9,053 open, about 90 calls per release.
- Moving the open request to the newer version: that changes a request while a moderator can be reading it. A person can still do it by hand.
- Closing the older request and opening a new one: it loses the place in the queue.
