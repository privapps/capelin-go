# Tools and Safety

Capelin gives the assistant tools so it can do useful work instead of only writing suggestions. You normally describe the result you want, and the assistant chooses the appropriate tool.

## Web tools

### Search the public web

Ask for current information, sources, or comparisons. Capelin searches DuckDuckGo first and uses the configured hosted MCP provider (Parallel by default, or Exa) if the first service fails. Search results include titles, links, and short descriptions.

The hosted fallback is best-effort and may be rate-limited or withdrawn by its
provider. It works without a search key when the provider permits credentialless
access; configure `SEARCH_PROVIDER=parallel` or `SEARCH_PROVIDER=exa` to select
the fallback, and use `PARALLEL_API_KEY` or `EXA_API_KEY` only for an explicitly
configured provider credential. Credentials and upstream response details are
never included in tool output. Hosted access is not promised to be anonymous,
unlimited, free, or uninterrupted.

Example:

```bash
./capelin-go "find reliable sources about the current bicycle rules in Vancouver"
```

Search is limited to a manageable number of results per search. Ask for a focused question when you need better results.

Tool results sent back to the model are capped at 16000 UTF-8 bytes by
default. Set `TOOL_OUTPUT_MAX_BYTES` or `--tool-output-max-bytes N` to change
the retained prefix limit. A truncation marker reports the omitted byte count
when a result is longer. This cap applies to provider conversation history;
the terminal tool-status preview has its own display limit.

### Read a public page

Ask the assistant to open a known public URL. HTML pages are converted into readable text; other public content is returned as text when possible.

```bash
./capelin-go "open https://example.com and summarize the pricing"
```

For safety, page fetching rejects localhost, private network addresses, and local-only hostnames. This means it cannot be used to inspect a private service running on your computer.

## Workspace tools

In local command-line mode, the assistant can:

- list files and folders;
- read a file, optionally using a line range;
- inspect the current working folder while answering a question.

The normal working boundary is the folder where Capelin starts. Absolute paths, parent-folder escapes, and symbolic-link escapes are rejected. Hidden folders are skipped when listing. Large files and very large directory listings are limited so one request does not overwhelm the assistant.

Example:

```bash
./capelin-go "review the README and list the three clearest improvements"
```

## Optional file changes

These tools are disabled unless you explicitly enable them:

- `write_file` — create or replace a file;
- `edit_file` — replace one exact piece of text;
- `append_file` — add text to the end of a file.

Enable only the tools needed for a task:

```bash
./capelin-go \
  --allow-tool write_file \
  --allow-tool edit_file \
  "update the documentation and show me what changed"
```

The assistant still operates inside the working-folder boundary. `edit_file` requires the text to be found exactly once, which helps prevent an unintended broad replacement.

### Version-guarded file edits

`read_file` reports a compact `sha256-128:<22-character unpadded base64url>` content hash for the complete raw file bytes. It is the first 128 bits of SHA-256, encoded without padding. The hash covers the whole file even when `start_line` or `end_line` limits the numbered text returned to the assistant. Numbered file content remains available for ordinary reading, but it is not the value that is hashed.

The compact value is 33 characters, compared with 71 characters for the legacy full SHA-256 value. Repeating it in a read-to-edit exchange uses 38 fewer characters of model context. The shorter value retains only 128 bits of SHA-256, so it has a smaller collision margin than the full digest; it is intended to detect accidental stale snapshots, not to prove file identity against an adversary.

`edit_file` requires that inspected hash in addition to `path`, `old_str`, and `new_str`. The expected hash is compared with the file immediately before the exact replacement. Guarded edits hold a per-file lock through the read, comparison, and atomic rename, so concurrent Capelin edit calls—including calls from separate Capelin processes—cannot pass the check against one version and then overwrite another version. An older call that omits the hash is rejected with a migration/retry error; it cannot fall back to an unguarded edit. The existing exact-once `old_str` check, workspace confinement, permission gate, and atomic write still apply.

If the hash is stale, the edit fails without changing the file. Recover by calling `read_file` again, using the newly returned compact full-file hash, and constructing the edit against that fresh content. During migration, `edit_file` also accepts a legacy `sha256:<64 lowercase hex>` value saved by an earlier session; successful edits always return the compact format. Capelin does not automatically merge, rebase, or retry stale edits. Malformed, padded, alternate-alphabet, MD4/MD5, or otherwise unsupported hash values are rejected before mutation as well.

A successful edit reports the hash of the resulting complete file. Use that post-edit hash as the expected hash for a subsequent edit to the same file.

When several mutating calls target one file in the same tool batch, their compare-and-swap checks use a deterministic order. Calls based on one original hash cannot silently overwrite one another: the first matching edit can succeed and a later stale call fails, leaving the successful complete file bytes intact. Mutations for different files may still run with bounded parallelism.

