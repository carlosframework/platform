package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// seedOwed leaves host owed a page on disk, as an agent that stopped
// before delivering it would.
func seedOwed(t *testing.T, dataDir, host string, since time.Time) string {
	t.Helper()
	path := unrestorableOwedPath(dataDir, host)
	writeOwedFile(path, owedRecord{Host: host, Reason: "chain-gap", Since: since, ID: newDebtID()})
	if !onDisk(t, path) {
		t.Fatalf("seeding %s's owed file failed", host)
	}
	return path
}

// seedRaw writes body as the owed file name.
func seedRaw(t *testing.T, dataDir, name string, body []byte) string {
	t.Helper()
	dir := filepath.Join(dataDir, UnrestorablePagedDir, unrestorableOwedDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func seedStamp(t *testing.T, dataDir, host string, at time.Time) {
	t.Helper()
	writeUnrestorableStamp(host, unrestorableStampPath(dataDir, host), unrestorableStamp{at: at})
	if _, ok := readUnrestorableStamp(host, unrestorableStampPath(dataDir, host)); !ok {
		t.Fatalf("seeding %s's stamp failed", host)
	}
}

// productionService is r's backend inside the production composition, a
// SplitBackend, in a Service; shutdown ends it once, and a failure still
// ends it.
func productionService(t *testing.T, r *groupRig) (a *Service, shutdown func()) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() }) // registered first, so it runs after the shutdown
	a = newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, &SplitBackend{Exec: r.b, Unit: &fakeBackend{}}, reg)
	var shut sync.Once
	shutdown = func() {
		shut.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			a.Shutdown(ctx)
		})
	}
	t.Cleanup(shutdown)
	return a, shutdown
}

// Round 9, P1 (Astra and Fable): production gives the Service a
// SplitBackend, not the ExecBackend, so the pages' lifetime has to reach
// the exec backend through it. Through the real composition: an owed page
// left by an earlier agent is sent after Start with no wake, and Shutdown
// leaves no timer and a later debt on disk, which the next start pages
// (round 11).
func TestUnrestorableLifetimeThroughTheProductionBackend(t *testing.T) {
	r := newGroupRig(t)
	left := groupHost(0)
	seedOwed(t, r.b.DataDir, left, r.clk.clock().Add(-time.Minute))
	a, shutdown := productionService(t, r)
	a.Start()
	r.clk.advance(unrestorablePageWindow)
	if p := r.sent(); len(p) != 1 || named(p, []string{left})[left] != 1 {
		t.Fatalf("after Start and a window with no wake: pages %+v, want one naming %s", p, left)
	}
	late := groupHost(1)
	r.wake(t, late)
	shutdown()
	if p := r.sent(); len(p) != 1 {
		t.Fatalf("Shutdown sent a page a file records: %+v", p[1:])
	}
	if n := r.clk.live(); n != 0 {
		t.Fatalf("%d timers left after Shutdown", n)
	}
	next := newGroupRigAt(t, r.b.DataDir, r.clk)
	next.b.startUnrestorablePaging()
	next.clk.advance(unrestorablePageWindow)
	if p := next.sent(); len(p) != 1 || named(p, []string{late})[late] != 1 {
		t.Fatalf("the next start sent %+v, want one page naming %s", p, late)
	}
}

// Round 11, Astra P1: a debt the disk refused, kept in memory, is written
// by Shutdown once the disk allows it, even with the sink down and its
// retry not yet due, and the next start pages it.
func TestUnrestorableShutdownWritesWhatTheDiskRefused(t *testing.T) {
	r := newGroupRig(t)
	h := groupHost(0)
	unblock := blockOwed(t, r.b.DataDir, h)
	_, shutdown := productionService(t, r)
	r.set(errors.New("sink down"), nil)
	r.wake(t, h)
	unblock()
	shutdown()
	if !onDisk(t, unrestorableOwedPath(r.b.DataDir, h)) {
		t.Fatal("Shutdown did not write the debt the disk had refused")
	}
	next := newGroupRigAt(t, r.b.DataDir, r.clk)
	next.b.startUnrestorablePaging()
	next.clk.advance(unrestorablePageWindow)
	if p := next.sent(); len(p) != 1 || named(p, []string{h})[h] != 1 {
		t.Fatalf("the next start sent %+v, want one page naming %s", p, h)
	}
}

