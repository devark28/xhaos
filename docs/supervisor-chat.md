# Supervisor chat

Design note. It says what the supervisor chat is, which options were weighed, and what was chosen.
It is written before the code; the "Built" section at the end is filled in as the work lands.

## What it is for

The owner supervises agents today from Claude Code through the MCP endpoint (`app/mcpserver`): list agents,
start them, message them, answer their questions, wait for events. The supervisor chat does the same from
inside Xhaos, so no outside client is needed. It does not replace MCP: both work on the same agents at once.

## The panel: "left panel" means the existing side panel

The page has two columns: the work column (agents, with a one-line header) and the **side panel** with the
tabs Supervisor, Questions, Files, Channels, Boards, Memories, Nodes and Settings. The request calls the panel
"left"; the owner confirmed it means this existing side panel, which sits on the **right** (30% of the width), as on
main. The chat is a tab of it. Nothing moves: an earlier attempt to put the panel on the left, with a setting for
its side, was reverted.

## Decision 1: what the supervisor is

| Option | For | Against |
| --- | --- | --- |
| A. A new kind of thing: its own loop, tables and API | Free shape | A second agent loop to keep in step: providers, retries, compaction, approvals, usage, resume after restart. Rejected. |
| B. A prompt-only helper like `/btw` (`app/btw`) | Tiny | Read-only digest; cannot act. Rejected. |
| **C. An ordinary agent with `Role = "Supervisor"`** | Same loop, providers, policy gate, transcript, usage and restart-resume for free | Needs hiding from the agent list, a tool filter, and a project folder |

**Chosen: C.** Everything the runner does for an agent it does for the supervisor.

- It is top-level, one per chat. Its first project is its working folder (`Agents.Create` requires one); its
  file tools are not offered to it, only the supervisor tools and the title and attach tools.
- It never shows in the agents list, in `list_agents`, or in `wait_for_events` (for MCP clients too): the
  chat is the owner's private conversation. MCP `send_message` to it is refused.
- Its own questions (`ask_user`) show in the Questions tab like any agent's.

## Decision 2: its tools

The tools are the MCP tools, run in-process. No second copy of the logic.

- `mcpserver` already declares each tool once (`def(...)` in `tools.go`) as a handler taking an `identity`.
  `def` is extended to also keep the tool's name, description, input schema (from the same Go input type) and
  a `run(ctx, identity, rawJSON)` function. The SDK registration and the in-process runner are two users of
  that one declaration.
- `mcpserver.Server.Local(ws, via)` returns those tools for an identity that holds all four scopes
  (`read`, `drive`, `answer`, `approve-feature-branch`), with `Via` set to `supervisor`. Scope rules inside the
  handlers are unchanged, so the supervisor can answer `ask_user` questions and approve plain git commits and
  pushes on feature branches, and nothing else: file writes, commands and protected branches stay the
  owner's, exactly as for a token with those scopes.
- A new package `app/supervisor` implements `run.ExternalTools` over those tools and registers in
  `runner.Extras`. It runs only for agents whose role is Supervisor. Each tool has an effect for the policy
  gate: the reads are `read`, the rest are `write`.

**"Within the owner's policy"** is the supervisor agent's own policy, the same Approvals setting every agent
has (manual, auto, dangerously allow). Reads always run. Under manual review each acting call (start, message,
stop, answer) waits for the owner as an approval in the chat. Under auto review it runs. No new policy concept.

## Decision 3: coexisting with MCP clients and the owner

- **Who did it.** Every action already carries `Via`; the page shows "via MCP · token". The supervisor writes
  `Via = "supervisor"` and the page shows "via supervisor". The name `supervisor` is reserved: token creation
  refuses it, so a token can not look like the supervisor. The owner's own clicks have no `Via`.
- **Two answers to one question.** `agent.Service.Decide` and `Answer` check the call's state inside one
  transaction, so the first wins and the second gets a "already answered" error. The supervisor passes that
  error to the model as the tool result ("answered by token X"), and it moves on. A test races the supervisor
  and an MCP client on one question.
- **Idempotency.** In-process calls use the same idempotency keys the MCP handlers make.

## Decision 4: where the chat lives and what it looks like

- **A "Supervisor" tab in the side panel**, first in the row, with the chat in it: the conversation scrolls above,
  the composer sits at the bottom. It is a collection-less view, so it is a tab but not a list of cards.
- The composer moves out of the work column into this tab: same editor, slash commands, attachments,
  dictation and model picker, same `state/composer.ts`. What a plain message means changes:
  it now goes to the supervisor, not "create a new agent".
- **Conversation.** Owner messages and supervisor replies as bubbles. Tool calls are one compact line each
  ("Started #14 in xhaos", "Answered #9: yes"), expandable to arguments and output. This reuses the
  transcript entry renderer from `Transcript.tsx`.
- **Status.** A strip at the top of the chat counts agents by state (running, waiting for you, idle) and each
  count jumps to those agents. Cards keep their own badges. No second status model.
- **History.** Each chat is a supervisor agent. The header has "New chat" and a History button that swaps
  the conversation for a list of earlier chats as cards (title, date, last words), each opening, renaming
  inline or deleting with a confirm. The newest open chat is the current one, and it is restored after a reload.
