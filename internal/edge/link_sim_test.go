package edge

// Linked deployments slice 1, Task 11: the revocation invariant on the hub
// side, checked by seeded random sequences.
//
// The hub registry is the contract: the serving console writes it, and the
// hub follows it on reload. Each sequence interleaves registry mutations as
// any writer could make them (a channel put at a higher or a stale
// generation, sometimes for another account; a revocation; a link forward
// row put or deleted) with homes dialling the hub with the current token, an
// older one or a made-up one, dials whose registration is overtaken by a
// mutation and a reload between authentication and publication (afterAuth),
// homes that go away, visitor requests, and reloads, some of which fail
// part-way (an error from the reload's afterRead or beforePublish point,
// the error returns before and after the channel credentials apply).
//
// The contract checked after the sequence and one reload, in two halves:
//
//   - Credentials, after that one reload whether or not it completed: no
//     channel is connected on a hash that is not the registry's active one
//     for its link (so nothing revoked or rotated away stays connected), and
//     every visitor request that reaches a home went down a connection on
//     its link's active hash. Reload applies the link credentials before
//     any other read or hook, so a reload that fails later still applies
//     them.
//   - Rows, after a reload that completes: a visitor request reaches a home
//     only for a link forward row the registry holds, on that home's link,
//     owned by the row's account; and, for liveness, an admitted row whose
//     link has a live connection on its current hash does reach that home.
//     The bound for retiring a row is the next reload that completes, since
//     only a completed reload publishes the routing map; until then the
//     home refuses a request for a name it no longer publishes, per request
//     (Task 8), and every unpublish starts at the home. When the one
//     reload fails, the simulation runs the next reload, which completes,
//     and checks both halves again.
//
// What it found: a reload that failed after its registry reads left a
// revoked or rotated-away home connected and served until a reload
// completed, since the credentials were applied only at the end of a
// successful reload. Reload now applies the link credentials first
// (TunnelHub.SetLinkAuth); hubSimRegressionSeeds and
// TestLinkRevocationSurvivesAFailedReload keep the finding.
//
// The whole hub is real: the registry, Edge.Reload, the TunnelHub and its
// registration path, and the visitor path through Edge.ServeHTTP to
// linkProxy. A home is a registration made by hand over TCP (the
// tunnelclient's own serving loop on the hijacked connection) whose handler
// records what reached it.
//
// Seeds: LINKSIM_SEEDS=n runs n seeds (default linkSimDefaultSeeds),
// LINKSIM_SEED=s runs seed s alone in a fresh hub (the reproduction of a
// failure, which prints its seed and trace). LINKSIM_STEPS caps the steps
// per seed.

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

const (
	linkSimDefaultSeeds   = 500
	linkSimBatch          = 50
	linkSimMaxFailedSeeds = 3
)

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

var errHubSimReload = errors.New("linksim: injected reload failure")

// hubSimBound bounds a registration's answer and a visitor request, so a
// regression that hangs reports its seed instead of reaching the package
// timeout.
const hubSimBound = 10 * time.Second

var hubSimClient = &http.Client{Timeout: hubSimBound}

// hubSim is one hub and the seed running on it.
type hubSim struct {
	t       *testing.T
	hub     *Edge
	reg     *registry.Registry
	regPath string
	url     string
	seed    int64
	links   []*hubSimLink
	homes   []*hubSimHome
	trace   []string
	fails   []string
	// reloadFault, when set, is where the next reload fails: "afterRead"
	// or "beforePublish". One reload only.
	reloadFault string
	tokens      int
	stats       map[string]int // what the run exercised, summed over seeds
}

// hubSimLink is one link of the seed: its ID and every token any writer
// has put for it (the newest last).
type hubSimLink struct {
	id     string
	tokens []string
}

// hubSimHome is one registration made by hand: the link and token it
// dialled with, its connection, and what reached it.
type hubSimHome struct {
	n      int
	link   int
	token  string
	conn   net.Conn
	local  string
	done   chan struct{}
	mu     sync.Mutex
	served []string // Carlos-Link-App of each request that reached it
}

