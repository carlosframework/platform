package console

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/status"
)

const probeKeyID = "AKIAEXAMPLEEXAMPLE01"

// fakeProbeHub is the fleet hub's probe door as the console meets it: it
// checks the console's signature exactly as the hub does (the request's own
// channel, either mirrored key, ±30 s) and answers with what answer says.
type fakeProbeHub struct {
	t       *testing.T
	srv     *httptest.Server
	key     []byte
	calls   atomic.Int32
	badAuth atomic.Int32
	mu      sync.Mutex
	answer  func(req managedboot.ProbeRequest, w http.ResponseWriter)
	last    managedboot.ProbeRequest
}

// echo is a box's honest reply to req, edited.
func probeEcho(req managedboot.ProbeRequest, fp string, edit func(*managedboot.ProbeReply)) []byte {
	r := managedboot.ProbeReply{Fleet: req.Fleet, Label: req.Label, Op: req.Op, Nonce: req.Nonce,
		Storage: managedboot.ProbeStorage{OK: true, KeyID: probeKeyID}, SecretsKeyFP: fp}
	if edit != nil {
		edit(&r)
	}
	b, _ := managedboot.EncodeProbeReply(r)
	return b
}

func (h *fakeProbeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.calls.Add(1)
	body, _ := io.ReadAll(io.LimitReader(r.Body, managedboot.MaxProbeRequest+1))
	req, err := managedboot.ParseProbeRequest(body)
	auth := r.Header.Get(edge.FleetProbeAuthHeader)
	ts, _, _ := strings.Cut(auth, ":")
	sec, _ := strconv.ParseInt(ts, 10, 64)
	if r.Method != http.MethodPost || r.URL.Path != edge.FleetProbePath || err != nil || !req.Storage ||
		auth != edge.SignFleetProbe(h.key, nil, req.Channel(), body, time.Unix(sec, 0)) || time.Since(time.Unix(sec, 0)) > 30*time.Second {
		h.badAuth.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	h.mu.Lock()
	h.last = req
	answer := h.answer
	h.mu.Unlock()
	answer(req, w)
}

func (h *fakeProbeHub) set(answer func(req managedboot.ProbeRequest, w http.ResponseWriter)) {
	h.mu.Lock()
	h.answer = answer
	h.mu.Unlock()
}

// attest answers as the real hub does for a reply from req's own channel.
func attest(w http.ResponseWriter, channel string, body []byte) {
	w.Header().Set(edge.FleetProbeChannelHeader, channel)
	w.Write(body)
}

// probeRig is readyFixture with the real probe bridge pointed at a fake
// hub, a mesh key in the deployment bucket, the box's delivered key on
// record and the fleet's secrets key registered.
type probeRig struct {
	s     *Server
	b     managedBox
	now   time.Time
	hub   *fakeProbeHub
	p     *managedProbeChecks
	fp    string
	pub   string
	check func() (managedCheck, managedCheck)
}

func newProbeRig(t *testing.T) *probeRig {
	t.Helper()
	s, b, now := readyFixture(t)
	ctx := context.Background()
	if err := edge.MintMeshKey(ctx, s.cfg.Releases); err != nil {
		t.Fatal(err)
	}
	cur, _, err := edgeproof.LoadKeys(ctx, s.cfg.Releases)
	if err != nil || len(cur) == 0 {
		t.Fatal("mesh key", err)
	}
	if _, err := s.store.db.Exec(`INSERT INTO managed_fleet_delivered_keys(fleet,account,key_id) VALUES(?,?,?)`, b.Fleet, b.Account, probeKeyID); err != nil {
		t.Fatal(err)
	}
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub := base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
	fp := appconfig.KeyFingerprint(k.PublicKey())
	reg, _ := openRegistry(s.cfg.Registry)
	if err := reg.SetFleetSecretsKey(b.Fleet, pub, fp, "managed-box", now.Unix()); err != nil {
		t.Fatal(err)
	}
	h := &fakeProbeHub{t: t, key: cur}
	h.answer = func(req managedboot.ProbeRequest, w http.ResponseWriter) {
		attest(w, req.Channel(), probeEcho(req, fp, nil))
	}
	h.srv = httptest.NewServer(h)
	t.Cleanup(h.srv.Close)
	p := newManagedProbeChecks(s)
	p.url = h.srv.URL + edge.FleetProbePath
	s.managedExtra = p
	g := &probeRig{s: s, b: b, now: now, hub: h, p: p, fp: fp, pub: pub}
	g.check = func() (managedCheck, managedCheck) {
		t.Helper()
		storage, router, err := p.Checks(ctx, g.b)
		if err != nil {
			t.Fatal(err)
		}
		return storage, router
	}
	return g
}

// TestManagedProbeChecks pins the bridge's mapping: router passes only on
// a 200 attested for the box's own channel with an exact echo; storage
// passes only on top of that, with ok, a delivered key ID and the fleet's
// registered secrets key; transport trouble is pending with no error.
func TestManagedProbeChecks(t *testing.T) {
	g := newProbeRig(t)
	pass := managedCheck{State: "pass"}
	storage, router := g.check()
	if storage != pass || router != pass || g.hub.calls.Load() != 1 || g.hub.badAuth.Load() != 0 {
		t.Fatalf("honest box: %+v %+v calls %d bad %d", storage, router, g.hub.calls.Load(), g.hub.badAuth.Load())
	}
	if g.hub.last.Fleet != g.b.Fleet || g.hub.last.Label != g.b.Label || g.hub.last.Op != g.b.OpID || len(g.hub.last.Nonce) != 64 {
		t.Fatalf("request %+v", g.hub.last)
	}
	first := g.hub.last.Nonce
	g.check()
	if g.hub.last.Nonce == first {
		t.Fatal("a nonce was reused")
	}

	pending := func(name string, storage, router managedCheck) {
		t.Helper()
		if router.State != "pending" || router.Reason == "" || storage.State != "pending" || storage.Reason == "" {
			t.Errorf("%s: storage %+v router %+v, want both pending with reasons", name, storage, router)
		}
	}
	pendingNow := func(name string, check func() (managedCheck, managedCheck)) {
		t.Helper()
		storage, router := check()
		pending(name, storage, router)
	}
	var replayed []byte
	for name, answer := range map[string]func(managedboot.ProbeRequest, http.ResponseWriter){
		"no attestation": func(req managedboot.ProbeRequest, w http.ResponseWriter) { w.Write(probeEcho(req, g.fp, nil)) },
		"a sibling's channel": func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			attest(w, req.Fleet+"/other-box", probeEcho(req, g.fp, nil))
		},
		"two attestations": func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			w.Header().Add(edge.FleetProbeChannelHeader, req.Channel())
			w.Header().Add(edge.FleetProbeChannelHeader, req.Channel())
			w.Write(probeEcho(req, g.fp, nil))
		},
		"another label echoed": func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			attest(w, req.Channel(), probeEcho(req, g.fp, func(r *managedboot.ProbeReply) { r.Label = "other-box" }))
		},
		"another op echoed": func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			attest(w, req.Channel(), probeEcho(req, g.fp, func(r *managedboot.ProbeReply) { r.Op = strings.Repeat("f", 32) }))
		},
		"replayed reply (old nonce)": func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			if replayed == nil {
				old := req
				old.Nonce = first
				replayed = probeEcho(old, g.fp, nil)
			}
			attest(w, req.Channel(), replayed)
		},
		"hub 503": func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			w.WriteHeader(http.StatusServiceUnavailable)
		},
		"hub 502 attested": func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			w.Header().Set(edge.FleetProbeChannelHeader, req.Channel())
			w.WriteHeader(http.StatusBadGateway)
			w.Write(probeEcho(req, g.fp, nil))
		},
		"redirect": func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			w.Header().Set(edge.FleetProbeChannelHeader, req.Channel())
			w.Header().Set("Location", g.hub.srv.URL+edge.FleetProbePath)
			w.WriteHeader(http.StatusTemporaryRedirect)
		},
		"oversize reply": func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			attest(w, req.Channel(), append(probeEcho(req, g.fp, nil), make([]byte, managedboot.MaxProbeReply)...))
		},
		"not a reply": func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			attest(w, req.Channel(), []byte(`{"fleet":"`+req.Fleet+`"}`))
		},
	} {
		g.hub.set(answer)
		before := g.hub.calls.Load()
		storage, router := g.check()
		pending(name, storage, router)
		want := map[string]string{"hub 503": managedProbeRouterNoTunnel, "hub 502 attested": managedProbeRouterBadAnswer}[name]
		if want == "" {
			want = managedProbeRouterWaiting
		}
		if router.Reason != want || storage.Reason != managedProbeStorageWaiting {
			t.Errorf("%s: router reason %q, want %q; storage %q", name, router.Reason, want, storage.Reason)
		}
		if g.hub.calls.Load() != before+1 {
			t.Errorf("%s: %d hub calls, want 1 (no redirect followed, no retry)", name, g.hub.calls.Load()-before)
		}
	}

	// Storage is judged on an authentic reply, independently of router.
	for _, c := range []struct {
		name   string
		edit   func(*managedboot.ProbeReply)
		state  string
		reason string
	}{
		{"challenge failed", func(r *managedboot.ProbeReply) {
			r.Storage = managedboot.ProbeStorage{KeyID: probeKeyID, Code: managedboot.ProbePutFailed}
		}, "fail", "the box could not write, read back and delete a test object in the fleet bucket (put_failed)"},
		{"no credentials", func(r *managedboot.ProbeReply) {
			r.Storage = managedboot.ProbeStorage{Code: managedboot.ProbeNoCredentials}
		}, "fail", "the box could not write, read back and delete a test object in the fleet bucket (no_credentials)"},
		{"undelivered key", func(r *managedboot.ProbeReply) { r.Storage.KeyID = "AKIAOTHEROTHEROTHER1" }, "fail", managedProbeKeyNotDelivered},
		{"no secrets key yet", func(r *managedboot.ProbeReply) { r.SecretsKeyFP = "" }, "pending", managedProbeNoSecretsKey},
		{"another secrets key", func(r *managedboot.ProbeReply) { r.SecretsKeyFP = "sha256:" + strings.Repeat("ab", 32) }, "fail", managedProbeWrongSecretsKey},
	} {
		g.hub.set(func(req managedboot.ProbeRequest, w http.ResponseWriter) {
			attest(w, req.Channel(), probeEcho(req, g.fp, c.edit))
		})
		storage, router := g.check()
		if router != pass || storage.State != c.state || storage.Reason != c.reason {
			t.Errorf("%s: storage %+v router %+v", c.name, storage, router)
		}
	}
	g.hub.set(func(req managedboot.ProbeRequest, w http.ResponseWriter) {
		attest(w, req.Channel(), probeEcho(req, g.fp, nil))
	})

	// A key delivered to another fleet or account does not count.
	if _, err := g.s.store.db.Exec(`UPDATE managed_fleet_delivered_keys SET account='zz99' WHERE key_id=?`, probeKeyID); err != nil {
		t.Fatal(err)
	}
	if storage, router := g.check(); storage.State != "fail" || router != pass {
		t.Errorf("another account's key: %+v %+v", storage, router)
	}
	if _, err := g.s.store.db.Exec(`UPDATE managed_fleet_delivered_keys SET account=? WHERE key_id=?`, g.b.Account, probeKeyID); err != nil {
		t.Fatal(err)
	}
	// No registered fleet key yet: storage waits.
	reg, _ := openRegistry(g.s.cfg.Registry)
	if err := reg.SetFleetSecretsKey(g.b.Fleet, "", "", "test", g.now.Unix()); err != nil {
		t.Fatal(err)
	}
	if storage, router := g.check(); storage.State != "pending" || storage.Reason != managedProbeNoFleetKey || router != pass {
		t.Errorf("no registered key: %+v %+v", storage, router)
	}
	if err := reg.SetFleetSecretsKey(g.b.Fleet, g.pub, g.fp, "test", g.now.Unix()); err != nil {
		t.Fatal(err)
	}
	if storage, _ := g.check(); storage != pass {
		t.Fatalf("restored: %+v", storage)
	}

	// The Task 4 key status fails storage whatever the probe says.
	readyBeat(t, g.s, g.b, status.Box{Label: g.b.Label, GeneratedAt: g.now, ManagedKey: managedboot.KeyStatusObjectInvalid, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true, Tunnel: "connected"}})
	checks, err := g.s.managedReadiness(context.Background(), g.b, g.now)
	if err != nil || checks["storage"].State != "fail" || checks["router_probe"] != pass {
		t.Fatalf("key status with a passing probe: %+v %v", checks, err)
	}

	// The hub unreachable: pending, no error.
	g.hub.srv.Close()
	pendingNow("hub unreachable", g.check)
	if _, router := g.check(); router.Reason != managedProbeRouterNoHub {
		t.Errorf("hub unreachable: %q", router.Reason)
	}

	// No probe on a host-claim console, for a box not enrolled or
	// publishing, or with no mesh key to sign with.
	g2 := newProbeRig(t)
	g2.s.cfg.HostClaim = true
	pendingNow("host claim", g2.check)
	g2.s.cfg.HostClaim = false
	for _, state := range []string{"ready", "failed", "launching", "terminated"} {
		g2.b.State = state
		pendingNow(state, g2.check)
	}
	g2.b.State = "publishing"
	if storage, router := g2.check(); storage != pass || router != pass {
		t.Fatalf("publishing: %+v %+v", storage, router)
	}
	if g2.hub.calls.Load() != 1 {
		t.Fatalf("%d probes, want only the publishing box's", g2.hub.calls.Load())
	}
	g3 := newProbeRig(t)
	if err := g3.s.cfg.Releases.Delete(context.Background(), edgeproof.MeshKeyObject); err != nil {
		t.Fatal(err)
	}
	g3.s.edgeProof = edgeProofState{}
	pendingNow("no mesh key", g3.check)
	if g3.hub.calls.Load() != 0 {
		t.Fatal("probed with no mesh key")
	}
}