The canonical local tool name and permission remain `edit_file`; enable it with `--allow-tool edit_file` (or use the normal `--yolo` policy). Child assistants inherit the parent’s allowed capabilities and may only narrow them. Server mode does not expose local file tools, so it does not expose workspace content hashes or filesystem access.

Per-line Hashline addressing is out of scope for this increment. There are no Hashline identifiers, line-hash ranges, relocation, or automatic conflict resolution here; edits use the full-file hash plus exact string replacement.

## Optional program execution

`execute_program` is disabled by default. When enabled, it runs a named
program directly with a separate argument vector and a chosen working folder.
It never invokes or parses a shell. Unsafe command patterns, shell launchers,
and malformed command names are blocked unless you use `--yolo`; recover by
putting only the executable in `command` and each argument in `args`.

```bash
./capelin-go --allow-tool execute_program \
  "run the project's tests and summarize the result"
```

Long-running programs can time out. Use a task-specific timeout only when necessary, and avoid enabling execution for tasks that only require reading or research.

## Skills

Skills are local guidance files that teach Capelin a repeatable workflow. They can be discovered and read by the assistant, or selected explicitly with `$skill-name` in local one-shot or interactive mode.

Selecting a skill does not run its commands and does not grant new permissions. If a skill needs to run a command, `execute_skill` must be enabled and the command must be declared by that skill. This keeps a skill from silently bypassing the normal safety checks.

Server mode does not load local skills. A `$name` sent through the server is ordinary user text.

## Worker assistants

Worker assistants are useful when a task contains independent parts. Ask Capelin to split the work, investigate the parts, and combine the results:

```bash
./capelin-go "ask separate workers to inspect security, usability, and missing tests, then combine the report"
```

Workers inherit the parent task's permissions and can only use a smaller set of tools, never a larger one. They can be started in parallel, monitored, read, or cancelled. Their results and combined output are length-limited.

Creation and execution are deliberately two phases. A parent tool batch can
create a large fan-out without synchronously waiting for a child slot: handles
are reported as `pending`, and `run_subagent` moves them to `queued` until the
scheduler can run them. The configured active-child and parallel-worker limits
remain unchanged. When the bounded admission allowance is full, creation
returns an actionable capacity error; run or cancel admitted work, await
terminal results, and retry the failed creation. Parent cancellation finalizes
pending/queued work and cancels running descendants.

`list_subagents` and `read_subagent` expose consistent lifecycle states:
`pending`, `queued`, `running`, `completed`, `failed`, `cancelled`, and
`timed_out`. Aggregate reads include separate pending and queued counts as well
as terminal counts, so partial fan-ins remain useful while work is in flight.

New-install defaults are:

| Limit | Default |
| --- | ---: |
| Worker nesting depth | 1 |
| Active workers for one parent | 8 |
| Parallel workers | 4 |
| Default worker timeout | 600 seconds |
| Maximum worker result | 8000 characters |
| Maximum combined result | 12000 characters |
| Tool-use rounds per worker | 20 |

## Interactive sessions and goals

Interactive sessions are saved as UUID-named snapshots in
`.capelin-go/sessions/` under the current workspace. A snapshot includes the
conversation, timestamps, session metadata, and the authoritative todo list.
Writes are atomic, and malformed snapshots are skipped when listing sessions
or choosing the newest valid resume target.

Use `/session-list` to inspect saved conversations, `/session-new` to start a
separate conversation, and `/session-resume [ID|PREFIX]` to switch conversations.
A bare `/session-resume` selects the newest valid snapshot. Startup resume uses
`capelin-go -i --resume [ID|PREFIX]`.

The `update_todos` tool replaces the complete ordered checklist. Valid statuses
are `pending`, `in_progress`, `completed`, and `cancelled`. An accepted `/goal`
requires a non-empty checklist with every item completed and a goal-only
`complete_goal` call containing a non-empty summary and evidence list before it
reports success. The completion claim is tied to the current goal generation
and final checklist; a later checklist replacement or new objective invalidates
it. Deterministic tool failures (for example missing paths, invalid arguments,
disabled tools, and failed commands) are returned to the model as recoverable
results. Provider failures, cancellation, persistence failures, stalled
checklists, and iteration exhaustion are reported as incomplete and retain the
active objective for bare `/goal` resume. Three consecutive recoverable-error
turns also activate a bounded recovery guard. Goal execution is bounded
independently from normal tool iterations by `--max-goal-iterations N` or
`MAX_GOAL_ITERATIONS` (ordinary default `20`, goal profile default `64`).

The accepted-goal profile is larger but still bounded: root tool-use
iterations `256`, goal-loop iterations `64`, worker depth `2`, worker
parallelism `8`, worker tool-use iterations `100`, worker aggregate output
`48000` characters, tool parallelism `16`, and per-tool timeout `300` seconds.
Explicit flags and environment settings override these fallbacks. Customized
saved values remain in effect; saved values equal to ordinary built-in defaults
are treated as generated baselines for goal fallback. The profile is resolved
in memory, and the generated settings file always retains the ordinary
defaults. `--yolo` remains required for `/goal` but does not select these
budgets by itself.

