# Workflows: design

Status: **design, with engine steps 1–2 built on the old names.** The Workflows tab,
the checker, the JSON Schema, and the engine core on `feat/workflows-engine` (#215)
were written with the earlier names (`when:`, bare ids, `start.…`, `steps.…`,
`command`). This text replaces them. Section 12.2 lists what the code must change.
The JSON Schema in `docs/workflows.schema.json` already follows this text.

> **Vocabulary (owner, 25 Dec 2026).** A workflow is **trigger → event → effector**.
> **Triggers** are built into Xhaos: an agent finishing, a limit being reached, a
> webhook arriving. A trigger **dispatches an event** with its data. A workflow lists,
> under `events:`, which dispatched events start it. An **effector** does the work. In
> the file, effectors are the built-in **actions** under `actions:` (`type:`, such as
> `agent.start` or `run_command`). Actions chain with `then:` (forward) and `after:`
> (backward), and both mean the same thing. Everything that points at something in
> the file carries its kind: `actions.notify_owner`, `events.agent_finished`,
> `vars.reviewer_model`. The earlier word "When" is gone. "Hook" is used only for the
> old Settings → Hooks.
>
> **Decided by the owner (25 Dec 2026):**
>
> 1. **Custom-event limits**: 16 KB a payload, and 60 emits a minute per name
>    (section 4.4).
> 2. **`incoming.…`** is the name for the event a wait is testing, inside its `where`,
>    because `event.…` always means the event that started the run (section 4.8).
> 3. **`run.started_by`** says which entry of `events:` started the run, as a
>    reference (`'events.agent_finished'`). This is for workflows with several entries.
> 4. **`run_command` gets values through `input:`, not through `${…}` in `run:`.** The
>    `run` text is approved word for word, so it holds no templates. Values go in as
>    JSON on stdin and as `XHAOS_INPUT_<NAME>` variables (section 4.6).
> 5. **A wait's own `timeout` lives in `with:`**, next to its event. The general
>    `timeout` field (how long a step may take) is not allowed on a wait, so there is
>    only one.

## 1. The short version

- A **workflow** is a text file (YAML). It lists the **events** that start it, and its
  **actions** (what is done, and in what order).
- Xhaos's built-in **triggers** dispatch events: an agent completes, a limit is
  reached, CI posts a webhook, someone emits a custom event. When an event matches
  an entry of a workflow's `events:`, a **run** starts. Every expression of that run
  can read the event as `event.…`.
- **Actions** are the effectors, all built in: start an agent, message it, run a
  command, notify, wait for another event, emit an event, and a few more.
- Actions **chain**: `then:` says what comes next, and `after:` says what must come
  first. Lists fan out and join, `if:` picks a branch, and `max_visits` bounds a loop.
  Forwarding to another workflow is an `event.emit` action, which another workflow's
  `custom.<name>` event entry picks up.
- References always say their kind: `then: actions.notify_owner`. A bare word is just
  text.
- The **text is the source of truth.** Agents and the supervisor read and write it,
  and the owner may too. The canvas is a picture drawn from the text. A JSON Schema,
  generated from one catalog of event kinds and action types, describes the file. A
  checker gives messages a model can act on.
- A **run** is one execution. It is stored step by step in the database, so it
  survives a restart, can wait for days, and says where it is and why it stopped.
- **Settings → Hooks goes.** Each of its rules is ported by hand to a workflow with
  one event and one action. Build caches and Command environment stay settings.
- There is **no install or deploy action**, on purpose. Anything that changes
  something outside Xhaos asks the owner first.

## 2. What a workflow does that one agent can not

An agent is a loop of model calls with one growing context. That is the right
tool for *thinking*. It is the wrong tool for these:

| Need | Why one agent fails | What a workflow does |
|---|---|---|
| **A step that must happen** ("tell me", "run the tests", "open the PR") | A model may skip, forget or reword it, and nothing proves it ran. | The step is an action. It runs when the actions before it are done. If it can't run, the run fails and says so. |
| **A different, fresh reviewer** | A reviewer in the same context has seen the author’s reasoning and agrees with it. | `agent.start` is always a new agent with no history. It can use any provider and model, and its only input is the task text. |
| **A model per step** | One agent has one model. | Every `agent.start` and `model.switch` names its own model. |
| **Waiting hours or days** (a CI result, a limit reset) | An agent that waits burns tokens or loses its context window, and a closed session ends it. | A `wait` is a held event with a deadline in the database. Nothing runs while it waits. |
| **Surviving restarts** | The turn in flight is gone. | Every step's state is stored before and after it runs. After a restart the run resumes (section 8). |
| **A bounded loop** | An agent told to "review until it passes" has no hard stop. | `max_visits`, `limits.steps` and `limits.runtime`: a run ends at the limit and says which one. |
| **Passing a verdict** | Agents pass each other free text, and the next agent must parse prose. | `submit_result` returns a declared shape, and the next action reads `actions.wait_for_review.event.result.verdict`. |
| **Undoing what it did** | Nobody remembers which agents were moved. | `model.switch` writes a moves ledger, and `model.restore` reads it. |

What a workflow is *not* for: anything that needs judgement mid-way. That stays in
an agent. An action may start an agent, and an agent may start a run (by emitting
an event). Neither one embeds the other.

## 3. The model

### 3.1 Trigger → event → effector

| Part | Answers | Where it is |
|---|---|---|
| **Trigger** | What can happen? | Built into Xhaos, not written in a workflow: agents finishing, limits, webhooks, custom emits (the table in 4.4). Each one dispatches an event of its kind. |
| **Event** | What happened, exactly, and does this workflow start on it? | An entry under `events:`. It names a `type` (the event kind), the kind's settings (a project, a provider), and an optional `where:` and `concurrency:`. In the run, the event that started it is `event.…` (`event.agent.id`, `event.git.branch`). |
| **Effector** | What is done? | An entry under `actions:`: a built-in action with a `type` from the action catalog (4.5) and its inputs in `with:`. |
| **Chaining** | In what order? | `then:` on the earlier action, or `after:` on the later one, plus `if`, `join`, `max_visits`, `on_error` and `on_fail` (4.7). |

A workflow does not make things happen. It chooses which dispatched events it starts
on. The one exception is `event.emit`, which dispatches a `custom.<name>` event that
other workflows can start on.

### 3.2 A run

When a dispatched event matches an entry of `events:` (its settings, its `where` and
its `concurrency`), a **run starts**. The run first does the actions that nothing
points at (no `after`, and no other action's `then` leads to them), and the actions
whose `after` names the entry that matched. From then on, an action runs when
everything before it is done (all of it, or the first one with `join: any`) and its
`if` is true. An action whose `if` is false is **skipped**, and so is any action that
depends only on skipped ones.

```
trigger ──► event ──► action ──then──► action ─┬─► wait (for another event) ──► action
                                               └─► action (if …)
```

A run has a status (`running`, `waiting`, `succeeded`, `failed`, `stopped`), the
actions it has visited, what each produced, the event that started it, the agents it
started and, when it did not succeed, **why** (section 7).

Runs are independent. A run reads the workflow text **as it was when it started**,
because the text's hash is stored with the run. Editing a workflow never changes a
run in flight.

### 3.3 Why not a script, a BPMN diagram, or "just prompts"

- A script can not wait for days without a process running, and the owner can not
  see where it is.
- With BPMN or any diagram-first tool, the picture is the source and the model is
  blind. Here the model reads and writes text it can check.
- Prompts between agents give no guarantee that a step happens (section 2).

## 4. The language

### 4.1 YAML, with a JSON Schema

YAML, because a model writes it well, a human reads it, and comments are allowed.
JSON is also valid YAML, so a model may write JSON, and the file is stored as written.
The rules:

- Anchors and aliases (`&x`, `*x`) are refused. A canvas edit must change one
  value, not a shared one.
- Unknown keys are errors, so a typo is not silently ignored.
- `docs/workflows.schema.json` (draft-07) is **generated** from the catalog, which
  also feeds the checker, the inspector and the tables below. A test fails when the
  committed schema is stale.
- The schema checks **shape**: types, enums, required fields, which fields belong to
  which type, and the form of references. The **checker** checks what a schema can
  not: that references point at something that exists, order, loops, timeouts and
  names. Its messages say what is wrong and how to fix it, for a model to read. Each
  has a line number, which the canvas and the text view use.

### 4.2 A file

```yaml
workflow: review-loop            # the id: lower-case words joined by "-"
name: Review loop                # a title
description: …                   # optional
enabled: true                    # optional; a workflow nobody approved stays off
vars: { reviewer_model: openai/gpt-6 }   # names for repeated values: ${vars.reviewer_model}
limits: { agents: 6, steps: 40, runtime: 12h }
events:  { <id>: { type: <event kind>, <settings>, where: …, concurrency: … } }
actions: { <id>: { type: <action>, with: { … }, then: actions.<id>, after: …, if: … } }
on_fail: actions.<id>            # runs when the run fails or is stopped
```

Event and action ids are each `^[a-z][a-z0-9_]*$`. Order in the file does not
matter: the order of a run comes from `then` and `after`.

### 4.3 Naming and references

Names are read far more often than they are written. A reader should know what a
name points at from the name alone, without looking it up.

**References carry their kind.** Anything that points at something in the file is
written with its section, the same way expressions write it:

| Points at | Written | Where |
|---|---|---|
| an action | `actions.notify_owner` | `then`, `after`, `on_fail`, and expressions (`actions.run_tests.ok`) |
| an event entry | `events.agent_finished` | `after` (run only when that entry started the run), `run.started_by` |
| a variable | `vars.reviewer_model` | expressions (`${vars.reviewer_model}`) |

A bare word is plain text, never a reference. The schema refuses `then: notify_owner`,
and the checker says: "`then` points at an action: write `actions.notify_owner`". A
reference to something that does not exist gets "there is no action ‘notify_onwer’.
Did you mean `actions.notify_owner`?".

**Ids:**
- **snake_case**: lower-case words joined by `_`.
- **Actions are verb + object, at least two words**: `start_reviewer`, `notify_owner`,
  `send_back_to_author`, `wait_for_review`, `run_tests`. The checker **warns** on a
  one-word action id (`tell`, `also`, `review`, `go`) and suggests a verb + object
  form.
- **Event entries say what happened**: `agent_finished`, `limit_reached`, `ci_passed`,
  `deploy_done`. The checker warns on an event id that starts with a verb it knows from
  actions (`start_`, `send_`, `notify_`…).
- **A workflow's id says what it is for**: `review-loop`, `limit-failover`.

`then: actions.notify_owner` then reads as a sentence: "start the reviewer, then the
action ‘notify owner’".

### 4.4 Events

Each entry under `events:` names one kind of dispatched event that starts this
workflow. Every entry takes:

| Field | Meaning |
|---|---|
| `type`* | The event kind, from the table below. |
| `where` | A condition on the event, e.g. `event.agent.origin != 'workflow'`. |
| `concurrency` | `key`: one run per key. `on_conflict`: `skip` or `queue`. |

`concurrency: { key: "${event.agent.id}", on_conflict: skip }` is the guard every
agent-started workflow should have. It allows one run per key at a time: `skip` drops
the new event, and `queue` runs it after the current run. An agent event with no
`where` and no `concurrency` gets a warning, because it starts a run for every event.

The kinds, each dispatched by a trigger built into Xhaos. A `wait` (4.8) can wait for
any of them too.

| Type | Dispatched when | Settings | `event.…` holds |
|---|---|---|---|
| `agent.created` | A new agent or subagent exists. | `project` | `agent`, `git`, `result` |
| `agent.started` | A turn began: the agent went from not running to running. | `project` | `agent`, `git`, `result` |
| `agent.turn_ended` | A turn ended, whatever the outcome. | `project`, `outcome` | `agent`, `git`, `result`, `outcome` |
| `agent.completed` | A turn ended with the agent’s answer. | `project` | `agent`, `git`, `result` |
| `agent.waiting` | It waits for an approval, a question or an error. | `project` | `agent`, `git`, `result` |
| `agent.terminated` | You ended it for good. | `project` | `agent`, `git`, `result` |
| `agent.idle` | It has been completed, paused or idle for the given time. This is a timer, and it survives restarts. | `project`, `idle_for`* | `agent`, `git`, `result` |
| `worktree.created` | An agent’s command created a git worktree. | `project` | `agent`, `git`, `result`, `path`, `repo` |
| `provider.limit_warning` | A window passed the warning share. | `provider`, `window` | `provider`, `window`, `resets_at`, `utilization` |
| `provider.limit_reached` | A call was refused for a used-up limit or an empty balance. Once per block. | `provider`, `window` | `provider`, `window`, `resets_at` |
| `provider.limit_reset` | A window’s reset time came. This is a timer, and it also fires after a restart. | `provider`, `window` | `provider`, `window`, `resets_at` |
| `memory.saved` | An agent saved a private note. | — | `id`, `source` |
| `manual.run` (new) | You press **Run** on this workflow. It is for this workflow only: nothing else hears it. | — | `by` (`owner`), `data`, `workflow` |
| `webhook.received` (new) | An outside program (CI, a deploy tool) POSTs JSON to this workflow's inbox link. | `name`* | `body` |
| `custom.<name>` (new) | Someone emitted that name (below). | `project` | `name`, `data`, `emitted_by`, `project` |
| `workflow.run_finished` (new) | Another workflow's run ended. It counts as one level of depth. | `workflow`, `status` | `workflow`, `run`, `status` |

`*` = required. Kinds marked *(new)* do not exist in `app/hook/event.go` today. The
rest are the real hook events. The table is the subset a workflow may use:
`command.starting` stays a setting (section 10). A run's own timers (a wait's delay
and timeout) are not in this table: they are held events addressed to one run
(section 4.8), not something a workflow starts on.

#### Custom events

A `custom.<name>` entry lets a workflow start on something nobody had to build into
Xhaos.

```yaml
events:
  deploy_done:
    type: custom.deploy_done
    project: web
    where: event.data.env == 'prod'
    concurrency: { key: "${event.data.env}", on_conflict: skip }
```

**From where it is emitted.** Four places:

| Who | How | `event.emitted_by` |
|---|---|---|
| An **agent** | The MCP tool `event_emit(name, data)`. Through the supervisor chat it is `agent` (with the chat agent's number); through an MCP token it is `mcp` (with the token's name). A worker agent has no such tool yet: agents never call the endpoint's tools. | `agent` (with its number), `mcp` |
| A **script or CI job** | `POST /xhaos/events/custom/<name>`, with `data` as the JSON body. It uses the same sign-in as the rest of `/xhaos/`, and there is no public route. | `http` |
| **You** | A **Fire** button beside the event entry, with a JSON box. | `owner` |
| **Another workflow** | The `event.emit` action (section 4.5). This is how one workflow forwards to another. | `workflow` (with its run) |

A `where` can tell these apart with `event.emitted_by`.

**How it is dispatched.**
1. Xhaos checks the name and the payload, then writes the event to the event log.
2. It finds every enabled workflow with a `custom.<name>` entry of that name, in the
   emitter's project, or with a `project:` that names it.
3. Each entry whose `where` passes starts a run (subject to `concurrency` and limits).
   A run waiting for that name (a `wait` on `custom.<name>`) is also offered it.
4. If nobody listens, the event stays in the log and nothing runs. The emitter is
   told "logged, 0 runs started".

The emitter gets back the event id and the runs started. An agent that emits stays
inside the loop guard of section 9: the event carries the emitter's depth and chain.

- **Name.** `custom.`, then lower-case letters, digits and `_`, starting with a letter,
  at most 40 characters after the dot (`custom.deploy_done`, not `custom.Deploy-Done`).
  The prefix keeps custom names from ever colliding with built-in kinds.
- **Payload.** Free JSON, read as `event.data.…`. The checker does not know its
  shape, so any `event.data.<path>` is accepted. A path that is missing at run time is
  empty, not an error. The payload is **untrusted input**, like `webhook.received`: it
  is data to read, never text that runs.
- **Limits (owner, 25 Dec):** at most **16 KB** a payload, and at most **60 emits a
  minute per name**. A larger payload or a faster emitter is refused, and the emitter
  sees an error. They are constants in `app/workflow/config.go`.
- **`webhook.received` stays.** It is the outside door, with its own link and secret
  (open question 5). `custom.<name>` is the inside one. Built as one link and one
  secret per workflow and inbox name: `POST /xhaos/webhook/<workspace>/<workflow
  id>/<name>` with `Authorization: Bearer <secret>`. The secret is random (192 bits),
  shown once, kept as a SHA-256 hash, and a new one replaces the old at once; wrong
  secrets are refused alike and slowed down per address; the body is JSON, at most
  16 KB, 60 a minute a link; it starts runs of that workflow only. A webhook that came
  while Xhaos was down is lost unless the sender retries.

#### The Run button (`manual.run`)

A workflow starts by hand with `manual.run`, an event kind like any other:

```yaml
events:
  by_hand:
    type: manual.run
```

The **Run** button on the workflow emits `manual.run` for that one workflow only
(`by: owner`; an optional JSON box beside it is `event.data`). Nothing is broadcast: no
other workflow hears it, and a `wait` hears it only in its own workflow's runs. The
entry takes `where` and `concurrency` like the others. A workflow with no `manual.run`
entry has the button disabled, with a tooltip that says to add one, and a link that
inserts it. A workflow that is switched off is refused with a message. Limits: 16 KB
and 60 a minute per workflow.

### 4.5 Actions

The effectors, all built in. `actions.<id>.…` is what a later action may read.

| Type | What it does | `with:` fields | `actions.<id>.…` holds | Needs the owner |
|---|---|---|---|---|
| `agent.start` | Starts a new, fresh agent, with no history from the agent that caused the run. Each visit starts another one. With `result`, the agent must finish by calling `submit_result`, and its answer comes back as the completed event's `result`. | `title`, `task`*, `model`*, `project`, `policy`, `result` | `agent` | no |
| `agent.message` | Wakes the agent like a message from you, shown as coming from the workflow. | `to`*, `text`* | `delivered` | no |
| `agent.terminate` | Terminates the agent and its subagents. | `agent`* | `ended` | no |
| `model.switch` | Moves agents to another provider and model, like the model menu. Every move is written to the moves ledger, so it can be undone even if the run is stopped. | `agents`*, `to`* | `moved`, `count` | no |
| `model.restore` | Moves agents back to where the moves ledger says they were, unless someone has changed their model since. | `moved`* | `restored`, `count`, `kept` | no |
| `run_command` | Runs your own command in Xhaos's sandbox (section 4.6). | `run`*, `input`, `in`, `access`, `timeout` | `ok`, `exit_code`, `output` | text approved on enable |
| `clean_caches` | Removes git-ignored cache folders from the worktrees the event's agent created. Settings → Build caches says which folders. | — | `freed` | no |
| `notify` | Shows a toast with a link, optionally with a browser notification and a webhook POST (public addresses only). | `message`*, `link`, `webhook` | — | no |
| `wait` | Holds the run until another event comes, or a time passes (section 4.8). | `event` or `delay`, `where`, `until`, `on_timeout`, `timeout`, the event kind's settings | `event`, `count`, `timed_out` | no |
| `event.emit` (new) | Emits `custom.<name>`, so other workflows can start on it. | `name`*, `data`, `project` | `event_id`, `runs` | no |
| `github.pull_request` (new) | Pushes the branch and opens a PR with a secret you named (its hosts must include github.com). Each run waits for your OK in Questions. There is no install or deploy action, by design. | `head`*, `base`, `title`*, `body`, `secret`* | `url`, `number` | each run asks |
| `owner.ask` (new) | Puts a question in Questions and waits for the answer. | `question`*, `options` | `answer` | no |

### 4.6 Your own work: `run_command`

Anything the catalog does not have is a `run_command`: a script of yours, a linter,
a call to another tool.

```yaml
actions:
  lint_branch:
    type: run_command
    with:
      in: ${event.git.worktree}
      run: ./scripts/lint.sh
      input: { branch: "${event.git.branch}" }
      access: ro
      timeout: 5m
    then: actions.notify_owner
```

- **`run`** is the command, as fixed text. It holds no `${…}`, because the owner
  approves the exact text when the workflow is enabled, and again after any change.
  Values reach it through **`input`**: one JSON object on stdin, and one environment
  variable `XHAOS_INPUT_<NAME>` per top-level field.
- **`in`** is the folder it runs in (a template is fine here). The default is the
  project's folder.
- **Output.** If stdout is a JSON object, `actions.<id>.output` is that object, so
  later actions read its fields (`actions.lint_branch.output.problems`). Otherwise
  `output` is the text, cut to 4 KB. `ok` and `exit_code` are always there.
  `on_error: continue` turns a failing exit into `ok == false` instead of a failed run.
- **Sandbox.** It runs in Xhaos's sandbox, through the same policy gate as an agent's
  commands, and gets no secrets.

Reusable user-defined actions (one definition shared by several workflows) may come
later (open question 14). For now, each workflow writes its own `run_command`.

### 4.7 Chaining

| Field | On an action | Meaning |
|---|---|---|
| `then` | the earlier one | What runs next: `actions.<id>`, or a list (fan out). |
| `after` | the later one | What must be done first: `actions.<id>`, or a list (all of them). An entry may be `events.<id>`: the action then runs only in runs that entry started. |
| `join` | the later one | `all` (default) or `any`: with several before it, wait for all of them, or run on the first. |
| `if` | any | Run only when this is true. Otherwise the action is skipped, and so is what depends only on it. |
| `on_error` | any | `fail` (default), `continue` or `retry`. |
| `retries` | any | With `on_error: retry`. Default 2. |
| `timeout` | any but `wait` | How long the step may take. A wait's timeout is in its `with:`. |
| `max_visits` | any | How many times a loop may enter this action in one run. Default 1. |
| `approval` | any | `ask` or `saved`. Only where the type needs one. |

`a: { then: actions.b }` and `b: { after: actions.a }` are **the same edge**. Write
whichever reads better, or both: duplicates merge, and the checker does not complain.
Use `then` for a straight sequence, read top to bottom. Use `after` for a join (`after:
[actions.run_tests, actions.run_lint]`) and for a loop's way back in.

`on_fail: actions.<id>` names an action that runs only when the run fails or is
stopped. Nothing may point at it.

`approval` is not a field to set freely. A type that needs the owner's word
(`run_command`, `github.pull_request`) carries it in the catalog, and the engine
applies it whatever the text says. A **command's exact text** is approved when the
workflow is enabled and again after any change, as for command hooks today
(`approved_hash`). A model that writes or edits a workflow can never enable it.

### 4.8 Waits: held events

In the file, a wait is an action:

```yaml
actions:
  wait_for_review:
    type: wait
    with:
      event: agent.completed
      where: incoming.agent.id == actions.start_reviewer.agent
      timeout: 2h
    then: actions.notify_owner

  wait_a_bit:
    type: wait
    with: { delay: 30m }
```

- **`with.event`**: the kind to wait for (any kind of 4.4), with that kind's settings
  beside it (`provider:`, `name:`…). **`with.where`** picks *the* event. In it,
  `incoming.…` is the event being tested, because `event.…` is always the event that
  started the run.
- **`with.timeout`** is **required** with `event` (the checker refuses a wait with
  none). `on_timeout: fail` (default) fails the run. `continue` goes on with
  `actions.<id>.event` empty and `timed_out` true.
- **`with.delay`** alone is a pure time wait.
- **`with.until: { count: N }`** waits for N matching events (a join across events,
  for N agents started earlier).

**Under the hood, a wait is a held event.**
- When a run reaches a wait, the engine schedules a **timer event addressed to that
  run**: `workflow.wake` with the run, the action and the visit, due at the delay or
  the timeout. It is written to the event log at once, and **held** until it is due.
  When it is due, it is dispatched back to the waiting run. For a `delay`, that resumes
  the run. For a `timeout`, it is the timer firing first, so the wait has timed out.
- A wait for an event also **registers the run as a listener** for that kind, with the
  `where`, from the moment the action before it began (see the race in 4.10).
- **Whichever comes first resumes the run**: a matching event, or the held timer
  event. The other one is cancelled. Both show in the event log, so the run's record
  says what it waited for, and what arrived.
- The held event and the listener are rows in the database with absolute times, so a
  restart loses neither (section 8).

**Joins** of actions: `after: [actions.a, actions.b]` runs when both are done
(`join: all`, the default) or when the first is (`join: any`). Skipped actions count
as done for a join, so a branch that did not run does not block it.

### 4.9 Limits

| Limit | Default | Meaning |
|---|---|---|
| `depth` | 3 | How many workflow starts, messages and emits may lead to one another. |
| `agents` | 5 | Agents one run may start. |
| `steps` | 50 | Action visits in one run, loops included. |
| `runtime` | 24h | How long one run may live. |
| `runs_per_hour` | 10 | Runs one workflow may start in an hour. |
| `concurrent` | 3 | Runs of one workflow active at once. |

### 4.10 Expressions and passing results

Two places take expressions: a bare **condition** (`where`, `if`), and a `${…}`
**template** inside a string (`task`, `message`, `to`). Both use the same small
language: `.` access, `== != < <= > >=`, `&& || !`, string (`'…'`), number and boolean
literals, and four functions: `len`, `startsWith`, `endsWith` and `contains`. There is
no assignment, no loop, and no call into anything else, so it can not do harm and a
model can not write a program in it. A `${…}` that fills the whole value keeps its
type (an agent number stays a number). Inside text, it is text.

What an expression may read:

| Root | Is | Valid in |
|---|---|---|
| `event.…` | the event that started the run: `event.agent.id`, `event.git.branch`, … | everywhere (in an event entry's `where`, it is the event being tested) |
| `incoming.…` | the event a `wait` is testing | that wait's `where` only |
| `actions.<id>.…` | what an earlier action produced | after it, never before |
| `vars.…` | the file's `vars:` | everywhere |
| `run.…` | `id`, `started_by` (e.g. `'events.agent_finished'`), `visits`, `stopped_because`, `started_at` | everywhere (`stopped_because` is meant for `on_fail`) |

A `wait` hands on the event it matched as `actions.<id>.event`
(`actions.wait_for_review.event.result.verdict`). An `agent.start` with a `result:`
shape forces the agent to end by calling the `submit_result` tool. The verdict arrives
as the `result` of its `agent.completed` event, so the action after the wait reads a
field, not prose.

The checker rejects these, with a message:
- reading an action that may not have run (`actions.x` where `x` is not before this
  one on every path);
- an unknown field (`actions.run_tests.okay`: "has no ‘okay’. It has: ok, exit_code,
  output");
- an unknown function;
- `incoming.` outside a wait.

**A race the design closes.** An agent can complete between the action that starts it
and the wait for it. Events are stored in a log with increasing ids. A wait listens for
events **from the moment the action before it began**, not from the moment it started
waiting. So `start_reviewer` followed by `wait_for_review` can not miss a fast
reviewer.

### 4.11 Several projects

A workflow belongs to the owner, **not to a project**. An event entry filters by
`project:` (a project name; absent means every project), and `agent.start` takes any
`project:`, so one workflow can react in one project and act in another:

```yaml
workflow: cross-review
name: Review app-a changes in app-b
events:
  app_a_agent_finished:
    type: agent.completed
    project: app-a
    where: event.agent.origin != 'workflow'
    concurrency: { key: "${event.agent.id}", on_conflict: skip }
actions:
  start_reviewer_in_app_b:
    type: agent.start
    with:
      model: openai/gpt-6
      project: app-b
      task: "Review app-a’s change #${event.agent.id}."
```

An agent started this way is an ordinary agent of project `app-b`, with that
project's folder and settings. **Shared worktrees across projects are out of scope**:
a run does not hand a git worktree from one project to another. The reviewer reads the
other project's result through `event.result` and `event.git` (a branch name and the
changed files as text), not through a shared checkout.

## 5. The three workflows

Each is a file that passes the checker and the JSON Schema. A test runs every one of
them.

### 5.1 Review loop

An agent completes. A **fresh agent on another model** reviews its work. Problems go
**back to the original agent**. When the reviewer passes it, the owner is told.

```yaml
workflow: review-loop
name: Review loop
description: |-
  A finished agent is reviewed by a fresh agent on another model. Problems go
  back to the first agent; when the reviewer passes it, you are told.
vars:
  reviewer_model: openai/gpt-6
limits:
  agents: 6
  steps: 40
  runtime: 12h

events:
  agent_finished:
    type: agent.completed
    where: event.agent.origin != 'workflow'
    concurrency: { key: "${event.agent.id}", on_conflict: skip }

actions:
  start_reviewer:
    type: agent.start
    after: [events.agent_finished, actions.wait_for_fix]
    join: any
    max_visits: 3
    with:
      title: "Review of #${event.agent.id}"
      model: ${vars.reviewer_model}
      project: ${event.agent.project}
      policy: { access: ro, review: manual, commit: blocked }
      task: |
        Review the work of agent #${event.agent.id} on branch ${event.git.branch}.
        Read the diff only; change nothing. Finish by submitting a verdict.
      result:
        verdict: { enum: [pass, problems] }
        problems: { type: text }
    then: actions.wait_for_review

  wait_for_review:
    type: wait
    with:
      event: agent.completed
      where: incoming.agent.id == actions.start_reviewer.agent
      timeout: 2h
    then: [actions.send_back_to_author, actions.notify_owner_passed]

  send_back_to_author:
    type: agent.message
    if: actions.wait_for_review.event.result.verdict == 'problems'
    with:
      to: ${event.agent.id}
      text: |
        The reviewer found problems. Fix them, then finish again:
        ${actions.wait_for_review.event.result.problems}
    then: actions.wait_for_fix

  wait_for_fix:
    type: wait
    with:
      event: agent.completed
      where: incoming.agent.id == event.agent.id
      timeout: 24h

  notify_owner_passed:
    type: notify
    if: actions.wait_for_review.event.result.verdict == 'pass'
    with:
      message: "#${event.agent.id} passed review."
      link: ${event.agent.id}

  notify_owner_stopped:
    type: notify
    with:
      message: "Review of #${event.agent.id} stopped: ${run.stopped_because}"
      link: ${event.agent.id}

on_fail: actions.notify_owner_stopped
```

How it works, and what it needed from the design:

- The `agent_finished` entry skips agents whose `origin` is `workflow`, so the
  reviewer completing does not start another run. `concurrency` keeps one run per
  agent.
- `start_reviewer` starts a **fresh** agent with no history, a read-only policy, on
  `${vars.reviewer_model}`. `result:` makes it end with a verdict.
- `wait_for_review` waits for *that* agent (`incoming.agent.id ==
  actions.start_reviewer.agent`), for at most 2 hours.
- The verdict picks the branch with two `if`s (`send_back_to_author` /
  `notify_owner_passed`). An action with a false `if` is skipped, not failed.
- `send_back_to_author` messages the original agent. `wait_for_fix` waits up to 24 h
  for it to complete again. `start_reviewer` then runs **again**: its `after` has two
  entries (`events.agent_finished`, `actions.wait_for_fix`) with `join: any`, which is
  how a loop enters an action. This uses `after` for the way back in and `then` for the
  straight run forward.
- The loop is `start_reviewer → wait_for_review → send_back_to_author → wait_for_fix →
  start_reviewer`. The checker refuses it without `max_visits` on one of its actions.
  After 3 visits the run fails with "actions.start_reviewer: max_visits 3", and
  `on_fail: actions.notify_owner_stopped` tells the owner.
- A reviewer that never completes: the held timer of `wait_for_review` fires after
  2 h, the run fails, and `notify_owner_stopped` runs.

### 5.2 Limit failover

A provider's limit is reached. Its agents move to another provider. On reset, they
move back, and the owner is told.

```yaml
workflow: limit-failover
name: Limit failover
description: |-
  When Claude’s limit is reached, move its agents to another provider. When the
  limit resets, move them back and tell you.
vars:
  fallback: openai/gpt-6
limits:
  runtime: 8d

events:
  limit_reached:
    type: provider.limit_reached
    provider: claude
    concurrency: { key: "${event.provider}", on_conflict: skip }

actions:
  move_agents_to_fallback:
    type: model.switch
    with:
      agents: { provider: claude, status: [running, idle, attention] }
      to: ${vars.fallback}
    then: [actions.notify_owner_moved, actions.wait_for_reset]

  notify_owner_moved:
    type: notify
    if: actions.move_agents_to_fallback.count > 0
    with:
      message: "${event.provider} limit reached: ${actions.move_agents_to_fallback.count} agents moved to ${vars.fallback}."

  wait_for_reset:
    type: wait
    with:
      event: provider.limit_reset
      where: incoming.provider == event.provider
      timeout: 8d
    then: actions.move_agents_back

  move_agents_back:
    type: model.restore
    with:
      moved: ${actions.move_agents_to_fallback.moved}
    then: actions.notify_owner_restored

  notify_owner_restored:
    type: notify
    with:
      message: "${event.provider} is back: ${actions.move_agents_back.count} agents moved home, ${actions.move_agents_back.kept} left alone."

  notify_owner_stopped:
    type: notify
    with:
      message: "Failover stopped: ${run.stopped_because}. Agents may still be on ${vars.fallback}; the moves ledger can undo it."

on_fail: actions.notify_owner_stopped
```

- Two runs of this workflow never overlap for one provider (the `concurrency` key).
- `model.switch` takes a **selector** and writes every move to a **moves ledger**
  (`agent, from, run`). `model.restore` reads it and **leaves alone an agent whose
  model someone has changed since** (`kept`), so the owner's own choice is never undone.
- `wait_for_reset` waits up to 8 days for `provider.limit_reset`. Its held timer and
  its listener are rows, so a restart in between does not lose them.
- If the run is stopped or fails after `move_agents_to_fallback`, the agents stay
  moved. `on_fail` tells the owner, and the ledger is still there: *Move agents back*
  in the UI, or a workflow, can undo it. That is why the action writes the ledger,
  not the run.

### 5.3 Fix pipeline

A fix agent finishes. Its branch is built and tested. On a pass, a PR is opened, and
the owner is told. **It never installs.**

```yaml
workflow: fix-pipeline
name: Fix pipeline
description: |-
  A fix agent finishes: build and test its branch; if that passes, open a pull
  request (after you say yes), wait for CI, and tell you. It never installs.
limits:
  runtime: 3h

events:
  fix_agent_finished:
    type: agent.completed
    where: startsWith(event.git.branch, 'fix/')
    concurrency: { key: "${event.git.branch}", on_conflict: skip }

actions:
  run_tests:
    type: run_command
    on_error: continue
    with:
      in: ${event.git.worktree}
      run: go build ./... && go vet ./... && go test ./...
      timeout: 25m
    then: [actions.open_pr, actions.notify_owner_failed]

  open_pr:
    type: github.pull_request
    if: actions.run_tests.ok
    approval: ask
    with:
      head: ${event.git.branch}
      title: "Fix: ${event.agent.title}"
      body: "Opened by agent #${event.agent.id}. Tests passed."
      secret: github-token
    then: actions.wait_for_ci

  wait_for_ci:
    type: wait
    with:
      event: webhook.received
      name: ci
      where: incoming.body.pr == actions.open_pr.number
      timeout: 30m
      on_timeout: continue
    then: actions.notify_owner_pr

  notify_owner_failed:
    type: notify
    if: "!actions.run_tests.ok"
    with:
      message: "Tests failed on ${event.git.branch}: no PR was opened."
      link: ${event.agent.id}

  notify_owner_pr:
    type: notify
    with:
      message: "PR ${actions.open_pr.url} is open. CI said: ${actions.wait_for_ci.event.body.status}."
      link: ${event.agent.id}
```

- `run_tests` is a command in the agent's worktree. `on_error: continue` turns a
  failing exit into `actions.run_tests.ok == false` instead of a failed run, so the
  workflow can say what happened (`notify_owner_failed`).
- `open_pr` has `approval: ask`: the run **waits for the owner's OK in Questions**
  before anything leaves the machine. Its secret is named, not given: the action uses
  the secret store, whose host list must include `github.com`.
- `wait_for_ci` waits for a webhook that CI posts to this workflow's inbox link. After
  30 minutes it carries on (`on_timeout: continue`) and says CI did not answer.
- There is no deploy action in the catalog. A model that writes `type: deploy` gets
  "unknown type … There is no install or deploy action, on purpose."

### 5.4 Forwarding to another workflow

One workflow ends by emitting an event, and another starts on it:

```yaml
workflow: announce-fix-ready
name: Announce a fix branch
events:
  fix_agent_finished:
    type: agent.completed
    where: startsWith(event.git.branch, 'fix/')
actions:
  emit_fix_ready:
    type: event.emit
    with:
      name: custom.fix_ready
      data: { branch: "${event.git.branch}", agent: "${event.agent.id}" }
```

```yaml
workflow: notify-fix-ready
name: Tell me a fix is ready
events:
  fix_ready:
    type: custom.fix_ready
actions:
  notify_owner:
    type: notify
    with:
      message: "Fix ready on ${event.data.branch} (#${event.data.agent})."
```

The second run's depth is the first's + 1 (section 9), so two workflows that emit to
each other stop at `limits.depth`.

### 5.5 What writing them found

1. A loop needs a **second `after` on its entry action with `join: any`**, and a hard
   `max_visits`. Without a bound rule, the review loop is an infinite loop.
2. A wait must be able to name *its* event (`actions.start_reviewer.agent`), so a
   wait's `where` reads earlier actions, and needs `incoming.` for the event it tests.
3. A failing command must be a **value** (`ok`), not always a failure.
4. The **race** between starting an agent and waiting for it (section 4.10).
5. `model.restore` needs a **ledger**, not the run's output, because a run may be
   stopped between the two.
6. `on_fail` must name an action: the owner must hear about a failed or stopped run.
7. An agent event entry needs a **concurrency key**, or every `agent.completed`
   starts a run (the checker warns).
8. An action that touches the outside world needs **approval as part of its type**
   (`run_command`, `github.pull_request`), not as an optional setting.
9. One-word ids (`tell`, `also`) and bare references (`after: tell`) hide what they
   are. Hence the naming and reference rules of 4.3.

## 6. The canvas

The canvas is a **picture of the text**: each event entry and action is drawn as a
card, and each `then`/`after` as an arrow. It holds nothing the text does not. Two
directions only:

- **Text → canvas.** Nodes and edges are rebuilt from the text on every change
  (`workflows/graph.ts`). Event entries are at the top. An action is drawn below what
  comes before it (by `then` or `after`), branches are side by side, and the `on_fail`
  action is last and labelled. An edge that returns to an action still being walked is
  a **dashed back edge** (a loop). There is no stored layout, so nothing can drift from
  the text and there is nothing for a model to maintain. Nothing can be dragged. The
  only thing the canvas remembers is the viewport (pan and zoom), which is not part of
  the workflow.
- **Canvas → text.** Picking a card shows its parameters from the catalog. A change
  edits **one value in the text** through the YAML document model, keeping comments
  and everything else. The text is checked again at once. A problem shows as a mark
  on the card and a line in the Text view that jumps to that line. Saving is disabled
  while the text has errors.

Why not Excalidraw: Draw boards are free-form shapes saved as their own document. A
workflow canvas must never hold a fact the text does not (a moved box, a drawn arrow).
If free-form notes on a workflow are wanted, that is a Draw board linked from the
workflow, not part of it.

A **run** is drawn on the same canvas. Each card shows what its event or action did in
that run (a word and a mark, red only for *failed*), with its visit count (`×2`).

### 6.1 Where things are

- **The list of workflows is in the right side panel** (the Workflows tab of the panel
  column), the way Files or Boards are. It holds *New workflow*, one row per workflow
  (name, on/off, run count, latest status) and the latest runs.
- **The main panel is only the open workflow**: its name and *Enabled* button, then
  Canvas, Canvas + text, Runs.
- **A ⋯ menu on every row**: Disable/Enable, Open, Edit as text, View runs, Rename,
  Duplicate (the copy is off), Copy YAML, Export YAML (a `.yaml` file), Delete…
  (asks first). It is the same `<details>` menu agents have.
- **Phones** show one thing at a time: the list first. Opening a workflow shows its
  page, and the back arrow returns to the list.

### 6.2 Colour and icons

The cards use the accent (violet; it follows Settings) and greys, and nothing else.
Events and actions are told apart by **shape**: a small icon per part and per type
(`agent.start`, `run_command`, `notify`…), plus the word *event* or *action* in small
capitals. Colour is kept only where it means something: *failed* is red, on the status
word and mark, not on whole cards. The icons in the prototype are **placeholders**
(`workflows/icons.ts`, one function `iconFor(kind, type)`). The real set replaces that
one file.

### 6.3 The canvas is React Flow

The prototype first drew the same card face on two canvases, React Flow
(`@xyflow/react` + dagre) and our own (rows + SVG), behind a switch for the owner to
compare. **The owner picked React Flow, and our own canvas and the switch are deleted.**

What the comparison found, for the record: the code we own was about the same size
(React Flow 203 lines, ours 213). On a 66-card workflow, both held 60 frames a second
while dragging and zooming (median frame 16.7 ms, 95th percentile 16.7 ms, headless
Chromium on this machine), so smoothness was not the reason. React Flow gives pan,
zoom, controls, edge routing and touch handling that we would otherwise write and keep
working in every browser. With it, the code that is ours is the *graph*, not the
drawing engine. The cost is a dependency to keep updated (MIT, widely used) and a
Workflows chunk of about 300 KB, loaded only when the tab opens.

The rule that the text is the truth is kept by how we use it. Nodes and edges are
rebuilt from the text, dragging and connecting are switched off, and only the viewport
is kept. dagre does the layout. React Flow can paint only what is in view (an option,
off here, for the day workflows get large).

### 6.4 Suggestions while typing

Typing in the Text view, or in a card's parameter field, offers **suggestions**: a
short list under the cursor that the owner may take or ignore. They never write
anything on their own. A value that is not in the list is still allowed where the
schema allows it (the checker decides, as it does today).

There are two kinds of source.

**Known from the catalog** (static, the same for every user):

| Where the cursor is | Suggested |
|---|---|
| `type:` on an event entry | every event kind (`agent.completed`, `agent.idle`, `webhook.received`, `custom.…`, …) with its one-line description |
| `type:` on an action | every action type (`agent.start`, `notify`, `wait`, `run_command`, `event.emit`, …) with its description |
| `event:` in a wait's `with:` | every event kind a wait can wait for |
| a key inside an event entry or action | only the keys valid there (`where`, `then`, `after`, `timeout`, `until`, `concurrency`…), with their type and default |
| a fixed value (`on_timeout`, `on_conflict`, `outcome`…) | the allowed values |
| `then:`, `after:`, `on_fail:` | `actions.` (and `events.` for `after:`); after the dot, the ids in this file |
| `actions.` anywhere | the action ids in this file, then that action's outputs (`.event`, `.agent`, `.ok`…) |
| `events.` | the event entry ids in this file |
| `event.…` | the fields of the events this workflow starts on (`agent.id`, `agent.project`, `git.branch`, `outcome`…) |
| `incoming.…` in a wait | the fields of that wait's event kind |
| `vars.…` | the names under `vars:` |
| a bare id where a reference goes | the same id with its kind (`notify_owner` → `actions.notify_owner`) |
| a new action id | a verb + object form when the id typed is one word (the naming warning of 4.3) |

**Known from this Xhaos** (live values, read when the editor opens and refreshed on
focus; these are the "unknown" fields the catalog can not list):

| Field | Suggested from |
|---|---|
| `project:` | the workspace's projects, by name |
| `agent:` / an agent number | current agents (`#N` and title), newest first |
| `provider:` and `model:` | the configured providers and their models (`list_models`) |
| `channel:` | open channels |
| `node:` | connected nodes |
| `custom.<name>` | custom names already emitted, or used in other workflows; a new name is still allowed |
| `secret:` | secret **names** only, never values |

A live value that no longer exists (a deleted project, a removed model) is not an
error while typing. The checker flags it as a warning on save, with the known values
as the fix.

The static half comes from the same catalog that generates the JSON Schema and drives
the checker, so suggestions, schema and checker can never disagree. The live half is
one read-only endpoint (`GET /xhaos/workflows/suggest`) returning the lists above. In
the Text view, the code editor's completion reads both. In a card field, the same
lists feed a pick-list (a combo box, so free text still works). Agents get the same
help through the `workflow_check` MCP tool, which lists the valid values with each
problem, along with the naming and reference warnings.

## 7. Runs: the record

Every execution is a row, and every step (one visit of one action) is a row, written
before and after it runs.

```
workflows      (id, workspace_id, text, hash, enabled, approved_hash, approved_commands, created_at, updated_at)
workflow_runs  (id, workflow_id, text_hash, status, started_by, cause_event_id, cause_text, started_at, ended_at,
                at_action, stopped_because, depth, chain, agents_started, steps_run)
workflow_steps (run_id, action, visit, attempt, status, started_at, ended_at, input_json, output_json, note, error)
workflow_waits (run_id, action, visit, event_type, filter, since_event_id, wake_event_id, needed, matched)
workflow_moves (id, run_id, agent_id, from_provider, from_model, to_provider, to_model, undone_at)
events         (id, workspace_id, kind, payload_json, at, due_at, run_id)   -- the event log, already kept for hooks
```

- A run's `status` is `running`, `waiting` (at a wait or an approval), `succeeded`,
  `failed` or `stopped` (by the owner or by a limit). A step's is `pending`,
  `running`, `waiting`, `done`, `skipped` or `failed`.
- **`stopped_because`** is a sentence: "actions.wait_for_review timed out after 2h",
  "limit steps (40) reached at actions.start_reviewer (visit 4)", "stopped by you at
  14:02", "restart: actions.run_tests was running and has no retry". `on_fail` can
  quote it.
- A step stores its **input** (the templates after filling) and its **output** (the
  fields later actions read), so a run can be debugged from its record alone.
- Retention: the newest 1000 runs of a workspace, as for hook runs today. A run that
  is `running` or `waiting` is never pruned.
- The UI: a run list per workflow and a recent-runs list across workflows. A run
  opens as a **history** (action, visit, status, time, what it did, the fields it
  produced) or **on the canvas**. A failed run shows *Why it stopped* at the top. A
  waiting run shows the action it is at and what it waits for.

## 8. Failure and restarts

Per action:

- `on_error: fail` (default): the run fails at this action, and `on_fail` runs.
- `on_error: continue`: the step is `failed`, and the run goes on. Later actions may
  read `actions.<id>.ok` / `error`.
- `on_error: retry` with `retries` (default 2): the step runs again, and each attempt
  is stored. If the last one fails, the run fails.
- `timeout` on a step (default per type: `run_command` 10 min) ends it as failed.

A run also fails or stops for: a wait's timeout, a limit (section 9), the owner
pressing *Stop*, or an owner's *no* on an approval.

**Restart.** On start, the engine loads every run that is `running` or `waiting`:

1. A **waiting** run: its held `workflow.wake` event is still in the log with its due
   time, and its listener row in `workflow_waits` is still there. The engine re-arms
   the timer from `due_at`, and searches the log from `since_event_id` for an event
   that already matched while Xhaos was down. Nothing is lost.
2. A step that was **running** and is *idempotent by key* resumes. For `agent.start`,
   the agent carries `workflow_run`, `action` and `visit`: if that agent exists, the
   step adopts it instead of starting a second one.
3. A step that was running and is *not* idempotent (`run_command`,
   `github.pull_request`, `model.switch`, `event.emit`) is marked **interrupted** and
   treated as failed *with a note*. `retry` runs it again; otherwise `on_error`
   applies. A model switch is safe to repeat because the ledger records `from`.
4. A `webhook.received` that arrived while Xhaos was down is lost unless the sender
   retries (open question 5).

## 9. Loop guard for a whole run

Hooks today bound **one hook's** chain (depth 3, and 10 starts and 30 messages an hour
per hook, `app/hook/guard.go`). A workflow can loop, and can start agents and emit
events that start runs, so the bound is **per run and per workflow**:

- `depth`: a run records its `depth` and the `chain` of workflow ids and agent numbers
  that led to it. An agent started by a run carries them, and so does an event emitted
  by a run or by such an agent. A run started from one of those is at `depth + 1`. At
  `limits.depth` (default 3) the start is refused and **logged as a refused run** with
  the chain, so the owner sees it.
- `agents`, `steps`, `runtime`: counted in `workflow_runs`. At a limit the run is
  **stopped** with `stopped_because`, and `on_fail` runs.
- `max_visits` on an action: the loop bound, required on any loop.
- `runs_per_hour`, `concurrent`: counted per workflow. Over the limit, the start is
  refused and logged. These are the hook engine's hourly caps, kept as defaults.
- An event entry's `concurrency` key: one run per key.
- Workflow agents have `origin: workflow` and can be excluded with `where`, as the
  review loop does. The hook flag `started_by_hook` becomes `origin: workflow`.
- The defaults are conservative, and a model **may only lower** them in text it writes.
  Raising them above the defaults needs the owner's enable (the approval covers the
  limits too).