// TestManagedProbeSiblingHeartbeat (ledger ruling C4): a fresh heartbeat in
// the box's status object, as any box of the fleet can write it, never
// makes the box ready without the exact-channel probe: with the target's
// channel dark, or a reply that came from a sibling, the box stays enrolled
// and no ready object is written.
func TestManagedProbeSiblingHeartbeat(t *testing.T) {
	for name, answer := range map[string]func(*probeRig) func(managedboot.ProbeRequest, http.ResponseWriter){
		"target dark": func(*probeRig) func(managedboot.ProbeRequest, http.ResponseWriter) {
			return func(req managedboot.ProbeRequest, w http.ResponseWriter) {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		},
		"sibling answers": func(g *probeRig) func(managedboot.ProbeRequest, http.ResponseWriter) {
			return func(req managedboot.ProbeRequest, w http.ResponseWriter) {
				attest(w, req.Fleet+"/sibling", probeEcho(req, g.fp, func(r *managedboot.ProbeReply) { r.Label = "sibling" }))
			}
		},
		"sibling echoes the target": func(g *probeRig) func(managedboot.ProbeRequest, http.ResponseWriter) {
			return func(req managedboot.ProbeRequest, w http.ResponseWriter) {
				attest(w, req.Fleet+"/sibling", probeEcho(req, g.fp, nil))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newProbeRig(t)
			g.hub.set(answer(g))
			b := g.b
			for i := 0; i < 6; i++ {
				at := g.now.Add(time.Duration(i) * time.Minute)
				readyBeat(t, g.s, b, status.Box{Label: b.Label, GeneratedAt: at, ManagedKey: managedboot.KeyStatusOK, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true, Tunnel: "connected"}})
				b = workerStep(t, g.s, at)
				if b.State != "enrolled" || b.Checks["router_probe"].State == "pass" {
					t.Fatalf("minute %d: %s %+v", i, b.State, b.Checks)
				}
			}
			if _, _, err := g.s.cfg.Releases.Get(context.Background(), managedReadyKey(b)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("ready object written", err)
			}
			if g.hub.calls.Load() != 6 {
				t.Fatalf("%d probes in 6 minutes", g.hub.calls.Load())
			}
		})
	}
}

