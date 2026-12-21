package session

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gx/internal/model"
)

type displaySummary struct {
	Title   string  `json:"title"`
	Preview *string `json:"preview"`
	Created int64   `json:"created_at_ms"`
	Turns   int     `json:"history_len"`
}

type Summary struct {
	fxJournal      bool
	interactiveAt  int64
	omitFromPicker bool
	displaySummary
	ID        string `json:"id"`
	Workspace string `json:"workspace_root"`
	Origin    string `json:"origin_workspace_root"`
	Updated   int64  `json:"updated_at_ms"`
	Language  string `json:"conversation_language"`
}

type Page struct {
	Kind     string    `json:"kind"`
	Count    int       `json:"count"`
	More     bool      `json:"has_more,omitempty"`
	Cursor   string    `json:"next_cursor,omitempty"`
	Skipped  int       `json:"skipped_invalid,omitempty"`
	Sessions []Summary `json:"sessions"`
}

// Native session listings store only a title. Imported display metadata
// can also carry a preview, which is read separately from the saved summary.
func promptTitle(prompt string) string {
	var title strings.Builder
	line, _, _ := strings.Cut(prompt, "\n")
	for n := 0; n < 8; n++ {
		line = strings.TrimLeft(line, " \t\r\v\f")
		end := strings.IndexAny(line, " \t\r\v\f")
		if end < 0 {
			end = len(line)
		}
		remaining := 240 - title.Len()
		if title.Len() > 0 {
			remaining--
		}
		if remaining <= 0 {
			break
		}
		take := min(end, remaining)
		for take > 0 && take < len(line) && !utf8.RuneStart(line[take]) {
			take--
		}
		if take == 0 {
			break
		}
		if title.Len() > 0 {
			title.WriteByte(' ')
		}
		title.WriteString(line[:take])
		line = line[end:]
	}
	if title.Len() == 0 {
		return "Untitled session"
	}
	return title.String()
}

func summarize(s snapshot, created int64) *displaySummary {
	d := &displaySummary{Title: "Untitled session", Created: created}
	// During a request the catalog describes the last finished turn. The
	// first pending request still needs a discoverable session entry.
	if s.TurnRunning && !s.EditorRecovered {
		end := 0
		if n := len(s.TurnSeals); n > 0 {
			end = s.TurnSeals[n-1].End
		}
		// The terminal resume picker must still find an interrupted first
		// request by its prompt after a crash.
		if end > 0 || s.InteractiveAt == 0 {
			s.Messages = s.Messages[:min(end, len(s.Messages))]
		}
	}
	// A recovered editor request is inspectable, but does not assign a
	// persistent title until the original turn is committed.
	found := s.EditorRecovered
	for _, m := range s.Messages {
		if m.Role != "user" {
			continue
		}
		d.Turns++
		if found {
			continue
		}
		prompt := strings.Trim(m.Content, " \t\r\n")
		if prompt == "" || model.ImagePlaceholdersOnly(m.Content, m.Images) || (strings.HasPrefix(prompt, "/") && !strings.Contains(prompt, "\n")) {
			if len(m.Images) > 0 {
				d.Title = "Image session"
				found = true
			}
			continue
		}
		found = true
		d.Title = promptTitle(prompt)
	}
	for _, seal := range s.TurnSeals {
		d.Turns += int(seal.EditorContinuations)
	}
	if s.EditorRecovered && s.TurnRunning {
		d.Turns += int(s.TurnCrashes)
	}
	if d.Turns == 0 && (len(s.Checkpoints) > 0 || s.TurnRunning || s.EmptyLiveFork) {
		d.Turns = 1
	}
	if s.EditorRecovered && s.Summary != nil {
		d.Title = s.Summary.Title
	}
	if s.Title != "" {
		d.Title = s.Title
	}
	return d
}

