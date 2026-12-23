# Workflows: design

Status: **design and prototype, nothing runs.** The prototype is a Workflows tab
on fixtures (`frontend/src/ui/Workflows.tsx`, Developer mode is not needed: it is
a tab next to Agents and Draw). The language, its checker and its JSON Schema are
real and tested (`frontend/src/workflows/`, `docs/workflows.schema.json`); there is
no engine, no database table and no Go code. Written against `origin/main` at
`5205448` and the hook actions of PR #28 (`feat/hook-actions`), which are not in
`main` yet.

## 1. The short version

- A **workflow** is a text file (YAML) of three kinds of cards:
  **events** (what happened), **triggers** (an event plus conditions, or a wait
  for an event in the middle of a run) and **actions** (what to do).
- The **text is the source of truth.** Agents and the supervisor read and write
  it; the owner may too. The **canvas is the human view**: drawn from the text,
  editable, every edit written back into the text. A JSON Schema, generated from
  one catalog of event and action types, describes the file; a checker gives
  messages a model can act on.
- A **run** is one execution. It is stored step by step in the database, so it
  survives a restart, can wait for days, and says where it is and why it stopped.
- **Hooks become one-step workflows** (one trigger, one action). Settings → Hooks
  goes; its Runs log becomes workflow runs. Build caches and Command environment
  stay settings.
- Everything an agent can not do alone is built in: **long waits**, **steps that
  must happen**, **fresh independent contexts**, **a model per step**, **recovery
  after a restart**. Section 2 says why a single agent can not.
- There is **no install or deploy action**, on purpose. Anything that changes
  something outside Xhaos asks the owner first.

## 2. What a workflow does that one agent can not

An agent is a loop of model calls with one growing context. That is the right
tool for *thinking*. These are the things it is wrong for:

| Need | Why one agent fails | What a workflow does |
|---|---|---|
| **A step that must happen** ("tell me", "run the tests", "open the PR") | A model may skip, forget or reword it, and nothing proves it ran. | The step is a card. It runs when the cards before it are done, or the run fails and says so. |
| **A different, fresh reviewer** | A reviewer in the same context has seen the author’s reasoning and agrees with it. | `agent.start` is always a new agent with no history, on any provider and model, whose only input is the task text. |
| **A model per step** | One agent has one model. | Every `agent.start` and `model.switch` names its own. |
| **Waiting hours or days** (a CI result, a limit reset) | An agent that waits burns tokens or loses its context window; a closed session ends it. | A wait is a row with a deadline in the database. Nothing is running while it waits. |
| **Surviving restarts** | The turn in flight is gone. | Every step’s state is stored before and after it runs. After a restart the run resumes (section 8). |
| **A bounded loop** | An agent told to "review until it passes" has no hard stop. | `max_visits`, `limits.steps`, `limits.runtime`: a run ends at the limit and says which. |
| **Passing a verdict** | Free text between agents: the next agent must parse prose. | `submit_result` returns a declared shape; the next card reads `steps.review.verdict`. |
| **Undoing what it did** | Nobody remembers which agents were moved. | `model.switch` writes a moves ledger; `model.restore` reads it. |

What a workflow is *not* for: anything that needs judgement mid-way. That stays in
an agent. A card may start an agent; an agent may start a workflow run (by
causing an event); neither embeds the other.

## 3. The model

### 3.1 Three kinds of card

| Kind | Answers | Has |
|---|---|---|
| **Event** | What happened? | A `type` from the event catalog (section 4.3) and its parameters (for example a project, or a provider). It does nothing by itself: it names a kind of event. |
| **Trigger** | When does this go? | `event:` (an event card), `where:` (a condition), and either starts a run (no `after`) or makes a run wait (`after`, with a `timeout`). |
| **Action** | What is done? | A `type` from the action catalog (section 4.4), its `with:` fields, and how it joins and fails (`after`, `join`, `if`, `on_error`, `retries`, `timeout`, `max_visits`). |

Two cards are one idea in the owner’s words ("an event plus conditions") but are
separate here so one event card can feed several triggers, and so a mid-run wait
(an event the run waits for) uses the same cards as a start. A wait is a trigger
with `after:`. The canvas draws the event card above its trigger.

### 3.2 A run

A trigger without `after` **starts a run** when an event matches its `where`. The
run then walks the cards: a card runs when everything in its `after` is done (all
of them, or the first with `join: any`) and its `if` is true. A card whose `if` is
false is **skipped**, and so is any card that depends only on skipped cards.

```
event ──► trigger (starts) ──► action ──► action ─┬─► trigger (waits) ──► action
                                                  └─► action (if …)
```

A run has: a status (`running`, `waiting`, `succeeded`, `failed`, `stopped`), the
cards it has visited, what each produced, the event that started it, the agents it
started, and, when it did not succeed, **why** (section 7).

Runs are independent. A run reads the workflow text **as it was when it started**
(the text’s hash is stored with the run), so editing a workflow never changes a
run in flight.

### 3.3 Why not a script, a BPMN diagram, or "just prompts"

- A script can not wait for days without a process, and the owner can not see
  where it is.
- BPMN/diagram-first makes the picture the source and the model blind. Here the
  model reads and writes text it can check.
- Prompts between agents have no guarantee a step happens (section 2).

## 4. The language

### 4.1 YAML, with a JSON Schema

YAML because a model writes it well, a human reads it, comments are allowed, and
JSON is valid YAML (a model may write JSON; the file is stored as written). The
rules:

- Anchors and aliases (`&x`, `*x`) are refused: a canvas edit must change one
  value, not a shared one.
