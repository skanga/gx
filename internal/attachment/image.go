// Package attachment captures user-selected image files for a conversation.
package attachment

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"

	"gx/internal/model"
)

const (
	MaxImageBytes        = 20 << 20
	MaxEncodedImageBytes = 5 << 20
	MaxImageDimension    = 8000
)

func RequestMaxDimension(count int) uint32 {
	if count > 20 {
		return 2000
	}
	return MaxImageDimension
}

type LoadError struct {
	Path  string
	cause error
}

func (e *LoadError) Unwrap() error { return e.cause }
func (e *LoadError) Error() string {
	return imageErrorCode(e.cause) + ": " + e.Path
}

func imageErrorCode(err error) string {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "FileNotFound"
	case errors.Is(err, os.ErrPermission):
		return "AccessDenied"
	case errors.Is(err, syscall.ELOOP):
		return "SymLinkLoop"
	case errors.Is(err, syscall.ENOTDIR):
		return "NotDir"
	case errors.Is(err, syscall.ENAMETOOLONG):
		return "NameTooLong"
	default:
		return err.Error()
	}
}

func imageReason(err error) string {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "image file not found"
	case errors.Is(err, ErrUnsupportedImage):
		return "unsupported image type"
	case errors.Is(err, errImageTooLarge):
		return "image exceeds the 20 MiB limit"
	}
	return ""
}

func ImageNotice(err error) string {
	if reason := imageReason(err); reason != "" {
		return reason
	}
	return "failed to attach image: " + imageErrorCode(err)
}

func (e *LoadError) Diagnostic() string {
	reason := imageReason(e.cause)
	if reason == "" {
		reason = imageErrorCode(e.cause)
	}
	if strings.IndexFunc(e.Path, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return fmt.Sprintf("failed to attach image %q: %s", e.Path, reason)
	}
	return fmt.Sprintf(`failed to attach image "%s": %s`, e.Path, reason)
}

var ErrNotRegularImage = errors.New("NotRegularFile")
var errInvalidPath = errors.New("InvalidPath")
var errImageTooLarge = errors.New("ImageTooLarge")
var ErrUnsupportedImage = errors.New("UnsupportedImageType")

func LoadImages(root string, paths []string) ([]model.Image, error) {
	var images []model.Image
	for _, path := range paths {
		img, err := LoadImage(root, path)
		if err != nil {
			return nil, &LoadError{path, err}
		}
		images = append(images, img)
	}
	return images, nil
}
func LoadImage(root, path string) (model.Image, error) {
	path = strings.Trim(path, " \t\r\n")
	if len(path) >= 2 && (path[0] == '"' || path[0] == 39) && path[len(path)-1] == path[0] {
		path = path[1 : len(path)-1]
	}
	return LoadImagePath(root, path)
}

// LoadImagePath reads a decoded filename, preserving literal spaces and quotes.
func LoadImagePath(root, path string) (model.Image, error) {
	var img model.Image
	if path == "" {
		return img, errInvalidPath
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return img, err
		}
		path = filepath.Join(home, path[2:])
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return img, err
	}
	if !info.Mode().IsRegular() {
		return img, ErrNotRegularImage
	}
	if info.Size() > MaxImageBytes {
		return img, errImageTooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		return img, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxImageBytes+1))
	if err != nil {
		return img, err
	}
	img, err = ImageFromBytes(filepath.Base(path), data)
	if err == nil {
		img.LocalPath, err = filepath.Abs(path)
	}
	return img, err
}

func ImageFromBytes(name string, data []byte) (model.Image, error) {
	var img model.Image
	if len(data) > MaxImageBytes {
		return img, errImageTooLarge
	}
	img.MediaType = MediaType(data)
	if img.MediaType == "" {
		return img, ErrUnsupportedImage
	}
	img.Width, img.Height = Dimensions(data, img.MediaType)
	img.Name = name
	img.Base64 = base64.StdEncoding.EncodeToString(data)
	return img, nil
}

func SupportedImageType(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	}
	return false
}

func MediaType(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg"
	case bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	default:
		return ""
	}
}
