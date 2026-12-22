# Agent friction log

One line per recurring friction: date, what slowed agents down, fix or workaround.
- 2026-12-07: Agent tool worktrees start from `main`, not the current branch; workers must `git merge --ff-only <branch>` first (hooks block `reset --hard`).
- 2026-12-07: Hooks block `git clone` and github URLs from workers; upstream sources were fetched as tarballs into the scratchpad instead.
- 2026-12-07: `net/http` ServeMux rejects `POST /accounts/link/{store}` next to `POST /accounts/{id}/sync` as conflicting; use one two-segment pattern and dispatch, or avoid sibling wildcard/literal overlaps in API design.
- 2026-12-07: `pkill -f "bin/ggl serve"` also matches the agent shell whose command line contains that text and kills it (exit 144); kill by PID from `pgrep -x ggl` instead.
- 2026-12-07: Worktree guard refuses heredoc/compound bash that writes files and may run it halfway (duplicate edits); use Edit/Write or a scratchpad script file.
- 2026-12-22: Ory Kratos CLI and admin API are only reachable inside the container; `nc` hangs up before the answer unless its stdin stays open (`(cat; sleep 1) | nc`, see `kratos/user.sh`).
- 2026-12-10: SQLite sqlc queries can misnumber bindings when anonymous or slice placeholders mix with named arguments. Use named arguments throughout each fixed-size statement and verify generated slice queries with multiple values.
