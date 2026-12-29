# Command-Line Guide

This guide explains how to use Capelin directly from a terminal.

## Before you start

You need:

1. a Capelin executable;
2. access to an AI service that accepts the configured request format;
3. the service URL and, if required, an access token.

If you are working from the repository, `make build` creates a platform-specific executable under `dist/`. The examples use `./capelin-go`; replace that path with the executable you have.

## Run one task

Put the task in quotes so the shell passes the complete sentence as one request:

```bash
./capelin-go "summarize this project for a new user"
```

Capelin may search the web, read files, or ask worker assistants for help before it returns the answer. Normal answers are printed to standard output. Tool activity and status messages are printed separately, so scripts can use the answer without also receiving the progress messages.

### Run a bounded goal from the shell

A quoted leading `/goal <objective>` enters the same checklist-driven goal
workflow used by interactive mode. The safety gate is explicit:

```bash
./capelin-go --yolo '/goal inspect the repository and verify the result'
./capelin-go --yolo '/goal $implement apply the requested change'
```

Quote the complete shell argument so `$skill` references are passed to Capelin
instead of expanded by the shell. A one-shot `/goal` without an objective is
rejected before a session or provider request is created, and a one-shot goal
without `--yolo` is rejected as well. One-shot goals leave a durable snapshot
under `.capelin-go/sessions/` and print a `--resume <id>` hint. They return
status zero only after a non-empty checklist, complete checklist items, a valid
`complete_goal` summary/evidence handshake, and the final persistence all
succeed; cancellation, failure, or any incomplete safeguard outcome returns a
non-zero status. Resume an incomplete goal interactively with
`--interactive --resume <id>` and then bare `/goal`; clear conversational
requests such as `finish the goal` are also recognized when the resumed session
has an active goal.


Use `--final-only` when another program needs clean output:

```bash
./capelin-go --final-only "list the three most important risks in this folder"
```

Intermediate tool messages are hidden, but the assistant still uses the tools it is allowed to use.
In normal terminal mode, completed direct subagent final responses are printed
once when the parent awaits them; `--final-only` suppresses those intermediate
results as well. Long-running one-shot requests still emit bounded progress
diagnostics on standard error, while the final answer remains the only standard
output.

One-shot model work, including shell-launched `/goal` workflows, and each model
HTTP request have a five-minute default timeout. Override it when a provider
needs a different bound:

```bash
./capelin-go --model-request-timeout-seconds 180 --final-only "answer a short test question"
./capelin-go --yolo --model-request-timeout-seconds 180 '/goal inspect and verify this repository'
```

The same `MODEL_REQUEST_TIMEOUT_SECONDS` key works in the environment or the
saved configuration file. A timed-out request returns a non-zero status and
retains the session resume hint on standard error.

### See request details

Use `--debug` when diagnosing a connection or request problem:

```bash
./capelin-go --debug "answer a short test question"
```

Debug output is written to the error stream and can contain request details, prompts, and returned data. Do not share it if it contains private information.

## Use interactive mode

Interactive mode keeps the conversation history while the program is open:

```bash
./capelin-go --interactive
```

You can also start with a first question:

```bash
./capelin-go --interactive "inspect this folder and suggest a cleanup plan"
```

A first question whose trimmed text is a leading `/goal <objective>`, bare
`/goal`, or `/goal resume` is interpreted as a goal command rather than
ordinary model text and uses the same profile, checklist, skill preparation,
status output, and completion handshake as an interactive `/goal` entered
later:

```bash
./capelin-go --interactive --yolo '/goal inspect this folder and verify the result'
```

Initial prompts that are not goal commands remain ordinary turns. Other local
slash commands are handled when entered at the REPL.

Every ordinary line is sent as a new turn. Follow-up questions can refer to earlier answers without repeating the full context.

### Interactive commands