// Round 11: an owed page's window runs from its Since, not from each
// start, so an agent that restarts every thirty seconds still pages it a
// window after it was owed.
func TestUnrestorableRestartsDoNotHoldBackThePage(t *testing.T) {
	clk := newPageClock()
	dataDir := testExecBackend(t).DataDir
	h := groupHost(0)
	seedOwed(t, dataDir, h, clk.clock())
	var rigs []*groupRig
	for range 4 {
		r := newGroupRigAt(t, dataDir, clk)
		rigs = append(rigs, r)
		r.b.startUnrestorablePaging()
		clk.advance(30 * time.Second)
		r.stopPaging(context.Background())
	}
	sent := 0
	for _, r := range rigs {
		sent += named(r.sent(), []string{h})[h]
	}
	if sent != 1 {
		t.Fatalf("%s was named in %d pages across four quick restarts, want 1", h, sent)
	}
}

// Round 9, Astra P1: an owed file the start cannot read for an operational
// reason is kept and read again on the retry timer, never removed; so is a
// directory it cannot list.
func TestUnrestorableReloadKeepsWhatItCannotRead(t *testing.T) {
	skipAsRoot(t, "permissions do not bind root")
	for _, what := range []string{"file", "directory"} {
		t.Run(what, func(t *testing.T) {
			old := newGroupRig(t)
			h := groupHost(0)
			path := seedOwed(t, old.b.DataDir, h, old.clk.clock())
			locked := path
			if what == "directory" {
				locked = filepath.Dir(path)
			}
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
			r := newGroupRigAt(t, old.b.DataDir, old.clk)
			r.b.startUnrestorablePaging()
			r.clk.advance(unrestorablePageWindow)
			if err := os.Chmod(locked, 0o700); err != nil {
				t.Fatal(err)
			}
			if !onDisk(t, path) {
				t.Fatalf("an owed file the start could not read was removed")
			}
			r.clk.advance(unrestorableRetryEvery + unrestorablePageWindow)
			if p := r.sent(); len(p) != 1 || named(p, []string{h})[h] != 1 {
				t.Fatalf("pages %+v, want one naming %s once it could be read", p, h)
			}
		})
	}
}

// Round 9, Fable P3-1: the writer's own staging entries in owed/ are not
// owed pages: the start leaves them to the reaper and says nothing about
// them, and still pages the owed file beside them.
func TestUnrestorableReloadSkipsWriterStaging(t *testing.T) {
	old := newGroupRig(t)
	h := groupHost(0)
	seedOwed(t, old.b.DataDir, h, old.clk.clock())
	stage := filepath.Join(old.b.DataDir, UnrestorablePagedDir, unrestorableOwedDir, ".carlos-write-0123456789abcdef0123456789abcdef")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "data"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := captureLog(t)
	r := newGroupRigAt(t, old.b.DataDir, old.clk)
	r.b.startUnrestorablePaging()
	r.clk.advance(unrestorablePageWindow)
	if strings.Contains(logs.String(), ".carlos-write-") {
		t.Fatalf("the start logged the writer's staging entry: %s", logs.String())
	}
	if p := r.sent(); len(p) != 1 || named(p, []string{h})[h] != 1 {
		t.Fatalf("pages %+v, want one naming %s", p, h)
	}
}

