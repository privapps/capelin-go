# capelin-go

`capelin-go` is a lightweight Go runtime for AI agents. Write your agents using Claude Code, Codex, or any other AI tool — then run them with capelin-go, which is far more lightweight and controllable than the heavy runtimes those tools ship with.

## Features

- one-shot task execution
- **interactive mode** (`-i` / `--interactive`): multi-turn REPL sharing a single conversation history
- **server mode** (`--server-port PORT`): HTTP server accepting OpenAI-format requests (sync + async)
- **async mode** (`/async/...`): non-blocking requests that return a UUID; poll `/data` for results
- model loop with tool calling (`/chat/completions` and `/responses`)
- Claude-style skill discovery from:
  - `.agents/skills` (project-local)
  - `~/.agents/skills` (user-level)
- web tools: `web_search`, `fetch_page`
- file tools: `list_files`, `read_file`
- always-on multi-agent orchestration tools:
  - `create_subagent`, `run_subagent`, `await_subagent`
  - `list_subagents`, `read_subagent`, `cancel_subagent`
- opt-in mutating/risky tools:
  - `write_file`, `edit_file`, `append_file`
  - `execute_program`, `execute_skill`

## Tool safety model

- `write_file`, `edit_file`, `append_file`, `execute_program`, and `execute_skill` are **disabled by default**
- enable explicitly with repeatable `--allow-tool` flags
- subagent orchestration tools are **always enabled** (no flag needed)
- file and execution cwd are constrained to current working directory
- dangerous command patterns are blocked when execution is enabled (bypassed by `--yolo`)
- fetch blocks localhost/private network targets
- subagents inherit parent tool policy and can only further restrict allowed tools
- subagents enforce depth/children/timeout limits and bounded parallel workers
- when a parent reaches `MaxChildren`, `create_subagent` keeps a bounded pending/queued allowance without blocking the parent tool batch; a full allowance returns an actionable capacity error that can be retried after terminal children release capacity
- **`--yolo`**: enables all opt-in tools and removes path confinement (shorthand for enabling everything)

## Build

```bash
make build
```

## Test

```bash
make test
```

For package ownership, dependency direction, adapter seams, and the full source-structure validation checklist, see [Architecture and source placement](docs/architecture.md).

## Run

```bash
./capelin-go "summarize repository structure"
```

Interactive mode (multi-turn REPL with shared conversation history):

```bash
# Start with an initial question, then follow up interactively
./capelin-go -i "summarize this repo"

# Or just open the REPL directly (no initial question required)
./capelin-go -i
```

A leading `/goal` in an initial prompt supplied with `--interactive` uses the
same bounded goal workflow as entering `/goal` at the REPL:

```bash
./capelin-go --interactive --yolo '/goal inspect the repository and verify the result'
```

Other initial prompts remain ordinary interactive turns. Local slash commands
such as `/save`, `/compact`, and session commands are handled at the REPL.


- `/exit` or `/quit` ends the session without sending a prompt to the model.
- `/save` writes the latest successful textual assistant response to
  `last-response.md` in the current working folder, overwriting that file if
  it already exists.
- `/compact` summarizes the retained conversation history through the configured
  model without tools. It accepts no arguments, preserves the system prompt and
  session metadata/checklist, clears provider continuation and previously loaded
  skill bookkeeping, and can be cancelled. A failed or cancelled compaction
  leaves the existing session unchanged; compaction is manual and never
  automatic.
- `/recap` asks for a fresh concise summary of the current conversation without
  tools. A successful summary is saved as an assistant message for later turns.
- `/plan <task>` asks for an actionable plan without tools. It does not execute
  the task or change a goal checklist; a successful plan is saved as an
  assistant message for later turns.
- `/archive` saves the current conversation under
  `.capelin-go/archived/<session-id>.json` and exits interactive mode.
  Archived sessions disappear from `/session-list` and bare `--resume`; resume
  one with its explicit ID or unique prefix using `--interactive --resume <id>`
  or `/session-resume <id>`. If saving or moving the snapshot fails, the command
  reports how to recover the existing conversation and keeps the REPL open.
- `/session-new [prompt]` saves the current conversation and switches to a
  blank session; an optional prompt is sent as its first turn. Outstanding
  subagents from the previous conversation are asked to cancel and become
  invisible to the new one; a failed switch changes nothing.
