# Hooks

A hook says: **when this event happens, run this action.** It is how Xhaos
cleans up after itself without you remembering to. The first use is build
caches: an agent that works in git worktrees leaves a build output folder
(`target/`, `node_modules/.cache`, `.next/cache`…) behind in each one, and a few
dozen of them fill a disk.

Open **Settings → Hooks**. Each hook has an event, an optional project (else
every project in the workspace), an action, and a switch. The **Runs** list
at the bottom logs every run: when, which hook, for which agent, the result,
and how many bytes it freed. The folders the cleaner may remove, the build
caches that worktrees share and their size limit are their own section,
**Settings → Build caches** (below).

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
| `provider.usage` | a model call finished: `provider`, `kind`, `model`, `purpose`, `ok`, `inputTokens`, `cacheReadTokens`, `cacheWriteTokens`, `outputTokens`, and `cost` (USD) with `costSource` when it can be priced; the agent is the event's agent |
| `provider.limit_warning` | a limit window passed the warning share (Settings, 80% by default) or the provider said `allowed_warning`: `window`, `utilization`, `resetsAt`; once per window per reset |
| `provider.limit_reached` | a call was refused for a used-up limit or an empty balance: `window`, `credit`, `resetsAt`, `message`; once per block |
| `provider.limit_reset` | a window's reset time came (a timer, so it also fires after a restart): `provider`, `window`, `resetsAt` |

The `provider.*` kinds are made by `app/limit` and handed to `Engine.Emit`. See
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

*Settings → Build caches* holds these things, per workspace:

**Shared caches** (a list of environment variables). Every command in every
project, hook commands included, gets each variable in the list, pointing at a
folder in the project's own cache (`<project cache>/shared/<folder>`, outside
every worktree). So all the worktrees of a project, and every agent in it, use
one cache per build tool instead of one each; removing a worktree frees
nothing, because it holds no build. It is just environment variables, with no
language detection. Sharing is the harness's behaviour, not a choice per agent:
it is always on for the listed tools. The list is yours to edit (one
`NAME = folder` per line; `| by part` is explained under *Size limit*), and the
default list is data in the code (`hook.DefaultBuildCaches`), not a code path.
A workspace that never edited its list follows the default list of each release.
It applies to commands started afterwards; build output already in worktrees
stays until cleaned.

The default list holds only tools whose caches are made to be shared by
processes (content-addressed, or protected by a lock):

| Variable | In the default list? | Why |
| --- | --- | --- |
| `CARGO_TARGET_DIR` | yes | cargo takes a lock on a build folder while it builds, so two builds in one folder wait for each other and do not corrupt it. The target folder is also where a worktree's build goes. |
| `UV_CACHE_DIR` | yes | uv's docs: "It's safe to run multiple uv commands concurrently… uv's cache supports multiple concurrent readers and writers." It is never edited by hand (uv says that is not safe), so the size limit removes it whole. |
| `CCACHE_DIR` | yes | ccache's manual has a section on sharing a local cache between processes and users; it is content-addressed. Its default `hard_link` is off, which sharing requires. |
| `GOCACHE`, `GOMODCACHE`, `npm_config_cache` | no, set already | Every project already has its own (Go's cache is documented as safe for concurrent `go` commands), shared by its worktrees. |
| `SCCACHE_DIR` | no | sccache's local storage "only supports a single sccache server at a time. Multiple concurrent servers will race and cause spurious build failures." The server is one background process for the machine, so the first command's environment would decide where it caches for every project. |
| `PIP_CACHE_DIR`, `PUB_CACHE` | no | Their docs say nothing about concurrent use, and pip's says a cached wheel is reused whatever it was built for. Add them if you have checked. |
| `GRADLE_USER_HOME` | no | It holds more than a cache: `init.d` scripts and `gradle.properties` that every Gradle build runs or reads, JDKs and the daemon registry. |
| `node_modules`, virtualenvs, CMake `build/`, `.next` | never | They are a worktree's own install or build tree, not a cache; sharing one between branches mixes their contents. |

Trade-offs, worth knowing before you add a tool:

- Two builds with the same tool at once in one project wait on its lock (cargo
  builds one after the other, where separate `target/` folders would build in
  parallel).
- A broken or poisoned cache affects every worktree of that project, and never
  another project: each project has its own folder, as it has its own `HOME`
  and Go and npm caches. To start again, delete the folder
  (`<data>/sandbox/projects/<project>/shared/<folder>`), or use a clean build
  for one command.
- Different branches rebuild some of what another branch left in a cache
  (artifacts depend on the source), so the first build on a branch is not
  always free.
- The size limit bounds the disk the shared folders use.

**A clean build for one command.** An agent that needs one does not need a
setting: it sets the variable for that command, `CARGO_TARGET_DIR=$TMPDIR/t
cargo build` or `UV_CACHE_DIR=$TMPDIR/uv uv sync`. The shell's own assignment
wins over the one Xhaos passes in. The `bash` tool's description says so too.
`env` lists what a command gets.

**Size limit** (GB, default 20, 0 for none). One number for all of a project's
shared folders together, whichever tools they belong to. When a *Clean build
caches* hook runs for a project, whether or not its agent made worktrees, and
the shared folder holds more than the limit, the oldest folders go first, by
their latest change, until it fits. For a cache marked `| by part` (cargo's and
ccache's by default) those are the folders inside it (`debug`, `release`, a
target triple…); any other cache goes whole, because its tool does not want it
edited by hand. A folder a build holds a lock on (cargo's `.cargo-lock`, uv's
`.lock`), or that was written to in the last ten minutes, is left alone and
said so. The run log shows the folders removed and adds the bytes to what the
run freed. Folders of a tool you took off the list still count and still go.

**Advanced → Pass the variables to commands.** The off switch, for finding out
whether a shared cache causes a problem: off, commands get none of the
variables and every tool uses its own default place again. It is tucked away
because sharing is meant to stay on. An old setting is kept: a workspace that
had Rust sharing on has the switch on with the default list, one that turned it
off has it off, and its size limit carries over (now for all caches).

**Cache folders.** The list the cleaner reads, see *Clean build caches*.

