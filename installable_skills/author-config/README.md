# author-config

Install this skill when your agent needs to write a backroom.yaml with backroom. The runnable instructions are in [SKILL.md](SKILL.md); the agent loads that file, not this one.

## Install

```sh
cp -R installable_skills/author-config ~/.claude/skills/backroom-author-config
```

It needs `backroom` on the PATH and a ready backend (`backroom doctor` exits 0). See the [start-here table](../README.md) for the supported hosts and guests and the known limits.