// TestManagedProbeBudget: at most one hub probe per enrolled box per 60 s
// however often the worker passes; none once the box is ready or failed,
// and none from an idle worker.
func TestManagedProbeBudget(t *testing.T) {
	g := newProbeRig(t)
	g.hub.set(func(req managedboot.ProbeRequest, w http.ResponseWriter) {
		attest(w, req.Channel(), probeEcho(req, "", nil)) // router passes, storage waits
	})
	b := g.b
	st := countReadiness(g.s)
	beat := "fleets/" + b.Fleet + "/status/boxes/" + b.Label + ".json"
	for i := 0; i < 10; i++ {
		b = workerStep(t, g.s, g.now.Add(time.Duration(i)*5*time.Second))
	}
	if n := g.hub.calls.Load(); n != 1 || st.gets[beat] != 1 || b.State != "enrolled" {
		t.Fatalf("10 passes in 50 s: %d probes, %d heartbeat GETs, state %s", n, st.gets[beat], b.State)
	}
	readyBeatIn(t, st.Store, b, status.Box{Label: b.Label, GeneratedAt: g.now.Add(time.Minute), Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true, Tunnel: "connected"}})
	g.hub.set(func(req managedboot.ProbeRequest, w http.ResponseWriter) {
		attest(w, req.Channel(), probeEcho(req, g.fp, nil))
	})
	b = workerStep(t, g.s, g.now.Add(time.Minute))
	if n := g.hub.calls.Load(); n != 2 || st.gets[beat] != 2 || b.State != "ready" {
		t.Fatalf("after a minute: %d probes, %d heartbeat GETs, state %s %+v", n, st.gets[beat], b.State, b.Checks)
	}
	for i := 1; i <= 30; i++ {
		b = workerStep(t, g.s, g.now.Add(time.Minute+time.Duration(i)*time.Minute))
	}
	if n := g.hub.calls.Load(); n != 2 || st.gets[beat] != 2 || b.State != "ready" {
		t.Fatalf("ready box: %d probes, %d heartbeat GETs, state %s", n, st.gets[beat], b.State)
	}

	f := newProbeRig(t)
	fst := countReadiness(f.s)
	workerAdvance(t, f.s, f.b, func(b *managedBox) { b.State = "failed"; b.LastError = "managed_test_failed" })
	for i := 0; i < 10; i++ {
		workerStep(t, f.s, f.now.Add(time.Duration(i)*time.Minute))
	}
	if state := workerBox(t, f.s).State; f.hub.calls.Load() != 0 || fst.gets[beat] != 0 || state == "ready" || state == "enrolled" {
		t.Fatalf("failed box: %d probes, %d heartbeat GETs, state %s", f.hub.calls.Load(), fst.gets[beat], state)
	}

	idle := managedAPIFixture(t)
	h := &fakeProbeHub{t: t}
	h.srv = httptest.NewServer(h)
	t.Cleanup(h.srv.Close)
	p := newManagedProbeChecks(idle)
	p.url = h.srv.URL + edge.FleetProbePath
	idle.managedExtra = p
	now := time.Now()
	for i := 0; i < 20; i++ {
		e2ePass(t, idle, now.Add(time.Duration(i)*time.Minute))
	}
	if h.calls.Load() != 0 {
		t.Fatalf("idle worker: %d probes", h.calls.Load())
	}
}

