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
	unchanged = s.state.Summary != nil && s.state.Summary.Title == title
	err = s.saveTitle(title)
	return
}

func (s *Session) CanGenerateTitle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.state.Messages) == 0 && s.state.Title == ""
}

// InstallGeneratedTitle preserves a title pinned while the request was running.
func (s *Session) InstallGeneratedTitle(raw string) error {
	line, _, _ := strings.Cut(raw, "\n")
	title := strings.Trim(line, " \t\r\"'`")
	if len(title) > 60 {
		end := 60
		for end > 0 && !utf8.RuneStart(title[end]) {
			end--
		}
		title = title[:end]
	}
	title = strings.Trim(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, title), " \t\"'`")
	if title == "" || !utf8.ValidString(line) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Title != "" {
		return nil
	}
	return s.saveTitle(title)
}

func (s *Session) saveTitle(title string) error {
	next := s.state
	next.Title = title
	if err := s.saveMetadata(next); err != nil {
		return err
	}
	if s.liveLease != nil {
		s.live.Title = title
		s.live.Updated = time.Now().UnixMilli()
		if err := s.publishLive(); err != nil {
			return err
		}
	}
	return nil
}

// CurrentTitle returns a pinned or derived chat title once one is available.
func (s *Session) CurrentTitle() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentTitleLocked()
}

// DisplayMetadata reads the title and its saved timestamp from one snapshot.
func (s *Session) DisplayMetadata() (string, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	title := s.currentTitleLocked()
	if title == "" {
		title = "Untitled session"
	}
	if s.state.ActiveAt == 0 {
		return title, time.Now()
	}
	return title, time.Unix(0, s.state.ActiveAt)
}
func (s *Session) currentTitleLocked() string {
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
