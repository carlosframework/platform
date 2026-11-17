package console

// Account subdomains, Task 6 (spec docs/superpowers/specs/
// 2026-11-11-account-subdomains-design.md §4.3): the operator-only door that
// sets, shows and removes an account's subdomain, and the system inventory
// door. Neutral names: the fixture account is bab (the ops account), bdq and
// bcd are the other accounts, harbour the name, oncarlos.com the apps
// domain.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// sdHost is one occupant as the door answers it.
type sdHost struct {
	Host    string `json:"host"`
	Account string `json:"account"`
	App     string `json:"app"`
	Source  string `json:"source"`
}

// sdAnswer is every field the subdomain door answers, success or refusal.
type sdAnswer struct {
	Account string   `json:"account"`
	Name    string   `json:"name"`
	Host    string   `json:"host"`
	Foreign []sdHost `json:"foreign"`
	Error   string   `json:"error"`
	Code    string   `json:"code"`
	Hosts   []sdHost `json:"hosts"`
}

func sdURL(fx *consoleFixture, acct string) string {
	return fx.ts.URL + "/api/cli/accounts/" + acct + "/subdomain"
}

// sdReq sends one request to acct's subdomain door.
func sdReq(t *testing.T, fx *consoleFixture, method, acct, token, body string) (int, sdAnswer, string) {
	t.Helper()
	code, _, out := rawReq(t, method, sdURL(fx, acct), token, body)
	var a sdAnswer
	_ = json.Unmarshal([]byte(out), &a)
	return code, a, out
}

// sdFixture is nsShopFixture with account bdq and its owner's CLI token.
func sdFixture(t *testing.T, code string) (fx *consoleFixture, operator, bdqOwner string) {
	t.Helper()
	fx, _, operator = nsShopFixture(t, code)
	nsAccount(t, fx, 82, "bdq")
	return fx, operator, cliToken(t, fx, "bdq@example.com", code+"-bdq")
}

// nsClaimAt reads the claim at host, nil when there is none.
func nsClaimAt(t *testing.T, fx *consoleFixture, host string) *domains.Claim {
	t.Helper()
	c, err := domains.GetClaim(context.Background(), fx.rel, host)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read claim %s: %v", host, err)
	}
	return c
}

// nsHarbourHost is harbour's namespace claim host.
var nsHarbourHost = domains.NamespaceHost("harbour", nsApps)

// nsRaceStore runs after once, right after the first successful Put of key,
// as another writer landing between the door's write and its re-read would.
// failDelete makes every conditional delete fail. It embeds release.Store
// only, so the claim cache takes its plain List path.
type nsRaceStore struct {
	release.Store
	key        string
	after      func()
	once       sync.Once
	failDelete bool
	failGet    string // a key whose reads fail
}

func (s *nsRaceStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.failGet != "" && key == s.failGet {
		return nil, "", errors.New("nsRaceStore: read refused")
	}
	return s.Store.Get(ctx, key)
}

func (s *nsRaceStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := s.Store.Put(ctx, key, body, ifMatch)
	if err == nil && key == s.key && s.after != nil {
		s.once.Do(s.after)
	}
	return etag, err
}

func (s *nsRaceStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	if s.failDelete {
		return errors.New("nsRaceStore: delete refused")
	}
	return release.DeleteIfMatch(ctx, s.Store, key, etag)
}

// TestSubdomainDoorOperatorOnly: only a platform operator, as a person,
// reaches the door. The owner of bdq who is not an operator gets the 404
// with the not-operator answer and writes nothing; an app token is refused;
// an owner of the ops account and an address on SystemOperators get in.
func TestSubdomainDoorOperatorOnly(t *testing.T) {
	fx, operator, bdqOwner := sdFixture(t, "code-sd-operator")
	member := cliToken(t, fx, nsActor, "code-sd-operator-member")
	for _, tok := range []string{bdqOwner, member} {
		for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			code, a, out := sdReq(t, fx, m, "bdq", tok, `{"name":"harbour"}`)
			if code != http.StatusNotFound || a.Error != subdomainRefuseNotOperatorCopy {
				t.Errorf("%s by a non-operator = %d %s, want 404 %q", m, code, out, subdomainRefuseNotOperatorCopy)
			}
		}
	}
	// A service credential, any role, meets the shared gate's closed-door
	// 403 (cliGateRefused: Set{} admits no role), on every method and the
	// inventory, before the handler runs.
	for _, role := range []svcrole.Role{svcrole.Service, svcrole.Admin} {
		app := serviceToken(t, fx.st, OpsAccountID, "svc-sd-"+string(role), "shop", role)
		for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			if code, _, out := sdReq(t, fx, m, "bdq", app, `{"name":"harbour"}`); code != http.StatusForbidden || !strings.Contains(out, "closed to service credentials") {
				t.Errorf("%s by a %s token = %d %s, want the closed-door 403", m, role, code, out)
			}
		}
		code, _, out := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/system/subdomain-inventory", app, "")
		if code != http.StatusForbidden || !strings.Contains(out, "closed to service credentials") {
			t.Errorf("inventory by a %s token = %d %s, want the closed-door 403", role, code, out)
		}
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c != nil {
		t.Fatalf("a refused caller wrote %+v", c)
	}
	if code, _, out := sdReq(t, fx, http.MethodGet, "bdq", operator, ""); code != http.StatusOK {
		t.Errorf("GET by an ops owner = %d %s, want 200", code, out)
	}
	fx.srv.cfg.SystemOperators = []string{"sys@example.com"}
	sys := cliToken(t, fx, "sys@example.com", "code-sd-operator-sys")
	if code, _, out := sdReq(t, fx, http.MethodGet, "bdq", sys, ""); code != http.StatusOK {
		t.Errorf("GET by a system operator = %d %s, want 200", code, out)
	}
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		if code, a, out := sdReq(t, fx, m, "bzz", operator, `{"name":"harbour"}`); code != http.StatusNotFound || a.Code != subdomainCodeNotFound {
			t.Errorf("%s of an account nobody holds = %d %s, want 404 code %q", m, code, out, subdomainCodeNotFound)
		}
	}
}

