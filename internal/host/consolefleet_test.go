package host

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/consolefleet"
	"github.com/carlosframework/platform/internal/edge"
)

// fakeConsoleFleet is every seam of consoleFleetStep, in memory.
type fakeConsoleFleet struct {
	props      consoleUnitProps
	showErr    error
	dropIn     []byte // nil = absent
	readErr    error
	writeErr   error
	removeErr  error
	reloadErr  error
	reloads    int
	writes     int
	removes    int
	marker     bool
	markerErr  error
	claimant   string
	claimed    bool
	dirOwner   int
	dirExists  bool
	dirErr     error
	uids       map[string]int
	record     []byte
	recordErr  error
	statusErr  error // the status record's write
	removeErr2 error // the status record's removal
}

func (f *fakeConsoleFleet) step() consoleFleetStep {
	return consoleFleetStep{
		show:   func() (consoleUnitProps, error) { return f.props, f.showErr },
		reload: func() error { f.reloads++; return f.reloadErr },
		readDropIn: func() ([]byte, bool, error) {
			if f.readErr != nil {
				return nil, false, f.readErr
			}
			return f.dropIn, f.dropIn != nil, nil
		},
		writeDropIn: func(b []byte) error {
			f.writes++
			if f.writeErr != nil {
				return f.writeErr
			}
			f.dropIn = append([]byte(nil), b...)
			return nil
		},
		removeDropIn: func() error {
			f.removes++
			if f.removeErr != nil {
				return f.removeErr
			}
			f.dropIn = nil
			return nil
		},
		markerPresent: func() (bool, error) { return f.marker, f.markerErr },
		setMarker:     func() error { f.marker = true; return f.markerErr },
		clearMarker:   func() error { f.marker = false; return f.markerErr },
		claimant:      func() (string, bool) { return f.claimant, f.claimed },
		lookupUID: func(name string) (int, error) {
			if uid, ok := f.uids[name]; ok {
				return uid, nil
			}
			return 0, errors.New("unknown user " + name)
		},
		runDirOwner: func() (int, bool, error) { return f.dirOwner, f.dirExists, f.dirErr },
		readStatus:  func() ([]byte, error) { return f.record, f.recordErr },
		writeStatus: func(b []byte) error {
			if f.statusErr != nil {
				return f.statusErr
			}
			f.record = append([]byte(nil), b...)
			return nil
		},
		removeStatus: func() error {
			if f.removeErr2 != nil {
				return f.removeErr2
			}
			f.record = nil
			return nil
		},
		now: func() time.Time { return time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC) },
	}
}

func loadedConsole() consoleUnitProps {
	return consoleUnitProps{LoadState: "loaded", ActiveState: "active", RuntimeDirectory: []string{consolefleet.RuntimeDirName}, Mode: "0755", Preserve: "no", User: "console", DynamicUser: "no"}
}

// consoleUID is the console's user in these fakes.
const consoleUID = 997

func TestConsoleFleetInstallsOnceAndReloadsOnce(t *testing.T) {
	f := &fakeConsoleFleet{uids: map[string]int{"console": consoleUID}, props: loadedConsole()}
	rec := f.step().run()
	if rec.Outcome != consolefleet.OutcomeInstalled || !rec.Exclusive || string(f.dropIn) != consolefleet.DropInBody || f.reloads != 1 || f.marker {
		t.Fatalf("first pass: %+v drop-in %q reloads %d marker %v", rec, f.dropIn, f.reloads, f.marker)
	}
	rec = f.step().run()
	if rec.Outcome != consolefleet.OutcomeUnchanged || !rec.Exclusive || f.writes != 1 || f.reloads != 1 {
		t.Fatalf("second pass: %+v writes %d reloads %d", rec, f.writes, f.reloads)
	}
}

// A reload that fails after the drop-in changed leaves the marker, so the
// next pass reloads although the bytes now match (round 2, P2-2), and the
// record is not exclusive until it does.
func TestConsoleFleetFailedReloadIsRetriedWithUnchangedBytes(t *testing.T) {
	f := &fakeConsoleFleet{uids: map[string]int{"console": consoleUID}, props: loadedConsole(), reloadErr: errors.New("bus timeout")}
	rec := f.step().run()
	if rec.Outcome != consolefleet.OutcomeFailed || rec.Exclusive || !f.marker || string(f.dropIn) != consolefleet.DropInBody {
		t.Fatalf("failed reload: %+v marker %v drop-in %q", rec, f.marker, f.dropIn)
	}
	rec = f.step().run()
	if rec.Outcome != consolefleet.OutcomeFailed || f.reloads != 2 || !f.marker || f.writes != 1 {
		t.Fatalf("still failing: %+v reloads %d writes %d", rec, f.reloads, f.writes)
	}
	f.reloadErr = nil
	rec = f.step().run()
	if rec.Outcome != consolefleet.OutcomeUnchanged || !rec.Exclusive || f.reloads != 3 || f.marker || f.writes != 1 {
		t.Fatalf("recovered: %+v reloads %d marker %v writes %d", rec, f.reloads, f.marker, f.writes)
	}
}

