package console

// Account subdomains rev 4 (spec docs/superpowers/specs/
// 2026-11-11-account-subdomains-design.md §4.3): remove retires the name.
// The same account sets it again at once; another account only an hour
// after the remove, behind the occupancy walk. Every rollback undoes only
// its own write. Neutral names: bab (the ops account), bdq and bcd, the
// name harbour, the apps domain oncarlos.com.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// sdT0 is the retire tests' fixed clock start.
var sdT0 = time.Date(2026, 11, 12, 9, 0, 30, 0, time.UTC)

// sdClock is a settable clock for the subdomain door (Server.subdomainNow).
type sdClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *sdClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *sdClock) Set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

// sdRetireFixture is sdFixture with bcd too, the door on a fixed clock at
// sdT0, and bdq holding harbour, then removing it through the door.
func sdRetireFixture(t *testing.T, code string) (fx *consoleFixture, operator string, clock *sdClock) {
	t.Helper()
	fx, operator, _ = sdFixture(t, code)
	nsAccount(t, fx, 49, "bcd")
	clock = &sdClock{now: sdT0}
	fx.srv.subdomainNow = clock.Now
	if code, _, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`); code != http.StatusOK {
		t.Fatalf("set harbour for bdq = %d %s", code, out)
	}
	if code, a, out := sdReq(t, fx, http.MethodDelete, "bdq", operator, ""); code != http.StatusOK || a.Name != "" {
		t.Fatalf("remove harbour from bdq = %d %s", code, out)
	}
	return fx, operator, clock
}

// sdCooldownCopy is the cooldown refusal for harbour, available at the
// first minute at or after sdT0 plus the hour.
var sdCooldownCopy = fmt.Sprintf(subdomainRefuseRetiredCooldownCopy, "harbour", "2026-11-12 10:01 UTC")

// TestSubdomainRemoveRetires: remove stamps retired_at from the door's
// clock and keeps the claim. bdq has no name any more (show, the settings
// cell, canonical hosts); the name is nobody's for creates, so every
// account is refused under it with the unassigned answer, bdq included;
// and the inventory does not list it as a label to assign.
func TestSubdomainRemoveRetires(t *testing.T) {
	fx, operator, _ := sdRetireFixture(t, "code-sd-retire")
	c := nsClaimAt(t, fx, nsHarbourHost)
	if c == nil || !c.AccountNamespace || c.Account != "bdq" || c.RetiredAt != "2026-11-12T09:00:30Z" {
		t.Fatalf("namespace claim after remove = %+v, want bdq's, retired at the door's clock", c)
	}
	if code, a, out := sdReq(t, fx, http.MethodGet, "bdq", operator, ""); code != http.StatusOK || a.Name != "" || a.Host != "" {
		t.Errorf("show after remove = %d %s, want no name", code, out)
	}
	if got := serial(t, fx); got != 2 {
		t.Errorf("serial after set and remove = %d, want 2", got)
	}
	// Remove again: nothing to remove, nothing written.
	if code, a, out := sdReq(t, fx, http.MethodDelete, "bdq", operator, ""); code != http.StatusOK || a.Name != "" {
		t.Errorf("second remove = %d %s, want 200 with no name", code, out)
	}
	if got := serial(t, fx); got != 2 {
		t.Errorf("serial after a remove with nothing to remove = %d, want 2", got)
	}
	v := nsView(t, fx.srv)
	if _, ok := v.byName["harbour"]; ok || len(v.unread) != 0 || v.retired["harbour"].Account != "bdq" {
		t.Fatalf("view = %+v, want harbour retired by bdq, not held, nothing unread", v)
	}
	want := fmt.Sprintf(subdomainCreateUnassignedCopy, "harbour."+nsApps)
	for _, acct := range []string{"bdq", "bcd", fx.sqid} {
		host := "x.harbour." + nsApps
		if !fx.srv.createRefusal(v, host, acct, createNewHost) {
			t.Errorf("%s may create %s under the retired name", acct, host)
		}
		if ref := fx.srv.createDoorRefusal(v, host, acct); ref == nil || ref.Msg != want {
			t.Errorf("create refusal for %s = %+v, want %q", acct, ref, want)
		}
	}
	if got := canonicalHostIn(v, nsApps, "shop.bdq."+nsApps); got != "shop.bdq."+nsApps {
		t.Errorf("canonical host of bdq's app after remove = %q, want the sqid host", got)
	}
	// A host of bdq's under the retired name (a direct bucket write) does
	// not make harbour a label to assign in the inventory.
	nsPutClaim(t, fx, domains.Claim{Schema: 1, Host: "x.harbour." + nsApps, Account: "bdq", App: "web", CreatedAt: sdT0.Format(time.RFC3339)})
	labels, err := fx.srv.subdomainInventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range labels {
		if l.Label == "harbour" {
			t.Errorf("the inventory lists the retired harbour: %+v", l)
		}
	}
}

// TestSubdomainRetiredSameAccountRetakes: bdq sets harbour again at once:
// the retirement is cleared, the claim is bdq's in force, and the serial
// moves.
func TestSubdomainRetiredSameAccountRetakes(t *testing.T) {
	fx, operator, clock := sdRetireFixture(t, "code-sd-retake")
	clock.Set(sdT0.Add(time.Minute))
	want := sdAnswer{Account: "bdq", Name: "harbour", Host: "harbour." + nsApps, Foreign: []sdHost{}}
	if code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`); code != http.StatusOK || !reflect.DeepEqual(a, want) {
		t.Fatalf("bdq sets harbour again = %d %s, want 200 %+v", code, out, want)
	}
	c := nsClaimAt(t, fx, nsHarbourHost)
	if c == nil || c.Account != "bdq" || c.RetiredAt != "" || c.CreatedAt != "2026-11-12T09:01:30Z" {
		t.Errorf("claim after retaking = %+v, want bdq's in force, stamped now", c)
	}
	if got := serial(t, fx); got != 3 {
		t.Errorf("serial after set, remove and set = %d, want 3", got)
	}
	if code, a, out := sdReq(t, fx, http.MethodGet, "bdq", operator, ""); code != http.StatusOK || a.Name != "harbour" {
		t.Errorf("show after retaking = %d %s, want harbour", code, out)
	}
}