// Round 9, Astra P2: an owed file that could not be written is written on
// the retry timer once it can be, with no wake, while the sink is still
// down; the wake's refusal is unchanged.
func TestUnrestorableFailedOwedWriteIsRetried(t *testing.T) {
	r := newGroupRig(t)
	h := groupHost(0)
	block := filepath.Join(r.b.DataDir, UnrestorablePagedDir, unrestorableOwedDir)
	if err := os.MkdirAll(filepath.Dir(block), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(block, nil, 0o600); err != nil { // a file where the directory goes
		t.Fatal(err)
	}
	r.set(errors.New("sink down"), nil)
	r.wake(t, h)
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	r.clk.advance(unrestorableRetryEvery + unrestorablePageWindow)
	if !onDisk(t, unrestorableOwedPath(r.b.DataDir, h)) {
		t.Fatal("the owed file was never written once the disk allowed it")
	}
	if len(r.sent()) != 0 {
		t.Fatal("a page was delivered with the sink down")
	}
}

// Round 9, Fable P2: with no pager there is nobody to page, so the start
// arms nothing (a timer would only spin) and leaves the owed files.
func TestUnrestorableNoPagerArmsNothing(t *testing.T) {
	old := newGroupRig(t)
	path := seedOwed(t, old.b.DataDir, groupHost(0), old.clk.clock())
	r := newGroupRigAt(t, old.b.DataDir, old.clk)
	r.b.Page, r.b.PageDelivered = nil, nil
	r.b.startUnrestorablePaging()
	if n := r.clk.live(); n != 0 {
		t.Fatalf("%d timers armed with no pager", n)
	}
	if !onDisk(t, path) {
		t.Fatal("the owed file was removed with no pager")
	}
}

// Round 9, Astra P2: Shutdown's budget holds: the stop returns within its
// bound even while the pages' state is held, and says with an ALERT that it
// could not name the hosts it owes (round 13).
func TestUnrestorableStopKeepsItsBudget(t *testing.T) {
	t.Run("state held", func(t *testing.T) {
		r := newGroupRig(t)
		r.wake(t, groupHost(0))
		logs := captureLog(t)
		r.b.unrestorable.mu.Lock()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		var st *unrestorableStop
		done := make(chan struct{})
		goTracked(func() {
			defer close(done)
			st = r.b.stopUnrestorablePaging(ctx)
			st.end()
		})
		select {
		case <-done:
			r.b.unrestorable.mu.Unlock()
		case <-time.After(3 * time.Second):
			r.b.unrestorable.mu.Unlock()
			<-done
			t.Fatal("the stop waited past its budget on the pages' state")
		}
		<-st.done
		if !strings.Contains(logs.String(), "ALERT: stopping: the shutdown's time ran out before the hosts owed an unrestorable-backup page were named") {
			t.Fatalf("no ALERT for the hosts the stop could not name: %s", logs.String())
		}
	})
}

// Round 9, Fable P3-3: a stop while a timer's page is in flight ends that
// page at once, waits for nothing past its budget, and leaves no timer;
// the host stays owed for the next start.
func TestUnrestorableStopWhileAPageIsInFlight(t *testing.T) {
	r := newGroupRig(t)
	h := groupHost(0)
	r.wake(t, h)
	started := make(chan struct{})
	var sendCtx context.Context
	send := r.b.PageDelivered
	r.b.PageDelivered = func(ctx context.Context, level, subject, body string) error {
		sendCtx = ctx
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	flushed := make(chan struct{})
	goTracked(func() { defer close(flushed); r.clk.advance(unrestorablePageWindow) })
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	begun := time.Now()
	r.stopPaging(ctx)
	<-flushed
	r.b.PageDelivered = send
	if took := time.Since(begun); took > 3*time.Second {
		t.Fatalf("the stop took %v", took)
	}
	if sendCtx.Err() == nil {
		t.Fatal("the page in flight was not ended by the stop")
	}
	if n := r.clk.live(); n != 0 {
		t.Fatalf("%d timers after the stop", n)
	}
	if !onDisk(t, unrestorableOwedPath(r.b.DataDir, h)) {
		t.Fatal("the undelivered host lost its debt")
	}
}

// Round 11 (Astra P2-4, Fable P3): a stamp ends a debt at the start only
// when it records that debt's id, so a page was delivered for it; a stamp
// of any other time or debt, from the future or not, leaves it owed. An
// owed file whose Since is from the future, or that has no id, is still
// owed, and written again mended; one with no Since is not an owed page.
func TestUnrestorableReloadStampRules(t *testing.T) {
	cases := []struct {
		name  string
		stamp time.Duration // from since; 0 is none
		same  bool          // the stamp records the file's debt
		other bool          // the stamp records another debt
		noID  bool
		since bool          // whether the file has a Since
		ahead time.Duration // how far the file's Since is ahead of now
		paged bool
		kept  bool // the owed file is left after the start, before any page
	}{
		{name: "no stamp", since: true, paged: true, kept: true},
		{name: "older stamp", stamp: -10 * time.Minute, since: true, paged: true, kept: true},
		{name: "newer stamp of no debt", stamp: time.Minute, since: true, paged: true, kept: true},
		{name: "stamp of this debt", stamp: time.Minute, same: true, since: true},
		{name: "stamp of another debt", stamp: time.Minute, other: true, since: true, paged: true, kept: true},
		{name: "future stamp", stamp: 3 * time.Hour, since: true, paged: true, kept: true},
		{name: "no id", noID: true, since: true, paged: true, kept: true},
		{name: "missing since"},
		{name: "future since", since: true, ahead: 3 * time.Hour, paged: true, kept: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			old := newGroupRig(t)
			h := groupHost(0)
			old.clk.advance(2 * time.Hour)
			now := old.clk.clock()
			since := now.Add(-30 * time.Minute)
			if c.ahead != 0 {
				since = now.Add(c.ahead)
			}
			rec := owedRecord{Host: h, Reason: "chain-gap", ID: newDebtID()}
			if c.since {
				rec.Since = since
			}
			if c.noID {
				rec.ID = ""
			}
			path := unrestorableOwedPath(old.b.DataDir, h)
			writeOwedFile(path, rec)
			if c.stamp != 0 {
				st := unrestorableStamp{at: since.Add(c.stamp)}
				if c.same {
					st.debt = rec.ID
				}
				if c.other {
					st.debt = newDebtID()
				}
				writeUnrestorableStamp(h, unrestorableStampPath(old.b.DataDir, h), st)
			}
			r := newGroupRigAt(t, old.b.DataDir, old.clk)
			r.b.startUnrestorablePaging()
			if got := onDisk(t, path); got != c.kept {
				t.Fatalf("owed file kept = %v, want %v", got, c.kept)
			}
			wait := unrestorablePageWindow
			if c.noID || c.ahead != 0 {
				r.set(errors.New("sink down"), nil)
				r.clk.advance(0) // the mended record is written at once
				got, err := readOwedFile(path, unrestorableName(h))
				if err != nil || !validDebtID(got.ID) || got.Since.After(r.clk.clock()) {
					t.Fatalf("the owed file was not mended: %+v, %v", got, err)
				}
				r.set(nil, nil)
				wait = unrestorableRetryEvery
			}
			r.clk.advance(wait)
			if got := len(r.sent()) == 1; got != c.paged {
				t.Fatalf("paged = %v (%d pages), want %v", got, len(r.sent()), c.paged)
			}
			if c.paged {
				st, ok := readUnrestorableStamp(h, unrestorableStampPath(r.b.DataDir, h))
				if !ok || !validDebtID(st.debt) {
					t.Fatalf("the delivered page's stamp records no debt: %+v", st)
				}
			}
		})
	}
	// owe keeps the same rule: a stamp from the future does not hold back
	// a new debt's page.
	r := newGroupRig(t)
	h := groupHost(0)
	seedStamp(t, r.b.DataDir, h, r.clk.clock().Add(3*time.Hour))
	r.wake(t, h)
	r.clk.advance(unrestorablePageWindow)
	if len(r.sent()) != 1 {
		t.Fatalf("a stamp from the future held back the page")
	}
}

// Round 11, Astra P2-4: a stamp from the future that a new debt ignored
// does not end that debt once the clock has caught up with it: across a
// restart past the skew, the debt is still owed and paged.
func TestUnrestorableFutureStampNeverErasesADebt(t *testing.T) {
	r := newGroupRig(t)
	h := groupHost(0)
	seedStamp(t, r.b.DataDir, h, r.clk.clock().Add(unrestorableClockSkew+5*time.Minute))
	r.set(errors.New("sink down"), nil)
	r.wake(t, h)
	r.clk.advance(unrestorablePageWindow + 6*time.Minute) // the stamp now counts
	r.stopPaging(context.Background())
	next := newGroupRigAt(t, r.b.DataDir, r.clk)
	next.b.startUnrestorablePaging()
	if !onDisk(t, unrestorableOwedPath(r.b.DataDir, h)) {
		t.Fatal("a stamp the debt never had ended it at the start")
	}
	next.clk.advance(unrestorablePageWindow)
	if p := next.sent(); len(p) != 1 || named(p, []string{h})[h] != 1 {
		t.Fatalf("the next start sent %+v, want one page naming %s", p, h)
	}
}

// Round 11, Fable P3: an owed file that stays unreadable is paged once,
// naming the file, after unrestorableUnreadableAfter readings, and not
// again; once it can be read, its host is paged.
func TestUnrestorableUnreadableOwedFileIsPagedOnce(t *testing.T) {
	skipAsRoot(t, "permissions do not bind root")
	old := newGroupRig(t)
	h := groupHost(0)
	path := seedOwed(t, old.b.DataDir, h, old.clk.clock())
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	r := newGroupRigAt(t, old.b.DataDir, old.clk)
	r.b.startUnrestorablePaging()
	r.clk.advance(unrestorableRetryEvery)
	if n := r.sendCount(); n != 0 {
		t.Fatalf("paged after %d readings: %d pages", 2, n)
	}
	r.clk.advance(unrestorableRetryEvery)
	p := r.sent()
	if len(p) != 1 || p[0].subject != unrestorableUnreadableSubject || !strings.Contains(p[0].body, path) {
		t.Fatalf("after %d readings: pages %+v, want one saying %s cannot be read", unrestorableUnreadableAfter, p, path)
	}
	r.clk.advance(4 * unrestorableRetryEvery)
	if n := r.sendCount(); n != 1 {
		t.Fatalf("the unreadable file was paged %d times, want once", n)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	r.clk.advance(unrestorableRetryEvery)
	if p := r.sent(); len(p) != 2 || named(p[1:], []string{h})[h] != 1 {
		t.Fatalf("once readable: pages %+v, want a second naming %s", p, h)
	}
}

// Round 9, Fable P3-2: an owed file that is corrupt, too large or not
// named for its host is not an owed page: removed, said in the log, and
// nobody is paged from it.
func TestUnrestorableReloadRemovesMalformedFiles(t *testing.T) {
	h := groupHost(0)
	good := `{"host":"` + h + `","reason":"chain-gap","since":"2026-12-21T09:30:00Z"}`
	cases := []struct {
		name, file string
		body       []byte
	}{
		{"corrupt", unrestorableName(h), []byte("{not json")},
		{"too large", unrestorableName(h), []byte(good + strings.Repeat(" ", unrestorableOwedMax))},
		{"misnamed", unrestorableName(groupHost(1)), []byte(good)},
		{"unknown reason", unrestorableName(h), []byte(strings.Replace(good, "chain-gap", "anything", 1))},
		{"bad host", unrestorableName("not a host"), []byte(strings.Replace(good, h, "not a host", 1))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			old := newGroupRig(t)
			path := seedRaw(t, old.b.DataDir, c.file, c.body)
			logs := captureLog(t)
			r := newGroupRigAt(t, old.b.DataDir, old.clk)
			r.b.startUnrestorablePaging()
			if onDisk(t, path) {
				t.Fatal("a malformed owed file was kept")
			}
			if !strings.Contains(logs.String(), path) {
				t.Fatalf("the log does not name %s: %s", path, logs.String())
			}
			r.clk.advance(unrestorablePageWindow + unrestorableRetryEvery)
			if r.sendCount() != 0 {
				t.Fatalf("a malformed owed file paged")
			}
		})
	}
}

// otherStripe is a host whose files take none of the stripes of hosts.
func otherStripe(t *testing.T, s *unrestorableState, hosts ...string) string {
	t.Helper()
	for i := 1; i < 1000; i++ {
		h, free := groupHost(i), true
		for _, other := range hosts {
			free = free && s.fileLock(unrestorableName(h)) != s.fileLock(unrestorableName(other))
		}
		if free {
			return h
		}
	}
	t.Fatal("no host on another stripe")
	return ""
}

// holdFileOp makes s's file work on path wait, once, until the returned
// release is called; reached closes as it starts waiting.
func holdFileOp(s *unrestorableState, path string) (reached <-chan struct{}, release func()) {
	at, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.fileOp = func(p string) {
		if p == path {
			once.Do(func() { close(at); <-gate })
		}
	}
	return at, sync.OnceFunc(func() { close(gate) })
}

// Round 11, Astra P2-3; round 12, Fable P2-7: the start's reading of one
// host's file, and the settling of one host's page, hold up no other
// host's wake while that file work is slow: it is done outside the pages'
// state. The test holds the file work itself, not the stripe.
func TestUnrestorableOneHostsFilesHoldUpNoOther(t *testing.T) {
	wakeWithin := func(t *testing.T, r *groupRig, host string) {
		t.Helper()
		done := make(chan struct{})
		goTracked(func() { defer close(done); r.wake(t, host) })
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("a wake of %s waited on another host's file work", host)
		}
	}
	t.Run("reading", func(t *testing.T) {
		old := newGroupRig(t)
		a := groupHost(0)
		path := seedOwed(t, old.b.DataDir, a, old.clk.clock())
		r := newGroupRigAt(t, old.b.DataDir, old.clk)
		s := &r.b.unrestorable
		reached, release := holdFileOp(s, path)
		defer release() // a failure below still lets it go
		loaded := make(chan struct{})
		goTracked(func() { defer close(loaded); r.b.loadOwed() })
		<-reached
		wakeWithin(t, r, otherStripe(t, s, a))
		release()
		<-loaded
	})
	t.Run("settling", func(t *testing.T) {
		r := newGroupRig(t)
		a := groupHost(0)
		s := &r.b.unrestorable
		r.wake(t, a)
		page := s.owedHosts(func(*owedHost, time.Time) bool { return true })
		reached, release := holdFileOp(s, unrestorableStampPath(r.b.DataDir, a))
		defer release()
		settled := make(chan struct{})
		goTracked(func() { defer close(settled); s.settlePage(r.b.DataDir, page, nil) })
		<-reached
		wakeWithin(t, r, otherStripe(t, s, a))
		release()
		<-settled
		if !onDisk(t, unrestorableStampPath(r.b.DataDir, a)) {
			t.Fatalf("%s was not stamped once its file work went on", a)
		}
	})
}

