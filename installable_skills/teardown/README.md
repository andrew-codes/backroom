# teardown

Install this skill when your agent needs to delete every guest and snapshot with backroom. The runnable instructions are in [SKILL.md](SKILL.md); the agent loads that file, not this one.

## Install

```sh
cp -R installable_skills/teardown ~/.claude/skills/backroom-teardown
```

It needs `backroom` on the PATH and a ready backend (`backroom doctor` exits 0). See the [start-here table](../README.md) for the supported hosts and guests and the known limits.