// holdHub is the fleet hub's hold door as the console meets it, forwarding
// to a fake box: it checks the console's mesh signature in the hold domain
// (and that it is not a probe signature), verifies the hold with the
// console's release key for the box's identity, and answers per mode.
type holdHub struct {
	t     *testing.T
	srv   *httptest.Server
	key   []byte
	pub   ed25519.PublicKey
	calls atomic.Int32
	mu    sync.Mutex
	last  managedboot.HoldRecord
	bad   []string
	mode  func(rec managedboot.HoldRecord, w http.ResponseWriter)
}

func newHoldHub(t *testing.T, s *Server) *holdHub {
	t.Helper()
	ctx := context.Background()
	cur, _, err := edgeproof.LoadKeys(ctx, s.cfg.Releases)
	if err != nil || len(cur) == 0 {
		if err = edge.MintMeshKey(ctx, s.cfg.Releases); err != nil {
			t.Fatal(err)
		}
		if cur, _, err = edgeproof.LoadKeys(ctx, s.cfg.Releases); err != nil || len(cur) == 0 {
			t.Fatal("mesh key", err)
		}
	}
	h := &holdHub{t: t, key: cur, pub: s.cfg.ReleasePub, mode: holdAnswer(nil)}
	h.srv = httptest.NewServer(h)
	t.Cleanup(h.srv.Close)
	return h
}