- `/exit` or `/quit` closes the session without sending the command to the assistant.
- `/save` writes the latest successful text answer to `last-response.md` in the current working folder. It replaces that file if it already exists.
- `/compact` asks the configured model for a no-tools summary of retained
  history. It accepts no arguments, preserves the system prompt, session
  metadata, and checklist, clears provider continuation and loaded-skill
  bookkeeping, and supports the existing cancellation controls. A provider,
  validation, cancellation, or persistence failure leaves the prior session
  unchanged. Compaction is an explicit command; it is not automatic.
- `/recap` generates a fresh concise summary of the current conversation with
  tools unavailable. The successful summary is saved as an assistant message,
  so later turns can refer to it. A failed or cancelled request leaves the
  conversation unchanged.
- `/plan <task>` creates a plan for the supplied task with tools unavailable.
  It does not execute the task or change a goal checklist. A successful plan is
  saved as an assistant message for later turns; a failed or cancelled request
  leaves the conversation unchanged.
- `/archive` saves the current conversation under
  `.capelin-go/archived/<session-id>.json` and exits interactive mode.
  Archived sessions are hidden from `/session-list` and bare `--resume`. Resume
  an archived session by explicit ID or unique prefix with
  `./capelin-go -i --resume <id>` or `/session-resume <id>`. An explicitly
  resumed session stays archived when saved or archived again. If saving or
  moving the snapshot fails, Capelin reports an error and keeps the current
  REPL and conversation available by ID.
- `/session-new [prompt]` saves the current session, creates a blank one, and
  optionally submits `prompt` as its first normal turn. A successful switch also
  retires the conversation's agent scope: outstanding subagents from the old
  conversation are asked to cancel, their output is no longer shown, and they
  can no longer be listed, read, run, awaited, or cancelled. If saving or
  creating the destination session fails, the current conversation, its agent
  scope, and its visible workers are left unchanged.
- `/session-list` lists valid active UUIDs newest-first and marks the current
  session. It also shows a deterministic label, recent direct input, message
  count, update timestamp, and checklist progress. `/session-resume [ID|PREFIX]`
  switches to an exact ID, unique prefix, or newest active snapshot. An explicit
  ID or unique prefix can also select an archived session. After a successful
  switch, Capelin prints the selected session's last successful assistant reply
  once from saved state, using the legacy message-history fallback when needed.
- `/goal <objective>` starts a fresh objective generation and checklist:
  prior completion claims and the previous checklist are not inherited as the
  new objective's authoritative plan. `/goal resume` explicitly continues the
  current unfinished objective with its persisted checklist and progress; if
  none exists, it says so and points to `/goal <objective>`. Bare `/goal` and
  clear conversational requests such as `finish the goal` also continue a
  persisted active goal. These commands require `--yolo`.

When starting with `--interactive --resume`, Capelin displays the selected
session's last successful assistant reply once before processing an optional
initial prompt or showing the REPL prompt. It uses saved state without a
provider request or conversation change. For older snapshots without a saved
last-response value, it displays the latest non-empty assistant message when
available; if no assistant reply exists, startup continues without replay.

### Local status commands

The reserved `::` namespace is handled entirely inside Capelin. These commands
are dispatched before the busy-turn rejection, so they answer immediately even
while a turn or `/goal` is running. They never send anything to the model,
never append conversation messages, never change the checklist, never write
`last-response.md`, and never alter the persisted session snapshot. Tab
completion offers `::agents`, `::limits`, `::session`, `::stats`, and `::todos`.

- `::session` prints the current session's full persisted UUID, for example
  `[::session] 3f2b7c1d-9e4a-4a6b-8c2d-5f7e1a2b3c4d`. The value is never
  shortened, so it can be pasted directly into `--resume <id>` or
  `/session-resume <id>`. It works during an active turn or goal and reports
  the same identifier as startup, resume, and exit output. It accepts no
  arguments: `::session anything` replies
  `[capelin-go] ::session accepts no arguments`. When no session is available
  it replies `[::session] no active session is available` instead of failing.
