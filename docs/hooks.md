# Hooks

A hook says: **when this event happens, run this action.** It is how Xhaos
cleans up after itself without you remembering to. The first use is build
caches: an agent that works in git worktrees leaves a Rust `target/` behind
in each one, and a few dozen of them fill a disk.

Open **Settings → Hooks**. Each hook has an event, an optional project (else
every project in the workspace), an action, and a switch. The **Runs** list
at the bottom logs every run: when, which hook, for which agent, the result,
and how many bytes it freed.

## Actions

**Clean build caches.** Removes cache folders from the git worktrees the
agent *created itself*. Xhaos notes every `git worktree add` the agent runs
(through `git -C`, `cd`, absolute or relative paths) and keeps the path only
if it really is a linked worktree. It then removes, inside those worktrees
only:

- the folders in the list under *Folders* (default `target` where a
  `Cargo.toml` sits beside it, `node_modules/.cache`, `.next/cache`,
  `.turbo`, `.parcel-cache`; edit it per workspace), and only when git
  **ignores** the folder and tracks nothing in it. So a `target/` that is
  committed, or a folder git does not ignore (where uncommitted work could
  sit), stays.

It never removes source, anything git tracks, symlinks, a worktree another
live agent also created, the project's own folder (the repository you work in
yourself), or worktrees you made by hand.

A project holds many repositories, and worktrees live at
`<repo>/.worktrees/…`, so the cleaner follows the worktrees the agent made,
never "the project root".

Nothing is installed for you: with no hooks, nothing is cleaned. *Add the
cache-cleaning hooks* (an opt-in button in the *Clean build caches* section)
creates the two suggested hooks, which you can then switch off, edit or
delete like any other:

1. **When an agent is terminated**, clean its worktrees.
2. **When an agent has been idle for a day** (you choose the hours), clean
   them. An agent that has completed is *not* cleaned when it completes,
   because you often send it a follow-up; it is cleaned only after it has
   rested that long without one. New activity starts the count again.

**Run a command.** A shell command, run in the agent's project inside the
sandbox, with the agent's own access: a read-only agent's hook cannot write,
and no secrets are passed. The switch and the approval are one thing: a
command hook whose current command is not approved is **off**. Turning it on
opens a confirm that shows the exact command and the sandbox note; confirming
approves that text and switches it on. Editing the command turns the hook off
and takes the approval away, so you confirm again. Renaming it, or changing
its event, keeps both. What happened reaches the command **only as environment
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
so the page never holds the whole log; new events are added on top while it is
open. Once there are more than ten, a filter by event kind and by agent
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

## Shared Rust target

*Settings → Hooks → Shared Rust target* turns on, per project, one
`CARGO_TARGET_DIR` for every command in it (in the project's sandbox cache,
outside any worktree). Worktrees of a repository then share one build and
removing a worktree frees nothing, because it holds none. It applies to
commands started afterwards; targets already in worktrees stay until cleaned.