- Unknown keys are errors (a typo is not silently ignored).
- `docs/workflows.schema.json` (draft-07) is **generated** from
  `frontend/src/workflows/catalog.ts`, which also feeds the checker, the card
  inspector and the tables below. A test fails when the committed schema is stale:
  `npm run workflows:schema` rewrites it.
- The schema checks **shape** (types, enums, required fields, which fields belong
  to which type). The **checker** (`parseWorkflow`) checks what a schema can not:
  references, order, loops, timeouts. Its messages say what is wrong and how to fix
  it, for a model to read; each has a line number, which the canvas and the text
  view use.

### 4.2 A file

```yaml
workflow: review-loop            # the id: lower-case words joined by "-"
name: Review loop                # a title
description: …                   # optional
enabled: true                    # optional; a workflow nobody approved stays off
vars: { reviewer_model: openai/gpt-6 }   # names for repeated values: ${vars.x}
limits: { agents: 6, steps: 40, runtime: 12h }
events:   { <id>: { type: …, <params> } }
triggers: { <id>: { event: <event id>, where: …, after: …, timeout: … } }
actions:  { <id>: { type: …, after: …, if: …, with: { … } } }
on_fail: <action id>             # runs when the run fails or is stopped
```

Card ids are one namespace across the three sections (`^[a-z][a-z0-9_]*$`). Order
in the file does not matter; the canvas lays cards out from `after`.

### 4.3 Trigger fields

| Field | Meaning |
|---|---|
| `event`* | The event card this waits for (an id from events:). |
| `after` | Without it the trigger starts a run. With it, the run waits here once that card is done. |
| `where` | A condition on the event, e.g. event.agent.id == steps.review.agent. |
| `timeout` | How long a wait may last before it fails the run. |
| `on_timeout` | fail (default) or continue. |
| `until` | count: N waits for N matching events (a join). |
| `concurrency` | key: one run per key; on_conflict: skip or queue. |

A starting trigger with an agent event and no `where` and no `concurrency` gets a
warning: it starts a run for every event.

`concurrency: { key: "${event.agent.id}", on_conflict: skip }` is the guard every
agent-triggered workflow should have: one run per key at a time; `skip` drops the
new event, `queue` runs it after. `until: { count: 3 }` is the **join across
events** (wait for N agents to finish, N matching events).

### 4.4 Events

| Type | Meaning | Parameters | `event.…` holds |
|---|---|---|---|
| `agent.created` | A new agent or subagent exists. | `project` | `agent`, `git`, `result` |
| `agent.started` | A turn began: the agent went from not running to running. | `project` | `agent`, `git`, `result` |
| `agent.turn_ended` | A turn ended, whatever the outcome. | `project`, `outcome` | `agent`, `git`, `result`, `outcome` |
| `agent.completed` | A turn ended with the agent’s answer. | `project` | `agent`, `git`, `result` |
| `agent.waiting` | It waits for an approval, a question or an error. | `project` | `agent`, `git`, `result` |
| `agent.terminated` | You ended it for good. | `project` | `agent`, `git`, `result` |
| `agent.idle` | It has been completed, paused or idle for the given time (a timer; survives restarts). | `project`, `after`* | `agent`, `git`, `result` |
| `worktree.created` | An agent’s command created a git worktree. | `project` | `agent`, `git`, `result`, `path`, `repo` |
| `provider.limit_warning` | A window passed the warning share. | `provider`, `window` | `provider`, `window`, `resets_at`, `utilization` |
| `provider.limit_reached` | A call was refused for a used-up limit or an empty balance. Once per block. | `provider`, `window` | `provider`, `window`, `resets_at` |
| `provider.limit_reset` | A window’s reset time came (a timer; also fires after a restart). | `provider`, `window` | `provider`, `window`, `resets_at` |
| `memory.saved` | An agent saved a private note. | — | `id`, `source` |
| `time.elapsed` (new) | The given time after the trigger began to wait (or after the run started, as the first trigger of a schedule). A timer row in the database: it survives restarts. | `after`* | `at` |
| `webhook.received` (new) | An outside program (CI, a deploy tool) POSTs JSON to this workflow’s inbox link. The body is event.body. | `name`* | `body` |
| `workflow.run_finished` (new) | Another workflow’s run ended. It counts as one level of depth. | `workflow`, `status` | `workflow`, `run`, `status` |

`*` = required. Events marked *(new)* do not exist in `app/hook/event.go` today;
the rest are the real hook events (the table is the subset a workflow may use;
`command.starting` stays a setting, section 10). Waits on `time.elapsed`,
`agent.idle` and `provider.limit_reset` are timers: a row with an absolute
deadline that survives a restart (the hook engine already does this for idle).

### 4.5 Actions

