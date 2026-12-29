# Troubleshooting FAQ

## Capelin says the endpoint is invalid

Check `ENDPOINT` in `~/.local/capelin-go/config.ini` or in the environment. It must be a complete URL such as:

```text
https://example.com/v1/chat/completions
```

If the URL ends in `/responses`, Capelin uses the Responses request format. Otherwise it uses Chat Completions. Remove extra spaces and confirm the service is reachable.

## The default endpoint does not respond

The built-in endpoint follows the current chat route in Zen's model catalog:

```text
https://opencode.ai/inference/openai/v1/chat/completions
```

Capelin also recognizes the legacy `/zen/v1/chat/completions` and
`/inference/v1/chat/completions` paths. Supported Zen paths allow an optional
trailing slash. Set `ENDPOINT`, `MODEL`,
or `TOKEN` to the values for another AI service if needed. The built-in model
is `deepseek-v4.1-flash-free`. The built-in token is `public`, the anonymous
OpenCode Zen credential. Zen refuses some anonymous requests to free models; see
the next section.

capelin-go talks to OpenCode Zen directly over HTTP. With an account token, it
prepends OpenCode v2.5.1's pinned base system prompt and adds guidance for the
Capelin tools actually sent. With `TOKEN=public`, it instead sends an embedded
capture of the full OpenCode CLI system message, refreshes the selected model
and workspace identity, and removes other system messages from the request.
Public-token tool definitions use CLI aliases only for active, safely mapped
Capelin capabilities: `read` to `read_file`, `write` to `write_file`,
`websearch` to `web_search`, and markdown `webfetch` to `fetch_page`. Read line
offsets retain OpenCode's 1-based semantics. The returned aliases are converted
to canonical Capelin names before the existing dispatcher checks permissions.
`glob` is unavailable because Capelin's `list_files` does not implement
recursive glob matching. `edit`, shell execution, and search tools without safe
Capelin equivalents are also unavailable. Account-token requests retain
Capelin's canonical tool names. The adaptor does not start the
OpenCode CLI, read OpenCode's configuration, or use OpenCode's credential store.
It resolves free chat models through Zen's catalog and follows the standalone
`opencode-zen-gateway` request route and defaults, identity headers, gzip
encoding, TLS handshake, retries, and HTTP/1.1 transport. The gateway and
Capelin run without the OpenCode CLI; gateway account login is separate from
Capelin's `TOKEN` setting.

### `429 FreeUsageLimitError` for the anonymous `public` token

`TOKEN=public` is anonymous access. Zen may return
`429 FreeUsageLimitError` even when the selected model is listed as free. This
response describes the public free-usage limit; retrying the same request does
not restore that allowance. Capelin returns it immediately instead of waiting
for Zen's long retry delay.

The public-token adapter refreshes the current UTC date, model, and workspace
identity in its embedded OpenCode CLI system message, and fits the requested
output budget to the model's context window. It sends CLI-style definitions for supported active
Capelin capabilities and converts returned calls to canonical Capelin names.
Restricted mappings include read ranges, whole-file writes, query-only web
searches, and markdown URL fetches. Recursive glob, content-hash edits, and
shell commands are unavailable because Capelin cannot preserve their semantics
or safety guarantees.

During a 2026-12-29 live check, the configured command
`CAPELIN_CONFIG_FILE=capelin-opencode-zen.ini dist/capelin-go-darwin-arm64 'hi'`
returned nonempty answer text, including after the UTC date refresh. OpenCode
CLI v2.5.1 also returned nonempty answer text when run with
`OPENCODE_API_KEY=public`, model `opencode/mimo-v2.6-flash-free`, prompt `hi`,
and this same workspace. Earlier same-day Mimo attempts from both clients had
returned `429 FreeUsageLimitError`.

A redacted body comparison used OpenCode CLI v2.5.1 with a fixed session title
and a local capture endpoint, which returned a local capture response without
forwarding that request to Zen. Its main request and Capelin's debug request
used the same Chat Completions route, model, `hi` user message, 32,000-token
output limit, streaming mode, and usage-stream option. The CLI exposed 12 tool
definitions; Capelin sent the three active safe mappings `read`, `websearch`,
and `webfetch`. The remaining CLI aliases were disabled by Capelin policy or
omitted because their semantics cannot be preserved safely. Capelin also
restricts read ranges and webfetch to markdown. The captured system messages
matched after Capelin began refreshing the date with UTC, and both contained
the same current model and workspace identity.

This request comparison and the separate direct live runs verify the configured
Capelin command can return an answer, but anonymous access can still return
429 on another attempt. Earlier OpenCode CLI answers for `iceman-free` and
`flint-v1.1-free` had corresponding Capelin attempts that returned 429. Use
`--debug` to inspect Capelin's outgoing request when comparing another run;
treat debug output as private.

