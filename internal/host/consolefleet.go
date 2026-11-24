// Root's console step (hub console spec §4,
// docs/superpowers/specs/2026-11-24-hub-console-address-from-install-design.md):
// give console.service the runtime directory the console binds its fleet
// socket in, and record whether the console holds that directory alone. The
// edge forwards fleet boxes' console calls, with their bearer tokens, to the
// socket only while that record says so.
package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/consolefleet"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/rootstate"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/systemd"
)

// consoleUnitProps is what the step reads of console.service.
type consoleUnitProps struct {
	LoadState        string
	ActiveState      string
	RuntimeDirectory []string
	Mode             string
	Preserve         string
	User             string
	DynamicUser      string
}

func (p consoleUnitProps) hasRuntimeDir(name string) bool {
	return slices.Contains(p.RuntimeDirectory, name)
}

// consoleUnitShowKeys is the one systemctl show query the step makes.
var consoleUnitShowKeys = []string{"Id", "LoadState", "ActiveState", "RuntimeDirectory", "RuntimeDirectoryMode", "RuntimeDirectoryPreserve", "User", "DynamicUser"}

// parseConsoleUnitProps reads `systemctl show console.service -p <keys>`
// strictly: one block, every asked key exactly once, the unit's own Id.
// Anything else is an error and the step changes nothing.
func parseConsoleUnitProps(out []byte) (consoleUnitProps, error) {
	body := strings.TrimSpace(string(out))
	if strings.Contains(body, "\n\n") {
		return consoleUnitProps{}, errors.New("systemctl show answered more than one unit")
	}
	got := map[string]string{}
	for _, line := range strings.Split(body, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return consoleUnitProps{}, fmt.Errorf("systemctl show: unreadable line %q", line)
		}
		if _, dup := got[k]; dup {
			return consoleUnitProps{}, fmt.Errorf("systemctl show: %s twice", k)
		}
		got[k] = v
	}
	for _, k := range consoleUnitShowKeys {
		if _, ok := got[k]; !ok {
			return consoleUnitProps{}, fmt.Errorf("systemctl show: no %s", k)
		}
	}
	if got["Id"] != consolefleet.Unit {
		return consoleUnitProps{}, fmt.Errorf("systemctl show answered for %q, not %s", got["Id"], consolefleet.Unit)
	}
	return consoleUnitProps{
		LoadState:        got["LoadState"],
		ActiveState:      got["ActiveState"],
		RuntimeDirectory: strings.Fields(got["RuntimeDirectory"]),
		Mode:             got["RuntimeDirectoryMode"],
		Preserve:         got["RuntimeDirectoryPreserve"],
		User:             got["User"],
		DynamicUser:      got["DynamicUser"],
	}, nil
}

// consoleFleetStep is the step with every effect behind a seam;
// productionConsoleFleetStep holds the real ones.
type consoleFleetStep struct {
	show          func() (consoleUnitProps, error)
	reload        func() error
	readDropIn    func() (body []byte, exists bool, err error)
	writeDropIn   func([]byte) error
	removeDropIn  func() error
	markerPresent func() (bool, error)
	setMarker     func() error
	clearMarker   func() error
	claimant      func() (host string, claimed bool)
	lookupUID     func(user string) (int, error)
	// runDirOwner is /run/carlos-console's owner: exists false when absent,
	// an error when it is not a real directory only its owner can write.
	runDirOwner  func() (uid int, exists bool, err error)
	readStatus   func() ([]byte, error)
	writeStatus  func([]byte) error
	removeStatus func() error
	now          func() time.Time
}

// run is the whole step: decide (spec §4 steps 1-5), then persist the
// record, and only then clear a reload marker whose reload succeeded, so
// the edge never meets the record from before a drop-in change without the
// marker beside it (whole-branch review P2). It never fails the pass: every
// refusal is a record with Exclusive false and the reason.
func (s consoleFleetStep) run() consolefleet.Record {
	rec, reloaded := s.decide()
	if err := s.persist(rec); err != nil {
		log.Printf("adopt: console fleet record: %v", err)
		return rec
	}
	if reloaded {
		if err := s.clearMarker(); err != nil {
			log.Printf("adopt: console fleet: clearing the reload marker: %v; the next pass reloads again", err)
		}
	}
	return rec
}