## 10. The event model

Events already exist for hooks: Xhaos's triggers write each one to an event log, and
the hook engine matches it. Workflows use **the same log**, and nothing about how
events are made changes. An entry of `events:` is a filter on that log. The
generalisation:

- One event = `{id, kind, at, payload}`. `kind` is a dotted name, and it is the
  entry's `type`. `payload` has stable fields per kind (the `event.…` column of 4.4).
- The agent payload gains `git` (branch, worktree, head, changed files) and `result`
  (from `submit_result`), because workflows need both.
- New kinds: `webhook.received`, `workflow.run_finished`, the open namespace
  `custom.<name>`, and the internal `workflow.wake`. Others (a PR opened or merged, a
  file changed) are added the same way: a trigger in Xhaos and one entry in the
  catalog, and they appear in the schema, the checker and the suggestions.
- **Held events.** An event may carry a `due_at` and a `run_id`. It is written at once
  but dispatched only when due, and only to that run. `workflow.wake` is the one held
  kind: a wait's delay or timeout (4.8). It is not in the table of 4.4, because no
  workflow starts on it. Because it is in the log, a run's record shows when it was
  scheduled and when it fired, or that it was cancelled because the awaited event
  came first.
- **Listeners.** A waiting run is a listener on the log: a row with the kind, the
  `where` and the event id it listens from. A new event is offered first to the
  entries of `events:` (to start runs), then to the listeners (to resume them).