// TestSubdomainRetiredCooldownRefusesOthers: before the hour, bcd is
// refused with retired_cooldown naming when the name becomes available (to
// the minute, never early), and nothing is written. The refusal comes from
// the view and, when the view has not seen the retirement, from the fresh
// read before the write.
func TestSubdomainRetiredCooldownRefusesOthers(t *testing.T) {
	fx, operator, clock := sdRetireFixture(t, "code-sd-cooldown")
	before := nsClaimAt(t, fx, nsHarbourHost)
	for _, at := range []time.Time{sdT0, sdT0.Add(domains.NamespaceCooldown - time.Second)} {
		clock.Set(at)
		code, a, out := sdReq(t, fx, http.MethodPost, "bcd", operator, `{"name":"harbour"}`)
		if code != http.StatusConflict || a.Code != string(domains.SubdomainRetiredCooldown) || a.Error != sdCooldownCopy {
			t.Errorf("bcd sets harbour at %s = %d %s, want 409 %q", at, code, out, sdCooldownCopy)
		}
	}
	// The view has not seen the claim: the write step reads it and refuses.
	fx.srv.cfg.Releases = &nsHideKeyStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost)}
	fx.srv.claims.Reset()
	if code, a, out := sdReq(t, fx, http.MethodPost, "bcd", operator, `{"name":"harbour"}`); code != http.StatusConflict || a.Error != sdCooldownCopy {
		t.Errorf("bcd sets harbour, view stale = %d %s, want 409 %q", code, out, sdCooldownCopy)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); !reflect.DeepEqual(c, before) {
		t.Errorf("a refused set changed the claim: %+v, was %+v", c, before)
	}
	if got := serial(t, fx); got != 2 {
		t.Errorf("serial after refused sets = %d, want 2", got)
	}
}

