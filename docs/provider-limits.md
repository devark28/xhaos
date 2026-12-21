# Provider usage and limits

Xhaos counts every model call and keeps what each provider last said about its
limits. It never calls a provider just to read usage: it uses only what the
calls agents make already return. A direct usage endpoint would need the
owner's approval first.

Code: `app/limit` (state, events, the gate), `app/llm/limits.go` (shared types
and the HTTP classifier), one `ratelimit.go` per CLI adapter, `app/usage`
(counts and cost).

## What each provider gives us

| Provider kind | Tokens | Cost | Limit state | Refused call |
| --- | --- | --- | --- | --- |
| `claude-cli` | stream-json `result.usage` (input, output, cache read/write) | none (flat rate) | `rate_limit_event` lines: `status` (allowed, allowed_warning, rejected), `resetsAt`, `rateLimitType`, `unifiedWindows.five_hour` / `seven_day` with `utilization` 0–1 | the error result (`api_error_status`, text) with the last `rate_limit_event` |
| `codex-cli` | `thread/tokenUsage/updated` | none (flat rate) | `account/rateLimits/updated` notifications (primary and secondary windows, `usedPercent`, `resetsAt`, credits, plan) when Codex sends them during a turn | turn error `usageLimitExceeded` |
| `anthropic` | `usage` in the stream | built-in price, or yours | `anthropic-ratelimit-*` response headers (requests, tokens, input and output tokens: limit, remaining, reset) | 429 with `retry-after`; spend cap 429 (no `retry-after`, says when access returns); 400 "credit balance is too low" |
| `openai` (OpenAI, DeepSeek, OpenRouter, local) | `usage` in the last chunk, with `cached_tokens` or DeepSeek's `prompt_cache_hit_tokens` | your price; OpenRouter reports `usage.cost` itself | `x-ratelimit-*` headers where the endpoint sends them | 402 (DeepSeek "Insufficient Balance", OpenRouter credits), 429 `insufficient_quota`, a 429 with a long `retry-after` |

Fields a provider does not send stay empty; nothing is guessed. Claude Code's
`unifiedWindows` is internal to its schema, so it is read defensively, with the
documented `rate_limit_info` fields as the fallback.

## Cost

The owner's price (Settings → Usage and cost, any model name, USD per million
tokens) wins, then the cost the provider reported for the call (OpenRouter),
then the built-in price. Subscriptions have no cost.

## Events

`provider.usage`, `provider.limit_warning`, `provider.limit_reached` and
`provider.limit_reset` (see [hooks.md](hooks.md)). The reset is an `app/timer`
timer, so it survives a restart. Warnings and resets are raised once per window
reset, and a refusal repeated for the same block raises nothing new.

## When a provider is out of limit

The agent stops with the reason in plain words, for example "Claude
subscription weekly limit reached, resets Tue 05:00 UTC. Send a message after
that to continue, or choose another model." A refused call is not retried
(`llm.LimitError` is skipped by the retry policy), and until the reset a new
message is answered with the same words without calling the provider. A block
with no known reset time (an empty balance) is not held back: the next call
finds out.

## Hook point for the model-switch guardrail

`limit.Service.Check(workspace, provider, model)` returns the active `Block`
(window, reset time, message) or nil. The runner asks it before each call through
`run.LimitGate`; the guardrail that switches models asks the same to pick a model
that is free. A window named for a model family (`seven_day_opus`) blocks only
that family.

## Page

Settings → Models shows each provider's windows under its row. Settings → Usage
and cost has a "By provider" table with totals and limits. The warning share is
`limit.Owner.SetSettings` (no screen for it yet).