// decide is spec §4 steps 1-5. reloaded reports a daemon-reload that
// succeeded with the marker still set; run clears it after the record.
func (s consoleFleetStep) decide() (rec consolefleet.Record, reloaded bool) {
	rec = consolefleet.Record{Schema: 1, At: s.now()}
	fail := func(format string, args ...any) (consolefleet.Record, bool) {
		rec.Outcome, rec.Reason, rec.Exclusive = consolefleet.OutcomeFailed, fmt.Sprintf(format, args...), false
		return rec, false
	}
	// A reload owed by an earlier pass comes first, whatever the bytes are
	// now: a drop-in changed on disk and never reloaded is not in effect.
	pending, err := s.markerPresent()
	if err != nil {
		return fail("reading the reload marker: %v", err)
	}
	if pending {
		if err := s.reload(); err != nil {
			return fail("daemon-reload owed by an earlier pass failed: %v", err)
		}
		reloaded = true
	}
	props, err := s.show()
	if err != nil {
		return fail("reading %s: %v", consolefleet.Unit, err)
	}
	cur, exists, err := s.readDropIn()
	if err != nil {
		return fail("reading %s: %v", consolefleet.DropInPath, err)
	}
	switch props.LoadState {
	case "loaded":
		rec.Outcome = consolefleet.OutcomeUnchanged
		if !exists || !bytes.Equal(cur, []byte(consolefleet.DropInBody)) {
			if reason := s.change(func() error { return s.writeDropIn([]byte(consolefleet.DropInBody)) }); reason != "" {
				return fail("%s", reason)
			}
			reloaded = true
			if props, err = s.show(); err != nil {
				return fail("reading %s after daemon-reload: %v", consolefleet.Unit, err)
			}
			rec.Outcome = consolefleet.OutcomeInstalled
		}
		rec.Exclusive, rec.ConsoleUID, rec.Reason = s.exclusive(props)
	case "not-found":
		rec.Outcome, rec.Reason = consolefleet.OutcomeAbsent, "no "+consolefleet.Unit+" on this box"
		if exists {
			if reason := s.change(s.removeDropIn); reason != "" {
				return fail("%s", reason)
			}
			reloaded = true
			rec.Outcome = consolefleet.OutcomeRemoved
		}
	default:
		return fail("%s is %s; nothing changed", consolefleet.Unit, props.LoadState)
	}
	return rec, reloaded
}

// change makes one change to the drop-in under the reload marker: the
// marker is durable before the change, and run clears it only after the
// reload has succeeded and the new record is written, so a failure
// anywhere leaves a reload the next pass owes and the edge refusing the
// record meanwhile (round 2, P2-2). It returns "" or the reason it stopped.
func (s consoleFleetStep) change(edit func() error) string {
	if err := s.setMarker(); err != nil {
		return fmt.Sprintf("cannot record a pending reload, so nothing was changed: %v", err)
	}
	if err := edit(); err != nil {
		return fmt.Sprintf("changing %s: %v; the next pass reloads", consolefleet.DropInPath, err)
	}
	if err := s.reload(); err != nil {
		return fmt.Sprintf("daemon-reload after changing %s: %v; the next pass retries", consolefleet.DropInPath, err)
	}
	return ""
}

// exclusive is spec §4 step 5: the console holds /run/carlos-console alone,
// with the lifetime and mode the design needs, and the directory, when it
// exists, belongs to the console's user. It returns that user's uid for the
// record: the edge checks the directory's owner against it on every call.
func (s consoleFleetStep) exclusive(p consoleUnitProps) (bool, int, string) {
	no := func(format string, args ...any) (bool, int, string) { return false, 0, fmt.Sprintf(format, args...) }
	if !p.hasRuntimeDir(consolefleet.RuntimeDirName) {
		return no("the drop-in is not in effect: %s has no RuntimeDirectory=%s", consolefleet.Unit, consolefleet.RuntimeDirName)
	}
	if p.Preserve != "no" {
		return no("%s sets RuntimeDirectoryPreserve=%s, so %s would outlive the console", consolefleet.Unit, p.Preserve, consolefleet.Dir)
	}
	if p.Mode != "0755" {
		return no("%s's RuntimeDirectoryMode is %s, not 0755", consolefleet.Unit, p.Mode)
	}
	if p.DynamicUser != "no" {
		return no("%s sets DynamicUser=%s, so its user cannot be checked", consolefleet.Unit, p.DynamicUser)
	}
	if host, claimed := s.claimant(); claimed {
		return no("a capability drop-in for %s also claims %s", host, consolefleet.Dir)
	}
	uid, err := consoleUnitUID(p.User, s.lookupUID)
	if err != nil {
		return no("%s runs as %s, whose uid cannot be found: %v", consolefleet.Unit, p.User, err)
	}
	// The edge proves the listener's uid with SO_PEERCRED, which the kernel
	// fixes at listen(). Only root can change its uid after that, so a
	// non-root console uid cannot be worn by a listener that started as
	// anyone else; uid 0 can (task 3 review R3 P1-2, Paul's round 4).
	if uid == 0 {
		return no("%s runs as root, and a listener that started as root and dropped to another user still reads as root, so the socket's listener cannot be proved", consolefleet.Unit)
	}
	owner, exists, err := s.runDirOwner()
	if err != nil {
		return no("checking %s: %v", consolefleet.Dir, err)
	}
	if exists && owner != uid {
		return no("%s belongs to uid %d, not %s's user (uid %d)", consolefleet.Dir, owner, consolefleet.Unit, uid)
	}
	switch p.ActiveState {
	case "active", "activating", "reloading", "deactivating":
	default:
		// systemd removes the directory when the unit stops, so one there
		// while the console is not running was not left by it (task 3
		// review R2 P2-3).
		if exists {
			return no("%s exists while %s is %s, so something else made it", consolefleet.Dir, consolefleet.Unit, p.ActiveState)
		}
	}
	return true, uid, ""
}

