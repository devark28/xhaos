// Shared shapes for the client. View types are what the UI renders; DTO types
// mirror the Go backend's JSON (app/agent, app/provider, app/tool, app/btw).

// ---- view ------------------------------------------------------------------
export type Status = 'idle' | 'running' | 'waiting' | 'paused' | 'complete' | 'terminated';
export type EntryKind = 'user' | 'assistant' | 'tool' | 'diff' | 'approval' | 'system' | 'channel';
export type ToolState = 'pending' | 'allowed' | 'denied' | 'done' | 'failed';

export interface Attachment {
  id: string;
  name: string;
  size: number;
  type: string;
  server?: boolean; // stored by the backend (else in this browser's IndexedDB)
}

// One transcript item. Tool entries carry the call they show (callId) and
// replace each other as the call's state changes.
export interface Entry {
  kind: EntryKind;
  text: string;
  callId?: string;
  state?: ToolState;
  command?: string;
  output?: string;
  elided?: boolean; // output is left out (a long one in a snapshot): it loads when the entry is opened
  language?: string;
  seq?: number;
  attachments?: Attachment[];
  questionBatchId?: string;
  ask?: boolean; // an ask_user call (answered, not allowed)
  stagedImage?: boolean; // a board_add_image waiting for approval: its card shows the image (board.Service.StagedImage)
  board?: { id: number; name: string; added: string }; // a finished board write: "added a note to" the board, linked (board.ts boardAdded)
  via?: string; // an owner message an MCP client sent for the owner: its token's name
  hook?: string; // an owner message a hook sent: the hook's name
  at?: string; // when a status note (a system entry) was made, ISO time
}

export interface QuestionOption {
  id: string;
  label: string;
  description?: string;
}
export interface Question {
  id: string;
  title: string;
  prompt: string;
  options: QuestionOption[];
  required?: boolean;
  multiple?: boolean;
}
export interface Answer {
  choices: string[];
  text: string;
}
export interface QuestionBatch {
  id: string;
  status: 'pending' | 'answered' | 'cancelled';
  title: string;
  questions: Question[];
  answers?: Record<string, Answer>;
  answeredAt?: string;
  draft?: Record<string, Partial<Answer>>;
}

// A title the agent proposed for itself, waiting for the owner (app/agent/title.go).
export interface TitleProposal { title: string; reason?: string; at: string }

// An agent's policy (app/policy): what it may do without asking (policy.ts).
export interface Policy { access: 'ro' | 'rw'; review: 'manual' | 'auto'; commit: 'blocked' | 'review' | 'allowed' }

// Dangerously allow (package danger): until when, and the branch git is locked to.
export interface Danger { until: string; branch?: string; calls?: number } // calls: 0 or absent = the normal limit, -1 = none

export interface Agent {
  id: number;
  danger?: Danger;
  parentId?: number;
  projectId?: number;
  forkOf?: number; // forked from this agent: its history up to the fork point is this one's start
  title: string;
  status: Status;
  role?: string;
  provider?: string;
  model?: string;
  modelId?: string;
  modelLabel?: string;
  turnModelLabel?: string; // the model a turn already running keeps until it ends, after a switch made during it (agent.model "running")
  agentType?: string;
  policy?: Policy;
  prompt?: string;
  time?: string;
  progress?: number;
  message?: string;
  activity?: Entry[];
  notes?: string[];
  children?: Agent[];
  live?: string; // reply text streaming in, not yet saved
  older?: number; // the server has older transcript events, before this seq
  archivedAt?: string;
  terminatedAt?: string;
  demo?: boolean;
  demoScenario?: string;
  sample?: boolean;
  questionBatch?: QuestionBatch;
  startedByHook?: { id: number; name: string; depth: number; chain?: string }; // a hook started it (Settings → Hooks)
  titleProposal?: TitleProposal; // the agent proposes a new title; it does not wait for the answer
  createdAt?: string;
}