| Type | What it does | `with:` fields | `steps.<id>.…` holds | Needs the owner |
|---|---|---|---|---|
| `agent.start` | A new, fresh agent: no history from the agent that caused the run. Each visit starts another one. With `result`, the agent must finish by calling submit_result, and the answer comes back as the completed event’s `result`. | `title`, `task`*, `model`*, `project`, `policy`, `result` | `agent` | no |
| `agent.message` | Wakes the agent like a message from you, shown as coming from the workflow. | `to`*, `text`* | `delivered` | no |
| `agent.terminate` | Terminates the agent (and its subagents). | `agent`* | `ended` | no |
| `model.switch` | Moves agents to another provider and model, like the model menu. Every move is written to the moves ledger so it can be undone, even if this run is stopped. | `agents`*, `to`* | `moved`, `count` | no |
| `model.restore` | Moves agents back to where the moves ledger says they were, unless someone has since changed their model. | `moved`* | `restored`, `count`, `kept` | no |
| `command` | A shell command in Xhaos’s sandbox. The exact text is approved when you enable the workflow, and again after any edit; it gets no secrets. | `run`*, `in`, `access`, `timeout` | `ok`, `exit_code`, `output` | text approved on enable |
| `clean_caches` | Removes git-ignored cache folders from the worktrees the event’s agent created (Settings → Build caches says which). | — | `freed` | no |
| `github.pull_request` (new) | Pushes the branch and opens a PR with a secret you named (its hosts must include github.com). Each run waits for your OK in Questions. There is no install or deploy action, by design. | `head`*, `base`, `title`*, `body`, `secret`* | `url`, `number` | each run asks |
| `owner.ask` (new) | Puts a question in Questions and waits for the answer. | `question`*, `options` | `answer` | no |
| `notify` | A toast with a link, optionally a browser notification and a webhook POST (public addresses only). | `message`*, `link`, `webhook` | — | no |

Every action also takes these fields next to `with:`:

| Field | Meaning |
|---|---|
| `after` | Which cards must be done first. A list means all of them (join). |
| `join` | all (default) or any: with several `after`, wait for all or run on the first. |
| `if` | Run only when this is true; otherwise the card is skipped, and so is what depends only on it. |
| `on_error` | fail (default), continue or retry. |
| `retries` | With on_error: retry. Default 2. |
| `timeout` | How long the step may take. |
| `max_visits` | How many times a loop may enter this card in one run. Default 1. |
| `approval` | ask or saved. Only where the type needs one. |

`approval` is not a field to set freely: a type that needs the owner’s word
(`command`, `github.pull_request`) carries it in the catalog, and the engine
would apply it whatever the text says (the prototype’s checker does not check this yet). A **command’s exact text** is approved when the workflow is
enabled and again after any change, as for command hooks today
(`approved_hash`). A model that writes or edits a workflow can never enable it.

### 4.6 Limits

| Limit | Default | Meaning |
|---|---|---|
| `depth` | 3 | How many workflow starts and messages may lead to one another (as for hooks). |
| `agents` | 5 | Agents one run may start. |
| `steps` | 50 | Card executions in one run, loops included. |
| `runtime` | 24h | How long one run may live. |
| `runs_per_hour` | 10 | Runs one workflow may start in an hour. |
| `concurrent` | 3 | Runs of one workflow active at once. |

### 4.7 Expressions and passing results

Two places take expressions: a bare **condition** (`where`, `if`) and a
`${…}` **template** inside a string (`task`, `message`, `to`). They are the same
small language: `.` access, `== != < <= > >=`, `&& || !`, string (`'…'`), number,
boolean literals and four functions: `len`, `startsWith`, `endsWith`, `contains`.
No assignment, no loops, no calls into anything else: it can not do harm and a
model can not write a program in it. A `${…}` that fills the whole value keeps its
type (an agent number stays a number); inside text it is text.

What a card may read:

| Root | Is | Valid in |
|---|---|---|
| `event.…` | the event being tested | a **trigger’s `where`** only |
| `trigger.…` | the event that **started** the run: `trigger.agent.id`, `trigger.git.branch`, … | every action, and a waiting trigger’s `where` |
| `steps.<id>.…` | what a card before this one produced | after it, never before |
| `vars.…` | the file’s `vars:` | everywhere |
| `run.…` | `id`, `visits`, `stopped_because`, `started_at` | everywhere (`stopped_because` is meant for `on_fail`) |

A **wait trigger** hands on its event as `steps.<trigger>.event`
(`steps.review_back.event.result.verdict`). An **agent.start** with a `result:`
shape forces the agent to end by calling a new `submit_result` tool; the verdict
arrives as the `result` of its `agent.completed` event, so the card after the wait
reads a field, not prose.

The checker rejects, with a message: reading a card that may not have run
(`steps.x` where `x` is not before this card on every path), an unknown field
(`steps.test.okay`: "has no ‘okay’. It has: ok, exit_code, output"), an unknown
function, and `event.` outside a trigger.

**A race the design closes.** An agent can complete between the action that
starts it and the trigger that waits for it. Events are stored in an event log
with increasing ids; a wait matches events **after the moment the card it follows
began**, not after the moment it started waiting. So `review` followed by
`review_back` can not miss a fast reviewer.

### 4.8 Waits and joins

- **Wait for an event** (a CI result, a reset, an agent): a trigger with `after`,
  an event card, a `where` that picks *the* event (`event.agent.id ==
  steps.review.agent`), and a **`timeout` that is required** (the checker refuses a
  wait with none). `on_timeout: fail` (default) fails the run; `continue` goes on
  with `steps.<trigger>.event` empty.
- **Wait for N** events: `until: { count: N }` on the trigger. For N *agents*
  (each started by an earlier card) use `until` with a `where` that matches them.
- **Join** actions: `after: [a, b]` runs when both are done (`join: all`, the
  default) or when the first is (`join: any`). Skipped cards count as done for
  a join, so a branch that did not run does not block it.
- **Time**: `time.elapsed` waits a fixed time; `agent.idle` and
  `provider.limit_reset` are timers the system already keeps.

## 5. The three workflows

Each is a file that passes the checker and the JSON Schema (a test runs every one
of them). They are the fixtures of the prototype.

### 5.1 Review loop

An agent completes → a **fresh agent on another model** reviews it → problems go
**back to the original agent** → when the reviewer passes it, the owner is told.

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
  worker_done:
    type: agent.completed
  reviewer_done:
    type: agent.completed

