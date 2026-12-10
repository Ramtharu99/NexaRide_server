package availability

import (
	"errors"
	"strings"
	"time"
	_ "time/tzdata" // embed tz database so Asia/Kathmandu works on minimal containers
)

// Nepal is the platform's business time zone (UTC+05:45). Date-only inputs are
// interpreted in it.
var Nepal = mustLoad("Asia/Kathmandu")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

const dateLayout = "2006-01-02"

var errBadTime = errors.New("must be an RFC 3339 timestamp (2026-12-20T10:00:00+05:45) or a date (2026-12-20)")

// ParseStart parses a period start. A date means 00:00 Nepal time on that day.
func ParseStart(s string) (time.Time, error) { return parse(s, false) }

// ParseEnd parses a period end. A date is inclusive: it means 00:00 Nepal time
// on the following day, so "2026-12-20" to "2026-12-20" covers that whole day.
func ParseEnd(s string) (time.Time, error) { return parse(s, true) }

func parse(s string, isEnd bool) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	d, err := ParseDate(s)
	if err != nil {
		return time.Time{}, errBadTime
	}
	if isEnd {
		d = d.AddDate(0, 0, 1)
	}
	return d, nil
}

// ParseDate parses YYYY-MM-DD as midnight Nepal time.
func ParseDate(s string) (time.Time, error) {
	return time.ParseInLocation(dateLayout, strings.TrimSpace(s), Nepal)
}

// FormatDate renders a DATE column value as YYYY-MM-DD.
func FormatDate(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.Format(dateLayout)
	return &s
}

// nepalMidnight converts a DATE value (scanned as UTC midnight) to 00:00 Nepal time.
func nepalMidnight(d time.Time) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, Nepal)
}
