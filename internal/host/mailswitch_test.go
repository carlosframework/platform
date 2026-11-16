package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

// switchStore is a release.Store holding sender records by key, counting
// reads, with an injectable failure.
type switchStore struct {
	release.Store
	mu    sync.Mutex
	objs  map[string]string
	etags map[string]string
	fail  error
	reads int
	// gate, when set, holds every Get after its read until it is closed,
	// and entered is told once the read is done.
	gate    chan struct{}
	entered chan struct{}
}

func (s *switchStore) Get(_ context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.reads++
	if s.fail != nil {
		s.mu.Unlock()
		return nil, "", s.fail
	}
	b, ok := s.objs[key]
	etag, gate, entered := s.etags[key], s.gate, s.entered
	s.mu.Unlock()
	if gate != nil {
		entered <- struct{}{}
		<-gate
	}
	if !ok {
		return nil, "", fmt.Errorf("%s: %w", key, os.ErrNotExist)
	}
	return []byte(b), etag, nil
}

func (s *switchStore) set(acct, app string, on bool, etag string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := mailwire.SenderKey(acct, app, "app")
	s.objs[k] = fmt.Sprintf(`{"id":"app","declared":{"from":"a@b.example.com"},"submission":{"on":%v,"at":"2026-11-13T00:00:00Z"}}`, on)
	s.etags[k] = etag
}

func (s *switchStore) n() int { s.mu.Lock(); defer s.mu.Unlock(); return s.reads }

func TestMailSwitchCache(t *testing.T) {
	const on, off, unknown = activator.MailSwitchOn, activator.MailSwitchOff, activator.MailSwitchUnknown
	st := &switchStore{objs: map[string]string{}, etags: map[string]string{}}
	st.set("abcxyz", "docs", true, `"e1"`)
	clock := time.Unix(1_700_000_000, 0)
	var logs []string
	c := newMailSwitchCache(st)
	c.now = func() time.Time { return clock }
	c.logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }

	// A miss reads once; a hit does not read again.
	if c.State("abcxyz", "docs") != on {
		t.Fatal("a switched app reads off")
	}
	if c.State("abcxyz", "docs") != on || st.n() != 1 {
		t.Fatalf("a hit read the store again (%d reads)", st.n())
	}
	// An app with no sender record is off, and cached.
	if first, again := c.State("abcxyz", "sheets"), c.State("abcxyz", "sheets"); first != off || again != off || st.n() != 2 {
		t.Fatalf("absent record: %d reads", st.n())
	}
	// A record with no submission block, or one switched off, is off.
	k := mailwire.SenderKey("abcxyz", "slides", "app")
	st.objs[k] = `{"id":"app","provisioned":{"active":true}}`
	if c.State("abcxyz", "slides") != off {
		t.Fatal("no submission block reads on")
	}

	// Refresh flips a cached value once the record changes.
	st.set("abcxyz", "docs", false, `"e2"`)
	if c.State("abcxyz", "docs") != on {
		t.Fatal("the cache moved without a refresh")
	}
	c.Refresh(context.Background())
	if c.State("abcxyz", "docs") != off {
		t.Fatal("a refresh did not flip the switch off")
	}
	st.set("abcxyz", "sheets", true, `"e3"`)
	c.Refresh(context.Background())
	if c.State("abcxyz", "sheets") != on {
		t.Fatal("a refresh did not see a new switch-on")
	}

	// A read error with nothing cached is unknown, never off (P2-2),
	// logged once a minute, and retried only after mailSwitchRetryErr.
	st.fail = errors.New("store down")
	if first, again := c.State("abcxyz", "calendar"), c.State("abcxyz", "calendar"); first != unknown || again != unknown {
		t.Fatal("an unreadable switch is not unknown")
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "abcxyz/calendar") {
		t.Fatalf("logs %q", logs)
	}
	before := st.n()
	c.State("abcxyz", "calendar")
	if st.n() != before {
		t.Fatal("a failed read was retried inside the retry window")
	}
	clock = clock.Add(mailSwitchRetryErr + time.Second)
	c.State("abcxyz", "calendar")
	if st.n() != before+1 {
		t.Fatal("a failed read was not retried after the window")
	}
	// A refresh that fails leaves no answer from before the move standing:
	// it is unknown.
	c.MarkStale()
	c.Refresh(context.Background())
	if got := c.State("abcxyz", "sheets"); got != unknown {
		t.Fatalf("a failed refresh after a serial move answered %v, want unknown", got)
	}
	// The store comes back: the next read after the window is believed.
	st.fail = nil
	st.set("abcxyz", "calendar", true, `"e4"`)
	clock = clock.Add(mailSwitchRetryErr + time.Second)
	if c.State("abcxyz", "calendar") != on {
		t.Fatal("a recovered read was not believed")
	}

	// A nil cache, or one with no store, is unknown.
	var nilCache *mailSwitchCache
	if nilCache.State("abcxyz", "docs") != unknown || newMailSwitchCache(nil).State("abcxyz", "docs") != unknown {
		t.Fatal("no store is not unknown")
	}
}

