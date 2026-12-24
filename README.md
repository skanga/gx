# gx

gx is an interactive Go coding agent. Start it in a project, describe a change, and follow the tool calls and diffs in your terminal. Press Ctrl-C to stop a turn. Restart with `gx -c` to continue your last interactive conversation in the workspace, or `gx -r` to choose a saved session.

Interactive sessions require a terminal on both standard input and standard output with at least five rows. Use `gx ask` for a single piped request. To drive the line-oriented session through pipes, set `GX_LINE_MODE=1`. This opt-in applies only when input or output is redirected.

## Install

gx supports Linux, macOS and Windows on amd64 and arm64. In WSL, use the Linux installer. Both installers select the native archive, check its SHA-256 file, and install only the executable. They leave your shell settings unchanged.

### Install from a local package

From the project root, put the archive and its matching `.sha256` file together in `dist/packages`. To build them locally with Go and Bash, run `GX_RELEASE_DIR=dist/packages bash scripts/package-release.sh`.

On Linux and macOS, install to `~/.local/bin` with

```bash
GX_RELEASE_DIR=dist/packages bash scripts/install.sh
~/.local/bin/gx --version
```

On Windows, close gx first. Run the following in PowerShell with the Windows system `tar.exe` available.

```powershell
$env:GX_RELEASE_DIR = "dist\packages"
.\scripts\install.ps1
& "$env:LOCALAPPDATA\Programs\gx\gx.exe" --version
```

