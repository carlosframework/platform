package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/replicas"
)

// copiesTable is everything printInstancesList printed after the main
// table's last row, or "" when it printed nothing more.
func copiesTable(t *testing.T, out string) string {
	t.Helper()
	i := strings.Index(out, "\n\n")
	if i < 0 {
		return ""
	}
	return out[i+2:]
}

// One host row in the main table, then one row per copy, each with its own
// box, build, state, health and workers. A missing slot has no box label.
func TestReplicaCopyListRowsPerBox(t *testing.T) {
	no := false
	recs := []apiInstanceRecord{{Host: "shop.example.com", Channel: "edge", Health: "Running", Runtime: "rootfs-v1", Hibernate: &no,
		DesiredCopies: 3, Copies: []replicas.Copy{
			{Box: "b1", Version: "v2", State: "running", Healthy: true, WorkersRunning: 2, WorkersDeclared: 2},
			{Box: "b2", Version: "v1", State: "down", WorkersRunning: 0, WorkersDeclared: 2},
			{State: "missing"},
		}}}
	var buf bytes.Buffer
	printInstancesList(&buf, recs)
	out := buf.String()
	main, _, _ := strings.Cut(out, "\n\n")
	if n := strings.Count(main, "shop.example.com"); n != 1 {
		t.Fatalf("the main table names the host %d times, want once:\n%s", n, out)
	}
	table := copiesTable(t, out)
	lines := strings.Split(strings.TrimRight(table, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("copies table, want a heading and three rows:\n%s", out)
	}
	if got := strings.Fields(lines[0]); strings.Join(got, " ") != "HOST BOX BUILD STATE HEALTH WORKERS" {
		t.Fatalf("heading %q", lines[0])
	}
	for i, want := range [][]string{
		{"shop.example.com", "b1", "v2", "Running", "Healthy", "2/2"},
		{"shop.example.com", "b2", "v1", "Down", "Unhealthy", "0/2"},
		{"shop.example.com", "-", "-", "Missing", "-", "-"},
	} {
		if got := strings.Fields(lines[i+1]); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("row %d = %q, want %q", i+1, got, want)
		}
	}
}

// A copy the hub reads starting (never passed its health check; #1061)
// prints Starting, with the health an Unknown copy shows.
func TestReplicaCopyListStarting(t *testing.T) {
	recs := []apiInstanceRecord{{Host: "shop.example.com", DesiredCopies: 2, Copies: []replicas.Copy{
		{Box: "b1", Version: "v2", State: "running", Healthy: true, WorkersRunning: 1, WorkersDeclared: 1},
		{Box: "b2", Version: "v2", State: "starting", Healthy: true, WorkersRunning: 0, WorkersDeclared: 1},
	}}}
	var buf bytes.Buffer
	printInstancesList(&buf, recs)
	lines := strings.Split(strings.TrimRight(copiesTable(t, buf.String()), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("copies table, want a heading and two rows:\n%s", buf.String())
	}
	if got := strings.Join(strings.Fields(lines[2]), " "); got != "shop.example.com b2 v2 Starting Unknown -" {
		t.Fatalf("starting row = %q", got)
	}
}

// A hub word this client does not know, or bytes unfit for a terminal, are
// never printed as they came.
func TestReplicaCopyListCleansCells(t *testing.T) {
	recs := []apiInstanceRecord{{Host: "shop.example.com", DesiredCopies: 2, Copies: []replicas.Copy{
		{Box: "b1\x1b[2J", Version: "v\x07", State: "exploded", Healthy: true},
		{Box: "b2", Version: "v1", State: "unknown"},
	}}}
	var buf bytes.Buffer
	printInstancesList(&buf, recs)
	out := buf.String()
	if strings.ContainsAny(out, "\x1b\x07") || strings.Contains(out, "exploded") {
		t.Fatalf("an unclean cell was printed:\n%q", out)
	}
	lines := strings.Split(strings.TrimRight(copiesTable(t, out), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("copies table, want a heading and two rows:\n%s", out)
	}
	if got := strings.Join(strings.Fields(lines[1]), " "); got != "shop.example.com - - Unknown Unknown -" {
		t.Fatalf("unclean row = %q", got)
	}
	if got := strings.Join(strings.Fields(lines[2]), " "); got != "shop.example.com b2 v1 Unknown Unknown -" {
		t.Fatalf("unknown row = %q", got)
	}
}

// copies=1, and every console that predates copies: the list is exactly what
// it was, RUNTIME and WORKERS included, and no second table.
func TestReplicaVisibilityLegacyColumnsUnchanged(t *testing.T) {
	no := false
	recs := []apiInstanceRecord{{Host: "shop.example.com", Channel: "edge", Health: "running", Runtime: "rootfs-v1", Hibernate: &no,
		Rollout: &apiRollout{Box: "pi-1", Installed: "r1", Workers: []apiWorker{{Name: "worker", State: "running"}}}}}
	var buf bytes.Buffer
	printInstancesList(&buf, recs)
	out := buf.String()
	if strings.Contains(out, "\n\n") || strings.Contains(out, "BOX") {
		t.Fatalf("a one-copy list printed a copies table:\n%s", out)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 || !strings.HasSuffix(strings.Join(strings.Fields(lines[0]), "\t"), "\tREASON\tSEED\tRUNTIME\tWORKERS") {
		t.Fatalf("one-copy list:\n%s", out)
	}
	if f := strings.Fields(lines[1]); f[len(f)-2] != "rootfs" || f[len(f)-1] != "1/1" {
		t.Fatalf("one-copy row %q, want rootfs and 1/1 last", lines[1])
	}
}
