package plaincopy

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A copy's key (spec §4.6) is
//
//	plain/r7/hosts/<host>/<incarnation>/<since>/<inv-day>.sqlite3
//
// where <since> is when the instance's current copy began, in Unix
// nanoseconds (0 when it never moved), and <inv-day> is 99999999 minus the
// UTC capture date as YYYYMMDD, so a plain LIST answers newest first. One
// key per lifetime per UTC day.
const (
	keyRoot = "plain/r7/hosts/"
	keyExt  = ".sqlite3"
	dayBase = 99999999
)

// LifetimePrefix is the prefix of every copy of one lifetime of host: this
// incarnation, since its current copy began.
func LifetimePrefix(host, incarnation string, since time.Time) string {
	nanos := int64(0)
	if !since.IsZero() {
		nanos = since.UnixNano()
	}
	return keyRoot + host + "/" + incarnation + "/" + strconv.FormatInt(nanos, 10) + "/"
}

// Key is the key of the copy captured at captured, filed under its UTC day.
func Key(host, incarnation string, since, captured time.Time) string {
	return LifetimePrefix(host, incarnation, since) + dayName(captured)
}

// StartAfterFor is the LIST cursor under prefix for the newest copy dated
// day or before: the next day's key. StartAfter is exclusive, so a copy of
// the next day is not answered and every copy of day is.
func StartAfterFor(prefix string, day time.Time) string {
	return prefix + dayName(day.UTC().AddDate(0, 0, 1))
}

func dayName(at time.Time) string {
	y, m, d := at.UTC().Date()
	return fmt.Sprintf("%08d", dayBase-(y*10000+int(m)*100+d)) + keyExt
}

// DayOfKey is the UTC day a copy's key files it under, or false when key is
// not one Key makes.
func DayOfKey(key string) (time.Time, bool) {
	rest, ok := strings.CutPrefix(key, keyRoot)
	parts := strings.Split(rest, "/")
	if !ok || len(parts) != 4 || parts[0] == "" || parts[1] == "" {
		return time.Time{}, false
	}
	if n, err := strconv.ParseInt(parts[2], 10, 64); err != nil || strconv.FormatInt(n, 10) != parts[2] {
		return time.Time{}, false
	}
	inv, ok := strings.CutSuffix(parts[3], keyExt)
	if !ok || len(inv) != 8 {
		return time.Time{}, false
	}
	n, err := strconv.ParseUint(inv, 10, 32)
	if err != nil {
		return time.Time{}, false
	}
	day, err := time.Parse("20060102", fmt.Sprintf("%08d", dayBase-n))
	if err != nil {
		return time.Time{}, false
	}
	return day, true
}

// ErrDay is ParseDay's refusal.
var ErrDay = errors.New("not a UTC day, today or earlier, written YYYY-MM-DD")

// ParseDay reads a copy's day: YYYY-MM-DD, in UTC, no later than now's UTC
// day. A copy is a day's, not a moment's, so a time (RFC 3339) is refused
// rather than rounded.
func ParseDay(raw string, now time.Time) (time.Time, error) {
	day, err := time.Parse(time.DateOnly, raw)
	if err != nil || day.After(now) {
		return time.Time{}, fmt.Errorf("%q: %w", raw, ErrDay)
	}
	return day, nil
}
