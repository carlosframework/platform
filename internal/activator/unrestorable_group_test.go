package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// pageClock is a fake clock whose timers are the page windows' and
// retries': after captures each callback, and advance moves the clock and
// runs every callback that falls due on the way, in order, as the real
// timers would. Nothing in these tests calls a flush by hand.
type pageClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*pageTimer
}

type pageTimer struct {
	at             time.Time
	f              func()
	stopped, fired bool
}

func newPageClock() *pageClock {
	return &pageClock{now: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)}
}

func (c *pageClock) clock() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *pageClock) after(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &pageTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		live := !t.stopped && !t.fired
		t.stopped = true
		return live
	}
}

// advance moves the clock by d, firing each live timer due by then.
func (c *pageClock) advance(d time.Duration) {
	c.mu.Lock()
	target := c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		var next *pageTimer
		for _, t := range c.timers {
			if !t.stopped && !t.fired && !t.at.After(target) && (next == nil || t.at.Before(next.at)) {
				next = t
			}
		}
		if next == nil {
			c.now = target
			c.mu.Unlock()
			return
		}
		next.fired = true
		if next.at.After(c.now) {
			c.now = next.at
		}
		c.mu.Unlock()
		next.f()
	}
}

// live is how many timers are still set.
func (c *pageClock) live() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if !t.stopped && !t.fired {
			n++
		}
	}
	return n
}

// groupRig is a backend whose restores all find an unrestorable replica,
// on a pageClock, recording every page it sends. answer, when set, is the
// pager's answer (nil delivers); during runs inside each send.
type groupRig struct {
	b      *ExecBackend
	clk    *pageClock
	mu     sync.Mutex
	pages  []recordedPage
	sends  int
	answer error
	during func()
}

func newGroupRig(t *testing.T) *groupRig {
	return newGroupRigAt(t, testExecBackend(t).DataDir, newPageClock())
}

// newGroupRigAt is a rig on dataDir: a second one on the same directory
// is the agent after a restart.
func newGroupRigAt(t *testing.T, dataDir string, clk *pageClock) *groupRig {
	r := &groupRig{b: testExecBackend(t), clk: clk}
	r.b.DataDir = dataDir
	r.b.Page = func(context.Context, string, string, string) error {
		t.Error("the unrestorable page went to Page, not PageDelivered")
		return nil
	}
	r.b.PageDelivered = func(_ context.Context, level, subject, body string) error {
		r.mu.Lock()
		r.sends++
		during, answer := r.during, r.answer
		r.mu.Unlock()
		if during != nil {
			during()
		}
		if answer != nil && !errors.Is(answer, alerting.ErrPartlyDelivered) {
			return answer
		}
		r.mu.Lock()
		r.pages = append(r.pages, recordedPage{level, subject, body})
		r.mu.Unlock()
		return answer
	}
	r.b.unrestorable = unrestorableState{now: clk.clock, after: clk.after}
	swapRestoreReplica(t, func(context.Context, string, string, string, string) (bool, error) {
		return false, fmt.Errorf("restore: %w", lease.ErrChainGap)
	})
	return r
}

func (r *groupRig) set(answer error, during func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer, r.during = answer, during
}

func groupHost(i int) string { return fmt.Sprintf("shop%d.example.com", i) }

func groupRoute(t *testing.T, host string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Socket: filepath.Join(t.TempDir(), "i.sock")}
}

// wake refuses host's wake and checks it stayed stopped: no database at
// its path, whatever the pager did.
func (r *groupRig) wake(t *testing.T, host string) {
	t.Helper()
	rt := groupRoute(t, host)
	if fresh, err := r.b.Restore(context.Background(), rt); fresh || !errors.Is(err, lease.ErrNoRestorableBackup) {
		t.Fatalf("%s: fresh=%v err=%v, want the refusal", host, fresh, err)
	}
	if _, err := os.Stat(r.b.pathsFor(rt).dbPath); !os.IsNotExist(err) {
		t.Fatalf("%s: the refused wake left a database (stat: %v)", host, err)
	}
}

