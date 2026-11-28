# 0011 - Exec defaults and secrets

Status: accepted (captain intent for issue 6). The rest of issue 6 (provision `shell` and `user`, port ranges, mount `$VAR` and `mode`) is not covered here.

- Config: `env`, `workdir`, `user` and `secrets[]` (`name` plus one of `from_env`, `from_file`). The file holds references, never values; a secret name also in `env` fails validation.
- Persistence: `config.ExecDefaults` (`Config.ExecDefaults()`) is stored in each driver's record (`vmRecord.Exec`, `hypervRecord.Exec`, `vzstore.Spec.Exec`). It has secret references only, so `exec <name>` needs no definition file. `config.Load` makes relative `from_file` paths absolute against the definition's directory before they are stored.
- Resolution: every driver's `Exec` calls `applyExecDefaults` (`internal/backend/execdefaults.go`). Do not resolve secrets anywhere else. Precedence, lowest first: `env`, secrets, request env; request `Dir` and `User` override `workdir` and `user`. Values are read on the host at each exec through `config.SecretSource` (replace `secretSource` in tests).
- Secrets never reach disk, logs, errors or argv: they travel only in `agent.Request.Env` over the existing guest channel. Errors name the secret and its source, never the value. Keep it so: do not log `ExecRequest` or `agent.Request`.
- Agent: `agent.Request.User` runs the command with that account's uid, gid, groups, `HOME`, `USER` and `LOGNAME` (request env wins). It switches credentials only when the account differs from the agent's own. Windows guests reject `user` (`user_windows.go`).
- Not done: `provision` does not use these defaults yet (the qemu provision steps run with only their own `env`; other drivers do not implement provision).
