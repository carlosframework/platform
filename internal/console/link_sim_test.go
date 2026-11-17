package console

// Linked deployments slice 1, Task 11: the revocation invariant on the
// serving side, checked by seeded random sequences.
//
// The invariant (plan Task 11): after any revocation event (unpublish,
// rotate, unlink), within a bound and with no further API call, nothing
// revoked is served. On the serving side the hub registry is the contract:
// once the sequence ends and linkSyncLoop has ticked three times with no
// faults, the registry equals the state derived from the console database:
//
//   - a revoked link has no active channel, and no forward rows;
//   - a live link's channel is active, owned by the link's account, at the
//     links row's generation, with the links row's current token hash;
//   - a live link's forward rows are exactly its live publications (its
//     linked apps rows), each naming the account and the app;
//   - nothing is left for linkSyncPass to do.
//
// Each step also checks its own door's promise: a 204 unpublish leaves no
// forward row for the name, a 204 unlink leaves the channel revoked and no
// forward row, and a rotated-away token gets 401 at every link door.
//
// Every step goes through the real console: the link doors over HTTP, the
// real Store, and linkSyncPass (linkSyncLoop's tick). Links are minted as
// the poll mints them (the store's mint, then the background first sync).
// The registry is the real one behind simFaultReg, which fails a chosen
// registry write (PutLinkChannel, RevokeLinkChannel, PutForward or
// DeleteLinkForward) once, or enough times in a row to outlast a door's own
// retries. The write does not apply: the console's registry is a local
// SQLite handle (openRegistry), where an error means nothing committed.
//
// LINKSIM_LOST_REPLY=1 also fails writes after they applied, as a remote
// registry can ("Canceled does not mean not applied", registry/remote.go).
// The console never writes through one today, and this mode fails: a lost
// PutForward answer on a new publish rolls back the apps row and leaves the
// forward row (LINKSIM_LOST_REPLY=1 LINKSIM_SEED=15), and a lost
// DeleteLinkForward answer on an unpublish keeps the apps row of a
// publication the registry no longer serves. See the Task 11 report.
//
// Seeds: LINKSIM_SEEDS=n runs n seeds (default linkSimDefaultSeeds),
// LINKSIM_SEED=s runs seed s alone in a fresh fixture (the reproduction of
// a failure, which prints its seed and trace). LINKSIM_STEPS caps the
// steps per seed (default 40).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// linkSimDefaultSeeds is the seed count CI runs. LINKSIM_SEEDS raises it.
const linkSimDefaultSeeds = 500

// linkSimMaxFailedSeeds is how many failing seeds a run reports before it
// stops.
const linkSimMaxFailedSeeds = 3

// linkSimBatch is how many seeds share one console fixture. Each seed mints
// its own links and ends by unlinking them, so the next seed starts from no
// live link and no linked app.
const linkSimBatch = 50

// linkSimSeeds is the seed list: LINKSIM_SEED alone, else 1..LINKSIM_SEEDS.
func linkSimSeeds(t *testing.T, def int) (seeds []int64, one bool) {
	t.Helper()
	if s := os.Getenv("LINKSIM_SEED"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatalf("LINKSIM_SEED=%q: %v", s, err)
		}
		return []int64{n}, true
	}
	n := def
	if s := os.Getenv("LINKSIM_SEEDS"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 {
			t.Fatalf("LINKSIM_SEEDS=%q: want a positive count", s)
		}
		n = v
	}
	for i := 1; i <= n; i++ {
		seeds = append(seeds, int64(i))
	}
	return seeds, false
}

func linkSimSteps(t *testing.T, def int) int {
	t.Helper()
	if s := os.Getenv("LINKSIM_STEPS"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 {
			t.Fatalf("LINKSIM_STEPS=%q: want a positive count", s)
		}
		return v
	}
	return def
}

var errSimInjected = errors.New("linksim: injected registry failure")

// simFault is one armed failure of a registry write: left more calls fail;
// after, the write is made and then its answer is replaced by an error.
type simFault struct {
	after bool
	left  int
}

// simFaultReg is the console's registry with injected write failures.
type simFaultReg struct {
	consoleRegistry
	mu    sync.Mutex
	armed map[string]simFault
	hits  []string
}

func (f *simFaultReg) arm(method string, ft simFault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed[method] = ft
}

