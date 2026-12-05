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

In the raw terminal composer, Ctrl+Left and Ctrl+Right move by word. Alt+Left/Right and Alt+B/F do the same. Alt+Backspace deletes backward by word. Alt+D, Alt+Delete, and Ctrl+Delete delete forward through the following separators. A selected `$skill` moves and deletes as one token. Ctrl+U cuts to the start of the draft, Ctrl+K cuts to the end of the current line (or joins the next line at the end), and Ctrl+W cuts the previous whitespace-delimited word. Ctrl+Y inserts the most recent cut at the cursor and preserves selected skills. Ctrl+_ undoes a text edit. Terminals that forward Super+Z and Super+Shift+Z support undo and redo with those keys.

In a local Linux or macOS terminal, Ctrl-V reads clipboard text with `xclip` or `pbpaste`. On macOS, Ctrl-V attaches a clipboard image when one is available. Use `/paste` to request only the image. Terminals with OSC 5522 paste events can offer text or a PNG directly. gx prefers text when both are available. Over SSH, Ctrl-V and `/paste` ask your terminal for a PNG using OSC 5522. If the terminal declines the request, gx keeps your draft. You can also paste a local image path or type it in a prompt, such as `inspect "screen shot.png", please`. gx captures pasted files immediately and typed paths when you send the prompt. Missing files stay as text. A pasted image appears at the cursor as `[Image 1]`. Backspace removes the entire image. Ctrl-U cuts the draft and Ctrl-Y restores it with its attachments.

Paste multiline code directly into the terminal, then press Enter to send it. gx preserves indentation and normalizes line endings. A paste longer than 1,000 Unicode code points appears as a numbered block. Arrow keys move across it, Ctrl-U and Ctrl-Y can cut and restore it, and Enter sends its full text. If a bracketed paste stops arriving for one second before its closing marker, gx discards the partial paste and keeps the draft you were editing.

Type `/` in the interactive composer to see available commands. Type part of a command name to narrow the list. Use the arrow keys to select a command, Tab to fill in its name, or Enter to use it. Choosing `/rename` or `/image` leaves room to type its argument. Escape dismisses the list. In an ordinary prompt, typing a partial command such as `explain /he` shows the suggested ending. Tab or Right Arrow inserts it into the message. Type a space after `/permissions` or `/mcp` to see accepted arguments. For example, `/mcp show ` lists configured servers, and `/mcp approve ` lists project servers.

In the interactive composer, type `@main` to find matching files and directories across the primary workspace and active additional directories. The picker highlights the matching characters and gives exact filenames and filename stems priority. To browse one directory, type an explicit file mention such as `@./docs/`, `@../`, or `@~/`. Use the arrows to select a match. Tab opens a folder or completes a filename. Enter completes either selection. Completing a path places the cursor after the following space, adding one if needed. The model receives the path as text.

Use `gx workspace add ../other-project` to include a second directory when you launch gx from the current directory. Run `gx workspace list` to check which directories are available, `gx workspace remove PATH` to remove one, or `gx workspace clear` to remove all of them. Each command accepts `--json`. In an interactive terminal, `/workspace` opens the directory picker. Use the arrow keys and Enter to put a command in the prompt, then edit or submit it. When typing a workspace command, press Tab to complete the action name. During a session, use `/workspace list`, `/workspace add PATH`, `/workspace remove PATH`, or `/workspace clear`. Changes apply to the next turn. Both interactive sessions and one-shot asks load the saved directories at startup. To include a directory for one run, use `gx --add-dir ../library` or `gx --add-dir ../library ask "Review the change"`. Repeat `--add-dir` for more directories. Add `--no-additional-dirs` to ignore saved directories for that run.

Use `gx config set max_tool_result_bytes 8192` to limit each tool result sent to the model. The default is 65,536 bytes and the minimum is 1,024. You can also set the value in project settings. Large results include a preview and a session-scoped handle. The model can call `read_tool_result` with the handle to read a byte range or search for a literal string in matching lines. gx keeps the tool’s original result in the session and applies the current limit when building a request, including after resume.

