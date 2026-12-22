# Hooks

A hook says: **when this event happens, run this action.** It is how Xhaos
cleans up after itself without you remembering to. The first use is build
caches: an agent that works in git worktrees leaves a build output folder
(`target/`, `node_modules/.cache`, `.next/cache`…) behind in each one, and a few
dozen of them fill a disk.

Open **Settings → Hooks**. Each hook has an event, an optional project (else
every project in the workspace), an action (run a command, clean build caches,
notify you, start an agent, message an agent, or switch agents to another model), and a switch. The **Runs** list
at the bottom logs every run: when, which hook, for which agent, the result,
and how many bytes it freed. The folders the cleaner may remove and their size
limit are their own section, **Settings → Build caches** (below). Making
worktrees share a build cache is not a hook: it is a setting, **Settings →
Command environment** (below).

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
| `XHAOS_PROJECT_CACHE` | the project's folder in Xhaos's sandbox cache, outside every worktree |
| `XHAOS_WORKTREES` | worktrees the agent created, one per line |
| `XHAOS_TOUCHED` | files it wrote with its file tools, one per line |
| `XHAOS_EVENT_JSON` | the whole event as JSON |
| `XHAOS_DATA_<NAME>` | one per field of the event's data |

**Notify me.** A short message, shown on the Xhaos page as a line at the
bottom that opens the agent when you click it. If you allowed browser
notifications (the form has an *Allow* link), and the page is hidden, the
browser shows it too. Nothing is stored for a page that was closed: look in
the Runs list. An optional **webhook** gets the same message as a JSON `POST`,
so a phone app or a chat can receive it:

```json
{"text": "…", "content": "…", "event": "provider.limit_reached", "eventLabel": "…",
 "at": "2026-12-21T10:00:00Z", "workspace": "w1", "agent": 7, "agentTitle": "…",
 "project": 2, "link": "https://xhaos.example/#agents=7"}
```

`text` and `content` are the same line (chat services read one or the other).
`link` is present when the server knows its own address and the event has an
agent. The webhook may only reach public addresses (the same rule as the
agent's web tools: no localhost, no private network, no redirect to one, no
proxy), `http` or `https`, with no user name in the address. A failure is
logged in Runs with the host and reason, never the address (it may hold a
token). The message is a template; empty means the event and the agent.

**Start an agent.** Starts a new top-level agent you can see in the list, like
one you start yourself: the workspace's default policy, your chosen provider
and model, and a task. Its project is the one you choose, or the event's
project. The task is a template. The agent's card shows a small *hook* badge;
hover it for the hook's name and the chain. The loop guard (below) applies.

**Message an agent.** Sends an agent a message that wakes it, like one you
type, shown in its transcript as *from hook <name>*. Choose the agent: the one
the event is about, its parent, or a fixed agent by number; and write the
message (a template). The loop guard (below) applies. An event with no agent,
an agent with no parent, or a terminated agent is logged as skipped.

### Loop guard (Start an agent and Message an agent)

A hook that starts or messages agents could set off its own events again and
never stop, so Xhaos tracks how deep a chain of hooks is and cuts it.

