package mailer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// counterKeep is how many days of count files the mailer keeps.
const counterKeep = 3 * 24 * time.Hour

// Counter is the per-box daily send counter (design decision 9, §4.1 (a),
// ruled by Paul): one file per UTC day, $STATE_DIRECTORY/counts/<day>.json,
// a map from "acct/app/sender" to the messages reserved that day. A slot is
// reserved, and written durably (temp file, fsync, rename), before the
// send, and released if SES did not take the message. The console still
// counts every send from SES events and pauses at the cap fleet-wide; this
// counter is the per-box brake before the send.
type Counter struct {
	dir  string
	logf func(string, ...any)

	mu     sync.Mutex
	day    string
	counts map[string]int
}

// OpenCounter opens dir/counts, creating it, and removes count files more
// than three days old.
func OpenCounter(stateDir string, now time.Time, logf func(string, ...any)) (*Counter, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	dir := filepath.Join(stateDir, "counts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	c := &Counter{dir: dir, logf: logf}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		day, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		if t, err := time.Parse(time.DateOnly, day); err == nil && now.Sub(t) > counterKeep {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return c, nil
}

// Day is the UTC day a count belongs to.
func Day(now time.Time) string { return now.UTC().Format(time.DateOnly) }

func (c *Counter) path(day string) string { return filepath.Join(c.dir, day+".json") }

// loadLocked makes day's counts current. A file that does not decode is
// moved aside and logged loudly, and the day restarts from zero: that is
// the per-box bound §4.1 (a) accepts, and the console's event count still
// holds the fleet-wide cap. c.mu is held.
func (c *Counter) loadLocked(day string) error {
	if c.day == day && c.counts != nil {
		return nil
	}
	counts := map[string]int{}
	b, err := os.ReadFile(c.path(day))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		if derr := json.Unmarshal(b, &counts); derr != nil {
			aside := fmt.Sprintf("%s.corrupt-%d", c.path(day), time.Now().UnixNano())
			if rerr := os.Rename(c.path(day), aside); rerr != nil {
				return fmt.Errorf("mailer: count file %s is corrupt and cannot be moved aside: %w", c.path(day), rerr)
			}
			c.logf("mailer: ALERT: count file %s is corrupt (%v); moved to %s, and %s restarts from 0 on this box", c.path(day), derr, aside, day)
			counts = map[string]int{}
		}
	}
	c.day, c.counts = day, counts
	return nil
}

// writeLocked writes the current day durably. c.mu is held.
func (c *Counter) writeLocked() error {
	b, err := json.Marshal(c.counts)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(c.dir, ".counts-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.path(c.day)); err != nil {
		return err
	}
	if d, err := os.Open(c.dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// Reserve takes one of key's slots for day if fewer than limit are taken,
// and writes the count before it returns true. A write that fails takes
// nothing.
func (c *Counter) Reserve(key, day string, limit int) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.loadLocked(day); err != nil {
		return false, err
	}
	if c.counts[key] >= limit {
		return false, nil
	}
	c.counts[key]++
	if err := c.writeLocked(); err != nil {
		c.counts[key]--
		return false, err
	}
	return true, nil
}

// Release gives back one of key's slots for day: a send SES did not take.
func (c *Counter) Release(key, day string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.loadLocked(day); err != nil || c.counts[key] == 0 {
		return
	}
	c.counts[key]--
	if err := c.writeLocked(); err != nil {
		c.logf("mailer: release of a %s slot for %s not written: %v", day, key, err)
	}
}

// Count is key's reserved slots for day.
func (c *Counter) Count(key, day string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.loadLocked(day); err != nil {
		return 0
	}
	return c.counts[key]
}
