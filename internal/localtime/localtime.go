// Package localtime renders saved timestamps in the user's local calendar.
package localtime

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// lastMillisecond is the end of year 9999 UTC.
const lastMillisecond int64 = 253402300799999

var displayLocation = sync.OnceValue(func() *time.Location {
	tz := strings.TrimPrefix(os.Getenv("TZ"), ":")
	if tz == "" || strings.HasPrefix(tz, "/") {
		return time.Local
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc
	}
	// time.Local supports zoneinfo files. For a POSIX TZ rule, use the
	// standard library's rule evaluator via the footer of a TZif v2 file.
	// Its two empty transition tables let the rule cover every date.
	var header [44]byte
	copy(header[:], "TZif2")
	header[39] = 1 // One local time type.
	header[43] = 4 // "UTC" and its terminating NUL.
	var data []byte
	for i := 0; i < 2; i++ {
		data = append(data, header[:]...)
		data = append(data, 0, 0, 0, 0, 0, 0) // UTC offset, DST indicator, abbreviation index.
		data = append(data, "UTC\x00"...)
	}
	data = append(data, '\n')
	data = append(data, tz...)
	data = append(data, '\n')
	if loc, err := time.LoadLocationFromTZData(tz, data); err == nil {
		return loc
	}
	return time.Local
})

// Read applies the offset in effect at ms. If that offset would put the local
// calendar outside the supported range, fx displays the UTC reading instead.
func Read(ms int64) (time.Time, bool) {
	if ms < 0 || ms > lastMillisecond {
		return time.Time{}, false
	}
	utc := time.UnixMilli(ms).UTC()
	at := utc.In(displayLocation())
	name, offset := at.Zone()
	if offset <= -86400 || offset >= 86400 || at.Year() < 1970 || at.Year() > 9999 {
		return utc, true
	}
	if !plainName(name) {
		sign := '+'
		minutes := offset / 60
		if offset < 0 {
			sign, minutes = '-', -minutes
		}
		at = utc.In(time.FixedZone(fmt.Sprintf("%c%02d%02d", sign, minutes/60, minutes%60), offset))
	}
	return at, true
}

func plainName(name string) bool {
	if len(name) == 0 || len(name) > 10 {
		return false
	}
	for _, r := range name {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '-') {
			return false
		}
	}
	return true
}

// Format returns the display text used for calendar fields in CLI reports.
func Format(ms int64, layout string) string {
	at, ok := Read(ms)
	if !ok {
		return "unknown"
	}
	return at.Format(layout)
}