export interface ChannelMessage {
  id: string;
  timestamp: string;
  writer: number | string;
  readers: (number | string)[];
  text: string;
  attachments?: Attachment[];
}
export interface Channel {
  id: string;
  subject: string;
  creatorId: number;
  participants: number[];
  messages: ChannelMessage[];
  count?: number; // messages in all; from the server only the last is sent until it is opened
  loaded?: boolean; // false: messages holds only the last one; open it to load the rest
  closed?: boolean; // the user closed it; nothing more can be sent
  published?: boolean; // on its link: readable and writable from outside with its passphrase
  expiresAt?: string; // when the link stops working; none: it never does. Past it, the channel stays published until published again or unpublished
}

// A channel as the backend sends it (channel.Service.Channels).
export interface BackendChannel {
  id: number;
  subject: string;
  kind?: string;
  creatorId: number;
  members: number[];
  createdAt: string;
  closed?: boolean;
  published?: boolean;
  expiresAt?: string;
  // senderId 0: sent from outside through the link, by senderName.
  count?: number; // messages in all (the list carries only the last)
  // via "mcp": posted by an MCP client, senderName being its token's name.
  messages: { id: number; channelId: number; senderId: number; senderName?: string; via?: string; body: string; createdAt: string }[];
}

export interface Workspace {
  id: string;
  name: string;
  initials?: string;
  channel?: string;
  agents: Agent[];
  channels?: Channel[];
  backend?: boolean;
}

export interface Memory {
  id: string;
  content: string;
  workspaceId: string;
  source?: string; // "user", "agent #N" (kept when you share it), or "user (edited from agent #N's suggestion)"
  scope?: 'workspace' | 'agent'; // agent: a private note of agentId; absent (prototype mode): workspace
  agentId?: number;
  replacesId?: number; // a suggested edit for this workspace memory
  suggest?: boolean; // the agent asks you to share this note
  unreviewed?: boolean; // an agent wrote this workspace memory before notes were private; not yet kept or made private
  createdAt?: string;
  updatedAt?: string;
}

// A Draw board, as the picker lists it (the scene loads when it is opened).
export interface BoardSummary {
  id: number;
  name: string;
  createdAt: string;
  updatedAt: string;
}

// A file in an agent's artifact tray (package artifact): metadata only; the
// bytes are fetched by download or preview (artifactUrl).
export interface Artifact {
  id: number;
  workspaceId: string;
  agentId: number;
  name: string;
  version: number; // 1 for the first file of this name; saving it again adds 1
  type: string;
  size: number;
  sha256: string;
  text: boolean; // previewable as text
  image: string; // 'image/png', 'image/jpeg', 'image/gif' or 'image/webp' (found by the bytes), else ''
  tooLarge: boolean; // a picture over the preview cap: not shown, download it
  createdAt: string;
}

export interface ModelChoice {
  id: string;
  provider: string;
  model: string;
  label: string;
}

// ---- backend DTOs ----------------------------------------------------------
export interface BackendAgent {
  id: number;
  workspaceId: string;
  parentId?: number;
  projectId?: number;
  title: string;
  role?: string;
  status: string;
  provider?: string;
  model?: string;
  policy: Policy;
  createdAt: string;
  danger?: Danger;
  titleProposal?: TitleProposal;
  forkOf?: number; // forked from this agent (app/agent/fork.go)
  startedByHook?: number; // the hook that started it (Settings → Hooks), with its name
  startedByHookName?: string;
  hookDepth?: number;
  hookChain?: string;
}

export interface BackendEvent {
  workspaceId: string;
  seq: number;
  at?: string;
  agentId: number;
  kind: string;
  data: any; // shape depends on kind; see MessageData/ToolData/StatusData
}

export interface MessageData {
  from: 'owner' | 'agent' | 'system' | 'schedule' | 'tool' | 'compaction';
  body: string;
  covers?: number; // compaction: how many earlier messages it summarizes
}

export interface ToolData {
  callId: string;
  name: string;
  effect: string;
  summary: string;
  preview?: string;
  commit?: boolean;
  state: ToolState;
  by?: string;
  reason?: string;
  output?: string;
  elided?: boolean; // the output (or a write's diff) was left out for length: agent.ToolEvent has it whole
  via?: string; // answered or decided by an MCP client: its token's name
  run?: string; // the command Xhaos ran instead of the agent's (an MCP-approved commit or push)
}