For shell commands, gx keeps the exit status and shows the beginning and end of long output so the model can see the failure at the bottom of a build log. The `full_output_handle` lets `read_tool_result` search lines or read an exact byte range from that observation. If a command emits more than 64 KiB between observations, gx streams the original bytes to a private replay file. A saved conversation can read that file after restart or from a fork that includes the tool result. With `--no-save`, gx removes its temporary replay files on exit. Byte ranges containing binary data are returned as labeled base64.

To cap model requests per turn, run `gx config set max_agent_steps 5`, set `max_agent_steps` in the project settings, or use `GX_MAX_AGENT_STEPS` for one launch. The environment overrides the profile, which overrides the project. The default is zero (unlimited). gx finishes the last permitted batch of tool calls and saves the results for a follow-up prompt.

Up and Down recall recent interactive input from the current repository across launches. Run `gx config set prompt_history.enabled false` to disable recall and history recording on the next launch. `gx config unset prompt_history.enabled` restores the default. Session transcripts are stored separately and remain available for resume.

With `gx` on your PATH, run `gx completion --help` for the Bash, Zsh and Fish setup commands. Tab completes gx commands, flags and fixed values such as provider names.

For a Codex subscription, run `gx login`, open the displayed URL, and complete sign-in. Then launch:

```sh
gx -provider codex -model "your-Codex-model"
```

Save a default connection with `gx provider chat` or `gx provider codex`. Inside a conversation, `/provider` or `/login` opens the provider picker. Use `/provider codex` or `/provider chat` to switch directly. The next turn sends the conversation history to the selected provider. gx selects the saved model if the catalog still lists it, otherwise it selects the first listed model. Codex starts sign-in if needed. Inspect the saved provider with `gx config get provider`. For one launch, `--provider` takes precedence over `GX_PROVIDER`, which takes precedence over the saved choice.

List the models available to your subscription with `gx -provider codex models`. Add `--json` after `models` to see the advertised reasoning levels and fast-mode support. For a Chat Completions server, use `gx -base-url <url> models` to query its model list. `gx logout` removes the saved login. Use `/model` during a conversation to choose from the connected provider’s catalog. The picker shows speed capabilities and prompts for reasoning effort and speed when the model offers them. Enter or Right accepts the highlighted choice, Left returns to the preceding stage, and Ctrl-C cancels the pending selection. You can also type `/model <id-or-query>` to switch directly, or `/model <id> <effort> [normal|fast]` to set the options together. If no catalog entry matches a name, gx uses it as typed. The selection becomes the default for fresh interactive and one-shot sessions on that provider connection. A resumed session uses its own saved model when available. A launch model supplied with `-model` or `GX_MODEL` takes precedence for that run. Set `GX_PROVIDER`, `GX_MODEL`, and optionally `GX_BASE_URL` to reuse connection settings between launches.

In the terminal, use `/rename Release checklist` to name the current session and `/new` to start a fresh conversation in the same repository. Use `/fork` to choose an earlier prompt with the arrow keys and Enter. gx copies the preceding conversation and puts the selected prompt in the composer for editing. Both sessions share the same working tree. From the shell, `gx session fork <id>` copies the conversation through its last finished turn, including an interrupted turn. The fork starts in the source conversation’s current workspace.

When the model catalog supplies a context window, gx automatically summarizes earlier turns once the estimated request reaches 80% of usable input capacity. Set the threshold with `gx config set auto_compact_percent 60` or override it for a launch with `GX_AUTO_COMPACT_PERCENT` (10–80). Use `/compact` to summarize older work manually, including with models whose window is unknown. gx keeps recent turns in context and saves the full transcript. If the provider rejects an oversized request, gx can summarize completed tool exchanges within the current turn and retry the request once. Each later checkpoint folds the preceding one into its summary. Numbered rules, status updates and open items carry forward verbatim until another entry replaces them. Earlier facts and decisions remain readable in the saved checkpoint. Turn and tool notes describe what ran and what it showed. If the summary omits a completed turn’s tool work or the earlier checkpoint summary, gx asks once for the missing material. The first summary survives a failed follow-up. gx marks unsupported details and flags a note that reports success for a failed command. After resume, `read_tool_result` can open an earlier checkpoint by ID (such as `L1`), a compacted turn (`M1`), or a tool call with its original arguments and output (`T1`). To find a record by text, the model can call `read_tool_result` with `{"search":["failing test","retry"]}`. Results show the five best matches and the IDs to open for more context.

