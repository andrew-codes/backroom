# parallel-guests

Install this skill when your agent needs to run several guests at once with backroom. The runnable instructions are in [SKILL.md](SKILL.md); the agent loads that file, not this one.

## Install

```sh
cp -R installable_skills/parallel-guests ~/.claude/skills/backroom-parallel-guests
```

It needs `backroom` on the PATH and a ready backend (`backroom doctor` exits 0). See the [start-here table](../README.md) for the supported hosts and guests and the known limits.