func (f *simFaultReg) clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed = map[string]simFault{}
}

// take reports whether this call of method fails, and how.
func (f *simFaultReg) take(method string) (after, hit bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ft, ok := f.armed[method]
	if !ok || ft.left <= 0 {
		return false, false
	}
	ft.left--
	if ft.left == 0 {
		delete(f.armed, method)
	} else {
		f.armed[method] = ft
	}
	mode := "before"
	if ft.after {
		mode = "after"
	}
	f.hits = append(f.hits, method+"/"+mode)
	return ft.after, true
}

func (f *simFaultReg) drainHits() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.hits
	f.hits = nil
	return h
}

func (f *simFaultReg) PutLinkChannel(c registry.LinkChannel) (bool, error) {
	after, hit := f.take("PutLinkChannel")
	if hit && !after {
		return false, errSimInjected
	}
	applied, err := f.consoleRegistry.PutLinkChannel(c)
	if hit && err == nil {
		return false, errSimInjected
	}
	return applied, err
}

func (f *simFaultReg) RevokeLinkChannel(id string) (bool, error) {
	after, hit := f.take("RevokeLinkChannel")
	if hit && !after {
		return false, errSimInjected
	}
	moved, err := f.consoleRegistry.RevokeLinkChannel(id)
	if hit && err == nil {
		return false, errSimInjected
	}
	return moved, err
}

func (f *simFaultReg) PutForward(rt registry.Route) error {
	after, hit := f.take("PutForward")
	if hit && !after {
		return errSimInjected
	}
	err := f.consoleRegistry.PutForward(rt)
	if hit && err == nil {
		return errSimInjected
	}
	return err
}

func (f *simFaultReg) DeleteLinkForward(host, id string) (bool, error) {
	after, hit := f.take("DeleteLinkForward")
	if hit && !after {
		return false, errSimInjected
	}
	deleted, err := f.consoleRegistry.DeleteLinkForward(host, id)
	if hit && err == nil {
		return false, errSimInjected
	}
	return deleted, err
}

var simFaultMethods = []string{"PutLinkChannel", "RevokeLinkChannel", "PutForward", "DeleteLinkForward"}

// simLink is one link the sequence minted: its ID, the token the home
// holds now, and every token it held before.
type simLink struct {
	id, token string
	old       []string
}

// simReq is one link door request, kept so that "retry" can send it again.
type simReq struct {
	link         int
	method, path string
	body         string
}

// consoleSim is one fixture and the seed running on it.
type consoleSim struct {
	t     *testing.T
	fx    *consoleFixture
	reg   *simFaultReg
	acct  *Account
	links []*simLink
	trace []string
	last  *simReq // the last request that did not succeed
	fails []string
	stats map[string]int // what the run exercised, summed over seeds
	// lostReply also injects failures after the write applied
	// (LINKSIM_LOST_REPLY=1); see TestLinkSimServingSide.
	lostReply bool
}

func (s *consoleSim) logf(format string, args ...any) {
	s.trace = append(s.trace, fmt.Sprintf(format, args...))
}

func (s *consoleSim) failf(format string, args ...any) {
	s.fails = append(s.fails, fmt.Sprintf(format, args...))
}

// mint makes a link as the poll does (the store's mint, then the
// background first sync, waited for), under the fixture account.
func (s *consoleSim) mint() {
	t := s.t
	now := time.Now()
	userCode, deviceCode, err := s.fx.st.NewLinkAuth("home", "sim", "127.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.fx.st.ApproveLinkAuth(userCode, "paul@keymail.dev", s.acct.ID, now); err != nil {
		t.Fatal(err)
	}
	res, err := s.fx.st.pollCLIAuth(deviceCode, now)
	if err != nil || res.Status != CLIAuthApproved || res.LinkID == "" {
		t.Fatalf("mint: %+v %v", res, err)
	}
	s.fx.srv.firstLinkSync(res.LinkID)
	s.fx.srv.linkFirstSyncs.Wait()
	s.links = append(s.links, &simLink{id: res.LinkID, token: res.Token})
	s.logf("mint L%d=%s faults=%v", len(s.links)-1, res.LinkID, s.reg.drainHits())
}