// TestSubdomainDoorSetShowRemove: set writes the namespace claim and answers
// the name and its host; show answers the same; a second, different name is
// refused (remove first); remove retires the claim (rev 4: it stays, stamped
// retired_at) and show then has none.
func TestSubdomainDoorSetShowRemove(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-ssr")
	want := sdAnswer{Account: "bdq", Name: "harbour", Host: "harbour." + nsApps, Foreign: []sdHost{}}
	code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":" Harbour "}`)
	if code != http.StatusOK || !reflect.DeepEqual(a, want) {
		t.Fatalf("set harbour = %d %s, want 200 %+v", code, out, want)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil || !c.AccountNamespace || c.Account != "bdq" {
		t.Fatalf("namespace claim after set = %+v", c)
	}
	if code, a, out := sdReq(t, fx, http.MethodGet, "bdq", operator, ""); code != http.StatusOK || !reflect.DeepEqual(a, want) {
		t.Errorf("show = %d %s, want 200 %+v", code, out, want)
	}
	code, a, out = sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"marina"}`)
	if want := fmt.Sprintf(subdomainRefuseHasOneCopy, "bdq", "harbour"); code != http.StatusConflict || a.Error != want || a.Code != string(domains.SubdomainAccountHasOne) {
		t.Errorf("set a second name = %d %s, want 409 %q", code, out, want)
	}
	if c := nsClaimAt(t, fx, domains.NamespaceHost("marina", nsApps)); c != nil {
		t.Errorf("the refused second name wrote %+v", c)
	}
	code, a, out = sdReq(t, fx, http.MethodDelete, "bdq", operator, "")
	if code != http.StatusOK || a.Name != "" || a.Account != "bdq" {
		t.Fatalf("remove = %d %s, want 200 with no name", code, out)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil || c.Account != "bdq" || c.RetiredAt == "" {
		t.Errorf("namespace claim after remove = %+v, want bdq's, retired", c)
	}
	if code, a, out := sdReq(t, fx, http.MethodGet, "bdq", operator, ""); code != http.StatusOK || a.Name != "" || a.Host != "" {
		t.Errorf("show after remove = %d %s, want no name", code, out)
	}
	for _, c := range []struct{ body, want, code string }{
		{`{"name":"bad_name"}`, fmt.Sprintf(subdomainRefuseShapeCopy, "bad_name"), string(domains.SubdomainShape)},
		{`{"name":"www"}`, fmt.Sprintf(subdomainRefuseReservedCopy, "www"), string(domains.SubdomainReserved)},
		{`{"name":"bcd"}`, fmt.Sprintf(subdomainRefuseSqidShapedCopy, "bcd"), string(domains.SubdomainSqidShaped)},
	} {
		code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, c.body)
		if code != http.StatusUnprocessableEntity || a.Error != c.want || a.Code != c.code {
			t.Errorf("set %s = %d %s, want 422 %q", c.body, code, out, c.want)
		}
	}
}

// TestSubdomainDoorRollsBackOnRace: another account's claim lands under the
// name right after the door's write. The re-read sees it, the door deletes
// its own claim again and refuses, listing what it found.
func TestSubdomainDoorRollsBackOnRace(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-race")
	nsAccount(t, fx, 49, "bcd")
	foreign := domains.Claim{Schema: 1, Host: "x.harbour." + nsApps, Account: "bcd", App: "web", CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	fx.srv.cfg.Releases = &nsRaceStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost), after: func() { nsPutClaim(t, fx, foreign) }}
	fx.srv.claims.Reset()
	code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`)
	want := fmt.Sprintf(subdomainRefuseRolledBackCopy, "harbour."+nsApps)
	if code != http.StatusConflict || a.Error != want || a.Code != string(domains.SubdomainRolledBack) {
		t.Fatalf("set under a race = %d %s, want 409 %q", code, out, want)
	}
	if wantHosts := []sdHost{{Host: foreign.Host, Account: "bcd", App: "web", Source: occupantClaim}}; !reflect.DeepEqual(a.Hosts, wantHosts) {
		t.Errorf("rolled-back list = %+v, want %+v", a.Hosts, wantHosts)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c != nil {
		t.Errorf("the rolled-back namespace claim is still there: %+v", c)
	}
	// Ruled exception to the brief (Task 6 fix round 1): a claim landed and
	// a box may have read it, so the rollback resets the cache and bumps
	// the serial like an effective write.
	if got := serial(t, fx); got != 1 {
		t.Errorf("serial after a rolled-back set = %d, want 1", got)
	}
}

