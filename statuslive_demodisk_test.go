package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/status"
)

// A demo box's disk numbers read as lines under the box: the room on /data
// and /run in bytes and inodes, the demo builds kept, a backlog with its
// start, and a line of its own once the backlog is a day old. A box without
// them prints exactly what it did before.
func TestPrintLiveBoxesShowsADemoBoxsDisk(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	box := func(d *status.DemoDisk) string {
		var buf bytes.Buffer
		printLiveBoxes(&buf, []status.Box{{GeneratedAt: now, Label: "demo-box", Metrics: &status.BoxMetrics{Tunnel: "connected", DemoDisk: d}}}, now)
		return buf.String()
	}
	plain := box(nil)
	if strings.Count(plain, "\n") != 1 {
		t.Fatalf("a box without demo disk numbers printed more than its line:\n%s", plain)
	}
	at := time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC)
	d := &status.DemoDisk{
		Data:   &status.FilesystemRoom{FreeBytes: 3 << 30, Bytes: 30 << 30, FreeInodes: 1200000, Inodes: 1900000},
		Run:    &status.FilesystemRoom{FreeBytes: 180 << 20, Bytes: 190 << 20, FreeInodes: 230000, Inodes: 237937},
		Builds: &status.DemoBuilds{Outputs: 12, OutputBytes: 380 << 20, At: at},
	}
	got := box(d)
	for _, want := range []string{
		"  free: /data 3.0GB and 1200000 inodes; /run 180.0MB and 230000 inodes\n",
		"  demo builds kept: 12 (380.0MB) as of 2026-11-30T11:00:00Z\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "over the limit") {
		t.Fatalf("a backlog line with no backlog:\n%s", got)
	}
	d.Builds.Backlog, d.Builds.BacklogSince = 3, now.Add(-2*time.Hour)
	got = box(d)
	if want := "  demo builds over the limit: 3 since 2026-11-30T10:00:00Z; the next adopt pass tries again\n"; !strings.Contains(got, want) {
		t.Fatalf("missing %q in:\n%s", want, got)
	}
	if strings.Contains(got, "24 hours") {
		t.Fatalf("a fresh backlog got the stale line:\n%s", got)
	}
	d.Builds.BacklogSince = now.Add(-25 * time.Hour)
	if want := "  demo build cleanup has been behind for over 24 hours: check the adopt pass log on this box\n"; !strings.Contains(box(d), want) {
		t.Fatalf("missing %q in:\n%s", want, box(d))
	}
	// A held app is shown even with no backlog, and a backlog beside a
	// hold does not promise the next pass clears it.
	d.Builds.Backlog, d.Builds.BacklogSince = 0, time.Time{}
	d.Builds.Held = []string{"tmp-demo-amber-acorn-01: a registry row runs it as something other than a valid demo"}
	if want := "  demo updates refused for tmp-demo-amber-acorn-01: a registry row runs it as something other than a valid demo; its builds stay until that is fixed\n"; !strings.Contains(box(d), want) {
		t.Fatalf("missing %q in:\n%s", want, box(d))
	}
	d.Builds.Backlog, d.Builds.BacklogSince = 4, now.Add(-2*time.Hour)
	if got := box(d); !strings.Contains(got, "  demo builds over the limit: 4 since 2026-11-30T10:00:00Z\n") || strings.Contains(got, "tries again") {
		t.Fatalf("a held app's backlog:\n%s", got)
	}
	d.Builds.Held = nil
	// Only what was read.
	if got := box(&status.DemoDisk{Run: d.Run}); !strings.Contains(got, "  free: /run 180.0MB and 230000 inodes\n") || strings.Contains(got, "demo builds") {
		t.Fatalf("partial reading:\n%s", got)
	}
}