// A failed write leaves the marker too: whatever reached the disk is
// reloaded next pass.
func TestConsoleFleetFailedWriteKeepsTheMarker(t *testing.T) {
	f := &fakeConsoleFleet{uids: map[string]int{"console": consoleUID}, props: loadedConsole(), writeErr: errors.New("disk full")}
	rec := f.step().run()
	if rec.Outcome != consolefleet.OutcomeFailed || rec.Exclusive || !f.marker || f.reloads != 0 {
		t.Fatalf("failed write: %+v marker %v reloads %d", rec, f.marker, f.reloads)
	}
	if !strings.Contains(rec.Reason, "disk full") {
		t.Fatalf("reason %q", rec.Reason)
	}
}

// No marker can be written: nothing is changed.
func TestConsoleFleetNoMarkerNoChange(t *testing.T) {
	f := &fakeConsoleFleet{uids: map[string]int{"console": consoleUID}, props: loadedConsole(), markerErr: errors.New("read-only")}
	rec := f.step().run()
	if rec.Outcome != consolefleet.OutcomeFailed || rec.Exclusive || f.writes != 0 || f.reloads != 0 {
		t.Fatalf("%+v writes %d reloads %d", rec, f.writes, f.reloads)
	}
}

func TestConsoleFleetRemovesWhenTheConsoleIsGone(t *testing.T) {
	f := &fakeConsoleFleet{props: consoleUnitProps{LoadState: "not-found"}, dropIn: []byte(consolefleet.DropInBody)}
	rec := f.step().run()
	if rec.Outcome != consolefleet.OutcomeRemoved || rec.Exclusive || f.dropIn != nil || f.reloads != 1 || f.marker {
		t.Fatalf("%+v drop-in %q reloads %d marker %v", rec, f.dropIn, f.reloads, f.marker)
	}
	rec = f.step().run()
	if rec.Outcome != consolefleet.OutcomeAbsent || rec.Exclusive || f.removes != 1 || f.reloads != 1 {
		t.Fatalf("second pass: %+v removes %d reloads %d", rec, f.removes, f.reloads)
	}
}

func TestConsoleFleetNotExclusive(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*fakeConsoleFleet)
		reason string
	}{
		"preserved": {func(f *fakeConsoleFleet) { f.props.Preserve = "restart" }, "RuntimeDirectoryPreserve"},
		"mode":      {func(f *fakeConsoleFleet) { f.props.Mode = "0700" }, "RuntimeDirectoryMode"},
		"not applied": {func(f *fakeConsoleFleet) {
			f.props.RuntimeDirectory = nil
		}, "not in effect"},
		"app claim": {func(f *fakeConsoleFleet) { f.claimant, f.claimed = "old.example.com", true }, "old.example.com"},
		"directory owned by another user, console active": {func(f *fakeConsoleFleet) {
			// Task 3 review R1 P1: a process that held the directory before
			// root looked keeps it, whatever the claims on disk now say.
			f.dirOwner, f.dirExists = 1234, true
		}, "belongs to uid 1234"},
		"directory owned by another user, console stopped": {func(f *fakeConsoleFleet) {
			f.props.ActiveState = "inactive"
			f.dirOwner, f.dirExists = 1234, true
		}, "belongs to uid 1234"},
		"directory not a safe directory": {func(f *fakeConsoleFleet) {
			f.dirExists, f.dirErr = true, errors.New("/run/carlos-console is not a directory only its owner can write")
		}, "only its owner can write"},
		"console's own directory while stopped": {func(f *fakeConsoleFleet) {
			// Task 3 review R2 P2-3: systemd removes it at stop, so one
			// there while the console is not running is not the console's.
			f.props.ActiveState = "inactive"
			f.dirOwner, f.dirExists = consoleUID, true
		}, "exists while console.service is inactive"},
		"dynamic user": {func(f *fakeConsoleFleet) { f.props.DynamicUser = "yes" }, "DynamicUser=yes"},
		"unknown user": {func(f *fakeConsoleFleet) { f.props.User = "ghost" }, "ghost"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeConsoleFleet{uids: map[string]int{"console": consoleUID}, props: loadedConsole(), dropIn: []byte(consolefleet.DropInBody)}
			tc.mutate(f)
			rec := f.step().run()
			if rec.Exclusive || !strings.Contains(rec.Reason, tc.reason) {
				t.Fatalf("%+v, want not exclusive naming %q", rec, tc.reason)
			}
		})
	}
	// Stopped with no directory left behind is still exclusive, and so is a
	// running console's own directory; the record names its user's uid.
	f := &fakeConsoleFleet{uids: map[string]int{"console": consoleUID}, props: loadedConsole(), dropIn: []byte(consolefleet.DropInBody)}
	f.props.ActiveState = "inactive"
	if rec := f.step().run(); !rec.Exclusive || rec.ConsoleUID != consoleUID {
		t.Fatalf("stopped console, no directory: %+v", rec)
	}
	f.props.ActiveState = "active"
	f.dirOwner, f.dirExists = consoleUID, true
	if rec := f.step().run(); !rec.Exclusive || rec.ConsoleUID != consoleUID {
		t.Fatalf("running console's own directory: %+v", rec)
	}
	// A console running as root is never trusted with the socket: a
	// listener that started as root and dropped to another user still reads
	// as root (task 3 review R3 P1-2, Paul's round 4). No User=, or User=0.
	for _, user := range []string{"", "0"} {
		f.props.User = user
		f.dirOwner = 0
		if rec := f.step().run(); rec.Exclusive || !strings.Contains(rec.Reason, "runs as root") {
			t.Fatalf("root console (User=%q): %+v", user, rec)
		}
	}
}