// nsLoseCreateStore lands before the door's create-only write of key, once:
// another writer's claim reaches the key first, so the create loses with a
// CAS conflict, as it would to a concurrent set from another console.
type nsLoseCreateStore struct {
	release.Store
	key    string
	before func()
	once   sync.Once
}

func (s *nsLoseCreateStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == s.key && ifMatch == "" && s.before != nil {
		s.once.Do(s.before)
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// TestSubdomainSetJudgesTheClaimThatWonTheCreateRace (#1141): the key was
// empty when the door read it, but bcd's namespace claim landed before the
// door's create-only write, so the create lost. The door re-reads and judges
// the claim that won: harbour is bcd's, so the answer is occupied, naming
// it. The lost-race branch used to shadow err with :=, so the re-read's
// result never reached the check after it and the set was refused as
// unreadable (a 502) instead.
func TestSubdomainSetJudgesTheClaimThatWonTheCreateRace(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-lost-create")
	nsAccount(t, fx, 49, "bcd")
	fx.srv.cfg.Releases = &nsLoseCreateStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost),
		before: func() { nsHold(t, fx, "harbour", "bcd") }}
	fx.srv.claims.Reset()
	code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`)
	want := fmt.Sprintf(subdomainRefuseOccupiedCopy, "harbour."+nsApps)
	if code != http.StatusConflict || a.Error != want || a.Code != string(domains.SubdomainOccupied) {
		t.Fatalf("set after losing the create race = %d %s, want 409 %q", code, out, want)
	}
	if wantHosts := []sdHost{{Host: nsHarbourHost, Account: "bcd", Source: occupantClaim}}; !reflect.DeepEqual(a.Hosts, wantHosts) {
		t.Errorf("occupants = %+v, want %+v", a.Hosts, wantHosts)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil || c.Account != "bcd" {
		t.Errorf("claim after the lost race = %+v, want bcd's untouched", c)
	}
}

// nsCachingRaceStore is nsRaceStore over a store that answers ListMod (the
// fixture's DirStore under its deletableStore), so the claim cache caches as
// it does in production, and it counts the reads of each key.
type nsCachingRaceStore struct {
	*nsRaceStore
	dir  *release.DirStore
	mu   sync.Mutex
	gets map[string]int
}

func (s *nsCachingRaceStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	return s.dir.ListMod(ctx, prefix)
}

func (s *nsCachingRaceStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.gets[key]++
	s.mu.Unlock()
	return s.nsRaceStore.Get(ctx, key)
}

// reads is how often key was read since the last call, and resets it.
func (s *nsCachingRaceStore) reads(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.gets[key]
	s.gets = map[string]int{}
	return n
}

// TestSubdomainRollbackResetsClaimCache (ruled exception, fix round 2): a
// rolled-back set resets the claim cache. A settled claim the cache holds
// is not read again by an ordinary listing; after the rolled-back set the
// next listing reads it again, because the cache was reset.
func TestSubdomainRollbackResetsClaimCache(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-race-cache")
	nsAccount(t, fx, 49, "bcd")
	settled := domains.Claim{Schema: 1, Host: "shop.example.com", Account: "bdq", App: "shop", CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	nsPutClaim(t, fx, settled)
	ds := fx.rel.(*deletableStore)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(ds.root, filepath.FromSlash(domains.ClaimKey(settled.Host))), old, old); err != nil {
		t.Fatal(err)
	}
	foreign := domains.Claim{Schema: 1, Host: "x.harbour." + nsApps, Account: "bcd", App: "web", CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	store := &nsCachingRaceStore{dir: ds.Store.(*release.DirStore), gets: map[string]int{},
		nsRaceStore: &nsRaceStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost), after: func() { nsPutClaim(t, fx, foreign) }}}
	fx.srv.cfg.Releases = store
	fx.srv.claims.Reset()
	key := domains.ClaimKey(settled.Host)
	nsView(t, fx.srv)
	store.reads(key)
	nsView(t, fx.srv)
	if n := store.reads(key); n != 0 {
		t.Fatalf("a settled claim was read %d times by a cached listing; the cache is not caching here", n)
	}
	if code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`); code != http.StatusConflict || a.Code != string(domains.SubdomainRolledBack) {
		t.Fatalf("set under a race = %d %s, want 409 rolled_back", code, out)
	}
	store.reads(key)
	nsView(t, fx.srv)
	if n := store.reads(key); n != 1 {
		t.Errorf("after a rolled-back set the settled claim was read %d times, want 1: the claim cache was not reset", n)
	}
	if got := serial(t, fx); got != 1 {
		t.Errorf("serial after a rolled-back set = %d, want 1", got)
	}
}