// Current files put the display summary before the transcript. Legacy files
// derive the same metadata without taking a writer lock or rewriting history.
func readSummary(path, id string) (Summary, error) {
	f, err := openForListing(path)
	if err != nil {
		return Summary{}, err
	}
	defer f.Close()
	s := Summary{ID: id}
	d := json.NewDecoder(f)
	var active int64
	var version int
	if _, err = d.Token(); err != nil {
		return s, err
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return s, err
		}
		switch key {
		case "InteractiveAt":
			err = d.Decode(&s.interactiveAt)
		case "ActiveAt":
			err = d.Decode(&active)
		case "Repository":
			err = d.Decode(&s.Origin)
			if s.Workspace == "" {
				s.Workspace = s.Origin
			}
		case "Workspace":
			err = d.Decode(&s.Workspace)
		case "Version":
			err = d.Decode(&version)
		case "Language":
			err = d.Decode(&s.Language)
		case "Summary":
			err = d.Decode(&s.displaySummary)
			if err == nil && s.Language != "" && version == 1 && active != 0 && s.Workspace != "" && s.Title != "" {
				s.Updated = time.Unix(0, active).UnixMilli()
				return s, nil
			}
		default:
			goto legacy
		}
		if err != nil {
			return s, err
		}
	}
legacy:
	if _, err = f.Seek(0, 0); err != nil {
		return s, err
	}
	var state snapshot
	if err = json.NewDecoder(f).Decode(&state); err != nil {
		return s, err
	}
	if state.Version != 1 || state.Repository == "" {
		return s, errors.New("invalid saved session")
	}
	s.interactiveAt = state.InteractiveAt
	s.Language = state.conversationLanguage()
	if state.ActiveAt == 0 {
		if len(state.Messages)+len(state.Operations) == 0 {
			return s, nil
		}
		info, err := f.Stat()
		if err != nil {
			return s, err
		}
		state.ActiveAt = info.ModTime().UnixNano()
	}
	s.Updated = time.Unix(0, state.ActiveAt).UnixMilli()
	if state.Summary != nil && state.Summary.Title != "" {
		s.displaySummary = *state.Summary
	} else {
		s.displaySummary = *summarize(state, s.Updated)
	}
	s.Workspace, s.Origin = state.workspace(), state.Repository
	return s, nil
}

// Cursor IDs are ordering keys. They need not name an existing gx session.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,255}$`)

func ParseCursor(cursor string) (int64, string, error) {
	return parseCursor(cursor, false)
}

// ParseEditorCursor accepts ACP decimal timestamps, including signed zero,
// leading zeroes and digit separators. The CLI requires canonical timestamps.
func ParseEditorCursor(cursor string) (int64, string, error) {
	return parseCursor(cursor, true)
}

var editorTimestamp = regexp.MustCompile(`^[+-]?[0-9]([0-9_]*[0-9])?$`)

func parseCursor(cursor string, editor bool) (int64, string, error) {
	parts := strings.SplitN(cursor, ":", 3)
	if len(parts) != 3 || parts[0] != "v1" || len(cursor) > 320 || !ValidEditorID(parts[2]) {
		return 0, "", errors.New("invalid sessions cursor")
	}
	stamp := parts[1]
	if editor {
		if !editorTimestamp.MatchString(stamp) {
			return 0, "", errors.New("invalid sessions cursor")
		}
		stamp = strings.ReplaceAll(stamp, "_", "")
	}
	after, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || (editor && after < 0) || (!editor && strconv.FormatInt(after, 10) != stamp) {
		return 0, "", errors.New("invalid sessions cursor")
	}
	return after, parts[2], nil
}

func SavedPage(root, repo string, all bool, limit int, cursor string) (Page, error) {
	_, canonical, err := location(root, repo)
	if err != nil {
		return Page{}, err
	}
	var after int64
	var afterID string
	if cursor != "" {
		after, afterID, err = ParseCursor(cursor)
		if err != nil {
			return Page{}, err
		}
	}
	return savedPage(root, canonical, all, limit, after, afterID, nil)
}

// EditorListing retains legacy catalog rows for one ACP connection while its
// client follows the returned cursor. Native sessions are read on every page.
type EditorListing struct {
	legacy      []legacyCatalogRow
	nextUpdated int64
	nextID      string
}

type legacyCatalogRow struct {
	summary    Summary
	unreadable bool
}

// SavedWorkspacePage matches the editor's absolute workspace path against stored
// metadata. A deleted checkout can still appear in an editor's history.
func SavedWorkspacePage(root, workspace string, limit int, after int64, afterID string) (Page, error) {
	var listing EditorListing
	return listing.SavedWorkspacePage(root, workspace, limit, after, afterID)
}

