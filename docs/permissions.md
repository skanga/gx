# Tool permissions

gx defaults to **auto**. In **ask**, every tool call waits for a user decision. The prompt includes the arguments and a diff for a file change. **Full access** allows every supported call. An interrupted operation with an unknown outcome still requires a fresh decision before a repeat.

In auto, gx sends actions outside the rules below to the configured reviewer. The reviewer receives the user request, original tool arguments, canonical target and proposed file diff. A clear verdict allows execution. A flagged verdict holds the action and returns the reason to the agent. An unavailable reviewer leaves the decision to the user.

## Files

- Listing, searching and reading text are routine, including outside the workspace. All modes exclude gx’s private Codex credential file from file tools, edit previews and project instructions. The exclusion follows symlinks and hard links to that file.
- Creating a file or changing a file inside the workspace is routine. Overwriting an existing external file requires review. Creation at an absent external path follows the pinned fx rule.
- Writes to Git hooks and config, SSH config and authorized keys, shell startup profiles, LaunchAgents and LaunchDaemons, XDG autostart, and fish startup config require review, including creation.
- Edit approval covers the resolved path and its exact previous contents. A changed path or file invalidates the preview. gx sessions serialize the final check and replacement for each target. Independent editors can still change a file between that check and replacement. On Unix, gx syncs the file and parent directory before reporting success. The applicable project instructions come from the workspace root and the target's ancestor directories. External instruction files and siblings are outside that scope.

## Shell

The shell runs with the user's operating-system permissions. gx removes GX_API_KEY and OPENAI_API_KEY from its child processes’ environment. Command approval does not isolate processes or restrict which files they can read. Use ask mode when working with an unfamiliar project. An approved package test or build can execute its repository scripts and those scripts' dependencies.

The following single-command forms can run directly in auto mode inside the workspace. The fixed executable paths and option checks follow the corresponding families in fx's command_effect.zig.

- On all three target platforms, `pwd` and `pwd -P` return the resolved working directory.
- On Linux and macOS, `ls` accepts a bounded list of paths and the short options `1aAdFlnp`. `cat`, `wc`, `head`, `tail` and `grep` accept restricted stdin forms. Passing a filename to those five commands requires review. Supported `printf` formats accept literal characters, newline escapes, `%%` and `%s`. `which` accepts command names.
- Git supports common read-only forms of `status`, `diff` and `log`, plus `remote -v` and `worktree list`. Supported options include `status --short --branch`, `diff --stat` and `log -n 5`. gx uses a system Git binary with isolated configuration, disables external diff and text conversion, and sends unfamiliar repository configuration to review.
- With a regular package.json in the working directory, the exact forms `test`, `run build` and `run lint` are routine for npm, pnpm, yarn and bun. With a regular build.zig, `zig build` and `zig build test` are routine. The executable selected by PATH must be a system installation. Node and the supported package managers also accept `-v` and `--version`.
- Other shells and commands go to review, including `go test`, arbitrary package scripts, installers, Git fetch, shell expansion, pipelines, chains and redirections other than a literal trailing ` 2>&1`. gx deliberately accepts fewer forms here than fx, which also handles configured allow rules and multi-stage command parsing.

On Unix, cancellation targets the shell's process group. On Windows, gx starts the command in a separate process group and uses taskkill with the tree option. Cross-compilation establishes build compatibility. Native interruption tests establish runtime behavior for each platform.