// consoleUnitUID is systemd's reading of User=: empty is root, a number is
// that uid (task 3 review R2 P2-4), anything else a user name to look up.
func consoleUnitUID(user string, lookup func(string) (int, error)) (int, error) {
	if user == "" {
		return 0, nil
	}
	if n, err := strconv.Atoi(user); err == nil {
		if n < 0 {
			return 0, fmt.Errorf("uid %d", n)
		}
		return n, nil
	}
	return lookup(user)
}

// persist writes rec unless the stored record differs only in its time, so
// an idle hourly pass does not churn the file; At is when this state began.
//
// A record that cannot be written must not leave the old one in force
// (whole-branch review P2): root removes it, and if even that fails sets
// the reload marker, which the edge refuses a record beside. Either way
// the edge stops using the socket until a pass writes a record.
func (s consoleFleetStep) persist(rec consolefleet.Record) error {
	if raw, err := s.readStatus(); err == nil {
		if old, err := consolefleet.DecodeRecord(raw); err == nil && old.Outcome == rec.Outcome && old.Reason == rec.Reason && old.Exclusive == rec.Exclusive && old.ConsoleUID == rec.ConsoleUID {
			return nil
		}
	}
	raw, err := json.Marshal(rec)
	if err == nil {
		err = s.writeStatus(raw)
	}
	if err == nil {
		return nil
	}
	if rerr := s.removeStatus(); rerr != nil {
		if merr := s.setMarker(); merr != nil {
			return fmt.Errorf("writing it: %v; removing the old one: %v; setting the reload marker: %v", err, rerr, merr)
		}
		return fmt.Errorf("writing it: %v; removing the old one: %v; the reload marker now stands", err, rerr)
	}
	return fmt.Errorf("writing it: %v; the old record is removed", err)
}

// productionConsoleFleetStep is the step as root runs it.
func productionConsoleFleetStep(ctx context.Context) consoleFleetStep {
	store := func() (rootstate.Store, error) { return rootstate.Open(consolefleet.StatusDir, true, true) }
	withStore := func(f func(rootstate.Store) error) error {
		st, err := store()
		if err != nil {
			return err
		}
		defer st.Close()
		return f(st)
	}
	return consoleFleetStep{
		show: func() (consoleUnitProps, error) {
			out, err := systemd.Command(systemd.Systemctl, "show", consolefleet.Unit, "-p", strings.Join(consoleUnitShowKeys, ",")).Output(ctx)
			if err != nil {
				return consoleUnitProps{}, err
			}
			return parseConsoleUnitProps(out)
		},
		reload:     daemonReload,
		readDropIn: readConsoleFleetDropIn,
		writeDropIn: func(b []byte) error {
			if err := os.MkdirAll(filepath.Dir(consolefleet.DropInPath), 0o755); err != nil {
				return err
			}
			return hostfloor.Durable(consolefleet.DropInPath, b, 0o644)
		},
		removeDropIn: func() error {
			if err := os.Remove(consolefleet.DropInPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return syncDir(filepath.Dir(consolefleet.DropInPath))
		},
		markerPresent: func() (bool, error) {
			found := false
			err := withStore(func(st rootstate.Store) error {
				_, err := st.Read(consolefleet.ReloadPending)
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				found = err == nil
				return err
			})
			return found, err
		},
		setMarker: func() error {
			return withStore(func(st rootstate.Store) error { return st.Write(consolefleet.ReloadPending, []byte("1\n")) })
		},
		clearMarker: func() error {
			return withStore(func(st rootstate.Store) error { return st.Remove(consolefleet.ReloadPending) })
		},
		claimant: func() (string, bool) { return caps.RuntimeDirClaimant(dropInRoot, consolefleet.RuntimeDirName) },
		lookupUID: func(name string) (int, error) {
			u, err := user.Lookup(name)
			if err != nil {
				return 0, err
			}
			return strconv.Atoi(u.Uid)
		},
		runDirOwner: func() (int, bool, error) { return dirOwner(consolefleet.Dir) },
		readStatus: func() ([]byte, error) {
			var raw []byte
			err := withStore(func(st rootstate.Store) error {
				var err error
				raw, err = st.Read(consolefleet.StatusFile)
				return err
			})
			return raw, err
		},
		removeStatus: func() error {
			return withStore(func(st rootstate.Store) error { return st.Remove(consolefleet.StatusFile) })
		},
		writeStatus: func(b []byte) error {
			return withStore(func(st rootstate.Store) error { return st.Write(consolefleet.StatusFile, b) })
		},
		now: time.Now,
	}
}

// readConsoleFleetDropIn reads root's drop-in. The directory it lives in
// must pass rootstate's trust walk (root-owned all the way from /), or the
// step stops: writing into it would not make the file root's. In that
// trusted directory, an entry that is absent is (nil, false); one that is
// not a plain root-owned file only root can write, with one link (a
// symlink, a hard link, another owner, a directory) is reported present
// with no bytes, so the step replaces it with its own file by rename (task
// 3 review R1 P2-3 and R2 P2-2).
func readConsoleFleetDropIn() ([]byte, bool, error) {
	return readConsoleFleetDropInAt(consolefleet.DropInPath)
}

func readConsoleFleetDropInAt(path string) ([]byte, bool, error) {
	dirPath := filepath.Dir(path)
	d, err := rootstate.OpenTrustedDir(dirPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("%s is not a root-owned directory: %w", dirPath, err)
	}
	defer d.Close()
	name := filepath.Base(path)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	f, err := rootstate.OpenTrustedFileIn(d, name)
	if err != nil {
		return nil, true, nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, consolefleet.MaxRecord+1))
	return b, true, err
}