func TestConsoleFleetShowFailureChangesNothing(t *testing.T) {
	f := &fakeConsoleFleet{showErr: errors.New("no bus"), dropIn: []byte(consolefleet.DropInBody)}
	rec := f.step().run()
	if rec.Outcome != consolefleet.OutcomeFailed || rec.Exclusive || f.writes+f.removes+f.reloads != 0 {
		t.Fatalf("%+v", rec)
	}
	f = &fakeConsoleFleet{props: consoleUnitProps{LoadState: "masked"}}
	if rec := f.step().run(); rec.Outcome != consolefleet.OutcomeFailed || rec.Exclusive || f.writes+f.removes != 0 {
		t.Fatalf("masked: %+v", rec)
	}
}

// The record is rewritten only when something but its time changed, so an
// idle hourly pass leaves the file alone.
func TestConsoleFleetRecordWrittenOnlyOnChange(t *testing.T) {
	f := &fakeConsoleFleet{uids: map[string]int{"console": consoleUID}, props: loadedConsole(), dropIn: []byte(consolefleet.DropInBody)}
	s := f.step()
	s.run()
	first := string(f.record)
	s.now = func() time.Time { return time.Date(2026, 11, 24, 11, 0, 0, 0, time.UTC) }
	s.run()
	if string(f.record) != first {
		t.Fatalf("idle pass rewrote the record:\n%s\n%s", first, f.record)
	}
	f.props.Preserve = "yes"
	s.run()
	var rec consolefleet.Record
	if err := json.Unmarshal(f.record, &rec); err != nil || rec.Exclusive {
		t.Fatalf("changed record not written: %s %v", f.record, err)
	}
	if _, err := consolefleet.DecodeRecord(f.record); err != nil {
		t.Fatalf("root's record does not decode: %v", err)
	}
}