// Round 12, Astra P1-3: Shutdown joins a page already in flight, so one a
// sink accepted as the stop came is stamped, and its file removed, before
// the stop ends; the next start does not send it again.
func TestUnrestorableStopJoinsAnAcceptedPage(t *testing.T) {
	r := newGroupRig(t)
	h := groupHost(0)
	r.wake(t, h)
	started := make(chan struct{})
	r.b.PageDelivered = func(ctx context.Context, _, _, _ string) error {
		close(started)
		<-ctx.Done()
		return nil // the sink took it as the stop came
	}
	s := &r.b.unrestorable
	reached, release := holdFileOp(s, unrestorableStampPath(r.b.DataDir, h))
	defer release()
	flushed := make(chan struct{})
	goTracked(func() { defer close(flushed); r.clk.advance(unrestorablePageWindow) })
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st := r.b.stopUnrestorablePaging(ctx)
	<-reached
	ended := make(chan struct{})
	goTracked(func() { defer close(ended); st.end() })
	select {
	case <-ended:
		t.Fatal("the stop ended before the accepted page was stamped")
	case <-time.After(300 * time.Millisecond):
	}
	release()
	<-ended
	<-flushed
	if !onDisk(t, unrestorableStampPath(r.b.DataDir, h)) || onDisk(t, unrestorableOwedPath(r.b.DataDir, h)) {
		t.Fatal("the accepted page was not settled by the time the stop ended")
	}
}

