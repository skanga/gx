# Tool permissions

gx defaults to **auto**. In **ask**, each tool call requires approval unless a grant or rule covers it. The prompt includes the arguments and a diff for a file change. **Full access** skips routine approval prompts. A matching saved deny for a file mutation still blocks it. An interrupted operation with an unknown outcome still requires a fresh decision before a repeat.

For a direct command such as `git push origin feature/search`, gx checks whether the named branch matches the current worktree’s HEAD. If it matches, gx supplies the branch name to the automatic reviewer. This check reads local Git metadata and grants no permission on its own.

Short shell commands show the proposed command and working directory in the inline approval prompt. Enter runs the command once by default. A numbered key selects the matching choice immediately. When offered, the second choice remembers the exact command for this session. A command that exceeds the terminal height opens in a full-screen review at its first line. Use the wheel or Page Up and Page Down to read it. The choices stay visible while you scroll. Escape interrupts the request.

To give the agent instructions with a decision, highlight the one-time approval or denial choice, press Tab, type or paste the comment, and press Enter. Digits are text while editing. Up and Down switch choices and preserve each draft. gx sends the submitted comment after all tool results from that batch and retains it when you resume the session.

At a tool approval on the main screen, Ctrl+C denies the operation, discards both comment drafts, and lets the agent continue. Escape interrupts the turn. A paste alone cannot choose an option.

A file edit opens a review screen at the end of the proposed diff. Use the wheel or Page Up and Page Down to inspect changes and earlier turns. Scroll back to the file name and choices to approve. Enter confirms the highlighted choice, initially **Apply once** or **Reveal once**. Pressing a numbered key chooses that option immediately. Escape cancels the request.

At an inline tool prompt, use the arrow keys to highlight an approval choice and press Enter, or press its number to choose it immediately. The initial selection is **No**. **Yes** approves one call. When gx offers **Yes, for this session**, the prompt shows the scope of the grant. You can also type `y`, `n`, or `session` and press Enter.

The interactive `/permissions remember` and `/permissions revoke` commands open with **Confirm** selected. Press Enter to apply the displayed rule change, or choose **Cancel** to keep the current rules. Use `/permissions` to find the rule ID for revocation.

For `install_skill`, **Yes, for this session** covers the selected skill from that source until you close the session. A sibling skill prompts separately. To keep a decision after restart, use `/permissions remember allow install_skill {"source":"example/pack","skill":"lint"}` and confirm it. You can also save a deny. The rule applies to those exact arguments when you resume the same session. Confirming the rule leaves installation for a later tool call.

For `web_fetch`, gx shows the canonical domain before making a network request. In ask and auto modes, an approval for the open session covers that domain. To allow a host in `settings.json`, use an exact lowercase rule such as `{"permission":{"web_fetch":{"domain:example.com":"allow"}}}`. A wildcard allow still requires approval. A matching deny also applies to cached results. To save a decision for a single request across restarts, use `/permissions remember allow web_fetch {"url":"https://example.com/docs"}` or change `allow` to `deny`. A different path on the same host requires its own decision.

An exact `read_tool_result` rule covers the submitted handle, search, or page arguments. For example, `/permissions remember deny read_tool_result {"request":{"handle":"t1"}}` blocks that exact call after you resume the session. Reads with different arguments are evaluated separately.

You can also save an exact decision for `ask_user_question`. A saved deny skips the matching questionnaire before gx opens the picker or sends the question to a parent agent. Changing the wording or options creates a different request.

For `monitor start`, gx saves the same command rule as a shell run in that directory and execution environment. The monitor label can change without changing that rule. For `monitor list` and `monitor stop`, gx matches the submitted arguments, including the monitor ID for a stop.

You can save an exact rule for a shell job control before the job exists or after it exits. Use `shell` with `action: "interact"` to poll or send input, or `action: "stop"` to stop it. The rule matches the submitted arguments, including the job ID, input text, and wait or force options.

In auto, gx sends actions outside the rules below to the configured reviewer. The reviewer receives the user request, canonical target and proposed action. File changes include the prepared diff. Shell launches identify the executable, working directory and command. Terminal input includes the receiving session and recent output; MCP calls include the discovered tool schema. A clear verdict allows execution. A flagged verdict holds the action and returns the reason to the agent. If the reviewer is unavailable, gx asks the user. If the prompt cannot open, gx holds the action and returns `review_unavailable` to the model.

