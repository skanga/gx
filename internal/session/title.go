package session

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// Rename pins the title even when it matches the one derived from history.
func (s *Session) Rename(raw string) (title string, unchanged bool, err error) {
	title = strings.Trim(raw, " \t\r\n")
	if len(title) >= 2 {
		q := title[0]
		if (q == '"' || q == '\'') && title[len(title)-1] == q && !strings.ContainsRune(title[1:len(title)-1], rune(q)) {
			title = strings.Trim(title[1:len(title)-1], " \t")
		}
	}
	switch {
	case title == "":
		return "", false, errors.New("usage: /rename <title>")
	case len(title) > 240:
		return "", false, errors.New("title is too long (at most 240 bytes)")
	case strings.ContainsAny(title, "\r\n"):
		return "", false, errors.New("title must be one line")
	case !utf8.ValidString(title) || strings.IndexFunc(title, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0:
		return "", false, errors.New("title must be printable text")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	unchanged = next.Summary != nil && next.Summary.Title == title
	next.Title = title
	if err := s.saveMetadata(next); err != nil {
		return "", false, err
	}
	if s.liveLease != nil {
		s.live.Title = title
		s.live.Updated = time.Now().UnixMilli()
		if err := s.publishLive(); err != nil {
			return title, unchanged, err
		}
	}
	return title, unchanged, nil
}

// CurrentTitle returns a pinned or derived chat title once one is available.
func (s *Session) CurrentTitle() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Title != "" {
		return s.state.Title
	}
	d := s.state.Summary
	if d == nil && len(s.state.Messages) > 0 {
		// Older snapshots have a transcript but no display summary.
		d = summarize(s.state, 0)
	}
	if d == nil || d.Preview == nil && d.Title == "Untitled session" {
		return ""
	}
	return d.Title
}
