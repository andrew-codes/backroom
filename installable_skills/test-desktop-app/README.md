# test-desktop-app

Install this skill when your agent needs to run and drive a desktop app in a throwaway guest with backroom. The runnable instructions are in [SKILL.md](SKILL.md); the agent loads that file, not this one.

## Install

```sh
cp -R installable_skills/test-desktop-app ~/.claude/skills/backroom-test-desktop-app
```

It needs `backroom` on the PATH and a ready backend (`backroom doctor` exits 0). See the [start-here table](../README.md) for the supported hosts and guests and the known limits.