- `/session-list` shows full active session IDs newest-first and marks the current
  session. Each row includes a label, recent direct input, message count, update
  time, and checklist progress. `/session-resume [ID|PREFIX]` switches to an exact
  ID, unique prefix, or newest active session; explicit IDs and unique prefixes
  also find archived sessions. After a successful switch, the REPL prints the
  selected session's last successful assistant reply once, using saved state
  and the legacy message-history fallback when needed.

Local status commands use the reserved `::` namespace. They are answered
locally from current state: they never reach the model, never append
conversation history, never change the checklist, and never persist output, so
they also work while a turn or `/goal` is running.

- `::session` prints the current session's full persisted UUID (never
  shortened, so it can be pasted into `--resume` or `/session-resume`). It
  accepts no arguments and reports a clear local message when no session is
  available.
- `::todos` shows the committed checklist, or the live worker checklist while a
  turn is active.
- `::agents` shows the coordinator/subagent tree with aggregate status counts
  (`-f`/`--full` disables question truncation). `::agent` is a deprecated alias.
  The tree is scoped to the active conversation, so `/session-new` and
  `/session-resume` start from an empty root with zero workers.
- `::limits` shows the effective runtime limits bounding the session: the active
  profile (`ordinary` or `goal`), root and goal iterations, subagent
  depth/children/parallelism/iterations/timeout, tool parallelism/timeout/retry,
  the preview budget, and the idle-hook state. It accepts no arguments.
- `::stats` shows portable process and runtime diagnostics.

- `/goal <objective>` — start a fresh bounded objective generation and checklist; prior completion claims and the previous checklist are not inherited; requires `--yolo`
- `/goal resume` — explicitly continue the current unfinished objective with
  its persisted checklist and any work already recorded; if none exists, the
  command points to `/goal <objective>`; requires `--yolo`
- `/goal` — resume the current incomplete objective with its persisted checklist and any work already recorded; requires `--yolo`

For shell automation, a quoted leading `/goal <objective>` is also supported in
one-shot mode:

```bash
./capelin-go --yolo '/goal inspect the repository and verify the result'
./capelin-go --yolo '/goal $implement apply the requested change'
```

Quote the complete argument so the shell preserves both the command and any
`$skill` references. A one-shot `/goal` must include an objective; it never
implicitly selects a saved goal. Accepted goals create a durable session under
`.capelin-go/sessions/`, and the command prints a `--resume <id>` hint. A goal
exits non-zero unless its checklist is non-empty and complete, its
`complete_goal` evidence handshake is valid, and the final session save
succeeds. Incomplete goals retain their latest state for interactive resume
with `--interactive --resume <id>` followed by bare `/goal`. Clear conversational
requests such as `finish the goal` also continue a persisted active goal.

Active interactive sessions are saved atomically under `.capelin-go/sessions/`
after successful turns, checklist updates, switches, and exit. `/archive` moves
a session snapshot to `.capelin-go/archived/`; archived snapshots stay there
when explicitly resumed and saved again. Startup resume accepts
`./capelin-go -i --resume [ID|PREFIX]`. A bare `--resume` selects the newest
valid active snapshot, while an explicit ID or unique prefix can select an
active or archived snapshot. The REPL prints the selected session's last
successful assistant reply once before processing an optional initial prompt
or showing the prompt. This display comes from saved state and makes no provider
request; older snapshots fall back to their latest non-empty assistant message.
If no assistant reply is saved, nothing is replayed. The REPL prints the
current UUID and a `--resume <id>` hint when it exits.

Goal execution is bounded: completion requires a non-empty authoritative
checklist in which every item is `completed`, plus a valid goal-only
`complete_goal` call with a non-empty summary and evidence list. A completed
checklist without that handshake is progress, not success, and triggers another
continuation or an explicit incomplete safeguard outcome. The handshake is
invalidated by later checklist changes or a new objective. Deterministic tool
errors such as missing paths, invalid arguments, disabled tools, and failed
commands are returned to the model so the goal can recover. Provider failures,
cancellation, persistence failures, stalled checklist progress, and
unrecoverable runtime errors are reported as incomplete and remain resumable
with bare `/goal`. During an accepted goal, Capelin emits an immediate
iteration status and a generic working heartbeat while a turn is active (about
five seconds initially, then every thirty seconds), including total and
current-turn elapsed time. Configure the outer limit independently with
`--max-goal-iterations N` or `MAX_GOAL_ITERATIONS` (ordinary default 20); this
does not change ordinary `--max-iterations` (default 40). Accepted goals use a
separate in-memory goal profile with outer iterations 64 and per-turn
iterations 256 by default.
`--yolo` remains the permission and safety gate; it does not select that
profile. Goal profiles are selected only for accepted `/goal` runs and are
removed when the goal completes, stops, or becomes incomplete, so subsequent
ordinary turns return to ordinary limits. A persisted active goal stores its
objective, checklist, and completion handshake only; on resume Capelin
recomputes the current goal profile from the current configuration.

