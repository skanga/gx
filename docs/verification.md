# Verification record

The reference is the local fx checkout at `f920bc0ea428`, built with Zig 0.17.1. Running its own `zig-out/bin/fx status --json` in a disposable Git repository with an empty profile reported that revision, permission mode `auto`, missing authentication and zero history. Its first terminal screen offered provider sign-in. Its version was 0.0.19. The disposable Go fixture initially reported `Add(2, 3) = -1, want 5`.

## Behavior covered by the port

The upstream paths below are relative to the fx checkout's tests/e2e directory. Go tests exercise gx through its own CLI, tool schemas and state format.

| Behavior | fx reference | gx coverage |
| --- | --- | --- |
| Rejected root and child requests, draft preservation, resume, parent feedback, and child recovery choices | tui-host-switch and tui-gateway-stream-lifecycle | The compiled terminal test `check_rejected_child` records Gateway requests and drives the roster, child screen, model picker, and Vercel device login. It changes an idle reviewer’s model while the parent request is in flight, restarts, and checks the next request and retry. A separate case starts the reviewer while its picker is open and verifies that its active model is preserved. The fixture also overflows a child request before and after compaction, restarts at the wait card, and retries from the child screen. It cancels an oversized root request with Escape. A child blocked by the content filter sends three automatic retries, restores its wait after restart, and sends the fifth request when the user presses Enter. |
| MCP discovery with a URL challenge | fx mcp show | Both compiled CLIs exit 0 when a fixture returns -32042 to tools/list. Both report ready, an empty tools array, and the same list-refusal diagnostic. tests/integration/workflow.py repeats the check for gx. |
| MCP image results | fx/src/core/images/image_data.zig and fx/src/core/tooling/tool_content.zig | The compiled terminal calls a tool returning a GIF, an embedded PNG, and audio. The fixture checks the actual image parts and bytes on Chat Completions and Codex Responses, repeats after restart, and verifies text-only replay. internal/mcp/tool_images_test.go checks limits, malformed data, and older inline results. |
| MCP structured results | fx/src/core/mcp/tool_result.zig | The compiled-terminal fixture runs a tool through toolbox and reopens the session. It checks both model requests for a single structured value, exact integer precision, and a distinct text note. internal/mcp/model_result_test.go covers annotated items, unchanged errors, and the byte-budget boundary. |
| Configured connection, streaming, failure, fragmented calls and cancellation | configured-providers, gateway-stream-lifecycle, tui-gateway-stream-lifecycle | internal/provider/stream_test.go and tests/integration/workflow.py |
| Subscription login, authorization callback, refresh and rejection | auth-refresh and fx/src/core/auth | internal/provider/auth_test.go, including concurrent refresh, cancelled login, and revoked grants. The terminal fixture `check_codex_signin_recovery` rejects the refreshed token, restarts gx during the wait, and checks that a manual retry with a different account leaves the request waiting. Saving a new token for the original account resumes it. `check_grok_signin_recovery` covers a rejected refresh grant and a second 401 with a rotated token, restarts gx, and verifies one successful resend. |
| File paths, editing, scope and approval | file-tool-paths, file-tool-permissions, tui-command-permissions, tui-decision-prompts | internal/workspace/workspace_test.go, internal/permissions/permissions_test.go and internal/agent/agent_test.go |
| Routine shell commands and reviewer availability | auto-mode-reliability, poisoned-repository | internal/workspace/workspace_test.go and internal/agent/agent_test.go. The supported command shapes are listed in [Tool permissions](permissions.md). |
| Composer controls, streaming interruption and resize | tui-keybindings, tui-resize, tui-interrupt-recovery | tests/integration/workflow.py drives the compiled Go CLI in a controlling terminal |
| Persistence and recovery | sessions, session-recovery, tui-resume, tui-program-resume | internal/session/session_test.go and tests/integration/workflow.py |
| Nested project instructions and repeated tool-call IDs | fx/src/core agent and workspace behavior | internal/agent/agent_test.go and internal/agent/call_ids_test.go |
| Full coding workflow | gx release acceptance scenario | tests/integration/workflow.py exercises both protocols and abrupt process death. tests/platform/windows_console.py exercises the native Windows console. |

The terminal fixture copies a one-line bug into a temporary Git repository, stages the original files, and makes an unrelated user edit. A scripted provider observes the tool results. The CLI runs the failing test, reads the source, edits it, reruns the test, and starts a command with an observable side effect. In the Codex Ctrl-C case, ask mode shows the proposed patch and waits for approval before changing the file. The harness interrupts the command, restarts gx, requests the cumulative diff and continues the conversation. The harness tests both Ctrl-C and abrupt process death with each provider protocol. After resume, it checks prior tool outputs, verifies that gx preserved the user's unrelated edit and did not rewrite the repaired file or repeat the shell side effect, and independently reruns the fixture test with caching disabled. After an abrupt exit, the terminal shows that the shell command's outcome is unknown.

## Environment and limits

A side-by-side terminal check on Linux used isolated repositories and profiles for the pinned fx executable and a fresh gx build. A pre-model hook recorded each request and held the first one long enough to press Ctrl-C. For both binaries, `session last --tail 1 --json` reported one interrupted turn containing the original prompt, with no assistant reply or completed tools. After restarting each binary with `--resume last`, the prompt appeared in the terminal and the hook count stayed at one. This comparison covers interruption before the first provider reply. The edit, test rerun and diff checks above run against gx.