// TestSubdomainDoorRollsBackUnreadSecondName: a second namespace claim for
// the account lands after the write and its read fails. Nobody can say
// whose it is, so one name per account is not established: rolled back.
func TestSubdomainDoorRollsBackUnreadSecondName(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-second-unread")
	marina := domains.ClaimKey(domains.NamespaceHost("marina", nsApps))
	fx.srv.cfg.Releases = &nsRaceStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost), failGet: marina,
		after: func() { nsHold(t, fx, "marina", "bdq") }}
	fx.srv.claims.Reset()
	code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`)
	if code != http.StatusConflict || a.Code != string(domains.SubdomainRolledBack) {
		t.Fatalf("set while an unread second name lands = %d %s, want 409 rolled_back", code, out)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c != nil {
		t.Errorf("the rolled-back namespace claim is still there: %+v", c)
	}
}

// TestSubdomainSetRefusedWhileOwnClaimUnread: bdq already holds marina, but
// its claim does not read and nothing has said whose it is. Set refuses
// before writing, retryably: bdq may already have a name.
func TestSubdomainSetRefusedWhileOwnClaimUnread(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-own-unread")
	nsHold(t, fx, "marina", "bdq")
	fx.srv.cfg.Releases = &nsFaultStore{Store: fx.rel, failGet: domains.ClaimKey(domains.NamespaceHost("marina", nsApps))}
	fx.srv.claims.Reset()
	code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`)
	if want := fmt.Sprintf(subdomainRefuseUnreadableCopy, "harbour."+nsApps); code != http.StatusBadGateway || a.Error != want || a.Code != string(domains.SubdomainUnreadable) {
		t.Errorf("set with bdq's own claim unread = %d %s, want 502 %q", code, out, want)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c != nil {
		t.Errorf("the refused set wrote %+v", c)
	}
	if got := serial(t, fx); got != 0 {
		t.Errorf("serial after a refused set = %d, want 0", got)
	}
}

// TestSubdomainDoorRollsBackSecondName: a second name for the same account
// appears after the write (a direct bucket write). The door removes its own
// claim and refuses; the other name is not the door's to remove.
func TestSubdomainDoorRollsBackSecondName(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-second")
	fx.srv.cfg.Releases = &nsRaceStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost), after: func() { nsHold(t, fx, "marina", "bdq") }}
	fx.srv.claims.Reset()
	code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`)
	if want := fmt.Sprintf(subdomainRefuseRolledBackCopy, "harbour."+nsApps); code != http.StatusConflict || a.Error != want {
		t.Fatalf("set while a second name lands = %d %s, want 409 %q", code, out, want)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c != nil {
		t.Errorf("the rolled-back namespace claim is still there: %+v", c)
	}
	if c := nsClaimAt(t, fx, domains.NamespaceHost("marina", nsApps)); c == nil {
		t.Error("the rollback removed the other name too")
	}
}

// TestSubdomainRollbackFailureReportsHeld: the rollback's own delete fails.
// The door answers 500 saying the name is still held and to run remove, and
// show reports the name.
func TestSubdomainRollbackFailureReportsHeld(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-rbfail")
	nsAccount(t, fx, 49, "bcd")
	foreign := domains.Claim{Schema: 1, Host: "x.harbour." + nsApps, Account: "bcd", App: "web", CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	fx.srv.cfg.Releases = &nsRaceStore{Store: fx.rel, key: domains.ClaimKey(nsHarbourHost), failDelete: true,
		after: func() { nsPutClaim(t, fx, foreign) }}
	fx.srv.claims.Reset()
	code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`)
	want := fmt.Sprintf(subdomainRefuseRollbackFailedCopy, "harbour", "bdq", "bdq")
	if code != http.StatusInternalServerError || a.Error != want || a.Code != string(subdomainCodeRollbackFailed) {
		t.Fatalf("set whose rollback fails = %d %s, want 500 %q", code, out, want)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil {
		t.Fatal("the namespace claim is gone, yet the door said it is held")
	}
	code, a, out = sdReq(t, fx, http.MethodGet, "bdq", operator, "")
	if code != http.StatusOK || a.Name != "harbour" || len(a.Foreign) != 1 || a.Foreign[0].Host != foreign.Host {
		t.Errorf("show after a failed rollback = %d %s, want harbour with the foreign host", code, out)
	}
}

