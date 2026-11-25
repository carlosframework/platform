package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

var managedTestSeed = []byte("#!/bin/false\nmanaged seed for tests\n")

// managedBootConfig gives a fixture what freezing a box's boot needs.
func managedBootConfig(t *testing.T, s *Server) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.Key, s.cfg.ReleasePub = priv, pub
	s.cfg.Origin = "https://console.example.com"
	s.cfg.TunnelHost = "tunnel.example.com"
	managedSeedStable(t, s, "v0.34.0", managedTestSeed)
}

// managedSeedStable stores seed as version v's linux-arm64 artifact and
// promotes v to stable.
func managedSeedStable(t *testing.T, s *Server, v string, seed []byte) {
	t.Helper()
	ctx := context.Background()
	sum := sha256.Sum256(seed)
	key := release.SystemArtifactKey(v, managedboot.SeedArtifactPlatform)
	_, etag, _ := s.cfg.Releases.Get(ctx, key)
	if _, err := s.cfg.Releases.Put(ctx, key, seed, etag); err != nil {
		t.Fatal(err)
	}
	r := release.SystemRelease{Version: v, Source: "release:" + v, ReleaseTag: v, Artifacts: map[string]release.SystemArtifact{
		managedboot.SeedArtifactPlatform: {Key: key, SHA256: hex.EncodeToString(sum[:])},
		"linux-amd64":                    {Key: release.SystemArtifactKey(v, "linux-amd64"), SHA256: strings.Repeat("a", 64)},
	}}
	if _, err := release.PromoteSystem(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), "router", "stable", r, release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
}

func managedExpectedBoot(s *Server, v string, seed []byte) managedboot.Frozen {
	sum := sha256.Sum256(seed)
	return managedboot.Frozen{Format: managedboot.FormatV1, ConsoleOrigin: s.cfg.Origin, TunnelHost: s.cfg.TunnelHost, ReleasePubkey: base64.StdEncoding.EncodeToString(s.cfg.ReleasePub), SeedVersion: v, SeedKey: release.SystemArtifactKey(v, managedboot.SeedArtifactPlatform), SeedSHA256: hex.EncodeToString(sum[:])}
}

// bootRecorder records each Launch's user data and the box's persisted
// Boot at the moment of the call.
type bootRecorder struct {
	*compute.Fake
	t        *testing.T
	s        *Server
	mu       sync.Mutex
	userData []string
	atLaunch []managedboot.Frozen
}

func recordBoots(t *testing.T, s *Server) *bootRecorder {
	r := &bootRecorder{Fake: s.cfg.ManagedCompute.(*compute.Fake), t: t, s: s}
	s.cfg.ManagedCompute = r
	return r
}
func (r *bootRecorder) Launch(ctx context.Context, spec compute.LaunchSpec) (compute.Instance, error) {
	_, bs, err := r.s.store.ManagedFleet(context.Background(), "abc", "shop")
	r.mu.Lock()
	for _, b := range bs {
		if b.Label == spec.Identity.Label {
			r.atLaunch = append(r.atLaunch, b.Boot)
		}
	}
	r.userData = append(r.userData, spec.UserData)
	r.mu.Unlock()
	if err != nil {
		r.t.Error(err)
	}
	return r.Fake.Launch(ctx, spec)
}