Use `gx sessions` to find a saved conversation in the current repository. Use `gx sessions --live` to see open sessions, their models, and whether they are working or idle. Add `--all` to include other repositories. For saved sessions, `gx sessions --json --limit 10` returns a page and its continuation cursor. Read the last five finished turns with `gx session <id> --tail 5`, even while the session is open. Each turn lists its file operations. Add `--json` to see whether a read fit in the model’s output budget and whether a later edit or write in that turn made it stale. Use `gx session last --json` for the latest workspace summary. Resume a listed conversation with `gx -r <id>` from its repository.

In the raw terminal, press Ctrl+P to choose a model while composing. Escape or a second Ctrl+P returns to the draft. Choosing a model also restores the draft at its original cursor position.

Set the default reasoning effort for new sessions with `gx config set effort high`. A workspace entry in the profile’s `settings.json` overrides that default. Use `gx config get effort --show-origin` to inspect it, or `gx config unset effort` to remove the global preference. Use `--effort high` with an interactive launch or `gx ask` to request a reasoning level supported by your model. With Codex, `/effort` opens a searchable menu of the current model’s advertised levels. Ctrl-T cycles through them. Chat Completions catalogs supply model IDs only, so `/effort` shows the current setting there. On either provider, use `/effort low` to select a level or `/effort default` to restore the provider default when the model offers levels. Saved conversations remember their setting on resume. When a Codex model offers fewer levels, gx uses the nearest supported level at or below your preference, or the lowest available if all are higher. If the catalog is unavailable or offers no comparable level, gx lets the provider choose. Switching back restores the original preference.

On a wide terminal the prompt shows the active model, the selected reasoning effort, and a ⚡︎ marker for an inherently fast model or fast mode selected for that model.

Use `/fast on` to request priority service on a Codex model that advertises fast mode. `/fast` toggles the setting and `/fast off` clears it. The session remembers the choice. When the active model differs from a launch-only model supplied with `--model` or `GX_MODEL`, or neither was supplied, `/fast` also saves the profile default. Set a profile default for sessions without a saved choice with `gx config set fast_mode true`. Use `--fast` or `--no-fast` to override it for one interactive launch or `gx ask` invocation.

## Work on a repository

1. Start gx in the repository directory. Enter a request at the prompt or launch it with one, for example `gx "Fix the failing test and rerun it"`. Use `gx -c "Show me the diff"` to send a follow-up to the last session you worked in interactively in this workspace. One-shot asks and browsing saved sessions leave that choice intact. When you move a conversation to a different workspace, its last interactive turn counts there. In the original workspace, `gx -c` picks the most recent interactive conversation still there. Use `gx --resume last` to open the session with the most recent activity, including one-shot asks. Opening or renaming an existing conversation preserves its place in the list.
2. Watch the file reads, commands, exit statuses, and edit diffs. Type `/diff` to see all recorded edits from this session. Shell activity is listed separately because shell commands can change files too.
3. While gx is working, type an update and press Enter to steer the current turn. gx sends the update after the current tool batch. If a shell command is still running after one second of waiting, a pending update ends the wait and the command continues in the background. Press Up in an empty composer to edit a waiting update. You can attach an image with `/image`. Press Ctrl-C during a turn with an empty draft to interrupt it. Press Ctrl-C twice within three seconds to exit. If a reply was streaming, gx saves the text you saw. Resume the session or run `gx session <id> --tail 1` to read the interrupted turn. On Unix, closing the terminal or sending the interactive process SIGHUP, SIGTERM, or SIGINT leaves an in-flight model request open. Resuming the session retries that request automatically. After a process crash, gx resumes the unfinished turn from its saved messages and tool results. After three crashes in the same turn it waits for a new message. Use `/quit` to exit. From the same Git worktree run `gx -resume` to restore the last session, or use `gx -r`, `gx --resume`, or `/resume` inside gx to pick an earlier session. Type part of its title, preview, or ID to filter the list. Press Tab to search all workspaces. Resuming a conversation here keeps its transcript and runs subsequent tools in the current workspace. Press Enter to resume or Esc to cancel.
4. If gx reports an unknown outcome after a crash, inspect the workspace before approving another attempt. An interrupted command may already have made changes.