export interface Snapshot {
  seq: number;
  workspace: { id: string; name: string };
  agents: BackendAgent[];
  transcript: BackendEvent[];
  older?: Record<string, number>; // agent ID -> seq before which it has older events
}

// TranscriptPage is agent.TranscriptBefore's answer: older events, in order.
export interface TranscriptPage {
  events: BackendEvent[];
  more: boolean;
  before?: number; // where the next page starts (its events can be fewer than read)
}

export interface Delta {
  workspaceId: string;
  agentId: number;
  text: string;
  reset?: boolean; // the draft is void: the call is being retried from the start
}

// What Xhaos knows about a model's images (Settings → Models).
export interface ModelImages {
  setting: string; // 'auto' | 'yes' | 'no'
  learned?: string; // 'no' once the provider refused an image
  learnedAt?: string;
}

export interface Provider {
  id: string;
  kind: string;
  name: string;
  baseUrl?: string;
  models: string[];
  hasKey: boolean;
  keyHint?: string;
  contextTokens?: number; // 0 or absent: the kind's default
  images?: Record<string, ModelImages>; // only models with a setting or a lesson
}

export interface Project {
  id: number;
  workspaceId: string;
  name: string;
  path: string; // a folder on the server
}
export interface FileEntry {
  name: string;
  path: string; // relative to the project
  dir?: boolean;
  size?: number;
}

// Token use and cost (usage.Service.Usage). Costs are USD; absent when the
// model has no price.
export interface UsageTokens { calls: number; input: number; cacheRead: number; cacheWrite: number; output: number; cost?: number }
export interface UsagePrice { model: string; input: number; output: number; cacheRead: number; cacheWrite: number; longAfter?: number; longInput?: number; longOutput?: number; source: 'built-in' | 'yours' }
export interface UsageReport {
  total: UsageTokens;
  unpriced: number;
  models: { provider: string; kind: string; model: string; price?: UsagePrice; tokens: UsageTokens; purposes: Record<string, number> }[];
  agents: { agentId: number; tokens: UsageTokens }[];
}

// What each provider has said about its limits (limit.Owner.States), from the
// answers of ordinary calls. A window is a share of an allowance (a 5-hour or
// weekly subscription window, an API key's request or token rate); it resets
// at resetsAt. block is set while a call is refused until a known time.
export interface LimitWindow { name: string; utilization?: number; resetsAt?: string; status?: 'allowed' | 'allowed_warning' | 'rejected' }
export interface LimitBlock { window: string; credit?: boolean; resetsAt?: string; message: string; at: string }
export interface ProviderLimit {
  provider: string; kind: string; name?: string; status?: string; plan?: string; source?: string; updated: string;
  windows: LimitWindow[]; credits?: { balance?: string; hasCredits: boolean; unlimited?: boolean }; block?: LimitBlock;
}

export interface ToolInfo {
  name: string;
  description: string;
  effect: 'read' | 'write' | 'exec' | 'ask' | 'contact' | 'net' | 'delete' | 'model' | 'artifact' | '';
  source: string; // built-in, channels, memory, boards, or mcp (this server's own MCP endpoint)
  // Who calls it: an agent (internal), a token or the supervisor chat through MCP (external), or both.
  audience: ToolAudience;
  scopes?: string[]; // external tools: the token scopes that reach it (any one)
}
export type ToolAudience = 'internal' | 'external' | 'both';
export interface McpTool {
  name: string;
  agentName: string;
  description: string;
  readOnly: boolean; // the server's own (untrusted) hint
}
export type McpTrust = 'ask' | 'auto' | 'read';
export interface McpServer {
  id: string;
  workspaceId: string;
  name: string;
  transport: 'stdio' | 'http';
  command?: string;
  args?: string[];
  url?: string;
  envKeys?: string[];
  headerKeys?: string[];
  trust: McpTrust;
  enabled: boolean;
  status: 'connected' | 'connecting' | 'error' | 'disabled';
  error?: string;
  tools: McpTool[];
}

export interface ToolCatalog {
  tools: ToolInfo[];
  // How agents' shell commands are confined (Landlock, package sandbox).
  sandbox?: { mode: 'auto' | 'on' | 'off'; active: boolean; abi: number; note: string };
}