func (r *groupRig) sent() []recordedPage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedPage(nil), r.pages...)
}

func (r *groupRig) sendCount() int { r.mu.Lock(); defer r.mu.Unlock(); return r.sends }

// hostLines is each line of a page naming one of hosts, by host: the
// single-host body is one line, a grouped body one line per host.
func hostLines(p recordedPage, hosts []string) map[string]int {
	n := map[string]int{}
	for _, line := range strings.Split(p.body, "\n") {
		for _, h := range hosts {
			if strings.HasPrefix(line, h+":") || strings.HasPrefix(line, h+" ") {
				n[h]++
			}
		}
	}
	return n
}

// named is how many lines name each host across pages.
func named(pages []recordedPage, hosts []string) map[string]int {
	n := map[string]int{}
	for _, p := range pages {
		for h, c := range hostLines(p, hosts) {
			n[h] += c
		}
	}
	return n
}

func onDisk(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func stampTime(t *testing.T, dataDir, host string) time.Time {
	t.Helper()
	st, ok := readUnrestorableStamp(host, unrestorableStampPath(dataDir, host))
	if !ok {
		t.Fatalf("%s has no stamp", host)
	}
	return st.at
}

// stopPaging stops r's pages as Shutdown does, with no wakes to join, and
// joins the stop's worker (round 11, Astra P2-5), so nothing it does lands
// after the test has looked.
func (r *groupRig) stopPaging(ctx context.Context) {
	st := r.b.stopUnrestorablePaging(ctx)
	st.end()
	<-st.done
}

// Five hosts refused inside one window page once, in one page with one
// line each; nothing is sent before the window closes (Paul's condition
// for #2053). A sixth host refused later pages on its own; the five,
// still refused, are not repeated.
func TestUnrestorableHostsInOneWindowPageOnce(t *testing.T) {
	r := newGroupRig(t)
	var hosts []string
	for i := range 5 {
		hosts = append(hosts, groupHost(i))
		r.wake(t, groupHost(i))
		r.wake(t, groupHost(i)) // a second wake of the same host adds nothing
		r.clk.advance(5 * time.Second)
	}
	r.clk.advance(unrestorablePageWindow - 26*time.Second)
	if got := r.sendCount(); got != 0 {
		t.Fatalf("sent %d pages before the window closed", got)
	}
	r.clk.advance(2 * time.Second)
	pages := r.sent()
	if len(pages) != 1 {
		t.Fatalf("paged %d times for five hosts in one window, want 1: %+v", len(pages), pages)
	}
	for _, h := range hosts {
		if n := named(pages, hosts)[h]; n != 1 {
			t.Fatalf("%s has %d lines, want 1: %q", h, n, pages[0].body)
		}
		if !onDisk(t, unrestorableStampPath(r.b.DataDir, h)) || onDisk(t, unrestorableOwedPath(r.b.DataDir, h)) {
			t.Fatalf("%s: want a stamp and no owed file after the delivered page", h)
		}
	}

	r.clk.advance(10 * time.Minute)
	for _, h := range hosts {
		r.wake(t, h)
	}
	sixth := groupHost(5)
	r.wake(t, sixth)
	r.clk.advance(unrestorablePageWindow)
	pages = r.sent()
	if len(pages) != 2 || hostLines(pages[1], []string{sixth})[sixth] != 1 {
		t.Fatalf("pages %+v, want a second naming %s", pages, sixth)
	}
	if n := hostLines(pages[1], hosts); len(n) != 0 {
		t.Fatalf("the second page re-names hosts already paged: %v", n)
	}
	if r.clk.live() != 0 {
		t.Fatalf("%d timers left with nothing owed", r.clk.live())
	}
}

// The approved words, pinned as literals: one host gets the single-host
// page, two or more the grouped one.
func TestUnrestorablePageWordsArePinned(t *testing.T) {
	r := newGroupRig(t)
	r.wake(t, groupHost(0))
	r.clk.advance(unrestorablePageWindow)
	want := recordedPage{alerting.LevelIncident,
		"shop0.example.com stays stopped: its backup cannot be restored",
		"shop0.example.com was not started, because the backup at s3://test-bucket/shop0.example.com/ cannot be restored: it has a gap between its files. It stays stopped until that copy is repaired or the instance is restored from another one."}
	if p := r.sent(); len(p) != 1 || p[0] != want {
		t.Fatalf("pages %+v, want exactly %+v", p, want)
	}

	r.wake(t, groupHost(1))
	r.wake(t, groupHost(2))
	r.clk.advance(unrestorablePageWindow)
	want = recordedPage{alerting.LevelIncident,
		"2 instances stay stopped: their backups cannot be restored",
		"These instances were not started, because their backups cannot be restored. Each stays stopped until its copy is repaired or it is restored from another one.\n\n" +
			"shop1.example.com: the backup at s3://test-bucket/shop1.example.com/ cannot be restored: it has a gap between its files.\n" +
			"shop2.example.com: the backup at s3://test-bucket/shop2.example.com/ cannot be restored: it has a gap between its files."}
	if p := r.sent(); len(p) != 2 || p[1] != want {
		t.Fatalf("pages %+v, want the second exactly %+v", p, want)
	}
}

// Each refusal of a backup has a reason of its own, whatever wrapped it.
func TestUnrestorableReasonsAreTheirOwn(t *testing.T) {
	seen := map[string]error{}
	for want, err := range map[string]error{
		"short-file": lease.ErrShortBackupFile, "mixed-formats": lease.ErrMixedBackupFormats, "chain-gap": lease.ErrChainGap,
		"trial-failed": lease.ErrTrialRestoreFailed, "trial-damaged": lease.ErrRestoredCopyDamaged, "staged-no-backup": errStagedNoBackup,
		"no-chain-start": lease.ErrNoChainStart, "hidden-files": &lease.HiddenError{}, "not-a-backup-file": lease.ErrNotABackupFile,
	} {
		err = fmt.Errorf("restore: %w", &unusableCopy{where: "s3://b/x/", err: err})
		if !errors.Is(err, lease.ErrNoRestorableBackup) {
			t.Errorf("%s is no refusal", want)
		}
		if got := unrestorableReasonCode(err); got != want {
			t.Errorf("%v: reason %q, want %q", err, got, want)
		}
		words := unrestorableReason(err)
		if words == "" || seen[words] != nil {
			t.Errorf("%s has the words %q", want, words)
		}
		seen[words] = err
	}
}

// A window larger than one page holds is split into pages of at most
// unrestorablePageMaxHosts lines, and every host has exactly one line.
func TestUnrestorableLargeWindowNamesEveryHostOnce(t *testing.T) {
	r := newGroupRig(t)
	var hosts []string
	n := 2*unrestorablePageMaxHosts + 7
	for i := range n {
		hosts = append(hosts, groupHost(i))
		r.wake(t, groupHost(i))
	}
	r.clk.advance(unrestorablePageWindow)
	pages := r.sent()
	if len(pages) != 3 {
		t.Fatalf("%d hosts sent %d pages, want 3", n, len(pages))
	}
	for i, p := range pages {
		lines := 0
		for _, c := range hostLines(p, hosts) {
			lines += c
		}
		if lines > unrestorablePageMaxHosts {
			t.Fatalf("page %d has %d host lines, want at most %d", i, lines, unrestorablePageMaxHosts)
		}
	}
	got := named(pages, hosts)
	for _, h := range hosts {
		if got[h] != 1 {
			t.Fatalf("%s has %d lines across the pages, want 1", h, got[h])
		}
	}
}

// Round 8, P1-1: a host owed a page survives an agent restart, before its
// window closes and during its retry, and is paged once by the new agent
// with no wake.
func TestUnrestorableOwedPageSurvivesARestart(t *testing.T) {
	for _, during := range []string{"window", "retry"} {
		t.Run(during, func(t *testing.T) {
			old := newGroupRig(t)
			h := groupHost(0)
			old.wake(t, h)
			if during == "retry" {
				old.set(errors.New("sink down"), nil)
				old.clk.advance(unrestorablePageWindow)
				if old.sendCount() != 1 {
					t.Fatalf("sent %d, want the failed first send", old.sendCount())
				}
			}
			if !onDisk(t, unrestorableOwedPath(old.b.DataDir, h)) {
				t.Fatalf("no owed file for %s before the restart", h)
			}
			// The agent stops dead: its timers never fire again.
			r := newGroupRigAt(t, old.b.DataDir, newPageClock())
			r.b.startUnrestorablePaging()
			r.clk.advance(unrestorablePageWindow)
			pages := r.sent()
			if len(pages) != 1 || named(pages, []string{h})[h] != 1 {
				t.Fatalf("after the restart: pages %+v, want one naming %s", pages, h)
			}
			if onDisk(t, unrestorableOwedPath(r.b.DataDir, h)) {
				t.Fatalf("the owed file outlived the delivered page")
			}
			r.clk.advance(2 * time.Hour)
			if got := len(r.sent()); got != 1 {
				t.Fatalf("paged %d times, want once", got)
			}
		})
	}
}

// Round 8, P1-2: the hour starts when the page is delivered. Refused at
// 10:00, the sink down until 10:56: the page goes at 10:56, and a wake at
// 11:01 does not page again.
func TestUnrestorableHourStartsAtDelivery(t *testing.T) {
	r := newGroupRig(t)
	h := groupHost(0)
	r.set(errors.New("sink down"), nil)
	r.wake(t, h)
	r.clk.advance(51 * time.Minute) // sends at 10:01, 10:06 … 10:51 all fail
	if len(r.sent()) != 0 || r.sendCount() != 11 {
		t.Fatalf("sends %d, delivered %d; want 11 failed sends by 10:51", r.sendCount(), len(r.sent()))
	}
	r.set(nil, nil)
	r.clk.advance(5 * time.Minute) // 10:56
	if len(r.sent()) != 1 {
		t.Fatalf("delivered %d pages by 10:56, want 1", len(r.sent()))
	}
	if at, want := stampTime(t, r.b.DataDir, h), r.clk.clock(); !at.Equal(want) {
		t.Fatalf("stamp %v, want the delivery time %v", at, want)
	}
	r.clk.advance(5 * time.Minute) // 11:01
	r.wake(t, h)
	r.clk.advance(unrestorablePageWindow)
	if got := len(r.sent()); got != 1 {
		t.Fatalf("paged %d times, want no second page inside the hour from delivery", got)
	}
}

// Round 8, P1-3: with no sink configured the host stays owed (no stamp,
// no hour) and is retried, so a sink that appears later delivers it with
// no wake.
func TestUnrestorableNoSinkKeepsTheHostOwed(t *testing.T) {
	r := newGroupRig(t)
	h := groupHost(0)
	r.set(alerting.ErrNoSink, nil)
	r.wake(t, h)
	r.clk.advance(unrestorablePageWindow)
	if r.sendCount() != 1 || onDisk(t, unrestorableStampPath(r.b.DataDir, h)) || !onDisk(t, unrestorableOwedPath(r.b.DataDir, h)) {
		t.Fatalf("after a send with no sink: sends %d, want 1, no stamp and the owed file kept", r.sendCount())
	}
	r.set(nil, nil)
	r.clk.advance(unrestorableRetryEvery)
	if p := r.sent(); len(p) != 1 || named(p, []string{h})[h] != 1 {
		t.Fatalf("pages %+v, want one naming %s once a sink appeared", p, h)
	}
}

// Round 8, P2-5 and Fable P3-3: a host refused while another's page is in
// flight waits for its own window, not the failed page's retry; the
// failed host retries after unrestorableRetryEvery, not when the
// unrelated window closes; and a wake of the in-flight host adds nothing.
func TestUnrestorableArrivalDuringABlockedFlush(t *testing.T) {
	r := newGroupRig(t)
	a, b := groupHost(0), groupHost(1)
	r.wake(t, a)
	started, release := make(chan struct{}), make(chan struct{})
	r.set(errors.New("sink down"), func() {
		close(started)
		<-release
	})
	done := make(chan struct{})
	goTracked(func() { defer close(done); r.clk.advance(unrestorablePageWindow) })
	<-started
	r.wake(t, a) // in flight: no second claim
	r.wake(t, b)
	r.set(errors.New("sink down"), nil)
	close(release)
	<-done
	r.set(nil, nil)
	r.clk.advance(unrestorablePageWindow)
	pages := r.sent()
	if len(pages) != 1 || named(pages, []string{a, b})[b] != 1 || named(pages, []string{a})[a] != 0 {
		t.Fatalf("pages %+v at b's window, want one naming %s only", pages, b)
	}
	r.clk.advance(unrestorableRetryEvery - unrestorablePageWindow)
	pages = r.sent()
	if len(pages) != 2 || named(pages[1:], []string{a})[a] != 1 {
		t.Fatalf("pages %+v at a's retry, want a second naming %s", pages, a)
	}
	if got := named(pages, []string{a, b}); got[a] != 1 || got[b] != 1 {
		t.Fatalf("lines %v, want each host once", got)
	}
}

// Round 8, P2-4: a host repaired while an earlier page of the same flush
// is being sent is left out of the later one; an emptied page is not
// sent.
func TestUnrestorableRepairBetweenPages(t *testing.T) {
	r := newGroupRig(t)
	var hosts []string
	for i := range unrestorablePageMaxHosts + 1 {
		hosts = append(hosts, groupHost(i))
		r.wake(t, groupHost(i))
	}
	sort.Strings(hosts)
	last := hosts[len(hosts)-1]
	var once sync.Once
	r.set(nil, func() { once.Do(func() { r.b.clearUnrestorable(last) }) })
	r.clk.advance(unrestorablePageWindow)
	pages := r.sent()
	if r.sendCount() != 1 || len(pages) != 1 || named(pages, []string{last})[last] != 0 {
		t.Fatalf("sends %d, pages %+v; want one page, not naming the repaired %s", r.sendCount(), len(pages), last)
	}
	if onDisk(t, unrestorableOwedPath(r.b.DataDir, last)) {
		t.Fatalf("the repaired host's owed file is left")
	}
}

// A page no sink accepted is retried on its own timer, without another
// wake; its hosts stay stopped and owed, unstamped, and a host refused
// before the retry is due waits for its own window.
func TestUnrestorableFailedGroupPageIsRetried(t *testing.T) {
	r := newGroupRig(t)
	hosts := []string{groupHost(0), groupHost(1), groupHost(2)}
	for _, h := range hosts {
		r.wake(t, h)
	}
	r.set(errors.New("sink down"), nil)
	r.clk.advance(unrestorablePageWindow)
	for _, h := range hosts {
		r.wake(t, h)
		if onDisk(t, unrestorableStampPath(r.b.DataDir, h)) || !onDisk(t, unrestorableOwedPath(r.b.DataDir, h)) {
			t.Fatalf("%s: want it owed and unstamped after a page nobody got", h)
		}
	}
	r.set(nil, nil)
	r.clk.advance(unrestorableRetryEvery)
	pages := r.sent()
	if len(pages) != 1 || len(named(pages, hosts)) != 3 {
		t.Fatalf("retry sent %+v, want one page naming all three", pages)
	}
	for _, h := range hosts {
		if !onDisk(t, unrestorableStampPath(r.b.DataDir, h)) {
			t.Fatalf("%s unstamped after the retry was delivered", h)
		}
	}
}

// A host whose restore succeeds before its window closes leaves it and
// its owed file: a repaired instance is not paged about.
func TestUnrestorableRepairBeforeTheWindowClosesLeavesIt(t *testing.T) {
	r := newGroupRig(t)
	r.wake(t, groupHost(0))
	r.wake(t, groupHost(1))
	r.b.clearUnrestorable(groupHost(1))
	if onDisk(t, unrestorableOwedPath(r.b.DataDir, groupHost(1))) {
		t.Fatal("a repaired host's owed file is left")
	}
	r.clk.advance(unrestorablePageWindow)
	pages := r.sent()
	if len(pages) != 1 || named(pages, []string{groupHost(1)})[groupHost(1)] != 0 {
		t.Fatalf("pages %+v, want one naming %s only", pages, groupHost(0))
	}
}

// blockOwed makes host's owed file impossible to write: a directory, with
// a file in it, where the file goes. It returns what lets it be written.
func blockOwed(t *testing.T, dataDir, host string) (unblock func()) {
	t.Helper()
	path := unrestorableOwedPath(dataDir, host)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
}

// Round 12 (Paul's go): a stop sends nothing. A debt a file records is
// paged at the next start; one no file could record gets an ALERT line
// naming the host. The stop stops every timer and sets no new one, even
// for a host refused after it.
func TestUnrestorableStopSendsNothing(t *testing.T) {
	t.Run("recorded", func(t *testing.T) {
		r := newGroupRig(t)
		h := groupHost(0)
		r.wake(t, h)
		r.stopPaging(context.Background())
		r.wake(t, groupHost(1))
		r.clk.advance(3 * time.Hour)
		if n := r.sendCount(); n != 0 || r.clk.live() != 0 {
			t.Fatalf("stop: sends %d, live timers %d; want nothing sent and no timer", n, r.clk.live())
		}
		next := newGroupRigAt(t, r.b.DataDir, r.clk)
		next.b.startUnrestorablePaging()
		next.clk.advance(unrestorablePageWindow)
		if p := next.sent(); len(p) != 1 || named(p, []string{h})[h] != 1 {
			t.Fatalf("the next start sent %+v, want one page naming %s", p, h)
		}
	})
	t.Run("unrecorded", func(t *testing.T) {
		r := newGroupRig(t)
		h := groupHost(0)
		blockOwed(t, r.b.DataDir, h)
		r.wake(t, h)
		logs := captureLog(t)
		r.stopPaging(context.Background())
		if n := r.sendCount(); n != 0 {
			t.Fatalf("the stop sent %d pages", n)
		}
		if !strings.Contains(logs.String(), "ALERT: stopping: "+h+" is owed an unrestorable-backup page that no file could record; its page may not be sent") {
			t.Fatalf("no ALERT names %s: %s", h, logs.String())
		}
	})
	// Round 13, Astra P2-3: a send in flight that outlasts the stop's time
	// does not hold back the ALERT: it is logged once, before end returns,
	// with a line saying the stop gave up on the send.
	t.Run("unrecorded, with a send in flight", func(t *testing.T) {
		r := newGroupRig(t)
		h := groupHost(0)
		blockOwed(t, r.b.DataDir, h)
		r.wake(t, h)
		s := &r.b.unrestorable
		s.lifetime()
		s.slot <- struct{}{}
		logs := captureLog(t)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		st := r.b.stopUnrestorablePaging(ctx)
		st.end()
		alert := "ALERT: stopping: " + h + " is owed an unrestorable-backup page that no file could record"
		out := logs.String()
		if n := strings.Count(out, alert); n != 1 || !strings.Contains(out, "time ran out while an unrestorable page was in flight") {
			t.Fatalf("as end returned: %d ALERT lines for %s, want 1, and the line for the send it gave up on: %s", n, h, out)
		}
		<-s.slot
		<-st.done
		if n := strings.Count(logs.String(), alert); n != 1 {
			t.Fatalf("%d ALERT lines for %s once the send ended, want 1", n, h)
		}
	})
}

// Round 11, Astra P2-2: a send whose context ended after its first check,
// while it waited for the pages' state, sends nothing.
func TestUnrestorableNoSendAfterCancellation(t *testing.T) {
	r := newGroupRig(t)
	r.wake(t, groupHost(0))
	hosts := r.b.unrestorable.owedHosts(func(*owedHost, time.Time) bool { return true })
	if len(hosts) != 1 {
		t.Fatalf("owed %+v, want one host", hosts)
	}
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &firstCheckCtx{Context: parent, checked: make(chan struct{})}
	r.b.unrestorable.mu.Lock()
	done := make(chan struct{})
	goTracked(func() { defer close(done); r.b.sendPages(ctx, hosts) })
	<-ctx.checked // past its first check, with the context live
	cancel()
	r.b.unrestorable.mu.Unlock()
	<-done
	if n := r.sendCount(); n != 0 {
		t.Fatalf("sent %d pages after the context ended", n)
	}
}

// firstCheckCtx says when its Err is first asked.
type firstCheckCtx struct {
	context.Context
	once    sync.Once
	checked chan struct{}
}

func (c *firstCheckCtx) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.checked) })
	return err
}