// Round 12 (Astra P1-1, Fable P2-1): hosts refused in one window still
// share one page across a restart, staggered as they were, and so do
// hosts of which some are already past due. A host whose record is mended
// (owed from now, its rewrite refused) cannot push the page out across
// restarts every 30 seconds.
func TestUnrestorableRestartKeepsTheGroup(t *testing.T) {
	for _, c := range []struct {
		name   string
		sinces []time.Duration // from the restart
	}{
		{"staggered", []time.Duration{-30 * time.Second, -25 * time.Second, -20 * time.Second}},
		{"some past due", []time.Duration{-90 * time.Second, -30 * time.Second}},
		// Inside the clock skew, so not mended: still due within a window.
		{"ahead of the clock", []time.Duration{4 * time.Minute}},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := newGroupRig(t)
			var hosts []string
			for i, d := range c.sinces {
				hosts = append(hosts, groupHost(i))
				seedOwed(t, old.b.DataDir, groupHost(i), old.clk.clock().Add(d))
			}
			r := newGroupRigAt(t, old.b.DataDir, old.clk)
			r.b.startUnrestorablePaging()
			r.clk.advance(unrestorablePageWindow)
			if p := r.sent(); len(p) != 1 || len(named(p, hosts)) != len(hosts) {
				t.Fatalf("pages %+v, want one naming %v", p, hosts)
			}
		})
	}
	t.Run("a mended host restarting", func(t *testing.T) {
		skipAsRoot(t, "permissions do not bind root")
		clk := newPageClock()
		dataDir := testExecBackend(t).DataDir
		// Alone, so no other debt's Since makes it due (round 13).
		m := groupHost(0)
		seedOwed(t, dataDir, m, clk.clock().Add(3*time.Hour)) // from a clock that was wrong
		dir := filepath.Dir(unrestorableOwedPath(dataDir, m))
		if err := os.Chmod(dir, 0o500); err != nil { // its mended record cannot be written
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		var rigs []*groupRig
		for range 4 {
			r := newGroupRigAt(t, dataDir, clk)
			rigs = append(rigs, r)
			r.b.startUnrestorablePaging()
			clk.advance(30 * time.Second)
			r.stopPaging(context.Background())
		}
		n := 0
		for _, r := range rigs {
			n += named(r.sent(), []string{m})[m]
		}
		if n == 0 {
			t.Fatalf("across four quick restarts the mended host was never paged")
		}
	})
}