func (h *hubSimHome) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.served = append(h.served, strings.Join(r.Header.Values(tunnelclient.LinkAppHeader), ","))
	h.mu.Unlock()
	w.Header().Set("X-Sim-Home", strconv.Itoa(h.n))
	io.WriteString(w, "home")
}

func (h *hubSimHome) ended() bool {
	select {
	case <-h.done:
		return true
	default:
		return false
	}
}

func (s *hubSim) logf(format string, args ...any) {
	s.trace = append(s.trace, fmt.Sprintf(format, args...))
}

func (s *hubSim) failf(format string, args ...any) {
	s.fails = append(s.fails, fmt.Sprintf(format, args...))
}

var hubSimNames = []string{"shop", "blog", "news"}

// host is the public hostname of name in the seed (distinct per seed, so
// seeds sharing a hub never share a row).
func (s *hubSim) host(name string) string {
	return fmt.Sprintf("%s-%d.%s.apps.example.com", name, s.seed, fwdOwner)
}

func (s *hubSim) newToken(li int) string {
	s.tokens++
	return fmt.Sprintf("tok-%d-%d-%d", s.seed, li, s.tokens)
}

// hubSimChannel is a link's link_channels row, read straight from the file.
type hubSimChannel struct {
	ok                    bool
	status, hash, account string
	gen                   int64
}