With a saved shell call and no execution marker or result, both terminals showed a warning on the original turn that the process stopped before the turn finished. With a recorded cancellation of `sleep 123`, fx showed the cancelled command followed by its cancellation notice. The gx terminal regression covers both outcomes, checks the interrupted command’s side effect and checks the caution sent to the resumed model. For a foreground command that writes output before Ctrl-C, a fresh gx process can use the saved handle to read the exact captured bytes. The terminal tests exercise short binary output, output larger than the inline preview, and a replay file that cannot be created. With an outstanding `tool_running` marker, both terminals identified a shell command, a pending question, and a file read before the interrupted-turn warning. When a later `tool_call` record superseded the running marker without a result, both showed the turn warning alone.

With a prompt saved before the first model reply, both terminals showed the stopped-turn warning before announcing the resumed request. The gx terminal test kills the process while the provider holds that request, resumes it, and sends a follow-up. The recorded provider requests contain the original prompt and one recovery note. The note stays hidden in the terminal. Both binaries offered `/resume` on a fresh launch with the same open fx journal. The test checks that showing the hint leaves the saved session untouched, selecting it in the picker resumes the request, and opening another terminal while the owner is working suppresses the hint.

The saved Gateway login fixture rejects a model request before its token expires. It checks a successful forced refresh, a refused refresh followed by terminal restart, and a replacement login saved with another team while the request waits.

The repeated-rejection fixture sends parent feedback after each of two child waits, restarts with the second message queued, and verifies that only the user releases that request. The provider receives both messages in order.

The Gemini daily-limit fixture checks both credential routes. It reopens a plan session at its recovery prompt, enters a key with the original draft preserved, and verifies that the key route offers the model picker. It also changes a waiting child’s model. All Gemini requests use a local HTTP fixture.

The Gateway credit-recovery fixture returns HTTP 402, 403, and 429. It checks that a closed terminal reopens the credit prompt before sending, a retry sends once, cancellation survives a restart, and changing models restores the original prompt for explicit submission. A second fixture exhausts a subagent’s credits while the parent has an unsent draft. It dismisses the child’s model picker, checks the request count, then selects another GPT model, chooses High reasoning and Fast, and checks both agents’ outgoing requests. After restarting gx it reopens the child, selects Low and Ultrafast, and checks the reasoning update and the OpenAI service tier in the resend. With two children waiting, the terminal fixture checks that each has its own blocked status record, that answering either prompt retries the matching child once, and that both records clear before the parent submits its draft. A third child sends a credit-wait notice to the parent. The parent checks its status, stops it, and sees it return to idle.

The child model-switch fixture refuses each part of a compound choice and checks the hook order and child session ID. With two children waiting, it cancels a held hook from the parent composer and verifies that the original child receives the next answer. It confirms a close while the child’s model-switch hook and the parent’s pre-tool hook are both running. Once the parent can process the close, the child’s hook exits. A held post-switch hook lets the child resend immediately and supplies context to its next turn.

The development host is Linux amd64 under WSL2 with Go 1.26.1. The sandbox prohibits listening on loopback TCP ports. On unrestricted hosts the POSIX terminal test runs an ordinary production build against a local HTTP server. Here it uses a Go build overlay that changes only the HTTP client's dial function to connect the child to its fixture through inherited pipes. HTTP framing, streaming protocols, terminal input, process cancellation and disk persistence run end to end. The distributed executable uses the production network transport.

The hosted CI workflow runs vet and native tests on Linux, macOS and Windows. It includes a separate Linux race job and six cgo-free build targets. Cross-compilation does not exercise the target operating system's terminal and process APIs. Only Linux amd64 has been run locally. Account-backed tests are opt-in and exercise real tool calling through tests/live/provider_test.go. No live credentials were configured for this verification run.

## Live provider checks

On 2026-12-05 the user ran the Linux gx binary in WSL with the Codex provider, model `gpt-6-astra`, and ask mode. The model requested `read_file` for `go.mod`, gx displayed the resolved path and waited for approval, and the model returned the correct module name, `gx`, after the read. This manually verifies an authenticated subscription turn.

On the same day the user ran `./dist/gx -provider chat -mode ask` in WSL. The endpoint answered a greeting, then requested `read_file` for `go.mod`. After the user approved the displayed path, the model correctly identified the module as `gx` from the tool result.

## Local release checks

The full Go suite and vet passed. The race-instrumented suite passed, including an instrumented child executable in the terminal test. The opt-in live test reported SKIP. A cgo-free build produced a static Linux amd64 ELF executable. Cross-builds succeeded for Linux arm64, Darwin amd64 and arm64, and Windows amd64 and arm64. Native macOS and Windows runs await CI. This checkout has a masked Git metadata directory, so local CLI builds used `GOFLAGS=-buildvcs=false` to omit VCS stamping.

## Startup measurements

Twenty warm runs per executable on the same Linux amd64 WSL2 host, after one discarded warm-up. The Go binary used `CGO_ENABLED=0`, `-trimpath` and stripped debug symbols. The pinned fx binary used Zig 0.17.1 ReleaseSafe. Each prompt measurement used a pseudoterminal with a synthetic fx key and an isolated profile. The pseudoterminal does not respond to fx's terminal capability probes, so its first-render timing includes any resulting wait.

| Executable | Median help | Mean help | Median time to first prompt | Median RSS at prompt | Executable size |
| --- | ---: | ---: | ---: | ---: | ---: |
| gx | 1.88 ms | 1.90 ms | 3.06 ms | 5.75 MiB | 7,176,354 bytes |
| fx | 1.19 ms | 1.20 ms | 308.53 ms | 17.88 MiB | 17,497,128 bytes |

The 2 ms target is within reach for gx help on this host. Keep it as a measurement target pending repeated results on a stable CI runner. Reproduce with `python3 benchmarks/startup.py /path/to/gx /path/to/fx` on Linux.