func TestParseConsoleUnitProps(t *testing.T) {
	good := "Id=console.service\nLoadState=loaded\nActiveState=active\nRuntimeDirectory=console carlos-console\nRuntimeDirectoryMode=0755\nRuntimeDirectoryPreserve=no\nUser=console\nDynamicUser=no\n"
	p, err := parseConsoleUnitProps([]byte(good))
	if err != nil || p.LoadState != "loaded" || len(p.RuntimeDirectory) != 2 || !p.hasRuntimeDir(consolefleet.RuntimeDirName) || p.User != "console" || p.DynamicUser != "no" {
		t.Fatalf("%+v %v", p, err)
	}
	notFound := "Id=console.service\nLoadState=not-found\nActiveState=inactive\nRuntimeDirectory=\nRuntimeDirectoryMode=0755\nRuntimeDirectoryPreserve=no\nUser=\nDynamicUser=no\n"
	if p, err := parseConsoleUnitProps([]byte(notFound)); err != nil || p.LoadState != "not-found" || len(p.RuntimeDirectory) != 0 {
		t.Fatalf("not-found: %+v %v", p, err)
	}
	for name, raw := range map[string]string{
		"missing key":  "Id=console.service\nLoadState=loaded\n",
		"wrong unit":   strings.Replace(good, "Id=console.service", "Id=other.service", 1),
		"two blocks":   good + "\n" + good,
		"repeated key": good + "LoadState=loaded\n",
		"no equals":    good + "junk\n",
	} {
		if _, err := parseConsoleUnitProps([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

type fakeFleetEdge struct {
	call  *edge.ReplicaConsoleCall
	ready error
}

func (f fakeFleetEdge) LastReplicaConsoleCall() *edge.ReplicaConsoleCall { return f.call }
func (f fakeFleetEdge) ConsoleFleetSocketReady() error                   { return f.ready }

// TestBuildConsoleFleetBlock: a box with no console and no call reports
// nothing; otherwise root's record, the socket's readiness and the last
// call, each independent of the others.
func TestBuildConsoleFleetBlock(t *testing.T) {
	at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	exclusive := &consolefleet.Record{Schema: 1, Outcome: consolefleet.OutcomeUnchanged, Exclusive: true}
	absent := &consolefleet.Record{Schema: 1, Outcome: consolefleet.OutcomeAbsent}
	call := &edge.ReplicaConsoleCall{Source: edge.ReplicaConsoleSourceEnv, Result: "ok", At: at}
	if b := buildConsoleFleetBlock(nil, fakeFleetEdge{}); b != nil {
		t.Fatalf("no console, no call: %+v", b)
	}
	if b := buildConsoleFleetBlock(absent, fakeFleetEdge{}); b != nil {
		t.Fatalf("absent console, no call: %+v", b)
	}
	b := buildConsoleFleetBlock(exclusive, fakeFleetEdge{call: call})
	if b == nil || !b.SocketReady || b.Source != "env" || b.Result != "ok" || !b.At.Equal(at) || b.Record != exclusive {
		t.Fatalf("env call, socket ready: %+v", b)
	}
	b = buildConsoleFleetBlock(exclusive, fakeFleetEdge{call: call, ready: errors.New("lstat /run/carlos-console: no such file or directory")})
	if b == nil || b.SocketReady || !strings.Contains(b.SocketReason, "no such file") || b.Source != "env" {
		t.Fatalf("env call, socket absent: %+v", b)
	}
	b = buildConsoleFleetBlock(absent, fakeFleetEdge{call: call, ready: errors.New("x")})
	if b == nil || b.Source != "env" {
		t.Fatalf("a hub with no console that takes calls: %+v", b)
	}
	if b := buildConsoleFleetBlock(exclusive, nil); b == nil || b.SocketReady || b.Source != "" {
		t.Fatalf("no edge yet: %+v", b)
	}
}

// TestConsoleUnitUID: systemd's User= is empty (root), a number, or a name
// (task 3 review R2 P2-4).
func TestConsoleUnitUID(t *testing.T) {
	lookup := func(name string) (int, error) {
		if name == "console" {
			return 997, nil
		}
		return 0, errors.New("unknown user " + name)
	}
	for user, want := range map[string]int{"": 0, "0": 0, "997": 997, "console": 997} {
		if got, err := consoleUnitUID(user, lookup); err != nil || got != want {
			t.Errorf("User=%q: %d %v, want %d", user, got, err, want)
		}
	}
	for _, user := range []string{"ghost", "-1"} {
		if _, err := consoleUnitUID(user, lookup); err == nil {
			t.Errorf("User=%q resolved", user)
		}
	}
}

// TestConsoleFleetFailedRecordWriteDoesNotLeaveTheOldOne: a pass that
// cannot write its record removes the old one, or failing that sets the
// reload marker the edge refuses a record beside (whole-branch review P2);
// a reload's marker is cleared only once the record is written.
func TestConsoleFleetFailedRecordWriteDoesNotLeaveTheOldOne(t *testing.T) {
	f := &fakeConsoleFleet{uids: map[string]int{"console": consoleUID}, props: loadedConsole()}
	if rec := f.step().run(); !rec.Exclusive || f.record == nil || f.marker {
		t.Fatalf("first pass: %+v record %s marker %v", rec, f.record, f.marker)
	}
	f.props.Preserve = "yes"
	f.statusErr = errors.New("disk full")
	if rec := f.step().run(); rec.Exclusive || f.record != nil {
		t.Fatalf("write failed: %+v, old record still %s", rec, f.record)
	}
	f.record = []byte(`{"schema":1,"outcome":"unchanged","exclusive":true,"console_uid":997,"at":"2026-11-24T10:00:00Z"}`)
	f.removeErr2 = errors.New("read-only")
	f.step().run()
	if !f.marker {
		t.Fatal("neither written, removed nor marked")
	}
	g := &fakeConsoleFleet{uids: map[string]int{"console": consoleUID}, props: loadedConsole(), statusErr: errors.New("disk full")}
	g.step().run()
	if !g.marker || g.reloads != 1 {
		t.Fatalf("marker %v reloads %d, want the marker kept after a reload whose record was not written", g.marker, g.reloads)
	}
}
