package session

import (
	"context"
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

type TitleGeneration struct {
	Status    string `json:"status"`
	Session   string `json:"session,omitempty"`
	Model     string `json:"model,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Detail    string `json:"detail,omitempty"`
	ElapsedMS *int64 `json:"elapsed_ms,omitempty"`
	started   time.Time
}

type TitleReport struct {
	Setting    bool            `json:"setting"`
	Title      string          `json:"title,omitempty"`
	Generation TitleGeneration `json:"generation"`
}

func (s *Session) TitleReport(enabled bool) TitleReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.titleGeneration
	switch g.Status {
	case "":
		g.Status = "none"
	case "running":
		ms := time.Since(g.started).Milliseconds()
		g.ElapsedMS = &ms
	}
	return TitleReport{Setting: enabled, Title: s.state.Title, Generation: g}
}

func (s *Session) BeginTitleGeneration(model string, cancel context.CancelFunc, done <-chan struct{}) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.titleGeneration.Status != "" {
		return false
	}
	s.titleCancel, s.titleDone = cancel, done
	s.titleGeneration = TitleGeneration{Status: "running", Session: s.id, Model: model, started: time.Now()}
	return true
}

// FinishTitleGeneration records only a classified failure. Provider response
// bodies and transport error messages can contain private request details.
func (s *Session) FinishTitleGeneration(raw, reason, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.titleCancel, s.titleDone = nil, nil
	g := &s.titleGeneration
	ms := time.Since(g.started).Milliseconds()
	g.ElapsedMS = &ms
	if reason != "" {
		g.Status, g.Reason, g.Detail = "failed", reason, detail
		return
	}
	title := sanitizeGeneratedTitle(raw)
	switch {
	case raw == "":
		g.Status, g.Reason = "failed", "empty_content"
	case title == "":
		g.Status, g.Reason = "failed", "unsanitizable"
	case s.closing:
		g.Status, g.Reason = "dropped", "no_active_session"
	case s.state.Title != "":
		g.Status, g.Reason = "dropped", "user_title_present"
	default:
		if err := s.saveTitle(title); err != nil {
			g.Status, g.Reason = "dropped", "install_failed"
		} else {
			g.Status = "installed"
		}
	}
}

func sanitizeGeneratedTitle(raw string) string {
	line, _, _ := strings.Cut(raw, "\n")
	title := strings.Trim(line, " \t\r\"'`")
	if len(title) > 60 {
		end := 60
		for end > 0 && !utf8.RuneStart(title[end]) {
			end--
		}
		title = title[:end]
	}
	if !utf8.ValidString(title) {
		return ""
	}
	title = strings.Trim(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, title), " \t\"'`")
	return title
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
	title, _ := s.TitleAndPendingGeneration()
	return title
}

// TitleAndPendingGeneration lets an idle terminal wake when the current title
// request finishes. Read both under one lock to avoid missing its completion.
func (s *Session) TitleAndPendingGeneration() (string, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.currentTitle(), s.titleDone
}

// DisplayMetadata reads the title and its saved timestamp from one snapshot.
func (s *Session) DisplayMetadata() (string, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	title := s.state.currentTitle()
	if title == "" && s.editor && s.state.EditorRecovered {
		restored := s.state
		restored.TurnRunning = false
		restored.EditorRecovered = false
		title = summarize(restored, 0).Title
	}
	if title == "" {
		title = "Untitled session"
	}
	if s.state.ActiveAt == 0 {
		return title, time.Now()
	}
	return title, time.Unix(0, s.state.ActiveAt)
}

func (state *snapshot) currentTitle() string {
	if state.Title != "" {
		return state.Title
	}
	d := state.Summary
	if d == nil && len(state.Messages) > 0 {
		// Older snapshots have a transcript but no display summary.
		d = summarize(*state, 0)
	}
	if d == nil || d.Preview == nil && d.Title == "Untitled session" {
		return ""
	}
	return d.Title
}