The default `auto` permission mode allows routine actions and asks a model to review other actions. A flagged action is held. If the reviewer is unavailable, gx asks you. Use `/mode ask` to review each action and see proposed file edits before execution. Use `/mode full-access` to explicitly allow all tool calls for the current process. Use `gx permissions --json` to inspect the configured mode. Save a default with `/permissions ask`, `/permissions auto` or `/permissions full-access`. A launch flag or `GX_MODE` overrides that default. [Permission rules](docs/permissions.md)

gx resolves tool paths from the Git worktree root, or the launch directory outside Git. It loads the root AGENTS.md and applicable nested instructions by default. Instruction files have a 64 KiB limit each and a 128 KiB combined limit. Use repeatable launch options such as `--context-limit project_instruction_file_bytes=8192` and `--context-limit project_instructions_total_bytes=32768`. A limit of `off` permits up to 64 MiB. When the combined limit is reached, gx gives the closest applicable instruction file first priority and identifies omissions in the model request. Set `{"context": false}` in the launch directory’s `.gx.json` to skip loading them. gx also reads `.fx.json` when `.gx.json` is absent. An explicit `gx config set context true` or `false` overrides the project value across workspaces. Use `gx config get context --show-origin` to inspect the effective value and `gx config unset context` to restore the project default. Project sessions and Codex credentials live under the user configuration directory in `gx/`. Set `GX_HOME` to choose a separate profile. Files under that profile include conversation and tool history.

Install a local skill or pack with `/skills add /path/to/pack`. Use `--skill NAME` to select by skill name or directory name. To install from Git, use a repository URL, GitHub shorthand such as `/skills add owner/repo@skill`, or a `skills.sh/owner/repo/skill` link. gx shallow-clones the repository into a temporary directory and removes the checkout after installation. Ctrl-C cancels a running clone. The built-in `install_skill`, available through `toolbox run` by default, performs the same operation under the session’s permission mode. gx also recognizes `npx skills add` and `bunx skills add` in tool requests and routes them to its installer. gx copies each selected directory into the profile’s `skills/` directory, including its supporting files. Reinstalling replaces that directory. In the raw terminal composer, type `$name` to search skills inline. Tab or Right Arrow accepts the suggested name ending. Use Up or Down and Enter to choose a specific catalog entry, including when several skills share a name. Escape dismisses suggestions. Use `/skills` to search by name, path, or description. Enter inserts the selected skill in the draft and preserves its exact location when names repeat. Use `/skills path` to find managed storage, `/skills show NAME` to focus a catalog entry, `/skills create NAME` to write a template, and `/skills remove NAME` to remove a managed copy. The model receives the installed names and can request the instructions or an asset with `toolbox open`.

Workspace and user skill directories may contain symlinks. gx lists a linked skill once and resolves supporting files from its directory. To allow a link into a separate skill store, add `"skill_symlink_authorities": ["/absolute/path/to/store"]` to the profile’s `settings.json`. A per-workspace array in that file replaces the global array. For one launch, `GX_SKILL_SYMLINK_AUTHORITIES` accepts additional directories separated by the platform’s path-list separator. The managed profile skills directory and supporting resources require ordinary files and directories.

Invoke a discovered skill with `$skill-name`, a leading `/skill-name`, or a request such as “use the release notes skill.” gx attaches the complete SKILL.md to that user turn and saves the text for resume. Multiple names load in request order. Duplicate names produce a list of locations to disambiguate. For one-shot use, quote the prompt so the shell preserves the dollar sign, for example `gx ask '$release-notes summarize these changes'`.