// send sends req with the link's current token, records the answer, and
// checks it against what its door promises. A rotate's new token becomes
// the link's token, however the rotate was sent (a retry included).
func (s *consoleSim) send(req simReq, what string) (int, string) {
	l := s.links[req.link]
	status, body := s.request(req.method, req.path, l.token, req.body)
	hits := s.reg.drainHits()
	s.logf("%s L%d %s %s %s -> %d %s faults=%v", what, req.link, req.method, req.path, req.body, status, strings.TrimSpace(body), hits)
	s.stats[fmt.Sprintf("%s %s %d", req.method, req.path, status)]++
	s.stats["registry faults hit"] += len(hits)
	ok := status < 300 && status != http.StatusAccepted
	if ok {
		s.last = nil
	} else {
		r := req
		s.last = &r
	}
	switch {
	case req.method == http.MethodPost && req.path == "/api/link/publications":
		switch status {
		case http.StatusOK, http.StatusCreated, http.StatusUnauthorized, http.StatusConflict,
			http.StatusTooManyRequests, http.StatusServiceUnavailable:
		default:
			s.failf("publish L%d %s answered %d %s", req.link, req.body, status, body)
		}
	case req.method == http.MethodDelete && strings.HasPrefix(req.path, "/api/link/publications/"):
		name := strings.TrimPrefix(req.path, "/api/link/publications/")
		switch status {
		case http.StatusNoContent:
			// The door's own bound: a 204 means the forward row is gone now.
			if slices.Contains(s.forwardHosts(l.id), s.host(name)) {
				s.failf("unpublish L%d %s answered 204 but the registry still holds its forward row", req.link, name)
			}
			if owner, err := s.fx.st.appLinkID(s.acct.ID, name); err != nil || owner == l.id {
				s.failf("unpublish L%d %s answered 204 but its apps row is still this link's (%q, %v)", req.link, name, owner, err)
			}
		case http.StatusUnauthorized, http.StatusServiceUnavailable:
		default:
			s.failf("unpublish L%d %s answered %d %s", req.link, name, status, body)
		}
	case req.path == "/api/link/rotate":
		switch status {
		case http.StatusOK:
			var out map[string]string
			if err := json.Unmarshal([]byte(body), &out); err != nil || out["token"] == "" {
				s.failf("rotate L%d answered 200 without a token: %s", req.link, body)
				break
			}
			l.old = append(l.old, l.token)
			l.token = out["token"]
		case http.StatusUnauthorized, http.StatusServiceUnavailable:
		default:
			s.failf("rotate L%d answered %d %s", req.link, status, body)
		}
	case req.method == http.MethodDelete && req.path == "/api/link":
		switch status {
		case http.StatusNoContent:
			// 204 only once the registry applied the revocation.
			if c := s.regChannel(l.id); c.ok && c.status != "revoked" {
				s.failf("unlink L%d answered 204 but the registry channel is %q", req.link, c.status)
			}
			if hosts := s.forwardHosts(l.id); len(hosts) != 0 {
				s.failf("unlink L%d answered 204 but forward rows remain: %v", req.link, hosts)
			}
		case http.StatusAccepted, http.StatusUnauthorized, http.StatusServiceUnavailable:
		default:
			s.failf("unlink L%d answered %d %s", req.link, status, body)
		}
	default:
		if status >= 500 && status != http.StatusServiceUnavailable {
			s.failf("%s L%d %s %s answered %d %s", what, req.link, req.method, req.path, status, body)
		}
	}
	return status, body
}

// linkSimClient bounds every request, so a hung door reports its seed
// rather than running into the package timeout.
var linkSimClient = &http.Client{Timeout: 30 * time.Second}

// request sends one request to the console with bearer token.
func (s *consoleSim) request(method, path, token, body string) (int, string) {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, s.fx.ts.URL+path, rdr)
	if err != nil {
		s.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := linkSimClient.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v\ntrace:\n  %s", method, path, err, strings.Join(s.trace, "\n  "))
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatalf("%s %s: read: %v", method, path, err)
	}
	return resp.StatusCode, string(out)
}

func (s *consoleSim) host(app string) string { return s.fx.srv.apexHost(s.acct.Sqid, app) }

// forwardHosts is the hosts of linkID's forward rows in the registry.
func (s *consoleSim) forwardHosts(linkID string) []string {
	rows, err := s.reg.consoleRegistry.LinkForwards(linkID)
	if err != nil {
		s.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Host)
	}
	return out
}

