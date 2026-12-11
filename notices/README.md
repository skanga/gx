gx is a Go port of the fx terminal coding agent. The fx reference for this port is vercel-labs/fx revision f920bc0ea. The JavaScript session coordinator in sdk/durable.mjs and terminal adapter in sdk/xterm.mjs are adapted from the fx SDK. Its copyright attribution and Apache License are included in fx-LICENSE.

The executable includes the Go runtime and standard library. The anchored diff implementation in internal/session/diff is adapted from Go's internal/diff. Its source retains the original copyright notice. The pure-Go decoder in internal/webfetch/zstd is copied from Go 1.26.1's internal/zstd. Both use the license in Go-LICENSE.

Terminal support uses github.com/charmbracelet/x/term and golang.org/x/sys. Their notices are included in this directory.
Terminal text width measurement uses github.com/rivo/uniseg. Its license is in uniseg-LICENSE. Session tables use the Unicode 17.0 width and emoji data from fx. The data license is in Unicode-LICENSE.

Terminal Markdown rendering uses github.com/yuin/goldmark. Its license is in goldmark-LICENSE. Fenced-code language profiles are ported from fx. The eight JSON palettes in internal/syntax/themes are copied from fx’s src/core/shared/themes and covered by fx-LICENSE.

Interactive shell jobs use github.com/creack/pty. Its license is in creack-pty-LICENSE.

Terminal command summaries use the shell parser from mvdan.cc/sh/v3. Its license is in mvdan-sh-LICENSE.

The macOS notification chimes come from fx and use cuelume sound recipes. Their attribution and license are in cuelume-LICENSE.