A review can include up to 16 earlier tool results from the same turn. gx selects results from completed tool-call groups, skips permission feedback, and gives the newest results priority within an 8 KiB evidence budget. The reviewer sees which entries were shortened or omitted. File contents, command output and model-authored questions are labeled as untrusted. Answers from the user have a separate label.

When a question's answers are stored behind a preview, the reviewer can read them through a review-specific handle. Each review allows four reads, up to 32 KiB per read and 64 KiB total. A clear verdict requires byte ranges covering every stored answer. A search helps locate text, and leaves the range requirement in place.

Declining a prompt records a failed tool reply with reason `user_denied`. A profile restriction reports `policy_denied`, and a call that requires an interactive prompt in noninteractive mode reports `permission_required`. A reviewer caution records a held result with reason `review_caution` and any review advice. Resuming the session preserves these results and their original tool call IDs.

Automatic review allows 64 KiB per action field after escaping nonprinting characters. For a file change, the complete set of labeled diff rows must also fit within 64 KiB. Missing required evidence or an oversized action returns `review_evidence_incomplete` before contacting the reviewer. The model can submit a smaller change for review.

During one turn, gx remembers up to 64 reviewer cautions and incomplete-evidence holds by tool name and exact argument bytes. Repeating a held call under a fresh call ID returns the original advice. Changing the arguments allows a fresh review. If you decline an external file change, repeating the same write or edit through another path to the same file also preserves your decision. A new user turn starts with fresh decisions.

An unavailable reviewer can recover during a turn. After 64 unavailable reviews that left an action held, gx stops contacting the reviewer for that turn. Routine actions and explicit approvals still work.

Run `gx permissions` or `gx permissions --json` to inspect the configured mode. Inside gx, `/permissions` shows the active mode. `/permissions ask`, `/permissions auto` and `/permissions full-access` save a profile default for future launches. `/permissions reset` saves ask mode. gx selects the mode in this order, from highest priority to lowest: a launch flag, `GX_MODE`, `GX_PERMISSION_MODE`, the repository override in the profile’s `settings.json`, the default saved by `/permissions`, the profile-wide `permission_mode` in `settings.json`, and finally `auto`. To set a repository override, put `"permission_mode": "ask"` under `workspaces["/absolute/path/to/repository"]` in the user profile. Run `gx config get permission_mode --show-origin` from the repository to check which setting won. `/mode` changes only the current process. At an approval prompt, `y` approves once. Typing `session` approves the scope printed immediately above the prompt. For a file inside the workspace this covers reads, lists, searches and edits throughout that workspace. For an external file it covers the displayed operation category under the containing directory. Shell grants match the exact command and working directory. `/permissions` lists active grants. Resetting permissions, switching sessions or exiting clears them. Use `/allowlist add tool read_file` to allow a tool category in the current workspace, or `/allowlist add command go test ./...` to allow that exact command in a working directory inside the workspace. The edit category covers both file creation and editing. Add `global` before `add` to change the profile-wide list. A workspace permission setting overrides the global rules, including when the workspace rule list is empty. Removing the last rule leaves the empty override in place. Resetting the last allowed entry removes the override if no other rules remain. Use `/allowlist view effective`, `view workspace` or `view global` to inspect the lists. Use `remove` with the original target or `reset commands|tools|urls|web-fetch-domains|all` to remove rules from the chosen scope. Use `/allowlist add web-fetch-domain example.com` to approve fetches from that exact host. URL patterns have their own rule category. New profiles store rules under `permission` in `settings.json`. Existing gx profiles continue to use `allowlist.json` for scopes without a permission setting, unless a global permission setting applies. A command pattern such as `go test *` can match arguments in a single static command. An unquoted `*` matches any number of bytes and `?` matches one. Shell operators, redirections and expansions still go through the normal approval flow. POSIX single-quoted literals can contain spaces and punctuation. Windows wildcard matching excludes single quotes and percent expansion because gx uses cmd.exe there.