- `command.starting` is **not** a workflow event. It is synchronous (it answers "what
  environment does this command get?" and must not wait), so it stays the **Command
  environment** setting.
- Matching happens after the event is written, as today, on the engine's own
  goroutine, so a workflow can not slow an agent's turn.

## 11. Settings → Hooks become workflows

Today's Settings → Hooks rules are an event plus one action. Each is ported **by hand**
to a workflow with one event entry and one action.

| Hook rule today | Workflow after |
|---|---|
| `event`, `project` | an **event entry** of that `type`, with `project:` |
| `after_secs` (idle) | `type: agent.idle`, `idle_for: <duration>` |
| `enabled` | `enabled:` |
| `action: clean_cache` | `clean_caches` |
| `action: command` + `command`, `approved_hash` | `run_command` with `run:`, approved again when enabled |
| `action: notify` (message, webhook) | `notify` |
| `action: start_agent` | `agent.start` (a fresh agent, as now) |
| `action: message_agent` | `agent.message` |
| `action: switch_model` | `model.switch` |
| *Set environment variables* (`command.starting`) | **stays a setting**: Settings → Command environment |
| the rule's depth/hour guard | `limits`, with the same defaults |
| Settings → Build caches | **stays a setting** (`clean_caches` still reads it) |

The `idle_for:` name (rather than `after:`) is because `after:` already means "what
must be done first" on an action, and one word must not mean two things.

To keep today's "every event runs" meaning, a rule written as a workflow has
`concurrency: { key: "${event.agent.id}", on_conflict: queue }`. Two of them:

```yaml
workflow: clean-caches-of-resting-agents
name: Clean caches when an agent rests
description: Clean caches after a day.
events:
  agent_rested:
    type: agent.idle
    idle_for: 24h
    concurrency: { key: "${event.agent.id}", on_conflict: skip }
actions:
  clean_agent_caches:
    type: clean_caches
```

```yaml
workflow: notify-when-agent-finishes
name: Notify me when an agent finishes
events:
  agent_finished:
    type: agent.completed
    project: xhaos
    concurrency: { key: "${event.agent.id}", on_conflict: queue }
actions:
  notify_owner:
    type: notify
    with:
      message: "${event.agent.title} finished."
      link: ${event.agent.id}
```

**There is no migration.** No code converts the rules, and workflows carry no
`migrated_from`. When the engine ships, **the owner re-enters each rule by hand**
(writing YAML like the above, or asking an agent to write a draft and then enabling
it). Then **Settings → Hooks is removed**. Build caches and Command environment keep
their sections. Old `hook_runs` stay readable in the database until a release drops
them. They are not copied into `workflow_runs`.

A new workflow's runs are `workflow_runs` rows with one `workflow_steps` row each, and
the Runs tab replaces the hook Runs log (newest 1000, with status and workflow
filters). The agents' `hook_depth`, `hook_chain` and `started_by_hook` columns are
replaced by `depth`, `chain` and `origin` for workflows.

## 12. What to build first

The order is chosen so that each step ships something and the next one needs it.

1. **Server-side checker, schema and suggestions.** A Go validator against
   `workflows.schema.json`, plus the semantic rules (references, loops, timeouts,
   names), with one shared fixture set run by both checkers (open question 1). Store
   `workflows` (text, hash, enabled, approval). MCP tools
   `workflow_list/get/save(draft)/check`: agents write drafts, and only the owner
   enables. The suggestions endpoint (§6.4) and editor completion ship here, since
   they use the same catalog.
2. **Engine core.** One-event workflows with `where`, `concurrency`, `if`, `then` /
   `after`, and the actions `notify`, `run_command` and `clean_caches`. The run and
   step tables, and the Runs tab. The owner ports the hook rules by hand, then
   Settings → Hooks is removed. *This ships the tab with no new engine ideas.*
3. **Waits.** The `wait` action: held `workflow.wake` events, listeners
   (`workflow_waits`), `since_event_id` matching and restart recovery, with `delay` and
   `agent.idle` first (no new trigger).
4. **Fresh agents and results.** `agent.start` with `origin: workflow`,
   `submit_result`, `agent.message`, and the run-wide guard. This unlocks the **review
   loop**.
5. **Provider moves.** `model.switch` / `model.restore` and the moves ledger. This
   unlocks **limit failover**.
6. **Outside and forwarding.** `custom.<name>`, with the MCP tool `event_emit`, its
   HTTP endpoint, the Fire button and the `event.emit` action; `webhook.received`
   inbox links; `github.pull_request` with the Questions approval. This unlocks the
   **fix pipeline** and forwarding.
7. **Canvas editing** against the real store; run-on-canvas from stored steps.

Prototype → production notes: the catalog moves to Go (the tables are plain data);
`workflows.schema.json` is generated from the Go catalog, and the TS copy is dropped or
generated from the same JSON; `yaml` stays in the frontend for the canvas's text edits;
`ajv` is a dev dependency used by tests only.

### 12.1 Engine plan

What the Go side looks like, so steps 1 and 2 can be reviewed. **[guess]** marks a
choice nobody has confirmed. The rest follows from the sections above or from code that
exists.

**Package.** One feature package, `app/workflow`: `catalog.go` (the tables of 4.4 and
4.5 as Go data), `check.go` (parse and check), `expr.go` (the expression language and
`${…}` templates), `store.go`, `service.go` (what the page and the MCP tools call),
`engine.go` (runs). YAML is `go.yaml.in/yaml/v4`. The MCP tools live in
`app/mcpserver/workflow.go` and call an interface of the service. There is no new
process and no new port.

**Tables** (steps 1 and 2). The text is the source of truth. A column exists only where
the engine must query by it. Anything else is a JSON blob, so a new field in the
language is a change to the checker, not a migration.

```
workflows      (id, workspace_id, slug, text, hash, enabled, approved_json, created_at, updated_at)   unique (workspace_id, slug)
workflow_texts (hash, text)                      -- every text a run has read, so a run can be explained later (open question 11)
workflow_runs  (id, workspace_id, workflow_id, text_hash, status, started_at, ended_at, info_json)
workflow_steps (run_id, action, visit, attempt, status, started_at, ended_at, data_json)
```

`slug` is the `workflow:` id, copied from the text on save. It is how a run, a
`workflow.run_finished` event and the MCP tools name a workflow. Name, description,
limits, event entries and actions are parsed from `text` when read. `approved_json`
holds the approved command texts (hashes) and their script fingerprints. A run's
`info_json` holds the event that started it (`cause`), `started_by` (the entry),
`depth`, `chain`, counters (`steps`, `agents`), `stopped_because` and `at_action`. A
step's `data_json` holds `input`, `output`, `note` and `error`. `workflow_waits`, the
held-event columns and `workflow_moves` arrive with steps 3 and 5. Retention: the
newest 1000 runs of a workspace, never a `running` or `waiting` one. The new tables
are created by `workflow.Migrate`, after `hook.Migrate`.

**Events in.** `hook.Engine` already turns the event log, timers and the `provider.*` /
`memory.*` emits into `hook.Event`s, and has `Subscribe`: listeners see every event, in
order, on the engine's goroutine, and must not block. The workflow engine is one such
listener. It copies the event onto its own queue and returns, and its own goroutine
matches and runs, so a workflow never slows an agent's turn (section 10). One function,
`view(ev)`, turns the `Event` into the `event.…` shape of 4.4 (`event.agent.id`,
`event.outcome`, …), so the checker's field lists and the runtime agree (tested). The
`git` and `result` fields of the agent payload are step 4. Until then `event.git` is
empty **[guess: empty, not an error]**.

**Starting a run.** For each enabled workflow of the event's workspace, for each entry
of `events:` whose `type` is the event's kind and whose settings match (`project`,
`outcome`, `provider`, `window`): evaluate `where`, then `concurrency` (skip: no run,
and a logged "skipped" row; queue: the run waits **[guess: a per-key FIFO in memory,
rebuilt from the rows on restart]**), then the limits (below). Then insert the run row
and the text row in one transaction, and hand the run to the executor. A refused start
is written as a run with status `stopped` and a `stopped_because`, so the owner sees it
(section 9).