func (s *hubSim) channel(id string) hubSimChannel {
	db, err := sql.Open("sqlite", "file:"+s.regPath+"?mode=ro")
	if err != nil {
		s.t.Fatal(err)
	}
	defer db.Close()
	var c hubSimChannel
	err = db.QueryRow(`SELECT status, token_hash, account, generation FROM link_channels WHERE link_id = ?`, id).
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

// reload runs one hub reload, failing it at the armed point if one is.
func (s *hubSim) reload(why string) error {
	at := s.reloadFault
	s.reloadFault = ""
	fail := func(point string) func(uint64) error {
		return func(uint64) error {
			if at == point {
				return errHubSimReload
			}
			return nil
		}
	}
	s.hub.hooks = &reloadHooks{afterRead: fail("afterRead"), beforePublish: fail("beforePublish")}
	err := s.hub.Reload()
	s.hub.hooks = nil
	s.logf("%s: reload (fault %q) -> %v", why, at, err)
	if err != nil {
		s.stats["reloads failed at "+at]++
	} else {
		s.stats["reloads"]++
	}
	if err != nil && !errors.Is(err, errHubSimReload) {
		s.failf("reload: %v", err)
	}
	return err
}

// put writes a channel row for link li as a writer would, at generation
// gen with a fresh token, and checks the registry's one-writer rules.
func (s *hubSim) put(li int, gen int64, account, why string) {
	l := s.links[li]
	before := s.channel(l.id)
	tok := s.newToken(li)
	applied, err := s.reg.PutLinkChannel(registry.LinkChannel{LinkID: l.id, Account: account,
		TokenHash: sha256Hex(tok), Status: "active", Generation: uint64(gen)})
	s.logf("%s L%d gen %d account %s token %s -> applied %v %v (stored %+v)", why, li, gen, account, tok, applied, err, before)
	if err != nil {
		s.failf("PutLinkChannel L%d: %v", li, err)
		return
	}
	want := !before.ok || (before.status != "revoked" && gen > before.gen)
	if applied != want {
		s.failf("PutLinkChannel L%d gen %d over %+v applied %v, want %v", li, gen, before, applied, want)
	}
	if applied {
		l.tokens = append(l.tokens, tok)
	}
}

// dial registers a home for link li with token. With race set, a mutation
// and a reload land between the hub's authentication of it and its
// publication. It waits until the hub has published the connection or
// closed it.
func (s *hubSim) dial(li int, token string, race func()) {
	l := s.links[li]
	name := registry.LinkChannelName(l.id)
	// raced is closed once race has run inside the hub's registration.
	raced := make(chan struct{})
	if race != nil {
		var once sync.Once
		s.hub.tunnels.afterAuth = func(n string) {
			if n == name {
				once.Do(func() {
					race()
					close(raced)
				})
			}
		}
		defer func() { s.hub.tunnels.afterAuth = nil }()
	}
	u, err := url.Parse(s.url)
	if err != nil {
		s.t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, hubSimBound)
	if err != nil {
		s.t.Fatal(err)
	}
	req := tunnelReq(name, token)
	req.Host = s.hub.tunnels.Host()
	req.Header.Set(tunnelclient.CapsHeader, tunnelclient.CapUpgrade)
	if err := req.Write(conn); err != nil {
		s.t.Fatal(err)
	}
	// The registration's answer is bounded, so a hub that never answers
	// fails the seed (with its trace) rather than the package timeout.
	conn.SetDeadline(time.Now().Add(hubSimBound))
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		s.failf("registration %s: no answer: %v", name, err)
		return
	}
	conn.SetDeadline(time.Time{})
	if resp.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		s.logf("dial L%d token %s race=%v -> %d", li, token, race != nil, resp.StatusCode)
		s.stats[fmt.Sprintf("dials refused %d", resp.StatusCode)]++
		if resp.StatusCode != http.StatusUnauthorized {
			s.failf("dial L%d answered %d", li, resp.StatusCode)
		}
		return
	}
	h := &hubSimHome{n: len(s.homes), link: li, token: token, conn: conn, local: conn.LocalAddr().String(), done: make(chan struct{})}
	s.homes = append(s.homes, h)
	go func() {
		tunnelclient.ServeWith(&readerConn{Conn: conn, r: io.MultiReader(br, conn)}, tunnelclient.Mark(h), tunnelclient.DefaultLimits)
		close(h.done)
	}()
	if race != nil {
		select {
		case <-raced:
		case <-time.After(5 * time.Second):
			s.failf("dial L%d: the registration never reached its publication", li)
			return
		}
	}
	// The hub writes the 101 before it publishes the connection (or
	// refuses it at publication): wait for one or the other.
	deadline := time.Now().Add(5 * time.Second)
	for !s.published(h) && !h.ended() {
		if time.Now().After(deadline) {
			s.failf("dial L%d home %d: neither published nor closed after 5 s", li, h.n)
			return
		}
		time.Sleep(time.Millisecond)
	}
	s.logf("dial L%d token %s race=%v -> 101, home %d published=%v", li, token, race != nil, h.n, s.published(h))
	if s.published(h) {
		s.stats["dials published"]++
	} else {
		s.stats["dials refused at publication"]++
	}
	if race != nil {
		s.stats["dials overtaken between auth and publish"]++
	}
}

// published reports whether the hub's live connection for h's link is h's.
func (s *hubSim) published(h *hubSimHome) bool {
	tc := s.hub.tunnels.channel(registry.LinkChannelName(s.links[h.link].id))
	return tc != nil && tc.raw.RemoteAddr().String() == h.local
}