On a child’s screen, the footer shows the mode its next tool call will use. Shift+Tab cycles that child’s mode and saves the selection as the default for future launches. Use `/mode ask` to change just that child for the current session, or `/permissions ask` to save the launch default too. A child with no override uses its own profile mode if set, then its parent’s current mode.

Run `gx config get permission --show-origin` to inspect the rules stored in the profile and workspace override. To inspect one tool or target, use a dotted key such as `permission.read` or `permission.read.notes.txt`. Add `--global` or `--workspace` to inspect one settings layer.

## How rules interact

Use lowercase setting names such as `permission` and `permission_mode`. gx accepts ASCII case variations of the actions `allow`, `ask`, and `deny`. Spaces around an action are invalid. A workspace policy replaces a valid global policy. If the global policy is malformed, fix it before using the workspace override.

For command rules, use `bash` or `run_command`. A blanket `shell` denial also blocks monitor launches. Allowing visibility of the shell tool alone does not authorize a command. For example, with `{"permission":{"bash":{"*":"deny","echo *":"allow"}}}`, gx can run `echo hi` inside the workspace. The redirection in `echo hi > note` makes the wildcard allow inapplicable, so the denial still applies.

A matching session grant or exact saved approval can satisfy an `ask` rule. A configured denial takes priority. A hook that requests confirmation or a retry with an uncertain outcome requires a fresh decision.

## Saved session rules

Use `/permissions remember allow|deny <tool-name> <arguments-json>` to remember one exact action. gx previews the rule and asks for confirmation. For example, `/permissions remember deny edit_file {"path":"version.txt","old_string":"1.0","new_string":"2.0"}` records a decision for that edit. Run `/permissions` to see the rule ID and `/permissions revoke <id>` to remove it.

Rules cover `shell`, `read_file`, `glob_files`, `grep_files`, `write_file`, `edit_file`, and `vision`. File rules match the submitted argument bytes and the resolved target. Writes and edits also match the original and proposed contents, the file identity, and the parents involved in the change. Replacing a file with an identical copy requires a fresh decision. Saved rules survive a restart with the conversation. A fork inherits the rules in effect at its selected turn.

## Files

In ask and auto modes, `settings.json` can give `read_file`, `glob_files`, and `grep_files` different rules by path. The shorter permission names are `read`, `glob`, and `grep`. gx checks the resolved target relative to the workspace root, or its absolute path outside the workspace. For a directory search, the target is the directory supplied to the tool. The last matching rule wins. For example, `{"permission":{"read":{"*":"deny","notes.txt":"allow"}}}` permits reading `notes.txt` and denies other `read_file` calls.

Use `edit` to configure both `write_file` and `edit_file`, or name either tool for a narrower rule. gx checks the file, its immediate parent, and each directory the operation would create. A deny on any of them blocks the whole operation before gx creates directories. To allow a write in ask mode without a prompt, cover all of those paths. For example, `{"permission":{"edit":{"reports/**":"allow"}}}` covers `reports` and files and directories beneath it.

- Listing, searching and reading text are routine, including outside the workspace. All modes exclude gx’s private Codex credential file from file tools, edit previews and project instructions. The exclusion follows symlinks and hard links to that file.
- Creating a file or changing a file inside the workspace is routine. Overwriting an existing external file requires review. Creation at an absent external path follows the pinned fx rule.
- Writes to Git hooks and config, SSH config and authorized keys, shell startup profiles, LaunchAgents and LaunchDaemons, XDG autostart, and fish startup config require review, including creation.
- For a write that creates directories outside the workspace, the session edit grant covers the nearest existing parent directory and its descendants. The prompt names that directory. Later writes there can use the grant. Reads still follow their own rules. When an existing file already matches and confirming that fact requires approval, gx asks whether to reveal the match.
- Edit approval covers the resolved path and its exact previous contents. After approval, gx checks the preview against the current file, directories, and rules. If they changed, gx evaluates the updated edit and asks again when it requires approval. gx sessions serialize the final check and replacement for each target. Independent editors can still change a file between that check and replacement. On Unix, gx syncs the file and parent directory before reporting success. The applicable project instructions come from the workspace root and the target's ancestor directories. External instruction files and siblings are outside that scope.