// TestSubdomainSetIdempotent: setting the name the account already holds
// answers it again and writes nothing, also when the view is stale and the
// create-only write finds the account's own claim at the key.
func TestSubdomainSetIdempotent(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-idem")
	want := sdAnswer{Account: "bdq", Name: "harbour", Host: "harbour." + nsApps, Foreign: []sdHost{}}
	for i := 0; i < 2; i++ {
		if code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`); code != http.StatusOK || !reflect.DeepEqual(a, want) {
			t.Fatalf("set harbour (%d) = %d %s, want 200 %+v", i+1, code, out, want)
		}
	}
	if got := serial(t, fx); got != 1 {
		t.Errorf("serial after one effective set and one repeat = %d, want 1", got)
	}
	// The stale view: the key already holds bdq's claim, but the listing the
	// door judges from does not show it.
	fx2, operator2, _ := sdFixture(t, "code-sd-idem-stale")
	nsHold(t, fx2, "harbour", "bdq")
	fx2.srv.cfg.Releases = &nsHideKeyStore{Store: fx2.rel, key: domains.ClaimKey(nsHarbourHost)}
	fx2.srv.claims.Reset()
	if code, a, out := sdReq(t, fx2, http.MethodPost, "bdq", operator2, `{"name":"harbour"}`); code != http.StatusOK || a.Name != "harbour" {
		t.Errorf("set over its own unlisted claim = %d %s, want 200 harbour", code, out)
	}
	if got := serial(t, fx2); got != 0 {
		t.Errorf("serial after a no-op set = %d, want 0", got)
	}
}

// nsHideKeyStore leaves key out of every listing: a view that has not seen
// a claim already written.
type nsHideKeyStore struct {
	release.Store
	key string
}

func (s *nsHideKeyStore) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.Store.List(ctx, prefix)
	out := keys[:0:0]
	for _, k := range keys {
		if k != s.key {
			out = append(out, k)
		}
	}
	return out, err
}

// TestSubdomainSetRefusedOverCatchallKey: an instance catch-all on
// harbour.<apps> sits at the namespace claim's key. Another account's is
// an occupant; bdq's own passes the walk and is found by the create-only
// write instead. Both are refused as occupied, and nothing is written.
func TestSubdomainSetRefusedOverCatchallKey(t *testing.T) {
	for _, owner := range []string{"bcd", "bdq"} {
		t.Run(owner, func(t *testing.T) {
			fx, operator, _ := sdFixture(t, "code-sd-catchall-"+owner)
			nsAccount(t, fx, 49, "bcd")
			catchall := domains.Claim{Schema: 1, Host: nsHarbourHost, Account: owner, App: "web", Instances: true,
				CreatedAt: time.Now().UTC().Format(time.RFC3339)}
			nsPutClaim(t, fx, catchall)
			code, a, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"harbour"}`)
			if want := fmt.Sprintf(subdomainRefuseOccupiedCopy, "harbour."+nsApps); code != http.StatusConflict || a.Error != want || a.Code != string(domains.SubdomainOccupied) {
				t.Errorf("set over %s's catch-all = %d %s, want 409 %q", owner, code, out, want)
			}
			if c := nsClaimAt(t, fx, nsHarbourHost); c == nil || c.AccountNamespace || !c.Instances {
				t.Errorf("the catch-all changed: %+v", c)
			}
			if got := serial(t, fx); got != 0 {
				t.Errorf("serial after a refused set = %d, want 0", got)
			}
		})
	}
}