func (h *holdHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.calls.Add(1)
	body, _ := io.ReadAll(io.LimitReader(r.Body, managedboot.MaxHoldBytes+1))
	peek, err := managedboot.PeekHold(body)
	auth := r.Header.Values(edge.FleetProbeAuthHeader)
	var why string
	switch {
	case r.Method != http.MethodPost || r.URL.Path != edge.FleetHoldPath || err != nil || len(auth) != 1:
		why = "request"
	default:
		ts, _, _ := strings.Cut(auth[0], ":")
		sec, _ := strconv.ParseInt(ts, 10, 64)
		at := time.Unix(sec, 0)
		if auth[0] != edge.SignFleetHold(h.key, nil, peek.Channel(), body, at) || time.Since(at) > 30*time.Second {
			why = "mesh signature"
		} else if auth[0] == edge.SignFleetProbe(h.key, nil, peek.Channel(), body, at) {
			why = "probe domain"
		}
	}
	rec, verr := managedboot.VerifyHold(h.pub, body, managedboot.Identity{Fleet: peek.Fleet, Label: peek.Label, Op: peek.Op})
	if why == "" && verr != nil {
		why = "hold signature"
	}
	h.mu.Lock()
	if why != "" {
		h.bad = append(h.bad, why)
	}
	h.last = rec
	mode := h.mode
	h.mu.Unlock()
	if why != "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	mode(rec, w)
}