**Running.** One goroutine per run, at most `concurrent` per workflow and 8 in total
**[guess]**. It first does the entry actions (3.2), then walks the edges. An edge is
the union of every `then` and every `after`. An action is ready when what comes before
it is done or skipped (`join`), its `if` is true, and it is below `max_visits`. Each
visit writes its step row `running` before, and `done` / `failed` / `skipped` after,
with input and output. `on_error` and `retries` apply, and `on_fail` runs when the run
fails or is stopped. Step 2 runs `notify`, `run_command` and `clean_caches`. They call
the hook package's own code (an exported `Notify`, `RunCommand` and `CleanCaches` on
`hook.Engine`, split out of the hook runners and used by both), so the sandbox, the
policy gate, the webhook rules and the cache settings are the same ones, not copies.
`run_command` adds the `input` JSON on stdin and the `XHAOS_INPUT_*` variables, and
parses a JSON object on stdout into `output`. A workflow that uses an action the engine
can not run yet (`wait`, `agent.*`, `model.*`, `event.emit`, `github.pull_request`,
`owner.ask`) saves and checks fine but **can not be enabled** until that step ships.
`SetEnabled` says which action.

**Waits, timers and restarts** (step 3, designed now so step 2 does not close it off).
A `wait` writes, in one transaction, a `workflow.wake` event with `due_at` (the delay
or the timeout) and `run_id`, and, for an event wait, a `workflow_waits` listener row:
run, action, visit, event type, filter, `since_event_id`, `wake_event_id`, `needed`,
`matched`. The due time is also an `app/timer` timer (key `run/action/visit`). Timer
handlers are at-least-once and must not block, so the handler queues a job that
dispatches the held event to its run; the run re-reads its wait and does nothing when
it is already resolved. Whichever of the listener and the wake resolves the wait
first marks the other one cancelled, in the same transaction. Event entries are
matched in memory, and listeners from the same queue against the open waits of the
workspace. On start-up the log is searched from `since_event_id` for what came while
Xhaos was down (4.10), and the held events are re-armed from `due_at`. `agent.idle`
uses its own timer (`workflow.idle`), set when the agent comes to rest and when a
workflow is enabled (as `hook.Engine.CatchUp` does for hooks), and cancelled when the
agent works again. On start, the engine loads every `running` and `waiting` run. A
running step with a retry-safe action is resumed. One without (`run_command`) is marked
`failed` with the note "interrupted by a restart", and `on_error` applies (section 8).