Set `GX_INSTALL_DIR` to an absolute directory to choose another location. Add that directory to your PATH to run `gx` from any project. When a stable [GitHub release](https://github.com/skanga/gx/releases) contains the matching archive and checksum, omit `GX_RELEASE_DIR` to fetch both automatically. Use packages from a trusted source. The checksum detects corruption and does not authenticate the publisher.

### Build from source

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

The CI workflow builds Linux, macOS, and Windows archives for amd64 and arm64. See the [verification record](docs/verification.md) for the platforms exercised.

### Updates

Use `gx upgrade` (or `gx update`) to install a published gx release. `--channel stable` and `--channel dev` save your preference in the user profile. `gx status --json` shows both the selected channel and the running build’s channel.

Interactive sessions started from a versioned gx build check the selected channel after ten seconds and then every thirty minutes. When a verified update is installed, the composer shows its version. On macOS and Linux, gx relaunches after two seconds of inactivity when all open sessions are idle. Saved conversations reopen in order with the same session selected. A draft, open picker, or running job in any session defers the reload. Press Ctrl+G during a turn to reload after the current tool batch finishes. gx saves the results and continues the turn in the updated binary. A running subagent can finish its current tool batch and continue after reload. Its parent receives the final report, including when it was waiting for the child at restart. A second Ctrl+G cancels a waiting reload and continues in the current binary. To disable these checks, run `gx config set auto_upgrade false` or set `GX_AUTO_UPGRADE=0` for one launch.

The **Verify gx** workflow checks the complete set of six archives and their checksums. For local verification, run `python3 tests/platform/release.py --bundle dist/packages` with exactly the six archives and six checksum files in that directory.

Release maintainers can run `bash scripts/package-release.sh` from the repository root for each supported `GOOS` and `GOARCH`. Set `GX_RELEASE_VERSION` and `GX_RELEASE_REVISION` to embed the release version and commit. CI takes both values from a version tag such as `v1.2.3` and its commit. Set `GX_RELEASE_DIR` to choose the output directory. Attach the resulting archives and checksum files to the matching stable version tag in GitHub Releases and mark it latest. For a development build, also set `GX_RELEASE_CHANNEL=dev` and `GX_RELEASE_NUMBER` to a positive, increasing build number. Attach its archives and checksums to a prerelease tagged `dev-<revision>`, then attach the generated `latest.json` to the prerelease tagged `dev`.

## Connect a model

To keep settings and sessions in a separate profile, set `GX_HOME` to an absolute directory such as `"$HOME/.gx-work"`. gx reserves the filesystem root and your home directory. It creates the profile on first use. Use real directories for the profile and its immediate parent when saving or inspecting sessions.

The interactive terminal redraws the prompt in a single write and restores the cursor after each edit. Set `GX_SYNC_UPDATES=0` to disable synchronized terminal updates, or `GX_SYNC_UPDATES=1` to force them on. gx enables synchronized updates by default. On a terminal with `TERM=dumb`, use `gx ask` for a plain-text reply.

Set `GX_RECORD=/path/to/session.fxtape` to capture the interactive terminal, or `GX_DEBUG_RECORD=1` to create a private tape under `$GX_HOME/recordings/`. The tape includes visible terminal content and resizes across session switches. Clipboard read requests containing a terminal-issued password go directly to the terminal. `GX_RECORD_INPUT=1` also records raw keystrokes, including hidden input. Run `gx replay session.fxtape` to see its final screen. Add `--frames` to see each update, `--json` for frame metadata, or `--frames-dir DIR` to export per-frame grids and cursor positions. `--golden PATH` saves the final grid. The reader also accepts fx recordings.

When a resize settles, gx clears the previous screen and scrollback, then redraws the current session history and draft at the new width. Shell output from before gx started disappears from scrollback at that point. If the transcript viewer is open, gx restores the main screen when you close it. In tmux, gx asks the server to clear history only while the pane is in its normal mode, so a resize can leave copy mode or the tree chooser open.

Run `/trace` to save a diagnostic report. For failed model requests, look for `gateway_error` on the `network_call` and `failed_network_call` rows. It includes up to 200 bytes of the provider’s explanation when available. gx masks request credentials and HTTP URLs in this field. Provider messages can still include private information, so review the report before sharing it.

To investigate a prompt redraw, set `GX_TRACE_LOG=/path/to/trace.log` and `GX_TRACE_SCOPES=resize,frame_plan,frame_layout,frame_diff,frame_commit`. These scopes report viewport dimensions, footer layout, whether the prompt changed, and how many bytes the output writer accepted. Prompt and transcript text stay out of these records.

Set `GX_DEBUG_REVIEW_RECORD=1` to save permission reviewer requests and answers under `$GX_HOME/review-records/`. Each JSONL entry includes the exact request body and may contain private workspace content. Recording is off by default. To diagnose missing records, set `GX_TRACE_STDERR=1` and `GX_TRACE_SCOPES=review_record`. If a record cannot be saved, gx reports the call ID, attempt, and filesystem error and continues the review.

A fresh profile uses Vercel AI Gateway. Run `gx login` and choose Vercel, or set `AI_GATEWAY_API_KEY` to use it. Without a terminal, bare `gx login` selects Vercel directly. If no provider is selected, supplying an OpenAI-compatible base URL, `GX_API_KEY`, or `OPENAI_API_KEY` selects the chat connection for that launch.

For a local OpenAI-compatible server, supply its API base URL and the name of a model it serves. For example, with a tool-capable model installed in Ollama:

```sh
gx -base-url http://localhost:11434/v1 -model "your-installed-model"
```

Replace the placeholder with your model name. The endpoint must support streaming Chat Completions and function tools. For an authenticated endpoint set `GX_API_KEY` in the environment. The default base URL is `https://api.openai.com/v1`. The chat connection also accepts `OPENAI_API_KEY`.

In `/model`, Tab and Shift+Tab filter a mixed catalog by provider. The search text stays in place as you switch tabs. Up and Down cycle through the models that match.

In the raw terminal composer, Ctrl+Left and Ctrl+Right move by word. Alt+Left/Right and Alt+B/F do the same. Hold Shift with the arrow keys to select text, then type or paste to replace it. Alt+Up/Down moves between paragraphs separated by blank lines. Ctrl+Home/End or Command+Up/Down moves to the start or end of the draft. Hold Shift with either motion to extend the selection. Terminals that forward Command+A can select the whole draft. Alt+Backspace deletes backward by word. Alt+D, Alt+Delete, and Ctrl+Delete delete forward through the following separators. A selected `$skill` moves and deletes as one token. Ctrl+U or Command+Backspace cuts to the start of the current line. Ctrl+K or Command+Delete cuts to its end. At the corresponding line boundary, the shortcut removes the line break. Ctrl+W cuts the previous whitespace-delimited word. Ctrl+Y inserts the most recent cut at the cursor and preserves selected skills. Ctrl+_ undoes a text edit. Terminals that forward Super+Z and Super+Shift+Z support undo and redo with those keys.

In a local Linux or macOS terminal, Ctrl-V reads clipboard text with `xclip` or `pbpaste`. On macOS, Ctrl-V attaches a clipboard image when one is available. Use `/paste` to request only the image. Terminals with OSC 5522 paste events can offer text or a PNG directly. gx prefers text when both are available. Over SSH, Ctrl-V and `/paste` ask your terminal for a PNG using OSC 5522. If the terminal declines the request, gx keeps your draft. You can also paste a local image path or type it in a prompt, such as `inspect "screen shot.png", please`. gx captures pasted files immediately and typed paths when you send the prompt. Missing files stay as text. A pasted image appears at the cursor as `[Image 1]`. Backspace removes the entire image. Ctrl-Y restores cut text with its attachments.

Paste multiline code directly into the terminal, then press Enter to send it. gx preserves indentation and normalizes line endings. A paste longer than 1,000 Unicode code points appears as a numbered block. Arrow keys move across it, Ctrl-U and Ctrl-Y can cut and restore it, and Enter sends its full text. If a bracketed paste stops arriving for one second before its closing marker, gx discards the partial paste and keeps the draft you were editing.

Type `/` in the interactive composer to see available commands. Type part of a command name to narrow the list. Use the arrow keys to select a command, Tab to fill in its name, or Enter to use it. Choosing `/rename` or `/image` leaves room to type its argument. Escape dismisses the list. In an ordinary prompt, typing a partial command such as `explain /he` shows the suggested ending. Tab or Right Arrow inserts it into the message. Type a space after `/permissions` or `/mcp` to see accepted arguments. For example, `/mcp show ` lists configured servers, and `/mcp approve ` lists project servers.

In the interactive composer, type `@main` to find matching files and directories across the primary workspace and active additional directories. The picker highlights the matching characters and gives exact filenames and filename stems priority. To browse one directory, type an explicit file mention such as `@./docs/`, `@../`, or `@~/`. Use the arrows to select a match. Tab opens a folder or completes a filename. Enter completes either selection. Completing a path places the cursor after the following space, adding one if needed. The model receives the path as text.

Use `gx workspace add ../other-project` to include a second directory when you launch gx from the current directory. Run `gx workspace list` to check which directories are available, `gx workspace remove PATH` to remove one, or `gx workspace clear` to remove all of them. Each command accepts `--json`. In an interactive terminal, `/workspace` opens the directory picker. Use the arrow keys and Enter to put a command in the prompt, then edit or submit it. When typing a workspace command, press Tab to complete the action name. During a session, use `/workspace list`, `/workspace add PATH`, `/workspace remove PATH`, or `/workspace clear`. Changes apply to the next turn in every conversation in the same gx process, including new instances opened with `/launch`. Running turns keep their current directories. Removing a launch-only directory lasts until you start gx again with the same `--add-dir` flag. Relative paths and project instructions still come from the primary workspace. Both interactive sessions and one-shot asks load the saved directories at startup. To include a directory for one run, use `gx --add-dir ../library` or `gx --add-dir ../library ask "Review the change"`. Repeat `--add-dir` for more directories. Add `--no-additional-dirs` to ignore saved directories for that run.

Use `gx config set max_tool_result_bytes 8192` to limit each tool result sent to the model. The default is 65,536 bytes and the minimum is 1,024. You can also set the value in project settings. Large results include a preview and a session-scoped handle. The model can call `read_tool_result` with the handle to read a byte range or search for a literal string in matching lines. gx keeps the tool’s original result in the session and applies the current limit when building a request, including after resume.

For shell commands, gx keeps the exit status and shows the beginning and end of long output so the model can see the failure at the bottom of a build log. The `full_output_handle` lets `read_tool_result` search lines or read an exact byte range from that observation. If a command emits more than 64 KiB between observations, gx streams the original bytes to a private replay file. A saved conversation can read that file after restart or from a fork that includes the tool result. With `--no-save`, gx removes its temporary replay files on exit. Byte ranges containing binary data are returned as labeled base64.

To cap model requests per turn, run `gx config set max_agent_steps 5`, set `max_agent_steps` in the project settings, or use `GX_MAX_AGENT_STEPS` for one launch. The environment overrides the profile, which overrides the project. The default is zero (unlimited). gx finishes the last permitted batch of tool calls and saves the results for a follow-up prompt.

Up and Down recall the last 100 interactive inputs from the launch directory across sessions. Main and child agents share this history, including prompts and commands typed on a child screen. Each screen keeps its own unfinished draft. gx reads and writes the fx-compatible `history.jsonl` in its profile and can still recall older gx history saved for that directory. Run `gx config set prompt_history.enabled false` to disable recall and history recording on the next launch. `gx config unset prompt_history.enabled` restores the default. Session transcripts are stored separately and remain available for resume.

With `gx` on your PATH, run `gx completion --help` for the Bash, Zsh and Fish setup commands. Tab completes gx commands, flags and fixed values such as provider names.

Run `gx pr "context for reviewers"` to draft a pull request from the current Git worktree, or `gx issue "describe the problem"` to draft an issue. Both commands print the draft. To publish, place `--create` before the context. gx passes the final title and Markdown body to the GitHub CLI and prints the result.

On Gateway, `--provider-order openai,azure` sets a routing preference for the run. Add `--provider-strict` to limit routing to those providers. Save the same choices in `settings.json` with `"provider_order": ["openai", "azure"]` and `"provider_strict": true`. Project settings supply defaults. Profile settings override the project, and the profile’s entry for the current workspace overrides both. An empty list clears the inherited order. `GX_PROVIDER_ORDER` and `GX_PROVIDER_STRICT` override the files, and launch flags take precedence. Use `gx config get provider_order --show-origin` to inspect the active list.

For an eligible OpenAI model on Gateway, use `/ultrafast on` to request the paid Ultrafast tier. Check the current request with `/ultrafast status` or disable it with `/ultrafast off`. For a single launch, use `--ultrafast` or `--no-ultrafast`. The launch flags override `GX_ULTRAFAST` and saved preferences.

Open `/settings` to choose a model, adjust reasoning effort or fast mode, select a permission mode, and configure prompt history, Rex session names, or the status line. Use `/statusline workspace` to toggle the repository path and Git branch directly. To enable it before launch, run `gx config set status_line.workspace true`. Codex and Gateway name new sessions from the first prompt. Other provider connections can declare a `title_model`. Disable this with `gx config set session_titles false` to keep the prompt excerpt as the title. gx honors older workspace overrides for `session_titles`, `collapse_tool_calls`, and `slash_menu_categories`. Setting or unsetting one globally migrates that preference across workspaces and saves the original profile in `backups/settings.json.preference-migration.<setting>.json`. Message backgrounds and Rex session naming also honor workspace overrides until you save a global choice. For those changes, gx keeps up to five previous versions of the settings file under `backups/settings.json.backup.*`. If a settings edit encounters malformed JSON, gx leaves the file in place and keeps up to three distinct malformed copies under `backups/settings.json.corrupt.*`.

In the terminal, `/help` opens a searchable list of commands. Tab changes the category. Enter opens the selected command or puts it in the draft for arguments. Escape closes help.

Use `gx config set shortcuts.alt+m /model` to bind the model picker. To select a model, effort, and speed together, bind a preset such as `gx config set shortcuts.ctrl+2 '{"provider":"codex","model":"gpt-6-astra","effort":"high","fast_mode":false}'`. The preset requires the active provider and a model that advertises the requested options. Remove a binding with `gx config unset shortcuts.ctrl+2`.

Open `/usage` in the terminal to browse the current account. Completed periods appear while the remaining reports load. Tab switches periods, typing filters models, and Enter opens the selected model. Ctrl-R refreshes. Esc returns to the list or closes the report.

For a Codex subscription, run `gx login codex`, open the displayed URL, and complete sign-in. Then launch:

```sh
gx -provider codex -model "your-Codex-model"
```

For an Anthropic subscription, install [Claude Code](https://code.claude.com/docs/en/setup) on your PATH. If already signed in with a Claude account, skip login.

```sh
gx login anthropic
gx -provider anthropic models
gx -provider anthropic -mode ask
```

Login selects Anthropic for new sessions. Use `/provider anthropic` in an open session. The model picker lists local aliases. `auto` uses the CLI default, and `-model sonnet`, `-model opus` or `-model haiku` selects a family subject to plan availability. Run `claude auth logout` to sign out of the shared account.

gx invokes [Claude Code in print mode](https://code.claude.com/docs/en/headless) in a temporary directory for each step. Claude Code manages credentials. Remove Anthropic API key, endpoint and cloud provider overrides from the gx environment before using this provider. Each step sends the conversation and tool results to Claude and can consume plan usage. gx handles approval and execution of one proposed tool at a time. Replies are text only and appear when each step finishes. Use a recent CLI supporting `--restricted` and `--json-schema` (flags checked with 2.1.286).

For a GitHub Copilot subscription, install [GitHub Copilot CLI](https://docs.github.com/en/copilot/how-tos/copilot-cli/set-up-copilot-cli/install-copilot-cli) on your PATH. gx uses the CLI's headless SDK protocol v4, tested locally with CLI 1.0.129. The CLI owns the login. If already signed in, skip the first command.

```sh
gx login copilot
gx -provider copilot models
gx -provider copilot -mode ask
```

Login selects Copilot for new sessions. Use `-model <id>` to override automatic routing or `/provider copilot` to switch an open session. To sign out of the shared account, run `/logout` inside GitHub Copilot CLI.

The adapter supports text and gx tools. Each model step starts a separate CLI process in a temporary working directory and sends the conversation as a JSON transcript. Copilot receives the instructions, prompts and tool results. gx checks the enabled tools before sending the prompt and handles approvals and execution locally. Each step can count toward your subscription usage. Images, Copilot billing reports and provider-specific speed controls are unsupported.

For Gemini, run `gx login google --api-key` to paste a key at a hidden prompt, then run `gx -provider google`. The `GEMINI_API_KEY` environment variable takes precedence over the saved key. Remove the saved key with `gx logout google` or `/logout google` in a session. The default model is `gemini-4-neon`. Use `gx -provider google models` to list available models.

Builds configured with a Google Desktop OAuth client also support `gx login google`. gx opens the sign-in URL when a browser is available and also prints it. If the browser runs on a different machine, paste the full callback URL into the waiting terminal. Successful sign-in selects Google for subsequent sessions. By default, gx uses the saved Google AI Ultra plan first. Open `/provider` and select Google to sign in, paste a Gemini API key into a hidden field, or switch between saved credentials. In the composer, `/provider google plan` selects your plan and `/login google api-key` opens the hidden key field. Tab completes either method. Choosing the key saves that preference for future sessions. Choosing the plan restores the default. Use `gx logout google` to remove the local login and saved API key. Use `gx logout google --disconnect` to also revoke the Google grant. If Google is unreachable, gx retains the revocation for retry. gx refreshes the plan access token automatically. When the Google grant expires or is revoked, run `gx login google` again. Distributors can set the Go linker variables `gx/internal/googleauth.desktopClientID` and `gx/internal/googleauth.desktopClientSecret` for their own registered desktop app.

Save a default connection with `gx provider chat` or `gx provider codex`. Inside a conversation, `/provider` or `/login` opens the provider picker. Use `/provider codex` or `/provider chat` to switch directly. The next turn sends the conversation history to the selected provider. gx selects the saved model if the catalog still lists it, otherwise it selects the first listed model. Codex starts sign-in if needed. gx saves the choice in the profile’s `settings.json` under `provider` and `models.<provider>`. Inspect the saved provider with `gx config get provider` and the model choices with `gx config get models`. For one launch, `--provider` takes precedence over `GX_PROVIDER`, which takes precedence over the saved choice.

List the models available to your subscription with `gx -provider codex models`. Add `--json` after `models` to see the advertised reasoning levels and fast-mode support. For a Chat Completions server, use `gx -base-url <url> models` to query its model list. `gx logout codex` removes the saved Codex login and asks OpenAI to revoke it. If OpenAI cannot confirm revocation, gx tells you whether it saved the request for the next Codex sign-in or sign-out. Use `/model` during a conversation to choose from the connected provider’s catalog. The picker shows speed capabilities and prompts for reasoning effort and speed when the model offers them. Enter or Right accepts the highlighted choice, Left returns to the preceding stage, and Ctrl-C cancels the pending selection. You can also type `/model <id-or-query>` to switch directly, or `/model <id> <effort> [normal|fast]` to set the options together. If no catalog entry matches a name, gx uses it as typed. The selection becomes the default for fresh interactive and one-shot sessions on that provider connection. A resumed session uses its own saved model when available. A launch model supplied with `-model` or `GX_MODEL` takes precedence for that run. Set `GX_PROVIDER`, `GX_MODEL`, and optionally `GX_BASE_URL` to reuse connection settings between launches.

In the terminal, use `/rename Release checklist` to name the current session and `/new` to start a fresh conversation in the same repository. Use `/fork` to choose an earlier prompt with the arrow keys and Enter. The picker opens on the newest prompt, previews up to three lines per prompt and scrolls as you move past the visible rows. Home and End jump to the oldest and newest prompts. gx copies the preceding conversation and puts the full selected prompt in the composer for editing. If the prompt exceeds the 8 MiB composer limit, the fork opens with an empty draft. A subagent report or message stays in the conversation history. If the selected prompt has child agents, press Enter to copy them or N or Esc to fork without them. Both sessions share the same working tree. From the shell, `gx session fork <id>` copies the conversation through its last finished turn, including an interrupted turn. The fork starts in the source conversation’s current workspace.

If a session is damaged, run `gx session recover <id>` to copy verified turns into a new session. The source stays unchanged. If gx cannot read the saved permission rules, it warns you and leaves the entire rule history out of the copy. In JSON output, check `permission_rules_dropped`. Review the recovered session’s permissions before continuing, since both saved approvals and denials may be absent.

Press Ctrl+O in the interactive terminal to read the full transcript, including tool results, edits, and model-call timing. Scroll with the arrow keys, mouse wheel, or Page Up and Page Down. Ctrl+O or Esc returns to your draft.

The file approval screen, `/diff`, and Ctrl+O use the active theme to mark added and removed lines. Themes such as `geist` also highlight the changed part of each line when a replacement has equal numbers of removed and added lines, up to 16 of each. In a custom theme, set `diff_added`, `diff_removed`, `diff_added_marker`, `diff_removed_marker`, `diff_added_word`, and `diff_removed_word` under `colors`. For example, `"diff_added_word": {"bg": "#12361B"}` gives inserted text a dark green background. Set `NO_COLOR=1` for plain text.

When the model catalog supplies a context window, gx automatically summarizes earlier turns once the estimated request reaches 80% of usable input capacity. Set the threshold with `gx config set auto_compact_percent 60` or override it for a launch with `GX_AUTO_COMPACT_PERCENT` (10–80). Use `/compact` to summarize older work manually, including with models whose window is unknown. gx keeps recent turns in context and saves the full transcript. If the provider rejects an oversized request, gx can summarize completed tool exchanges within the current turn and retry the request once. Each later checkpoint folds the preceding one into its summary. Numbered rules, status updates and open items carry forward verbatim until another entry replaces them. Earlier facts and decisions remain readable in the saved checkpoint. Turn and tool notes describe what ran and what it showed. If the summary omits a completed turn’s tool work or the earlier checkpoint summary, gx asks once for the missing material. The first summary survives a failed follow-up. gx marks unsupported details and flags a note that reports success for a failed command. After resume, `read_tool_result` can open an earlier checkpoint by ID (such as `L1`), a compacted turn (`M1`), or a tool call with its original arguments and output (`T1`). To find a record by text, the model can call `read_tool_result` with `{"search":["failing test","retry"]}`. Results show the five best matches and the IDs to open for more context.

Use `gx sessions` to find a saved conversation in the current directory. Use `gx sessions --live` to see open sessions, their models, and whether they are working or idle. Add `--all` to include other launch directories, including the repository root. For saved sessions, `gx sessions --json --limit 10` returns a page and its continuation cursor. Read the last five finished turns with `gx session <id> --tail 5`, even while the session is open. Each turn lists its file operations. Add `--json` to see whether a read fit in the model’s output budget and whether a later edit or write in that turn made it stale. Use `gx session last --json` for the latest workspace summary. Resume a listed conversation with `gx -r <id>`. Older gx sessions saved under the repository root are available there or by ID.

To watch a long-running command, run `gx config set experimental.monitor true`, start an interactive session, and ask the agent to monitor the command. For example, ask it to watch a build log with `tail -f build.log`. The footer shows how many watchers are active. You can continue the conversation as output arrives, ask the agent to read a watcher's full log, or ask it to stop the watcher. Resuming after a crash or update tells the agent which watchers ended.

To capture Git worktrees during agent turns, set `experimental.workspace_capture` to `true` in your gx profile’s `settings.json`. To enable capture for one launch directory, put the same setting under its absolute path in the profile’s `workspaces` object. Run `gx config get experimental.workspace_capture --show-origin` to see which value applies. Each turn records its starting and ending worktree. When a file edit or shell command reaches another repository, gx also captures that repository before the tool runs. Inspect the commit IDs and any excluded paths under `execution.workspace_captures` in `gx session <id> --json`. The Git objects live under `$GX_HOME/captures/`. Capture is off by default. Forking gives the new session its own refs to the captured worktrees. Above 5 GiB across the profile, gx skips new snapshots and runs cleanup in the background. Cleanup removes captures for missing sessions first, then the oldest inactive sessions, aiming for 4 GiB. Open sessions keep their snapshots. The eviction log is `$GX_HOME/captures/evictions.jsonl`.


In the raw terminal, press Ctrl+P to choose a model while composing. Escape or a second Ctrl+P returns to the draft. Choosing a model also restores the draft at its original cursor position.

Set the default reasoning effort for new sessions with `gx config set effort high`. A workspace entry in the profile’s `settings.json` overrides that default. Use `gx config get effort --show-origin` to inspect it, or `gx config unset effort` to remove the global preference. Use `--effort high` with an interactive launch or `gx ask` to request a reasoning level supported by your model. In the interactive terminal, `--effort` applies for the launch. Resuming later restores the session’s saved effort, including a choice made with `/effort`. With Codex, `/effort` opens a searchable menu of the current model’s advertised levels. Ctrl-T cycles through them. Chat Completions catalogs supply model IDs only, so `/effort` shows the current setting there. On either provider, use `/effort low` to select a level or `/effort default` to restore the provider default when the model offers levels. Saved conversations remember their setting on resume. When a Codex model offers fewer levels, gx uses the nearest supported level at or below your preference, or the lowest available if all are higher. If the catalog is unavailable or offers no comparable level, gx lets the provider choose. Switching back restores the original preference.

On a wide terminal the prompt shows the active model, the selected reasoning effort, and a ⚡︎ marker for an inherently fast model or fast mode selected for that model.

Use `/fast on` to request priority service on a Codex model that advertises fast mode. `/fast` toggles the setting and `/fast off` clears it. The session remembers the choice. When the active model differs from a launch-only model supplied with `--model` or `GX_MODEL`, or neither was supplied, `/fast` also saves the profile default. Set a profile default for sessions without a saved choice with `gx config set fast_mode true`. Use `--fast` or `--no-fast` to override it for one interactive launch or `gx ask` invocation.

Start a Vercel AI Gateway session with `gx -provider gateway`. A new session with no selected model uses `deepseek/deepseek-v4.1-flash` at standard speed when the team has Token Pass and `google/gemini-4-neon` otherwise. Set `-model <model-id>` to choose a model explicitly, or select Gateway with `/provider` in a running session. Use `gx -provider gateway models --json` to list Gateway models with their reasoning efforts and speed tiers. With no gateway credential, gx lists public models.

For an HTTP proxy, set `https_proxy` for HTTPS destinations and `http_proxy` for HTTP destinations. Each falls back to `all_proxy`. Lowercase names take precedence over uppercase names. Use `http://host:port` or `host:port` for the proxy itself. **Unsupported proxy schemes (including SOCKS and HTTPS) and invalid proxy URLs cause direct connections.** Check `gx doctor` for warnings before sending a prompt.

Loopback destinations always connect directly. `no_proxy` accepts comma-separated domains and their subdomains, or `*` for all destinations. Entries with ports or CIDR ranges are ignored. The separate `web_fetch` tool connects directly to validated public addresses.

For local Gateway testing, set `GX_GATEWAY_BASE_URL` to a loopback HTTP address with an explicit port, such as `http://127.0.0.1:8080`. Leave out credentials, query strings, and fragments. **An invalid override makes interactive gx and `gx ask` use the default Vercel AI Gateway for Gateway requests.** The terminal shows a startup warning. `gx ask`, `gx status`, and `gx models` send the warning to stderr. `gx doctor` reports it as an environment issue with a suggested fix. `gx acp` uses the same fallback and sends one warning on the first successful session open if the editor supports session notices.

Use `gx credits --json` or `/credits` inside a session to check a Vercel AI Gateway balance, spend, and Token Pass credit. By default gx checks `VERCEL_OIDC_TOKEN`, then `AI_GATEWAY_API_KEY`, then the Vercel session saved by `gx login vercel`, then the key saved by `gx login vercel --api-key`. For device sign-in, open the printed URL and verify the displayed code. gx checks the selected team’s private model catalog with the new login before saving it as the default Gateway credential. If your account has several teams, choose which one gx should use for model requests and credits. Run `gx teams` or choose `oauth` under `/login gateway` to switch teams. Choose `api-key` to use the environment key, select a saved key, or paste a new one into a hidden field. The picker marks the active key. It also accepts fx’s `/provider vercel` spelling when no configured connection uses that name. gx checks a new key before replacing the saved one. With no usable saved login, `/login gateway oauth` can switch to an available `VERCEL_OIDC_TOKEN`. Choosing OAuth again while that token is active starts device sign-in. The picker marks teams that refuse access, require another sign-in, or have a busy Gateway. Choose a team marked for SSO inside gx and follow its verification URL. Switching teams saves the Vercel login as the credential for future Gateway requests, even when an environment key is set. If that saved login disappears, gx requires sign-in. Running `gx logout vercel` restores automatic credential selection. For API-key sign-in, enter the key in a terminal with echo disabled.

If Gateway runs out of credits, choose **Switch to another model** to retry the pending request automatically after selection. Your unsent draft stays in the composer. Escape cancels the retry.

On Unix, run `gx slack install` to authorize a workspace Slack bot in your browser. Keep gx running until the browser confirms installation. Use `gx slack status` to inspect the local installation and `gx slack refresh` to renew rotating tokens. All three commands accept `--json` for installation metadata. Bot credentials live in the private `slack/installation.json` file under your gx profile.


For a Codex subscription, run `gx -provider codex usage --period 7d` to see plan limits, credits, token activity, and usage shares by model and surface. The report uses the saved gx login. Add `--json` for the underlying windows and daily figures.

Use `gx usage --period 7d` for AI Gateway spend, requests, and tokens by model. The periods are `today`, `7d`, and `month` (default), measured in UTC. Use `--json` for scripts. A team login also shows the member budget when available.

Run `gx logout vercel` or `/logout vercel` to remove the saved Vercel login and revoke its tokens. If the issuer is unavailable, gx retries on interactive startup or a later Vercel login or logout. The API key saved separately by `--api-key` is still available.

## Work on a repository

1. Start gx in the repository directory. Enter a request at the prompt or launch it with one, for example `gx "Fix the failing test and rerun it"`. Use `gx -c "Show me the diff"` to send a follow-up to the last session you worked in interactively in this workspace. One-shot asks and browsing saved sessions leave that choice intact. When you move a conversation to a different workspace, its last interactive turn counts there. In the original workspace, `gx -c` picks the most recent interactive conversation still there. Use `gx --resume last` to open the session with the most recent activity, including one-shot asks. You can also pass the absolute path of a saved session folder, for example `gx --resume "$GX_HOME/session-files/<id>"`. The same path works with `gx session resume` and `gx ask --resume`. Opening or renaming an existing conversation preserves its place in the list. In Rex on Linux and macOS, gx can register the resume command for sessions under this profile. Run `gx config set rex_resume_rule false` to remove the managed rule the next time gx reports a saved session in Rex. If Rex enables session naming, gx also updates the Rex label from the chat title. Like fx, gx treats two lowercase words joined by a hyphen (for example, `quiet-meadow`) as an automatic Rex label. Other labels can be updated only if this gx process last set them. Run `gx config set rex_session_rename false` to disable title sync.
2. Watch the file reads, commands, exit statuses, and edit diffs. Type `/diff` to see all recorded edits from this session. Shell activity is listed separately because shell commands can change files too. Use `/undo` to reverse the latest tracked write or edit. It restores the file's previous contents, including over later changes, or deletes a file that gx created. Main and each subagent keep up to 100 undo entries separately. Switch to the agent that made the edit and run `/undo` when work is idle. Opening another session or restarting gx clears that history. Type `/copy` to copy the latest assistant reply. Type `/copy ` followed by Tab to choose a named block from the last three replies. Linux uses `xclip` and macOS uses `pbcopy`.
3. While gx is working, type an update and press Enter to steer the current turn. gx sends the update after the current tool batch. If a shell command is still running after one second of waiting, a pending update ends the wait and the command continues in the background. Press Up in an empty composer to edit a waiting update. You can attach an image with `/image`. Press Ctrl-C during a turn with an empty draft to interrupt it. Press Ctrl-C twice within three seconds to exit. If a reply was streaming, gx saves the text you saw. Resume the session or run `gx session <id> --tail 1` to read the interrupted turn. On Unix, closing the terminal or sending the interactive process SIGHUP, SIGTERM, or SIGINT leaves an in-flight model request open. Resuming the session retries that request automatically. After a process crash, gx resumes the unfinished turn from its saved messages and tool results. After three crashes in the same turn it waits for a new message. Use `/quit` to exit. From the same Git worktree run `gx -resume` to restore the last session, or use `gx -r`, `gx --resume`, or `/resume` inside gx to pick an earlier session. Type part of its title, preview, or ID to filter the list. Press Tab to search all workspaces. Resuming a conversation here keeps its transcript and runs subsequent tools in the current workspace. Press Enter to resume or Esc to cancel.
4. If gx reports an unknown outcome after a crash, inspect the workspace before approving another attempt. An interrupted command may already have made changes.

The default `auto` permission mode allows routine actions and asks a model to review other actions. A flagged action is held. If the reviewer is unavailable, gx asks you in an interactive terminal or editor with an approval prompt. In a one-shot ask or a delegated agent turn, the action stays on hold. Use `/mode ask` to review each action and see proposed file edits before execution. Use `/mode full-access` to explicitly allow all tool calls for the current process. Use `gx permissions --json` to inspect the configured mode. Save a default with `/permissions ask`, `/permissions auto` or `/permissions full-access`. A launch flag or `GX_MODE` overrides that default. [Permission rules](docs/permissions.md)

gx resolves tool paths from the Git worktree root, or the launch directory outside Git. At startup gx reads `AGENTS.md` from the active gx profile, then from parent directories below your home directory, then from the repository root. When a tool or attachment reaches nested folders, gx selects up to 32 applicable rule files, starting with the closest. Blank, unreadable, and hook-denied files do not consume a slot. gx lists up to 32 distinct omissions per selection and summarizes the rest by reason. The profile rule may link to shared instructions elsewhere in your home directory. Before a command or edit uses a folder with new or changed rules, gx gives the model those rules and waits for it to reissue the call. When a resumed session returns to a folder with unchanged rules, gx runs the tool and attaches a reminder to the result. Attaching a local file in the editor or a local image in the terminal also supplies its folder rules. Repeated attachments get a reminder, including after resume. If the rules change, gx sends the updated text. An `AGENTS.md` symlink can point to a regular file in the same folder or one of its subfolders. Instruction files have a 64 KiB limit each and a 128 KiB combined limit. Use repeatable launch options such as `--context-limit project_instruction_file_bytes=8192` and `--context-limit project_instructions_total_bytes=32768`. A limit of `off` permits up to 64 MiB. When the combined limit is reached, gx gives the closest applicable instruction file first priority and identifies omissions in the model request. Set `{"context": false}` in the launch directory’s `.gx.json` to skip loading them. gx also reads `.fx.json` when `.gx.json` is absent. An explicit `gx config set context true` or `false` overrides the project value across workspaces. Use `gx config get context --show-origin` to inspect the effective value and `gx config unset context` to restore the project default. Project sessions and Codex credentials live under the user configuration directory in `gx/`. Set `GX_HOME` to choose a separate profile. Files under that profile include conversation and tool history.

In the interactive `/resume` picker, press Enter to open a saved session. While its row shows `Opening…`, you can keep filtering the list. Escape cancels the pending switch and leaves the picker open. Press Escape again to return to your current conversation.

Start two independent conversations with `gx --instances 2`, or open another with `/launch [profile]`. If gx cannot start all requested instances, it reports how many opened and keeps them available. Type `/launch ` followed by the first letters of a profile to see its model, effort, and tools. Press Tab to complete the name or Enter to launch it. Press Ctrl+X or type `/agents` to switch between them. The picker shows titles, activity, models, and subagents. Type to filter, use the arrows to preview a conversation, and press Enter to continue it. Pasting text opens the highlighted conversation and inserts the text into its draft. If the filter has no matches, the last preview stays visible. Enter keeps that conversation open, and pasting inserts text into its draft. In the picker, press Delete twice to close the selected instance or subagent. Switching away leaves a running turn in the background. On a subagent’s screen, Ctrl+J inserts a newline and Enter sends the draft. Click any visible draft line to move the cursor. On a working subagent’s screen, press Esc twice to interrupt it. The conversation stays open, and its parent learns how many queued messages were dropped when a report is due. The footer names a conversation that finishes or needs your input. When several are waiting, it shows how many. Use `/close` to close the selected conversation and `/quit` to exit gx. At startup, resuming any saved member reopens the group with that conversation first. In a running gx, `/resume` changes only the selected instance.

On a subagent’s screen, use `/effort` to see the levels its model supports. Type to filter, press Enter to apply a level, or press Esc to cancel. Ctrl+T cycles from the current setting and keeps your draft. You can also set a level directly with `/effort high`. Effort and speed changes (`/fast` and `/ultrafast`) stay with that subagent across restarts. A running turn keeps its settings through tool calls. The next turn uses the new settings. If a request fails, choosing a model in the recovery menu applies your selection to the retry.

When gx asks a multiple-choice question, press a numbered key to answer, or use the arrow keys and Enter. Choose **Other** to type your own answer. Up and Down move through wrapped answer lines. Shift+Up and Shift+Down switch options without clearing your draft. Left on a listed option returns to the previous question. A subagent sends its questions and options to its immediate parent, even when you type directly on the subagent’s screen. The parent can answer by message or ask you for a decision. In a batch, Tab moves between questions. Esc or Ctrl-C cancels the batch and stops the turn. Unsubmitted answers stay out of the conversation. Press Ctrl-O to review completed answers in the full transcript.

Install a local skill or pack with `/skills add /path/to/pack`. Use `--skill NAME` to select by skill name or directory name. To install from Git, use a repository URL, GitHub shorthand such as `/skills add owner/repo@skill`, or a `skills.sh/owner/repo/skill` link. gx shallow-clones the repository into a temporary directory and removes the checkout after installation. Ctrl-C cancels a running clone. The built-in `install_skill`, available through `toolbox run` by default, performs the same operation under the session’s permission mode. gx also recognizes `npx skills add` and `bunx skills add` in tool requests and routes them to its installer. gx copies each selected directory into the profile’s `skills/` directory, including its supporting files. Reinstalling replaces that directory. In the raw terminal composer, type `$name` to search skills inline. Right Arrow accepts the suggested name ending. Both the inline menu and `/skills` list matching names alongside their sources. Tab and Shift+Tab cycle through the available sources. Use Up or Down and Enter to choose a specific catalog entry, including when several skills share a name. Escape dismisses suggestions. Use `/skills` to search by name, path, or description. Enter inserts the selected skill in the draft and preserves its exact location when names repeat. Use `/skills path` to find managed storage, `/skills show NAME` to focus a catalog entry, `/skills create NAME` to write a template, and `/skills remove NAME` to remove a managed copy. The model receives the installed names and can request the instructions or an asset with `toolbox open`.

Workspace and user skill directories may contain symlinks. gx lists a linked skill once and resolves supporting files from its directory. To allow a link into a separate skill store, add `"skill_symlink_authorities": ["/absolute/path/to/store"]` to the profile’s `settings.json`. A per-workspace array in that file replaces the global array. For one launch, `GX_SKILL_SYMLINK_AUTHORITIES` accepts additional directories separated by the platform’s path-list separator. The managed profile skills directory and supporting resources require ordinary files and directories.

Invoke a discovered skill with `$skill-name`, a leading `/skill-name`, or a request such as “use the release notes skill.” gx attaches the complete SKILL.md to that user turn and saves the text for resume. Multiple names load in request order. Duplicate names produce a list of locations to disambiguate. For one-shot use, quote the prompt so the shell preserves the dollar sign, for example `gx ask '$release-notes summarize these changes'`.

Use `--context-limit` with `skill_file_bytes` to cap each skill file (default 1 MiB) and `skill_chunk_bytes` to cap a named read (default 20 KiB). Setting an explicit chunk limit also caps whole-file requests. Use `skill_description_bytes` and `skill_catalog_bytes` to bound the skill metadata sent to the model. By default gx allows 200 characters per description and sizes the catalog from the cached model context window, falling back to 8,000 characters.

Configured providers accept a `timeouts` object with millisecond values from 1 through 86,400,000. For example, `{"connect_ms":5000,"first_response_ms":60000,"stall_ms":30000}` allows five seconds to connect, one minute to upload the request and receive headers, and 30 seconds between complete stream events. Defaults are 30 seconds to connect, two minutes for headers, and ten minutes for a silent stream. A caller deadline bounds the whole request and replaces the default stall timer. An explicit `stall_ms` still applies. Model listing uses `first_response_ms` for the entire fetch and defaults to 30 seconds.

During an agent turn, gx retries a missing response header, a dropped connection before a reply, a rate limit, or a transient server error. The retry sends the current step with its saved tool results. Press the usual interrupt key to stop during the wait. If a Gateway output filter blocks a reply, gx retries the request up to three times. After a fourth block, the terminal lets you press Enter to retry or Esc to rephrase. A one-shot ask ends after the fourth block. For a saved session closed during backoff, resume sends the pending request immediately. Interactive retries can continue until interrupted. `gx ask` allows five minutes of retries per request from the first failure, and its JSON result reports the last request’s recovery state and attempt number.


Gateway uses `google/gemini-2.5-flash` to inspect attachments for models its catalog lists as text-only. The main model receives structured evidence from the vision model. A configured connection can set `vision_model` to a model that accepts images. When the main model declares `supports_vision: false`, gx gives it attachment IDs and requires it to call `vision` for newly attached images. The vision model receives the selected snapshots and the requested focus. The tool can also inspect file paths under the active permission mode. Set `--context-limit image_adapter_output_bytes=BYTES` to change the default 20 KiB response budget per batch of up to eight images. If all selected images fail, gx reports the reason in the terminal and keeps each image’s diagnostic in the session. A provider outage also prompts the model to retry or continue without making visual claims.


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

Use `gx mcp add --project NAME -- COMMAND [ARGS...]` to register a stdio server for the current project. Omit `--project` to save it to the profile. Pass repeatable `--env KEY=VALUE` options before the command separator. Use `gx mcp remove NAME` to remove a server, adding `--project` or `--global` when the name exists in both files. The interactive `/mcp add` and `/mcp remove` commands accept the same arguments. HTTP definitions can be saved with `gx mcp add NAME URL`, including repeatable `--header KEY=VALUE` options. For a token supplied by the environment, set `bearer_token_env` to the variable name in the server definition. For an OAuth server, run `gx mcp login NAME`. Add `--no-browser` to print the sign-in URL.

MCP commands, arguments, environment values, and HTTP header values can reference `${NAME}`. A default such as `${NAME:-local}` applies when the variable is unset. An empty value stays empty. Write `$${NAME}` to pass a literal `${NAME}` to the server. Quote templates with single quotes in a POSIX shell so gx receives them unchanged. URLs and working directories stay literal. The profile and its mods share a 1 MiB expansion limit. Approved project servers have a separate 1 MiB limit.

`gx mcp list` explains skipped entries on stderr. `gx ask` also names project servers awaiting approval. Review each definition before running `gx mcp approve NAME`. If an MCP file is nested more than 64 levels deep, gx can still list its servers. Flatten the file before using `gx mcp add` or `gx mcp remove`.

Run `gx status --json` to see which model, provider, permission mode and step limit a new session would use from the current directory. The `ultrafast_requested` field shows whether the launch settings request ultrafast mode. The `commands` field lists the slash commands available to an ACP editor. The report counts trusted, changed, disabled, and waiting hooks for the workspace. It includes MCP configuration issues and reads local credentials without contacting a provider or starting an MCP server. Inside a conversation, `/status` also shows its session ID, save state and turn count.

Use `gx doctor` to diagnose startup, credential, repository, session, hook and MCP problems. It warns about conflicting agent profiles, themes, and MCP servers in enabled mods. It connects to approved MCP servers to check tool discovery.

For AI Gateway, Codex, Grok, and Google, doctor checks the selected model against the provider catalog when a current credential is available. The catalog request shares a five-second deadline with the other network checks. Doctor skips expired logins and custom connections. A public Gateway catalog can show which models are available even when the private credential failed. Google can fall back to a bundled model list, so a successful Google check alone does not prove the key works.

Add `--deep` to read saved transcripts in the workspace and verify available turn checksums. Doctor also lists folders under `$GX_HOME/terminal` and `$GX_HOME/session-files` that are at least 24 hours old and have no corresponding session. Run `gx doctor --fix` to remove them. Add `--json` for a report with a result and suggested fix for each problem. Warnings alone exit successfully. A failed check exits with code 1.

Inside a command started by the agent’s shell tool, `gx mcp call list SERVER` prints the visible tools on a server. Use `gx mcp call search QUERY...` to search across servers, or `gx mcp call help TOOL` to inspect a tool’s instructions and arguments. These commands use the session’s permissions and write their answers to standard output. Run a tool with `gx mcp call TOOL [JSON|-]`. Omit the arguments for an empty object or use `-` to read JSON from stdin. The tool has its own approval check. Redirect stdout to save its result. Up to 16 approved commands can run at once across the process. A command that waits two minutes for a slot exits with code 4. A request in a background shell job waits until the agent follows the job with `shell interact`.

Use `gx mcp list` or `/mcp list` to inspect the profile’s `mcp.json` and the launch directory’s `.mcp.json`. Add `--json` for machine-readable status. Use `gx mcp approve NAME` or `gx mcp reject NAME` to save a decision for that project. Listing servers and managing approvals do not start a server. Use `gx mcp show NAME [--json]` or `/mcp show NAME` to connect to a configured stdio or HTTP server and inspect its protocol version and tools. During an agent turn, the model can search either transport by server name, open a matching tool’s argument schema, and run it through `toolbox`. gx checks the underlying MCP tool against the active permission mode and reuses the connection across prompts and `/mcp show` in the same conversation. gx checks the configuration and project approval at each prompt. Changing or removing a server closes its old connection, as does switching or ending the conversation. When a server reports a tool-list change or its catalog expires, gx refreshes the list before the next lookup or call. If the refresh removes a tool while its approval prompt is open, gx reports the removal and leaves the call unsent.

By default, gx processes using the same profile, workspace and stdio server configuration can share one MCP server. Set `"shared": false` on a server to give each client a private process. Windows uses a local socket in a directory restricted to the current user and falls back to private stdio if a secure socket is unavailable.

When a large MCP result needs a preview, gx keeps the server, tool, error status, byte counts and a `tool_result_handle` in the JSON response if the envelope fits. The model can pass that handle to `read_tool_result` to inspect the full saved result.

Toolbox search allows 1 KiB per MCP tool description and 16 KiB per MCP search page by default. For a smaller page, use `--context-limit mcp_search_result_bytes=4096`. Set `mcp_description_bytes` to change the preview length. If a server search omits tools, pass its `next_cursor` with the same server and query to continue. Opening an individual tool includes its full description and server instructions, subject to `mcp_server_instructions_bytes` (2 KiB) and `mcp_selected_schema_bytes` (64 KiB for the complete definition).

Launch an interactive session with `gx --profile reviewer`. Define the profile in `$GX_HOME/agents/reviewer/profile.json` or `.gx/agents/reviewer/profile.json` in the repository. The user definition takes precedence. If your personal settings.json sets `"experimental":{"mods":true}`, gx also searches enabled mods in `$GX_HOME/mods` before checking the repository. Two enabled mods defining the same profile produce an error. For example, `{"description":"Review changes","tools":["read_file","search"],"mcp_servers":[]}` gives the agent file reading and search. An optional sibling `prompt.md` adds instructions. Set `"prompt":"replace"` to use that text as the base prompt. Profiles can set a model and effort. A model supplied with `--model` or `GX_MODEL` overrides the profile for that run, including instances opened with `/launch`. The flag wins if both are set. When you resume without the override, gx uses the model saved with the conversation. With `--provider` alone, gx uses that provider’s model selection. Only a user profile can set the permission mode. Resuming a session restores its saved profile, and `gx --profile main --resume last` selects the built-in defaults for that session.

With experimental mods enabled, install a local folder containing `mod.json` with `gx mod add FOLDER`. To install from Git, pass an HTTPS, SSH, or file URL, optionally ending in `@TAG`, `@BRANCH`, or a full commit hash. The preview and source record include the resolved commit. Review the preview and confirm, or use `--yes` for a scripted install. Run `gx mod list` to inspect installed mods or `gx mod list --json` to read their status and source information in a script. Use `gx mod show NAME [--json]` to inspect a mod’s bundled assets, provider connections, and MCP servers. Run `gx mod update NAME` to refresh from the saved source, or omit the name to refresh all mods. Updates skip pinned refs and preserve the enabled or disabled state. Use `gx mod disable NAME` and `gx mod enable NAME` to change which installed mods supply profiles. Uninstall a mod with `gx mod remove NAME` or `gx mod rm NAME`. The same operations are available through `/mods` inside a session. When `/mods add` or `/mods update` asks for confirmation, review the preview and rerun the displayed command with `--yes`.

Set `"first_call_tool_choice": "none"` in your profile’s `settings.json` to ask the model to answer without tools on the first unrestricted request of each turn. Later requests in that turn use `auto`. If an attachment requires the vision tool, the setting applies after that call. You can also set it under a workspace entry or inspect it with `gx config get first_call_tool_choice --show-origin`.

For a single request, `gx ask --config tool_placement.read_file=toolbox "Inspect go.mod"` offers file reads through the toolbox. Use `--config session_titles=off` to skip the background title request for that run.

To put a built-in behind toolbox for one launch, use `gx --tool-placement read_file=toolbox`. The model can find it with `toolbox search`, inspect its arguments with `toolbox open`, and execute it with `toolbox run`. The underlying tool keeps its usual permission checks. Save a profile-wide preference with `gx config set tool_placement.read_file toolbox`. Use `gx config get tool_placement` to see the effective placement of every movable tool. `gx config unset tool_placement.read_file` restores its default and clears saved workspace overrides for that tool.

Turn on **Message background** in `/settings` to shade your sent and queued prompts in the terminal and full transcript.

Long drafts wrap at word boundaries. Up and Down move between the displayed rows and keep the cursor in the same column when space permits. Resizing the terminal reflows the draft.

Type `/` followed by part of a name to see matching commands and skills. The right column shows a command’s category or a skill’s source. Turn off **Slash menu categories** in `/settings` to hide that column. Tab or Enter inserts the selected skill into the draft. Its name appears in the theme’s tag color, and the arrow keys move across it as a unit. gx keeps the selected copy when names overlap. Sent prompts highlight the selected name, including after a session restart.

Use `/skills` to list available skills. To share a skill across repositories, put its `SKILL.md` in `skills/<name>/` inside the gx profile. gx also reads the user skill directories for Codex, Claude, OpenCode, Claw, and `~/.agents/skills`. The list shows each skill’s path so you can select a particular copy when names overlap. The model receives a scoped location for each listed copy. It can search skill names and descriptions with `toolbox search`, then pass a matching location to `toolbox open` to load the instructions or add a relative `resource` path to read a supporting file. In ask mode, gx shows the target file for approval.

### Run commands through a sandbox provider

Run `gx config set experimental.sandbox_execution true`, then create `sandbox/config.json` in the gx profile. To run Go tests in a persistent Vercel sandbox, sign in with `vercel login` or set `VERCEL_TOKEN` and use this rule.

```json
{"rules": [{"command": "go test*", "runner": "remote"}]}
```

Start a new interactive session and confirm the team and project when gx asks. gx uploads the repository files selected by Git and any configured includes, streams the command output, and brings changed files back for review. A failed test keeps its exit status. If the file transfer back fails after the test finishes, the next remote command retries the transfer.

Use `isolated` for a fresh sandbox per command. Its default network policy is `deny-all`. To allow a domain, define a profile and select it in the rule.

```json
{
  "profiles": {"go-test": ["--allow-domain", "proxy.golang.org"]},
  "rules": [{"command": "go test*", "runner": "isolated:go-test"}]
}
```

Isolated runs upload tracked and unignored workspace files. After a command exits, gx prints the local run directory containing its changed files and deletes the sandbox. You can review those files before copying any into your checkout.

To use an installed provider executable, add its path and fixed arguments to `provider`.

```json
{
  "provider": ["/absolute/path/to/your-provider"],
  "rules": [{"command": "go test*", "runner": "remote"}]
}
```

Start a new gx session to load the rules. gx passes the provider a `run` subcommand, the mode, workspace root, working directory, and state directory. The complete shell command follows `--` as one argument. The provider performs the remote execution or isolation and returns its output and exit status. For a rule such as `isolated:test`, gx passes `--profile test` followed by the arguments configured in `profiles.test`.

## Connect an editor over ACP

Configure an Agent Client Protocol editor to launch `gx acp` over stdio. For a specific model, use `gx acp --provider chat --model <model-id>` or `gx acp --provider codex --model <model-id>`. The editor can create a session in a workspace, send text and images, display streaming replies and tool activity, answer permission requests, and cancel a running prompt. Use the editor’s session settings to switch providers or models and to select reasoning effort or speed on models that offer them. gx saves the model and provider with the conversation. When the editor opens or reloads a session, gx reads the current profile permission mode, including changes saved by another process. A permission mode supplied at launch takes precedence. Use `session/list` to find saved conversations across workspaces or in a specific directory. Open one with `session/load` to replay messages, images, and tool activity. Use `session/resume` to continue a conversation already displayed in the editor. Supply a different absolute `cwd` on either request to move the conversation to that workspace. Subsequent tool calls use the new workspace, and the conversation appears there in `session/list`. An editor that advertises `clientCapabilities.elicitation.form` can answer MCP forms through `elicitation/create`. Each request identifies its session and tool call. Cancelling the prompt withdraws its unanswered form. With `clientCapabilities.elicitation.url`, the editor can also present URL requests from modern MCP servers. After the server consumes an accepted request and returns a tool result, the editor receives `elicitation/complete` with the matching ID. For direct URL requests from November 2025 MCP servers over HTTP or stdio, gx waits for both editor consent and the server’s completion notification. The notification can arrive after the prompt ends. When a November 2025 server returns error `-32042` for a tool call, the editor asks for each URL. gx retries with the original arguments and a new request ID once the user has accepted every URL and the server has confirmed each one.

`session/close` releases the active conversation and keeps its history. A later `session/load` replays the conversation, while `session/resume` skips replay. The stdio server rejects `session/remove` for disk-backed sessions.

A system prompt supplied by an ACP editor stays with the saved session. gx applies it to ACP turns only. You can resume the conversation in the terminal even if the saved editor prompt is unreadable.

Place workspace options before `acp`. For example, `gx --add-dir /path/to/library --tool-placement read_file=toolbox acp --model <model-id>` applies the directory and tool placement to each session the editor opens. Use `--no-additional-dirs` before `acp` to ignore saved additional directories.

Use `gx acp --log-file /path/to/trace.log` to append editor diagnostics. The log records server startup and shutdown, and identifies notifications dropped for excessive nesting by method and byte count. To set a default destination, use `GX_TRACE_LOG`. The command-line path takes precedence.

### Compaction hooks

Hooks running within a turn receive `fx_turn_id` on stdin. Retries keep that ID. For a subagent, `agent_id` is its gx session ID. Treat it as an opaque string.

Set `experimental.hooks` to `true` in `$GX_HOME/settings.json` to enable tool and compaction hooks. Define commands in `.gx/hooks.json` in the launch directory or in `$GX_HOME/hooks.json`. Run `gx hook list` to inspect the commands, then `gx hook trust` to approve their current definitions. If the launch directory contains a `.mcp.json`, this also approves its project MCP servers. `gx hook untrust` revokes folder-wide approval and keeps individual server decisions. Use `gx hook show ID` to inspect one hook and `gx hook disable ID` to stop it in the current workspace. `gx hook enable ID` restores its previous trust status. To run a sample against matching commands, use `gx hook test PreToolUse --match shell --input '{"tool_name":"shell"}' --json`. A manual test can execute a command before you trust it. The terminal accepts the same verbs under `/hook`. Use `gx hook untrust` to revoke the folder’s approval.

Hook keys and event names are case-sensitive. A tool matcher such as `Read|Write` selects whole names. A pattern such as `^mcp__github__.*` searches the tool name. Run `gx hook list --json` to see the file and field for each configuration problem.

For commands that apply to one launch directory, put its `hooks` object under `workspaces["/absolute/path/to/repository"]` in `$GX_HOME/hooks.json`. gx tracks approval for each directory separately from the profile’s shared hooks.

To import Claude Code command hooks, set `"claude_settings": true` in `$GX_HOME/hooks.json`. gx reads `~/.claude/settings.json` and the launch directory’s `.claude/settings.json` and `.claude/settings.local.json`. Run `/trust` to review the commands and `/trust yes` to approve them.

A `SessionStart` hook runs before the first prompt in a saved session. Use the `startup` matcher for a new session and `resume` when reopening one. Its output becomes system context for subsequent requests in that session. A `SessionEnd` hook receives `reason=other` when switching or closing a session and `reason=exit` when quitting gx. A switch runs the hook in the background. Exit hooks share a 1.5-second budget. `--no-save` skips both session hooks.

Use `/sound [on|off|max]` or the Sound level row in `/settings` to change notification sounds. On macOS gx plays chimes and rings the terminal bell for attention requests. Other platforms use the terminal bell and start with sound off. Max adds cues when slash completion opens and when double Escape clears a draft. Set `GX_SOUND` to override the saved preference at launch.

In the terminal, Shift+Tab cycles through ask, auto, and full access. Changes to permission mode, reasoning effort, inference speed, status line items, prompt history, session titles, Rex session names, and tool-call grouping wait for matching `ConfigChange` hooks while the composer remains editable. Press Escape twice to cancel a pending check.

A model selection checks its requested effort and speed before running `PreModelSwitch`. If a hook refuses any step, the previous model, effort, and speed stay active. After a successful model change, `PostModelSwitch` can supply context for the session’s next turn.

ACP also runs model-switch hooks when an editor selects a model. It checks `ConfigChange` before changing permission mode, reasoning effort, Fast mode, or Ultrafast mode. Hooks receive the setting key and its old and new values. A refusal leaves the setting in place and returns its reason to the editor.

In `gx ask`, a `Notification` hook runs in the background when an approval prompt or an MCP question needs an answer. Use the `permission_prompt` or `question` matcher. The hook receives the prompt type and a short message.

An `Interrupt` hook runs once after an interactive user stops a running turn with Ctrl+C or the Escape confirmation. Steering and reopening the session do not retrigger it.

A `UserPromptSubmit` hook can block a prompt before it is saved, rewrite it with `hookSpecificOutput.updatedPrompt`, or add context with `hookSpecificOutput.additionalContext`. An `InstructionsLoaded` hook can omit a project or nested `AGENTS.md` file by exiting with status 2. Use the `session_start` and `nested_traversal` matchers to distinguish those loads.

Use `PostToolBatch` to check a whole model step after its tools finish. The hook receives an ordered `tool_calls` array with each call’s ID, name, and effective input. It can add context for the next request or stop the turn.

A `Stop` hook can ask gx to continue after an answer. Return `{"decision":"block","reason":"Run the tests first"}` to send that reason to the model. gx allows up to three hook continuations per turn. Use `PreModelRequest` and `PostModelRequest` to observe individual attempts, including retries. `StopFailure` reports the provider error when the turn ends on a failed request.

A `PreCompact` command can exit with status 2 and write a reason to stderr to block compaction. On success, its text output supplies instructions to the summary model. A `PostCompact` command receives the number of archived turns and the summary size after gx saves the checkpoint. Both commands receive JSON on stdin with the session ID and a `manual` or `auto` trigger.

## Run one request from a script

```sh
gx ask --json "Read go.mod and report its module name"
printf '%s' 'Summarize the current changes' | gx ask --no-save
```

Attach PNG, JPEG, GIF, or WebP files with repeated `--image PATH` flags. In the interactive terminal, use `/image PATH` before sending your message. Use `/images` to inspect pending attachments and `/images clear` to remove them. The agent can also call `read_file` to inspect a supported image, including a saved session copy. When an outgoing request exceeds 30 MiB or 100 images, gx leaves older images out first and includes retrieval instructions where a saved copy exists. If the provider rejects the body size, gx retries with fewer images and remembers the lower limit for that model during the run. In saved sessions, image tool results include a handle. The agent can use `read_tool_result` to load those pixels again after compaction or resume. Saved sessions retain the submitted image bytes. On each model request, gx identifies the session’s copy by image number and absolute path, including after you move the original file or resume the session.

gx checks the selected model’s image support before sending a new attachment. For an OpenAI-compatible endpoint whose catalog omits input modalities, set `supports_vision: true` on the configured model if it accepts images. A text-only model can use a configured `vision_model`. If gx cannot route a new image, it reports the problem before sending the prompt. You can still continue a session that contains earlier images. gx identifies each withheld image by number and can send it again when you switch back to a vision-capable model.

A native model request can carry images up to 8,000 pixels per side, or 2,000 when the request contains more than 20 images. Each image must also fit within 5 MiB after base64 encoding. If an image exceeds a limit or its dimensions are unknown, gx sends the model a recovery note and includes the path to the session copy when available.

Supply the prompt as arguments or pipe up to 8 MiB of UTF-8 text into `gx ask`. Piped input is trimmed of surrounding spaces, tabs and line endings. Options may appear between prompt words. Use `--` before literal text that starts with a dash.

Shell commands return any new output and a session ID when they exceed the requested wait (30 seconds by default). Set `yield_time_ms` to zero to return immediately. The model can use `interact` to collect more output and `stop` to terminate a command. If you interrupt the same turn with Ctrl-C, gx stops commands it moved to the background to deliver your update. Commands explicitly started with a zero wait can continue across turns in the same conversation. Switching conversations or quitting gx stops them. When you resume, gx identifies interactive terminals that ended with the previous session owner. A new shell run opens a fresh terminal.

For a running captured command, gx reports how long it has run and how long it has been quiet. After two minutes without output, the next result includes a notice. On Linux and macOS, the notice can identify CPU or disk-write activity in the command’s process tree. New output resets the quiet time. A quiet command continues until it exits, reaches its deadline, or is stopped.

On Linux, macOS, supported BSD systems, and Windows hosts with ConPTY, a command can request a pseudoterminal with `tty: true`. To answer a prompt, the model sends `interact` with the session ID and `chars`, including a newline to submit a line. In ask mode you can review and decline the input before it reaches the program.

A shell tool call can set `timeout_ms` to a positive integer. If the session also sets a shell deadline, the earlier deadline applies.

The model, provider and permission settings are the same as in the terminal. On a terminal, `gx ask` shows the model and compact tool rows alongside streamed Markdown, including syntax-highlighted code fences and tables sized to the terminal. For light backgrounds, set `"theme": "light"` in your profile’s `settings.json`. The `GX_THEME` environment variable overrides this preference for both interactive replies and `gx ask`. Redirecting stdout sends assistant text to the pipe and tool progress to stderr. Use `--stream-events` for JSON Lines, `--resume last` to continue a saved session, or `--no-save` to keep the request in memory. Ctrl-C during a one-shot request ends it with shell status 130. JSON and event-stream consumers can detect interruption by the exit status and absence of a final result. A saved request can be continued with `gx ask --resume last`. On Unix, if SIGHUP or SIGTERM closes a saved ask during a model request, open that session with `gx --resume <id>` to retry the request automatically. Plain asks prompt for approval when stdin is a terminal. For JSON, event streams, and quiet mode, enable those prompts with `--prompt-permissions`.

Use `/theme` to see the current theme and choices. Type `/theme ` and a name prefix to filter the picker, then press Enter to apply and save the selection. From the shell, use `gx config set theme geist`. Fenced code also supports the bundled `geist`, `breadbin`, `beige`, and `dotmatrix` themes. On Unix, interactive gx and `gx ask` query the background with OSC 11 when input and output are terminals. With no reply, gx uses `COLORFGBG` and defaults to dark. Enabled mods can supply files in their `themes/` directory. A profile theme takes precedence over mods. When two enabled mods supply the same name, gx uses the bundled theme if available and reports the conflict in `gx doctor`. To customize fenced code, save a native theme such as `{"syntax":{"keyword":{"fg":"#fa0","bold":true},"string":"#8c8","number":"#8cf"}}` in `$GX_HOME/themes/ocean.json` and select `"theme": "ocean"`. The same directory accepts VS Code JSON themes.

For the selected file in the @ picker, set `colors.approval_button_inactive` to a foreground and background pair such as `{"fg":"#ededed","bg":"#454545"}`. Set `colors.selected_completion` for highlighted commands, settings, skills, saved sessions and model choices. VS Code themes can supply the row background with `editor.lineHighlightBackground`.

gx reads TextMate `tokenColors` for code, headings, quote markers and list markers, and workbench `colors` for the editor background, diff lines, inline code, links and completed tasks. Use `"syntax": false` in a native theme file to disable highlighting, or select the built-in `off` theme to use the terminal’s own ANSI colors.


## Embed gx in Go

Import `gx/sdk` to run the agent inside a Go process. The module is named
`gx`. When developing a host in a separate module, point a Go workspace or
a local `replace gx => /path/to/gx` directive at this checkout.

```go
engine, err := sdk.Open(sdk.Options{
    Workspace: repoDir, StateDir: profileDir, Model: model,
    Provider: "chat", APIKey: apiKey, Confirm: confirm,
})
if err != nil {
    return err
}
defer engine.Close()
answer, err := engine.Prompt(ctx, "Run the failing test and explain the failure.")
```

Supply a `Confirm` function with signature `func(context.Context, string) (bool, error)`
to handle tool approvals in the default ask mode. Cancel the prompt context to
interrupt a turn. To continue the conversation later, save `engine.ID()` and
pass it as `SessionID` when opening the same workspace, state directory and
provider. The saved session supplies the model if you omit it on reopen.

To transfer completed and interrupted turns to a fresh session, call `engine.Checkpoint()`
while the engine is idle and pass the returned bytes as `sdk.Options.Checkpoint`.
If an fx version 3 or 4 checkpoint names an image in your store, supply
`ReadCheckpointImage func(string) ([]byte, error)`. The callback receives
the lowercase SHA-256 digest and returns the original image bytes. gx checks
their size, digest, and media type before restoring the history.
Use `CheckpointWithMeta` to record the runtime version, host tool schema hash,
and model. `RestoredCheckpointMeta` returns the values from the imported checkpoint.

### Embed the ACP server in Node.js on Linux or macOS

Build the optional native addon with Go, a C compiler and the Node-API headers.
Adjust the include path if Node is installed elsewhere.

```sh
node_include="$(dirname "$(command -v node)")/../include/node"
CGO_CFLAGS="-I$node_include" go build -tags gxnode -buildmode=c-shared -o dist/libgx.node ./sdk/native
node --test sdk/native/core.test.mjs
```

Import `openCore` from `sdk/node.mjs` and supply `workspace`, `stateDir`,
`provider`, `model` and any provider credentials. It returns a Node duplex
stream carrying newline-delimited ACP JSON-RPC. Send `initialize` followed by
`session/new` or `session/load`. Read replies and notifications from the stream.
End its writable side and consume output through EOF to finish shutdown.
The optional `nativeAddon` setting selects an alternate addon path.

Pass a trusted `fetch(url, init)` callback to `openCore`, `createGxEngine` or
`createGxAgent` to handle provider requests in JavaScript. It receives the
request headers (including provider credentials), body bytes and abort signal.
Return a Fetch `Response` or a promise of one. The native addon streams the
response on demand. Rebuild the addon before using this option.

For a custom OpenAI-compatible server, pass a provider object such as
`{ name: 'local', baseUrl: 'https://models.example/v1' }` and a model.
An optional `credentials({ provider, sessionId })` callback returns
`{ apiKey }`. The SDK attaches that key only to the provider's chat
completions URL. Omit the callback for an anonymous local endpoint.

For Vercel AI Gateway, set `provider: 'gateway'` and supply `apiKey`.
The SDK uses the host's `fetch` and ignores CLI logins. It rejects `baseURL`.
To skip catalog requests, supply `modelCatalog` as an array of model entries
or `{ data: entries }`. Each entry needs a nonempty string `id`. The catalog
can contain up to 10,000 entries and 4 MiB of serialized JSON.
For image prompts, the selected model must list `vision` in its `tags`.
The `file-input` tag alone covers documents. If gx cannot confirm vision
support, the SDK rejects the image prompt before sending a generation request.

For a local test server, use `gatewayChatUrl: 'http://127.0.0.1:8787/chat'`
with a test key. The SDK sends the bearer key to this address. Only generation
requests use the override. The SDK accepts the canonical v3 and v4 Gateway
generation URLs or loopback HTTP with an explicit nondefault port. It rejects
URL credentials, fragments and redirects. Supplying either Gateway option
selects Gateway when `provider` is omitted.

Use `onEvent` to monitor request attempts, responses, stream activity,
errors and retries. Select a model with `model: { id, effort: 'high' }`
or request `ultrafast: true` on a supported OpenAI model. The SDK warns
in the reply if Gateway does not confirm Ultrafast service.

For an embedded Codex subscription, set `provider: 'codex'`, select a model,
and supply `credentials({ provider, sessionId })` returning an access token
as `accessToken`, with optional `refreshToken`, `accountId` and `expiresAt`
(milliseconds since the epoch). Set `accountId` if the token does not contain
the account claim. Omit `apiKey` and `baseURL` when using the callback.
Use `onCredentials(next, request)` to persist rotated credentials and
`refreshLock(request, refresh)` to await refresh under a shared account lock.
The SDK authorizes only Codex model and response requests with these tokens.
For `provider: 'grok'`, use the same callback options with Grok subscription
credentials. The SDK checks the account after a refresh and rejects a token
for a different account. For `provider: 'google'`, return `{ apiKey }` from
`credentials`. The key goes only to the Gemini Interactions endpoint. Google
plan credentials and refresh callbacks are unsupported in embedded sessions.
Both providers require an explicit model and use host credentials independently
of CLI logins. Embedded engines do not generate conversation titles automatically.

For a JavaScript conversation, import `createGxEngine` from the same module.
The engine accepts one prompt at a time. Iterate the turn to consume text,
reasoning, and tool events, then await its result for the stop reason and token
usage. Leaving the loop early or aborting the supplied signal cancels the turn.

```js
const engine = await createGxEngine({
  workspace, stateDir, model, apiKey,
  confirm: async ({ toolCall }) => await askUser(toolCall.title),
});
try {
  const turn = engine.prompt("Read go.mod and tell me the module name.");
  for await (const event of turn) {
    if (event.type === "text_delta") process.stdout.write(event.delta);
  }
  const { stopReason } = await turn.result;
} finally {
  await engine.close();
}
```

Pass `instructions` to supply the complete system message. It accepts a string or an array of strings up to 64 KiB after joining nonempty entries with blank lines. With neither `instructions` nor the legacy `systemPrompt` option, the engine sends no system message.

Pass `tools` as an array of named tools or an object keyed by name to select the engine's tool set. Each host function supplies a description, JSON input schema, and `execute(input, { signal, sessionId, executionId, context })`. The execution ID identifies the model call across retries. The optional `toolContext` value stays in JavaScript. Callbacks can return text, a JSON value, or a typed `libfx.tool-result` with text and images. Thrown errors become tool errors in the conversation. An empty tool set disables built-in tools for that engine.

Mark a tool `writes: false` to let adjacent calls run together, up to 16 at a time. A tool declared `idempotent: true` defaults to this behavior. Other tools default to running alone. Set `writes: true` on an idempotent writer to make it wait for earlier calls and finish before later ones start. The model receives results in the order it requested them.

Pass `observe: { onEvent(event) { ... } }` to receive turn, model, tool, and journal events. For example, a host can pair `model.start` and `model.end` by execution ID and model call ID. Prompt text and tool arguments are omitted by default. Set `captureContent: true` on the observer to include bounded content. An optional `onError(error)` receives observer callback failures while the turn continues. A host tool can pass `context.observation?.childObserve()` as a child engine’s observer to link its events to the parent tool call.

JavaScript hosts with their own agent loop can use `createDurableAgentFactory` from `sdk/durable.mjs` to queue prompts, coordinate workers, and replay session output from a cursor. The harness contract is documented on that function. Pass the same `memory()` instance to agents that should share sessions for the lifetime of the process. The Node entry point exports `memory` and `wakeHandler`. Use `createGxAgent` from `sdk/node.mjs` for a durable agent backed by the native gx engine. Supply the same workspace, state directory, and model options as `createGxEngine`. Host tools must declare whether they are idempotent so an interrupted call can be recovered. Call `await agent.handOff()` to let a running tool finish before another worker resumes the turn. Pass `{ within: milliseconds }` to bound that wait. After a forced cutoff, a worker can retry an interrupted host tool declared idempotent. For other tools the model receives an uncertain-result notice. A deliberate cutoff preserves the turn’s crash count. The agent hands off work on SIGTERM by default. Use `handOffOnSigterm: false` when the host manages shutdown.

```js
import { createGxAgent, memory } from './sdk/node.mjs';

const agent = createGxAgent({ workspace, stateDir, model, apiKey, durability: memory() });
try {
  const turn = agent.session('review').prompt('Summarize the failing test.', { messageId: 'review-1' });
  for await (const event of turn) {
    if (event.type === 'text_delta') process.stdout.write(event.delta);
  }
  await turn.result;
} finally {
  await agent.close();
}
```

Without an explicit durability, gx chooses local Workflow storage under `GX_SESSIONS_DIR` (or a temporary directory) and Vercel storage on Vercel deployments.

For storage across processes, `sdk/durable/world.mjs` accepts an application-supplied Workflow World. The `local()` and `vercel()` adapters in `sdk/durable/` load their Workflow packages on first use. From the checkout, run `npm ci --prefix sdk/durable` to install the locked versions used by fx.

For an xterm.js frontend connected to a gx process through a pseudoterminal, import `xtermAdapter` from `sdk/xterm.mjs`. Forward PTY output to `adapter.write(bytes)`, send both `adapter.onData(send)` and `adapter.onKeyData(send)` to the PTY, and use `adapter.onResize(({ cols, rows }) => resize(cols, rows))` to update its dimensions. Each subscription returns an unsubscribe function. The Node entry point also exports the adapter.

To discover AI Gateway language model IDs before opening an engine, import `listModels` from `sdk/browser.mjs` or `sdk/node.mjs` and call `await listModels({ apiKey })`. It returns the IDs in sorted order and accepts an optional `fetch` implementation. The browser module also exports in-memory persistence and the xterm adapter. Go hosts targeting `GOOS=js GOARCH=wasm` can run the Go SDK with `sdk.Options{InMemory: true}` and a host-provided workspace filesystem. Export the engine checkpoint and pass it to `sdk.Open` to continue the conversation in a new instance.

### Node backend selection

From `sdk/node.mjs`, call `await getBackendInfo({ surface: 'agent' })` or use `surface: 'terminal'` to inspect the available backend and each failed attempt. The engine, durable agent and terminal accept `backend: 'auto'` (default), `'native'` or `'wasm'`. Automatic selection tries the native addon first. If native startup fails, gx tries WebAssembly. A native session ID requires native resume. Cancellation, unsupported model options, and model metadata errors skip the retry. Once a backend starts a session, errors propagate to the caller. If native startup and WebAssembly loading both fail, the factory rejects with an `AggregateError` containing both errors in that order. The stock native addon provides the agent. The terminal uses the terminal WebAssembly build.

Pass a module object, local path or file URL as `nativeAddon` to try a specific addon. The asynchronous factories also accept ES modules with a default export and top-level await. The synchronous `openCore()` entry point needs a synchronously loadable module. gx checks `libgxApiVersion` when the addon exports it and continues to accept older unversioned gx addons.

To diagnose a failed probe, inspect `attempts[i].reason.code`. For example, `LIBFX_NATIVE_ARTIFACT_MISSING` means the requested file is missing. If the file exists but one of its dependencies is missing, the code is `LIBFX_NATIVE_LOAD_FAILED`. The optional `reason.causeCode` contains the underlying loader code. When you explicitly select a backend and supply its file, the factory propagates the loader error.

Node reuses compiled WebAssembly modules by absolute file path, including equivalent file URLs. A failed read or compilation can be retried after repairing the file. Each engine starts its own runtime.

To install both WebAssembly assets locally with the matching Go runtime, run

```sh
mkdir -p dist
GOOS=js GOARCH=wasm go build -o dist/gx-acp.wasm ./sdk/wasm
GOOS=js GOARCH=wasm go build -tags gx_terminal -o dist/gx-term.wasm ./sdk/wasm
runtime="$(go env GOROOT)/lib/wasm/wasm_exec.js"
[ -f "$runtime" ] || runtime="$(go env GOROOT)/misc/wasm/wasm_exec.js"
cp "$runtime" dist/
GX_TEST_WASM_DIR="$PWD/dist" node sdk/node-backend.test.mjs
```

Use `nativeAddon: false` to skip native loading or pass a custom `wasm` path, URL, bytes or compiled module. Go WebAssembly uses `wasm_exec.js` and the Node filesystem. It runs in the host process with access to local files. Use trusted modules only. WebAssembly engines keep session history in memory. Export a checkpoint to reopen a conversation. Use `backend: 'native'` for sessions reopened by ID.

### Browser WebAssembly

The WebAssembly ACP host and Go `ServeACP` with `InMemory: true` keep a private session list for the lifetime of each stream. Use `session/remove` to discard one conversation, or export a checkpoint before closing the stream to keep it. A running prompt must finish or be cancelled before removal. An embedded client can supply up to 64 KiB of host instructions through `clientCapabilities.libfx.instructions` at initialization. Those instructions apply to the connection. Only the editor’s session prompt is saved with the conversation.

To serve ACP over JavaScript Web Streams, build the core with `GOOS=js GOARCH=wasm go build -o gx-acp.wasm ./sdk/wasm`. Load the matching Go distribution’s `wasm_exec.js` and supply a Go-compatible JavaScript filesystem with the workspace directory. Import `serveACP` from `sdk/browser.mjs` and call `serveACP({ wasm, workspace, stateDir, model, apiKey }, input, output)`. The `wasm` option accepts an asset URL, a Fetch response, bytes, a compiled module, or a promise of the response, bytes, or module. Sessions sharing the same source reuse the compiled module. The ACP streams carry newline-delimited UTF-8 messages. Closing input ends the session and closes output. An optional `signal` interrupts the connection.

For a browser worker with files supplied by the host, import `createWorkspaceFS` from `sdk/browser.mjs`. After loading `wasm_exec.js` and before starting the core, set `globalThis.fs = createWorkspaceFS({"/project/note.txt": "Contents"})` in that worker. Pass `workspace: "/project"` and `stateDir: "/profile"` to `serveACP`. The snapshot accepts UTF-8 strings, byte arrays, and empty directories specified as `null`. The core can read these files during a turn. Pass a `fetch(url, init)` callback to route model requests through the host. Each WebAssembly instance uses its own callback and streams the returned response body. For a high-level browser session, call `await createGxEngine({ wasm, workspace, stateDir, model, apiKey })` from `sdk/browser.mjs`. Iterate over `engine.prompt(text)` to receive text and tool events, or await the turn’s `result`. To use a custom OpenAI-compatible endpoint, pass `provider: { name: "local", baseUrl: "https://example.com/v1" }` alongside the model and API key. Export `await engine.checkpoint()` before closing and pass the bytes as `checkpoint` to reopen the conversation. The browser entry point also exports `createGxAgent` for durable sessions using `memory()` or a supplied store. To let gx create and edit files in memory, pass `{ writable: true }` as the second argument to `createWorkspaceFS`. Call `fs.snapshot()` to review the resulting bytes or restore them in a new worker.

To embed the interactive gx terminal in a browser, build its WebAssembly module with `GOOS=js GOARCH=wasm go build -tags gx_terminal -o gx-term.wasm ./sdk/wasm`. Load the matching `wasm_exec.js` and configure the workspace filesystem as above. Pass the compiled terminal module and `terminal: xtermAdapter(xterm)` to `createGxTerminal({ wasm, terminal, workspace, stateDir, model, apiKey })` from `sdk/browser.mjs`. Await `interactive` for the first prompt and `exited` for the exit code. Clipboard commands use `navigator.clipboard` when available. Supply `clipboard: { writeText }` to handle copies in the host or `clipboard: null` to disable them. Supply `openUrl(url)` to handle links opened from the terminal. Use the `env` option for per-terminal environment settings such as `{ NO_COLOR: "1" }`. A writable workspace filesystem retains session journals, prompt history, and preferences in the profile directory. To resume after reloading, save `fs.snapshot()` after the terminal exits, restore it with `createWorkspaceFS(saved, { writable: true })`, and use `/resume` to pick the conversation.

A Node prompt accepts text, resources, and up to eight PNG, JPEG, GIF, or WebP images.
For example, pass `[{ type: "text", text: "Explain this screenshot." }, { type: "image", data: pngBuffer, mimeType: "image/png" }]`.
Image data can be canonical base64, an ArrayBuffer, a view such as Buffer, or a Blob with its MIME type.
A resource accepts `uri` and optional `text` directly or under `resource`.
Pass `resizeImage({ bytes, mimeType })` to `createGxEngine` to convert images before submission.
Return `{ bytes, mimeType }` directly or through a promise. gx checks the converted images against the size limits.
An image supplied only by source reference skips the hook. Cancelling during a Blob read or conversion ends the turn before gx sends the prompt.

Each turn has one event reader. Consume it while the model is answering. If the reader falls behind, gx pauses delivery at 256 unread events or 1 MiB of buffered frames. A larger individual frame can be delivered on its own. A `tool_start` event includes the full input up to 64 KiB of JSON. Larger inputs have `inputTruncated: true` and a UTF-8 `inputPreview`. The tool receives the full input. Breaking out of the loop cancels the turn. Pass an already-aborted signal to skip a prompt without contacting the provider.

Pass the saved `engine.sessionId` as `sessionId` to reopen the conversation.
After a process exits during a model request, call `engine.resume()` on the
reopened session. It returns a streaming turn, or `null` when there is no
unfinished work. To transfer an active turn deliberately, call
`turn.cancel({ reason: "handoff" })`, await `turn.result`, and close the
engine before opening its session in the next host. A resumed JavaScript
turn retains its original ID. A new prompt gets an ID automatically. Passing the same explicit `turnId`
continues the matching open turn or acknowledges the last completed
turn with empty usage and no further model call. Older sessions and turns
started outside the JavaScript SDK can have a null ID.

If gx stopped after starting a tool and before saving its result, recovery
emits a failed `tool_end` and tells the model that the tool may have partly run.
Pass `onAmbiguous` to `resume()` or to `prompt()` with the open turn ID
when the host can check the tool's effects. The synchronous callback receives
`{ executionId, name, input }` for each interrupted call. Returning
`"rerun"` retries that call under its original ID and permission rules.

Call `await turn.yield()` to request a pause before the next model request.
The call acknowledges the request. Await `turn.result` to see whether the
turn finished or reached the pause and returned `stopReason: "yielded"`.
Use `engine.resume()` to continue. For a deadline, pass `{ yieldAt }` to
`prompt()` or `resume()` with a Unix timestamp in milliseconds. Each
invocation can send its first model request even when the deadline has passed.

To move completed or interrupted text and image turns to a fresh profile, call
`const checkpoint = await engine.checkpoint()` while the engine is idle.
Pass the returned bytes as `checkpoint` when creating the next engine.
Checkpoints have a 4 MiB limit. They can carry completed local tool calls,
tool images, Gateway provider-executed results, and provider-bound reasoning.
gx writes FXCP version 4 when history contains frozen runtime instructions or
context notes. Otherwise it writes version 3 for host-stored or dropped images and version 2
for self-contained history.

To keep prompt pixels in a host store, supply `writeCheckpointImage(digest, bytes)` when opening the engine. gx waits for the write before sending the prompt. The digest is the lowercase SHA-256 of the final image bytes, after any resize. Store them under that name and return once they are durable. With the writer configured, checkpoints reference stored prompt images by digest. Earlier inline images keep their original representation while retained. The host-backed session keeps the newest images from completed turns, up to 4,096 images and 512 MiB of decoded pixels. Prompt images and tool-result images share that budget. An open turn can still use its own images alongside them. When a completed turn pushes older images out, the next model request receives a notice in their place. Restore applies the destination’s image budget before reading from the host store. Images that fall outside the new budget can already be absent from the store.

To restore an fx session, pass the FXSN bytes as `journalSnapshot` and any later record bytes in sequence as `journalRecords` to `createGxEngine`. A fresh session can also replay records starting at sequence 1. Call `engine.resume()` to continue the open turn. A recorded tool result is reused. If only the intent was recorded, the host can decide whether to rerun it with `onAmbiguous`. Queued steering is delivered at the next boundary of its turn. A queued follow-up is available through `resume()` after that turn closes. History replacement restores the compacted context and any retained turns.

Pass a host store as `persistence` to `createGxEngine` to record a live turn. gx loads the saved journal when the engine opens. It waits for the store before sending the first model request, placing new input, or reporting a turn as complete or yielded. Later progress and tool results can be saved in the background. Records queued behind a slow append are written together in sequence. A tool runs only after the host accepts the intent record. If another writer takes over, reject the append with `FxFencedError`. The turn’s event stream and result report `FX_JOURNAL_APPEND_FAILED` with the store error in `cause`. A later engine can reopen the store and use `resume()` to inspect and resolve an interrupted turn.

Each turn starts with a full progress record. Later records reference the previous progress sequence and store newly added tool steps, files, and steering inputs. If earlier entries change, gx writes the turn in full again.

Live journals reference host-stored prompt and tool images by digest. If the store refuses a tool image, gx still delivers it to the model and saves its bytes inline so the session can reopen it. When reopening a journal, supply the corresponding image reader. gx also accepts the image store attached to an fx persistence object through `Symbol.for("libfx.persistenceImages")`, using its `put` and `get` methods. If an image is missing or its bytes do not match, opening the journal fails with `FX_JOURNAL_IMAGE_MISSING`. The error’s `image` property identifies the SHA-256 digest. If the store throws during a read, the caller receives the original error.

A store can also implement `saveCheckpoint({ through, data })`. By default gx saves a snapshot after at least 1 MiB of journal records, when a turn ends or yields with no input waiting. Set `checkpointAfterBytes: 0` to save at every eligible turn boundary. `through` is the last journal cursor covered by the snapshot. Return the snapshot and any records after that cursor from `load()`. A failed checkpoint save emits `checkpoint.error` and gx retries at a later boundary.

When gx compacts an active turn, it saves the summary and the remaining tool steps in one journal append. gx can resume from that record. For handoff to fx after compaction within a turn, use a checkpoint saved when the turn yields. With the raw journal alone, the local fx reference build can report a tool already covered by the summary as ambiguous.

The Node SDK exports `createMemoryPersistence()` for tests and interchange with fx. The store copies each append, rejects a competing writer with `FxFencedError`, and returns the original cursor for a retried write. To import a host store into gx, pass the bytes and records returned by its `load()` method. The journal can be an async iterable of `{ cursor, data }` records.

```js
const { checkpoint, journal } = await store.load();
const engine = await createGxEngine({
  ...options,
  journalSnapshot: checkpoint?.data,
  journalRecords: journal,
});
```


To restore an fx or gx checkpoint
that references images in your store, pass `readCheckpointImage: digest =>
store.get(digest)` to `createGxEngine`. Return the original image bytes as an
`ArrayBuffer` or typed view, synchronously or asynchronously. The Node engine emits `checkpoint.mismatch` when a saved runtime version, host tool schema hash, or model differs from the current one. Its event includes the changed fields and both sets of values. An interrupted turn retains its partial reply and records the in-flight tool as aborted. Captured command logs stay with the original session. A checkpoint transfers the compaction summary and retained turns. Reopen the original session by ID to search its archived turns and tool results.

To add guidance to the running turn, call
`const guidance = turn.steer("Use the existing parser.")`. Its `id` is
available immediately. Await `guidance` for acceptance. The turn emits a
`user_message` with the same ID when the guidance joins the model history.
`await turn.withdraw(guidance.id)` returns `"withdrawn"` if gx removed it
before placement. Pending guidance survives a handoff with its turn.

Queue another request with `const next = engine.followUp("Run the tests.")`.
Await `next.accepted` for confirmation that gx saved the text, and await
`next` for the streaming turn when it starts. Follow-ups submitted by the
current host run automatically in submission order. After reopening a
session, call `resume()` for the unfinished turn and then once per saved
follow-up. Each call returns `null` when there is no more work.

## Verify a build

```sh
go test -count=1 ./...
go vet ./...
go test -race -count=1 ./...
```

The POSIX terminal tests need Python 3 and Git. The terminal fixture starts with a failing Go test and an unrelated user edit. It checks tool execution, diff review, cancellation and resume with both supported provider protocols. Windows CI also runs `python tests/platform/windows_console.py`. To check a configured account, set `GX_MODEL` and run `GX_LIVE_TEST=chat go test -count=1 -v ./tests/live`. Replace `chat` with `codex`, `gateway`, `google` or `grok` to select a different provider. This opt-in test makes two model calls with a synthetic tool and may incur charges. It sends no repository files.

### MCP context from JavaScript

A JavaScript host can import `createMcpAdapter` from `./sdk/mcp.mjs` and pass it an initialized MCP client. Select resource URIs and prompts explicitly. The adapter returns their text in `instructions` and callable tools in `tools`. Pass the instructions as part of the system prompt to `gx ask`. The host owns tool execution and can call `adapter.close()` to close the client.

JavaScript hosts can also import `createSkillsAdapter` from `./sdk/skills.mjs` to combine skill instructions, text resources, and host tools. In Node.js, `loadSkillFile(path, options)` from `./sdk/skills-node.mjs` reads a Markdown file with optional `name` and `description` frontmatter. Pass the resulting records to `createSkillsAdapter`. Its `instructions` can be supplied to `gx ask --system`, and the host retains the callable tools.

```js
const adapter = await createMcpAdapter(client, {
  resources: ["memory://project"],
  prompts: [{ name: "review", arguments: { language: "go" } }],
});
```

### Subscription sign-in from JavaScript

A host application can import the sign-in functions from `./sdk/chatgpt.mjs` for ChatGPT or `./sdk/grok.mjs` for Grok. For browser sign-in, call `startSignIn()`, keep the returned state and verifier on the server, and send the user to its `url`. Pass the saved object and the callback address the user pastes to `finishSignIn()`.

For device sign-in, call `startDeviceSignIn()` and show the user its `verificationUrl` and `userCode`. Call `pollDeviceSignIn()` at the returned interval, or let `completeDeviceSignIn()` wait for you. Both flows return credentials to the host application. Use `refreshCredentials()` to refresh them. Network operations accept an optional `fetch` implementation and `AbortSignal`. For Grok, `completeDeviceSignIn()` increases the polling interval when xAI asks it to slow down. Refresh verifies that the new token belongs to the original xAI account.

To authorize model requests from a JavaScript host, pass the provider specs to `createSubscriptionAuthorizer`. It accepts `codexSubscription` from `chatgpt.mjs`, `grokSubscription` from `grok.mjs`, and `googleApiKeySpec(() => sessionId)` from `google.mjs`. The Google spec takes a host credential of the form `{ apiKey }`.

```js
import { createSubscriptionAuthorizer } from "./sdk/subscription.mjs";
import { codexSubscription } from "./sdk/chatgpt.mjs";

const auth = createSubscriptionAuthorizer([codexSubscription], {
  credentials: ({ sessionId }) => readCredentials(sessionId),
  onCredentials: (updated, { sessionId }) => saveCredentials(sessionId, updated),
});
const url = "https://chatgpt.com/backend-api/codex/models";
const response = await auth.fetch(codexSubscription, url, fetch, url, {
  headers: { "session-id": sessionId },
});
```

The host supplies `readCredentials`, `saveCredentials`, and the session ID. Hosts with multiple authorizers can share a `createCredentialMemory()` instance to coordinate refreshes. Hosts with multiple processes can supply `refreshLock(request, refresh)` and await `refresh()` while holding the account lock.

For a custom OpenAI-compatible server, import `customProviderDefinition` and `customProviderSpec` from `./sdk/custom-provider.mjs`. Pass an object with `name`, `baseUrl`, and optional model settings to `customProviderDefinition`, then pass its result and a session ID callback to `customProviderSpec`. The host supplies `{ apiKey }` for the configured chat endpoint. The generated settings JSON contains the provider configuration without the key.