func (h *holdHub) sender(s *Server) *managedHoldSender {
	h.t.Helper()
	s.cfg.TunnelHost = "tunnel.example.com"
	snd := newManagedHoldSender(s).(*managedHoldSender)
	snd.url = h.srv.URL + edge.FleetHoldPath
	return snd
}

// holdAnswer is the box's committed reply to rec, edited, attested for its
// channel.
func holdAnswer(edit func(*managedboot.HoldReply)) func(managedboot.HoldRecord, http.ResponseWriter) {
	return func(rec managedboot.HoldRecord, w http.ResponseWriter) {
		reply := managedboot.HoldReply{Fleet: rec.Fleet, Label: rec.Label, Op: rec.Op, HoldID: rec.HoldID}
		if edit != nil {
			edit(&reply)
		}
		raw, _ := json.Marshal(reply)
		attest(w, rec.Channel(), raw)
	}
}

func holdAnswerStatus(code int) func(managedboot.HoldRecord, http.ResponseWriter) {
	return func(_ managedboot.HoldRecord, w http.ResponseWriter) { w.WriteHeader(code) }
}

func statusName(code int) string { return strconv.Itoa(code) }

// TestManagedRemovalHoldSenderAtCap (Astra branch r3 P3-1): the real
// sender reads the clock afresh just before its POST, so a key fetch that
// crosses WaitUntil posts no hold; the run then stops unconfirmed.
func TestManagedRemovalHoldSenderAtCap(t *testing.T) {
	g := newRemovalRig(t)
	hub := newHoldHub(t, g.s)
	g.s.managedHold = hub.sender(g.s)
	start := g.t0.Add(managedRemovalWait - 5*time.Second)
	g.st.mu.Lock()
	g.st.onGet = func(key string) {
		if key == edgeproof.MeshKeyObject {
			g.at(start.Add(10 * time.Second))
		}
	}
	g.st.mu.Unlock()
	g.at(start)
	b := g.step(start)
	if n := hub.calls.Load(); n != 0 {
		t.Fatalf("%d holds posted after the cap", n)
	}
	if b.State != "ready" || b.Removal.Stopped != managedStopHoldUnconfirmed || !b.Removal.HoldCommittedAt.IsZero() || !b.Removal.DrainedAt.IsZero() {
		t.Fatalf("%s %+v", b.State, b.Removal)
	}
	g.wantKept()
}