triggers:
  finished:
    event: worker_done
    where: event.agent.origin != 'workflow'
    concurrency: { key: "${event.agent.id}", on_conflict: skip }
  review_back:
    event: reviewer_done
    after: review
    where: event.agent.id == steps.review.agent
    timeout: 2h
  fixed:
    event: worker_done
    after: send_back
    where: event.agent.id == trigger.agent.id
    timeout: 24h

actions:
  review:
    type: agent.start
    after: [finished, fixed]
    join: any
    max_visits: 3
    with:
      title: "Review of #${trigger.agent.id}"
      model: ${vars.reviewer_model}
      project: ${trigger.agent.project}
      policy: { access: ro, review: manual, commit: blocked }
      task: |
        Review the work of agent #${trigger.agent.id} on branch ${trigger.git.branch}.
        Read the diff only; change nothing. Finish by submitting a verdict.
      result:
        verdict: { enum: [pass, problems] }
        problems: { type: text }
  send_back:
    type: agent.message
    after: review_back
    if: steps.review_back.event.result.verdict == 'problems'
    with:
      to: ${trigger.agent.id}
      text: |
        The reviewer found problems. Fix them, then finish again:
        ${steps.review_back.event.result.problems}
  tell_owner:
    type: notify
    after: review_back
    if: steps.review_back.event.result.verdict == 'pass'
    with:
      message: "#${trigger.agent.id} passed review."
      link: ${trigger.agent.id}
  tell_stuck:
    type: notify
    with:
      message: "Review of #${trigger.agent.id} stopped: ${run.stopped_because}"
      link: ${trigger.agent.id}

on_fail: tell_stuck
```

How it works, and what it needed from the design:

- `finished` skips agents whose `origin` is `workflow`: the reviewer completing
  must not start another run. `concurrency` keeps one run per agent.
- `review` starts a **fresh** agent: no history, read-only policy, on
  `${vars.reviewer_model}`. `result:` makes it end with a verdict.
- `review_back` waits for *that* agent (`event.agent.id == steps.review.agent`),
  at most 2 hours.
- The verdict picks the branch with two `if`s (`send_back` / `tell_owner`): a
  card with a false `if` is skipped, not failed.
- `send_back` messages the original agent. `fixed` waits (24 h) for it to
  complete again, then `review` runs **again**: it has two `after` entries
  (`finished`, `fixed`) with `join: any`, which is how a loop enters a card.
- The loop is `review → review_back → send_back → fixed → review`. The checker
  refuses it without `max_visits` on a card of the loop. After 3 visits the run
  fails with "review: max_visits 3", and `on_fail: tell_stuck` tells the owner.
- A reviewer that never completes: `review_back` times out after 2 h, the run
  fails, `tell_stuck` runs (the fixture run r-1038 shows it).

### 5.2 Limit failover

Provider limit reached → move agents to another provider → on reset, move them
back and tell the owner.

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
  limit_hit:
    type: provider.limit_reached
    provider: claude
  limit_reset:
    type: provider.limit_reset
    provider: claude

triggers:
  limit:
    event: limit_hit
    concurrency: { key: "${event.provider}", on_conflict: skip }
  reset:
    event: limit_reset
    after: failover
    where: event.provider == trigger.provider
    timeout: 8d

actions:
  failover:
    type: model.switch
    after: limit
    with:
      agents: { provider: claude, status: [running, idle, attention] }
      to: ${vars.fallback}
  say_failover:
    type: notify
    after: failover
    if: steps.failover.count > 0
    with:
      message: "${trigger.provider} limit reached: ${steps.failover.count} agents moved to ${vars.fallback}."
  restore:
    type: model.restore
    after: reset
    with:
      moved: ${steps.failover.moved}
  say_restored:
    type: notify
    after: restore
    with:
      message: "${trigger.provider} is back: ${steps.restore.count} agents moved home, ${steps.restore.kept} left alone."

  say_stopped:
    type: notify
    with:
      message: "Failover stopped: ${run.stopped_because}. Agents may still be on ${vars.fallback}; the moves ledger can undo it."

on_fail: say_stopped
```

- Two runs of this workflow never overlap per provider (`concurrency` key).
- `model.switch` takes a **selector** and writes every move to a **moves ledger**
  (`agent, from, run`). `model.restore` reads it and **leaves alone an agent whose
  model someone changed since** (`kept`), so the owner’s own choice is never undone.
- `reset` waits up to 8 days for `provider.limit_reset`. This is a timer row, so
  a restart in between does not lose it (the fixture run r-1031 shows one).
- If the run is stopped or fails after `failover`, the agents stay moved. `on_fail`
  tells the owner, and the ledger is still there: *Move agents back* in the UI,
  or a workflow, can undo it. That is why the ledger is written by the action,
  not by the run.

### 5.3 Fix pipeline

A fix agent finishes → build and test → on pass, open a PR → tell the owner.
**Never install.**