For standalone use, set an OpenCode Zen API key as `TOKEN`. Gateway OAuth login
is separate and is not shared with Capelin.

To use Zen with an account credential, create an OpenCode Zen API key and set it
as `TOKEN`, or run the smoke test with `OPENCODE_ZEN_API_KEY` set:

```sh
OPENCODE_ZEN_API_KEY=... ./test-capelin-opencode-zen.sh
```

The gateway's separate OAuth login is not shared with capelin-go. Configure its
credential separately if using the gateway.

## I see `model request failed`

Check the full message after the error. OpenCode Zen rate limits and overload responses follow the gateway retry policy; `FreeUsageLimitError` is returned immediately. The anonymous `public` credential can still return this refusal even when the model is listed as free. See the section above before changing model names.

- the AI service is down;
- the URL or path is wrong;
- the model name is not accepted;
- the token is missing or expired;
- the service rejected the request format.

Run once with `--debug` to inspect the request and response details. Treat the debug output as private.

## A one-shot request appears stuck

Capelin bounds the overall one-shot model work, including shell-launched
`/goal` workflows, and each model HTTP request with
`MODEL_REQUEST_TIMEOUT_SECONDS` (five minutes by default). This prevents a
multi-iteration tool loop from multiplying the timeout. With
`--final-only`, intermediate tool output is intentionally hidden from standard
output, but long-running one-shot requests emit progress diagnostics on
standard error. Set a shorter timeout for scripts that must fail fast:

```bash
MODEL_REQUEST_TIMEOUT_SECONDS=180 ./capelin-go --final-only "your task"
```

If the timeout is reached, Capelin returns a non-zero status and prints the
session resume hint so the saved session can be continued instead of silently
waiting indefinitely.

## A tool says it is disabled

File changes, program execution, and skill execution are disabled by default. Enable only the required tool:

```bash
./capelin-go --allow-tool write_file "create the requested report"
```

The assistant cannot enable a tool by itself. A `$skill-name` reference also does not grant permission.

## A path is rejected as absolute or outside the workspace

In the normal safety mode, file tools may use only paths inside the folder where Capelin started. Start Capelin in the intended project folder and use relative paths such as `docs/guide.md`.

Use `--yolo` only when removing this boundary is genuinely necessary and safe.

## A web page cannot be fetched

The URL must use `http://` or `https://`. Localhost, private network addresses, and local-only hostnames are blocked. Try the public version of the page instead. A page may also fail because it is unavailable, requires a login, redirects too many times, or returns content that cannot be read as text.

## A file is too large or a line range is invalid

The file-reading tools have size and output limits. Ask for a smaller file, a specific section, or a line range that starts at `1` and ends after the start line. Directory listings are also limited.

## Program execution is blocked or times out

Safe mode rejects shell launchers, shell-style command strings, and dangerous
command patterns. `execute_program` uses direct program execution: put only the
executable in `command` and pass each argument separately in `args`; it does
not perform implicit shell parsing. If execution is truly required, enable
`execute_program` explicitly.

Programs have a time limit. Ask for a smaller operation or set a suitable task timeout, up to the allowed maximum. Avoid `--yolo` unless you accept the additional risk.

## A skill cannot be found

Check that the skill exists as a directory containing `SKILL.md` in either:

```text
.agents/skills/<skill-name>/SKILL.md
~/.agents/skills/<skill-name>/SKILL.md
```

The name must match exactly. If the file is malformed or missing its required header, Capelin may report a skill-loading error when it starts.

## The shell changes `$skill-name` before Capelin sees it

Quote a one-shot request containing `$`:

```bash
./capelin-go '$research compare these designs'
```

In interactive mode, type the reference directly at the prompt.

## A worker assistant timed out or could not start

Workers have limits for depth, active children, parallel work, result size, and time. Ask for fewer workers, split the task into smaller pieces, or increase the relevant `--subagent-*` setting. If the parent has reached its active-worker limit, wait for existing workers to finish or use a fail-fast request when supported.

## An async poll returns `404`

This is normal while the job is still running. Continue polling the same ID. A `404` after the expected completion time usually means the result expired, the server restarted, or the ID was copied incorrectly.

Async results are kept for one hour. The general `/data` store uses its own lifetime rules and is also cleared when the server stops.

## An async request returns `429`

The server already has the maximum number of async jobs in progress. Wait and submit again. The server returns this response before accepting the new job.

## The `/data` endpoint rejects my value

Check the key and value limits:

- key must be present and no longer than 40 characters;
- value must be 2 MB or smaller;
- a negative TTL is invalid;
- a TTL above seven days is reduced to seven days;
- the store has finite in-memory capacity.

## `/save` says there is no assistant response

Run a successful request first. `/save` stores only the latest successful text answer; it does not save tool logs or an unfinished request.

If saving fails, check that the current working folder is writable. The destination is `last-response.md`, and an existing file is replaced.

## Interactive mode falls back to basic input

Capelin uses a simpler line reader when the terminal cannot provide the full interactive interface. You can still submit ordinary prompts, use `/exit`, `/quit`, and `/save`, and press Ctrl+D to leave. Tab completion and some multiline-paste behavior may not be available.

## The conversation exceeds the context window

When a long interactive session or `/goal` run grows beyond the model's context
window, the provider returns a 400 error with a message like
`invalid_request_body` or `context window`. Capelin automatically detects this
error, compacts the conversation history to fit within the window, and retries
the turn once. A system line confirms the recovery:

```text
[capelin-go] context window exceeded; compacted conversation and retried
```

Automatic recovery is bounded:

- At most one compaction per turn.
- At most three automatic compactions per `/goal` run.
- When the cap is reached, the goal ends with the resumable outcome (not a
  final failure) and you can continue with bare `/goal`.

Manual `/compact` also works on over-budget conversations: it summarizes
within a fixed character budget, so the summarization request itself fits the
window. Existing session identity, metadata, and checklist are preserved.

Tool output entering the conversation is truncated at the configured byte
limit, which defaults to 16,000 bytes. Set `TOOL_OUTPUT_MAX_BYTES` or
`--tool-output-max-bytes` to raise it. Full output is still shown in the
terminal, and older assistant reasoning content is stripped from provider
requests. These measures keep history growth bounded during long runs.

To prevent overflow proactively, set `--context-window N` (character budget) or
`CONTEXT_WINDOW` in the environment; compaction triggers automatically when the
conversation exceeds 75% of the budget.

## The settings file causes a startup error

Check these locations and values:

- `CAPELIN_CONFIG_FILE` must point to a regular file;
- the file must contain a valid `ENDPOINT` entry;
- numeric limits must be positive integers;
- command-line flags must use a value where required.

Capelin creates missing settings on first run and adds newly introduced keys to an existing file without replacing your saved values. If an old file contains a different worker timeout or other limit, that saved value remains active.

## Interactive session cannot be resumed

Session snapshots are project-local. Start Capelin from the same workspace that
contains `.capelin-go/sessions/`, then use:

```bash
./capelin-go -i --resume <full-id-or-prefix>
```

A bare `--resume` chooses the newest valid snapshot. If an explicit ID reports
`not found`, `ambiguous`, or `load session` failure, check the full ID with
`/session-list` or inspect whether the snapshot is malformed. Invalid snapshots
are skipped for bare resume and listing, but an explicitly selected invalid
snapshot is reported instead of silently selecting another conversation.

## A goal is reported incomplete

`/goal` requires `--yolo` and an authoritative non-empty `update_todos`
checklist. Success requires every checklist item to have status `completed` and
a valid goal-only `complete_goal` call with a non-empty summary and evidence
list. A completed checklist without the handshake is not success and remains
resumable. Provider or tool errors, cancellation, cancelled items, an empty
checklist, two unchanged checklist snapshots, three consecutive
recoverable-tool-error turns, and the outer iteration limit all produce an
incomplete outcome. Deterministic tool errors are normally returned to the
model so it can correct the next call; persistent provider, persistence,
cancellation, and runtime errors stop the goal immediately. Use bare `/goal` to
continue the saved active objective; clear conversational requests such as
`finish the goal` are also recognized. Start a new objective with
`/goal <objective>`.

Set the outer limit independently with `--max-goal-iterations N` or
`MAX_GOAL_ITERATIONS`. This does not change the normal per-turn
`--max-iterations` setting. Accepted goals use a default outer fallback of 64
iterations (ordinary baseline 20, per-turn goal limit 256). While a goal turn
is active, the interactive sink reports an immediate iteration status and a
generic working heartbeat after about five seconds and every thirty seconds,
including total and current-turn elapsed time. The reporter is informational,
stops before terminal goal output, and is not persisted in session snapshots.

## The server rejects my API request

Confirm all of the following:

1. the request uses `POST`;
2. the remote endpoint is supplied in the path or `endpoint` query parameter;
3. the request has `Authorization: Bearer <token>`;
4. the JSON contains a non-empty `messages` list;
5. `stream` is omitted or `false`;
6. the request body is no larger than 10 MB.

For asynchronous requests, use the same checks with `/async/` before the endpoint path.