Press Tab after `/` or a partial command to complete or display the available
slash commands. Bare `exit` and `quit` are ordinary prompts and are sent to
the model. Ctrl+D and the existing Ctrl+C behaviors remain available.

In interactive mode, use `$skill-name` to select a locally loaded skill as
bounded task guidance, for example `$research compare these designs`. The
reference does not execute a skill or grant tool permission; execution still
goes through the ordinary `execute_skill` policy. Press Tab after `$` or a
partial `$skill` token to complete loaded skill names, including inline
references. Unknown `$tokens` and escaped `\$tokens` remain ordinary text.
For a one-shot request, quote the shell argument so the shell does not expand
the dollar sign: `./capelin-go '$research compare these designs'`.
The syntax is local-only; server-mode requests keep `$name` as ordinary user
text.

Selected skill content is bounded, treated as untrusted task guidance, and
does not change the existing tool permissions.

On Unix-like terminals that provide bracketed-paste markers, pasting inserts the
content into the current prompt without submitting it. Press Enter to send the
prompt; multiline paste keeps its internal line breaks, and its history entry
is stored as one safe record and restored when recalled. Piped input, non-TTY
sessions, and readline fallback remain line-oriented.

While a model or tool turn is running, the prompt changes to
`[busy — Esc Esc cancels] > `. You can keep editing a draft, but Enter and
local commands are rejected and the draft is restored rather than queued. Press
Escape twice, or Ctrl+C, to cancel the active turn; the prompt shows a
cancelling state until the worker exits. After success, failure, or cancellation
the prompt returns to idle. Background assistant and tool output redraws the
prompt around the draft. Fallback input reports busy status and rejects lines
until the active turn finishes; it does not provide editable drafts or
Escape-twice handling.

**Server mode** (OpenAI-compatible proxy):

```bash
# Start server on port 8899
./capelin-go --server-port 8899

# Option 1: Hex-encoded path (useful for obfuscating the endpoint)
# Generate hex: echo -n "https://opencode.ai/inference/openai/v1/chat/completions" | xxd -p
curl -X POST "http://localhost:8899/~68747470733a2f2f6f70656e636f64652e61692f696e666572656e63652f6f70656e61692f76312f636861742f636f6d706c6574696f6e73" \
  -H "Authorization: Bearer public" \
  -d '{"model":"mimo-v2.6-flash-free","messages":[{"role":"user","content":"search for go http best practices"}]}'

# Option 2: Query parameter
curl -X POST "http://localhost:8899/?endpoint=https://opencode.ai/inference/openai/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer public" \
  -d '{"model":"mimo-v2.6-flash-free","messages":[{"role":"user","content":"search for go http best practices"}]}'
```

In server mode, browser access is disabled by default. Configure exact browser origins when needed:

```bash
SERVER_ALLOWED_ORIGINS=https://app.example.com,http://localhost:3000
```

Public HTTP and HTTPS upstream targets are allowed. Private or local targets remain blocked by default; enable `SERVER_ALLOW_PRIVATE_TARGETS=true` only when private access is intentional. Requests without an `Origin` header remain supported for CLI/server-to-server use.

- Endpoint: full URL including `/chat/completions` or `/responses` — use a hex-encoded path (`~<hex>`) or `?endpoint=` query parameter. Literal or percent-encoded URL paths are not accepted.
- API token: standard `Authorization: Bearer <token>` header
- Available tools: `web_search`, `fetch_page`, and subagent orchestration (`create_subagent`, `run_subagent`, `await_subagent`, `list_subagents`, `read_subagent`, `cancel_subagent`)
- Chat Completions responses include a `reasoning` field with LLM thinking, tool call traces, and subagent results
- Connection stays open until the agent completes (may take several minutes)
- Returns OpenAI-format response with the final result