```yaml
workflow: fix-pipeline
name: Fix pipeline
description: |-
  A fix agent finishes: build and test its branch; if that passes, open a pull
  request (after you say yes), wait for CI, and tell you. It never installs.
limits:
  runtime: 3h

events:
  fix_done:
    type: agent.completed
  ci_result:
    type: webhook.received
    name: ci

triggers:
  finished:
    event: fix_done
    where: startsWith(event.git.branch, 'fix/')
    concurrency: { key: "${event.git.branch}", on_conflict: skip }
  ci:
    event: ci_result
    after: open_pr
    where: event.body.pr == steps.open_pr.number
    timeout: 30m
    on_timeout: continue

actions:
  test:
    type: command
    after: finished
    on_error: continue
    timeout: 25m
    with:
      in: ${trigger.git.worktree}
      run: |
        go build ./... && go vet ./... && go test ./...
  open_pr:
    type: github.pull_request
    after: test
    if: steps.test.ok
    approval: ask
    with:
      head: ${trigger.git.branch}
      title: "Fix: ${trigger.agent.title}"
      body: "Opened by agent #${trigger.agent.id}. Tests passed."
      secret: github-token
  tell_failed:
    type: notify
    after: test
    if: "!steps.test.ok"
    with:
      message: "Tests failed on ${trigger.git.branch}: no PR was opened."
      link: ${trigger.agent.id}
  tell_pr:
    type: notify
    after: ci
    with:
      message: "PR ${steps.open_pr.url} is open. CI said: ${steps.ci.event.body.status}."
      link: ${trigger.agent.id}
```

- `test` is a command in the agent’s worktree. `on_error: continue` turns a
  failing exit into `steps.test.ok == false` instead of a failed run, so the
  workflow can say what happened (`tell_failed`).
- `open_pr` has `approval: ask`: the run **waits for the owner’s OK in Questions**
  before anything leaves the machine. Its secret is named, not given: the action
  uses the secret store, whose host list must include `github.com`.
- `ci` waits for a webhook the CI posts to this workflow’s inbox link; after 30
  minutes it carries on (`on_timeout: continue`) and says CI did not answer.
- There is no deploy card in the catalog. A model that writes `type: deploy` gets
  "unknown type … There is no install or deploy action, on purpose."

### 5.4 What writing them found

Things the first draft of the language did not have, found by writing these three:

1. A loop needs a **second `after` on the entry card with `join: any`**, and a hard
   `max_visits`. Without a bound rule, the review loop is an infinite loop.
2. A wait must be able to name *its* event (`steps.review.agent`), so `where` on a
   waiting trigger reads earlier steps.
3. A failing command must be a **value** (`ok`), not always a failure.
4. The **race** between starting an agent and waiting for it (section 4.7).
5. `model.restore` needs a **ledger**, not the output of the run, because a run may
   be stopped between the two.
6. `on_fail` needs to be a card: the owner must hear about a failed or stopped run.
7. A starting trigger needs a **concurrency key**, or every `agent.completed` starts
   a run (the checker warns).
8. An action that touches the outside world needs **approval as part of its type**
   (`command`, `github.pull_request`), not an optional setting.

## 6. The canvas

The canvas is a view of the text. Two directions only:

- **Text → canvas.** Nodes and edges are rebuilt from the text on every change
  (`workflows/graph.ts`): a card is below the cards in its `after`, a trigger below
  its event card, branches are side by side, the `on_fail` card is last and labelled.
  An edge that returns to a card still being walked is a **dashed back edge** (a
  loop). There is no stored layout, so there is nothing to drift from the text and
  nothing for a model to maintain. Nothing can be dragged. The only thing the canvas
  remembers is the viewport (pan and zoom), which is not part of the workflow.
- **Canvas → text.** Picking a card shows its parameters from the catalog. A change
  edits **one value in the text** through the YAML document model (comments and
  everything else are kept). The text is checked again at once; a problem shows as
  a mark on the card and a line in the Text view that jumps to the line.
  Saving is disabled while the text has errors.

Why not Excalidraw: Draw boards are free-form shapes saved as their own document.
A workflow canvas must never hold a fact the text does not (a moved box, a drawn
arrow). If free-form notes on a workflow are wanted, that is a Draw board linked from
the workflow, not part of it.

A **run** is drawn on the same canvas: each card shows what it did in that run (a
word and a mark, red only for *failed*), with its visit count (`×2`).

### 6.1 Where things are

- **The list of workflows is in the right side panel** (the Workflows tab of the panel
  column), the way Files or Boards are. It holds *New workflow*, one row per workflow
  (name, on/off, run count, latest status, "was a hook") and the latest runs.
- **The main panel is only the open workflow**: its name and *Enabled* button, then
  Canvas, Canvas + text, Runs.
- **A ⋯ menu on every row**: Disable/Enable, Open, Edit as text, View runs, Rename,
  Duplicate (the copy is off), Copy YAML, Export YAML (a `.yaml` file), Delete…
  (asks first). It is the same `<details>` menu agents have.
- **Phones** show one at a time: the list first; opening a workflow shows its page, and
  the back arrow returns to the list.

### 6.2 Colour and icons

The cards use the accent (violet; it follows Settings) and greys, and nothing else.
Kinds and types are told apart by **shape**: a small icon per kind (event, trigger,
action) and per type (`agent.start`, `command`, `notify`…), plus the kind word in
small capitals. Colour is kept only where it means something: *failed* is red, used
on the status word and mark, not on whole cards. The icons in the prototype are
**placeholders** (`workflows/icons.ts`, one function `iconFor(kind, type)`); the real
set (almost sharp, the bare minimum of rounding) replaces that one file.

### 6.3 React Flow or our own canvas

Both were built behind one switch (the *React Flow / Own* control above the canvas,
for this comparison only), drawing the same card face from the same text.

| | React Flow (`@xyflow/react` + dagre) | Own (rows + SVG) |
|---|---|---|
| Our code | `graph.ts` 82 + `WorkflowCanvas.tsx` 121 = **203 lines** | `layout.ts` 61 + `WorkflowCanvasOwn.tsx` 152 = **213 lines** |
| Pan, zoom, controls | built in | ours (wheel, pinch, buttons, fit) |
| Layout | dagre: any shape, branches side by side, back edges | rows: one column of rows, branches side by side |
| Edges | routed around cards, arrowheads, dashed loops | curved SVG, drawn by us |
| Size | about 950 KB unpacked; the Workflows chunk is about 300 KB with it (loaded only when the tab opens) | none |
| Smooth on 66 cards | 16.7 ms median, p95 16.7 ms while panning and zooming | the same |
| Looks | close; its edges are tidier at joins and loops | close; softer curves |
| Ongoing cost | upgrades, its CSS variables, its quirks | every browser, touch and wheel quirk is ours |

