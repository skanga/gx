# Verification record

The reference is the local fx checkout at `f920bc0ea428`, built with Zig 0.17.1. Running its own `zig-out/bin/fx status --json` in a disposable Git repository with an empty profile reported that revision, permission mode `auto`, missing authentication and zero history. Its first terminal screen offered provider sign-in. Its version was 0.0.19. The disposable Go fixture initially reported `Add(2, 3) = -1, want 5`.

## Configuration, permissions, terminal and extensions

The four comparison scripts matched 1,576 cases against the pinned fx binary. These comprise 1,268 CLI and configuration cases, 140 permission cases, 92 MCP configuration cases and 76 hook and extension cases. The comparison counts cover the selected fixtures. Other known input differences are recorded below.

The full Linux pseudoterminal workflow passed after updating the launch fixture to account for the width of the default effort label. The Go package suite ran separately with the terminal workflow and live account test excluded. Race checks covered agent, terminal, MCP, profile, hooks, workspace, permissions, session and ACP. The four-launch MCP scenario also passed with an instrumented CLI. Windows amd64 and macOS arm64 cross-builds succeeded. Later native Windows and macOS checks are documented under [local release checks](#local-release-checks). Live OAuth issuers remain unverified. This run used local module replacements for the PTY and shell parser, without changing go.mod.

## MCP, hooks and extensions

Run `go test -count=1 ./internal/mcp ./internal/hooks ./internal/profile ./internal/netdiag ./internal/agent ./cmd/gx ./sdk` and `node --test sdk/mcp.test.mjs sdk/skills.test.mjs`. The MCP, hook, profile, network diagnostics and agent packages also support `go test -race`.

- Run `python3 tests/integration/compare_hooks.py fx dist/gx` to compare 76 inventory and validation cases. This covers installing, disabling, enabling, updating and removing a local mod, inspecting its bundled profile, supported hook events, matchers, timeout values, malformed commands, failure policies and disabled hook types without executing a command.
- The endpoint comparison uses configuration inspection only. gx rejects malformed path escapes and backslashes in the authority that the pinned fx inventory accepts. gx also validates its optional stdio working directory as a string.
- The OAuth callback fixture exercises a resource metadata challenge with an explicit HTTPS default port. Resource matching still checks scheme, host, effective port and path boundaries.
- Two attached clients share one real stdio subprocess in `TestOwnerPipeSharesProcess`. The socket variant exercises the listener and its idle shutdown where the OS permits binding. The Linux sandbox denied binding. Native Windows CI passed TestOwnerSocketSharesProcess and TestOwnerPipeSharesProcess.
- The result preview test checks JSON validity, the byte budget, UTF-8, escaped characters, tool errors and a handle derived from the complete stored result.
- Turn hooks retain the turn ID through a failed model request and its retry. Subagent hooks identify the child with its gx session ID. Hooks outside a turn omit the turn ID.
- Extension manifests reject duplicate keys at any depth, including escaped equivalents, and malformed Unicode. Installation and update tests cover reviewed versions.

## ACP and editor integration

Run `go test -race -count=1 ./internal/acp ./internal/session ./internal/agent ./sdk` and the editor scenarios in `tests/integration/workflow.py`. The integration fixtures use a compiled gx process and scripted provider responses. They exercise prompts, permissions, cancellation, delegated tools, MCP, image references, system prompts and interrupted session recovery.

The local fx executable returns a JSON-RPC parse error with a null ID for duplicate keys and unpaired Unicode surrogates. The gx tests cover both and check that a malformed permission reply with a single matching ID denies the action without hanging the turn. Catalog tests cover tied timestamps, cursor pagination and dates outside the supported range.

The WebAssembly test in `sdk/testdata/wasm-acp.mjs` verifies session switching, removal, reload, checkpoint export and isolation of host-selected IDs. The memory catalog ends with the stream. Durable SDK journal storage and image attachments use the gx SDK adapters.

## Workspaces and instances

Run `vim -Nu NONE -n -i NONE -es -S tests/platform/terminal.vim` from the checkout after building `dist/gx`. This requires Vim with terminal support on a POSIX host. The test reads rendered rows after Tab completion and resize, adds a path containing a space, launches a third instance, checks the shared grant, clears it and exits. The [Windows console run](https://github.com/skanga/gx/actions/runs/50472980585/job/155738051138) passed the group check with native input records. `TestRelaunchPreservesWaitingParentAndSelectedInstance` checks the update request for a parent with a pending child and a different foreground instance.

Run `go test -race -count=1 ./internal/workspace ./internal/terminal ./internal/profile`. The directory tests cover concurrent edits, isolation between launches, in-flight snapshots, suppressed saved paths, availability changes and failed edits. The startup test checks that a failure stops further launches and reports the number already open.

The Linux terminal workflow in `tests/integration/workflow.py` removes a launch-only directory and adds a saved directory in the first instance. It verifies the second instance’s model request, clears the roots, deletes the original directory and opens a third instance. Other scenarios switch away from a running turn, restore a group from a sibling, skip a missing session and check model and effort overrides across profiles.

## Model providers and authentication

Run `go test -count=1 ./internal/provider ./internal/gateway ./internal/googleauth ./internal/netdiag ./internal/terminal ./cmd/gx ./sdk`. The first four packages also run under `go test -race`.

The local fx cases cover Gateway schema errors with direct and nested paths, Grok host authentication, and Gemini error limits. gx caps `gateway_schema` at 160 bytes and `request_shape` at 512 bytes. It omits unknown field names and type labels to avoid recording free-form values. The request summary includes at most 12 prompt entries. Gemini error hints are ignored for invalid JSON, bodies larger than 8 KiB and nesting beyond 32 levels.

The Codex refresh fixture interrupts a turn after the issuer receives its request. The next turn must reuse the rotated credentials without another exchange. The exchange has a 30-second timeout. Token tests exercise omitted fields, explicit invalid values, duplicate keys and account ID limits. Gateway accepts `provider_metadata` only when `providerMetadata` is absent and checks the exact `gateway.serviceTier` value. Codex profile counts accept decimal numbers and truncate fractions. Grok skips missing product names and rejects explicit null names and null rows.

The opt-in tool test in `tests/live` supports Chat, Codex, Copilot, Gateway, Google and Grok. This pass used scripted providers. It did not test live account entitlements, service tier delivery or billing data.

## Interactive terminal

Run `go test -count=1 ./internal/terminal ./cmd/gx` and the eight scenarios below. In the Chat auto scenario, the test opens Help, fixes a search with Home (Ctrl+A) and Ctrl+D, checks that only /status matches, clears the search, switches to General, selects /version and presses Home before Enter. The test verifies that /version runs. It then resizes the terminal and edits recalled commands.

`TestLaunchProfileColumns` verifies the model, effort and tool set shown by `/launch`, including the default effort label and bounded terminal-safe text.

In separate Linux pseudoterminals, both local binaries returned the expected command for each of the 12 phrases in `TestHelpSearchByTask`. This checks command discovery. The Go tests also check that cursor motion keeps the selected Help, Settings and MCP rows. These checks do not establish identical rendering across terminal emulators.

The full Linux workflow exited successfully after the Shift+Tab assertion and MCP cleanup were corrected. One model catalog fixture logged a broken pipe while sending headers. The terminal package passed with the Go race detector. The offline build used local copies of the PTY and shell modules, with the temporary module override cleared for the sample project's tests.

## Core coding workflow

Run the eight repair scenarios alone from the repository root on Linux or macOS with Go, Git and Python 3 installed.

```sh
scratch=$(mktemp -d) || exit 1
GX_TEST_SKIP_ONBOARDING=1 python3 tests/integration/workflow.py "$PWD" "$scratch" --core
```

The harness builds gx and uses a real terminal, Git repository and Go test with scripted Chat Completions and Codex Responses endpoints. Each provider runs in ask and auto modes with both Ctrl-C and forced process termination. Chat uses the session picker. Codex uses the printed resume command in ask mode and resumes the latest session in auto mode.

Each case checks the failing test, edit, passing rerun, diff before and after restart, saved session ID, turn count and follow-up conversation. The unrelated user edit must survive. The interrupted command must run exactly once. The harness reruns the repaired test independently with caching disabled and leaves the temporary directory for inspection.

## Tools and permissions

New command grants validate all length-prefixed fields. Older fx identities remain readable as opaque bytes and must match an action exactly. `TestSavedURLRuleRequiresIdenticalRequestAfterReopen` changes the domain, URL path and JSON whitespace independently and checks that none inherit the original grant.

Build gx and compare it with the pinned fx binary in disposable profiles.

```sh
go build -o dist/gx ./cmd/gx
python3 tests/integration/compare_permissions.py fx dist/gx
python3 tests/integration/compare_mcp_config.py fx dist/gx
go test ./internal/agent ./internal/permissions ./internal/profile ./internal/workspace ./internal/session ./internal/terminal ./internal/acp ./internal/mcp ./cmd/gx
```

The 140 permission cases compare effective modes and ordered rules, including invalid settings and workspace overrides. On invalid settings the comparison checks that inspection fails without printing a policy. Diagnostic wording can differ. The MCP comparison covers 92 configuration scenarios, including endpoint parsing and reserved HTTP headers.

The Go tests exercise tool execution, including denial through toolbox, wildcard rules for shell commands, scoped grants, approval retries and saved decisions imported from fx. The terminal workflow in `tests/integration/workflow.py` covers approval while a panel is open, saving a shell denial, restarting, confirming no command ran, revoking the rule and restarting again. Run `go test -timeout 30m ./tests/integration` for the full terminal workflow.

The `check_saved_mcp_rule` terminal fixture uses four launches and a real stdio server. After discovery, saving a denial sends no tool request. The next session enforces it and replaces it with an approval. The third launch sends one approved request. Changing the server configuration before the fourth launch restores the approval prompt. `TestPermissionIdentityRequiresSameDiscovery` also checks schema changes and hidden tools.

New saved MCP decisions bind the exact argument text to the alias, server configuration, source and tool definition. Imported fx denials still apply by alias and original arguments. A legacy approval lacks the server identity, so gx requires a fresh decision before it can serve as a saved approval. An explicit configured ask still takes precedence over a saved MCP allow.

## CLI and configuration

Run `python3 tests/integration/compare_completion.py fx dist/gx` to check generated Bash completion scripts. The comparison invokes the registered shell functions for 402 command paths, flag prefixes and option value cases on the pinned checkout. It requires every fx candidate, allows gx extensions and checks that the isolated home remains empty. It does not verify candidate ordering or interactive rendering.

On Linux and macOS, `go test -count=1 -run '^TestMissingProfileHome$' ./cmd/gx` exercises 14 commands with no configured home. The fixture places a full-access settings file in the current directory and verifies that gx ignores it as a user profile. Read-only commands remain available, doctor reports a session storage warning, and session lookups and writes return structured errors. This covers the missing HOME cases in `fx/tests/e2e/cli.test.ts`.

The schema comparison follows local references to check nested project, global and workspace keys. `TestCompletionCLI` checks the read-only `models.<provider>` completions for built-in providers.

Build gx with `go build -o dist/gx ./cmd/gx`, then run `python3 tests/integration/compare_config.py fx dist/gx` with the local fx binary available. The comparison creates temporary homes and checks the profile, workspace and project schema property names. It exercises 1,268 cases across the two binaries.

| Check | Cases |
| --- | ---: |
| Runtime status with default and configured profiles | 8 |
| Scoped settings and environment overrides | 342 |
| Shortcut inspection, repair, conflicts and refusals | 16 |
| Reads, writes, unsets and refusals | 408 |
| Rejection of agent options before configuration writes | 8 |
| Plain-text diagnostics | 11 |
| Launch option values and first-line diagnostics | 475 |

For invalid JSON-mode requests the key matrix compares exit status and the full JSON diagnostic after normalizing product names and paths. Help text, schema descriptions and provider choices can differ. gx accepts provider overrides for status, doctor, models and usage and supports single-dash Go options. Run `go test ./cmd/gx ./internal/profile ./internal/workspace` for gx behavior including settings persistence and launch handling. These comparisons do not exercise every combination of provider, mod and interactive profile.

## Sessions and recovery

Run these checks from the repository root with the pinned fx checkout built at `fx/zig-out/bin/fx`. The comparison scripts use disposable profiles.

```sh
go build -o dist/gx ./cmd/gx
go test ./internal/session ./internal/acp ./internal/terminal ./cmd/gx
python3 tests/integration/compare_legacy.py fx dist/gx
python3 tests/integration/compare_editor_pages.py fx dist/gx
python3 tests/integration/compare_editor_replay.py fx dist/gx
python3 tests/integration/compare_editor_requests.py fx dist/gx
```

The legacy comparison covers all 12 fixture groups, including subagent families, unfinished turns, attachments, conversion, inspection, forks and recovery from damaged copies. It also checks writable files, invalid inline turns and interrupted upgrades. A marker with no usable snapshot must leave no catalog entry. A readable renamed snapshot may supply a listing, but conversion and doctor skip it until session.json exists. The latest-resume test in `legacy_catalog_test.go` reopens the newest of three conversations and verifies that unrelated pending data is unchanged.

The editor comparisons cover session pagination, replay for the same 12 fixture groups, 45 tool cases and 232 protocol replies. Run the core workflow above for process interruption and restart. These checks use the local fx binary as the reference where the two CLIs share a contract. They do not run every upstream TypeScript test against gx.

## Behavior covered by the port

The upstream paths below are relative to the fx checkout's tests/e2e directory. Go tests exercise gx through its own CLI, tool schemas and state format.

| Behavior | fx reference | gx coverage |
| --- | --- | --- |
| Approval feedback | fx approval_decision and tui-command-permissions | The terminal approves and denies calls from the same provider response, edits separate drafts, and checks the file, transcript, and message order before and after restart. Session tests cover crash recovery, inspection by call ID, and a checkpoint that fx decoded and re-encoded with both comments. |
| Inline shell approvals | fx approval_decision and tui-command-permissions | In a controlling terminal, three commands request approval in sequence. The test runs the first with a numbered choice and a trailing Enter, denies the second with a number alone, and runs the third with a fresh Enter. It verifies the file contents and the denied tool result. |
| Oversized shell approvals | fx approval_screen and footer/approval_ui | A terminal fixture reviews an 81-line script, scrolls and resizes, then cancels and checks that no file was created. A second run approves the script and checks for exactly one appended line. Unit tests cover single-line wrapping and control characters. |
| Fork navigation | fx/src/ui/footer/fork_menu_presentation.zig | The picker opens at the newest prompt. Go tests follow the selected prompt across window edges and resizes, verify narrow hints and check the subagent question with a clipped preview. The terminal workflow selects an older prompt and checks the restored draft. |
| Picker styles | fx/src/ui/footer/picker_presentation.zig | Tests cover the distinction between filled file matches and text emphasis in slash menus, restoring the row style after a bold file match, VS Code backgrounds, filtered provider choices, narrow widths and disabled color. |
| Changed text in file reviews | fx/src/ui/approval_screen.zig and fx/src/core/output/diff.zig | Terminal tests check paired runs through 16 lines, a replacement spanning wrapped rows, a counterpart outside the viewport, Unicode boundaries, terminal control sanitization and color-disabled output. The same styles appear in saved diffs and the full transcript. |
| Restarted answers | tui-gateway-stream-lifecycle | `check_restarted_answer` runs the compiled terminal with a dropped stream and a successful replacement. The short answer case includes nine intervening 503 responses. The fixture replays the terminal bytes before resize and checks the transcript after resize for short, multiline, tall and fenced-code replies. |
| Prompt restoration | tui-usage and tui-gateway-stream-lifecycle | `check_failed_usage_prompt` exercises failure with a usage search, an empty composer, a live draft, a recalled prompt and help. `check_terminal_retry_draft` follows a dropped stream with an excessively nested event and verifies the attempt count and draft. |
| SDK image history and attachment IDs | fx/sdk/tests/test-agent-images.mjs and fx/sdk/engine.js | Three prompts with seven 3420×2224 images each use IDs 1–21. The Gateway fixtures restore checkpoints at 14 and 21 images, verify all originals below the threshold, and check each withheld image’s source reference and 2000-pixel notice above it. ACP tests cover legacy indexes, positive IDs, duplicate rejection, and one-time consumption. |
| Gateway SDK images | fx/src/core/images/image_route.zig and fx/sdk/tests/test-agent-images.mjs | Native and WebAssembly tests reject image prompts when catalog lookup fails, the model is missing, or only file-input is advertised. A vision-only model receives prompt and host-tool images. The tests compare file parts after restoration and check raw image bytes across 16 concurrent checkpoints. |
| Gateway steering | fx/sdk/tests/test-agent-steering.mjs and test-agent-steering-tool.mjs | Native and WebAssembly fixtures interrupt a streaming reply, restore the checkpoint and verify that cancelled steering stays out of the next turn. A durable in-memory session delivers steering while a tool is waiting. The separate disk-backed case requires the dependencies in sdk/durable. |
| Scrollable file approvals | fx approval_screen and tui-resize | The compiled root and child terminals open a proposed edit at the diff tail. Tests scroll away from the choices, attempt approval, and verify the file stays untouched. Resizing the root review below eight rows also blocks approval. Returning to the full review allows one write with the reviewed bytes. Separate tests select Apply once with Enter or a single digit, and use the arrow keys to decline. |
| Click to place the prompt cursor | fx primary composer pointer test and compiled terminal | Both binaries insert `X` at the clicked position in `alpha` after a drag and release. The gx terminal fixture also covers wrapped rows, wide glyphs, child drafts, and input that arrives before the terminal reports the cursor position. |
| Transcript wheel scrolling | fx input escape parser and full transcript | A pseudoterminal sends a legacy X10 wheel report and a modified SGR wheel report. The test compares the visible transcript lines with those reached by the arrow keys. Wheel input at the prompt preserves the two-press exit gesture. |
| Composer clipboard and global resume shortcuts | fx terminal composer and resume picker | The compiled terminal copies a selected grapheme, cuts and restores a collapsed paste, preserves the selection when the clipboard helper fails, and resumes a session from another workspace with Super+R. |
| Rejected root and child requests, draft preservation, resume, parent feedback, and child recovery choices | tui-host-switch and tui-gateway-stream-lifecycle | The compiled terminal test `check_rejected_child` records Gateway requests and drives the roster, child screen, model picker, and Vercel device login. It changes an idle reviewer’s model while the parent request is in flight, restarts, and checks the next request and retry. A separate case starts the reviewer while its picker is open and verifies that its active model is preserved. The fixture also overflows a child request before and after compaction, restarts at the wait card, and retries from the child screen. It cancels an oversized root request with Escape. A child blocked by the content filter sends three automatic retries, restores its wait after restart, and sends the fifth request when the user presses Enter. |
| MCP discovery with a URL challenge | fx mcp show | Both compiled CLIs exit 0 when a fixture returns -32042 to tools/list. Both report ready, an empty tools array, and the same list-refusal diagnostic. tests/integration/workflow.py repeats the check for gx. |
| Folder trust | fx/tests/e2e/tui-hooks.test.ts and fx/tests/e2e/tui-startup.test.ts | From a repository subdirectory, the terminal lists pending hooks, refuses a changed file, runs the reviewed hook, and starts approved servers. Relaunch picks up a new server. The fixture also checks explicit rejection, agent refusal, and a manifest added or removed after startup. |
| MCP result annotations and metadata | fx/src/core/mcp/features/tools.zig and fx/src/core/mcp/tool_result.zig | Model and shell calls check audience, priority, lastModified, and the 128 KiB compact JSON limit for annotations, item metadata, and embedded resource metadata. Terminal fixtures verify the protocol error, a successful retry on the same connection, metadata in the model request, and text on shell stdout. |
| MCP content limits | fx/src/core/mcp/features/tools.zig | Both tool and shell calls accept 256 items and 8 MiB of text per item. Tests cover oversized and malformed content, media encoding, and resource link fields and sizes. The terminal fixture receives an error for 257 items, then successfully calls the server again. |
| MCP image results | fx/src/core/images/image_data.zig and fx/src/core/tooling/tool_content.zig | The compiled terminal calls a tool returning a GIF, an embedded PNG, and audio. The fixture checks the actual image parts and bytes on Chat Completions and Codex Responses, repeats after restart, and verifies text-only replay. After compaction and another restart, a single saved result handle restores both images. internal/mcp/tool_images_test.go checks limits, malformed data, and older inline results. |
| MCP structured results | fx/src/core/mcp/tool_result.zig | The compiled-terminal fixture runs a tool through toolbox and reopens the session. It checks both model requests for a single structured value, exact integer precision, and a distinct text note. internal/mcp/model_result_test.go covers annotated items, unchanged errors, and the byte-budget boundary. |
| Configured connection, streaming, failure, fragmented calls and cancellation | configured-providers, gateway-stream-lifecycle, tui-gateway-stream-lifecycle | internal/provider/stream_test.go and tests/integration/workflow.py |
| Subscription login, authorization callback, refresh and rejection | auth-refresh and fx/src/core/auth | internal/provider/auth_test.go, including concurrent refresh, cancelled login, and revoked grants. The terminal fixture `check_codex_signin_recovery` rejects the refreshed token, restarts gx during the wait, and checks that a manual retry with a different account leaves the request waiting. Saving a new token for the original account resumes it. `check_grok_signin_recovery` covers a rejected refresh grant and a second 401 with a rotated token, restarts gx, and verifies one successful resend. |
| File paths, editing, scope and approval | file-tool-paths, file-tool-permissions, tui-command-permissions, tui-decision-prompts | internal/workspace/workspace_test.go, internal/permissions/permissions_test.go and internal/agent/agent_test.go |
| Routine shell commands and reviewer availability | auto-mode-reliability, poisoned-repository | internal/workspace/workspace_test.go and internal/agent/agent_test.go. The supported command shapes are listed in [Tool permissions](permissions.md). |
| Editing and recalling multiline prompts | tui-input-navigation | A compiled terminal test crosses two history entries, returns to the unsent draft, and checks the submitted text. It also edits in the middle of a line using backslash and Enter, undo, and modified Enter. |
| Paging through a multiline draft | input_completion_runtime and visual_layout | The compiled terminal test pages through 32 lines, extends the selection with Shift, replaces it, and checks the prompt received by the provider at two terminal heights. It also checks the model picker selection and restores the draft on Escape. |
| Personal shortcuts during a reply | tui-slash-menu and the active turn selection test in fx/src/core/agent/worker_runtime.zig | The compiled terminal test `check_shortcut_routes` opens help, status, and usage over a draft. It toggles Fast three times during a Codex request, changes effort, interrupts, resumes, and checks the next request for high effort and priority service. Gateway cases change model with a preset, the picker, and a typed command while a reply is pending. They compare the model IDs on the wire and in the session history, check that Ultrafast starts with the next prompt, and reopen the saved session against a different profile default. |
| Personal shortcut reloads | tui-slash-menu and the profile_shortcuts tests | The compiled terminal test edits the profile between turns, checks the warning and presses the previous shortcut. It covers startup diagnostics in Ctrl-O, an unchanged invalid file, an atomic replacement, a non-object profile, correction, removing the shortcuts key, and deleting the profile. Profile tests also cover malformed and oversized documents. |
| Composer controls, streaming interruption and resize | tui-keybindings, tui-resize, tui-interrupt-recovery | tests/integration/workflow.py drives the compiled Go CLI in a controlling terminal |
| Persistence and recovery | sessions, session-recovery, tui-resume, tui-program-resume | internal/session/session_test.go and tests/integration/workflow.py |
| Nested project instructions and repeated tool-call IDs | fx/src/core agent and workspace behavior | internal/agent/agent_test.go and internal/agent/call_ids_test.go |
| Full coding workflow | gx release acceptance scenario | tests/integration/workflow.py exercises both protocols and abrupt process death. tests/platform/windows_console.py exercises the native Windows console. |

The terminal fixture copies a one-line bug into a temporary Git repository, stages the original files, and makes an unrelated user edit. A scripted provider observes the tool results. The CLI runs the failing test, reads the source, edits it, reruns the test, and starts a command with an observable side effect. In the Codex Ctrl-C case, ask mode shows the proposed patch and waits for approval before changing the file. The harness interrupts the command, restarts gx, requests the cumulative diff and continues the conversation. The harness tests both Ctrl-C and abrupt process death with each provider protocol. After resume, it checks prior tool outputs, verifies that gx preserved the user's unrelated edit and did not rewrite the repaired file or repeat the shell side effect, and independently reruns the fixture test with caching disabled. It also reopens the original session by ID, approves a fresh uncached test run in gx, and checks that the provider receives both the original failure and the new passing result. After an abrupt exit, the terminal shows that the shell command's outcome is unknown.

The terminal workflow reopens a session twice to check nested `AGENTS.md` delivery. It checks the provider requests and counts shell executions before and after a rule change. A checkpoint from those three turns also passed through the local fx decoder. fx verified the note boundaries and compared the saved file stamp with its own calculation for the same file. gx read the re-encoded checkpoint and recovered that stamp.

An interrupted-edit handoff on Linux used the fx converter to save a completed repair and a cancelled shell call for Codex and a configured OpenAI Chat Completions connection. In each case the fx terminal then received a new prompt. A pre-model hook held the request until Ctrl-C, and the fx journal recorded the cancellation before the first reply. Reopening in either terminal showed a cancellation notice under that prompt. The ACP servers replayed the edit, partial response, and both cancellations in the same order. In gx, `/diff` showed the one-line repair, the unrelated file kept its contents, and the shell marker stayed absent. A follow-up on each scripted provider received the prior edit result, partial response, cancellation receipt, and interrupted prompt. The repository test failed before the fixture applied the edit and passed afterward. The model connections used fixture credentials.

A side-by-side check of fx v2 session forks stopped a child at three points. After a partial reply, both CLIs showed the reply in the interrupted turn’s execution steps. After the child wrote its final reply and turn-end item, both showed the completed answer even when its commit marker came after the parent cutoff. With a tool marked running, both showed its arguments and the warning that it may have partly run. The Go regression also reopens the fork and checks that it has no request queued for retry.

For a four-turn fx v2 journal compacted after turn three, both CLIs returned `history_turns: 2` from fork and recovery. Inspecting the copy showed all four turns and the compaction summary. The comparison also covered a retained turn range, multiple checkpoints, and a compacted child transcript.

## Environment and limits

A side-by-side terminal check on Linux used isolated repositories and profiles for the pinned fx executable and a fresh gx build. A pre-model hook recorded each request and held the first one long enough to press Ctrl-C. For both binaries, `session last --tail 1 --json` reported one interrupted turn containing the original prompt, with no assistant reply or completed tools. After restarting each binary with `--resume last`, the prompt appeared in the terminal and the hook count stayed at one. This comparison covers interruption before the first provider reply. The edit, test rerun and diff checks above run against gx.

A second Linux terminal check created two conversations in the same repository for each binary, with a different prompt in each. Both turns were interrupted with Ctrl-C in a pre-model hook. After restart, `--resume last` displayed the second prompt. Passing either session's ID or its absolute session folder displayed that session's prompt. In each of the five launches, both binaries displayed `* session resumed: <title>` before the saved prompt and cancellation notice. The pre-model hook recorded no further requests.

From the second conversation, selecting the first in the `/resume` picker cleared the terminal screen and scrollback before replaying its interrupted turn in both binaries. After renaming the first conversation, both printed its saved title before the original prompt and cancellation notice. Neither sent another model request. Bare `/resume` opens the picker in both. gx also supports a direct `/resume <id>` shortcut. Adding an extra word to the shortcut produced `Unknown command. Try /help.` and left the second conversation open.

The WebAssembly terminal fixture reopened a writable filesystem snapshot, recalled the prior prompt with Up, and resumed the interrupted session by ID. It checked the title notice, the partial reply, the cancellation notice, and the history sent on the next request. This ran in a Node VM with browser APIs.

With a saved shell call and no execution marker or result, both terminals showed a warning on the original turn that the process stopped before the turn finished. With a recorded cancellation of `sleep 123`, fx showed the cancelled command followed by its cancellation notice. The gx terminal regression covers both outcomes, checks the interrupted command’s side effect and checks the caution sent to the resumed model. For a foreground command that writes output before Ctrl-C, a fresh gx process can use the saved handle to read the exact captured bytes. The terminal tests exercise short binary output, output larger than the inline preview, and a replay file that cannot be created. With an outstanding `tool_running` marker, both terminals identified a shell command, a pending question, and a file read before the interrupted-turn warning. When a later `tool_call` record superseded the running marker without a result, both showed the turn warning alone.

With a prompt saved before the first model reply, both terminals showed the stopped-turn warning before announcing the resumed request. The gx terminal test kills the process while the provider holds that request, resumes it, and sends a follow-up. The recorded provider requests contain the original prompt and one recovery note. The note stays hidden in the terminal. Both binaries offered `/resume` on a fresh launch with the same open fx journal. The test checks that showing the hint leaves the saved session untouched, selecting it in the picker resumes the request, and opening another terminal while the owner is working suppresses the hint.

The saved Gateway login fixture rejects a model request before its token expires. It checks a successful forced refresh, a refused refresh followed by terminal restart, and a replacement login saved with another team while the request waits.

The repeated-rejection fixture sends parent feedback after each of two child waits, restarts with the second message queued, and verifies that only the user releases that request. The provider receives both messages in order.

The Gemini daily-limit fixture checks both credential routes. It reopens a plan session at its recovery prompt, enters a key with the original draft preserved, and verifies that the key route offers the model picker. It also changes a waiting child’s model. All Gemini requests use a local HTTP fixture.

The Gateway credit-recovery fixture returns HTTP 402, 403, and 429. It checks that a closed terminal reopens the credit prompt before sending, a retry sends once, cancellation survives a restart, and changing models restores the original prompt for explicit submission. A second fixture exhausts a subagent’s credits while the parent has an unsent draft. It dismisses the child’s model picker, checks the request count, then selects another GPT model, chooses High reasoning and Fast, and checks both agents’ outgoing requests. After restarting gx it reopens the child, selects Low and Ultrafast, and checks the reasoning update and the OpenAI service tier in the resend. With two children waiting, the terminal fixture checks that each has its own blocked status record, that answering either prompt retries the matching child once, and that both records clear before the parent submits its draft. A third child sends a credit-wait notice to the parent. The parent checks its status, stops it, and sees it return to idle.

The child model-switch fixture refuses each part of a compound choice and checks the hook order and child session ID. With two children waiting, it cancels a held hook from the parent composer and verifies that the original child receives the next answer. It confirms a close while the child’s model-switch hook and the parent’s pre-tool hook are both running. Once the parent can process the close, the child’s hook exits. A held post-switch hook lets the child resend immediately and supplies context to its next turn.

The development host is Linux amd64 under WSL2 with Go 1.26.1. The sandbox prohibits listening on loopback TCP ports. On unrestricted hosts the POSIX terminal test runs an ordinary production build against a local HTTP server. Here it uses a Go build overlay that changes only the HTTP client's dial function to connect the child to its fixture through inherited pipes. HTTP framing, streaming protocols, terminal input, process cancellation and disk persistence run end to end. The distributed executable uses the production network transport.

The hosted CI workflow runs vet and native tests on Linux, macOS and Windows. It includes a separate Linux race job and six cgo-free build targets. Cross-compilation does not exercise the target operating system's terminal and process APIs. Only Linux amd64 has been run locally. Account-backed tests are opt-in and exercise real tool calling through tests/live/provider_test.go. No live credentials were configured for this verification run.

A hosted Windows amd64 run verified interactive shell input and output with redirected host streams, exit-code propagation, force stop, shared session leases, recovery of queued input, and fx journal crash boundaries. That run identified a failure removing verified legacy snapshots. [Windows test log](https://github.com/skanga/gx/actions/runs/48124468952/job/147683626747)

A subsequent Windows amd64 run passed the full Go suite, vet, and the native console test after gx acquired the snapshot lease through a hard link outside the directory being moved. The Go suite covers cleanup after an earlier import, recovery checkpoints, and hosted terminal copies. [Windows verification run](https://github.com/skanga/gx/actions/runs/48126762791/job/147691755537)

A Windows console fixture started a provider in its own process group, sent a control-break event, and observed its acknowledgement and clean exit. The hosted job also passed vet, the full Go suite, and the native console test. Live Vercel cancellation still needs verification. [Windows provider interruption run](https://github.com/skanga/gx/actions/runs/48127031259/job/147692707138)

The hosted Ubuntu suite passed the editor MCP input tests using a shared server process. It covered accepting, declining, and canceling editor input and continued processing the MCP exchange. [Ubuntu verification run](https://github.com/skanga/gx/actions/runs/48127031259/job/147692707170)

## Live provider checks

For the Anthropic subscription provider, run `gx login anthropic` and then `GX_LIVE_TEST=anthropic GX_MODEL=auto go test -count=1 -v ./tests/live`. This sends the synthetic tool exchange through Claude Code and may consume plan usage. The offline terminal test uses a scripted Claude Code executable. It checks signed-out errors, login, model aliases, tool isolation, approval and continuation.

For GitHub Copilot, use `gx login copilot` and then `GX_LIVE_TEST=copilot GX_MODEL=auto go test -count=1 -v ./tests/live`. This uses the account managed by GitHub Copilot CLI. The offline terminal fixture uses a scripted CLI to check sign-in, catalog filtering, tool approval and continuation. The local CLI 1.0.129 handshake and tool inventory checks used no model calls. Authenticated subscription inference remains unverified.

With a configured account and `GX_MODEL` set, run `GX_LIVE_TEST=gateway go test -count=1 -v ./tests/live`. Substitute `chat`, `codex`, `copilot`, `anthropic`, `google` or `grok` as needed. The test sends two model requests using a synthetic tool and may incur charges.

- Add `GX_LIVE_ULTRAFAST=1` for a supported Gateway `openai/` model to require confirmation on both responses.
- Add `GX_LIVE_USAGE=1` for Gateway, Codex or Grok to check that today's usage report is ready and has a fetch timestamp. This follows normal cache behavior and may request account data. It does not compare totals with invoices.

On 2026-12-05 the user ran the Linux gx binary in WSL with the Codex provider, model `gpt-6-astra`, and ask mode. The model requested `read_file` for `go.mod`, gx displayed the resolved path and waited for approval, and the model returned the correct module name, `gx`, after the read. This manually verifies an authenticated subscription turn.

On the same day the user ran `./dist/gx -provider chat -mode ask` in WSL. The endpoint answered a greeting, then requested `read_file` for `go.mod`. After the user approved the displayed path, the model correctly identified the module as `gx` from the tool result.

## Local release checks

Once a stable release is public, run `python3 tests/platform/release.py --published` on each target host with Go installed. It installs through the real download path, upgrades a separate 0.0.0 build, compares the binaries and checks a second upgrade reports `up_to_date`. Both copies and the profile live in a temporary directory. This opt-in test needs network access and executes the published binary.

To check local packages, run the following from the project root in Bash.

```bash
export GX_RELEASE_DIR=dist/packages
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    GOOS=$os GOARCH=$arch bash scripts/package-release.sh || exit 1
  done
done
python3 tests/platform/release.py "$GX_RELEASE_DIR" {linux,darwin,windows}-{amd64,arm64}
GX_TEST_RELEASE_DIR="$PWD/dist/packages" go test -count=1 -run "^TestPackagedUpgrade$" ./internal/upgrade
```

The package upgrade test serves the real archive and checksum through an in-process HTTP transport. It checks the installed bytes and repeats the upgrade to verify that it leaves the binary alone. The verifier checks each checksum, archive contents and executable CPU header. For the current host it also installs twice into a temporary directory containing spaces, runs `gx --version` and checks that a corrupted download leaves the installed executable intact. The file replacement test runs a copy of the test binary while replacing its on-disk path.

The Linux amd64 run checked the real archive with the updater, all six package formats, a tagged version fixture, development metadata and two byte-identical GNU tar builds. It used temporary Go module replacements for locally cached pty and shell parser sources. Windows amd64 and arm64 replacement tests were cross-compiled. [Native Windows CI](https://github.com/skanga/gx/actions/runs/50470275833/job/155729536828) subsequently passed the PowerShell installer, Go suite, running executable replacement and console tests. The Linux Node jobs passed on amd64 and arm64. [Native macOS arm64 CI](https://github.com/skanga/gx/actions/runs/50762205371/job/156644114547) passed installation, reinstallation, rejection of a corrupted archive and the full terminal workflow. That workflow covers switching between two instances during resume, interrupting long history replay and pasting text and images through a simulated clipboard helper. The job skipped `TestPackagedUpgrade`. The native workflow now sets `GX_TEST_RELEASE_DIR` to the archive directory for that test. Published downloads remain unverified.

The full Go suite and vet passed. The race-instrumented suite passed, including an instrumented child executable in the terminal test. The opt-in live test reported SKIP. A cgo-free build produced a static Linux amd64 ELF executable. Cross-builds succeeded for Linux arm64, Darwin amd64 and arm64, and Windows amd64 and arm64. The hosted Windows results appear above. This checkout has a masked Git metadata directory, so local CLI builds used `GOFLAGS=-buildvcs=false` to omit VCS stamping.

## Startup measurements

Twenty warm runs per executable on the same Linux amd64 WSL2 host, after one discarded warm-up. The Go binary used `CGO_ENABLED=0`, `-trimpath` and stripped debug symbols. The pinned fx binary used Zig 0.17.1 ReleaseSafe. Each prompt measurement used a pseudoterminal with a synthetic fx key and an isolated profile. The pseudoterminal does not respond to fx's terminal capability probes, so its first-render timing includes any resulting wait.

| Executable | Median help | Mean help | Median time to first prompt | Median RSS at prompt | Executable size |
| --- | ---: | ---: | ---: | ---: | ---: |
| gx | 1.88 ms | 1.90 ms | 3.06 ms | 5.75 MiB | 7,176,354 bytes |
| fx | 1.19 ms | 1.20 ms | 308.53 ms | 17.88 MiB | 17,497,128 bytes |

The 2 ms target is within reach for gx help on this host. Keep it as a measurement target pending repeated results on a stable CI runner. Reproduce with `python3 benchmarks/startup.py /path/to/gx /path/to/fx` on Linux.

## Subagents and multi-agent workflows

Run `go test -race -count=1 ./internal/agent ./internal/session ./internal/terminal` to check concurrent delegation, nested replies, approvals, interruption, agent selection and recovery. The selected sibling scenario in `tests/integration/workflow.py` holds one child's shell open while another answers, then checks that each model request uses its own conversation.

`TestResumeOverlappingFXChildren` forks an fx journal and separately resumes it, removes the fixture's original journals, and reopens the saved gx family. It checks child IDs and pending report senders when two reviewers share a name and a third already owns the first available suffix. Original journal inspection follows fx name lookup. In writable copies, the most recent spawn or finish keeps the original name, including a closed binding. Older live conversations receive available suffixes starting at `-2`, in creation order.

`TestChildOutputBudget` checks UTF-8 boundaries, binary output and truncation notices against the byte budget shared by live and restored reports.

## Web retrieval

Run `go test -race -count=1 ./internal/webfetch/... ./internal/terminal ./internal/provider/... ./internal/gateway ./internal/agent ./internal/session ./internal/workspace ./internal/acp`. The fetch tests exercise URL validation, redirects, content conversion, caching, artifacts and transport failures.

The terminal fixtures in `web_search_test.go` cover the search rows from fx's `tool_group_projection.zig`. Repeated searches share a row and count toward the header total. When the header cannot show a shared site, each query keeps its site on the row. Resize tests check that widening restores the original words and that subsequent calls leave earlier entries unchanged.

In `tests/integration/workflow.py`, `check_running_search_group` and `check_search_rows` exercise live output, resume and the full transcript. The scripted Gateway and editor checks cover preliminary and final results, saved result handles, mixed search and fetch turns, and redaction. `check_dns_cancellation` interrupts a blocked lookup in the CLI and editor and checks the timeout trace. These fixtures use controlled responses and require no live provider credentials.
