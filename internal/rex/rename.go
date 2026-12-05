package rex

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Renamer accepts requests from the terminal event loop. The worker owns its
// last applied label and applies only the newest waiting title.
type Renamer struct {
	titles chan string
	cancel context.CancelFunc
	done   chan struct{}
}

func (r *Renamer) Request(title string) {
	label := titleLabel(title)
	if label == "" {
		return
	}
	select {
	case <-r.titles:
	default:
	}
	r.titles <- label
}

func (r *Renamer) Close() {
	r.cancel()
	<-r.done
}

func titleLabel(s string) string {
	var b strings.Builder
	for n := 0; len(s) > 0 && n < 128; {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		switch {
		case r == utf8.RuneError && size == 1:
			continue
		case r == '\t' || r == '\r' || r == '\n':
			r = ' '
		case unicode.IsControl(r):
			continue
		}
		b.WriteRune(r)
		n++
	}
	return strings.Trim(b.String(), " ")
}