Measured in headless Chromium on a 66-card workflow (16 rounds of three checks and a
join): both stay at **60 frames a second** while dragging and zooming (median frame
16.7 ms, 95th percentile 16.7 ms, worst frame 33 ms once each). So smoothness is
**not a reason to pick either**; both draw every card as DOM (66 cards in the page), and 66 is nowhere near
where that hurts. React Flow can paint only what is in view (an option, off here) and
has a minimap and keyboard handling we would otherwise write. What we own is about the same amount
either way, but with React Flow it is the *graph* (which is the part that is ours),
and with the own canvas it is the *engine* (which is not).

**Pick: React Flow.** It looks as good, it holds 60 fps with the same code size, and it
spares us the engine: pointer and touch handling, zoom around the cursor, controls,
edge routing, virtualisation if workflows ever get large. The rule that the text is
the truth is kept by how we use it: nodes and edges are rebuilt from the text,
dragging and connecting are switched off, only the viewport is kept. dagre is the layout. The own canvas stays in the branch until the owner has looked
at both, then goes: `layout.ts`, `WorkflowCanvasOwn.tsx` and the switch are deleted
together; nothing else depends on them. Cost to accept: a dependency to keep
updated (MIT, widely used) and a larger chunk, loaded only when Workflows opens.

## 7. Runs: the record

Every execution is a row, and every step is a row, written before and after it
runs.

```
workflows      (id, workspace_id, text, hash, enabled, approved_hash, approved_commands, created_at, updated_at)
workflow_runs  (id, workflow_id, text_hash, status, cause_event_id, cause_text, started_at, ended_at,
                at_card, stopped_because, depth, chain, agents_started, steps_run)
workflow_steps (run_id, card, visit, attempt, status, started_at, ended_at, input_json, output_json, note, error)
workflow_waits (run_id, card, event_type, filter, since_event_id, deadline, needed, matched)
workflow_moves (id, run_id, agent_id, from_provider, from_model, to_provider, to_model, undone_at)
events         (id, workspace_id, kind, payload_json, at)          -- the event log, already kept for hooks
```

- `status` of a run: `running`, `waiting` (at a wait or an approval), `succeeded`,
  `failed`, `stopped` (by the owner or by a limit). A step: `pending`, `running`,
  `waiting`, `done`, `skipped`, `failed`.
- **`stopped_because`** is a sentence: "review_back timed out after 2h", "limit
  steps (40) reached at review (visit 4)", "stopped by you at 14:02", "restart: step
  `test` was running and has no retry". `on_fail` can quote it.
- A step stores its **input** (the templates after filling) and **output** (the fields
  the next cards read), so a run is debugged from its record alone.
- Retention: the newest 1000 runs of a workspace, as for hook runs today; a run
  that is `running` or `waiting` is never pruned.
- The UI (prototype): a run list per workflow and a recent-runs list across
  workflows; a run opens as a **history** (card, visit, status, time, what it did,
  the fields it produced) or **on the canvas**. A failed run shows *Why it stopped*
  at the top, a waiting run shows the card it is at.

## 8. Failure and restarts

Per action:

- `on_error: fail` (default): the run fails at this card; `on_fail` runs.
- `on_error: continue`: the step is `failed`, the run goes on, later cards may read
  `steps.<id>.ok` / `error`.
- `on_error: retry` with `retries` (default 2): the step runs again, each attempt is
  stored; if the last fails, `fail`.
- `timeout` on a step (default per type: commands 10 min) ends it as failed.

A run also fails or stops for: a wait’s `timeout`, a limit (section 9), the owner
pressing *Stop*, an owner’s *no* on an approval.

**Restart.** On start the engine loads every run that is `running` or `waiting`:

1. A **waiting** run: its row in `workflow_waits` is re-armed from the stored
   absolute deadline, and the event log is searched from `since_event_id` for an
   event that already matched while Xhaos was down. Nothing is lost.
2. A step that was **running** and is *idempotent by key* (`agent.start`: the
   agent carries `workflow_run`, `card`, `visit`; if it exists the step adopts it
   instead of starting a second) resumes.
3. A step that was running and is *not* idempotent (`command`, `github.pull_request`,
   `model.switch`) is marked **interrupted** and treated as failed *with a note*:
   `retry` runs it again, otherwise `on_error` applies. A model switch is safe to
   repeat because the ledger records `from`.
4. A `webhook.received` that arrived while down is lost unless the sender retries
   (open question 5).

## 9. Loop guard for a whole run

Hooks today bound **one hook’s** chain (depth 3, 10 starts and 30 messages an hour
per hook, `app/hook/guard.go`). A workflow can loop and can start agents that start
runs, so the bound is **per run and per workflow**:

- `depth`: a run records `depth` and the `chain` of workflow ids and agent numbers
  that led to it. An agent started by a run carries them; an event caused by that
  agent starts a run at `depth + 1`. At `limits.depth` (default 3) the start is
  refused and **logged as a refused run** with the chain, so the owner sees it.
- `agents`, `steps`, `runtime`: counted in `workflow_runs`; at a limit the run is
  **stopped** with `stopped_because` (and `on_fail` runs).