Use `--context-limit` with `skill_file_bytes` to cap each skill file (default 1 MiB) and `skill_chunk_bytes` to cap a named read (default 20 KiB). Setting an explicit chunk limit also caps whole-file requests. Use `skill_description_bytes` and `skill_catalog_bytes` to bound the skill metadata sent to the model. By default gx allows 200 characters per description and sizes the catalog from the cached model context window, falling back to 8,000 characters.

Run `gx config schema` for the editor schema for the profile’s `settings.json`, or `gx config schema --project` for the launch directory’s `.gx.json`. Each prints a JSON Schema document with a URL you can use as the file’s `$schema` value.

To keep limits across sessions, create `settings.json` in the gx profile directory. For example, this sets a global skill chunk size and a smaller instruction budget for one repository. Use the repository’s absolute path. A launch flag overrides the saved value for that key. Run `gx config get context_limits --show-origin` to inspect the saved limits, or add `--workspace` to see just the repository override.

```json
{
  "context_limits": {"skill_chunk_bytes": 8192},
  "workspaces": {
    "/home/me/project": {"context_limits": {"project_instruction_file_bytes": 4096}}
  }
}
```

Use `gx mcp add --project NAME -- COMMAND [ARGS...]` to register a stdio server for the current project. Omit `--project` to save it to the profile. Pass repeatable `--env KEY=VALUE` options before the command separator. Use `gx mcp remove NAME` to remove a server, adding `--project` or `--global` when the name exists in both files. The interactive `/mcp add` and `/mcp remove` commands accept the same arguments. HTTP definitions can be saved with `gx mcp add NAME URL`, including repeatable `--header KEY=VALUE` options. For a token supplied by the environment, set `bearer_token_env` to the variable name in the server definition. Interactive MCP OAuth sign-in is pending.

Run `gx status --json` to see which model, provider, permission mode and step limit a new session would use from the current directory. The report includes MCP configuration issues and reads local credentials without contacting a provider or starting an MCP server. Inside a conversation, `/status` also shows its session ID, save state and turn count.

Use `gx doctor` to diagnose startup, credential, repository, session and MCP problems. It connects to approved MCP servers to check tool discovery. Add `--deep` to read saved transcripts in the workspace and verify available turn checksums. Doctor also lists folders under `$GX_HOME/terminal` and `$GX_HOME/session-files` that are at least 24 hours old and have no corresponding session. Run `gx doctor --fix` to remove them. Add `--json` for a report with a result and suggested fix for each problem. Warnings alone exit successfully. A failed check exits with code 1.

Use `gx mcp list` or `/mcp list` to inspect the profile’s `mcp.json` and the launch directory’s `.mcp.json`. Add `--json` for machine-readable status. Use `gx mcp approve NAME` or `gx mcp reject NAME` to save a decision for that project. Listing servers and managing approvals do not start a server. Use `gx mcp show NAME [--json]` or `/mcp show NAME` to connect to a configured stdio or HTTP server and inspect its protocol version and tools. During an agent turn, the model can search either transport by server name, open a matching tool’s argument schema, and run it through `toolbox`. gx checks the underlying MCP tool against the active permission mode and reuses the connection across prompts and `/mcp show` in the same conversation. gx checks the configuration and project approval at each prompt. Changing or removing a server closes its old connection, as does switching or ending the conversation. When a server reports a tool-list change or its catalog expires, gx refreshes the list before the next lookup or call. If the refresh removes a tool while its approval prompt is open, gx reports the removal and leaves the call unsent.

To put a built-in behind toolbox for one launch, use `gx --tool-placement read_file=toolbox`. The model can find it with `toolbox search`, inspect its arguments with `toolbox open`, and execute it with `toolbox run`. The underlying tool keeps its usual permission checks. Save the choice for the current repository with `gx config set tool_placement.read_file toolbox --workspace`. Use `gx config unset tool_placement.read_file --workspace` to restore the inherited placement.