- `::todos` shows the committed checklist, or the active worker's live
  checklist (marked `(live)`) while a turn owns the session. It accepts no
  arguments.
- `::agents` shows the synthetic root coordinator, the nested subagent tree,
  previewed questions, descendant counts, and aggregate status counts. `-f` or
  `--full` shows complete question text. `::agent` still works as a deprecated
  alias and prints a one-line deprecation note first. The view is scoped to the
  active conversation: only workers created by the current session are listed,
  so `/session-new` and `/session-resume` start from an empty root with zero
  workers. Subagent workers are ephemeral runtime state and are never restored
  from a saved session snapshot.
- `::limits` shows the effective runtime limits bounding the current session on
  one line, for example:

  ```text
  [::limits] profile: ordinary; root iterations: 40; goal iterations: 20; subagent depth: 1; subagent children: 8; subagent parallel: 4; subagent iterations: 20; subagent timeout: 600s; tool parallel: 8; tool timeout: 60s; tool result cap: 16000 bytes; tool retry: true; preview budget: 160; idle hook: "my-hook" (source=env, mode=detached, timeout=disabled)
  ```

  `profile:` is `ordinary` or `goal` and reports `goal` only while an accepted
  `/goal` has the goal profile selected, so goal-run budgets are always
  distinguishable from ordinary ones. `tool result cap:` shows the configured
  byte limit for provider-bound tool results. `preview budget:` is the resolved
  `AGENT_QUESTION_PREVIEW_MAX` value, and the idle-hook field reads
  `idle hook: disabled` when no hook is configured or `--no-idle-hook` was
  used. It accepts no arguments: `::limits anything` replies
  `[capelin-go] ::limits accepts no arguments`.
- `::stats` shows portable process and runtime diagnostics (working folder,
  model, reasoning effort, OS/arch, Go version, CPUs, goroutines, and memory in
  grouped kilobytes). It accepts no arguments.

An unrecognized `::` command is also consumed locally and answers with the list
of available status commands.

`/archive` saves the current snapshot, reports its ID, and exits the interactive
session. A failed save or move reports the recovery ID and leaves the REPL
available. No blank session is created by archiving.

Active sessions are persisted atomically in `.capelin-go/sessions/`; archived
snapshots live in `.capelin-go/archived/`. Use `--resume [ID|PREFIX]` with
`-i` to resume at startup. Bare `--resume` picks the newest valid active
snapshot, while an explicit ID or unique prefix can also select an archived
session. Archived sessions remain archived after saving. Startup resume
displays the saved last assistant reply once before the optional initial prompt
or REPL prompt, without making a provider request; older snapshots use the
latest non-empty assistant message when available. On exit, Capelin prints the
current UUID and a `--resume <id>` continuation hint.

The ordinary goal-loop baseline is 20 outer iterations. An accepted goal uses
the separate goal profile's default of 64. Set
`--max-goal-iterations N` or `MAX_GOAL_ITERATIONS`; this is independent of the
per-turn `--max-iterations` limit (ordinary default 40; goal profile default
256). A goal is complete only when the authoritative `update_todos` checklist
is non-empty, every item is `completed`, and the model makes a valid goal-only
`complete_goal` call containing a non-empty summary and evidence list. A
completed checklist without the handshake is progress, not success; Capelin
requests another continuation and eventually reports an explicit incomplete
safeguard outcome. Later checklist changes and new objectives invalidate prior
claims. Deterministic tool errors—such as a missing path, invalid arguments, a
disabled tool, or a failed command—are returned to the model as recoverable
results. A goal iteration that changes the checklist or produces successful
tool work (inspections, edits, or verification commands) resets the recovery
and stall streaks; only error-only turns and no-op turns advance the bounded
recovery and stall safeguards. Provider failures, parent cancellation,
persistence failures, and
unrecoverable runtime errors stop with an explicit incomplete outcome while
retaining the active objective for bare `/goal` resume. Tool-scoped timeouts
retain one bounded retry. While an accepted goal turn is active, Capelin emits
an immediate iteration status and generic working heartbeat (about five
seconds initially, then every thirty seconds) with total and current-turn elapsed
time.