// TestRetiredCooldownShown: the time named is rounded up to the minute.
func TestSubdomainRetiredCooldownShown(t *testing.T) {
	for at, want := range map[time.Time]string{
		time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC):                  "2026-11-12 10:00 UTC",
		time.Date(2026, 11, 12, 10, 0, 1, 0, time.UTC):                  "2026-11-12 10:01 UTC",
		time.Date(2026, 11, 12, 23, 59, 30, 0, time.UTC):                "2026-11-13 00:00 UTC",
		time.Date(2026, 11, 12, 11, 0, 0, 0, time.FixedZone("x", 3600)): "2026-11-12 10:00 UTC",
	} {
		if got := retiredCooldownShown(at); got != want {
			t.Errorf("retiredCooldownShown(%s) = %q, want %q", at, got, want)
		}
	}
}

// TestSubdomainRetiredReplacedAfterHour: from the hour on, bcd gets the
// name: a fresh claim of bcd's replaces the retired one.
func TestSubdomainRetiredReplacedAfterHour(t *testing.T) {
	fx, operator, clock := sdRetireFixture(t, "code-sd-replace")
	clock.Set(sdT0.Add(domains.NamespaceCooldown))
	want := sdAnswer{Account: "bcd", Name: "harbour", Host: "harbour." + nsApps, Foreign: []sdHost{}}
	if code, a, out := sdReq(t, fx, http.MethodPost, "bcd", operator, `{"name":"harbour"}`); code != http.StatusOK || !reflect.DeepEqual(a, want) {
		t.Fatalf("bcd sets harbour after the hour = %d %s, want 200 %+v", code, out, want)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil || c.Account != "bcd" || c.RetiredAt != "" || c.CreatedAt != "2026-11-12T10:00:30Z" {
		t.Errorf("claim after replace = %+v, want bcd's fresh claim", c)
	}
	if code, a, out := sdReq(t, fx, http.MethodGet, "bdq", operator, ""); code != http.StatusOK || a.Name != "" {
		t.Errorf("show for bdq = %d %s, want no name", code, out)
	}
	if code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`); code != http.StatusConflict || a.Code != string(domains.SubdomainHeld) {
		t.Errorf("bdq sets harbour after bcd took it = %d %s, want 409 held", code, out)
	}
}

// TestSubdomainRetiredOldHolderOccupantRefuses: after the hour, anything of
// bdq's still under harbour (a claim and a record, as a late write would
// leave them) refuses bcd as occupied, listing them, and the retired claim
// stays bdq's.
func TestSubdomainRetiredOldHolderOccupantRefuses(t *testing.T) {
	fx, operator, clock := sdRetireFixture(t, "code-sd-replace-occupied")
	late := domains.Claim{Schema: 1, Host: "x.api.harbour." + nsApps, Account: "bdq", App: "web", CreatedAt: sdT0.Format(time.RFC3339)}
	nsPutClaim(t, fx, late)
	clock.Set(sdT0.Add(2 * domains.NamespaceCooldown))
	code, a, out := sdReq(t, fx, http.MethodPost, "bcd", operator, `{"name":"harbour"}`)
	want := fmt.Sprintf(subdomainRefuseOccupiedCopy, "harbour."+nsApps)
	if code != http.StatusConflict || a.Code != string(domains.SubdomainOccupied) || a.Error != want {
		t.Fatalf("bcd sets harbour over bdq's late host = %d %s, want 409 %q", code, out, want)
	}
	if wantHosts := []sdHost{{Host: late.Host, Account: "bdq", App: "web", Source: occupantClaim}}; !reflect.DeepEqual(a.Hosts, wantHosts) {
		t.Errorf("occupied lists %+v, want %+v", a.Hosts, wantHosts)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil || c.Account != "bdq" || c.RetiredAt == "" {
		t.Errorf("claim after a refused replace = %+v, want bdq's, retired", c)
	}
}

// TestSubdomainRetiredRollbacks: when set's re-read finds a conflict, an
// unretire or a replace is undone by retiring the claim again, as the
// account it activated, at the door's clock: never by putting the old
// retirement back, so the cooldown restarts from the moment the name was
// last exposed (Astra final re-review, Important 1). Another account is
// refused until an hour after the rollback.
func TestSubdomainRetiredRollbacks(t *testing.T) {
	for _, c := range []struct {
		name, account, other string
		at                   time.Duration
	}{{"unretire", "bdq", "bcd", time.Minute}, {"replace", "bcd", "bdq", domains.NamespaceCooldown + 5*time.Minute}} {
		t.Run(c.name, func(t *testing.T) {
			fx, operator, clock := sdRetireFixture(t, "code-sd-rb-"+c.name)
			now := sdT0.Add(c.at)
			clock.Set(now)
			foreign := domains.Claim{Schema: 1, Host: "x.harbour." + nsApps, Account: fx.sqid, App: "web", CreatedAt: sdT0.Format(time.RFC3339)}
			fx.srv.cfg.Releases = &nsRaceStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost), after: func() { nsPutClaim(t, fx, foreign) }}
			fx.srv.claims.Reset()
			code, a, out := sdReq(t, fx, http.MethodPost, c.account, operator, `{"name":"harbour"}`)
			if code != http.StatusConflict || a.Code != string(domains.SubdomainRolledBack) {
				t.Fatalf("%s under a race = %d %s, want 409 rolled_back", c.name, code, out)
			}
			got := nsClaimAt(t, fx, nsHarbourHost)
			if got == nil || got.Account != c.account || got.RetiredAt != now.Format(time.RFC3339) {
				t.Fatalf("claim after the rollback = %+v, want %s's, retired at %s", got, c.account, now.Format(time.RFC3339))
			}
			fx.srv.cfg.Releases = fx.rel
			fx.srv.claims.Reset()
			want := fmt.Sprintf(subdomainRefuseRetiredCooldownCopy, "harbour", retiredCooldownShown(now.Add(domains.NamespaceCooldown)))
			if code, a, out := sdReq(t, fx, http.MethodPost, c.other, operator, `{"name":"harbour"}`); code != http.StatusConflict || a.Error != want {
				t.Errorf("%s right after the rollback = %d %s, want 409 %q", c.other, code, out, want)
			}
		})
	}
}

// nsSuccessorStore is the F3 interleaving (Astra final review P2-3): set
// creates the claim; the re-read's record walk fails, so set rolls back;
// and between that failed re-read and the rollback, another console removes
// and sets the same name again. The successor lands on the first read of
// key after the failed walk, the rollback's own read.
type nsSuccessorStore struct {
	release.Store
	key       string
	successor func()
	mu        sync.Mutex
	wrote     bool // set's Put of key landed
	armed     bool // the re-read's walk failed
	fired     bool
}

func (s *nsSuccessorStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := s.Store.Put(ctx, key, body, ifMatch)
	if err == nil && key == s.key {
		s.mu.Lock()
		s.wrote = true
		s.mu.Unlock()
	}
	return etag, err
}

func (s *nsSuccessorStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	fail := s.wrote && !s.armed && prefix == "accounts/"
	if fail {
		s.armed = true
	}
	s.mu.Unlock()
	if fail {
		return nil, errors.New("nsSuccessorStore: record walk refused")
	}
	return s.Store.List(ctx, prefix)
}

func (s *nsSuccessorStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	fire := key == s.key && s.armed && !s.fired
	if fire {
		s.fired = true
	}
	s.mu.Unlock()
	if fire {
		s.successor()
	}
	return s.Store.Get(ctx, key)
}

func (s *nsSuccessorStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	return release.DeleteIfMatch(ctx, s.Store, key, etag)
}

// TestSubdomainRollbackSparesASuccessor: set's rollback is conditioned on
// the ETag its own create answered, so it never deletes the successor
// another console wrote after the failed re-read. The successor stands and
// the door says the name is still held. "same second" is Astra's final
// re-review Important 2: the successor is a retire and unretire by the same
// operator in the same second as the create (a fixed clock), which writes
// the create's fields again; only the namespace revision tells the two
// writes apart.
func TestSubdomainRollbackSparesASuccessor(t *testing.T) {
	for _, c := range []struct {
		name     string
		retireAt time.Time
		setAt    time.Time
		by       string
	}{
		{"later", sdT0.Add(time.Minute), sdT0.Add(time.Hour), "other@example.com"},
		{"same second", sdT0, sdT0, "ops@example.com"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, operator, _ := sdFixture(t, "code-sd-successor-"+strings.ReplaceAll(c.name, " ", "-"))
			fx.srv.subdomainNow = func() time.Time { return sdT0 }
			ctx := context.Background()
			var successorETag string
			var created *domains.Claim
			store := &nsSuccessorStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost), successor: func() {
				// Another console: remove (retire), then set again (unretire).
				cur, etag, err := domains.GetClaimETag(ctx, fx.rel, nsHarbourHost)
				if err != nil {
					t.Error(err)
					return
				}
				created = cur
				retired, ok, err := domains.RetireAccountNamespace(ctx, fx.rel, "harbour", nsApps, "bdq", etag, c.retireAt)
				if err != nil || !ok {
					t.Errorf("successor retire = %v, %v", ok, err)
					return
				}
				successorETag, ok, err = domains.UnretireAccountNamespace(ctx, fx.rel, "harbour", nsApps, "bdq", retired, c.setAt, c.by)
				if err != nil || !ok {
					t.Errorf("successor unretire = %v, %v", ok, err)
				}
			}}
			fx.srv.cfg.Releases = store
			fx.srv.claims.Reset()
			code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`)
			if !store.fired {
				t.Fatalf("the successor never landed (set = %d %s); the test did not reach the rollback", code, out)
			}
			want := fmt.Sprintf(subdomainRefuseRollbackFailedCopy, "harbour", "bdq", "bdq")
			if code != http.StatusInternalServerError || a.Code != string(subdomainCodeRollbackFailed) || a.Error != want {
				t.Errorf("set whose rollback meets a successor = %d %s, want 500 %q", code, out, want)
			}
			got, etag, err := domains.GetClaimETag(ctx, fx.rel, nsHarbourHost)
			if err != nil || etag != successorETag || got.Account != "bdq" || got.RetiredAt != "" || got.CreatedBy != c.by {
				t.Fatalf("after the rollback: %+v at %q (%v), want the successor at %q", got, etag, err, successorETag)
			}
			if c.name == "same second" && (created == nil || got.CreatedAt != created.CreatedAt || got.CreatedBy != created.CreatedBy) {
				t.Errorf("the successor %+v does not repeat the create %+v but for its revision", got, created)
			}
		})
	}
}

