package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/sns"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/hostbox"
)

// stopsBox is one box's domains passes, five minutes apart.
type stopsBox struct {
	t     *testing.T
	dir   string
	now   time.Time
	stops *domainsStops
	pages []string
	tries []int // the pass each page was tried on
	n     int   // passes so far
	fail  error // what sending a page returns
}

func newStopsBox(t *testing.T) *stopsBox {
	b := &stopsBox{t: t, dir: t.TempDir(), now: time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)}
	b.restart()
	return b
}

func (b *stopsBox) restart() {
	b.stops = newDomainsStops(b.dir, "box-1")
	b.stops.now = func() time.Time { return b.now }
	b.stops.page = func(ctx context.Context, _, subject, body string) error {
		if _, ok := ctx.Deadline(); !ok {
			b.t.Error("a page with no time limit holds up the pass")
		}
		if body, err := os.ReadFile(domainsStopsPath(b.dir)); err == nil && b.stops.path != "" {
			var saved domainsStopsState
			if err := json.Unmarshal(body, &saved); err != nil || saved.InARow != b.stops.state.InARow {
				b.t.Errorf("paging with %s saved, and the count at %d", body, b.stops.state.InARow)
			}
		}
		b.tries = append(b.tries, b.n)
		if b.fail == nil || errors.Is(b.fail, alerting.ErrPartlyDelivered) {
			b.pages = append(b.pages, subject+"\n"+body)
		}
		return b.fail
	}
}

func (b *stopsBox) pass(err error) {
	b.t.Helper()
	b.n++
	if got := b.end(context.Background(), err); got != nil {
		b.t.Fatalf("a counted pass came back as %v", got)
	}
	b.now = b.now.Add(5 * time.Minute)
}

func (b *stopsBox) end(ctx context.Context, err error) error {
	return b.stops.counted(func(context.Context) error { return err })(ctx)
}

func (b *stopsBox) wantPages(n int, after string) {
	b.t.Helper()
	if len(b.pages) != n {
		b.t.Fatalf("%s: %d pages, want %d: %q", after, len(b.pages), n, b.pages)
	}
}

func stopAt(host string) error { return &domains.Stopped{At: host, Why: "disk I/O error"} }

func TestDomainsStopsPageOnTheThirdInARow(t *testing.T) {
	b := newStopsBox(t)
	b.pass(stopAt("a.example.com"))
	b.pass(stopAt("a.example.com"))
	b.wantPages(0, "two stops")
	b.pass(nil)
	b.pass(stopAt("a.example.com"))
	b.pass(stopAt("a.example.com"))
	b.wantPages(0, "a pass that got through starts the count again")
	b.pass(stopAt("a.example.com"))
	b.wantPages(1, "three in a row")
	for _, want := range []string{"box-1", "3 times", "a.example.com", "disk I/O error"} {
		if !strings.Contains(b.pages[0], want) {
			t.Errorf("the page doesn't say %q: %s", want, b.pages[0])
		}
	}
}

// The count is of passes, not of one hostname's stops.
func TestDomainsStopsCountTwoSitesInTurn(t *testing.T) {
	b := newStopsBox(t)
	for _, host := range []string{"a.example.com", "b.example.com", "a.example.com"} {
		b.pass(stopAt(host))
	}
	b.wantPages(1, "two sites in turn")
}

func TestDomainsStopsPageOnceADay(t *testing.T) {
	b := newStopsBox(t)
	for range 2 + 24*12 {
		b.pass(stopAt("a.example.com"))
	}
	b.wantPages(1, "just under a day after the first page")
	b.restart()
	b.wantPages(1, "a restart")
	b.pass(stopAt("a.example.com"))
	b.wantPages(2, "a day after the first page")
	b.pass(nil)
	for range 3 {
		b.pass(stopAt("a.example.com"))
	}
	b.wantPages(3, "a pass got through, then three more stops")
	b.now = b.now.Add(-time.Hour) // the clock was ahead, and has been set right
	b.pass(stopAt("a.example.com"))
	b.wantPages(4, "the last page is in the future")
}

// A box that restarts between any two passes still gets to three.
func TestDomainsStopsOutliveARestart(t *testing.T) {
	b := newStopsBox(t)
	for range 3 {
		b.pass(stopAt("a.example.com"))
		b.restart()
	}
	b.wantPages(1, "three stops with a restart after each")
	b.pass(stopAt("a.example.com"))
	b.wantPages(1, "the restart forgot the page")
	b.now = b.now.Add(24 * time.Hour) // so that only the count holds a page back
	b.pass(nil)
	b.restart()
	b.pass(stopAt("a.example.com"))
	b.wantPages(1, "a restart forgot that a pass got through")
}