// regChannel reads linkID's link_channels row straight from the registry
// file: status, token hash, account and generation.
type simChannel struct {
	status, hash, account string
	gen                   int64
	ok                    bool
}

func (s *consoleSim) regChannel(linkID string) simChannel {
	db, err := sql.Open("sqlite", "file:"+s.fx.regPath+"?mode=ro")
	if err != nil {
		s.t.Fatal(err)
	}
	defer db.Close()
	var c simChannel
	err = db.QueryRow(`SELECT status, token_hash, account, generation FROM link_channels WHERE link_id = ?`, linkID).
		Scan(&c.status, &c.hash, &c.account, &c.gen)
	if errors.Is(err, sql.ErrNoRows) {
		return c
	}
	if err != nil {
		s.t.Fatal(err)
	}
	c.ok = true
	return c
}

var simNames = []string{"shop", "blog", "news"}

// step runs one random step.
func (s *consoleSim) step(rng *rand.Rand) {
	if len(s.links) == 0 {
		s.mint()
		return
	}
	li := rng.Intn(len(s.links))
	l := s.links[li]
	name := simNames[rng.Intn(len(simNames))]
	switch r := rng.Intn(100); {
	case r < 22: // publish
		s.send(simReq{li, http.MethodPost, "/api/link/publications", `{"app":"` + name + `"}`}, "publish")
	case r < 37: // unpublish
		s.send(simReq{li, http.MethodDelete, "/api/link/publications/" + name, ""}, "unpublish")
	case r < 45: // rotate
		s.send(simReq{li, http.MethodPost, "/api/link/rotate", ""}, "rotate")
	case r < 50: // unlink
		s.send(simReq{li, http.MethodDelete, "/api/link", ""}, "unlink")
	case r < 55: // read the link (linkRoute syncs first)
		s.send(simReq{li, http.MethodGet, "/api/link", ""}, "get")
	case r < 63: // retry the last request that did not succeed
		if s.last == nil {
			s.logf("retry: nothing to retry")
			return
		}
		s.send(*s.last, "retry")
	case r < 73: // a linkSyncLoop tick
		err := s.fx.srv.linkSyncPass(context.Background())
		hits := s.reg.drainHits()
		s.logf("tick -> %v faults=%v", err, hits)
		s.stats["ticks"]++
		s.stats["registry faults hit"] += len(hits)
	case r < 88: // arm a registry write failure
		m := simFaultMethods[rng.Intn(len(simFaultMethods))]
		ft := simFault{after: s.lostReply && rng.Intn(2) == 0, left: 1}
		if rng.Intn(5) == 0 {
			ft.left = 1 + len(linkSyncRetryBackoff) // outlasts a door's own retries
		}
		s.reg.arm(m, ft)
		s.logf("fault %s after=%v x%d", m, ft.after, ft.left)
	case r < 92: // a rotated-away token is refused at every door
		if len(l.old) == 0 {
			s.logf("stale L%d: no old token", li)
			return
		}
		tok := l.old[rng.Intn(len(l.old))]
		for _, d := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/link", ""},
			{http.MethodPost, "/api/link/publications", `{"app":"` + name + `"}`},
			{http.MethodDelete, "/api/link/publications/" + name, ""},
			{http.MethodPost, "/api/link/rotate", ""},
			{http.MethodDelete, "/api/link", ""},
		} {
			status, body := s.request(d.method, d.path, tok, d.body)
			if status != http.StatusUnauthorized {
				s.failf("stale token of L%d at %s %s answered %d %s, want 401", li, d.method, d.path, status, body)
			}
		}
		s.logf("stale L%d: refused at every door faults=%v", li, s.reg.drainHits())
	default: // another link
		if len(s.links) < 3 {
			s.mint()
		} else {
			s.logf("mint: already three links")
		}
	}
}

// settle clears every fault and runs three linkSyncLoop ticks.
func (s *consoleSim) settle() {
	s.reg.clear()
	for i := 0; i < 3; i++ {
		if err := s.fx.srv.linkSyncPass(context.Background()); err != nil {
			s.failf("tick %d with no faults: %v", i+1, err)
		}
	}
	s.logf("settle: three ticks, no faults")
}

