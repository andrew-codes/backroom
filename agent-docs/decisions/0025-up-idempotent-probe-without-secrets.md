# 0024 - Idempotent up and a ready probe without secrets

Status: accepted (captain intent for issues 67 and 68). Amends 0015 and 0011.

- `up` on a running VM: `vz` `Start` now returns nil for a running VM, like `qemu` and `hyperv`. The CLI reads the status first and skips `Start` when the VM is running; text output says `(already running, left alone)`, JSON stays the plain status. Exit 0, no restart. `--wait` still runs the probe.
- Probe and secrets: `backend.ExecRequest.SkipSecrets` makes `applyExecDefaults` leave secrets unresolved. The ready probe sets it, so a missing host variable or file cannot fail it or burn its retries. `env`, `workdir` and `user` still apply to the probe. `exec` and `run` still resolve secrets on every call; resolution stays in `applyExecDefaults` only (0011).
- Provision steps never got secrets (0011), so nothing changes there. The `ready` block has no field to ask for secrets, so there is no fail-fast path to add.
- Guides: `installable_skills/` no longer tell agents to check `status` before `up` or to export secret variables for `up --wait`.
