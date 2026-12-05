# gx

gx is an interactive Go coding agent. Start it in a project, describe a change, and follow the tool calls and diffs in your terminal. Press Ctrl-C to stop a turn. Restart with `gx -resume` to pick up the conversation and review earlier edits.

## Install

Build from the gx project root with Go 1.23 or later. The build produces one executable with no runtime dependencies. Shell tools use the programs installed on your machine.

```sh
CGO_ENABLED=0 go build -trimpath -o gx ./cmd/gx
mkdir -p ~/.local/bin
install -m 755 gx ~/.local/bin/gx
```

On Windows, use PowerShell:

```powershell
$env:CGO_ENABLED = "0"
go build -trimpath -o gx.exe ./cmd/gx
```

For a packaged build, extract the executable from the archive for your OS and CPU and place it on your PATH. The CI workflow builds Linux, macOS, and Windows archives for amd64 and arm64. See the [verification record](docs/verification.md) for the platforms exercised.

## Connect a model

For a local OpenAI-compatible server, supply its API base URL and the name of a model it serves. For example, with a tool-capable model installed in Ollama:

```sh
gx -base-url http://localhost:11434/v1 -model "your-installed-model"
```

Replace the placeholder with your model name. The endpoint must support streaming Chat Completions and function tools. For an authenticated endpoint set `GX_API_KEY` in the environment. The default base URL is `https://api.openai.com/v1`. The chat connection also accepts `OPENAI_API_KEY`.

For a Codex subscription, run `gx login`, open the displayed URL, and complete sign-in. Then launch:

```sh
gx -provider codex -model "your-Codex-model"
```

Use a model available to your subscription. `gx logout` removes the saved login. Set `GX_PROVIDER`, `GX_MODEL`, and optionally `GX_BASE_URL` to reuse connection settings between launches.

## Work on a repository

1. Start gx in the repository directory and enter a request such as “Find the failing test, fix the bug, then run the test again.”
2. Watch the file reads, commands, exit statuses, and edit diffs. Type `/diff` to see all recorded edits from this session. Shell activity is listed separately because shell commands can change files too.
3. Press Ctrl-C during a turn to return to the prompt. Use `/quit` to exit. From the same Git worktree run `gx -resume` to restore the last session, or use `/resume` inside gx to reopen an earlier session.
4. If gx reports an unknown outcome after a crash, inspect the workspace before approving another attempt. An interrupted command may already have made changes.

The default `auto` permission mode allows routine actions and asks a model to review other actions. A flagged action is held. If the reviewer is unavailable, gx asks you. Use `/mode ask` to review each action and see proposed file edits before execution. Use `/mode full-access` to explicitly allow all tool calls for the current process. Set a launch default with `-mode` or `GX_MODE`. [Permission rules](docs/permissions.md)

gx resolves tool paths from the Git worktree root, or the launch directory outside Git. It loads the root AGENTS.md and applicable nested instructions. Project sessions and Codex credentials live under the user configuration directory in `gx/`. Set `GX_HOME` to choose a separate profile. Files under that profile include conversation and tool history.

## Verify a build

```sh
go test ./...
go vet ./...
go test -race ./...
```

The POSIX terminal tests need Python 3 and Git. The terminal fixture starts with a failing Go test and an unrelated user edit. It checks tool execution, diff review, cancellation and resume with both supported provider protocols. Windows CI also runs `python tests/platform/windows_console.py`. To explicitly run an account-backed smoke test, configure the connection above and run `GX_LIVE_TEST=chat go test -count=1 -v ./tests/live` or `GX_LIVE_TEST=codex go test -count=1 -v ./tests/live` with `GX_MODEL` set.