// nsViewSignalStore signals once a door has loaded its namespace view: the
// first claims listing after it is armed, and then that listing's read of
// key, the namespace claim's body (the claim cache lists first and reads
// each body after, claimcache.go listWithHosts). listed closes only once
// that read has returned, so nothing the test does next can change the
// body the door judges.
type nsViewSignalStore struct {
	release.Store
	key    string
	mu     sync.Mutex
	armed  bool
	inList bool
	listed chan struct{}
}

func (s *nsViewSignalStore) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.Store.List(ctx, prefix)
	s.mu.Lock()
	if s.armed && prefix == domains.ClaimsPrefix {
		s.armed, s.inList = false, true
	}
	s.mu.Unlock()
	return keys, err
}

func (s *nsViewSignalStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := s.Store.Get(ctx, key)
	s.mu.Lock()
	if s.inList && key == s.key {
		s.inList = false
		close(s.listed)
	}
	s.mu.Unlock()
	return body, etag, err
}

func (s *nsViewSignalStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	return release.DeleteIfMatch(ctx, s.Store, key, etag)
}

// TestSubdomainRetiredInterleaving is Astra's final-review P1 ordering at
// the placements door, which loads its view before it reads its body: bab
// holds harbour; bab's PUT for x.api.harbour.<apps> is admitted and waits
// on its body; bab's name is removed. Before the hour bcd cannot have it
// (with the name freed at once, bcd would get it here, with bab's write
// still to land). bab's late write then lands under the retired name; from
// the hour on, bcd is refused as occupied while it sits there.
func TestSubdomainRetiredInterleaving(t *testing.T) {
	w := newRegionalWorld(t, "code-sd-interleave")
	fx := w.fx
	fx.srv.cfg.AppsDomain = nsApps
	nsAccount(t, fx, 49, "bcd")
	clock := &sdClock{now: sdT0}
	fx.srv.subdomainNow = clock.Now
	if code, _, out := sdReq(t, fx, http.MethodPost, fx.sqid, w.token, `{"name":"harbour"}`); code != http.StatusOK {
		t.Fatalf("set harbour for bab = %d %s", code, out)
	}
	store := &nsViewSignalStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost), armed: true, listed: make(chan struct{})}
	fx.srv.cfg.Releases = store
	fx.srv.claims.Reset()

	host := "x.api.harbour." + nsApps
	body, err := json.Marshal(rdBoth())
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	// A test that stops early must not leave the PUT waiting on its body:
	// the test server's own cleanup would wait on it forever.
	t.Cleanup(func() { pw.CloseWithError(errors.New("test over")) })
	req, err := http.NewRequest(http.MethodPut, placementsURL(fx, "shop", host), pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+w.token)
	type answer struct {
		code int
		out  string
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- answer{err: err}
			return
		}
		defer res.Body.Close()
		out, err := io.ReadAll(res.Body)
		done <- answer{code: res.StatusCode, out: string(out), err: err}
	}()
	select {
	case <-store.listed:
	case a := <-done:
		t.Fatalf("the PUT answered before its body was sent: %d %s %v", a.code, a.out, a.err)
	case <-time.After(10 * time.Second):
		t.Fatal("the PUT never loaded its namespace view")
	}

	// Admitted. Now the remove, and bcd at once.
	if code, a, out := sdReq(t, fx, http.MethodDelete, fx.sqid, w.token, ""); code != http.StatusOK || a.Name != "" {
		t.Fatalf("remove harbour from bab = %d %s", code, out)
	}
	if code, a, out := sdReq(t, fx, http.MethodPost, "bcd", w.token, `{"name":"harbour"}`); code != http.StatusConflict || a.Error != sdCooldownCopy {
		t.Errorf("bcd sets harbour right after the remove = %d %s, want 409 %q", code, out, sdCooldownCopy)
	}

	// The late write lands under the retired name.
	if _, err := pw.Write(body); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	a := <-done
	if a.err != nil || a.code != http.StatusOK {
		t.Fatalf("bab's admitted PUT = %d %s %v, want 200 (the late write)", a.code, a.out, a.err)
	}
	if c, err := domains.GetClaim(context.Background(), fx.rel, host); err != nil || c.Account != fx.sqid {
		t.Fatalf("the late write = %+v, %v", c, err)
	}

	clock.Set(sdT0.Add(domains.NamespaceCooldown))
	code, ans, out := sdReq(t, fx, http.MethodPost, "bcd", w.token, `{"name":"harbour"}`)
	if code != http.StatusConflict || ans.Code != string(domains.SubdomainOccupied) || len(ans.Hosts) != 1 || ans.Hosts[0].Host != host {
		t.Errorf("bcd sets harbour after the hour, bab's host under it = %d %s, want 409 occupied listing %s", code, out, host)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil || c.Account != fx.sqid || c.RetiredAt == "" {
		t.Errorf("claim = %+v, want bab's, retired", c)
	}
	if strings.Contains(out, `"name":"harbour"`) {
		t.Errorf("bcd was answered the name: %s", out)
	}
}