func TestManagedBootFrozenAtLaunch(t *testing.T) {
	t.Run("frozen before launch", func(t *testing.T) {
		s, p, _, now := managedWorkerFixture(t)
		rec := recordBoots(t, s)
		want := managedExpectedBoot(s, "v0.34.0", managedTestSeed)
		b := workerStep(t, s, now)
		if b.State != "booting" && b.State != "launching" || b.Boot != want || p.Calls()["Launch"] != 1 {
			t.Fatalf("launch: %+v %v", b, p.Calls())
		}
		if len(rec.atLaunch) != 1 || rec.atLaunch[0] != want {
			t.Fatalf("Boot not durable before Launch: %+v", rec.atLaunch)
		}
		key, _, _ := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
		token, _ := deriveManagedEnrolToken(key, b.ClientToken)
		script, err := managedboot.RenderUserData(managedboot.LaunchInput{Frozen: want, Fleet: b.Fleet, Label: b.Label, Op: b.OpID, Token: token, Expires: b.EnrolExpires})
		if err != nil || rec.userData[0] != script {
			t.Fatalf("user data is not the frozen render: %v", err)
		}
		var raw string
		if err = s.store.db.QueryRow(`SELECT launch FROM managed_boxes`).Scan(&raw); err != nil || strings.Contains(raw, token) || strings.Contains(raw, "CARLOS_BOOT") {
			t.Fatal("token or user data stored", err)
		}
	})
	t.Run("one pointer read per pass", func(t *testing.T) {
		s, _ := managedPreparationFixture(t)
		setManagedHistoryIncomplete(t, s)
		r := managedReq("shop", "abc")
		r.Boxes = 3
		op, bs, _, err := s.reserveManagedFleet(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.prepareManagedFleet(context.Background(), op, bs); err != nil {
			t.Fatal(err)
		}
		st := countReadiness(s)
		p := s.cfg.ManagedCompute.(*compute.Fake)
		if err = s.RunManagedFleetsPass(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
		_, boxes, _ := s.store.ManagedFleet(context.Background(), "abc", "shop")
		if st.gets[release.SystemPointerKey("router", "stable")] != 1 || p.Calls()["Launch"] != 3 || len(boxes) != 3 {
			t.Fatalf("pointer reads %v launches %v", st.gets, p.Calls())
		}
		for _, b := range boxes {
			if b.Boot != boxes[0].Boot || b.Boot.IsZero() {
				t.Fatal("boxes of one pass froze different inputs")
			}
		}
	})
	for _, kind := range []string{"absent", "unsigned", "no-arm64", "bad-origin"} {
		t.Run("stable "+kind, func(t *testing.T) {
			s, p, b, now := managedWorkerFixture(t)
			ctx := context.Background()
			pointer := release.SystemPointerKey("router", "stable")
			switch kind {
			case "absent":
				_ = s.cfg.Releases.Delete(ctx, pointer)
			case "unsigned":
				_, etag, _ := s.cfg.Releases.Get(ctx, pointer)
				if _, err := s.cfg.Releases.Put(ctx, pointer, []byte(`{"payload":{},"sig":""}`), etag); err != nil {
					t.Fatal(err)
				}
			case "no-arm64":
				r := release.SystemRelease{Version: "v0.35.0", Source: "release:v0.35.0", ReleaseTag: "v0.35.0", Artifacts: map[string]release.SystemArtifact{"linux-amd64": {Key: release.SystemArtifactKey("v0.35.0", "linux-amd64"), SHA256: strings.Repeat("a", 64)}}}
				if _, err := release.PromoteSystem(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), "router", "stable", r, release.SystemPromoteOptions{}); err != nil {
					t.Fatal(err)
				}
			case "bad-origin":
				s.cfg.Origin = "http://console.example.com"
			}
			for _, at := range []time.Duration{0, time.Minute, 29 * time.Minute} {
				if got := workerStep(t, s, now.Add(at)); got.State != "reserved" || !got.Boot.IsZero() || !got.LaunchStartedAt.IsZero() {
					t.Fatalf("launched without frozen inputs: %+v", got)
				}
			}
			if p.Calls()["Launch"] != 0 {
				t.Fatal(p.Calls())
			}
			if got := workerStep(t, s, b.CreatedAt.Add(30*time.Minute)); got.State != "terminated" || got.LastError != "managed_preparation_timeout" || p.Calls()["Launch"] != 0 {
				t.Fatalf("deadline changed: %+v", got)
			}
		})
	}
	t.Run("recovery re-renders identically", func(t *testing.T) {
		s, p, _, now := managedWorkerFixture(t)
		rec := recordBoots(t, s)
		p.FailLaunch = errors.New("network")
		b := workerStep(t, s, now)
		if b.State != "launching" || len(rec.userData) != 1 {
			t.Fatalf("%+v", b)
		}
		managedSeedStable(t, s, "v0.35.0", []byte("newer seed"))
		s.cfg.Origin = "https://other.example.com"
		s.cfg.TunnelHost = "other-tunnel.example.com"
		s = restartManagedWorker(t, s)
		rec.s = s
		p.FailLaunch = nil
		b = workerStep(t, s, now.Add(time.Second))
		if p.Calls()["Launch"] != 2 || len(rec.userData) != 2 || rec.userData[1] != rec.userData[0] || b.CloudID == "" {
			t.Fatalf("recovery: %v %d", p.Calls(), len(rec.userData))
		}
	})
	t.Run("boot is immutable", func(t *testing.T) {
		s, _, _, now := managedWorkerFixture(t)
		b := workerStep(t, s, now)
		next := b
		next.Boot.SeedVersion = "v0.35.0"
		next.Boot.SeedKey = release.SystemArtifactKey("v0.35.0", managedboot.SeedArtifactPlatform)
		if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err == nil || ok {
			t.Fatal("boot change accepted")
		}
		next = b
		next.Boot = managedboot.Frozen{}
		if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err == nil || ok {
			t.Fatal("boot cleared")
		}
		// A box already launched without Boot cannot gain one later.
		s2, _, b2, now2 := managedWorkerFixture(t)
		b2 = workerAdvance(t, s2, b2, func(b *managedBox) {
			b.State = "launching"
			b.LaunchStartedAt = now2
			b.EnrolExpires = now2.Add(30 * time.Minute)
		})
		next = b2
		next.Boot = managedExpectedBoot(s2, "v0.34.0", managedTestSeed)
		if ok, err := s2.store.AdvanceManagedBox(context.Background(), b2, next); err == nil || ok {
			t.Fatal("late boot accepted")
		}
	})
	t.Run("launching without boot", func(t *testing.T) {
		s, p, b, now := managedWorkerFixture(t)
		workerAdvance(t, s, b, func(b *managedBox) {
			b.State = "launching"
			b.LaunchStartedAt = now
			b.EnrolExpires = now.Add(30 * time.Minute)
		})
		if _, err := s.managedLaunchRequest(workerBox(t, s)); err == nil {
			t.Fatal("zero Boot rendered")
		}
		got := workerStep(t, s, now.Add(time.Second))
		if p.Calls()["Launch"] != 0 || got.State != "failed" || got.LastError != "managed_boot_missing" {
			t.Fatalf("zero Boot launched: %+v %v", got, p.Calls())
		}
	})
}

func setManagedHistoryIncomplete(t *testing.T, s *Server) {
	t.Helper()
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
}

func seedHTTP(s *Server, body, ip string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/fleet/enrol/seed", strings.NewReader(body))
	r.RemoteAddr = ip + ":1234"
	w := httptest.NewRecorder()
	s.handleManagedSeed(w, r)
	return w
}
func seedBody(token string) string { return fmt.Sprintf(`{"token":%q}`, token) }

// managedSeedTestStore fails or holds seed reads.
type managedSeedTestStore struct {
	release.Store
	fail    bool
	hold    chan struct{}
	started chan struct{}
}

func (st *managedSeedTestStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if st.fail && strings.HasPrefix(key, "bootstrap/") {
		return nil, "", errors.New("store unavailable")
	}
	b, etag, err := st.Store.Get(ctx, key)
	if err != nil {
		return nil, "", err
	}
	if st.hold != nil && strings.HasPrefix(key, "bootstrap/") {
		st.started <- struct{}{}
		return &heldBody{Reader: bytes.NewReader(b), hold: st.hold, size: int64(len(b))}, etag, nil
	}
	return &heldBody{Reader: bytes.NewReader(b), size: int64(len(b))}, etag, nil
}

type heldBody struct {
	*bytes.Reader
	hold   chan struct{}
	size   int64
	once   sync.Once
	closed chan struct{}
	shut   sync.Once
}

// Read waits for hold before its first read; Close unblocks it, as closing
// a network body does.
func (h *heldBody) Read(p []byte) (int, error) {
	if h.hold != nil {
		var err error
		h.once.Do(func() {
			select {
			case <-h.hold:
			case <-h.closedCh():
				err = errors.New("body closed")
			}
		})
		if err != nil {
			return 0, err
		}
	}
	return h.Reader.Read(p)
}
func (h *heldBody) closedCh() chan struct{} {
	h.shut.Do(func() {
		if h.closed == nil {
			h.closed = make(chan struct{})
		}
	})
	return h.closed
}
func (h *heldBody) Close() error {
	ch := h.closedCh()
	select {
	case <-ch:
	default:
		close(ch)
	}
	return nil
}
func (h *heldBody) Size() int64 { return h.size }

// seedManagedFleet launches n boxes of one fleet and returns their tokens.
func seedManagedFleet(t *testing.T, n int) (*Server, []string) {
	t.Helper()
	ctx := context.Background()
	s, _ := managedPreparationFixture(t)
	setManagedHistoryIncomplete(t, s)
	r := managedReq("shop", "abc")
	r.Boxes = n
	op, bs, _, err := s.reserveManagedFleet(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.prepareManagedFleet(ctx, op, bs); err != nil {
		t.Fatal(err)
	}
	if err = s.RunManagedFleetsPass(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	_, boxes, err := s.store.ManagedFleet(ctx, "abc", "shop")
	if err != nil || len(boxes) != n {
		t.Fatal(len(boxes), err)
	}
	key, _, err := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	var tokens []string
	for _, b := range boxes {
		if b.State != "launching" && b.State != "booting" {
			t.Fatalf("%s: %s", b.Label, b.State)
		}
		token, _ := deriveManagedEnrolToken(key, b.ClientToken)
		tokens = append(tokens, token)
	}
	s.cli = newCLILimits()
	return s, tokens
}

// shortSeedStreams shortens the stream bound for one test.
func shortSeedStreams(t *testing.T, d time.Duration) {
	t.Helper()
	saved := managedSeedStreamTimeout
	managedSeedStreamTimeout = d
	t.Cleanup(func() { managedSeedStreamTimeout = saved })
}

// seedSlotsFree reports whether no seed stream holds a slot.
func seedSlotsFree() bool { return len(managedSeedStreams) == 0 }

func TestManagedSeedDoor(t *testing.T) {
	ctx := context.Background()
	t.Run("serves frozen seed without consuming", func(t *testing.T) {
		s, b, token, _ := enrolFixture(t)
		for _, state := range []string{"launching", "booting"} {
			if b.State != state {
				b = workerAdvance(t, s, b, func(b *managedBox) { b.State = state })
			}
			w := seedHTTP(s, seedBody(token), "192.0.2.10")
			if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), managedTestSeed) || w.Header().Get("Content-Length") != fmt.Sprint(len(managedTestSeed)) ||
				w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "application/octet-stream" {
				t.Fatalf("%s: %d %v %q", state, w.Code, w.Header(), w.Body.String())
			}
			managedNoToken(t, w, token)
		}
		if got := workerBox(t, s); !got.EnrolUsedAt.IsZero() || got.State != "booting" {
			t.Fatalf("seed consumed the token: %+v", got)
		}
		if w := enrolHTTP(s, enrolBody(token)); w.Code != 200 {
			t.Fatalf("enrol after seed: %d %s", w.Code, w.Body.String())
		}
		// The seed door follows the enrolment claim: a used token is refused.
		if w := seedHTTP(s, seedBody(token), "192.0.2.11"); w.Code != 403 {
			t.Fatalf("used token: %d", w.Code)
		}
	})
	t.Run("identical refusals", func(t *testing.T) {
		s, b, token, now := enrolFixture(t)
		ref := enrolHTTP(s, enrolBody(strings.Repeat("0", 64)))
		if ref.Code != 403 {
			t.Fatal(ref.Code)
		}
		for _, tok := range []string{strings.Repeat("0", 64), "unknown", ""} {
			w := seedHTTP(s, seedBody(tok), "192.0.2.12")
			if w.Code != 403 || w.Body.String() != ref.Body.String() || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%q: %d %q", tok, w.Code, w.Body.String())
			}
		}
		for name, at := range map[string]time.Time{"expired": b.EnrolExpires, "before launch": b.LaunchStartedAt.Add(-time.Second)} {
			if _, err := s.managedSeedFor(ctx, token, at); err != errManagedEnrolForbidden {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if f, err := s.managedSeedFor(ctx, token, now); err != nil || f != b.Boot {
			t.Fatalf("valid: %v", err)
		}
		used := workerAdvance(t, s, b, func(b *managedBox) { b.EnrolUsedAt = now })
		if _, err := s.managedSeedFor(ctx, token, now); err != errManagedEnrolForbidden || used.EnrolUsedAt.IsZero() {
			t.Fatal("used token served", err)
		}
		// A reservation that never launched has no seed.
		s2, _, b2, now2 := managedWorkerFixture(t)
		key, _, _ := openManagedEnrolKey(s2.cfg.AlertSealKeyPath)
		tok2, _ := deriveManagedEnrolToken(key, b2.ClientToken)
		s2.cli = newCLILimits()
		if _, err := s2.managedSeedFor(ctx, tok2, now2); err != errManagedEnrolForbidden {
			t.Fatal("reserved box served", err)
		}
		if w := seedHTTP(s2, seedBody(tok2), "192.0.2.13"); w.Code != 403 || w.Body.String() != ref.Body.String() {
			t.Fatal(w.Code)
		}
	})
	t.Run("store and SQL failures retry", func(t *testing.T) {
		s, _, token, _ := enrolFixture(t)
		s.cfg.Releases = &managedSeedTestStore{Store: s.cfg.Releases, fail: true}
		w := seedHTTP(s, seedBody(token), "192.0.2.14")
		if w.Code != 503 || w.Header().Get("Retry-After") != "5" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("store failure: %d %v", w.Code, w.Header())
		}
		managedNoToken(t, w, token)
		s.store.Close()
		if w = seedHTTP(s, seedBody(token), "192.0.2.15"); w.Code != 503 || w.Header().Get("Retry-After") != "5" {
			t.Fatalf("SQL failure: %d", w.Code)
		}
	})
	t.Run("limiters", func(t *testing.T) {
		s, _, token, _ := enrolFixture(t)
		s.cli.managedEnrolIP = newRateLimiter(1, time.Minute)
		s.cli.managedEnrolGlobal = newRateLimiter(2, time.Minute)
		if w := seedHTTP(s, seedBody(token), "192.0.2.20"); w.Code != 200 {
			t.Fatal(w.Code)
		}
		// The per-IP refusal does not spend the deployment budget.
		if w := seedHTTP(s, seedBody(token), "192.0.2.20"); w.Code != 429 || w.Header().Get("Retry-After") != "60" {
			t.Fatalf("ip limit: %d", w.Code)
		}
		if w := seedHTTP(s, seedBody(token), "192.0.2.21"); w.Code != 200 {
			t.Fatalf("global spent by an IP refusal: %d", w.Code)
		}
		if w := seedHTTP(s, seedBody(token), "192.0.2.22"); w.Code != 429 {
			t.Fatalf("global limit: %d", w.Code)
		}
		// Enrolment shares the same budgets.
		s.cli.managedEnrolGlobal = newRateLimiter(100, time.Minute)
		r := httptest.NewRequest("POST", "/api/fleet/enrol", strings.NewReader(enrolBody(token)))
		r.RemoteAddr = "192.0.2.20:1234"
		w := httptest.NewRecorder()
		s.handleManagedEnrol(w, r)
		if w.Code != 429 {
			t.Fatalf("enrol after seed from the same IP: %d", w.Code)
		}
	})
	t.Run("host claim", func(t *testing.T) {
		s, _, token, _ := enrolFixture(t)
		s.cfg.HostClaim = true
		w := seedHTTP(s, seedBody(token), "192.0.2.30")
		if w.Code != 409 || !strings.Contains(w.Body.String(), errManagedHostClaim.Error()) {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
	t.Run("strict body", func(t *testing.T) {
		s, b, token, _ := enrolFixture(t)
		full, _ := json.Marshal(managedboot.LaunchInput{Frozen: b.Boot, Fleet: b.Fleet, Label: b.Label, Op: b.OpID, Token: token, Expires: b.EnrolExpires})
		for _, body := range []string{
			`{"token":"` + token + `","pad":"` + strings.Repeat("x", 4096) + `"}`,
			`{"token":"` + token + `","fleet":"shop"}`,
			string(full),
			`{}`,
			`{"token":null}`,
			seedBody(token) + `{}`,
			`not json`,
		} {
			w := seedHTTP(s, body, "192.0.2.31")
			if w.Code != 400 {
				t.Fatalf("%.60s: %d", body, w.Code)
			}
			managedNoToken(t, w, token)
		}
	})
	t.Run("four streams", func(t *testing.T) {
		s, tokens := seedManagedFleet(t, 5)
		st := &managedSeedTestStore{Store: s.cfg.Releases, hold: make(chan struct{}), started: make(chan struct{}, 8)}
		s.cfg.Releases = st
		var wg sync.WaitGroup
		codes := make(chan int, 4)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				codes <- seedHTTP(s, seedBody(tokens[i]), fmt.Sprintf("192.0.2.%d", 40+i)).Code
			}(i)
		}
		for i := 0; i < 4; i++ {
			select {
			case <-st.started:
			case <-time.After(10 * time.Second):
				t.Fatal("streams did not start")
			}
		}
		w := seedHTTP(s, seedBody(tokens[4]), "192.0.2.50")
		if w.Code != 503 || w.Header().Get("Retry-After") != "5" {
			t.Fatalf("fifth stream: %d", w.Code)
		}
		close(st.hold)
		wg.Wait()
		close(codes)
		for c := range codes {
			if c != 200 {
				t.Fatalf("held stream: %d", c)
			}
		}
		st.hold = nil
		if w = seedHTTP(s, seedBody(tokens[4]), "192.0.2.51"); w.Code != 200 {
			t.Fatalf("slots not released: %d", w.Code)
		}
	})
	t.Run("one stream per box", func(t *testing.T) {
		s, tokens := seedManagedFleet(t, 2)
		st := &managedSeedTestStore{Store: s.cfg.Releases, hold: make(chan struct{}), started: make(chan struct{}, 8)}
		s.cfg.Releases = st
		done := make(chan int, 1)
		go func() { done <- seedHTTP(s, seedBody(tokens[0]), "192.0.2.60").Code }()
		<-st.started
		if w := seedHTTP(s, seedBody(tokens[0]), "192.0.2.61"); w.Code != 503 || w.Header().Get("Retry-After") != "5" {
			t.Fatalf("second stream for one box: %d", w.Code)
		}
		other := make(chan int, 1)
		go func() { other <- seedHTTP(s, seedBody(tokens[1]), "192.0.2.62").Code }()
		<-st.started
		close(st.hold)
		if c := <-done; c != 200 {
			t.Fatal(c)
		}
		if c := <-other; c != 200 {
			t.Fatalf("another box refused: %d", c)
		}
		st.hold = nil
		if w := seedHTTP(s, seedBody(tokens[0]), "192.0.2.63"); w.Code != 200 {
			t.Fatalf("box slot not released: %d", w.Code)
		}
	})
	t.Run("stalled store read expires", func(t *testing.T) {
		shortSeedStreams(t, 200*time.Millisecond)
		s, tokens := seedManagedFleet(t, 2)
		st := &managedSeedTestStore{Store: s.cfg.Releases, hold: make(chan struct{}), started: make(chan struct{}, 8)}
		s.cfg.Releases = st
		done := make(chan struct{})
		go func() { seedHTTP(s, seedBody(tokens[0]), "192.0.2.70"); close(done) }()
		<-st.started
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("a stalled store read held its stream past the bound")
		}
		waitFor(t, "the expired stream's seed slot", seedSlotsFree)
		st.hold = nil
		if w := seedHTTP(s, seedBody(tokens[1]), "192.0.2.71"); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), managedTestSeed) {
			t.Fatalf("next box after expiry: %d", w.Code)
		}
	})
	t.Run("stalled clients expire", func(t *testing.T) {
		shortSeedStreams(t, 2*time.Second)
		s, tokens := seedManagedFleet(t, 5)
		// Large enough to fill the socket buffers of a client that never reads.
		big := bytes.Repeat([]byte("s"), 48<<20)
		_, boxes, _ := s.store.ManagedFleet(ctx, "abc", "shop")
		key := boxes[0].Boot.SeedKey
		_, etag, _ := s.cfg.Releases.Get(ctx, key)
		if _, err := s.cfg.Releases.Put(ctx, key, big, etag); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(s.handleManagedSeed))
		defer srv.Close()
		post := func(token string) *http.Response {
			resp, err := http.Post(srv.URL+"/api/fleet/enrol/seed", "application/json", strings.NewReader(seedBody(token)))
			if err != nil {
				t.Fatal(err)
			}
			return resp
		}
		// Four boxes take every slot and stop reading.
		var stalled []*http.Response
		for i := 0; i < 4; i++ {
			resp := post(tokens[i])
			if resp.StatusCode != 200 {
				t.Fatalf("stalled %d: %d", i, resp.StatusCode)
			}
			stalled = append(stalled, resp)
		}
		defer func() {
			for _, r := range stalled {
				r.Body.Close()
			}
		}()
		if resp := post(tokens[4]); resp.StatusCode != 503 {
			resp.Body.Close()
			t.Fatalf("fifth box while full: %d", resp.StatusCode)
		} else {
			resp.Body.Close()
		}
		waitFor(t, "the stalled streams' seed slots", seedSlotsFree)
		resp := post(tokens[4])
		defer resp.Body.Close()
		got, err := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || err != nil || !bytes.Equal(got, big) {
			t.Fatalf("next box after expiry: %d %v %d bytes", resp.StatusCode, err, len(got))
		}
	})
}