**Agents** (step 4). `agent.start` calls `agent.Service.Create` (the same call the hook's
`start_agent` and the MCP `create_agent` use), with the agent's origin set to `{kind:
workflow, workflow, run, action, visit, depth, chain}` **[guess: one `origin` JSON
column replaces `started_by_hook`, `hook_depth`, `hook_chain`; hook-started agents are
shown as before until the hooks are gone]**. The step is idempotent by (run, action,
visit): after a restart, it looks for an agent with that origin before making another.
**Continue** is `agent.message`: it wakes the agent, and brings a terminated one back,
as the MCP `start_agent` does. **Fork** has no action in the language yet **[guess:
`agent.start` gains `fork: { from: ${…}, at: last }`, using `agent.Service.Fork` and
its source-worktree rule; ask before building]**. The guard of section 9 is in one
place, `workflow/guard.go`. It reads `depth` and `chain` off the agent or emit that
caused the run, so a workflow-started agent's events start runs at `depth + 1`.

**Approvals.** Two kinds, as in 4.7. *Saved:* enabling a workflow with `run_command`
actions stores the hash of each command text and the fingerprints of the scripts it
names (the hook package's `scriptSet`, exported), per project folder. Editing a command
text, or a script, makes the workflow `needs approval`: it is switched off, and the run
says why. A model's `workflow_save` can never enable or approve: it writes `enabled:
false`. *Ask* (step 6): a Questions entry of a new kind, with the run and the action,
answered like an approval. The step is `waiting` until then.

**Limits.** `runs_per_hour` and `concurrent` are checked when a run would start;
`depth` comes from the causing agent or emit; `steps` and `agents` are checked when an
action is about to run; `runtime` is a deadline (a held wake in step 3, a check between
actions in step 2). The defaults are `limitDefaults` in the catalog. A workflow may
lower a limit, but may not raise it above the default without the owner's approval of
the text. Constants for the later steps stay in one file, `workflow/config.go`:
`MaxEmitBytes = 16 KB` and `MaxEmitsPerMinute = 60` per name for `custom.<name>`
**[guess: not confirmed]**, `MaxRunsKept = 1000`, `MaxActiveRuns = 8`.

**What replaces Settings → Hooks.** The Workflows tab, which is already in the app, is
the list, editor, runs and status. The hook-run log and the *Hooks* form go. In step 2
both exist side by side, so the owner can port a rule to a workflow, watch it run, and
delete the old rule. When the last rule is gone, Settings → Hooks is removed. *Build
caches*, *Command environment* and the *event log* switch keep their own sections. The
hook package stays as the event source, the cache cleaner and the command-environment
hook. Its rule rows and runner are removed in a later change, not by this one
**[guess]**. There is no migration code, as section 11 says.

**Not in steps 1–2**, so nobody looks for it there: waits and held events (3); agents
and `submit_result` (4); model moves (5); custom emits, webhooks,
`github.pull_request` and Questions approvals (6); editing the canvas on the real
store (7).

### 12.2 Changes to the code already built

Steps 1–2 on `feat/workflows-engine` were written against the earlier names. Before any
new step, they change to this text. Most of it is renaming. The shape changes are: the
`when:` section goes, waits move into `actions:` with their settings in `with:`, and
references carry their kind.

- **Catalog** (`app/workflow/catalog.go`, `frontend/src/workflows/catalog.ts`):
  `events:` stays, and an entry now holds `where` and `concurrency` itself. Remove
  `time.elapsed` from the kinds (a wait's `delay` replaces it), and rename
  `agent.idle`'s `after` to `idle_for`. Rename the `command` action to `run_command`,
  with a new `input` field and `timeout` in `with:`. Add the actions `wait` and
  `event.emit`. Regenerate `docs/workflows.schema.json`. The committed one is
  hand-written to this text, and it is the target.
- **Checker** (`check.go`, `frontend/src/workflows/model.ts`): the root keys are
  `workflow, name, description, enabled, vars, limits, events, actions, on_fail`, and
  `when` goes. Parts go from event / when / action to event / action. `then`, `after`
  and `on_fail` take `actions.<id>` (and `after` also `events.<id>`). A bare id is an
  error that names the fixed form. Edges are the union of `then` and `after`, and
  duplicates merge. Entry actions are the ones nothing points at. `with.timeout` is
  required on an event wait, and `with.delay` and `with.event` exclude each other. Add
  the naming warnings of 4.3 and the `incoming.` scope. The rest stays: loops need
  `max_visits`, reads must be of actions that ran before, and unknown keys and types
  are errors.
- **Expressions** (`expr.go`, frontend checker): the roots are `event.` (everywhere),
  `incoming.` (wait `where` only), `actions.<id>.`, `vars.` and `run.` (with
  `run.started_by`). Drop `start.` and `steps.`.
- **Engine** (`engine.go`, `run.go`, `recover.go`, `view.go`): match entries of
  `events:` directly, instead of through when cards. Walk `then`/`after` edges. Store
  `started_by` in `info_json`. Rename `card` to `action` in `workflow_steps`, `at_card`
  to `at_action`, and the `Card` type and its fields. Rename the command runner to
  `run_command`, adding stdin `input` and the JSON `output`.
- **Store / service / MCP** (`store.go`, `service.go`, `app/mcpserver/workflow.go`):
  rename `card` in outputs. `workflow_check` reports naming and reference warnings. The
  tool descriptions use trigger / event / action.
- **Frontend** (`frontend/src/workflows/*.ts`, `frontend/src/ui/Workflow*.tsx`): the
  parser, `graph.ts` (event entries at the top, edges from `then` and `after`, and no
  when cards), the inspector's labels and icons (event / action), the fixtures
  (rewritten as in section 5), and the live view.
- **Tests and fixtures** (`app/workflow/testdata/cases.json`, `*_test.go`,
  `frontend/src/workflows*.test.ts`): rewrite to the new examples. Add cases for
  `then`+`after` merging, a bare reference, a one-word id warning, `incoming.` outside a
  wait, an event wait without a timeout, and a wait with both `delay` and `event`.
- **Docs**: `docs/mcp.md`'s workflow tools.

## 13. Open questions

1. **One checker or two?** The frontend needs one for instant feedback, and the server
   must be the authority. Writing it twice risks drift (the shared fixture set is a
   guard). The alternative is that the server does all the checking over a `Check`
   call (a network round trip per keystroke, debounced).
2. **Expression language.** A tiny subset of our own (as here), or CEL. CEL is a real
   standard with libraries, but heavier than what these workflows need.
3. **Who may edit a running workflow's text, and what needs a new approval?**
   Proposal: any change to a `run_command` text, a new action type, a raised limit, or
   a new `secret` or `webhook` target makes the workflow `needs approval`. Other edits
   do not.
4. **Do workflow agents show in the Agents tab?** They should, because the owner needs
   to stop one, with a badge like the hook badge. Hidden once finished? Archived after
   the run?
5. **Webhook inbox.** It needs a public route with a per-workflow secret, and today
   Xhaos has no public endpoint besides the MCP/auth ones. Retries from the sender
   cover a restart; is that enough? The first version could do without it, and poll
   CI with a `run_command` instead.
6. **Cost.** A loop that starts agents spends money. Is a `limits.tokens` or
   `limits.cost` per run wanted, using the usage report that exists?
7. **A manual start** ("run now", with a pasted or chosen event) and a **dry run**
   against a recorded event: valuable for models writing workflows, not built here.
8. **`queue` semantics** of `concurrency`: how deep the queue is, and what happens
   when the workflow is disabled.
9. **Phones.** The canvas works (one column), but editing text on a phone is poor.
   Perhaps a phone edits parameters only.
10. **Several projects.** Decided (owner, 23 Dec 2026): a workflow is not tied to a
    project (section 4.11). Still open: whether the checker should warn when a
    `project:` names no known project, and what the list shows for a workflow that
    touches several projects.
11. **Versioning.** Runs pin a hash, so editing is safe. Do we keep old texts, for "why
    did this run do that"? It is cheap: one row per hash.
12. **Agents writing workflows.** The MCP tool saves a draft only. Should a draft be
    shown to the owner as a diff on the canvas before enabling? Probably yes.
13. **Custom event limits.** Decided (owner, 25 Dec 2026): 16 KB a payload, 60 emits a minute per name.
14. **Reusable user-defined actions.** One definition of your own work, shared by
    several workflows, with its inputs and outputs checked. Not now (owner, 25 Dec
    2026): each workflow writes its own `run_command`. It may come later.

## 14. The prototype and its screenshots

The Workflows tab on `feat/workflows-engine` shows the earlier names until section
12.2 is done, and its screenshots are retaken then. On the canvas, event entries and
actions are cards; that is the only place the word *card* is used.

- **List** (right panel; the first screen on a phone): the fixture workflows and the
  large one (66 cards, to see how the canvas copes), with run counts, the latest
  status and recent runs. *New workflow* makes a blank one, switched off. The **⋯ menu**
  on a row does everything in section 6.1.
- **Canvas** (main panel): the workflow drawn from its text, with React Flow. Click a
  card to see its event entry or action.
- **Parameters**: type, help, one field per parameter (enums are selects), what later
  actions can read, and the checker's problems. Each change edits the text.
- **Canvas + text**: the text beside the canvas. Picking a card selects its lines.
  Edit the text and the canvas follows. A mistake shows as a problem with a line and a
  hint. *Save* is disabled while there are errors.
- **Runs**: the run list, a run's **history**, *why it stopped*, and the run *on the
  canvas*.

Screenshots (light and dark, desktop 1280×900 and phone 390×844, named
`{light,dark}-{desktop,mobile}-<n>-<name>.png`) are retaken after 12.2.

**Not built or verified:** waits and held events, agent actions, model moves,
`event_emit` and its endpoint, `event.emit`, `run_command`'s `input` and JSON output,
`submit_result`, webhooks, `github.pull_request`, the suggestions endpoint, the real
icons, keyboard-only use of the canvas, and a screen-reader pass.