Ordinary non-goal work, including a non-goal `--yolo` invocation, retains root
iterations `40`, worker depth/parallelism/iterations `1/4/20`, worker aggregate
output `12000` characters, tool parallelism `8`, and a `60`-second tool
timeout. Only an accepted `/goal` selects the larger values above.

Provider defaults are `https://opencode.ai/inference/openai/v1/chat/completions`,
`deepseek-v4.1-flash-free`, `public`, and `high` for endpoint, model, token, and
reasoning effort. CLI values override environment values, which override saved
configuration, which override built-in defaults. Saved numeric values equal to
ordinary defaults are generated baselines for goal fallback; custom saved
values remain explicit. An active goal snapshot stores no budget-mode key:
resuming it recomputes the current goal profile, while completing or stopping
the goal restores ordinary limits for later turns.

Capelin reads Zen's model catalog to select a free chat model's upstream route,
output-token limit, usage-stream support, and optional prompt-cache affinity.
The current default route is `https://opencode.ai/inference/openai/v1/chat/completions`.
Capelin also recognizes the legacy `/zen/v1/chat/completions` and
`/inference/v1/chat/completions` paths. `TOKEN=public` uses the anonymous OpenCode
Zen credential, subject to Zen's free quota and policy. Capelin sends an
embedded OpenCode CLI system-message capture for this token, refreshes its
model and workspace identity, and fits the output allowance to the remaining
context window. It exposes `read`, `write`, `websearch`, and markdown
`webfetch` aliases for active equivalent Capelin capabilities, then converts
their calls to canonical names before dispatch. Recursive `glob`, content-hash
`edit`, and shell execution remain unavailable because their behavior cannot
be preserved by the matching Capelin tools. Zen can still refuse the request.
If Zen returns a free-usage error, set an OpenCode Zen API key as `TOKEN`.

During long accepted-goal turns, the existing output sink emits a generic
working heartbeat after about five seconds and every thirty seconds, including
total and current-turn elapsed time. It stops before terminal goal status
output and is not persisted.

The default mode favors reading, research, and controlled workspace access. Use repeatable `--allow-tool` flags for specific actions that change files or run programs.

`--yolo` enables all optional tools and removes the working-folder path restriction. It also bypasses the normal dangerous-command checks. In interactive mode it is additionally required for `/goal`; without it, `/goal` cannot reset the checklist or make a provider request. Use it only when you fully trust the task and the working environment:

```bash
./capelin-go --yolo "make the requested changes across the project"
```

In server mode, the tool set is always restricted to public web access and worker-assistant tools. `--yolo` does not expose local file or program tools through the server.

## Local idle hooks

A local idle hook runs after a local one-shot task reaches a terminal outcome or
an interactive turn is finalized and the prompt becomes idle. Configure the
executable and its fixed argument vector with `IDLE_HOOK_COMMAND` and
`IDLE_HOOK_ARGS`, where `IDLE_HOOK_ARGS` is a JSON string array:

```ini
IDLE_HOOK_COMMAND = ./bin/notify-idle
IDLE_HOOK_ARGS = ["completed", "local"]
IDLE_HOOK_MODE = detached
```

Environment values override non-empty saved configuration values, following the
normal precedence order: CLI flags, environment, saved config, then built-in
defaults. `IDLE_HOOK_MODE` follows environment-over-saved precedence; the
command-line override applies to the command itself. A blank command disables
the hook, as does `--no-idle-hook`. A
configured local hook is granted a dedicated `idle_hook` permission implicitly
whenever the hook command is set (`--yolo` also grants it). It does **not**
require `--allow-tool execute_program`, and the grant does not confer general
program-execution permission: only the configured hook command and its fixed
argument vector may run. `IDLE_HOOK_MODE` defaults to `detached`; detached mode
uses direct executable invocation without a shell, starts the child, discards
inherited Capelin output streams, reaps it asynchronously, and does not wait
for completion. `wait` preserves bounded completion, timeout, and failure
reporting for completion-sensitive hooks. `IDLE_HOOK_TIMEOUT` applies only to
wait mode. Both modes retain workspace and dangerous-command validation.

Hooks run once per eligible local terminal transition. Interactive launches are
serialized by launch order and may overlap in child lifetime; closing the
session drains pending launches but never waits for detached children. A
normally exiting parent does not cancel an already-started detached child; the
operating system adopts and reaps it. Forced parent termination is
platform-dependent and is not guaranteed to stop the child. Launch failures
are bounded diagnostics on stderr and never replace the original task or
session result.

Server mode is explicitly local-hook-free. Synchronous and asynchronous HTTP
requests ignore `IDLE_HOOK_COMMAND`, `IDLE_HOOK_ARGS`, and `IDLE_HOOK_MODE`, including with
`--yolo` or program-execution permission. Remote requests cannot trigger the
hook indirectly, and the server's restricted tool catalog and delivery behavior
remain unchanged.