- `max_visits` on a card (the loop bound, required on any loop).
- `runs_per_hour`, `concurrent`: counted per workflow; over the limit the start is
  refused and logged. These are the hook engine’s hourly caps, kept as defaults.
- `concurrency` key on the trigger: one run per key.
- Workflow agents have `origin: workflow` and can be excluded with `where` (the
  review loop does). The hook flag `started_by_hook` becomes `origin: workflow`.
- Defaults are conservative and a model **may only lower** them in text it writes;
  raising them above the defaults needs the owner’s enable (the approval covers
  the limits too).

## 10. The event model

Events already exist for hooks: Xhaos writes each one to an event log and
the hook engine matches it. Workflows use **the same log**; nothing about how events
are made changes. The generalisation:

- One event = `{id, kind, at, payload}`. `kind` is a dotted name; `payload` has
  stable fields per kind (the `event.…` columns of the table in 4.4).
- The agent payload gains `git` (branch, worktree, head, changed files) and
  `result` (from `submit_result`) because workflows need both.
- New kinds: `time.elapsed`, `webhook.received`, `workflow.run_finished`. Others
  (a PR merged, a file changed) are added the same way: one entry in the catalog,
  and they appear in the schema, the checker and the card inspector.
- `command.starting` is **not** a workflow event. It is synchronous (it answers
  "what environment does this command get?" and must not wait), so it stays the
  **Command environment** setting.
- Matching happens after the event is written (as today), on the engine’s own
  goroutine; a workflow can not slow an agent’s turn.

## 11. Hooks become workflows

A hook is a one-step workflow: one event, one trigger, one action.

| Hook today | Workflow after |
|---|---|
| `event`, `project` | an **event** card of that `type`, with `project:` |
| `after_secs` (idle) | `type: agent.idle`, `after: <duration>` |
| `enabled` | `enabled:` |
| `action: clean_cache` | `clean_caches` |
| `action: command` + `command`, `approved_hash` | `command` with `run:`; the approval carries over as the saved approved text (a hash match; no re-approval) |
| `action: notify` (message, webhook) | `notify` |
| `action: start_agent` | `agent.start` (a fresh agent, as now) |
| `action: message_agent` | `agent.message` |
| `action: switch_model` | `model.switch` |
| *Set environment variables* (`command.starting`) | **stays a setting**: Settings → Command environment |
| the hook’s depth/hour guard | `limits` with the same defaults |
| Settings → Build caches | **stays a setting** (the `clean_caches` action still reads it) |

A migrated hook gets `migrated_from: hook:<id>`, a trigger with
`concurrency: { key: "${event.agent.id}", on_conflict: queue }` to keep today’s
"every event runs" meaning, and is listed with "was a hook" in the list.
`workflow: hook-clean-old-worktrees
name: Clean caches when an agent rests
description: Was the hook “Clean caches after a day”.
migrated_from: hook:3
events:
  rested:
    type: agent.idle
    after: 24h
triggers:
  rested_agent:
    event: rested
    concurrency: { key: "${event.agent.id}", on_conflict: skip }
actions:
  clean:
    type: clean_caches
    after: rested_agent
`-style examples (the two fixtures in the prototype):

```yaml
workflow: hook-clean-old-worktrees
name: Clean caches when an agent rests
description: Was the hook “Clean caches after a day”.
migrated_from: hook:3
events:
  rested:
    type: agent.idle
    after: 24h
triggers:
  rested_agent:
    event: rested
    concurrency: { key: "${event.agent.id}", on_conflict: skip }
actions:
  clean:
    type: clean_caches
    after: rested_agent
```

**Runs.** `hook_runs` rows become `workflow_runs` with one `workflow_steps` row each
(action, status, message → `note`, `bytes_freed` → `output_json.freed`, `millis`).
The Runs log (newest 1000, status and hook filters) becomes the Runs tab; its
filter by hook is the list’s filter by workflow. The agents’ `hook_depth`,
`hook_chain`, `started_by_hook` columns map to `depth`, `chain`, `origin`.

**Steps of the migration** (one release, reversible):
1. Add the workflow tables and the Workflows tab; hooks still run, in the old engine.
2. A one-time, idempotent migration (in a transaction, marked in `prefs`) writes a
   workflow per hook and its runs. The old tables are kept read-only.
3. The engine for workflows takes over the events; the hook engine is switched off.
4. Settings → Hooks is replaced by a link "Hooks are workflows now → Workflows";
   Build caches and Command environment keep their sections.
5. One release later the old tables are dropped.
Doing steps 2–3 without waits in the engine is possible: single-step workflows
need none (section 12).

## 12. What to build first

The order is chosen so each step ships something and the next one needs it.

1. **Server-side checker and schema.** A Go validator against
   `workflows.schema.json` plus the semantic rules of `model.ts`, one shared
   fixture set run by both (open question 1). Store `workflows` (text, hash,
   enabled, approval). MCP tools `workflow_list/get/save(draft)/check`: agents
   write drafts; only the owner enables.
2. **Engine core and the hooks migration.** One-step workflows with `where`,
   `concurrency`, `if`, `notify`, `command`, `clean_caches`; the run and step
   tables; the Runs tab. Migrate hooks. *This ships the tab and removes Settings →
   Hooks, with no new engine ideas.*
3. **Waits.** `workflow_waits`, timers, `since_event_id` matching, restart recovery;
   `agent.idle` and `time.elapsed` first (no new event source).
4. **Fresh agents and results.** `agent.start` with `origin: workflow`,
   `submit_result`, `agent.message`; the run-wide guard. This unlocks the **review
   loop**.