// Round 13, Astra P1: debts that arrive later cannot starve one already
// owed. A has been owed for two minutes; B and C take turns recovering and
// failing again, so each start finds a debt that is a moment old, and the
// starts come every 30 s, inside a window. A is paged by the first start.
func TestUnrestorableRestartsCannotStarveADebt(t *testing.T) {
	clk := newPageClock()
	dataDir := testExecBackend(t).DataDir
	a, b, c := groupHost(0), groupHost(1), groupHost(2)
	seedOwed(t, dataDir, a, clk.clock().Add(-2*time.Minute))
	var firstPaged []int
	for i := range 4 {
		fresh, mended := b, c
		if i%2 == 1 {
			fresh, mended = c, b
		}
		_ = os.Remove(unrestorableOwedPath(dataDir, mended))
		seedOwed(t, dataDir, fresh, clk.clock())
		r := newGroupRigAt(t, dataDir, clk)
		r.b.startUnrestorablePaging()
		clk.advance(30 * time.Second)
		r.stopPaging(context.Background())
		if named(r.sent(), []string{a})[a] > 0 {
			firstPaged = append(firstPaged, i+1)
		}
	}
	if len(firstPaged) != 1 || firstPaged[0] != 1 {
		t.Fatalf("A was paged by starts %v of four, want by the first only", firstPaged)
	}
}

