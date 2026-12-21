# Hooks

A hook says: **when this event happens, run this action.** It is how Xhaos
cleans up after itself without you remembering to. The first use is build
caches: an agent that works in git worktrees leaves a Rust `target/` behind
in each one, and a few dozen of them fill a disk.

Open **Settings → Hooks**. Each hook has an event, an optional project (else
every project in the workspace), an action, and a switch. The **Runs** list
at the bottom logs every run: when, which hook, for which agent, the result,
and how many bytes it freed. The folders the cleaner may remove, the shared
Rust output and its size limit are their own section, **Settings → Build
caches** (below).

### Run log

The log keeps the newest 1000 runs of a workspace. The page does not draw
them all: it shows the newest 10 in a box of its own height that scrolls inside
itself, "Show N more" for the next page (the server pages it: `Runs` takes a
`BeforeID` cursor, 10 a page, 100 at most), and each message clamped to one
line until you click it. Once there are more than ten runs, a filter by
status and by hook appears (the server filters and says what it can choose
from). It is not polled: when a run is logged the engine sends a tiny note
(`xhaos:hook`, `{workspaceId, kind: "runs", id}`) on the live stream, and the
page, only if Settings → Hooks is open, fetches the first page again after a
second of quiet and puts what is new on top. A closed section ignores the
note and loads fresh when you open it. The developer event log below works the
same way (`kind: "events"`).

## Actions

**Clean build caches.** Removes cache folders from the git worktrees the
agent *created itself*. Xhaos notes every `git worktree add` the agent runs
(through `git -C`, `cd`, absolute or relative paths) and keeps the path only
if it really is a linked worktree. It then removes, inside those worktrees
only:

- the folders in the list under *Settings → Build caches → Cache folders*
  (default `target` where a `Cargo.toml` sits beside it,
  `node_modules/.cache`, `.next/cache`, `.turbo`, `.parcel-cache`; edit it per
  workspace; no language is detected, only these names), at most **4 folders
  below** a worktree's root, and only when git **ignores** the folder and
  tracks nothing in it. So a `target/` that is committed, or a folder git does
  not ignore (where uncommitted work could sit), stays.

It never removes source, anything git tracks, symlinks, a worktree another
live agent also created, the project's own folder (the repository you work in
yourself), or worktrees you made by hand.

A project holds many repositories, and worktrees live at
`<repo>/.worktrees/…`, so the cleaner follows the worktrees the agent made,
never "the project root".

Nothing is installed for you: a fresh workspace has no hooks, so nothing is
cleaned until you add one. *Clean build caches* is a built-in action next to
*Run a command* because it carries the safety rules above (only the agent's
own worktrees, only git-ignored cache folders); the *Cache folders* list in
*Build caches* is the one setting it reads. To keep disks from filling, add two
hooks by hand with **Add a hook…** (Action: *Clean build caches*):

1. **When: Agent terminated**, In: every project (or one). Cleans the agent's
   worktrees when you end it.
2. **When: Agent idle**, *Idle for* `24h` (any `90m`, `24h`, `2d`). Cleans
   them once a completed, paused or idle agent has rested that long. An agent
   that has completed is *not* cleaned when it completes, because you often
   send it a follow-up; it is cleaned only after it has rested that long
   without one. New activity starts the count again.

They can be switched off, edited or deleted like any other hook.

**Run a command.** A shell command, run in the agent's project inside the
sandbox, with the agent's own access: a read-only agent's hook cannot write,
and no secrets are passed. The switch and the approval are one thing: a
command hook whose current command is not approved is **off**. Turning it on
opens a confirm that shows the exact command and the sandbox note; confirming
approves that text and switches it on. Editing the command turns the hook off
and takes the approval away, so you confirm again. Renaming it, or changing
its event, keeps both.

**Scripts are approved by content.** `bash scripts/clean.sh` is the same text
after someone edits `clean.sh`, so approving also fingerprints (SHA-256) every
file the command names as a script, if it exists in the project: a program run
by path (`./x.sh`, `tools/x`), the file given to an interpreter (`bash x.sh`,
`python3 x.py`, `node x.js`, also `sh`, `zsh`, `perl`, `ruby`, `deno`, `bun`),
and a sourced file (`. x.sh`), following a literal `cd`. The confirm lists
them. Before each run they are hashed again. If one was edited, replaced,
removed, or is a new file the command now reaches, the hook does **not** run:
the run log says `blocked: Script changed since approval: x.sh (edited)`, and
the hook is switched off and unapproved until you approve it again (the
confirm lists the scripts as they are now). While a hook is still on, the
page shows which script differs and offers *Approve again…*; turning a hook on
after its script changed also needs that approval. A hook with no script in
its command is unaffected. The sandbox stays as it was, with no allow-list of
programs.

What this does not cover: it reads the command text, it does not run the
shell. Words only the shell can resolve (`$DIR/x.sh`, globs, `$(…)`) are not
followed; files outside the project (`/usr/bin/…`) are ignored; and what a
script runs itself (another script, a `Makefile`, `npm run`) is not
fingerprinted unless the command names it. A script changed in the instant
between the check and the run is not caught. A hook approved before this
existed has no fingerprints, so one that names a script is blocked once and
approved again. What happened reaches the command **only as environment
variables**, never inside the command text, so an agent's title or a path
cannot become code:

| Variable | Value |
| --- | --- |
| `XHAOS_EVENT`, `XHAOS_EVENT_ID` | the event kind, a unique id |
| `XHAOS_HOOK` | the hook's id |
| `XHAOS_WORKSPACE` | the workspace |
| `XHAOS_AGENT`, `XHAOS_AGENT_TITLE`, `XHAOS_PARENT` | the agent, its title, its parent (0: none) |
| `XHAOS_PROJECT`, `XHAOS_PROJECT_ROOT` | the project's id and folder |
| `XHAOS_WORKTREES` | worktrees the agent created, one per line |
| `XHAOS_TOUCHED` | files it wrote with its file tools, one per line |
| `XHAOS_EVENT_JSON` | the whole event as JSON |
| `XHAOS_DATA_<NAME>` | one per field of the event's data |

## Events

| Kind | When |
| --- | --- |
| `agent.created` | a new agent or subagent exists |
| `agent.started` | a turn began |
| `agent.turn_ended` | a turn ended, whatever the outcome (`outcome`: complete, attention, paused, idle) |
| `agent.completed` | a turn ended with its answer |
| `agent.waiting` | it needs you: an approval, a question, an error |
| `agent.compacted` | its older conversation was summarized |
| `agent.question_answered` | you answered its question |
| `agent.terminated` | you ended it |
| `agent.idle` | it has rested (completed, paused or idle) for the hook's delay |
| `memory.saved` | an agent saved a private note (data: `id`, `source`; `suggest` when it asked you to share it) |
| `memory.suggested` | an agent proposed an edit to a workspace memory (data: `id`, `source`, `replaces`) |
| `memory.shared` | you shared an agent's note with the workspace (data: `id`, `source`) |
| `provider.usage` | a model call finished: `provider`, `kind`, `model`, `purpose`, `ok`, `inputTokens`, `cacheReadTokens`, `cacheWriteTokens`, `outputTokens`, and `cost` (USD) with `costSource` when it can be priced; the agent is the event's agent |
| `provider.limit_warning` | a limit window passed the warning share (Settings, 80% by default) or the provider said `allowed_warning`: `window`, `utilization`, `resetsAt`; once per window per reset |
| `provider.limit_reached` | a call was refused for a used-up limit or an empty balance: `window`, `credit`, `resetsAt`, `message`; once per block |
| `provider.limit_reset` | a window's reset time came (a timer, so it also fires after a restart): `provider`, `window`, `resetsAt` |

The `memory.*` kinds are made by `app/memory`; their data has ids and the writer
but never the note's text. The `provider.*` kinds are made by `app/limit` and handed to `Engine.Emit`. See
[provider-limits.md](provider-limits.md).

Every event carries the workspace, agent, project, and the paths the agent
created (worktrees) or touched. The model lives in `app/hook/event.go`, with
the rules for adding a kind; the workflows feature is meant to subscribe
with `Engine.Subscribe` instead of reading the event log below.

### Event log (developer)

Settings → Developer (Developer mode on) → **Keep event log**. Off by
default, per workspace. When on, `Engine.emit` stores every event it emits
(kind, time, agent, project, data, paths) in `hook_events`, whether or not a
hook matched it, and keeps the newest `EventLogCap` (2000) per workspace.
Each field is cut to 8 KB. The same section lists them in a box of its own
height that scrolls inside itself: the newest 20, then "Show N more" for the
next page. The server pages it (`BeforeID` cursor, 20 a page, 100 at most),
so the page never holds the whole log; while the section is open, a stored
event sends a tiny live note and the page fetches the first page again and
adds what is new on top. Once there are more than ten, a filter by event kind and by agent
appears (the server filters, and says what it can choose from). A row's data
is clamped to one line; click it to read every field and path. Refresh and
Clear sit above the list. Turning it off stops storing and leaves what is
there until Clear.
Off, nothing is stored beyond the run log. Service methods: `SetEventLog`,
`Events`, `ClearEvents`.

## Timers

`agent.idle` is driven by `app/timer`: due times are rows in SQLite with an
index on the due time. One goroutine sleeps until the earliest one, wakes
early when an earlier timer is added, and reads only rows that are due. They
survive a restart (overdue ones fire at start). It knows nothing about hooks,
so the cron scheduler can move onto it later.

## Build caches

*Settings → Build caches* holds three things, per workspace:

**Share Rust build output per project** (on by default). Every command in
every project, hook commands included, gets `CARGO_TARGET_DIR=<project
cache>/cargo-target` (the project's folder in the sandbox cache, outside any
worktree). It is only an environment variable, so there is no language
detection and nothing for other languages to trip over. Worktrees of a project
then share one build and removing a worktree frees nothing, because it holds
none. It applies to commands started afterwards; targets already in worktrees
stay until cleaned. There is no per-project override. Trade-offs:

- Cargo builds that run at the same time in one project wait on the lock of the
  shared target folder, one after the other, where separate `target/` folders
  would build in parallel.
- Different branches rebuild some of what another branch left in the folder
  (artifacts depend on the source), so the first build on a branch is not
  always free.

**Size limit** (GB, default 20, 0 for none). When a *Clean build caches*
hook runs for a project, whether or not its agent made worktrees, and the
project's shared Rust folder holds more than the limit, the oldest build
folders in it (`debug`, `release`, a target triple…, by their latest change)
are removed until it fits. A folder that cargo is building in (it holds the
lock on its `.cargo-lock`) is left alone, and said so. The run log shows the
folders removed and adds the bytes to what the run freed.

**Cache folders.** The list the cleaner reads, see *Clean build caches*.