Use `/skills` to list available skills. To share a skill across repositories, put its `SKILL.md` in `skills/<name>/` inside the gx profile. gx also reads the user skill directories for Codex, Claude, OpenCode, Claw, and `~/.agents/skills`. The list shows each skill’s path so you can select a particular copy when names overlap. The model receives a scoped location for each listed copy. It can search skill names and descriptions with `toolbox search`, then pass a matching location to `toolbox open` to load the instructions or add a relative `resource` path to read a supporting file. In ask mode, gx shows the target file for approval.

## Run one request from a script

```sh
gx ask --json "Read go.mod and report its module name"
printf '%s' 'Summarize the current changes' | gx ask --no-save
```

Attach PNG, JPEG, GIF, or WebP files with repeated `--image PATH` flags. In the interactive terminal, use `/image PATH` before sending your message. Use `/images` to inspect pending attachments and `/images clear` to remove them. The agent can also call `read_file` to inspect a supported image, including a saved session copy. When an outgoing request exceeds 30 MiB or 100 images, gx leaves older images out first and includes retrieval instructions where a saved copy exists. If the provider rejects the body size, gx retries with fewer images and remembers the lower limit for that model during the run. In saved sessions, image tool results include a handle. The agent can use `read_tool_result` to load those pixels again after compaction or resume. Saved sessions retain the submitted image bytes. On each model request, gx identifies the session’s copy by image number and absolute path, including after you move the original file or resume the session.

Supply the prompt as arguments or pipe up to 8 MiB of UTF-8 text into `gx ask`. Piped input is trimmed of surrounding spaces, tabs and line endings. Options may appear between prompt words. Use `--` before literal text that starts with a dash.

Shell commands return any new output and a session ID when they exceed the requested wait (30 seconds by default). Set `yield_time_ms` to zero to return immediately. The model can use `interact` to collect more output and `stop` to terminate a command. If you interrupt the same turn with Ctrl-C, gx stops commands it moved to the background to deliver your update. Commands explicitly started with a zero wait can continue across turns in the same conversation. Switching conversations or quitting gx stops them. When you resume, gx identifies interactive terminals that ended with the previous session owner. A new shell run opens a fresh terminal.

For a running captured command, gx reports how long it has run and how long it has been quiet. After two minutes without output, the next result includes a notice. On Linux and macOS, the notice can identify CPU or disk-write activity in the command’s process tree. New output resets the quiet time. A quiet command continues until it exits, reaches its deadline, or is stopped.

On Linux, macOS, and supported BSD systems, a command can request a pseudoterminal with `tty: true`. To answer a prompt, the model sends `interact` with the session ID and `chars`, including a newline to submit a line. In ask mode you can review and decline the input before it reaches the program.

A shell tool call can set `timeout_ms` to a positive integer. If the session also sets a shell deadline, the earlier deadline applies.

The model, provider and permission settings are the same as in the terminal. On a terminal, `gx ask` shows the model and compact tool rows alongside streamed Markdown, including syntax-highlighted code fences and tables sized to the terminal. For light backgrounds, set `GX_THEME=light` to use the light syntax palette. Redirecting stdout sends assistant text to the pipe and tool progress to stderr. Use `--stream-events` for JSON Lines, `--resume last` to continue a saved session, or `--no-save` to keep the request in memory. Ctrl-C during a one-shot request ends it with shell status 130. JSON and event-stream consumers can detect interruption by the exit status and absence of a final result. A saved request can be continued with `gx ask --resume last`. On Unix, if SIGHUP or SIGTERM closes a saved ask during a model request, open that session with `gx --resume <id>` to retry the request automatically. Plain asks prompt for approval when stdin is a terminal. For JSON, event streams, and quiet mode, enable those prompts with `--prompt-permissions`.

## Verify a build

```sh
go test ./...
go vet ./...
go test -race ./...
```

The POSIX terminal tests need Python 3 and Git. The terminal fixture starts with a failing Go test and an unrelated user edit. It checks tool execution, diff review, cancellation and resume with both supported provider protocols. Windows CI also runs `python tests/platform/windows_console.py`. To explicitly run an account-backed smoke test, configure the connection above and run `GX_LIVE_TEST=chat go test -count=1 -v ./tests/live` or `GX_LIVE_TEST=codex go test -count=1 -v ./tests/live` with `GX_MODEL` set.
