//go:build linux && rootrunner

package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

// F9 (gVisor flagship plan, slice 3): the production run unit keeps the
// guest's stdout and stderr on the tenant's log socket and sends runsc's
// own diagnostics and every hook's output to the journal.
//
// The log socket here stands where the activator's listener does, so what
// it receives is exactly what reaches the tenant's log. Each negative
// check waits until the same text is in the unit's journal, so a miss on
// the socket means the text went to the journal, not that it was never
// written.
func TestRootGVisorLogStreams(t *testing.T) {
	f := newGVisorLifecycle(t)
	f.probe()
	unit := instancectl.GVisorUnitName(gvisorFixtureHost)

	// 1. The guest's stdout and stderr reach the socket.
	before := time.Now()
	f.startRun()
	nonce := int(time.Now().UnixNano() % 1_000_000_000)
	f.guest("stdio", nonce)
	stdout := "F9 guest stdout " + strconv.Itoa(nonce) + "\n"
	stderr := "F9 guest stderr " + strconv.Itoa(nonce) + "\n"
	f.waitLog("the guest's stdout and stderr", func(s string) bool { return strings.Contains(s, stdout) && strings.Contains(s, stderr) })
	t.Logf("F9_WITNESS guest stdout and stderr reached the log socket: %q %q", stdout, stderr)

	// 2. A failing carlos instance-exit hook: its record already exists, so
	// the production hook refuses and says so on its stderr.
	out, err := gvisorSystemctl(t.Context(), "show", unit, "-p", "InvocationID")
	if err != nil {
		t.Fatal(out, err)
	}
	invocation := gvisorProperties(out)["InvocationID"]
	record := filepath.Join("/run/carlos/instances", gvisorFixtureHost, instancectl.ExitRecordName(instancectl.RoleRun, invocation))
	raw, err := json.Marshal(instancectl.ExitRecord{Invocation: invocation, Result: "success", At: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(record, f.uid, f.gid); err != nil {
		t.Fatal(err)
	}
	f.stopRun(unit)
	hookErr := "record for invocation " + invocation + " already exists"
	f.waitJournal(unit, before, "the failed exit hook's error", hookErr)
	f.waitLogEnded()
	log, opened, _ := f.logs.snapshot()
	if strings.Contains(log, hookErr) || strings.Contains(log, "instance-exit") {
		t.Fatalf("the exit hook's error reached the tenant's log:\n%s", log)
	}
	if opened != 1 {
		t.Fatalf("one invocation made %d log connections, want ExecStart's alone", opened)
	}
	t.Logf("F9_WITNESS instance-exit failure %q in the journal only; 1 log connection for the invocation", hookErr)

	// 3. A runsc error: its bundle's spec no longer parses when runsc run
	// reads it, after production verified it.
	before = time.Now()
	id, err := instancectl.GVisorID(gvisorFixtureHost, instancectl.RoleRun, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctl := f.server.Systemctl
	f.server.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		if len(args) == 2 && args[0] == "start" && args[1] == unit {
			if err := os.WriteFile(filepath.Join(execsandbox.BundleDir(id), "config.json"), []byte("{"), 0600); err != nil {
				return "", err
			}
		}
		return ctl(ctx, args...)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	if err := f.client.Parent(ctx, gvisorFixtureHost, 256<<20); err != nil {
		t.Fatal("production /parent", err)
	}
	r, startErr := f.client.Start(ctx, gvisorFixtureHost, instancectl.RoleRun, 256<<20)
	f.server.Systemctl = ctl
	t.Logf("start with an unreadable spec: %+v %v", r, startErr)
	f.waitRunDead(unit)
	// runsc run's own error, not a hook's: only run reads the spec.
	runscErr := "FetchSpec failed: reading spec"
	journal := f.waitJournal(unit, before, "runsc run's error", runscErr)
	t.Logf("F9 unit journal for the failed start:\n%s", journal)
	f.waitLogEnded()
	log, opened, _ = f.logs.snapshot()
	if strings.Contains(log, "FetchSpec") || strings.Contains(log, "reading spec") {
		t.Fatalf("runsc's error reached the tenant's log:\n%s", log)
	}
	if opened != 2 {
		t.Fatalf("%d log connections after two invocations, want one each", opened)
	}
	t.Logf("F9_WITNESS runsc error %q in the journal only", runscErr)
	if err := f.client.Stop(ctx, gvisorFixtureHost, instancectl.RoleRun); err != nil {
		t.Logf("stop after the failed start: %v", err)
	}
}

// waitLog waits until the log socket's capture satisfies ok.
func (f *gvisorLifecycle) waitLog(what string, ok func(string) bool) {
	f.t.Helper()
	if !gvisorPollUntil(15*time.Second, 50*time.Millisecond, func() bool { log, _, _ := f.logs.snapshot(); return ok(log) }) {
		log, _, _ := f.logs.snapshot()
		f.t.Fatalf("log socket never got %s:\n%s", what, log)
	}
}

// waitLogEnded waits until every log connection has reached EOF, so the
// capture holds everything the unit wrote to it.
func (f *gvisorLifecycle) waitLogEnded() {
	f.t.Helper()
	if !gvisorPollUntil(15*time.Second, 50*time.Millisecond, func() bool { _, opened, ended := f.logs.snapshot(); return opened == ended }) {
		_, opened, ended := f.logs.snapshot()
		f.t.Fatalf("log connections still open: %d of %d", opened-ended, opened)
	}
}

// gvisorUnitJournal is the unit's journal since a time, after asking journald to
// write out what it holds.
func gvisorUnitJournal(unit string, since time.Time) string {
	gvisorCommand(5*time.Second, "journalctl", "--sync")
	out, _ := gvisorCommand(5*time.Second, "journalctl", "--no-pager", "-o", "cat", "-u", unit, "--since", "@"+strconv.FormatInt(since.Unix()-1, 10))
	return out
}

// waitJournal waits until the unit's journal since a time holds text, and
// returns that journal.
func (f *gvisorLifecycle) waitJournal(unit string, since time.Time, what, text string) string {
	f.t.Helper()
	var out string
	if !gvisorPollUntil(15*time.Second, 200*time.Millisecond, func() bool { out = gvisorUnitJournal(unit, since); return strings.Contains(out, text) }) {
		f.t.Fatalf("the journal never got %s (%q):\n%s", what, text, out)
	}
	f.t.Logf("journal holds %s: %q", what, text)
	return out
}
