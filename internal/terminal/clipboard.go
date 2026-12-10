package terminal

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gx/internal/attachment"
	"gx/internal/model"
)

type clipboardResult struct {
	offer         *pasteOffer
	disableEvents bool
	text          string
	image         *model.Image
	notice        string
}

type clipboardRead struct {
	result   <-chan clipboardResult
	cancel   context.CancelFunc
	finished <-chan struct{}
}

func (r *clipboardRead) start(platform string, imageOnly bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	result := make(chan clipboardResult, 1)
	finished := make(chan struct{})
	r.cancel, r.result, r.finished = cancel, result, finished
	go func() {
		defer close(finished)
		defer cancel()
		value := readLocalClipboard(ctx, platform, imageOnly)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			value = clipboardResult{notice: "clipboard read timed out"}
		}
		result <- value
	}()
}

func (r *clipboardRead) stop() {
	if r.cancel != nil {
		r.cancel()
		<-r.finished
	}
	*r = clipboardRead{}
}

func remoteClipboard() bool {
	return os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_CLIENT") != "" || os.Getenv("SSH_TTY") != ""
}

// Bound both output streams even if a helper keeps writing until its deadline.
type clipboardBuffer struct {
	data     bytes.Buffer
	limit    int
	overflow bool
	stop     context.CancelFunc
}

func (b *clipboardBuffer) Write(p []byte) (int, error) {
	n := min(len(p), b.limit-b.data.Len())
	b.data.Write(p[:n])
	if n < len(p) {
		b.overflow = true
		b.stop()
	}
	return len(p), nil
}

func readLocalClipboard(ctx context.Context, platform string, imageOnly bool) clipboardResult {
	if remoteClipboard() {
		return clipboardResult{notice: "Use your terminal's paste shortcut to paste over SSH."}
	}
	if platform == "darwin" {
		img, err := macClipboardImage(ctx)
		if err != nil {
			return clipboardResult{notice: "couldn't read the clipboard image"}
		}
		if img != nil {
			return clipboardResult{image: img}
		}
	}
	if imageOnly {
		return clipboardResult{notice: "no image found on clipboard"}
	}
	ctx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	var cmd *exec.Cmd
	switch platform {
	case "linux":
		cmd = exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-o")
	case "darwin":
		cmd = exec.CommandContext(ctx, "pbpaste")
	default:
		return clipboardResult{notice: "Use your terminal's paste shortcut on this platform."}
	}
	out := clipboardBuffer{limit: 16 << 20, stop: stop}
	diagnostic := clipboardBuffer{limit: 1024, stop: stop}
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	cmd.WaitDelay = 250 * time.Millisecond
	err := cmd.Run()
	if out.overflow {
		return clipboardResult{notice: "clipboard text is larger than gx can paste"}
	}
	if diagnostic.overflow {
		return clipboardResult{notice: "couldn't read the clipboard text"}
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return clipboardResult{notice: "couldn't read the clipboard: it took too long"}
		}
		msg := strings.Trim(diagnostic.data.String(), " \r\n\t")
		var exit *exec.ExitError
		if platform == "linux" && errors.As(err, &exit) && exit.ExitCode() == 1 && strings.HasPrefix(msg, "Error: target ") && strings.HasSuffix(msg, " not available") {
			return clipboardResult{notice: "no image or text found on clipboard"}
		}
		return clipboardResult{notice: "couldn't read the clipboard text"}
	}
	if out.data.Len() > pasteLimit {
		return clipboardResult{notice: pasteLimitNotice}
	}
	if out.data.Len() == 0 {
		return clipboardResult{notice: "no image or text found on clipboard"}
	}
	return clipboardText(out.data.Bytes())
}

func clipboardText(data []byte) clipboardResult {
	if !utf8.Valid(data) {
		return clipboardResult{notice: unsupportedPasteNotice}
	}
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
			return -1
		}
		return r
	}, string(data))
	if text == "" {
		return clipboardResult{notice: unsupportedPasteNotice}
	}
	return clipboardResult{text: strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")}
}

func macClipboardImage(ctx context.Context) (*model.Image, error) {
	dir, err := os.MkdirTemp("", "gx-clipboard-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "clipboard.png")
	const script = `on run argv
set pngData to the clipboard as «class PNGf»
set targetFile to open for access (POSIX file (item 1 of argv)) with write permission
try
write pngData to targetFile
on error errMsg
close access targetFile
error errMsg
end try
close access targetFile
end run`
	cmd := exec.CommandContext(ctx, "osascript", "-e", script, path)
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && ctx.Err() == nil {
			return nil, nil
		}
		return nil, err
	}
	img, err := attachment.LoadImage(dir, "clipboard.png")
	img.LocalPath = "" // Clipboard images have no source folder.
	return &img, err
}

// macOS applications accept either a file URL or the older filename list
// when pasting an attachment. Materialize and verify both before reporting success.
func copyClipboardFile(ctx context.Context, path string) bool {
	const script = `function run(args) {
		ObjC.import("AppKit");
		const path = args[0];
		const url = ObjC.unwrap($.NSURL.fileURLWithPath(path).standardizedURL.absoluteString);
		const pb = $.NSPasteboard.generalPasteboard;
		pb.clearContents;
		if (!pb.setStringForType(url, "public.file-url") ||
		    !pb.setPropertyListForType($.NSArray.arrayWithObject(path), "NSFilenamesPboardType"))
			throw new Error("Could not publish file");
		const files = ObjC.deepUnwrap(pb.propertyListForType("NSFilenamesPboardType"));
		if (ObjC.unwrap(pb.stringForType("public.file-url")) !== url ||
		    !files || files.length !== 1 || files[0] !== path)
			throw new Error("Could not verify file");
	}`
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", script, path).Run() == nil
}

func writeClipboard(text string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "pbcopy")
	case "linux":
		cmd = exec.CommandContext(ctx, "xclip", "-selection", "clipboard")
	default:
		return false
	}
	input := strings.NewReader(text)
	cmd.Stdin = input
	cmd.WaitDelay = 250 * time.Millisecond
	// os/exec ignores a broken stdin pipe when the helper exits successfully.
	// strings.Reader.WriteTo advances only by the bytes the pipe accepted.
	return cmd.Run() == nil && input.Len() == 0
}

func (t *Terminal) copyReply(target string, replies []string) {
	if len(replies) == 0 {
		t.print("No assistant reply to copy.\n")
		return
	}
	text := replies[0]
	if target != "" && target != "all" {
		found := false
		for _, item := range copyTargets(replies) {
			if item.name == target {
				text = item.text
				found = true
				break
			}
		}
		if !found {
			t.print("Copy target not found. Type /copy followed by a space to see targets.\n")
			return
		}
	}
	if !writeClipboard(text) {
		t.print("Failed to copy to clipboard.\n")
		return
	}
	t.print("Copied to clipboard.\n")
}