func (listing *EditorListing) SavedWorkspacePage(root, workspace string, limit int, after int64, afterID string) (Page, error) {
	workspace = editorWorkspaceFilter(workspace)
	if afterID == "" || after != listing.nextUpdated || afterID != listing.nextID {
		*listing = EditorListing{}
	}
	page, err := savedPage(root, workspace, workspace == "", limit, after, afterID, &listing.legacy)
	if page.More {
		last := page.Sessions[len(page.Sessions)-1]
		listing.nextID, listing.nextUpdated = last.ID, last.Updated
	} else {
		*listing = EditorListing{}
	}
	return page, err
}

func savedPage(root, repo string, all bool, limit int, after int64, afterID string, legacy *[]legacyCatalogRow) (Page, error) {
	p := Page{Kind: "sessions", Sessions: []Summary{}}
	if limit < 1 || limit > 100 {
		return p, errors.New("--limit takes a whole number from 1 to 100")
	}
	dir, err := sessionDir(root, repo)
	if err != nil {
		return p, err
	}
	p, err = readStoredCatalog(context.Background(), dir, repo, all, after, afterID, legacy, nil)
	if err != nil {
		return p, err
	}
	p.limitRows(limit)
	return p, nil
}

// AllSummaries returns searchable picker rows from every workspace in activity order.
func AllSummaries(root, repo string) ([]Summary, error) {
	return PickerSummaries(context.Background(), root, repo, nil)
}

// PickerSummaries can publish modern sessions while the legacy journals are read.
func PickerSummaries(ctx context.Context, root, repo string, initial func([]Summary)) ([]Summary, error) {
	dir, repo, err := location(root, repo)
	if err != nil {
		return nil, err
	}
	p, err := readStoredCatalog(ctx, dir, repo, true, 0, "", nil, initial)
	if err != nil {
		return nil, err
	}
	return pickerRows(p.Sessions), nil
}

func pickerRows(rows []Summary) []Summary {
	return slices.DeleteFunc(rows, func(s Summary) bool { return s.omitFromPicker })
}

func readCatalog(root, repo string, all bool, after int64, afterID string) (Page, error) {
	p := Page{Kind: "sessions", Sessions: []Summary{}}
	dir, repo, err := location(root, repo)
	if err != nil {
		return p, err
	}
	return readStoredCatalog(context.Background(), dir, repo, all, after, afterID, nil, nil)
}

func readStoredCatalog(ctx context.Context, dir, repo string, all bool, after int64, afterID string, legacy *[]legacyCatalogRow, initial func([]Summary)) (Page, error) {
	p := Page{Kind: "sessions", Sessions: []Summary{}}

	if err := ctx.Err(); err != nil {
		return p, err
	}
	dirs, err := catalogDirs(dir)
	if err != nil {
		return p, err
	}
	native := make(map[string]bool)
	include := func(s Summary) {
		if s.Title == "" || (!all && !sameWorkspace(s.Workspace, repo)) {
			return
		}
		if afterID != "" && (s.Updated > after || (s.Updated == after && s.ID >= afterID)) {
			return
		}
		p.Sessions = append(p.Sessions, s)
	}
	for _, bucket := range dirs {
		if err := ctx.Err(); err != nil {
			return p, err
		}

		entries, err := os.ReadDir(bucket)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return p, err
		}
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return p, err
			}

			id, ok := strings.CutSuffix(e.Name(), ".json")
			if !ok || !validID(id) || !e.Type().IsRegular() {
				continue
			}
			native[id] = true
			s, err := readSummary(filepath.Join(bucket, e.Name()), id)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				p.Skipped++
				continue
			}
			include(s)
		}
	}
	// A native conversion wins over v2, and v2 wins over a v1 session with the same ID.
	v2 := filepath.Join(filepath.Dir(dir), "v2")
	index, err := fxCatalog(v2)
	if err != nil {
		return p, err
	}
	for id, entry := range index {
		if err := ctx.Err(); err != nil {
			return p, err
		}

		if native[id] {
			continue
		}
		if summary, ok := fxCatalogSummary(v2, entry); ok {
			native[id] = true
			include(summary)
		}
	}
	if initial != nil && len(p.Sessions) > 0 {
		rows := pickerRows(slices.Clone(p.Sessions))
		sortSummaries(rows)
		initial(rows)
		if err := ctx.Err(); err != nil {
			return p, err
		}

	}
	var rows []legacyCatalogRow
	if legacy != nil {
		rows = *legacy
	}
	if rows == nil {
		skip := native
		if legacy != nil {
			skip = nil // A native snapshot can disappear before the client requests the next page.
		}
		rows, err = readLegacyCatalog(ctx, filepath.Dir(dir), skip)
		if err != nil {
			return p, err
		}
		if legacy != nil {
			*legacy = rows
		}
	}
	for _, row := range rows {
		if native[row.summary.ID] {
			continue
		}
		if row.unreadable && (!all || row.summary.Title == "") {
			p.Skipped++
			continue
		}
		include(row.summary)
	}
	sortSummaries(p.Sessions)
	return p, nil
}