// adoptConsoleFleetStep is the step runAdoptUnderRootRelease runs; a
// variable so a test can drive the real pass with the step injected.
var adoptConsoleFleetStep = func(ctx context.Context) {
	rec := productionConsoleFleetStep(ctx).run()
	log.Print(consoleFleetLogLine(rec))
}

func consoleFleetLogLine(rec consolefleet.Record) string {
	line := fmt.Sprintf("console fleet: %s, exclusive=%t", rec.Outcome, rec.Exclusive)
	if rec.Reason != "" {
		line += ": " + rec.Reason
	}
	return line
}

// consoleFleetEdge is what the heartbeat reads of the edge.
type consoleFleetEdge interface {
	LastReplicaConsoleCall() *edge.ReplicaConsoleCall
	ConsoleFleetSocketReady() error
}

// publishReplicaSources hands the heartbeat the running edge's replica
// snapshots and its console fleet state.
func publishReplicaSources(e *edge.Edge) {
	setReplicaSource(e.ReplicaSnapshots)
	consoleFleetEdgeSource.Store(e)
}

// consoleFleetEdgeSource is the running edge, once it exists.
var consoleFleetEdgeSource atomic.Pointer[edge.Edge]

// consoleFleetProbe is the heartbeat's console fleet block, or nil on a
// box with no console (root's record absent or "absent") and no box call.
func consoleFleetProbe() *status.ConsoleFleet {
	var e consoleFleetEdge
	if p := consoleFleetEdgeSource.Load(); p != nil {
		e = p
	}
	return buildConsoleFleetBlock(readConsoleFleetRecordForStatus(), e)
}

// readConsoleFleetRecordForStatus is root's record through the same
// trusted store root writes it with; nil when absent or unreadable.
func readConsoleFleetRecordForStatus() *consolefleet.Record {
	st, err := rootstate.Open(consolefleet.StatusDir, false, true)
	if err != nil {
		return nil
	}
	defer st.Close()
	raw, err := st.Read(consolefleet.StatusFile)
	if err != nil {
		return nil
	}
	rec, err := consolefleet.DecodeRecord(raw)
	if err != nil {
		return nil
	}
	return &rec
}

func buildConsoleFleetBlock(rec *consolefleet.Record, e consoleFleetEdge) *status.ConsoleFleet {
	var call *edge.ReplicaConsoleCall
	if e != nil {
		call = e.LastReplicaConsoleCall()
	}
	hasConsole := rec != nil && rec.Outcome != consolefleet.OutcomeAbsent && rec.Outcome != consolefleet.OutcomeRemoved
	if !hasConsole && call == nil {
		return nil
	}
	b := &status.ConsoleFleet{Record: rec}
	if e != nil {
		if err := e.ConsoleFleetSocketReady(); err != nil {
			b.SocketReason = err.Error()
		} else {
			b.SocketReady = true
		}
	} else {
		b.SocketReason = "the edge is not running yet"
	}
	if call != nil {
		b.Source, b.Result, b.At = call.Source, call.Result, call.At
	}
	return b
}