- **Provider switching.** It is about the agents that already exist. Every agent card's 3-dots menu has one **Model: <current> ›**
  line beside Approvals. It opens a compact picker (not a long list in the menu): every provider set up, as a group with its
  models, the current one ticked, a search box above 8 models, keyboard support. A pick in another provider switches the
  provider too. Every agent has it (sample agents, subagents, agents made before it, agents whose provider is gone) except a
  terminated one; a sample agent's choice is kept on the page only. The composer keeps its old borderless model dropdown
  next to the attach button, as it was above the agents; with a chat open, choosing there also switches the chat's model.
  The chat's own 3-dots menu has Approvals, New chat, Earlier chats and Delete, no second model list.
  A switch to a model with a much smaller window is safe: compaction runs on the new model and summarizes the old part in
  stages, oldest first, each request within the new budget (`app/run` `compact`), and saves one record.
  Changing the model keeps the transcript; replies from another provider are replayed without their thinking
  blocks, which the runner already does when the prompt prefix changes. The backend call is small:
  `agent.Service.SetModel(workspaceId, agentId, provider, model)`. The `agent.model` event also carries what the agent ran on before, who switched it (an MCP client by its token, else the owner) and whether a turn was running; the MCP tool `set_model` calls the same method. See "Switching a running agent's model" in the guide.
- **Starting an agent in a project.** The old composer was the only way to create agents. The path stays, three ways
  (a New agent button and form were tried and dropped: the owner did not want a box above the agents):
  1. In the chat, `/new <task>` still creates an agent, and `#12 ` still attaches an agent so that the message goes to it directly,
     both unchanged.
  2. Ctrl/Cmd+Alt+N detaches the recipients and focuses the chat's text box.
  3. Ask the supervisor to do it.
- **Dictation.** The mic, the timer and the waveform live in the composer's bottom row, so they come with it into
  the chat. While recording or transcribing the model dropdown hides to give the waveform the row, and the Supervisor
  tab shows a dot if you switch to another tab meanwhile.
- **The work column.** It keeps the agents and the toolbar, and a small header row (logo, workspace, an Agents / Draw switch).
  Draw keeps its canvas there; it never belonged to the composer's text box.
- **Mobile.** The chat is a tab in the bottom navigation bar like the others; the composer sits above the bar. The
  keyboard handling and the zoom (`dvh / zoom`) follow the existing panels.
- **Firefox and Chrome.** The editor is the existing `<xhaos-input>`. Scroll-follow uses the same `useFollow` as the transcripts
  (explicit scrolling, not CSS scroll anchoring, which the two browsers treat differently). **Not yet checked in a browser**: see "Not verified" below.

## Limits, stated up front

- The supervisor acts only during turns. It is not a daemon: it works when the owner writes to it, and it
  can loop on `wait_for_events` inside one turn, up to the runner's step limit. When it stops, it says what it was waiting for.
- One supervisor chat is live at a time per workspace (the newest); older ones are history, still readable
  and revivable by messaging them.
- This was built on `origin/main` as the local clone has it (`184e834`); the remote could not be fetched from the sandbox.

## Built

What landed, and what each piece reuses.

| Piece | Where | Reuses |
|---|---|---|
| The supervisor is an ordinary agent, `Role = "Supervisor"`, no project | `app/agent` (`RoleSupervisor`, `Create` allows `ProjectID == 0` for it) | the agent table, events, `Message`, `Decide`, `Terminate`; the run loop |
| Model switch from an agent's 3-dots menu and the composer's dropdown | `agent.Service.SetModel`, event `agent.model` | an event on the agent's log, so a reload and other tabs agree |
| Its tools | `app/mcpserver/local.go` (`Local`, `Supervisor = "supervisor"`) | the MCP endpoint's own `toolDef` run functions: one list, one implementation, no copy |
| Its prompt and tool set | `app/run` `Profiles`, `app/supervisor` | `run.ExternalTools` (`Specs`, `Owns`, `Prepare`, `Execute`), as MCP servers plug in |
| Approvals | `app/supervisor` maps read tools to `read` and acting tools to file-write effects | the policy `Gate` and the chat's own Approvals menu: nothing new |
| Who did it | `Via = "supervisor"`; MCP clients see no supervisor chats | the `Via` field and the "via MCP" badge in `Transcript.tsx` |
| Offline model | `sim` `supervisorTurn` | the scripted sim, so the whole path is testable without a provider |
| UI | `SupervisorChat.tsx`, `state/supervisor.ts`, `supervisor.ts` (logic, tested) | `Transcript`, `PolicyMenu`, `Confirm`, `ComposerForm`, `Agents.Create`/`Message`/`Terminate` |

Two things differ from the plan above:

- Chat deletion is `Terminate`, which already hides an agent from every list; there is no inline rename.
- The status strip's counts open the agents in the work column (`openAgents`) rather than scrolling the chat.

Tests: `app/agent` (`TestSetModel`), `app/mcpserver` (local tools equal the endpoint's; supervisor and a client race
for one answer and the second sees it already answered), `app/supervisor` (start, message, stop, answer, wait, approvals, end to end on the sim),
`frontend/src/supervisor.test.ts`, and `cmd/xhaos` (`-tags server`: every bound method names a workspace).

Not done: Firefox and Zen were not tried (see below); the supervisor does not run between the owner's messages;
the chat has no rename.

Not verified: the page was never opened in a browser. Chrome and Firefox could not start in the build sandbox
(creating a Unix socket is denied, which Chrome needs at launch; the Firefox here is a snap that exits at once). So the
layout, the mobile view, Firefox/Zen and the look of the chat are unchecked; only the types, the bundle build,
the logic tests and the backend flow driven over HTTP are. Open the page and look before merging.