// A serial move makes every answer stale at once, and State reads a stale
// answer again rather than return it (Fable's final review, P2-1). A read
// that began before the move and lands after it does not count as fresh,
// and never replaces an answer read after the move.
func TestMailSwitchMarkStale(t *testing.T) {
	const on, off = activator.MailSwitchOn, activator.MailSwitchOff
	st := &switchStore{objs: map[string]string{}, etags: map[string]string{}}
	st.set("abcxyz", "docs", false, `"e1"`)
	c := newMailSwitchCache(st)
	c.logf = func(string, ...any) {}
	if c.State("abcxyz", "docs") != off {
		t.Fatal("first read")
	}
	// The door switches the app on and bumps the serial; the tick marks
	// every answer stale before it bounces anything.
	st.set("abcxyz", "docs", true, `"e2"`)
	c.MarkStale()
	if got := c.State("abcxyz", "docs"); got != on || st.n() != 2 {
		t.Fatalf("after MarkStale: %v with %d reads, want on, read again", got, st.n())
	}
	if c.State("abcxyz", "docs") != on || st.n() != 2 {
		t.Fatal("a fresh answer was read again")
	}

	// A refresh whose Get began before a MarkStale (and returned the old
	// body) stores a stale entry: the next State reads again.
	st.set("abcxyz", "docs", false, `"e3"`)
	st.mu.Lock()
	st.gate = make(chan struct{})
	st.entered = make(chan struct{}, 1)
	st.mu.Unlock()
	done := make(chan struct{})
	go func() { defer close(done); c.Refresh(context.Background()) }()
	<-st.entered // the refresh's Get has read "off"
	st.set("abcxyz", "docs", true, `"e4"`)
	c.MarkStale()
	st.mu.Lock()
	close(st.gate)
	st.gate = nil
	st.mu.Unlock()
	<-done
	if got := c.State("abcxyz", "docs"); got != on {
		t.Fatalf("a read overtaken by MarkStale answered %v, want on", got)
	}
}

// The restart that completes a flip bounces instances on the serial move
// at once, and a spawn reads the switch before Refresh has run (Fable's
// final review, P2-1). fastTick marks the cache stale before its pass set
// and restart leg, so the spawn reads the switch again and gets the new
// answer. Without that, the bounced instance respawned on the answer from
// before the flip.
func TestFastTickMarksMailSwitchStaleBeforeTheBounce(t *testing.T) {
	st := &switchStore{objs: map[string]string{}, etags: map[string]string{}}
	st.set("abcxyz", "docs", false, `"e1"`)
	c := newMailSwitchCache(st)
	c.logf = func(string, ...any) {}
	prev := armedMailSwitch.Swap(c)
	t.Cleanup(func() { armedMailSwitch.Store(prev) })
	if c.State("abcxyz", "docs") != activator.MailSwitchOff {
		t.Fatal("first read")
	}

	env := newFastFixture(t)
	var inPass, inRestart []activator.MailSwitchState
	d := env.deps(func() { inPass = append(inPass, c.State("abcxyz", "docs")) })
	d.restartLeg = func(context.Context) { inRestart = append(inRestart, c.State("abcxyz", "docs")) }
	now := time.Unix(1754640000, 0)
	ctx := context.Background()
	if err := release.BumpSerial(ctx, env.store, now); err != nil {
		t.Fatal(err)
	}
	fastTick(ctx, d, now) // the seed
	// The switch door: the record first, then the serial.
	st.set("abcxyz", "docs", true, `"e2"`)
	if err := release.BumpSerial(ctx, env.store, now); err != nil {
		t.Fatal(err)
	}
	fastTick(ctx, d, now.Add(10*time.Second))
	if len(inRestart) != 1 || inRestart[0] != activator.MailSwitchOn {
		t.Fatalf("a spawn in the restart leg read %v, want on", inRestart)
	}
	if len(inPass) != 1 || inPass[0] != activator.MailSwitchOn {
		t.Fatalf("a spawn in the pass set read %v, want on", inPass)
	}
}

// The mailer side never reaches internal/mail (plan round 1 P3): the
// mailer, the verb, the wire package and the agent are all in the root
// binary, and internal/mail's IAM and SES walks must stay out of it and
// out of census scope. internal/console likewise. The walk is go list -deps
// for linux on both root architectures.
//
// The IAM SDK is checked for the three mailer-side packages only: the root
// binary already links it through internal/awsinv and internal/objstore
// (true before this plan), so it cannot be a property of internal/host or
// of the binary. What the guard keeps is that the mailer itself, which
// holds a sending key, never carries an IAM client.
func TestMailerSidePackagesDoNotImportMail(t *testing.T) {
	const mod = "github.com/carlosframework/platform"
	mailerSide := []string{mod + "/internal/mailer", mod + "/internal/mailsubmit", mod + "/internal/mailwire"}
	for _, arch := range []string{"amd64", "arm64"} {
		for _, set := range []struct {
			pkgs    []string
			iamFree bool
		}{
			{mailerSide, true},
			{[]string{mod + "/internal/host", mod}, false},
		} {
			cmd := exec.Command("go", append([]string{"list", "-deps"}, set.pkgs...)...)
			cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("go list (linux/%s) %v: %v", arch, set.pkgs, err)
			}
			deps := strings.Fields(string(out))
			if len(deps) < 20 {
				t.Fatalf("go list named %d packages for %v; the walk is not seeing the tree", len(deps), set.pkgs)
			}
			for _, d := range deps {
				switch {
				case d == mod+"/internal/mail", strings.HasPrefix(d, mod+"/internal/mail/"),
					d == mod+"/internal/console", strings.HasPrefix(d, mod+"/internal/console/"):
					t.Errorf("linux/%s: %v reaches %s", arch, set.pkgs, d)
				case set.iamFree && strings.Contains(d, "aws-sdk-go-v2/service/iam"):
					t.Errorf("linux/%s: the mailer side reaches %s", arch, d)
				}
			}
		}
	}
}