func sortSummaries(rows []Summary) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Updated == b.Updated {
			return a.ID > b.ID
		}
		return a.Updated > b.Updated
	})

}

func readLegacyCatalog(ctx context.Context, base string, skip map[string]bool) ([]legacyCatalogRow, error) {
	rows := []legacyCatalogRow{}
	entries, err := os.ReadDir(base)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := entry.Name()
		if !entry.IsDir() || skip[id] || isWorkspaceBucket(id) || !sessionIDPattern.MatchString(id) || strings.HasPrefix(id, ".") || strings.EqualFold(id, "v2") {
			continue
		}
		path := filepath.Join(base, id)
		_, snapshotErr := os.Lstat(filepath.Join(path, "session.json"))
		missingSnapshot := errors.Is(snapshotErr, os.ErrNotExist)
		if missingSnapshot {
			if pending, _ := hasPendingAuthority(path); !pending {
				continue
			}
		}
		if _, managed, _ := legacyOwner(path); managed {
			continue
		}
		s, err := legacyCatalogSummary(path, id)
		// A pending marker alone is not a session. Only a readable, stable
		// renamed snapshot can supply a row while session.json is absent.
		if missingSnapshot && (err != nil || s.ID == "") {
			continue
		}
		if err != nil {
			info, statErr := entry.Info()
			s = Summary{ID: id, omitFromPicker: true}
			if statErr == nil {
				s.Updated = info.ModTime().UnixMilli()
				s.Language = "und"
				s.displaySummary = displaySummary{Created: s.Updated, Title: "Untitled session"}
			}
		}
		rows = append(rows, legacyCatalogRow{summary: s, unreadable: err != nil})
	}
	return rows, nil
}

func catalogDirs(dir string) ([]string, error) {
	return catalogBuckets(filepath.Dir(dir))
}

func isWorkspaceBucket(name string) bool {
	if len(name) != 64 {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}

func catalogBuckets(base string) ([]string, error) {
	var dirs []string
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() || !isWorkspaceBucket(e.Name()) {
			continue
		}
		dirs = append(dirs, filepath.Join(base, e.Name()))
	}
	return dirs, nil
}

// JSONFields uses the same nullable workspace fields for sessions --json
// and session last --json. Only standalone summaries need a kind.
func (s Summary) JSONFields(kind string) any {
	type fields Summary
	if s.Workspace != "" && s.Origin != "" {
		return struct {
			Kind string `json:"kind,omitempty"`
			fields
		}{kind, fields(s)}
	}
	var workspace *string
	if s.Workspace != "" {
		workspace = &s.Workspace
	}
	return struct {
		Kind string `json:"kind,omitempty"`
		fields
		Workspace *string `json:"workspace_root"`
		Origin    *string `json:"origin_workspace_root"`
	}{Kind: kind, fields: fields(s), Workspace: workspace}
}

func (s Summary) MarshalJSON() ([]byte, error) { return json.Marshal(s.JSONFields("")) }

func editorWorkspaceFilter(workspace string) string {
	if workspace != "" {
		workspace = filepath.FromSlash(workspace)
		rootLen := len(filepath.VolumeName(workspace)) + 1
		for len(workspace) > rootLen && os.IsPathSeparator(workspace[len(workspace)-1]) {
			workspace = workspace[:len(workspace)-1]
		}
	}
	return workspace
}

func (p *Page) limitRows(limit int) {
	if len(p.Sessions) > limit {
		p.More = true
		p.Sessions = p.Sessions[:limit]
		last := p.Sessions[limit-1]
		p.Cursor = fmt.Sprintf("v1:%d:%s", last.Updated, last.ID)
	}
	p.Count = len(p.Sessions)
}
