package workspace

import (
	"bufio"
	"fmt"
	"io"
	"path/filepath"

	"gx/internal/attachment"
)

// Sniff the already-authorized file descriptor. Edits and instruction reads
// keep their text-only semantics.
func (a *Action) readFile() (string, error) {
	a.FullFileView = false
	a.ReadImage = nil
	f, err := a.workspace.openTextFile(a.Target)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	header, err := r.Peek(12)
	if err != nil && err != io.EOF {
		return "", err
	}
	mime := attachment.MediaType(header)

	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	const maxRaw = attachment.MaxEncodedImageBytes / 4 * 3
	rel, _ := a.workspace.relative(a.Target)
	if mime == "" {
		return a.readLines(r, info.Size(), rel)
	}
	reason := ""
	var data []byte
	var width, height uint32
	switch {
	case info.Size() > 10<<20:
		reason = "the file exceeds read_file's 10 MiB read limit"
	case info.Size() > maxRaw:
		reason = "the image exceeds the 5 MiB encoded attach limit"
	default:
		data, err = io.ReadAll(io.LimitReader(r, maxRaw+1))
		if err != nil {
			return "", err
		}
		width, height = attachment.Dimensions(data, mime)
		switch {
		case len(data) > maxRaw:
			reason = "the image exceeds the 5 MiB encoded attach limit"
		case int64(len(data)) != info.Size():
			reason = "the file changed while it was being read"
		case width == 0 || height == 0:
			reason = "the image dimensions could not be verified"
		case width > attachment.MaxImageDimension || height > attachment.MaxImageDimension:
			reason = "the image exceeds 8000 pixels per side"
		}
	}
	if reason != "" {
		return fmt.Sprintf("<path>%s</path>\n<content>image not attached: %s (%d bytes); %s. Use an available image tool to save a smaller copy to a new file, then read_file the copy.</content>", rel, mime, info.Size(), reason), nil
	}
	img, err := attachment.ImageFromBytes(filepath.Base(a.Target), data)
	if err != nil {
		return "", err
	}
	a.FullFileView = true
	a.ReadImage = &img
	return fmt.Sprintf("<path>%s</path>\n<content>image attached (%s, %d bytes)</content>", rel, mime, len(data)), nil
}