Server mode also supports a focused non-streaming Responses request. The
supported boundary fields are `model`, optional string `instructions`, a
non-empty string `input`, optional `reasoning.effort`, and `stream: false`:

```bash
# The port is configurable; 8305 is the acceptance-environment example.
./capelin-go --server-port 8305
curl -X POST "http://localhost:8305/?endpoint=https://api.example.com/v1/responses" \
  -H "Authorization: Bearer public" \
  -H "Content-Type: application/json" \
  -d '{"model":"your-model","instructions":"Be concise.","input":"Summarize this.","reasoning":{"effort":"high"},"stream":false}'
```

Responses callers receive `object: "response"`, completed status, the
effective model, original instructions, an assistant `output` message with
`output_text` content and annotations, and top-level `output_text`. Reasoning
or tool-trace text appears as a readable reasoning item before the assistant
message when available. The `/async/` route stores this same Responses shape
for `/data` polling. Chat Completions callers keep their existing
`chat.completion` response, including when the upstream URL ends in
`/responses`.

Responses streaming, full input-item or multimodal input, provider-specific
metadata preservation, and `previous_response_id` state are not supported.

**Raw CORS proxy** (any HTTP(S) endpoint):

```bash
# The target can be hex-encoded in the path or passed as ?endpoint=
curl -X PUT "http://localhost:8899/-/?endpoint=https://example.com/api?x=1" \
  -H "Content-Type: application/json" \
  -d '{"hello":"world"}'
```

Requests to `/-/` preserve the method, body, query, and safe application headers. Bodies are limited to 10 MiB. Upstream status, body, and safe response headers are relayed; redirects are not followed by the proxy. Browser `OPTIONS` preflight is answered locally only for an allowlisted origin.

**Data endpoint** (in-memory key-value store):

```bash
# Store a value (default TTL: 8 hours)
curl -X PUT "http://localhost:8899/data?key=mykey" -d "myvalue"

# Store with custom TTL (in minutes, max 10080 = 7 days)
curl -X PUT "http://localhost:8899/data?key=mykey&ttl=60" -d "myvalue"

# Retrieve a value
curl "http://localhost:8899/data?key=mykey"
```

Data endpoint details:
- **GET** `/data?key=<key>` — retrieve a value (returns `text/plain`)
- **PUT** `/data?key=<key>` — store a value (body is the value, returns JSON with `ok`, `key`, `ttl`)
- Optional `ttl` parameter: minutes until expiration (default 480, max 10080); `ttl=0` uses default
- Keys: max 40 characters, must be non-empty
- Values: max 2MB
- Expired entries are cleaned up hourly

**Async endpoint** (non-blocking chat completion):

```bash
# Submit async request — returns UUID immediately (HTTP 202)
curl -X POST "http://localhost:8899/async/?endpoint=https://opencode.ai/inference/openai/v1/chat/completions" \
  -H "Authorization: Bearer public" \
  -d '{"model":"mimo-v2.6-flash-free","messages":[{"role":"user","content":"search for go http best practices"}]}'
# → 202 {"id": "550e8400-e29b-41d4-a716-446655440000"}

# Poll for result (404 while processing, full JSON when done)
curl "http://localhost:8899/data?key=550e8400-e29b-41d4-a716-446655440000"
```

Async endpoint details:
- Routes mirror the sync endpoints: `/async/~<hex>`, `/async/?endpoint=...` (literal/percent-encoded URL paths are removed)
- Returns `202 Accepted` with `{"id": "<uuid>"}` immediately
- The request runs in the background; result is stored in `/data` with a 1-hour TTL
- Poll `GET /data?key=<uuid>` — returns 404 while processing, full OpenAI-format JSON when complete
- On failure (LLM error, timeout, or internal panic), an error JSON is stored: `{"error": {"message": "...", "type": "async_error"}}`
- Background tasks have a 15-minute timeout; stuck tasks fail gracefully with an error result
- Maximum 16 concurrent async tasks (excess requests block until a slot frees)
- Same request format, auth, and available tools as the sync endpoint

**Response format:**

The response follows the OpenAI chat completion format with an additional `reasoning` field:

```json
{
  "id": "capelin-...",
  "object": "chat.completion",
  "choices": [{
    "index": 0,
    "message": {
      "role": "assistant",
      "content": "The final answer...",
      "reasoning": "[Turn 1]\nThinking: ...\n\nTool calls:\n  web_search(query=\"...\")\n  > ..."
    },
    "finish_reason": "stop"
  }]
}
```

The `reasoning` field is omitted when the model doesn't provide reasoning content and no tools are used.

**Keybindings:**

| Key                    | Action                                    |
|------------------------|-------------------------------------------|
| ↑ / ↓                 | Navigate history                          |
| ← / →                 | Move cursor                               |
| Home / Ctrl+A          | Jump to start of line                     |
| End / Ctrl+E           | Jump to end of line                       |
| Backspace / Delete     | Delete character                          |
| Ctrl+W / Alt+Backspace | Delete previous word                      |
| Ctrl+K                 | Delete to end of line                     |
| Ctrl+U                 | Clear entire line                         |
| Ctrl+J                 | Submit line (same as Enter)               |
| Ctrl+C *(non-empty)*   | Clear current line and reprompt           |
| Ctrl+C *(empty line)*  | Exit session                              |
| Ctrl+D                 | Exit session (EOF)                        |
| Ctrl+L                 | Clear screen                              |

Command history is persisted to `~/.local/capelin-go/history`.

Enable extra tools:

```bash
./capelin-go --allow-tool write_file --allow-tool edit_file --allow-tool execute_program --allow-tool execute_skill "use vPass skill to share a secret"
```

Subagent orchestration is enabled by default — no flags needed:

```bash
./capelin-go "break this task into workers and aggregate results"
```

Creation and execution remain separate phases. A batch of `create_subagent`
calls returns promptly, including handles that are pending; `run_subagent` then
queues those handles and the scheduler starts them within the configured
`SUBAGENT_MAX_CHILDREN` and `SUBAGENT_MAX_PARALLEL` limits. If the bounded
pending/queued allowance is full, the tool returns a recoverable capacity error;
run admitted handles, await or cancel them, and retry after terminal work
releases capacity. Listing and aggregate reads expose `pending`, `queued`,
`running`, `completed`, `failed`, `cancelled`, and `timed_out` states. A
completed subagent whose turn engine exhausted its tool-iteration budget
carries `iteration_limit_reached: true` in its envelope (await/read/list
results) so the parent can tell finished work from work that was cut off at
the turn cap; the parent is expected to verify or re-delegate truncated work.

In normal terminal mode, each completed direct subagent's final response is
printed once when the parent receives it through `await_subagent` or blocking
`run_subagent`. `--final-only` suppresses these intermediate subagent results.

Tune subagent limits (all have env var equivalents, see below):

```bash
./capelin-go \
  --subagent-max-depth 1 --subagent-max-children 8 --subagent-max-parallel 4 --subagent-timeout-seconds 300 \
  "coordinate workers then combine outputs"
```

Use a different model and reasoning effort for subagents (leave unset to inherit root values):

```bash
./capelin-go \
  --subagent-model gpt-4o --subagent-reasoning-effort high \
  "break this task into workers and aggregate results"
```

Tune iteration cap (useful for complex research tasks):

```bash
./capelin-go --max-iterations 80 "research farmers markets in the Lower Mainland and list hours"
```

Enable everything (all tools + unrestricted paths):

```bash
./capelin-go --yolo "refactor all Go files in this repo"
```

## Environment variables