// Round 12, Astra P2-5: a reading that cannot list the directory keeps
// what earlier readings learned of each file: one already paged as
// unreadable is not paged again.
func TestUnrestorableListingFailureKeepsFileCounts(t *testing.T) {
	skipAsRoot(t, "permissions do not bind root")
	old := newGroupRig(t)
	path := seedOwed(t, old.b.DataDir, groupHost(0), old.clk.clock())
	dir := filepath.Dir(path)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) // runs first
	r := newGroupRigAt(t, old.b.DataDir, old.clk)
	r.b.startUnrestorablePaging()
	r.clk.advance((unrestorableUnreadableAfter - 1) * unrestorableRetryEvery)
	if n := r.sendCount(); n != 1 {
		t.Fatalf("%d pages after %d failed readings, want the one", n, unrestorableUnreadableAfter)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	r.clk.advance(unrestorableRetryEvery)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r.clk.advance(unrestorableUnreadableAfter * unrestorableRetryEvery)
	if n := r.sendCount(); n != 1 {
		t.Fatalf("the unreadable file was paged %d times across a failed listing, want once", n)
	}
}

// Round 12, Fable P3-4: a reading of the owed directory does not owe again
// a host this process paged inside the hour, even when neither its stamp
// nor the removal of its file could be written.
func TestUnrestorableReloadSkipsAHostPagedThisProcess(t *testing.T) {
	skipAsRoot(t, "permissions do not bind root")
	r := newGroupRig(t)
	h := groupHost(0)
	r.wake(t, h)
	stamp := unrestorableStampPath(r.b.DataDir, h)
	if err := os.MkdirAll(filepath.Join(stamp, "x"), 0o700); err != nil { // the stamp cannot be written
		t.Fatal(err)
	}
	dir := filepath.Dir(unrestorableOwedPath(r.b.DataDir, h))
	if err := os.Chmod(dir, 0o500); err != nil { // nor the owed file removed
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	r.clk.advance(unrestorablePageWindow)
	if n := r.sendCount(); n != 1 {
		t.Fatalf("%d pages, want 1", n)
	}
	r.b.loadOwed()
	r.b.armUnrestorable()
	r.clk.advance(unrestorablePageWindow + unrestorableRetryEvery)
	if n := r.sendCount(); n != 1 {
		t.Fatalf("the reading paged %s again inside its hour: %d pages", h, n)
	}
}