// TestManagedRemovalHoldSender: the real sender's wire and its strict
// reading of the hub's answer.
func TestManagedRemovalHoldSender(t *testing.T) {
	g := newRemovalRig(t)
	hub := newHoldHub(t, g.s)
	snd := hub.sender(g.s)
	ctx := context.Background()
	b := g.box()
	issued := g.t0.In(time.FixedZone("CET", 3600))
	committed, ok := snd.SendHold(ctx, b, issued)
	if !ok || committed != b.Removal.HoldID || len(hub.bad) != 0 {
		t.Fatalf("honest hub: %q %v %v", committed, ok, hub.bad)
	}
	if r := hub.last; r.HoldID != b.Removal.HoldID || r.DrainStart != g.drain || !r.IssuedAt.Equal(g.t0) || r.IssuedAt.Location() != time.UTC || r.Op != b.OpID || r.Fleet != b.Fleet || r.Label != b.Label {
		t.Fatalf("wire: %+v", r)
	}

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed a redirect")
		attest(w, b.Fleet+"/"+b.Label, nil)
	}))
	t.Cleanup(other.Close)
	for name, mode := range map[string]func(managedboot.HoldRecord, http.ResponseWriter){
		"another label": holdAnswer(func(r *managedboot.HoldReply) { r.Label = "box-3" }),
		"another op":    holdAnswer(func(r *managedboot.HoldReply) { r.Op = strings.Repeat("0", len(r.Op)) }),
		"malformed":     func(rec managedboot.HoldRecord, w http.ResponseWriter) { attest(w, rec.Channel(), []byte(`{"fleet":`)) },
		"unknown member": func(rec managedboot.HoldRecord, w http.ResponseWriter) {
			attest(w, rec.Channel(), []byte(`{"fleet":"shop","label":"box-1","op":"`+rec.Op+`","hold_id":"`+rec.HoldID+`","x":1}`))
		},
		"channel absent": func(rec managedboot.HoldRecord, w http.ResponseWriter) {
			raw, _ := json.Marshal(managedboot.HoldReply{Fleet: rec.Fleet, Label: rec.Label, Op: rec.Op, HoldID: rec.HoldID})
			w.Write(raw)
		},
		"channel doubled": func(rec managedboot.HoldRecord, w http.ResponseWriter) {
			w.Header().Add(edge.FleetProbeChannelHeader, rec.Channel())
			w.Header().Add(edge.FleetProbeChannelHeader, rec.Channel())
			raw, _ := json.Marshal(managedboot.HoldReply{Fleet: rec.Fleet, Label: rec.Label, Op: rec.Op, HoldID: rec.HoldID})
			w.Write(raw)
		},
		"another channel": func(rec managedboot.HoldRecord, w http.ResponseWriter) {
			w.Header().Set(edge.FleetProbeChannelHeader, rec.Fleet+"/box-3")
			w.Write([]byte(`{}`))
		},
		"redirect elsewhere": func(rec managedboot.HoldRecord, w http.ResponseWriter) {
			w.Header().Set("Location", other.URL+edge.FleetHoldPath)
			w.WriteHeader(http.StatusFound)
		},
		"401": holdAnswerStatus(401),
		"404": holdAnswerStatus(404),
		"502": holdAnswerStatus(502),
		"503": holdAnswerStatus(503),
	} {
		hub.mu.Lock()
		hub.mode = mode
		hub.mu.Unlock()
		if committed, ok := snd.SendHold(ctx, b, g.t0); ok || committed != "" {
			t.Errorf("%s: %q %v", name, committed, ok)
		}
	}
	if len(hub.bad) != 0 {
		t.Fatal(hub.bad)
	}

	// Through the worker: a 404 box never records a commit.
	hub.mode = holdAnswerStatus(404)
	g.s.managedHold = snd
	g.beat("", -1, 0, 0, 0)
	if b = g.step(g.t0); !b.Removal.HoldCommittedAt.IsZero() || b.Removal.HoldSends != 1 {
		t.Fatalf("%+v", b.Removal)
	}
	// No hub host, no sender: a true nil interface.
	g.s.cfg.TunnelHost = ""
	if newManagedHoldSender(g.s) != nil {
		t.Fatal("sender without a hub")
	}
}