// nsRollbackRaceStore drives Astra's final re-review interleaving
// (Important 1) inside one set: right after set's Put of key it runs
// admit (another request is admitted under the name the Put exposed), and
// then fails the next record walk once, so set's re-read fails and it
// rolls back. claimsListed closes once the admitted request has loaded its
// namespace view: after the first claims listing following armClaims, on
// the return of that listing's read of key, the namespace claim's body (the
// claim cache lists first and reads each body after, claimcache.go
// listWithHosts). So the rollback cannot retire the claim before the
// admitted request has captured it active.
type nsRollbackRaceStore struct {
	release.Store
	key          string
	admit        func()
	mu           sync.Mutex
	admitted     bool
	failWalk     bool
	armClaims    bool
	inList       bool
	claimsListed chan struct{}
}

func (s *nsRollbackRaceStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := s.Store.Put(ctx, key, body, ifMatch)
	s.mu.Lock()
	run := err == nil && key == s.key && !s.admitted
	if run {
		s.admitted = true
	}
	s.mu.Unlock()
	if run {
		s.admit()
		s.mu.Lock()
		s.failWalk = true
		s.mu.Unlock()
	}
	return etag, err
}

func (s *nsRollbackRaceStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	fail := s.failWalk && prefix == "accounts/"
	if fail {
		s.failWalk = false
	}
	s.mu.Unlock()
	if fail {
		return nil, errors.New("nsRollbackRaceStore: record walk refused")
	}
	keys, err := s.Store.List(ctx, prefix)
	s.mu.Lock()
	if s.armClaims && prefix == domains.ClaimsPrefix {
		s.armClaims, s.inList = false, true
	}
	s.mu.Unlock()
	return keys, err
}