// check compares the registry with the state the console database derives,
// link by link.
func (s *consoleSim) check() {
	need, err := s.fx.st.linksNeedingSync()
	if err != nil {
		s.t.Fatal(err)
	}
	holding, err := s.fx.st.revokedLinksHoldingApps()
	if err != nil {
		s.t.Fatal(err)
	}
	auth, err := s.reg.consoleRegistry.LinkChannelAuth()
	if err != nil {
		s.t.Fatal(err)
	}
	owners, err := s.reg.consoleRegistry.LinkOwners()
	if err != nil {
		s.t.Fatal(err)
	}
	for i, l := range s.links {
		row, err := s.fx.st.linkRow(context.Background(), l.id)
		if err != nil || row == nil {
			s.t.Fatalf("L%d: links row %v %v", i, row, err)
		}
		if slices.Contains(need, l.id) {
			s.failf("L%d: still needs a sync after three ticks", i)
		}
		if slices.Contains(holding, l.id) {
			s.failf("L%d: revoked, and still holds apps rows after three ticks", i)
		}
		ch := s.regChannel(l.id)
		hosts := s.forwardHosts(l.id)
		apps, err := s.fx.st.LinkedApps(l.id)
		if err != nil {
			s.t.Fatal(err)
		}
		_, inAuth := auth[registry.LinkChannelName(l.id)]
		if !row.RevokedAt.IsZero() {
			if ch.ok && ch.status != "revoked" {
				s.failf("L%d: revoked on the console, registry channel %q", i, ch.status)
			}
			if inAuth || owners[l.id] != "" {
				s.failf("L%d: revoked on the console, yet in LinkChannelAuth or LinkOwners", i)
			}
			if len(hosts) != 0 {
				s.failf("L%d: revoked on the console, registry forward rows %v", i, hosts)
			}
			if len(apps) != 0 {
				s.failf("L%d: revoked on the console, apps rows %v", i, apps)
			}
			if _, ok := s.fx.st.CLIPrincipal(l.token, time.Now()); ok {
				s.failf("L%d: revoked, yet its last token resolves", i)
			}
			continue
		}
		switch {
		case !ch.ok || ch.status != "active":
			s.failf("L%d: live on the console, registry channel %+v", i, ch)
		case ch.hash != row.tokenHash:
			s.failf("L%d: registry hash %s, console's current hash %s", i, ch.hash, row.tokenHash)
		case ch.gen != row.generation:
			s.failf("L%d: registry generation %d, console's %d", i, ch.gen, row.generation)
		case ch.account != s.acct.Sqid || owners[l.id] != s.acct.Sqid:
			s.failf("L%d: registry account %q (owners %q), want %q", i, ch.account, owners[l.id], s.acct.Sqid)
		case auth[registry.LinkChannelName(l.id)] != row.tokenHash:
			s.failf("L%d: LinkChannelAuth hash is not the current one", i)
		}
		if ch.hash != hashToken(l.token) {
			s.failf("L%d: the registry hash is not the hash of the token the home holds", i)
		}
		for _, old := range l.old {
			if _, ok := s.fx.st.CLIPrincipal(old, time.Now()); ok {
				s.failf("L%d: a rotated-away token resolves", i)
			}
		}
		var want []string
		for _, a := range apps {
			want = append(want, s.host(a.App))
		}
		slices.Sort(want)
		got := slices.Clone(hosts)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			s.failf("L%d: registry forward rows %v, live publications %v", i, got, want)
		}
		rows, err := s.reg.consoleRegistry.LinkForwards(l.id)
		if err != nil {
			s.t.Fatal(err)
		}
		for _, rt := range rows {
			if rt.Account != s.acct.Sqid || rt.Host != s.host(rt.App) || rt.Region != registry.LinkPlacementPrefix+l.id {
				s.failf("L%d: forward row %+v does not name its publication", i, rt)
			}
		}
	}
}

// cleanup unlinks every link the seed left live, with no faults, so the
// next seed on the fixture starts from nothing.
func (s *consoleSim) cleanup() {
	s.reg.clear() // a failing seed may stop with a fault armed
	ctx := context.Background()
	for _, l := range s.links {
		link, err := s.fx.st.LinkByID(l.id)
		if err != nil || link == nil {
			s.t.Fatalf("cleanup %s: %v %v", l.id, link, err)
		}
		if link.RevokedAt.IsZero() {
			if err := s.fx.srv.unlink(ctx, link, "linksim"); err != nil {
				s.t.Fatalf("cleanup unlink %s: %v", l.id, err)
			}
		}
		if hosts := s.forwardHosts(l.id); len(hosts) != 0 {
			s.t.Fatalf("cleanup %s: forward rows %v", l.id, hosts)
		}
		if apps, _ := s.fx.st.LinkedApps(l.id); len(apps) != 0 {
			s.t.Fatalf("cleanup %s: apps rows %v", l.id, apps)
		}
	}
}

