# Coding-agent skills

The Hostlier CLI ships a `SKILL.md` guide for each top-level command. Installing them lets coding agents such as Codex and Claude Code learn how to deploy and operate Hostlier apps, while still going through your normal plan approval. Use this when an agent works in your app repository.

## Before you start

- The Hostlier CLI. No network, controller connection or source checkout is needed; all `skills` commands work offline.

## Quick start

```sh
hostlier skills list
hostlier skills show deploy
hostlier skills install                  # every skill into .agents/skills
hostlier skills install --target claude  # into .claude/skills
```

Each skill lands at `SKILLS_ROOT/hostlier-COMMAND/SKILL.md`.

## How it works

- **Selectors.** A selector is usually a top-level command, such as `deploy`, `resource`, `sidecar` or `minion`. Aliases `domain` and `client`, and full names such as `hostlier-deploy`, also work. `schema` gives the complete `.hostlier` reference. Omit the selector to install everything.
- **Targets.**

| Target | Project default | With `--global` |
| --- | --- | --- |
| `codex` (default) | `.agents/skills` | `~/.agents/skills` |
| `claude` | `.claude/skills` | `~/.claude/skills` |

- **Safe writes.** All destinations are checked for conflicts before anything is written. Identical files are left alone. Each file is replaced atomically; if an I/O error stops a run partway, run it again. Only the selected `SKILL.md` files are replaced; other files in the folder stay. Symlinked skill folders or files are refused.
- **No new permissions.** Skills do not change agent permissions or authorize deployments.
- **Agent-friendly output.** In a terminal Hostlier prints text. When output is piped, as it is for most agents, it prints JSON. Add `--toon` for [TOON](https://github.com/toon-format/spec), a more compact form of the same data, or `--json` to force JSON.

## Commands

| Command | Description |
| --- | --- |
| `hostlier skills list` | List bundled skills. |
| `hostlier skills show COMMAND` | Print one skill. |
| `hostlier skills install [COMMAND]` | Install one or all skills. |
| `hostlier schema` | Print the `.hostlier` JSON Schema. |

| Flag | Default | Description |
| --- | --- | --- |
| `--target codex\|claude` | `codex` | Agent layout. |
| `--global` | off | Install under your home folder instead of the project. Ignores `HOSTLIER_HOME`. |
| `--output DIR` | — | Exact skills root. Not with `--target` or `--global`. |
| `--dry-run` | off | Check without writing. |
| `--force` | off | Replace differing `SKILL.md` files. |
| `--json` | off | Structured output for list, show and install. |
| `--output FILE`, `--force` (schema) | stdout | Write the JSON Schema to a file. |

## Common pitfalls

**Existing skills differ.** Install fails unless you pass `--force`. Use it only when you mean to replace the instructions.

**Unknown target.** `ARGUMENTS: Unknown skills target; use codex, claude, or --output DIRECTORY`.

**No `--all` flag.** Omit the selector to install all skills.

**Stale guidance after upgrade.** Skills are copies. Run `hostlier skills install --force` after upgrading Hostlier.

**`--toon` restrictions.** It cannot be combined with `logs --follow` or the local `controller` commands.

## Advanced

The skill sources live in [`internal/skills/content`](../../internal/skills/content). The JSON Schema is also published at `https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json`.

## Related

- [`.hostlier` schema reference](schema.md)
- [Minion apps](minion.md)
- [Controller access](controller-access.md) — scoped tokens for agents