// TestSubdomainShowListsForeign: show lists the hosts other accounts have
// under the name (a claim and a record, both direct bucket writes), never
// the account's own.
func TestSubdomainShowListsForeign(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-foreign")
	nsAccount(t, fx, 49, "bcd")
	nsHold(t, fx, "harbour", "bdq")
	now := time.Now().UTC()
	nsPutClaim(t, fx, domains.Claim{Schema: 1, Host: "x.harbour." + nsApps, Account: "bcd", App: "web", CreatedAt: now.Format(time.RFC3339)})
	nsPutClaim(t, fx, domains.Claim{Schema: 1, Host: "blog.harbour." + nsApps, Account: "bdq", App: "blog", CreatedAt: now.Format(time.RFC3339)})
	if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{Schema: 1, Host: "y.harbour." + nsApps, Slug: "y", App: "web",
		Account: "bcd", Channel: "stable", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	code, a, out := sdReq(t, fx, http.MethodGet, "bdq", operator, "")
	want := []sdHost{
		{Host: "x.harbour." + nsApps, Account: "bcd", App: "web", Source: occupantClaim},
		{Host: "y.harbour." + nsApps, Account: "bcd", App: "web", Source: occupantRecord},
	}
	if code != http.StatusOK || a.Name != "harbour" || !reflect.DeepEqual(a.Foreign, want) {
		t.Errorf("show = %d %s, want harbour with %+v", code, out, want)
	}
}

// TestSubdomainShowUnreadableIsNotEmpty: a walk that fails answers the
// unreadable refusal, never a name with an empty foreign list.
func TestSubdomainShowUnreadableIsNotEmpty(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-show-unread")
	nsHold(t, fx, "harbour", "bdq")
	fx.srv.cfg.Releases = &nsFaultStore{Store: fx.rel, failList: "accounts/"}
	fx.srv.claims.Reset()
	code, a, out := sdReq(t, fx, http.MethodGet, "bdq", operator, "")
	want := fmt.Sprintf(subdomainRefuseUnreadableCopy, "harbour."+nsApps)
	if code != http.StatusBadGateway || a.Error != want || a.Code != string(domains.SubdomainUnreadable) {
		t.Errorf("show with the record walk down = %d %s, want 502 %q", code, out, want)
	}
	// A namespace claim that does not read may be bdq's: show cannot say
	// bdq has none.
	fx2, operator2, _ := sdFixture(t, "code-sd-show-unread2")
	nsHold(t, fx2, "harbour", "bdq")
	fx2.srv.cfg.Releases = &nsFaultStore{Store: fx2.rel, failGet: domains.ClaimKey(nsHarbourHost)}
	fx2.srv.claims.Reset()
	if code, a, out := sdReq(t, fx2, http.MethodGet, "bdq", operator2, ""); code != http.StatusBadGateway || a.Code != string(domains.SubdomainUnreadable) {
		t.Errorf("show with its namespace claim unread = %d %s, want 502 unreadable", code, out)
	}
}

// TestSubdomainRemoveRefusedWhileHandAttached: remove is refused while bdq
// still has a claim of its own under the name, and lists it.
func TestSubdomainRemoveRefusedWhileHandAttached(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-rm-hand")
	nsHold(t, fx, "harbour", "bdq")
	nsPutClaim(t, fx, domains.Claim{Schema: 1, Host: "blog.harbour." + nsApps, Account: "bdq", App: "blog", CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	code, a, out := sdReq(t, fx, http.MethodDelete, "bdq", operator, "")
	want := fmt.Sprintf(subdomainRefuseRemoveBlockedCopy, "bdq", "harbour."+nsApps)
	if code != http.StatusConflict || a.Error != want || a.Code != string(subdomainCodeRemoveBlocked) {
		t.Fatalf("remove with a hand-attached claim = %d %s, want 409 %q", code, out, want)
	}
	if wantHosts := []sdHost{{Host: "blog.harbour." + nsApps, Account: "bdq", App: "blog", Source: occupantClaim}}; !reflect.DeepEqual(a.Hosts, wantHosts) {
		t.Errorf("remove refusal lists %+v, want %+v", a.Hosts, wantHosts)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil {
		t.Error("a refused remove deleted the namespace claim")
	}
	if got := serial(t, fx); got != 0 {
		t.Errorf("serial after a refused remove = %d, want 0", got)
	}
}

// TestSubdomainRemoveRefusedOverOwnRecordOrAllocation: an instance record of
// bdq's under the name blocks remove like a claim; a failed walk refuses
// too, retryably.
func TestSubdomainRemoveRefusedOverOwnRecordOrAllocation(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-rm-record")
	nsHold(t, fx, "harbour", "bdq")
	if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{Schema: 1, Host: "c1.harbour." + nsApps, Slug: "c1", App: "shop",
		Account: "bdq", Channel: "stable", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	code, a, out := sdReq(t, fx, http.MethodDelete, "bdq", operator, "")
	if code != http.StatusConflict || len(a.Hosts) != 1 || a.Hosts[0].Source != occupantRecord {
		t.Errorf("remove over bdq's record = %d %s, want 409 listing the record", code, out)
	}
	fx.srv.cfg.Releases = &nsFaultStore{Store: fx.rel, failList: "accounts/"}
	fx.srv.claims.Reset()
	code, a, out = sdReq(t, fx, http.MethodDelete, "bdq", operator, "")
	if code != http.StatusBadGateway || a.Code != string(domains.SubdomainUnreadable) {
		t.Errorf("remove with the walk down = %d %s, want 502 unreadable", code, out)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil {
		t.Error("a refused remove deleted the namespace claim")
	}

	// A pending allocation of bab's (a create stopped before its record)
	// under bab's name.
	fx2, operator2, _ := sdFixture(t, "code-sd-rm-alloc")
	nsHold(t, fx2, "marina", fx2.sqid)
	if err := fx2.st.BeginAllocation(testAllocation("op-sd", "c2.marina."+nsApps, 1)); err != nil {
		t.Fatal(err)
	}
	code, a, out = sdReq(t, fx2, http.MethodDelete, fx2.sqid, operator2, "")
	if code != http.StatusConflict || len(a.Hosts) != 1 || a.Hosts[0].Source != occupantAllocation {
		t.Errorf("remove over a pending allocation = %d %s, want 409 listing it", code, out)
	}
}

// TestSubdomainRemoveForDeletedAccount: a deleted account keeps its claim
// (account deletion never touches it); show and remove still find the
// account, set does not; remove retires the claim, which stays.
func TestSubdomainRemoveForDeletedAccount(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-deleted")
	nsHold(t, fx, "harbour", "bdq")
	if err := fx.st.DeleteAccount(82, time.Now()); err != nil {
		t.Fatal(err)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil || c.Account != "bdq" || c.RetiredAt != "" {
		t.Fatalf("namespace claim after account deletion = %+v, want bdq's, in force", c)
	}
	if code, a, out := sdReq(t, fx, http.MethodGet, "bdq", operator, ""); code != http.StatusOK || a.Name != "harbour" {
		t.Errorf("show of a deleted account = %d %s, want harbour", code, out)
	}
	if code, _, out := sdReq(t, fx, http.MethodPost, "bdq", operator, `{"name":"marina"}`); code != http.StatusNotFound {
		t.Errorf("set on a deleted account = %d %s, want 404", code, out)
	}
	if code, a, out := sdReq(t, fx, http.MethodDelete, "bdq", operator, ""); code != http.StatusOK || a.Name != "" {
		t.Errorf("remove on a deleted account = %d %s, want 200", code, out)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c == nil || c.Account != "bdq" || c.RetiredAt == "" {
		t.Errorf("namespace claim after remove = %+v, want bdq's, retired", c)
	}
}

// TestSubdomainDoorRefusedWithHostClaim: with host claims on, every method
// of both doors refuses after the operator gate and writes nothing.
func TestSubdomainDoorRefusedWithHostClaim(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-hostclaim")
	fx.srv.cfg.HostClaim = true
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		code, a, out := sdReq(t, fx, m, "bdq", operator, `{"name":"harbour"}`)
		if code != http.StatusConflict || a.Error != subdomainRefuseHostClaimsCopy {
			t.Errorf("%s with host claims on = %d %s, want 409 %q", m, code, out, subdomainRefuseHostClaimsCopy)
		}
	}
	code, _, out := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/system/subdomain-inventory", operator, "")
	if code != http.StatusConflict || jsonErrorText(t, out) != subdomainRefuseHostClaimsCopy {
		t.Errorf("inventory with host claims on = %d %s, want 409", code, out)
	}
	if c := nsClaimAt(t, fx, nsHarbourHost); c != nil {
		t.Errorf("a refused set wrote %+v", c)
	}
}

// TestSubdomainWritesBumpSerial: an effective set and remove each bump the
// serial; a refused set, a repeated set and a remove with nothing to remove
// do not.
func TestSubdomainWritesBumpSerial(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-serial")
	step := func(method, body string, want int64) {
		t.Helper()
		sdReq(t, fx, method, "bdq", operator, body)
		if got := serial(t, fx); got != want {
			t.Errorf("%s %s: serial %d, want %d", method, body, got, want)
		}
	}
	step(http.MethodPost, `{"name":"www"}`, 0)
	step(http.MethodPost, `{"name":"harbour"}`, 1)
	step(http.MethodPost, `{"name":"harbour"}`, 1)
	step(http.MethodPost, `{"name":"marina"}`, 1)
	step(http.MethodDelete, "", 2)
	step(http.MethodDelete, "", 2)
}

// TestSubdomainInventory: every host two or more labels under the apps
// domain whose label is neither an account's sqid nor a held name, grouped
// by label with its account. A failed walk is an error, not an empty list.
func TestSubdomainInventory(t *testing.T) {
	fx, operator, bdqOwner := sdFixture(t, "code-sd-inventory")
	now := time.Now().UTC()
	put := func(host, account string) {
		nsPutClaim(t, fx, domains.Claim{Schema: 1, Host: host, Account: account, App: "web", CreatedAt: now.Format(time.RFC3339)})
	}
	put("x.team."+nsApps, "bdq") // legacy, under an unassigned label
	nsPutClaim(t, fx, domains.Claim{Schema: 1, Host: "*.dock." + nsApps, Account: "bdq", App: "web", Instances: true,
		CreatedAt: now.Format(time.RFC3339)}) // a legacy instance catch-all on dock.<apps>, no instance yet
	put("shop.bdq."+nsApps, "bdq")           // under bdq's own sqid
	put("shop."+fx.sqid+"."+nsApps, fx.sqid) // under bab's own sqid
	put("team."+nsApps, "bdq")               // one label: not under a label
	put("shop.example.com", "bdq")           // not under the apps domain
	nsHold(t, fx, "harbour", "bdq")
	put("blog.harbour."+nsApps, "bdq") // under a held name
	if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{Schema: 1, Host: "z.pier." + nsApps, Slug: "z", App: "web",
		Account: "bdq", Channel: "stable", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	u := fx.ts.URL + "/api/cli/system/subdomain-inventory"
	if code, _, out := rawReq(t, http.MethodGet, u, bdqOwner, ""); code != http.StatusNotFound {
		t.Errorf("inventory by a non-operator = %d %s, want 404", code, out)
	}
	code, _, out := rawReq(t, http.MethodGet, u, operator, "")
	type label struct {
		Label string   `json:"label"`
		Hosts []sdHost `json:"hosts"`
	}
	var got struct {
		AppsDomain string  `json:"apps_domain"`
		Labels     []label `json:"labels"`
	}
	if err := json.Unmarshal([]byte(out), &got); code != http.StatusOK || err != nil {
		t.Fatalf("inventory = %d %s (%v)", code, out, err)
	}
	want := []label{
		{Label: "dock", Hosts: []sdHost{{Host: "*.dock." + nsApps, Account: "bdq", App: "web", Source: occupantClaim}}},
		{Label: "pier", Hosts: []sdHost{{Host: "z.pier." + nsApps, Account: "bdq", App: "web", Source: occupantRecord}}},
		{Label: "team", Hosts: []sdHost{{Host: "x.team." + nsApps, Account: "bdq", App: "web", Source: occupantClaim}}},
	}
	if got.AppsDomain != nsApps || !reflect.DeepEqual(got.Labels, want) {
		t.Errorf("inventory = %+v, want %s %+v", got, nsApps, want)
	}
	for _, fail := range []*nsFaultStore{
		{Store: fx.rel, failList: "accounts/"},
		{Store: fx.rel, failList: domains.ClaimsPrefix},
		{Store: fx.rel, failGet: domains.ClaimKey("x.team." + nsApps)},
	} {
		fx.srv.cfg.Releases = fail
		fx.srv.claims.Reset()
		if code, _, out := rawReq(t, http.MethodGet, u, operator, ""); code != http.StatusBadGateway {
			t.Errorf("inventory with %+v = %d %s, want 502", fail, code, out)
		}
	}
}

// TestSubdomainSetAnswersCheckHost: set names one real name host of the
// account for the CLI's TLS check (Task 7 fix round 1, I1): the first
// eligible instance record under the account's sqid label, rewritten under
// the name; a replica derives no name and is passed over. An account with
// no instance under its label answers no check host.
func TestSubdomainSetAnswersCheckHost(t *testing.T) {
	type answer struct {
		Name      string  `json:"name"`
		CheckHost *string `json:"check_host"`
	}
	set := func(fx *consoleFixture, operator string) answer {
		t.Helper()
		code, _, out := rawReq(t, http.MethodPost, sdURL(fx, "bdq"), operator, `{"name":"harbour"}`)
		var a answer
		if err := json.Unmarshal([]byte(out), &a); err != nil || code != http.StatusOK || a.Name != "harbour" {
			t.Fatalf("set harbour = %d %s", code, out)
		}
		return a
	}

	fx, operator, _ := sdFixture(t, "code-sd-check-none")
	if a := set(fx, operator); a.CheckHost != nil {
		t.Errorf("an account with no instance answered check_host %q, want it omitted", *a.CheckHost)
	}

	fx, operator, _ = sdFixture(t, "code-sd-check")
	for _, rec := range []provision.Record{
		{Schema: 1, Host: "a.bdq." + nsApps, Slug: "a", App: "shop", Account: "bdq", Channel: "stable", Role: "replica"},
		{Schema: 1, Host: "shop.bdq." + nsApps, Slug: "shop", App: "shop", Account: "bdq", Channel: "stable"},
	} {
		rec.CreatedAt = time.Now().UTC()
		if err := provision.CreateRecord(context.Background(), fx.rel, rec); err != nil {
			t.Fatal(err)
		}
	}
	a := set(fx, operator)
	if want := "shop.harbour." + nsApps; a.CheckHost == nil || *a.CheckHost != want {
		t.Fatalf("check_host = %v, want %q", a.CheckHost, want)
	}
	// Set again (the name it already holds): the same check host.
	if a := set(fx, operator); a.CheckHost == nil || *a.CheckHost != "shop.harbour."+nsApps {
		t.Errorf("repeat set check_host = %v", a.CheckHost)
	}
	// Show never carries one.
	if _, _, out := sdReq(t, fx, http.MethodGet, "bdq", operator, ""); strings.Contains(out, "check_host") {
		t.Errorf("show answered a check host: %s", out)
	}
}