The four built-in provider defaults are `ENDPOINT=https://opencode.ai/inference/openai/v1/chat/completions`,
`MODEL=deepseek-v4.1-flash-free`, `TOKEN=public`, and
`REASONING_EFFORT=high`. CLI flags override environment settings, which
override saved `config.ini` values, which override built-in defaults. Saved
numeric values equal to the ordinary defaults are treated as generated
baselines when a goal profile is resolved; non-default saved values remain
customizations. Goal profile resolution is in memory only and never adds
goal-specific configuration keys.

The goal profile is active only while an accepted `/goal` is running. It is
recomputed for a resumed active goal from the current in-memory configuration,
without a persisted budget-mode field, and ordinary limits are restored after
the goal completes or stops. `--yolo` remains the permission and path-safety
gate; using `--yolo` without `/goal` keeps ordinary limits.

### Reasoning and resumed turns

Set `REASONING_EFFORT` when the selected model supports provider-native
reasoning. Chat Completions replays native `reasoning_content` with the
assistant tool call before sending its tool result. Responses preserves the
provider's reasoning and function-call output items in opaque continuation
state. Interactive sessions save that state only after a successful turn, so a
later prompt or saved-session resume can continue without losing the provider's
reasoning contract.

Older snapshots without continuation state remain valid. If saved state is
stale, malformed, or belongs to another provider, Capelin ignores it and
rebuilds the request from normalized conversation history. An error on the
initial provider request remains visible; Capelin does not silently disable
reasoning and retry with a different configuration.

The command prompt supports Tab completion for slash commands and local skill names. Command history is stored at `~/.local/capelin-go/history`.

`exit` and `quit` without a leading slash are ordinary prompts sent to the model.

On compatible Unix-like terminals, pasting inserts the content into the current prompt without submitting it. Press Enter to send it; multiline paste keeps its line breaks. Piped input and fallback input remain line-based.

While a model or tool turn is running, the prompt shows
`[busy — Esc Esc cancels] > `. Printable and multiline editing remain available,
but Enter and local commands are rejected and the draft is restored instead of
being queued. Press Escape twice, or Ctrl+C, to cancel; the prompt shows
`[cancelling…] > ` until the worker exits, then returns to idle. Background
assistant and tool output redraws the prompt safely. Fallback input reports busy
status and rejects lines until the turn ends; it does not provide editable
drafts or Escape-twice cancellation.

### Keyboard controls

| Key | Action |
| --- | --- |
| Up / Down | Move through command history |
| Left / Right | Move the cursor |
| Home / Ctrl+A | Move to the beginning |
| End / Ctrl+E | Move to the end |
| Ctrl+W / Alt+Backspace | Delete the previous word |
| Ctrl+K | Delete to the end of the line |
| Ctrl+U | Clear the line |
| Ctrl+J | Submit the line |
| Ctrl+C while busy | Cancel the active turn and keep the session open |
| Ctrl+C on a non-empty idle line | Clear the line and try again |
| Ctrl+C on an empty idle line | Exit the session |
| Escape twice while busy | Cancel the active turn and keep the session open |
| Ctrl+D | Exit the session |
| Ctrl+L | Clear the screen |

## Use a local skill

A skill is a local set of task guidance. Capelin looks for skills in:

- `.agents/skills` in the current working folder;
- `.agents/skills` in your home folder.

Project skills take precedence when the same name exists in both places.

In interactive mode, select a skill with `$name`:

```text
$research compare these two approaches
```

The skill supplies guidance for that request. It does not automatically run a command or grant permission to change files or execute programs. Those actions still require the normal tool permissions.

For a one-shot shell request, quote the dollar sign so your shell does not treat it as a variable:

```bash
./capelin-go '$research compare these two approaches'
```

Unknown `$tokens`, escaped `\$tokens`, and server requests remain ordinary text.

## Settings and configuration

On the first run, Capelin creates:

```text
~/.local/capelin-go/config.ini
```

You can point to another settings file with `CAPELIN_CONFIG_FILE`.

Settings are applied in this order, from strongest to weakest:

1. command-line flags;
2. environment settings;
3. `config.ini`;
4. built-in defaults.

Active interactive session snapshots and goal checklists are stored under
`.capelin-go/sessions/`; archived snapshots are stored under
`.capelin-go/archived/` in the current workspace. They are not part of the
user-level `config.ini` file. Use `/session-list` or bare `--resume` for active
sessions, and resume an archived session with an explicit ID.

Common settings:

The default OpenCode Zen endpoint is
`https://opencode.ai/inference/openai/v1/chat/completions`. Capelin reads Zen's
model catalog to select a free chat model's upstream route, output-token limit,
usage-stream support, and optional prompt-cache affinity. It also recognizes
the legacy
`https://opencode.ai/zen/v1/chat/completions` and
`https://opencode.ai/inference/v1/chat/completions` paths; supported Zen paths
may end with `/`. The default `TOKEN=public` is the anonymous OpenCode Zen
credential. With this token, Capelin sends an embedded OpenCode CLI
system-message capture, updates its model identity and workspace paths for the
current run, and replaces system messages from the Capelin configuration. It
exposes CLI-style `read`, `write`, `websearch`, and `webfetch` definitions
only when the matching Capelin capability is active. Returned calls are
converted to Capelin's canonical names before dispatch, so existing permissions
remain in force. `read` uses OpenCode's 1-based line offsets. `webfetch` is
limited to markdown, which matches Capelin's page-fetch output. `glob` is not
exposed because Capelin's `list_files` does not implement recursive glob
matching. Aliases such as `edit`, `bash`, and `grep` are also unavailable when
Capelin cannot preserve their semantics and safety guarantees. Account tokens
continue to send Capelin's canonical tool names. Capelin also
limits requested output to the model's remaining context using an input-size
estimate. The public-token request can still receive 429. See
[Troubleshooting](troubleshooting.md#429-freeusagelimiterror-for-the-anonymous-public-token)
for the request comparison. Capelin returns that refusal immediately, while
retrying transient rate-limit and overload responses. Set an OpenCode Zen API
key as `TOKEN` for standalone Capelin requests. Capelin calls Zen directly
over HTTP and does not run the OpenCode CLI.

| Setting | Purpose | Default |
| --- | --- | --- |
| `ENDPOINT` | Complete AI service URL | `https://opencode.ai/inference/openai/v1/chat/completions` |
| `MODEL` | Model name sent to the service | `deepseek-v4.1-flash-free` |
| `TOKEN` | Token for the AI service; `public` is the anonymous OpenCode Zen credential and can still return `429 FreeUsageLimitError` | `public` |
| `REASONING_EFFORT` | Reasoning setting passed to the service | `high` |
| `SYSTEM_PROMPT` | Extra instructions for the assistant; ignored for OpenCode Zen with `TOKEN=public` because that path sends an embedded OpenCode CLI system message | built-in instructions |
| `MAX_ITERATIONS` | Maximum tool-use rounds for the main task | `40` ordinary (`256` goal profile) |
| `MAX_GOAL_ITERATIONS` | Maximum outer iterations for a YOLO-gated `/goal` | `20` ordinary (`64` goal profile) |
| `TOOL_MAX_PARALLEL` | Maximum tools used at the same time | `8` ordinary (`16` goal profile) |
| `TOOL_TIMEOUT_SECONDS` | Default time allowed for one tool | `60` ordinary (`300` goal profile) |
| `TOOL_OUTPUT_MAX_BYTES` | UTF-8 bytes retained from each tool result in provider conversation history before the truncation marker | `16000` |
| `TOOL_RETRY_ON_TIMEOUT` | Retry a tool once after a timeout | `true` |
| `IDLE_HOOK_COMMAND` | Local program run when a task or turn goes idle | empty (disabled) |
| `IDLE_HOOK_ARGS` | Fixed argument vector for the hook, as a JSON string array | empty |
| `IDLE_HOOK_MODE` | Local hook lifetime: `detached` launches and returns; `wait` observes completion | `detached` |
| `IDLE_HOOK_TIMEOUT` | Seconds allowed for one wait-mode hook run | `5` |
| `AGENT_QUESTION_PREVIEW_MAX` | Rune budget for bounded status/question previews (positive integer; invalid values fall back to the default) | `160` |

Set reasoning to `none` or `nil` to leave it out of the request.

`TOOL_OUTPUT_MAX_BYTES` can also be set with `--tool-output-max-bytes N`.
It counts UTF-8 bytes retained from each result before adding a truncation
marker. If the limit falls inside a multibyte character, the retained prefix
ends before that character. This setting controls provider conversation
history; the terminal tool-status preview has its own display limit.

If the endpoint path ends in `/responses`, Capelin uses the Responses request format. Other endpoint paths use the Chat Completions format.

### Common flags

```text
-i, --interactive                 Keep a multi-turn conversation open
--resume [ID|PREFIX]               Resume newest, exact, or unique-prefix session
--max-goal-iterations N            Set the `/goal` outer iteration limit
--final-only                      Print only the final answer in one-shot mode
--debug                           Show request and response diagnostics
--max-iterations N                Set the main task tool-use limit
--allow-tool NAME                 Enable one optional tool; repeat as needed
--yolo                            Enable all optional tools and remove path limits
--idle-hook COMMAND               Set a local idle hook for this run
--no-idle-hook                    Disable the configured local idle hook
--server-port PORT                Start HTTP server mode
--help                            Show command help
--version                         Show the executable version
```

Optional tools are `write_file`, `edit_file`, `append_file`, `execute_program`, and `execute_skill`. Read-only tools and worker-assistant tools are available without an `--allow-tool` flag in local mode. See [Tools and safety](tools-and-safety.md).

Accepted goals use a separate bounded worker profile: depth `2`, parallel
workers `8`, worker iterations `100`, aggregate output `48000` characters,
and a `600`-second worker timeout. Flags and environment settings take
precedence; custom saved values are preserved, while saved values equal to
ordinary defaults are treated as generated baselines for goal fallback. Goal
profile resolution is in memory only. `--yolo` remains the permission and
safety gate and does not select these budgets by itself.

## Server mode

Start the HTTP server with `--server-port PORT`. These settings control async
execution and result retention:

| Flag | Environment / `config.ini` key | Purpose | Default |
| --- | --- | --- | --- |
| `--async-timeout-seconds N` | `ASYNC_TIMEOUT_SECONDS` | Maximum async executor lifetime | `900` seconds |
| `--async-result-ttl-seconds N` | `ASYNC_RESULT_TTL_SECONDS` | How long a stored async result is retained | `3600` seconds |

Both values must be positive integer seconds. Put the same uppercase keys in
`config.ini` to save them. New configurations include both keys; an upgrade
appends missing keys without replacing values already present. Settings resolve in this order: CLI flag, environment,
saved config, then built-in default. They are process-wide startup settings, not
per-request overrides; restart the server to change them.

The async timeout caps the executor's total lifetime. It is distinct from the
10-minute provider HTTP request timeout, which bounds an individual outbound
provider request. Result retention begins when the result is stored and applies
to both successful and error results. It is also separate from the generic
`/data` request TTL: `/data` keeps its caller-supplied `ttl=` semantics, with an
8-hour default and a 7-day maximum.

For example, start a server with a 20-minute async lifetime and retain results
for two hours:

```bash
./capelin-go --server-port 8080 \
  --async-timeout-seconds 1200 \
  --async-result-ttl-seconds 7200
```

## Worker assistants

For a large task, ask Capelin to divide the work:

```bash
./capelin-go "split this review into independent checks, then combine the findings"
```

Worker assistants can run one after another or in parallel. They have limits so a task cannot create unlimited work. New installations use these defaults:

- maximum nesting depth: `1`;
- maximum active children per parent: `8`;
- maximum parallel workers: `4`;
- default worker timeout: `600` seconds;
- maximum result per worker: `8000` characters;
- maximum combined result: `12000` characters;
- maximum tool-use rounds per worker: `20`.

Worker creation is non-blocking and remains separate from execution. A large
parent tool batch returns pending handles promptly; run calls place admitted
handles in a bounded queue, and the scheduler starts them up to the configured
active-child and parallel-worker limits. If that allowance is full, the
creation result is an actionable capacity error. Run or cancel existing work,
await terminal results, and retry the creation. `list_subagents` and aggregate
`read_subagent` results distinguish `pending`, `queued`, `running`,
`completed`, `failed`, `cancelled`, and `timed_out` states. Parent cancellation
finalizes pending/queued work and stops running descendants.

These values can be changed with matching `--subagent-*` flags, environment settings, or entries in `config.ini`. An existing settings file keeps its saved values, so an older installation may have different defaults.

| Flag | Environment setting | Purpose |
| --- | --- | --- |
| `--subagent-max-depth N` | `SUBAGENT_MAX_DEPTH` | Maximum worker nesting |
| `--subagent-max-children N` | `SUBAGENT_MAX_CHILDREN` | Maximum active workers for one parent |
| `--subagent-max-parallel N` | `SUBAGENT_MAX_PARALLEL` | Maximum workers running together |
| `--subagent-timeout-seconds N` | `SUBAGENT_TIMEOUT_SECONDS` | Default worker time limit |
| `--subagent-max-result-chars N` | `SUBAGENT_MAX_RESULT_CHARS` | Maximum result from one worker |
| `--subagent-max-aggregate-chars N` | `SUBAGENT_MAX_AGGREGATE_CHARS` | Maximum combined worker output |
| `--subagent-max-iterations N` | `SUBAGENT_MAX_ITERATIONS` | Maximum tool-use rounds per worker |
| `--subagent-model NAME` | `SUBAGENT_MODEL` | Model used by workers |
| `--subagent-reasoning-effort VALUE` | `SUBAGENT_REASONING_EFFORT` | Reasoning setting used by workers |

## Graceful limits and retries

The assistant retries temporary model failures such as rate limits and server errors. If a task reaches its tool-use limit, Capelin asks for the best final answer using the information collected so far. If the final request also fails, see the [Troubleshooting FAQ](troubleshooting.md).

### Preview budget

`AGENT_QUESTION_PREVIEW_MAX` sets the total display budget, in runes, for the
bounded previews used by agent questions and the goal heartbeat `current todo`
field (the budget includes the trailing `… (+N more chars)` suffix). It is parsed
by `internal/config` and wired into the rendering layer once at startup; the
rendering package never reads the environment itself. Unset, non-numeric, or
non-positive values keep the default of `160`.

`IDLE_HOOK_MODE` follows the normal environment-over-saved-config precedence
and accepts `detached` or `wait`. Existing configurations without the setting
resolve to `detached`. Detached hooks are handed off after a successful direct
launch, so `IDLE_HOOK_TIMEOUT` does not limit child lifetime. Set `wait` for a
completion-sensitive hook; in that mode `IDLE_HOOK_TIMEOUT` bounds the run and
reports completion failures. Invalid mode values fail startup with an
actionable configuration error.

`IDLE_HOOK_TIMEOUT` bounds a single wait-mode idle-hook run in seconds (default
`5`); non-positive or non-numeric values keep the default.