func managedNoToken(t *testing.T, w *httptest.ResponseRecorder, token string) {
	t.Helper()
	if token == "" {
		return
	}
	if strings.Contains(w.Body.String(), token) || strings.Contains(fmt.Sprint(w.Header()), token) {
		t.Fatal("response carries the token")
	}
}

func TestManagedEnrolReplyFields(t *testing.T) {
	s, b, token, _ := enrolFixture(t)
	w := enrolHTTP(s, enrolBody(token))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range got {
		keys = append(keys, k)
	}
	want := []string{"bucket", "bucket_region", "credentials", "fleet", "joining", "label", "op", "tunnel_token", "tunnel_url"}
	slices.Sort(keys)
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("reply fields %v", keys)
	}
	var reply managedEnrolReply
	_ = json.Unmarshal(w.Body.Bytes(), &reply)
	if reply.Bucket != b.Storage.Bucket || reply.BucketRegion != b.Storage.Region || reply.Operation != b.OpID || b.Storage.Bucket == "" || b.Storage.Region == "" ||
		reply.Fleet != b.Fleet || reply.Label != b.Label || reply.TunnelURL != "https://tunnel.example.com" || !reply.Joining {
		t.Fatalf("%+v", reply)
	}
	forbidden := httptest.NewRecorder()
	writeManagedEnrolError(forbidden, errManagedEnrolForbidden)
	if forbidden.Body.String() != `{"error":"enrolment token is invalid or unavailable"}`+"\n" {
		t.Fatalf("403 body %q", forbidden.Body.String())
	}
	retry := httptest.NewRecorder()
	writeManagedEnrolError(retry, errManagedEnrolRetryable)
	if retry.Code != 503 || retry.Body.String() != `{"error":"enrolment is temporarily unavailable. try again shortly"}`+"\n" {
		t.Fatalf("503 body %q", retry.Body.String())
	}
	if w = enrolHTTP(s, enrolBody(token)); w.Code != 403 || w.Body.String() != forbidden.Body.String() {
		t.Fatal(w.Code, w.Body.String())
	}
}