func (s *nsRollbackRaceStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := s.Store.Get(ctx, key)
	s.mu.Lock()
	if s.inList && key == s.key {
		s.inList = false
		close(s.claimsListed)
	}
	s.mu.Unlock()
	return body, etag, err
}

func (s *nsRollbackRaceStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	return release.DeleteIfMatch(ctx, s.Store, key, etag)
}

// TestSubdomainRollbackRestartsCooldown is Astra's final re-review
// interleaving (Important 1). bdq's harbour retired more than an hour ago.
// bab sets it (a replace); while bab holds it, bab's placements PUT for
// x.api.harbour.<apps> is admitted and waits on its body; set's re-read
// then fails and it rolls back. The rollback retires harbour as bab's at
// now, so bcd (and bdq) are refused until an hour after the rollback; bab's
// late write lands under the retired name; and from that hour on bcd is
// refused as occupied while it sits there. With the old retirement put
// back as it was, already past its hour, bcd would get the name at once
// and bab's write would land under bcd's name.
func TestSubdomainRollbackRestartsCooldown(t *testing.T) {
	w := newRegionalWorld(t, "code-sd-rb-cooldown")
	fx := w.fx
	fx.srv.cfg.AppsDomain = nsApps
	nsAccount(t, fx, 82, "bdq")
	nsAccount(t, fx, 49, "bcd")
	clock := &sdClock{now: sdT0}
	fx.srv.subdomainNow = clock.Now
	if code, _, out := sdReq(t, fx, http.MethodPost, "bdq", w.token, `{"name":"harbour"}`); code != http.StatusOK {
		t.Fatalf("set harbour for bdq = %d %s", code, out)
	}
	if code, _, out := sdReq(t, fx, http.MethodDelete, "bdq", w.token, ""); code != http.StatusOK {
		t.Fatalf("remove harbour from bdq = %d %s", code, out)
	}
	rollbackAt := sdT0.Add(domains.NamespaceCooldown + 5*time.Minute)
	clock.Set(rollbackAt)

	host := "x.api.harbour." + nsApps
	body, err := json.Marshal(rdBoth())
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.CloseWithError(errors.New("test over")) })
	type answer struct {
		code int
		out  string
		err  error
	}
	done := make(chan answer, 1)
	store := &nsRollbackRaceStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost), claimsListed: make(chan struct{})}
	store.admit = func() {
		req, err := http.NewRequest(http.MethodPut, placementsURL(fx, "shop", host), pr)
		if err != nil {
			t.Error(err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+w.token)
		store.mu.Lock()
		store.armClaims = true
		store.mu.Unlock()
		go func() {
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				done <- answer{err: err}
				return
			}
			defer res.Body.Close()
			out, err := io.ReadAll(res.Body)
			done <- answer{code: res.StatusCode, out: string(out), err: err}
		}()
		select {
		case <-store.claimsListed:
		case <-time.After(10 * time.Second):
			t.Error("the PUT never loaded its namespace view")
		}
	}
	fx.srv.cfg.Releases = store
	fx.srv.claims.Reset()

	code, a, out := sdReq(t, fx, http.MethodPost, fx.sqid, w.token, `{"name":"harbour"}`)
	if code != http.StatusConflict || a.Code != string(domains.SubdomainRolledBack) {
		t.Fatalf("bab's set with the re-read failing = %d %s, want 409 rolled_back", code, out)
	}
	c := nsClaimAt(t, fx, nsHarbourHost)
	if c == nil || c.Account != fx.sqid || c.RetiredAt != rollbackAt.Format(time.RFC3339) {
		t.Errorf("claim after the rollback = %+v, want bab's, retired at %s", c, rollbackAt.Format(time.RFC3339))
	}
	want := fmt.Sprintf(subdomainRefuseRetiredCooldownCopy, "harbour", retiredCooldownShown(rollbackAt.Add(domains.NamespaceCooldown)))
	for _, other := range []string{"bcd", "bdq"} {
		if code, a, out := sdReq(t, fx, http.MethodPost, other, w.token, `{"name":"harbour"}`); code != http.StatusConflict || a.Error != want {
			t.Errorf("%s right after the rollback = %d %s, want 409 %q", other, code, out, want)
		}
	}

	// bab's admitted create lands, late, under the retired name.
	if _, err := pw.Write(body); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	var res answer
	select {
	case res = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("bab's admitted PUT never answered")
	}
	if res.err != nil || res.code != http.StatusOK {
		t.Fatalf("bab's admitted PUT = %d %s %v, want 200 (the late write)", res.code, res.out, res.err)
	}

	clock.Set(rollbackAt.Add(domains.NamespaceCooldown - time.Second))
	if code, a, out := sdReq(t, fx, http.MethodPost, "bcd", w.token, `{"name":"harbour"}`); code != http.StatusConflict || a.Error != want {
		t.Errorf("bcd a second before the hour = %d %s, want 409 %q", code, out, want)
	}
	clock.Set(rollbackAt.Add(domains.NamespaceCooldown))
	code, a, out = sdReq(t, fx, http.MethodPost, "bcd", w.token, `{"name":"harbour"}`)
	if code != http.StatusConflict || a.Code != string(domains.SubdomainOccupied) || len(a.Hosts) != 1 || a.Hosts[0].Host != host {
		t.Errorf("bcd after the hour, bab's host under harbour = %d %s, want 409 occupied listing %s", code, out, host)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil || c.Account != fx.sqid || c.RetiredAt == "" {
		t.Errorf("claim = %+v, want bab's, retired", c)
	}
}