5. **Provider moves.** `model.switch`/`model.restore` and the moves ledger. This
   unlocks **limit failover**.
6. **Outside.** `webhook.received` inbox links, `github.pull_request` with the
   Questions approval. This unlocks the **fix pipeline**.
7. **Canvas editing** against the real store (the prototype is already read/write
   on fixtures); run-on-canvas from stored steps.

Prototype → production notes: the catalog moves to Go (the tables are plain data);
`workflows.schema.json` is generated from the Go catalog and the TS copy is dropped
or generated from the same JSON; `yaml` stays in the frontend for the canvas’s
text edits; `ajv` is a dev dependency used by tests only.

## 13. Open questions

1. **One checker or two?** The frontend needs one to give instant feedback; the
   server must be the authority. Writing it twice risks drift (the fixture set is a
   guard). Alternative: the server does all checking over a `Check` call (a network
   round trip per keystroke, debounced).
2. **Expression language.** A tiny own subset (here) or CEL. CEL is a real
   standard with libraries, but heavier than what the three workflows need.
3. **Who may edit a running workflow’s text, and what needs a new approval?**
   Proposal: any change to a `command` text, a new action type, a raised limit, a
   new `secret` or `webhook` target, makes the workflow `needs approval`; other
   edits do not.
4. **Do workflow agents show in the Agents tab?** They should (the owner needs to
   stop one) with a badge, like the hook badge on `feat/hook-actions`. Hidden once
   finished? Archive after the run?
5. **Webhook inbox.** Needs a public route with a per-workflow secret; today Xhaos
   has no public endpoint besides the MCP/auth ones. Retries from the sender cover
   a restart; is that enough? The first version could do without it and poll
   `command` for CI instead.
6. **Cost.** A loop that starts agents spends money. Is a `limits.tokens` or
   `limits.cost` per run wanted, using the usage report that exists?
7. **A manual start** ("run now", with a pasted or chosen event) and a **dry run**
   against a recorded event: valuable for models writing workflows, not built here.
8. **`queue` semantics** of `concurrency` (how deep, what when disabled).
9. **Phones.** The canvas works (single column); editing text on a phone is poor.
   Perhaps a phone edits parameters only.
10. **Several projects.** `project:` on events filters by name; a workflow that spans
    projects (fix in A, test in B) is not designed.
11. **Versioning.** Runs pin a hash, so editing is safe; do we keep old texts (for
    "why did this run do that")? Cheap: store a row per hash.
12. **Agents writing workflows.** The MCP tool saves a draft only. Should a draft be
    shown to the owner as a diff on the canvas before enabling? Probably yes.

## 14. The prototype and its screenshots

Run Xhaos with the frontend from this branch and open the **Workflows** tab (next to
Agents and Draw; it shows on phones too). The tab opens the **Workflows panel** on the
right and the open workflow in the main panel.

- **List** (right panel; the first screen on a phone): the five fixture workflows
  (three real, two migrated hooks) and the large one (66 cards, only for the canvas
  comparison), with run counts and the latest status, and recent runs.
  *New workflow* makes a blank one (off). The **⋯ menu** on a row does everything in
  section 6.1; Duplicate, Rename, Delete and the enable switch change the texts held
  in memory (nothing is stored: a reload returns to the fixtures).
- **Canvas** (main panel): the workflow drawn from its text, with React Flow; the
  *React Flow / Own* switch shows the other canvas. Click a card.
- **Card parameters**: type, help, one field per parameter (enums are selects), what
  later cards can read, the checker’s problems for the card; each change edits the
  text. *Delete this card* removes it from the text.
- **Canvas + text**: the text beside the canvas; picking a card selects its lines.
  Edit the text: the canvas follows; a mistake shows as a problem with a line and
  a hint. *Save* is disabled while there are errors.
- **Runs**: the run list and a run’s **history**, *why it stopped*, and *on the
  canvas*.

Screenshots (light and dark × desktop 1280×900 and phone 390×844, named
`{light,dark}-{desktop,mobile}-<n>-<name>.png`): `1-list`, `1b-actions-menu`,
`2-canvas`, `2b-canvas-own`, `3-card-parameters`, `3b-trigger-parameters` (desktop),
`4-text`, `5-run-history`, `6-run-on-canvas`, `7-failed-run`, `8-limit-failover`,
`9-fix-pipeline`, `10-problems`, `11-large-react-flow`, `11b-large-own`,
`12-hook-as-workflow`, `13-delete-confirm`.

Verified by tests (`frontend/src/workflows.test.ts`): the schema file matches the
catalog; the workflows and the two migrated hooks pass both the checker and the JSON
Schema; every fixture run refers to real cards; the graph (a card below the cards it
waits for, branches side by side, a loop as a back edge) and that the same text always
gives the same graph; every type has a placeholder icon; the list actions (duplicate,
rename, disable, delete) change the texts and a copy starts off; a canvas edit
changes one value and keeps the text; the checker catches an unbounded loop, a wait
without a timeout, a read of a card that may not have run, unknown types and fields,
aliases, unknown keys and syntax errors. Verified in a browser (throwaway server):
every screen in both themes on desktop and phone with no horizontal overflow outside
the canvas; the ⋯ menu, duplicate and delete (with its confirm) work; a canvas edit
appears in the text; the 66-card frame times above.

**Not built or verified:** any engine, database table, Go code, the hooks migration,
the MCP tools, `submit_result`, the expression *evaluator* (the checker only checks
references), real runs (the run data is made up), the real icons (placeholders),
keyboard-only use of the canvas, and a screen reader pass. Frame times are from
headless Chromium on this machine, not a phone.
