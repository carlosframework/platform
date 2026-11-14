package mailer

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// The per-box cap counter (§4.1 (a)) survives a restart: reservations are
// written before the send, so a reopened counter refuses at the same
// boundary. A refused send's slot is released. A corrupt file is moved
// aside, logged loudly, and the day restarts from zero.
func TestCounterDurableAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	day := Day(now)
	const key = "abcxyz/docs/app"
	c, err := OpenCounter(dir, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if ok, err := c.Reserve(key, day, 3); !ok || err != nil {
			t.Fatalf("reserve %d: %v %v", i, ok, err)
		}
	}
	c2, err := OpenCounter(dir, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := c2.Reserve(key, day, 3); !ok {
		t.Fatal("the third slot after a restart was refused")
	}
	if ok, _ := c2.Reserve(key, day, 3); ok {
		t.Fatal("the fourth slot after a restart was admitted")
	}
	// A send SES did not take gives its slot back, durably.
	c2.Release(key, day)
	c3, _ := OpenCounter(dir, now, nil)
	if n := c3.Count(key, day); n != 2 {
		t.Fatalf("after a release and a restart: %d, want 2", n)
	}
	// Another day is another count; other senders are their own.
	if ok, _ := c3.Reserve(key, Day(now.Add(24*time.Hour)), 3); !ok {
		t.Fatal("the next day refused")
	}
	if ok, _ := c3.Reserve("abcxyz/sheets/app", day, 1); !ok {
		t.Fatal("another sender refused")
	}

	// A corrupt file: moved aside, logged, restarted at zero.
	if err := os.WriteFile(filepath.Join(dir, "counts", day+".json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs []string
	c4, err := OpenCounter(dir, now, func(f string, a ...any) { logs = append(logs, f) })
	if err != nil {
		t.Fatal(err)
	}
	if n := c4.Count(key, day); n != 0 {
		t.Fatalf("a corrupt day counts %d, want 0", n)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "ALERT") {
		t.Fatalf("corrupt file not logged loudly: %q", logs)
	}
	aside := false
	for _, n := range c4.days() {
		aside = aside || strings.Contains(n, ".corrupt-")
	}
	if !aside {
		t.Fatalf("the corrupt file was not kept aside: %v", c4.days())
	}

	// Files older than three days are removed at start.
	old := filepath.Join(dir, "counts", Day(now.Add(-5*24*time.Hour))+".json")
	if err := os.WriteFile(old, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenCounter(dir, now, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("a five-day-old count file survived: %v", err)
	}
}

// days lists the count files present.
func (c *Counter) days() []string {
	entries, _ := os.ReadDir(c.dir)
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}