// A count that can't be kept must not keep the page back.
func TestDomainsStopsWithoutTheirFile(t *testing.T) {
	stop := stopAt("a.example.com")
	for name, body := range map[string]string{"unreadable": "{", "negative": `{"in_a_row":-1000000000}`, "far too high": `{"in_a_row":9223372036854775807}`} {
		t.Run(name, func(t *testing.T) {
			b := newStopsBox(t)
			b.pass(stop)
			if err := os.WriteFile(domainsStopsPath(b.dir), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			b.restart()
			b.wantPages(0, "no pass yet")
			b.pass(stop)
			b.wantPages(1, "one stop on a damaged count")
			if !strings.Contains(b.pages[0], "3 times") {
				t.Errorf("the page counts from the damage: %s", b.pages[0])
			}
		})
	}
	t.Run("unwritable", func(t *testing.T) {
		b := newStopsBox(t)
		if err := os.WriteFile(filepath.Join(b.dir, "monitor"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		b.restart()
		b.stops.state = domainsStopsState{}
		b.pass(stop)
		b.wantPages(1, "one stop with nowhere to keep the count")
		b.pass(stop)
		b.wantPages(1, "the same process pages once a day")
		b.wantPagesOnceADay(stop)
	})
	t.Run("run by root", func(t *testing.T) {
		uid := agentEuid
		t.Cleanup(func() { agentEuid = uid })
		agentEuid = func() int { return 0 }
		b := newStopsBox(t)
		b.pass(stop)
		b.wantPages(1, "one stop with no count kept")
		if _, err := os.Stat(filepath.Join(b.dir, "monitor")); err == nil {
			t.Fatal("root wrote in the carlos user's monitor directory")
		}
		b.wantPagesOnceADay(stop)
	})
}

// wantPagesOnceADay goes on from a first page, on a box that pages at its first
// stop: a pass that finished in between doesn't bring the next page forward.
func (b *stopsBox) wantPagesOnceADay(stop error) {
	b.t.Helper()
	for range 3 {
		b.pass(nil)
		b.pass(stop)
	}
	b.wantPages(1, "stop, finish, stop, finish")
	b.now = b.now.Add(24 * time.Hour)
	b.pass(nil)
	b.pass(stop)
	b.wantPages(2, "a day later")
}

// A pass that finished while the count couldn't be saved is saved as soon as it
// can be, by the next pass that finishes or stops.
func TestDomainsStopsSaveTheirResetLater(t *testing.T) {
	stop := stopAt("a.example.com")
	for name, c := range map[string]struct {
		broken func(b *stopsBox) // while nothing can be saved, after a pass that finished
		next   error             // the first pass once it can be
		stops  int               // of them after that until the next page
	}{
		"the next pass finishes":            {func(*stopsBox) {}, nil, 3},
		"two finish, and the next one too":  {func(b *stopsBox) { b.pass(nil) }, nil, 3},
		"the next pass stops":               {func(*stopsBox) {}, stop, 2},
		"one stops, then the next finishes": {func(b *stopsBox) { b.pass(stop) }, nil, 3},
	} {
		t.Run(name, func(t *testing.T) {
			b := newStopsBox(t)
			for range 3 {
				b.pass(stop)
			}
			b.wantPages(1, "three in a row")
			path := b.stops.path
			b.stops.path = ""
			b.pass(nil)
			c.broken(b)
			b.wantPages(1, "nothing can be saved, and the day isn't over")
			b.stops.path = path
			b.pass(c.next)
			for n := range c.stops {
				b.restart() // which reads only what was saved
				b.wantPages(1, "too few stops of the new problem")
				if n > 0 || c.next != nil {
					if b.stops.state.InARow == 0 {
						t.Fatal("the new count wasn't saved")
					}
				} else if b.stops.state != (domainsStopsState{}) {
					t.Fatalf("a restart reads %+v from before the pass that finished", b.stops.state)
				}
				b.pass(stop)
			}
			b.wantPages(2, "three stops of a new problem, the same day")
		})
	}
	t.Run("a saved reset isn't written again", func(t *testing.T) {
		b := newStopsBox(t)
		b.pass(stop)
		b.pass(nil)
		if err := os.Remove(domainsStopsPath(b.dir)); err != nil {
			t.Fatal(err)
		}
		b.pass(nil)
		if _, err := os.Stat(domainsStopsPath(b.dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a pass with nothing new to say wrote the count: %v", err)
		}
	})
	// unsaved is a box that has paged, and then had a pass finish that it
	// couldn't save. It returns what makes saving work again.
	unsaved := func(t *testing.T) (*stopsBox, func()) {
		b := newStopsBox(t)
		for range 3 {
			b.pass(stop)
		}
		path := b.stops.path
		b.stops.path = ""
		b.pass(nil)
		return b, func() { b.stops.path = path }
	}
	t.Run("a page the day held back isn't owed", func(t *testing.T) {
		b, saves := unsaved(t)
		b.pass(stop)
		saves()
		b.pass(stop)
		b.wantPages(1, "two stops of the new problem")
		b.pass(stop)
		b.wantPages(2, "three stops of the new problem")
	})
	t.Run("a page that failed is owed", func(t *testing.T) {
		b, saves := unsaved(t)
		b.now = b.now.Add(24 * time.Hour)
		b.fail = errors.New("no route to host")
		b.pass(stop)
		b.fail = nil
		saves()
		b.pass(stop)
		b.wantPages(2, "the stop after a page that failed")
	})
	t.Run("a page of the new problem still counts", func(t *testing.T) {
		b, saves := unsaved(t)
		b.now = b.now.Add(24 * time.Hour)
		b.pass(stop)
		b.wantPages(2, "a day later, one stop that can't be saved")
		saves()
		for range 4 {
			b.pass(stop)
			b.restart()
		}
		b.wantPages(2, "the same problem, the same day")
	})
}

// A page that can't be sent is tried again after the next pass, and the result
// of the pass is the same.
func TestDomainsStopsTryAFailedPageAgain(t *testing.T) {
	b := newStopsBox(t)
	b.fail = errors.New("no route to host")
	for range 4 {
		b.pass(stopAt("a.example.com"))
	}
	b.fail = nil
	b.wantPages(0, "nothing could be sent")
	b.pass(stopAt("a.example.com"))
	b.pass(stopAt("a.example.com"))
	b.wantPages(1, "the first one that could be sent")
	if !slices.Equal(b.tries, []int{3, 4, 5}) {
		t.Errorf("tried on passes %v, want 3, 4 and 5", b.tries)
	}
}

// The first stop pages because its count can't be saved, and that page fails. By
// the second one the count can be saved, but nobody has been told yet.
func TestDomainsStopsStillOweAFailedPage(t *testing.T) {
	b := newStopsBox(t)
	b.fail = errors.New("no route to host")
	block := filepath.Join(b.dir, "monitor")
	if err := os.WriteFile(block, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b.pass(stopAt("a.example.com"))
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	b.fail = nil
	b.pass(stopAt("a.example.com"))
	b.pass(stopAt("a.example.com"))
	b.wantPages(1, "the second stop")
	if !slices.Equal(b.tries, []int{1, 2}) {
		t.Errorf("tried on passes %v, want 1 and 2", b.tries)
	}
	b.pass(nil)
	b.pass(stopAt("a.example.com"))
	b.wantPages(1, "one stop after a pass that finished")
}

// topic is an SNS topic that takes a page or refuses it.
type topic struct {
	err  error
	sent int
}

func (p *topic) Publish(context.Context, *sns.PublishInput, ...func(*sns.Options)) (*sns.PublishOutput, error) {
	if p.err == nil {
		p.sent++
	}
	return &sns.PublishOutput{}, p.err
}

// Through the platform's own sinks: one that takes the page is enough, and with
// none at all nothing counts as sent.
func TestDomainsStopsOnTheAgentsSinks(t *testing.T) {
	t.Cleanup(func() { alerting.Arm(nil) })
	posted := 0
	var hookErr error
	top := &topic{}
	arm := func() {
		alerting.Arm(&alerting.Sinks{WebhookURL: "https://hooks.example.com/x", TopicARN: "arn:aws:sns:eu-west-1:1:t", Pub: top,
			Post: func(string, []byte) error {
				if hookErr == nil {
					posted++
				}
				return hookErr
			}})
	}
	day := func(b *stopsBox) {
		b.stops.page = newDomainsStops(b.dir, "box-1").page
		for range 200 {
			b.pass(stopAt("a.example.com"))
		}
	}
	for _, c := range []struct {
		name            string
		hook, topic     error
		posted, topical int
	}{
		{"both work", nil, nil, 1, 1},
		{"the topic refuses", nil, errors.New("AccessDenied"), 1, 0},
		{"the webhook is down", errors.New("502"), nil, 0, 1},
	} {
		posted, top.sent, hookErr, top.err = 0, 0, c.hook, c.topic
		arm()
		day(newStopsBox(t))
		if posted != c.posted || top.sent != c.topical {
			t.Errorf("%s: %d on the webhook and %d on the topic in most of a day, want %d and %d", c.name, posted, top.sent, c.posted, c.topical)
		}
	}
	posted, top.sent, hookErr, top.err = 0, 0, nil, nil
	alerting.Arm(nil)
	b := newStopsBox(t)
	day(b)
	if !b.stops.state.Paged.IsZero() {
		t.Error("with no sink, a page was recorded as sent")
	}
	arm()
	b.restart()
	b.stops.page = newDomainsStops(b.dir, "box-1").page
	b.pass(stopAt("a.example.com"))
	if posted != 1 {
		t.Errorf("the first stop with a sink sent %d pages, want 1", posted)
	}
	day(b)
	if posted != 1 {
		t.Errorf("a sink was added, and most of a day sent %d pages, want 1", posted)
	}
}

func TestDomainsStopsLeaveOtherEndsAlone(t *testing.T) {
	b := newStopsBox(t)
	b.pass(stopAt("a.example.com"))
	b.pass(stopAt("a.example.com"))
	listing := errors.New("domains: list bucket: timeout")
	if got := b.end(context.Background(), listing); !errors.Is(got, listing) {
		t.Fatalf("the housekeeper got %v, want the listing's own error", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, err := range []error{stopAt("a.example.com"), nil} {
		if err := b.end(ctx, err); err != nil {
			t.Fatal(err)
		}
	}
	b.wantPages(0, "a failed listing and two cancelled passes")
	b.pass(stopAt("a.example.com"))
	b.wantPages(1, "none of them started the count again")
}

func TestDomainsStopsFileInClaimCensus(t *testing.T) {
	b := newStopsBox(t)
	b.pass(stopAt("a.example.com"))
	roots := map[string]string{"data": b.dir, "opt": t.TempDir(), "units": t.TempDir()}
	shared := map[string][]string{"data": claimDataCensus(b.dir)}
	if err := hostbox.CheckMigrationRoots(t.Context(), roots, shared, nil); err != nil {
		t.Fatalf("census over the count: %v", err)
	}
	shared["data"] = slices.DeleteFunc(slices.Clone(shared["data"]), func(e string) bool {
		return e == hostbox.CensusFile("monitor/DOMAINS_PASS.json")
	})
	if err := hostbox.CheckMigrationRoots(t.Context(), roots, shared, nil); !errors.Is(err, hostbox.ErrTypedInventory) {
		t.Fatalf("census without its entry: %v", err)
	}
}

// One duty, over and over, as domainsLoop has it.
func TestDomainsDutyCountsItsStops(t *testing.T) {
	quietLog(t)
	b := newStopsBox(t)
	var next error
	duty := domainsDuty(b.stops.counted(func(context.Context) error { return next }))
	run := func(err error) {
		t.Helper()
		next = err
		if err := duty.run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, host := range []string{"a.example.com", "b.example.com"} {
		run(stopAt(host))
	}
	b.wantPages(0, "two stops")
	run(stopAt("c.example.com"))
	b.wantPages(1, "three stops")

	// domainsLoop itself isn't callable from a test, so its half is syntactic
	// (like TestAgentActivatorForwards): one count, made before the loop, around
	// the one pass.
	src, err := os.ReadFile("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\n\tstops := newDomainsStops(dataDir(), ",
		"\n\tduty := domainsDuty(stops.counted(func(ctx context.Context) error {\n\t\treturn domains.Reconcile(ctx, store, reg, cfg)\n\t}))\n",
	} {
		if n := strings.Count(string(src), want); n != 1 {
			t.Errorf("agent.go has %d of %q, want one", n, want)
		}
	}
	if n := strings.Count(string(src), "domains.Reconcile("); n != 1 {
		t.Errorf("agent.go runs the domains pass in %d places, want one", n)
	}
}