## Image inspection

In ask and auto modes, gx checks the `vision` rules in `settings.json` for each image in a request. For example, `{"permission":{"vision":{"*":"ask","*/private/*":"deny"}}}` asks for approval and blocks inspection of files under a directory named `private`. Rules match canonical file paths. Requests using attachment IDs match the target `vision`. The last matching rule for each target wins. If any target is denied, gx sends no images from the request to the vision provider.

gx opens the canonical file shown at approval. If that file is replaced, gx reports the failed inspection and sends no images from the request. Edits made in place to the approved file are visible when gx reads it.

At an approval prompt, `session` grants access to each listed image path for the open session. A later request may reuse those paths in any order. When you approve a delegated image inspection through the parent, the parent keeps the session grant. Choosing `yes` approves only the pending inspection. A saved rule created with `/permissions remember` also matches the exact submitted arguments, including the focus and image order, and survives a restart.

## MCP tool rules

When gx asks to run an MCP tool, the terminal shows its prefixed name and JSON arguments. An ellipsis marks arguments that extend past the edge of the terminal. Choose **Allow once**, **Allow this MCP tool for this session**, or **Deny**. A session approval also covers calls to the same tool with different arguments. Other tools on that server still need their own approval.

Use `/allowlist workspace add mcp deny mcp_fixture_*` to hide and deny every tool on the fixture server. To permit one tool, add `/allowlist workspace add mcp allow mcp_fixture_read` afterward. Replace `workspace` with `global` for a profile-wide rule, or `add` with `remove` to delete the same rule.

Each rule takes an action (`allow`, `ask`, or `deny`), a tool pattern and an optional target pattern. Both patterns match the prefixed MCP tool name, such as `mcp_fixture_read`. A star matches any number of bytes and a question mark matches one byte. The target defaults to `*`. The last matching rule controls the call. A rule denying all targets also hides the tool from search and schema lookup unless a later rule permits a target. Full-access mode bypasses saved MCP rules.

## Shell

The shell runs with the user's operating-system permissions. gx removes GX_API_KEY and OPENAI_API_KEY from its child processes’ environment. Command approval does not isolate processes or restrict which files they can read. Use ask mode when working with an unfamiliar project. An approved package test or build can execute its repository scripts and those scripts' dependencies.

The following single-command forms can run directly in auto mode inside the workspace. The fixed executable paths and option checks follow the corresponding families in fx's command_effect.zig.

- On all three target platforms, `pwd` and `pwd -P` return the resolved working directory.
- On Linux and macOS, `ls` accepts a bounded list of paths and the short options `1aAdFlnp`. `cat`, `wc`, `head`, `tail` and `grep` accept restricted stdin forms. Passing a filename to those five commands requires review. Supported `printf` formats accept literal characters, newline escapes, `%%` and `%s`. `which` accepts command names.
- Git supports common read-only forms of `status`, `diff` and `log`, plus `remote -v` and `worktree list`. Supported options include `status --short --branch`, `diff --stat` and `log -n 5`. gx uses a system Git binary with isolated configuration, disables external diff and text conversion, and sends unfamiliar repository configuration to review.
- With a regular package.json in the working directory, the exact forms `test`, `run build` and `run lint` are routine for npm, pnpm, yarn and bun. With a regular build.zig, `zig build` and `zig build test` are routine. The executable selected by PATH must be a system installation. Node and the supported package managers also accept `-v` and `--version`.
- Other shells and commands go to review, including `go test`, arbitrary package scripts, installers, Git fetch, shell expansion, pipelines, chains and redirections other than a literal trailing ` 2>&1`. gx deliberately accepts fewer forms here than fx, which also handles multi-stage command parsing.

On Unix, cancellation targets the shell's process group. On Windows, gx starts the command in a separate process group and uses taskkill with the tree option. Cross-compilation establishes build compatibility. Native interruption tests establish runtime behavior for each platform.

In the interactive composer, Tab completes each part of an allowlist command. For example, type `/allowlist global add tool ` to see tool names for a profile-wide rule. Enter submits the selected rule. For a shell command rule, complete `command` and type the command pattern yourself.