func newConsoleSimFixture(t *testing.T) (*consoleFixture, *simFaultReg, *Account) {
	fx := newLinkFixture(t, "tunnel.example.com")
	reg := &simFaultReg{consoleRegistry: linkRegistryOf(t, fx), armed: map[string]simFault{}}
	fx.srv.linkRegistry = func() (consoleRegistry, error) { return reg, nil }
	return fx, reg, linkOpsAccount(t, fx)
}

// TestLinkSimServingSide runs the serving-side simulation.
func TestLinkSimServingSide(t *testing.T) {
	// A door's own retries back off 50, 150 and 400 ms; the sequence does
	// not need the waits, only the retries.
	saved := linkSyncRetryBackoff
	linkSyncRetryBackoff = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { linkSyncRetryBackoff = saved })

	seeds, one := linkSimSeeds(t, linkSimDefaultSeeds)
	lostReply := os.Getenv("LINKSIM_LOST_REPLY") == "1"
	maxSteps := linkSimSteps(t, 40)
	var fx *consoleFixture
	var reg *simFaultReg
	var acct *Account
	start := time.Now()
	failed := 0
	stats := map[string]int{}
	for i, seed := range seeds {
		if one || i%linkSimBatch == 0 {
			fx, reg, acct = newConsoleSimFixture(t)
		}
		rng := rand.New(rand.NewSource(seed))
		s := &consoleSim{t: t, fx: fx, reg: reg, acct: acct, lostReply: lostReply, stats: stats}
		// Link IDs from the seed, not crypto/rand: linksNeedingSync and
		// so every tick work in link ID order, and a one-shot fault must
		// hit the same link when the seed is replayed.
		minted := 0
		fx.st.linkIDs = func() (string, error) {
			minted++
			return fmt.Sprintf("%08x%04x", uint32(seed), minted), nil
		}
		s.logf("seed %d", seed)
		s.mint()
		s.mint()
		n := 1 + rng.Intn(maxSteps)
		for j := 0; j < n && len(s.fails) == 0; j++ {
			s.step(rng)
		}
		if len(s.fails) == 0 {
			s.settle()
			s.check()
		}
		if len(s.fails) != 0 {
			failed++
			t.Errorf("seed %d failed. Reproduce with LINKSIM_SEED=%d (alone, fresh fixture); if that passes, the failure "+
				"depends on the seeds before it on the shared fixture: LINKSIM_SEEDS=%d.\n%s\n\ntrace:\n  %s",
				seed, seed, seed, strings.Join(s.fails, "\n"), strings.Join(s.trace, "\n  "))
			if failed == linkSimMaxFailedSeeds {
				t.FailNow()
			}
		}
		s.cleanup()
	}
	t.Logf("%d seeds, up to %d steps each, in %s; exercised:\n%s", len(seeds), maxSteps,
		time.Since(start).Round(time.Millisecond), linkSimStats(stats))
	if !one && len(seeds) >= linkSimDefaultSeeds {
		// A full run that reached none of these proves nothing.
		for _, k := range []string{"registry faults hit", "DELETE /api/link 202", "DELETE /api/link 204",
			"POST /api/link/publications 201", "POST /api/link/rotate 200", "ticks"} {
			if stats[k] == 0 {
				t.Errorf("coverage: %d seeds never reached %q", len(seeds), k)
			}
		}
		unpublished := 0
		for k, n := range stats {
			if strings.HasPrefix(k, "DELETE /api/link/publications/") && strings.HasSuffix(k, " 204") {
				unpublished += n
			}
		}
		if unpublished == 0 {
			t.Errorf("coverage: %d seeds never unpublished anything", len(seeds))
		}
	}
}

// linkSimStats renders a run's counts, one per line, sorted.
func linkSimStats(stats map[string]int) string {
	keys := make([]string, 0, len(stats))
	for k := range stats {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "  %6d  %s\n", stats[k], k)
	}
	return b.String()
}