// visit sends a visitor's GET for host to the hub and reports which home
// answered (-1 for none) with the status.
func (s *hubSim) visit(host string) (home, status int) {
	req, err := http.NewRequest("GET", s.url+"/sim", nil)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Host = host
	resp, err := hubSimClient.Do(req)
	if err != nil {
		s.t.Fatalf("GET %s: %v", host, err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	home = -1
	if v := resp.Header.Get("X-Sim-Home"); v != "" {
		home, _ = strconv.Atoi(v)
	}
	return home, resp.StatusCode
}

// mutate makes one random registry mutation.
func (s *hubSim) mutate(rng *rand.Rand) {
	li := rng.Intn(len(s.links))
	l := s.links[li]
	name := hubSimNames[rng.Intn(len(hubSimNames))]
	c := s.channel(l.id)
	switch r := rng.Intn(100); {
	case r < 30: // a channel put at a higher generation
		account := fwdOwner
		if rng.Intn(10) == 0 {
			account = fwdOther
		}
		s.put(li, c.gen+1+int64(rng.Intn(2)), account, "put")
	case r < 45: // a stale or replayed channel put
		gen := int64(0)
		if c.gen > 0 {
			gen = rng.Int63n(c.gen + 1)
		}
		s.put(li, gen, fwdOwner, "stale put")
	case r < 55:
		moved, err := s.reg.RevokeLinkChannel(l.id)
		s.logf("revoke L%d -> %v %v", li, moved, err)
		if err != nil {
			s.failf("RevokeLinkChannel L%d: %v", li, err)
		}
	case r < 82: // a link forward row put
		account := c.account
		if account == "" || rng.Intn(10) == 0 {
			account = fwdOther
		}
		err := s.reg.PutForward(registry.Route{Host: s.host(name), Kind: registry.KindForward, Slug: name, App: name,
			Account: account, Region: registry.LinkPlacementPrefix + l.id, Channel: "production"})
		s.logf("forward put L%d %s account %s -> %v", li, name, account, err)
	default:
		deleted, err := s.reg.DeleteLinkForward(s.host(name), l.id)
		s.logf("forward delete L%d %s -> %v %v", li, name, deleted, err)
	}
}

// step runs one random step.
func (s *hubSim) step(rng *rand.Rand) {
	switch r := rng.Intn(100); {
	case r < 40:
		s.mutate(rng)
	case r < 66: // a home dials; some registrations are overtaken
		li := rng.Intn(len(s.links))
		l := s.links[li]
		var token string
		switch k := rng.Intn(10); {
		case k < 6 && len(l.tokens) > 0:
			token = l.tokens[len(l.tokens)-1]
		case k < 9 && len(l.tokens) > 1:
			token = l.tokens[rng.Intn(len(l.tokens)-1)]
		default:
			token = fmt.Sprintf("made-up-%d", rng.Int63())
		}
		var race func()
		if r >= 60 {
			race = func() {
				s.mutate(rng)
				if rng.Intn(3) == 0 {
					s.reloadFault = []string{"afterRead", "beforePublish"}[rng.Intn(2)]
				}
				s.reload("between auth and publish")
			}
		}
		s.dial(li, token, race)
	case r < 78:
		if rng.Intn(3) == 0 {
			s.reloadFault = []string{"afterRead", "beforePublish"}[rng.Intn(2)]
		}
		s.reload("reload")
	case r < 92:
		host := s.host(hubSimNames[rng.Intn(len(hubSimNames))])
		home, status := s.visit(host)
		s.logf("visit %s -> %d home %d", host, status, home)
		if home >= 0 {
			s.stats["visits reaching a home"]++
		} else {
			s.stats[fmt.Sprintf("visits answered %d by the hub", status)]++
		}
	default: // a home goes away
		if len(s.homes) == 0 {
			return
		}
		h := s.homes[rng.Intn(len(s.homes))]
		h.conn.Close()
		<-h.done
		s.logf("home %d (L%d) went away", h.n, h.link)
	}
}

// check is the invariant after the last reload. loaded is whether that
// reload completed: the row half and the liveness check need it.
//
// The credential half is asserted unconditionally: after any reload, even
// one that failed, since Reload applies the link credentials first
// (TunnelHub.SetLinkAuth), no connection is on a hash that is not its
// link's active one, and no visitor request goes down such a connection.
// The row half (a request is dialled only for a row the registry holds,
// on the right link, owned by the row's account) and liveness are asserted
// only after a reload that completes: they need the new routing map, which
// only a completed reload publishes. After a failed one, a row deleted
// from, or moved off, a link whose connection is current still routes down
// that connection until the next reload that completes (Edge.Watch retries
// every 2 s); the home refuses such a request itself (its per-request
// published-set check, Task 8), and every unpublish starts at the home.
// The caller then runs that next reload and checks again with loaded set.
func (s *hubSim) check(loaded bool) {
	auth, err := s.reg.LinkChannelAuth()
	if err != nil {
		s.t.Fatal(err)
	}
	owners, err := s.reg.LinkOwners()
	if err != nil {
		s.t.Fatal(err)
	}
	// No channel is connected on a hash that is not the registry's active
	// one for its link.
	for _, h := range s.homes {
		if !s.published(h) {
			continue
		}
		s.stats["connections live at a check"]++
		l := s.links[h.link]
		active, ok := auth[registry.LinkChannelName(l.id)]
		if !ok || active != sha256Hex(h.token) {
			s.failf("home %d is connected for L%d on token %s; the registry's active hash is %q (active=%v)",
				h.n, h.link, h.token, active, ok)
		}
	}
	// A visitor request reaches a home only for a row the registry holds.
	for _, name := range hubSimNames {
		host := s.host(name)
		rt, err := s.reg.Get(host)
		if err != nil {
			s.t.Fatal(err)
		}
		before := make([]int, len(s.homes))
		for i, h := range s.homes {
			h.mu.Lock()
			before[i] = len(h.served)
			h.mu.Unlock()
		}
		home, status := s.visit(host)
		reached := -1
		for i, h := range s.homes {
			h.mu.Lock()
			if len(h.served) > before[i] {
				reached = i
				if got := h.served[len(h.served)-1]; got != name {
					s.failf("visit %s reached home %d naming %q, want %q", host, i, got, name)
				}
			}
			h.mu.Unlock()
		}
		if reached != home {
			s.failf("visit %s: X-Sim-Home %d but home %d recorded it", host, home, reached)
		}
		var rowLink = -1
		if rt != nil && rt.IsForward() {
			if id, ok := registry.LinkPlacement(rt.Region); ok {
				for i, l := range s.links {
					if l.id == id {
						rowLink = i
					}
				}
			}
		}
		if reached >= 0 {
			s.stats["check visits reaching a home"]++
			h := s.homes[reached]
			l := s.links[h.link]
			switch {
			case auth[registry.LinkChannelName(l.id)] != sha256Hex(h.token):
				s.failf("visit %s went down home %d, connected on a hash that is not L%d's active one", host, reached, h.link)
			case !loaded:
				// The row half waits on a reload that completes (see
				// check's comment).
			case rowLink < 0:
				s.failf("visit %s reached home %d (L%d) but the registry holds no link row for it (%+v)", host, reached, h.link, rt)
			case rowLink != h.link:
				s.failf("visit %s reached home %d of L%d, but the registry's row is L%d's", host, reached, h.link, rowLink)
			case owners[l.id] == "" || owners[l.id] != rt.Account:
				s.failf("visit %s reached L%d, whose registry owner is %q, for a row of account %q", host, h.link, owners[l.id], rt.Account)
			}
			continue
		}
		// Liveness: an admitted row with a live connection on the current
		// hash reaches that home.
		if loaded && rowLink >= 0 && rt.Account != "" && owners[s.links[rowLink].id] == rt.Account {
			for _, h := range s.homes {
				if h.link == rowLink && s.published(h) && !h.ended() &&
					auth[registry.LinkChannelName(s.links[rowLink].id)] == sha256Hex(h.token) {
					s.failf("visit %s (%d) reached no home, though L%d's row is admitted and home %d is live on its hash",
						host, status, rowLink, h.n)
				}
			}
		}
	}
	s.logf("check: done")
}

// cleanup revokes the seed's links, reloads, and closes its homes, so the
// next seed on the hub starts with no live link connection.
func (s *hubSim) cleanup() {
	for _, l := range s.links {
		if _, err := s.reg.RevokeLinkChannel(l.id); err != nil {
			s.t.Fatal(err)
		}
	}
	if err := s.hub.Reload(); err != nil {
		s.t.Fatal(err)
	}
	for _, h := range s.homes {
		h.conn.Close()
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			s.t.Fatalf("seed %d cleanup: home %d did not end", s.seed, h.n)
		}
	}
}

// hubSimFixture is a hub as newLinkScene builds one, with no links yet.
type hubSimFixture struct {
	hub     *Edge
	reg     *registry.Registry
	regPath string
	url     string
}

func newHubSimFixture(t *testing.T) hubSimFixture {
	t.Helper()
	regPath := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	hub, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.probers.Stop)
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	hub.EnableTunnels(NewTunnelHub(u.Hostname(), nil))
	if err := hub.Reload(); err != nil {
		t.Fatal(err)
	}
	return hubSimFixture{hub: hub, reg: reg, regPath: regPath, url: srv.URL}
}