- `--server-port PORT` (or `--server PORT`) — start HTTP server on given port (server mode)
- `--resume [ID|PREFIX]` — with `-i`, resume the newest valid active session or select an active or archived session by explicit ID or unique prefix
- `ENDPOINT` — complete model URL (default: `https://opencode.ai/inference/openai/v1/chat/completions`). For OpenCode Zen URLs, Capelin reads the model catalog and selects the model's chat route and request defaults. It also recognizes `https://opencode.ai/zen/v1/chat/completions` and `https://opencode.ai/inference/v1/chat/completions`; supported Zen paths allow an optional trailing slash. When the URL path ends with `/responses`, capelin-go uses the official OpenAI Responses API schema; all other paths use Chat Completions.
- `MODEL` — model ID (default: `deepseek-v4.1-flash-free`)
- `TOKEN` — API token (default: `public`, the anonymous OpenCode Zen credential). With this token, Capelin sends an embedded OpenCode CLI system-message capture with current model/workspace identity and exposes safe CLI aliases for active Capelin tools. Zen can still return `429 FreeUsageLimitError`; see [troubleshooting](docs/troubleshooting.md#429-freeusagelimiterror-for-the-anonymous-public-token). Set an OpenCode Zen API key for standalone Capelin requests
- `REASONING_EFFORT` — passed through to the model backend (default: `high`); set to `none` or `nil` to omit the field entirely from the request
- `SYSTEM_PROMPT` (or `systemPrompt`) — prompt override; not used for OpenCode Zen requests with `TOKEN=public`, which send the embedded OpenCode CLI system message
- `SEARCH_PROVIDER` (or `--search-provider`) — hosted MCP fallback provider: `parallel` (default) or `exa`; DuckDuckGo remains the primary provider
- `PARALLEL_API_KEY` — optional Parallel credential for higher hosted-search limits
- `EXA_API_KEY` — optional Exa credential for authenticated hosted-search limits
- `MAX_ITERATIONS` — root agent tool-call iteration cap (ordinary default: 40; goal profile default: 256; overridden by `--max-iterations`)
- `MAX_GOAL_ITERATIONS` — outer `/goal` iteration cap (ordinary default: 20; goal profile default: 64; overridden by `--max-goal-iterations`); applies only to accepted interactive goals
- `SUBAGENT_MAX_DEPTH` — maximum subagent nesting depth (ordinary default: 1; goal profile default: 2; overridden by `--subagent-max-depth`)
- `SUBAGENT_MAX_CHILDREN` — maximum child execution slots a single parent can hold at once (default: 8; overridden by `--subagent-max-children`); bounded pending/queued admission remains separate and does not raise this execution limit
- `SUBAGENT_MAX_PARALLEL` — maximum concurrently running parallel subagents (ordinary default: 4; goal profile default: 8; overridden by `--subagent-max-parallel`)
- `SUBAGENT_TIMEOUT_SECONDS` — default subagent execution timeout in seconds (ordinary and goal profile default: 600; overridden by `--subagent-timeout-seconds`)
- `SUBAGENT_MAX_RESULT_CHARS` — maximum characters returned per subagent result (default: 8000; overridden by `--subagent-max-result-chars`)
- `SUBAGENT_MAX_AGGREGATE_CHARS` — maximum total characters across all subagent results in a single turn (ordinary default: 12000; goal profile default: 48000; overridden by `--subagent-max-aggregate-chars`)
- `SUBAGENT_MAX_ITERATIONS` — maximum tool-call iterations per subagent (ordinary default: 20; goal profile floor: 32 — an accepted goal guarantees at least 32 even when the ordinary value is lower; overridden by `--subagent-max-iterations`)
- `SUBAGENT_MODEL` — model ID used for subagents (default: inherits `MODEL`; overridden by `--subagent-model`)
- `SUBAGENT_REASONING_EFFORT` — reasoning effort for subagents (default: inherits `REASONING_EFFORT`; set to `none` or `nil` to omit; overridden by `--subagent-reasoning-effort`)
- `TOOL_MAX_PARALLEL` — maximum concurrent tools (ordinary default: 8; goal profile default: 16; overridden by `--tool-max-parallel`)
- `TOOL_TIMEOUT_SECONDS` — per-tool timeout in seconds (ordinary default: 60; goal profile default: 300; overridden by `--tool-timeout-seconds`)

CLI flags override environment values, which override saved configuration,
which overrides built-in defaults. Accepted goals resolve a separate in-memory
profile from those same sources. Saved numeric values that differ from the
ordinary defaults are preserved in the goal profile; saved values equal to the
ordinary defaults are treated as generated baselines and receive goal
fallbacks. Goal resolution never writes goal-specific settings or changes the
ordinary configuration. `--yolo` changes permissions and remains required by
`/goal`, but does not select goal budgets by itself.

Reasoning-capable providers can return native reasoning metadata alongside a
tool call. Capelin replays that metadata in the provider's required format for
the next tool or interactive turn, and persists compatible provider-owned
continuation state in saved sessions. Older snapshots and incompatible state
fall back to normalized conversation history; an initial provider error remains
visible and is not silently retried with reasoning disabled.

## Config file

On first run capelin-go creates `~/.local/capelin-go/config.ini` with default values. If the file already exists, any keys added in newer versions are automatically appended (existing values are never changed).

```ini
# capelin-go configuration
# Edit this file to set persistent defaults.
# Priority: CLI flags > environment variables > this file > built-in defaults.
# The values below are ordinary baselines. An accepted /goal in a --yolo
# session uses a separate in-memory goal-run profile; --yolo alone does not
# select it, and ordinary limits return after the goal stops.

ENDPOINT = https://opencode.ai/inference/openai/v1/chat/completions
MODEL = deepseek-v4.1-flash-free
TOKEN = public
REASONING_EFFORT = high
SYSTEM_PROMPT =
MAX_ITERATIONS = 40
MAX_GOAL_ITERATIONS = 20

# Subagent orchestration limits (env vars: SUBAGENT_MAX_DEPTH, SUBAGENT_MAX_CHILDREN,
# SUBAGENT_MAX_PARALLEL, SUBAGENT_TIMEOUT_SECONDS, SUBAGENT_MAX_RESULT_CHARS,
# SUBAGENT_MAX_AGGREGATE_CHARS, SUBAGENT_MAX_ITERATIONS; also settable via CLI flags)
SUBAGENT_MAX_DEPTH = 1
SUBAGENT_MAX_CHILDREN = 8
SUBAGENT_MAX_PARALLEL = 4
SUBAGENT_TIMEOUT_SECONDS = 600
SUBAGENT_MAX_RESULT_CHARS = 8000
SUBAGENT_MAX_AGGREGATE_CHARS = 12000
SUBAGENT_MAX_ITERATIONS = 20

# Subagent model and reasoning effort (leave blank to inherit root MODEL and REASONING_EFFORT;
# set reasoning effort to none or nil to omit it from requests)
# env vars: SUBAGENT_MODEL, SUBAGENT_REASONING_EFFORT; also settable via CLI flags
SUBAGENT_MODEL =
SUBAGENT_REASONING_EFFORT =
```

Edit that file to set your preferred model, server URL, or other defaults without needing environment variables every time. Environment variables and CLI flags still take priority over config file values.

### Responses API mode

Set `ENDPOINT` to an OpenAI Responses endpoint such as:

```ini
ENDPOINT = https://api.openai.com/v1/responses
```

When the endpoint path ends with `/responses`, capelin-go sends the official Responses API format, including `input`, flat function tools, and `reasoning.effort`. Function calls are continued with matching `function_call_output` items, and requests are stateless: capelin-go does not use `previous_response_id`.

Endpoints that do not end with `/responses` continue to use Chat Completions. Provider-specific Responses variants and streaming are not supported.

## Local idle hooks

Local users can configure `IDLE_HOOK_COMMAND` and `IDLE_HOOK_ARGS` in the
saved configuration or environment. `IDLE_HOOK_ARGS` is a JSON string array;
values follow CLI > environment > saved config > built-in defaults precedence.
A non-empty hook is granted a dedicated `idle_hook` permission implicitly when
the hook command is configured (`--yolo` also grants it); it does not require
`--allow-tool execute_program` and does not grant general program-execution
permission. Use `--idle-hook COMMAND` to set it for one run and
`--no-idle-hook` to disable it. `IDLE_HOOK_MODE` accepts `detached` (the
default) or `wait`. Detached mode starts the executable directly without a
shell and returns once the operating system accepts it; Capelin does not wait
for playback or apply the hook timeout to the child. Wait mode retains bounded
completion and failure reporting for completion-sensitive hooks. Both modes
retain the normal safety and workspace checks and fixed direct arguments. It
runs once after a local one-shot terminal outcome or finalized interactive
turn; interactive launches are serialized by launch order and may overlap in
child lifetime, one-shot shutdown drains pending launches, and failures are
logged without changing the original result.

The hook is strictly local. Server-mode synchronous and asynchronous HTTP
requests never invoke it, even when the server is started with YOLO or
program-execution permission. Server tool restrictions and HTTP delivery
contracts are unchanged.

`IDLE_HOOK_TIMEOUT` bounds one wait-mode hook run in seconds (default `5`);
detached mode does not apply it after launch. Invalid or non-positive values
keep the default. Separately, `AGENT_QUESTION_PREVIEW_MAX`
(default `160`) sets the rune budget for bounded previews such as agent
questions and the goal heartbeat `current todo` field; it is parsed by
`internal/config` and wired into the output layer at startup.