// pagingBackend is the fake backend with the paging lifetime hooks, to
// see that the Service drives them.
type pagingBackend struct {
	*fakeBackend
	mu              sync.Mutex
	started, stops  int
	stopHadDeadline bool
	stop            chan *unrestorableStop
}

func (p *pagingBackend) startUnrestorablePaging() { p.mu.Lock(); p.started++; p.mu.Unlock() }

func (p *pagingBackend) stopUnrestorablePaging(ctx context.Context) *unrestorableStop {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stops++
	_, p.stopHadDeadline = ctx.Deadline()
	st := &unrestorableStop{ctx: ctx, wakes: make(chan struct{}), reported: make(chan struct{}), done: make(chan struct{})}
	close(st.reported)
	close(st.done)
	p.stop <- st
	return st
}

// The Service starts the pages' lifetime with its own and ends it in
// Shutdown, under Shutdown's budget, and tells the stop its wakes have
// joined once a wake outstanding at Shutdown has resolved (round 13) and
// while a child's stop still holds Shutdown (round 12, Astra P2-7): not
// before, and not only as Shutdown returns.
func TestServiceDrivesThePagingLifetime(t *testing.T) {
	b := &pagingBackend{fakeBackend: &fakeBackend{}, stop: make(chan *unrestorableStop, 1)}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, b, reg)
	a.Start()
	release, err := a.beginRequest(context.Background(), testRoute("one.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	release()
	gate := make(chan struct{})
	b.lastProc().setStopGate(gate)
	starting := make(chan struct{})
	b.fakeBackend.mu.Lock()
	b.startGate = starting
	b.fakeBackend.mu.Unlock()
	waked := make(chan struct{})
	goTracked(func() {
		defer close(waked)
		if release, err := a.beginRequest(context.Background(), testRoute("two.example.com")); err == nil {
			release()
		}
	})
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for starts := 0; starts < 2; <-poll.C { // the second wake is in its start
		b.fakeBackend.mu.Lock()
		starts = b.starts
		b.fakeBackend.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	shut := make(chan struct{})
	goTracked(func() { defer close(shut); a.Shutdown(ctx) })
	st := <-b.stop
	select {
	case <-st.wakes:
		close(starting)
		close(gate)
		<-shut
		t.Fatal("the pages' stop heard the wakes had joined while one was still outstanding")
	case <-time.After(300 * time.Millisecond):
	}
	close(starting)
	<-waked
	select {
	case <-st.wakes:
	case <-time.After(5 * time.Second):
		close(gate)
		<-shut
		t.Fatal("the pages' stop heard nothing of the wakes while a child's stop held Shutdown")
	}
	close(gate)
	<-shut
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.started != 1 || b.stops != 1 || !b.stopHadDeadline {
		t.Fatalf("started %d, stopped %d (deadline %v); want each once, the stop under Shutdown's budget", b.started, b.stops, b.stopHadDeadline)
	}
}