// TestLinkSimHubSide runs the hub-side simulation.
func TestLinkSimHubSide(t *testing.T) {
	seeds, one := linkSimSeeds(t, linkSimDefaultSeeds)
	runHubSim(t, seeds, one, linkSimSteps(t, 40))
}

// hubSimRegressionSeeds failed before Reload applied the link credentials
// ahead of its other reads (TunnelHub.SetLinkAuth): each ends with a reload
// that fails after the credential read, which left a rotated-away (28,
// 130) or revoked (28, 73) home connected and served. They name sequences of
// this file's generator: a change to it changes what they replay.
var hubSimRegressionSeeds = []int64{28, 73, 130}

// TestLinkSimHubSideRegressions runs the seeds that found a violation, each
// on a fresh hub, with the step count they were found with.
func TestLinkSimHubSideRegressions(t *testing.T) {
	runHubSim(t, hubSimRegressionSeeds, true, 40)
}

// runHubSim runs seeds, on a fresh hub for each when fresh is set and on
// one hub per linkSimBatch seeds otherwise.
func runHubSim(t *testing.T, seeds []int64, fresh bool, maxSteps int) {
	// The hub test (HubArmed) for every fixture of the run.
	t.Setenv("CARLOS_TUNNEL_HOST", "127.0.0.1")
	t.Setenv("CARLOS_FLEET", "")
	var fx hubSimFixture
	start := time.Now()
	failed := 0
	stats := map[string]int{}
	for i, seed := range seeds {
		if fresh || i%linkSimBatch == 0 {
			fx = newHubSimFixture(t)
		}
		rng := rand.New(rand.NewSource(seed))
		s := &hubSim{t: t, hub: fx.hub, reg: fx.reg, regPath: fx.regPath, url: fx.url, seed: seed, stats: stats}
		s.logf("seed %d", seed)
		nLinks := 1 + rng.Intn(3)
		for k := 0; k < nLinks; k++ {
			s.links = append(s.links, &hubSimLink{id: fmt.Sprintf("%08x%04x", seed, k)})
			s.put(k, 1, fwdOwner, "link")
		}
		// Each name starts published on one of the links.
		for i, name := range hubSimNames {
			l := s.links[rng.Intn(len(s.links))]
			err := s.reg.PutForward(registry.Route{Host: s.host(name), Kind: registry.KindForward, Slug: name, App: name,
				Account: fwdOwner, Region: registry.LinkPlacementPrefix + l.id, Channel: "production"})
			if err != nil {
				t.Fatalf("seed %d: forward row %d: %v", seed, i, err)
			}
		}
		s.reload("start")
		n := 1 + rng.Intn(maxSteps)
		for j := 0; j < n && len(s.fails) == 0; j++ {
			s.step(rng)
		}
		if len(s.fails) == 0 {
			// One reload, which may itself fail part-way.
			if rng.Intn(4) == 0 {
				s.reloadFault = []string{"afterRead", "beforePublish"}[rng.Intn(2)]
			}
			err := s.reload("final")
			s.check(err == nil)
			if err != nil && len(s.fails) == 0 {
				// The next reload completes: now the whole invariant.
				s.reload("after the failed one")
				s.check(true)
			}
		}
		if len(s.fails) != 0 {
			failed++
			t.Errorf("seed %d failed. Reproduce with LINKSIM_SEED=%d (alone, fresh hub); if that passes, the failure "+
				"depends on the seeds before it on the shared hub: LINKSIM_SEEDS=%d.\n%s\n\ntrace:\n  %s",
				seed, seed, seed, strings.Join(s.fails, "\n"), strings.Join(s.trace, "\n  "))
			if failed == linkSimMaxFailedSeeds {
				t.FailNow()
			}
		}
		s.cleanup()
	}
	t.Logf("%d seeds, up to %d steps each, in %s; exercised:\n%s", len(seeds), maxSteps,
		time.Since(start).Round(time.Millisecond), linkSimStats(stats))
	if !fresh && len(seeds) >= linkSimDefaultSeeds {
		// A full run that reached none of these proves nothing.
		for _, k := range []string{"visits reaching a home", "check visits reaching a home", "connections live at a check",
			"dials published", "dials refused at publication", "dials overtaken between auth and publish",
			"reloads failed at afterRead", "reloads failed at beforePublish"} {
			if stats[k] == 0 {
				t.Errorf("coverage: %d seeds never reached %q", len(seeds), k)
			}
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

// TestLinkRevocationSurvivesAFailedReload is the regression seeds' finding
// as one fixed scene: a home connected on its link's token; the link is
// revoked (or rotated) in the registry; the next reload fails after its
// registry reads. The home's connection is closed anyway, and its token is
// refused, by that failed reload.
func TestLinkRevocationSurvivesAFailedReload(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, s linkScene)
	}{
		{"revoked", func(t *testing.T, s linkScene) {
			if _, err := s.reg.RevokeLinkChannel(linkTestID); err != nil {
				t.Fatal(err)
			}
		}},
		{"rotated", func(t *testing.T, s linkScene) { putLinkChannel(t, s.reg, fwdOwner, linkTestTokB, 2) }},
	} {
		for _, point := range []string{"afterRead", "beforePublish"} {
			t.Run(tc.name+"/"+point, func(t *testing.T) {
				s := newLinkScene(t, nil, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
				home := &linkHome{body: "home"}
				a := dialByHand(t, s, linkTestName, linkTestTok, home)
				if a.status != http.StatusSwitchingProtocols {
					t.Fatalf("registration = %d, want 101", a.status)
				}
				waitForTunnelState(t, s.hub.tunnels, linkTestName, "connected", e2eReconnectBound)

				tc.change(t, s)
				fail := func(at string) func(uint64) error {
					return func(uint64) error {
						if at == point {
							return errHubSimReload
						}
						return nil
					}
				}
				s.hub.hooks = &reloadHooks{afterRead: fail("afterRead"), beforePublish: fail("beforePublish")}
				if err := s.hub.Reload(); !errors.Is(err, errHubSimReload) {
					t.Fatalf("Reload = %v, want the injected failure", err)
				}
				s.hub.hooks = nil
				waitClosed(t, a.done, "the connection on the old credential")
				if c := s.hub.tunnels.channel(linkTestName); c != nil {
					t.Fatalf("%s still has a live connection", linkTestName)
				}
				if again := dialByHand(t, s, linkTestName, linkTestTok, home); again.status != http.StatusUnauthorized {
					t.Fatalf("redial with the old token = %d, want 401", again.status)
				}
				if resp, body := linkDo(t, s.url, linkTestHost, "/", nil); resp.StatusCode == http.StatusOK || body == "home" {
					t.Fatalf("GET after the failed reload = %d %q, want no answer from the home", resp.StatusCode, body)
				}
				if got := home.requests(); len(got) != 0 {
					t.Fatalf("the home was dialled %d times after its credential went", len(got))
				}
			})
		}
	}
}
