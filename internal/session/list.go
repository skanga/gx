package session

import (
	"encoding/json"
	"os"
	"time"
)

// Current snapshots keep the activity timestamp first so listing sessions only
// reads the header. Inspect the arrays in older snapshots just far enough to
// distinguish an empty placeholder from a saved turn. Keep damaged snapshots
// visible; opening one reports its decoding error.
func activity(path string, fallback time.Time, repo string, local bool) (time.Time, error) {
	f, err := openForListing(path)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	return readActivity(f, fallback, repo, local), nil
}

func readActivity(f *os.File, fallback time.Time, repo string, local bool) time.Time {
	// A rebinding writes Workspace first. Foreign legacy files belong to
	// their physical bucket, even when their activity header is damaged.
	if !local {
		fallback = time.Time{}
	}
	d := json.NewDecoder(f)
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return fallback
	}
	for d.More() {
		field, err := d.Token()
		if err != nil {
			return fallback
		}
		switch field {
		case "Workspace":
			var active string
			if d.Decode(&active) != nil {
				return fallback
			}
			if active != repo {
				return time.Time{}
			}
			local = true
		case "ActiveAt":
			if !local {
				return time.Time{}
			}
			var nanos int64
			if d.Decode(&nanos) != nil {
				return fallback
			}
			if nanos == 0 {
				return time.Time{}
			}
			return time.Unix(0, nanos)
		case "Messages", "Operations":
			token, err := d.Token()
			if err != nil {
				return fallback
			}
			if token == nil {
				continue
			}
			if token != json.Delim('[') || d.More() {
				return fallback
			}
			if _, err := d.Token(); err != nil {
				return fallback
			}
		default:
			var ignored json.RawMessage
			if d.Decode(&ignored) != nil {
				return fallback
			}
		}
	}
	return time.Time{}
}
