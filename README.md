# skl

A package-manager-style CLI for [Claude Code](https://claude.com/claude-code)
agent skills, in Go. Skills are declared in a manifest (`skills.yaml`),
installed globally, and pinned in a lock file (`skills.lock`) for
reproducibility.

Inspired by [vercel-labs/skills](https://github.com/vercel-labs/skills) — same
source formats, same lock file content hash — restructured as a classic
manifest/lock workflow with no interactive prompts, friendly to both humans
and machines.

## Installation

```shell
go install github.com/aaronjheng/skl/cmd/skl@latest
```

If you need the newest `master` commit immediately (without relying on branch-resolution cache), install by resolved commit SHA:

```shell
go install github.com/aaronjheng/skl/cmd/skl@$(git ls-remote https://github.com/aaronjheng/skl.git refs/heads/master | cut -f1)
```

## Usage

```text
skl [command]

Available Commands:
  add         Add skills to the manifest and install them
  check       Verify manifest, lock, and disk agree
  completion  Generate shell completion
  init        Create the manifest if it does not exist
  install     Install every skill in the manifest, honoring the lock
  list        List manifest skills and their install state
  remove      Remove skills from the manifest, lock, and disk
  update      Re-resolve skills to their latest ref and reinstall
  version     Print version
```

### Layout

Skills install once, globally, and Claude Code links to them:

```text
~/.agents/skills/<name>      canonical copy
~/.claude/skills/<name>      symlink into the canonical copy
```

`CLAUDE_CONFIG_DIR` is honored when set. The manifest and lock live in
`~/.agents/`, next to the `skills/` directory (the same place the vercel
`skills` CLI keeps its global state):

```text
~/.agents/skills.yaml         manifest
~/.agents/skills.lock         lock file
```

### Getting started

```shell
skl init
skl add vercel-labs/agent-skills --skill web-design-guidelines
skl list
skl check
```

### Sources

Sources follow the vercel-labs/skills formats:

```text
owner/repo                     GitHub shorthand
owner/repo@skill               pick one skill
owner/repo@v1.2.3              pin a semver tag or commit SHA
owner/repo/subpath             restrict to a subdirectory
owner/repo#branch@skill        branch or tag with a skill selector
https://github.com/o/r.git     any git URL
git@github.com:o/r.git         SSH git URL
https://example.com/skill.zip  hosted archive
https://example.com/SKILL.md   hosted raw skill
./path/to/skill                local skill directory
```

Repeat `--skill` to pick multiple skills (globs like `org-*` work); omit it
to add every skill found in the source.

### Manifest (`skills.yaml`)

```yaml
version: 1
skills:
  web-design-guidelines:
    source: vercel-labs/agent-skills
    ref: main
  my-skill:
    source: git@github.com:acme/skills.git
    ref: v1.0.0
  local-skill:
    source: /Users/me/src/my-skills/local-skill
```

See [`contrib/skills.example.yaml`](contrib/skills.example.yaml) for all
fields. The key is the installed skill name; `skill:` selects a source-side
skill whose name differs, and `subpath:` limits discovery to a subdirectory.

### Lock file (`skills.lock`)

Generated next to the manifest; do not edit by hand. It pins the resolved
commit, the skill path inside the source, and a content hash of the installed
files. The hash uses the same algorithm as vercel-labs/skills'
`skills-lock.json` (`computedHash`), so hashes are comparable across both
tools.

### Commands

- `add` — fetch a source, select skills, write manifest entries, install, and
  lock. `--ref` pins a branch/tag/commit, `--force` overwrites differing
  entries, `--dry-run` previews.
- `install` — bring every manifest entry onto disk. Unchanged installs are
  skipped, entries missing from the lock are resolved, entries removed from
  the manifest are pruned. `--frozen-lockfile` fails instead of resolving
  (CI-friendly).
- `update [skills...]` — re-resolve to the latest ref and reinstall;
  repairs drifted copies. Without arguments updates everything.
- `remove <skills...>` — drop manifest entries, installs, and links.
- `list` — manifest skills with status (`ok`, `stale`, `missing`, `drift`,
  `orphan`); `--json` for machines.
- `check` — verify manifest, lock, and disk agree; exits non-zero on drift.

### Shell completion

`skl completion <shell>` prints a completion script for bash, zsh, fish, or
powershell. `remove`, `install`, and `update` also complete installed skill
names from the manifest, so you never have to type a full skill name.

**bash** (add to your `~/.bashrc` or `~/.bash_profile`):

```shell
eval "$(skl completion bash)"
```

**zsh** (add to your `~/.zshrc`):

```shell
eval "$(skl completion zsh)"
```

**fish** (add to `~/.config/fish/completions/skl.fish`):

```shell
skl completion fish | source
```

**powershell** (add to your `$PROFILE`):

```powershell
skl completion powershell | Out-String | Invoke-Expression
```

The generated script writes nothing to stdout except the completion code itself,
so sourcing it is safe. Skill-name completion reads `~/.agents/skills.yaml`;
if the manifest is missing or unreadable, completion silently falls back to no
skill suggestions.

## License

BSD 3-Clause — see [LICENSE](LICENSE).