- **Depth.** Every agent has a `hook_depth`: 0 for an agent you start by hand.
  An agent a hook starts stores `started_by_hook` (the hook's id and name) and
  `hook_depth` = 1 + the depth of the agent whose event fired the hook (0 when
  the event has no agent, such as a provider's limit). A message from a hook
  carries the same depth, and the agent that gets it takes that depth if it is
  higher than its own, so what it does next is one step deeper. A message from
  you sets an agent's depth back to 0.
- **Forks keep the depth.** A fork of an agent (Fork, `spawn_agent` with fork)
  takes its source's `hook_depth` and chain, so forking a hook-started agent
  cannot get out of the guard. The fork is not "started by" the hook (that stays
  on the source), but its own events count as that deep.
- **Refused when too deep.** A start or message whose depth would be more than
  **3** is refused.
- **Refused when too often.** One hook starts at most **10** agents and sends
  at most **30** messages an hour. These are counted from the hook's *ok* runs
  in the Runs log in the last hour, so refusals do not count and the log is the
  record. (The log keeps the newest 1000 runs of a workspace.)
- **Never its own start.** A hook never messages an agent a hook started from
  the same event.
- **Every refusal is a Runs entry** with the status *blocked*, naming the rule
  and the chain, for example: `Not started. Rule: hooks may start or message
  agents at most 3 deep (this would be 4). Chain: #12 → hook “Follow up” → #13
  → hook “Follow up” → #14 → hook “Follow up” → #15 → (new agent)`. Read it as
  agent #12 fired the hook, which started #13, whose event fired it again, and so on.
- **Where the numbers are.** `MaxDepth`, `StartsPerHour` and `MessagesPerHour`
  at the top of `app/hook/guard.go`; nothing else holds them.

**Switch model.** Moves agents to another provider and model with the same
code as the model menu (`SetModel`): the agent's next turn uses it, and its
history notes “the hook ‘name’” and what it was before. The event's provider is the one a provider event names, or for any other
event the one its agent runs on. Choose which agents:

- the agent the event is about;
- every agent on the event's provider that is not terminated (working,
  waiting, paused or complete; one that is working changes model from its
  next turn);
- agents a hook moved off the event's provider, **back where they were**.

The main use is a pair of hooks: on *provider limit reached*, switch every
agent on that provider to another one; on *provider limit reset*, switch back.
Xhaos remembers, for each agent a hook moved, where it came from, and the
move-back hook returns only those whose model is still the one the hook gave
them (an agent you moved yourself since is left alone). The target must be a
configured model whose provider is not itself out of its limit, and a hook
never moves agents onto the provider the event is about.

Every action works with every event and every project setting. A hook scoped
to one project, on an event that has no project (a provider's limit), acts on
that project's agents only. Some events have no agent (a provider's limit): *Switch model* with “the
agent the event is about” then logs “The event has no agent” and does nothing;
choose the provider's agents instead. Each run is logged in Runs like the others, with a one-line result.

Templates (the message and the task) use the same names as a command gets,
written `$XHAOS_EVENT`, `$XHAOS_AGENT`, `$XHAOS_AGENT_TITLE`, `$XHAOS_PROJECT`,
`$XHAOS_DATA_<NAME>` (for example `$XHAOS_DATA_PROVIDER` for a provider
event), and also `$XHAOS_AGENT_URL` (the agent's address) and
`$XHAOS_EVENT_LABEL`. A name that does not exist stays as written. Values are
cut to 4000 characters, a message to 2000 and a task to 8000. They are text only; nothing is
run, so an agent's title cannot become code.

## Command environment

*Settings → Command environment* is a standing setting, not a hook: a hook is
"when X, do Y", and these lines are not triggered by anything. They are
`NAME=value` lines added to the environment of every `bash` command an agent
runs. There is one list for every project of the workspace and, optionally, one
for a single project. Nothing is preset: a new workspace has none.

*Where it applies.* While Xhaos builds a command's environment (`Runner.run`,
one call before the sandbox starts the process) it reads the saved lists from
the database. Nothing is stored per agent, so the very first command of an
agent already has them, and a change applies to the next command. It applies to
`bash` commands only: other tools do not run your builds. Commands that hold
secrets run in a sealed environment of their own (throwaway home and caches,
project read-only) and do not get these variables.

*Order and conflicts.*

- A command that sets the variable itself (`CARGO_TARGET_DIR=$TMPDIR/t cargo build`,
  `env X=… cmd`) always wins: the shell's own assignment is the last word. That
  is also the way to get a clean build for one command.
- The project's list overrides the every-project list for the same name.
  Names only one of them sets stay.
- Inside one list a name may be set once.
- A list is read each time a command starts, so there is nothing to restart.

*Values.* A value may use `$XHAOS_PROJECT_CACHE`, `$XHAOS_PROJECT_ROOT`,
`$XHAOS_PROJECT`, `$XHAOS_AGENT` and `$XHAOS_WORKSPACE` (also `${…}`): the
same names a command hook receives as real environment variables. Xhaos fills
them in itself; no shell is involved, so a value is never executed, and
`$(…)` or `` `…` `` stay as typed. Only these names are expanded, and the whole
name is read (`$XHAOS_PROJECT_CACHE` is not `$XHAOS_PROJECT` followed by
`_CACHE`); `$HOME`, `$NOPE` and `${XHAOS_AGENT` (no closing brace) stay
literal. `XHAOS_PROJECT_CACHE` is the project's folder in Xhaos's sandbox
cache, `<data>/sandbox/projects/<project>`, outside every worktree and
writable by the project's commands; Xhaos makes it before the first command
that uses it. A line that uses a project name for an agent that has no project
folder is skipped for that agent. Blank lines and lines starting with `#` are
kept as typed and ignored. Values are one line, at most 4000 characters, at
most 64 variables per list.

*Refused names.* A list may not set a name that decides what a command runs, or
that the sandbox and the secrets rely on: `PATH`, `HOME`, `TMPDIR`, `SHELL`,
`PWD`, `OLDPWD`, `USER`, `LOGNAME`, `IFS`, `ENV`, `BASH_ENV`, `BASH_FUNC_*`,
`CDPATH`, `PROMPT_COMMAND`, `SHELLOPTS`, `BASHOPTS`, and every name starting
`LD_`, `DYLD_`, `XDG_`, `XHAOS_`, `GIT_`, `SKILL_` or `SSH_`, or ending
`_PROXY`. Saving one says which and why, and saves nothing. Only that error
names it: the page itself does not list them.

### Sharing a build cache between worktrees

One agent's worktrees each get their own build output, and a few dozen of them
fill a disk, so a project often wants one cache per tool instead. In *Settings
→ Command environment*, for every project (or one), add:

```
CARGO_TARGET_DIR=$XHAOS_PROJECT_CACHE/cargo-target
UV_CACHE_DIR=$XHAOS_PROJECT_CACHE/uv
CCACHE_DIR=$XHAOS_PROJECT_CACHE/ccache
```

and list the same folders in *Settings → Build caches → Cache folders*
(`$XHAOS_PROJECT_CACHE/cargo-target`, …) so the size limit covers them. Which
variable to point where is a question about the tool, not about Xhaos. These are
the ones checked:

| Variable | Safe to share? | Why |
| --- | --- | --- |
| `CARGO_TARGET_DIR` | yes | cargo takes a lock on a build folder while it builds, so two builds in one folder wait for each other and do not corrupt it. |
| `UV_CACHE_DIR` | yes | uv's docs: "It's safe to run multiple uv commands concurrently… uv's cache supports multiple concurrent readers and writers." It is never edited by hand (uv says that is not safe), so the size limit should remove it whole (`\| whole`). |
| `CCACHE_DIR` | yes | ccache's manual has a section on sharing a local cache between processes and users; it is content-addressed. Keep its `hard_link` off (the default), which sharing requires. |
| `GOCACHE`, `GOMODCACHE`, `npm_config_cache` | not needed | Every project already has its own, shared by its worktrees (Go's cache is documented as safe for concurrent `go` commands). Sealed commands use scratch ones. |
| `SCCACHE_DIR` | no | sccache's local storage "only supports a single sccache server at a time. Multiple concurrent servers will race and cause spurious build failures." The server is one background process for the machine, so the first command's environment would decide where it caches for every project. |
| `PIP_CACHE_DIR`, `PUB_CACHE` | not confirmed | Their docs say nothing about concurrent use, and pip's says a cached wheel is reused whatever it was built for. Add them if you have checked. |
| `GRADLE_USER_HOME` | no | It holds more than a cache: `init.d` scripts and `gradle.properties` that every Gradle build runs or reads, JDKs and the daemon registry. |
| `node_modules`, virtualenvs, CMake `build/`, `.next` | never | They are a worktree's own install or build tree, not a cache; sharing one between branches mixes their contents. |

Trade-offs, worth knowing before you add a tool:

- Two builds with the same tool at once in one project wait on its lock (cargo
  builds one after the other, where separate `target/` folders would build in
  parallel).
- A broken or poisoned cache affects every worktree of that project, and never
  another project: each project has its own folder, as it has its own `HOME`
  and Go and npm caches. To start again, delete the folder
  (`<data>/sandbox/projects/<project>/<folder>`) or use a clean build for one
  command.
- Different branches rebuild some of what another branch left in a cache
  (artifacts depend on the source), so the first build on a branch is not
  always free.
- The size limit bounds the disk the folders use, only when a *Clean build
  caches* hook runs.

**Upgrading.** Before this setting existed, Xhaos pointed `CARGO_TARGET_DIR` at
`$XHAOS_PROJECT_CACHE/cargo-target` for every command of a workspace whose
*Share one build folder* switch was on (the default). Version 0.2.1 made that
a hook with the action *Set environment variables*; that action and its event
`command.starting` are gone, and a hook is again every event with every
action. On the first start after the upgrade, each such hook becomes lines in
the list of its scope (every project, or the project it was limited to), under
its name as a `# comment`, and is deleted:

- a hook that was off becomes commented-out lines (`# NAME=value`), so
  nothing changes for commands and you can switch it back on by deleting the `#`;
- a variable that a later hook of the same scope set again is commented out as
  replaced (the later hook won before as well);
- from a database older than 0.2.1, a workspace whose switch was on gets
  `CARGO_TARGET_DIR=$XHAOS_PROJECT_CACHE/cargo-target` in its every-project
  list, and the folder in its cache list.

It is done once (`hook_migrations`): deleting the lines later is final, they do
not come back. A fresh install gets nothing. The size limit carries over.

## Events

| Kind | When |
| --- | --- |
| `agent.created` | a new agent or subagent exists |
| `agent.forked` | the new agent is a fork, right after its `agent.created`: `source` (the agent it was forked from), `forkSeq` (the fork point), `sourceWorktrees` (the worktrees the source created; one per line in `XHAOS_DATA_SOURCEWORKTREES`) |
| `agent.started` | a turn began |
| `agent.turn_ended` | a turn ended, whatever the outcome (`outcome`: complete, attention, paused, idle) |
| `agent.completed` | a turn ended with its answer |
| `agent.waiting` | it needs you: an approval, a question, an error |
| `agent.compacted` | its older conversation was summarized |
| `agent.question_answered` | you answered its question |
| `agent.terminated` | you ended it |
| `worktree.created` | an agent made a git worktree (once per worktree): `path`, `repo` (the project's folder), `agent` |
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

*Settings → Build caches* is the cleaning side only, per workspace. Sharing a
cache is *Settings → Command environment* above.

**Cache folders.** The list the cleaner reads. A plain line is a folder name
relative to a worktree (see *Clean build caches*; `target | Cargo.toml` means
"only where a `Cargo.toml` sits beside it"). A line starting
`$XHAOS_PROJECT_CACHE/` is a folder in the project's own cache, the place a
line in *Command environment* points a tool at, for example
`$XHAOS_PROJECT_CACHE/cargo-target`. `${XHAOS_PROJECT_CACHE}` is accepted and
saved in this form; only that name and one or two path parts after it are
allowed (no `..`, no `$HOME`). Add `| whole` to a line to remove that folder
only in one piece (for a cache its tool does not want edited by hand, such as
uv's); without it the size limit may remove the folders inside it, oldest first
(`debug`, `release`, a target triple…). No language is named or detected: the
list is data you edit.

**Size limit** (GB, default 20, 0 for none). One number for all of a project's
`$XHAOS_PROJECT_CACHE` folders in the list, together. When a *Clean build
caches* hook runs for a project, whether or not its agent made worktrees, and
they hold more than the limit, the oldest go first, by their latest change,
until it fits. A folder a build holds a lock on (cargo's `.cargo-lock`, uv's
`.lock`), or that was written to in the last ten minutes, is left alone and
said so. The run log shows the folders removed and adds the bytes to what the
run freed. The limit carried over from the earlier setting.
