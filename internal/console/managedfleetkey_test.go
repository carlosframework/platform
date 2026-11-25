package console

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// keyDoorFixture is an enrolled managed box of fleet shop (account abc) and
// its tunnel token, on a console with a deployment secrets key.
func keyDoorFixture(t *testing.T) (*Server, managedBox, string) {
	t.Helper()
	s, _, token, now := enrolFixture(t)
	if err := s.store.CreateAccount(77, "abc", "abc", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	s.cfg.SecretsPub, _ = mustTestSecretsKey()
	reply, err := s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	b := workerBox(t, s)
	if b.State != "enrolled" {
		t.Fatalf("box %s", b.State)
	}
	return s, b, reply.TunnelToken
}

func keyDoorBody(b managedBox, pub string) string {
	raw, _ := json.Marshal(managedboot.FleetKeyRequest{Fleet: b.Fleet, Label: b.Label, Op: b.OpID, Pubkey: pub})
	return string(raw)
}

func keyDoorHTTP(s *Server, bearer, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, managedboot.FleetKeyPath, strings.NewReader(body))
	r.RemoteAddr = "192.0.2.1:1234"
	r.Header.Set("X-Forwarded-For", fmt.Sprint(time.Now().UnixNano()))
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	s.handleManagedFleetKey(w, r)
	return w
}

// keyDoorState is what a refusal must leave untouched: the registry row
// and the owner record's bytes.
func keyDoorState(t *testing.T, s *Server) (registry.Fleet, string) {
	t.Helper()
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	row, err := reg.GetFleet("shop")
	if err != nil || row == nil {
		t.Fatalf("shop: %v %v", row, err)
	}
	raw, _, _ := s.cfg.Releases.Get(context.Background(), release.FleetOwnerKey("abc", "shop"))
	return *row, string(raw)
}

func TestManagedFleetKeyDoor(t *testing.T) {
	s, b, tunnel := keyDoorFixture(t)
	pub, fp := fskKey(t)
	beforeRow, beforeRecord := keyDoorState(t, s)

	// A box with its fleet's first key.
	w := keyDoorHTTP(s, tunnel, keyDoorBody(b, pub))
	var reply managedboot.FleetKeyReply
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply != (managedboot.FleetKeyReply{Fleet: "shop", Fingerprint: fp, Changed: true}) {
		t.Fatalf("first key = %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("no Cache-Control")
	}
	row, record := keyDoorState(t, s)
	actor := "managed-box shop/" + b.Label + " op " + b.OpID
	if row.SecretsKeyFP != fp || row.SecretsPub != pub || row.SecretsKeySetBy != actor || beforeRow.SecretsKeyFP != "" {
		t.Fatalf("registry row %+v", row)
	}
	if rec, err := readFleetOwner(t, s.cfg.Releases, "abc", "shop"); err != nil || len(rec.SecretsKeyFPs) != 1 || rec.SecretsKeyFPs[0] != fp {
		t.Fatalf("owner record %+v %v (before %q)", rec, err, beforeRecord)
	}
	events, err := s.store.Events(77, "shop", 5)
	if err != nil || len(events) != 1 || events[0].Address != actor || events[0].Detail != "registered secrets key "+fp+" for fleet shop (managed box)" {
		t.Fatalf("audit %+v %v", events, err)
	}

	// The same key again, from the same or a publishing box: no writes.
	for _, state := range []string{"enrolled", "publishing"} {
		b = workerAdvance(t, s, b, func(b *managedBox) {
			b.State = state
			if state == "publishing" {
				b.ReadyAt = time.Now().UTC()
			}
		})
		w = keyDoorHTTP(s, tunnel, keyDoorBody(b, pub))
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Changed || reply.Fingerprint != fp {
			t.Fatalf("%s replay = %d %s", state, w.Code, w.Body)
		}
		if r2, rec2 := keyDoorState(t, s); r2 != row || rec2 != record {
			t.Fatalf("%s replay wrote: %+v", state, r2)
		}
	}
	if events, _ := s.store.Events(77, "shop", 5); len(events) != 1 {
		t.Fatalf("replays audited: %d events", len(events))
	}

	// Another key: a box can never replace one.
	other, _ := fskKey(t)
	w = keyDoorHTTP(s, tunnel, keyDoorBody(b, other))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), managedKeyReplace) {
		t.Fatalf("replacement = %d %s", w.Code, w.Body)
	}
	if r2, rec2 := keyDoorState(t, s); r2 != row || rec2 != record {
		t.Fatal("a refused replacement wrote")
	}

	// Not a key.
	if w = keyDoorHTTP(s, tunnel, keyDoorBody(b, "aGVsbG8=")); w.Code != http.StatusBadRequest {
		t.Fatalf("not a key = %d %s", w.Code, w.Body)
	}
	for _, body := range []string{"{", `{"fleet":"shop"}`, strings.Replace(keyDoorBody(b, pub), `{"fleet"`, `{"x":1,"fleet"`, 1), keyDoorBody(b, pub) + "{}", `{"fleet":"shop","label":"` + b.Label + `","op":"` + b.OpID + `","pubkey":"` + strings.Repeat("A", 5000) + `"}`} {
		if w = keyDoorHTTP(s, tunnel, body); w.Code != http.StatusBadRequest {
			t.Errorf("body %.40q = %d %s", body, w.Code, w.Body)
		}
	}
}

func TestManagedFleetKeyDoorFirstKeyRefusals(t *testing.T) {
	t.Run("the platform's own key", func(t *testing.T) {
		s, b, tunnel := keyDoorFixture(t)
		w := keyDoorHTTP(s, tunnel, keyDoorBody(b, s.cfg.SecretsPub))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), managedKeyPlatform) {
			t.Fatalf("= %d %s", w.Code, w.Body)
		}
		if row, record := keyDoorState(t, s); row.SecretsKeyFP != "" || record != "" && strings.Contains(record, "sha256") {
			t.Fatalf("wrote %+v %s", row, record)
		}
	})
	t.Run("a key another fleet holds", func(t *testing.T) {
		s, b, tunnel := keyDoorFixture(t)
		reg, _ := openRegistry(s.cfg.Registry)
		if _, err := reg.CreateFleet(registry.Fleet{Name: "away", Account: "cdef", Bucket: "away-data", CreatedAt: 1}); err != nil {
			t.Fatal(err)
		}
		pub, fp := fskKey(t)
		if err := reg.SetFleetSecretsKey("away", pub, fp, "bob", 1); err != nil {
			t.Fatal(err)
		}
		w := keyDoorHTTP(s, tunnel, keyDoorBody(b, pub))
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), managedKeyInUse) {
			t.Fatalf("= %d %s", w.Code, w.Body)
		}
		if row, _ := keyDoorState(t, s); row.SecretsKeyFP != "" {
			t.Fatalf("shop took away's key: %+v", row)
		}
	})
	t.Run("host claim", func(t *testing.T) {
		s, b, tunnel := keyDoorFixture(t)
		s.cfg.HostClaim = true
		w := keyDoorHTTP(s, tunnel, keyDoorBody(b, "x"))
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), errManagedHostClaim.Error()) {
			t.Fatalf("= %d %s", w.Code, w.Body)
		}
		if w = keyDoorHTTP(s, "", "{"); w.Code != http.StatusConflict {
			t.Fatalf("host claim after the body = %d", w.Code)
		}
	})
	t.Run("rate limited before any lookup", func(t *testing.T) {
		s, b, tunnel := keyDoorFixture(t)
		pub, _ := fskKey(t)
		s.cli.managedEnrolGlobal = newRateLimiter(1, time.Hour)
		s.cli.managedEnrolGlobal.allow("deployment", time.Now().UTC())
		// A lookup would fail on this registry and answer 503, not 429.
		s.cfg.Registry = filepath.Join(t.TempDir(), "missing", "registry.db")
		w := keyDoorHTTP(s, tunnel, keyDoorBody(b, pub))
		if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "60" {
			t.Fatalf("= %d %s", w.Code, w.Body)
		}
	})
}

func TestManagedFleetKeyDoorForbidden(t *testing.T) {
	pub, _ := fskKey(t)
	cases := map[string]func(t *testing.T, s *Server, b managedBox, tunnel string) (bearer, body string){
		"no bearer": func(t *testing.T, s *Server, b managedBox, tunnel string) (string, string) {
			return "", keyDoorBody(b, pub)
		},
		"wrong token": func(t *testing.T, s *Server, b managedBox, tunnel string) (string, string) {
			return strings.Repeat("0", 64), keyDoorBody(b, pub)
		},
		"revoked token": func(t *testing.T, s *Server, b managedBox, tunnel string) (string, string) {
			reg, _ := openRegistry(s.cfg.Registry)
			if err := reg.SetFleetBoxStatus("shop", b.Label, "detached"); err != nil {
				t.Fatal(err)
			}
			return tunnel, keyDoorBody(b, pub)
		},
		"wrong op": func(t *testing.T, s *Server, b managedBox, tunnel string) (string, string) {
			b.OpID = strings.Repeat("f", 32)
			return tunnel, keyDoorBody(b, pub)
		},
		"malformed op": func(t *testing.T, s *Server, b managedBox, tunnel string) (string, string) {
			b.OpID = "op"
			return tunnel, keyDoorBody(b, pub)
		},
		"another label": func(t *testing.T, s *Server, b managedBox, tunnel string) (string, string) {
			b.Label = "box-9"
			return tunnel, keyDoorBody(b, pub)
		},
		"unknown fleet": func(t *testing.T, s *Server, b managedBox, tunnel string) (string, string) {
			b.Fleet = "ghost"
			return tunnel, keyDoorBody(b, pub)
		},
		"BYO fleet": func(t *testing.T, s *Server, b managedBox, tunnel string) (string, string) {
			reg, _ := openRegistry(s.cfg.Registry)
			if _, err := reg.CreateFleet(registry.Fleet{Name: "home", Account: "abc", Bucket: "home-data", CreatedAt: 1}); err != nil {
				t.Fatal(err)
			}
			if err := reg.AddFleetBox(registry.FleetBox{Fleet: "home", Label: b.Label, TokenHash: hashToken(tunnel), Status: "active", AddedAt: 1}); err != nil {
				t.Fatal(err)
			}
			// Even with a box row of the same shape in SQL, only the managed
			// checks stand between a BYO fleet's token and the door.
			if _, err := s.store.db.Exec(`INSERT INTO managed_boxes(fleet,label,op_id,account,state,client_token,cloud_id,launch) SELECT 'home',label,op_id,account,state,client_token||'-home',cloud_id,json_set(CAST(launch AS TEXT),'$.Fleet','home','$.EnrolHash','') FROM managed_boxes WHERE fleet='shop'`); err != nil {
				t.Fatal(err)
			}
			b.Fleet = "home"
			if bs, err := managedLoadBoxes(context.Background(), s.store.db, `WHERE fleet=?`, "home"); err != nil || len(bs) != 1 || bs[0].Fleet != "home" || bs[0].State != "enrolled" {
				t.Fatalf("home box row: %+v %v", bs, err)
			}
			return tunnel, keyDoorBody(b, pub)
		},
		"another account's fleet": func(t *testing.T, s *Server, b managedBox, tunnel string) (string, string) {
			reg, _ := openRegistry(s.cfg.Registry)
			if _, err := reg.CreateFleet(registry.Fleet{Managed: true, Name: "away", Account: "cdef", Bucket: "away-data", CreatedAt: 1}); err != nil {
				t.Fatal(err)
			}
			b.Fleet = "away"
			return tunnel, keyDoorBody(b, pub)
		},
	}
	for _, state := range []string{"ready", "failed", "terminated", "launching"} {
		cases["box "+state] = func(t *testing.T, s *Server, b managedBox, tunnel string) (string, string) {
			workerAdvance(t, s, b, func(b *managedBox) {
				b.State = state
				if state == "ready" {
					b.ReadyAt = time.Now().UTC()
				}
			})
			return tunnel, keyDoorBody(b, pub)
		}
	}
	var want []byte
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			s, b, tunnel := keyDoorFixture(t)
			before, record := keyDoorState(t, s)
			bearer, body := setup(t, s, b, tunnel)
			w := keyDoorHTTP(s, bearer, body)
			if w.Code != http.StatusForbidden {
				t.Fatalf("= %d %s", w.Code, w.Body)
			}
			if want == nil {
				want = w.Body.Bytes()
			} else if !bytes.Equal(want, w.Body.Bytes()) {
				t.Fatalf("refusal body %s differs from %s", w.Body, want)
			}
			if row, rec := keyDoorState(t, s); row != before || rec != record {
				t.Fatalf("a refusal wrote: %+v", row)
			}
		})
	}
}

func TestManagedReadinessKeyStatus(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		code, state, reason string
		probe               managedCheck
	}{
		{"", "pass", "", managedCheck{State: "pass"}},
		{managedboot.KeyStatusOK, "pass", "", managedCheck{State: "pass"}},
		{managedboot.KeyStatusOK, "pending", "probe says wait", managedCheck{State: "pending", Reason: "probe says wait"}},
		{managedboot.KeyStatusObjectInvalid, "fail", managedKeyReasons[managedboot.KeyStatusObjectInvalid], managedCheck{State: "pass"}},
		{managedboot.KeyStatusObjectUnreadable, "fail", managedKeyReasons[managedboot.KeyStatusObjectUnreadable], managedCheck{State: "pass"}},
		{managedboot.KeyStatusRegistrationRefused, "fail", managedKeyReasons[managedboot.KeyStatusRegistrationRefused], managedCheck{State: "pending"}},
		{managedboot.KeyStatusRegistrationUnavailable, "fail", managedKeyReasons[managedboot.KeyStatusRegistrationUnavailable], managedCheck{State: "pass"}},
		{managedboot.KeyStatusUnreadable, "fail", managedKeyReasonOther, managedCheck{State: "pass"}},
		{"something new", "fail", managedKeyReasonOther, managedCheck{State: "pass"}},
	} {
		t.Run(c.code+"/"+c.probe.State, func(t *testing.T) {
			s, b, now := readyFixture(t)
			s.managedExtra = readyExtras{c.probe, managedCheck{State: "pass"}}
			readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: now, ManagedKey: c.code, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true, Tunnel: "connected"}})
			checks, err := s.managedReadiness(ctx, b, now)
			if err != nil {
				t.Fatal(err)
			}
			if got := checks["storage"]; got.State != c.state || got.Reason != c.reason {
				t.Fatalf("storage %+v, want %s %q", got, c.state, c.reason)
			}
			if c.state != "fail" {
				return
			}
			if managedChecksPass(checks) {
				t.Fatal("a key failure passed readiness")
			}
			// Persisted, and shown through the fleet's readiness view.
			b = workerStep(t, s, now)
			if b.State != "enrolled" || b.Checks["storage"].State != "fail" {
				t.Fatalf("box %s checks %+v", b.State, b.Checks)
			}
			view, err := s.managedFleetView(ctx, b.Account, b.Fleet, nil)
			if err != nil || len(view.Boxes) != 1 || view.Boxes[0].Checks["storage"] != (managedCheck{State: "fail", Reason: c.reason}) {
				t.Fatalf("show %+v %v", view.Boxes, err)
			}
			if _, _, err := s.cfg.Releases.Get(ctx, managedReadyKey(b)); err == nil {
				t.Fatal("ready.json published for a box whose key failed")
			}
		})
	}
}

// flakyKeyRegistry is the door's registry with lookups and the key write
// that fail a set number of times, then recover. commitSet makes the key
// write commit before it fails (an answer lost after the commit).
type flakyKeyRegistry struct {
	consoleRegistry
	mu                               sync.Mutex
	failFleet, failOwners, failBoxes int
	failSet                          int
	commitSet                        bool
	sets                             int
}

func (r *flakyKeyRegistry) fail(n *int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if *n > 0 {
		*n--
		return true
	}
	return false
}

var errFlakyRegistry = errors.New("registry: database is locked")

func (r *flakyKeyRegistry) GetFleetContext(ctx context.Context, name string) (*registry.Fleet, error) {
	if r.fail(&r.failFleet) {
		return nil, errFlakyRegistry
	}
	return r.consoleRegistry.GetFleetContext(ctx, name)
}

func (r *flakyKeyRegistry) FleetOwners() (map[string]string, error) {
	if r.fail(&r.failOwners) {
		return nil, errFlakyRegistry
	}
	return r.consoleRegistry.FleetOwners()
}

func (r *flakyKeyRegistry) ListFleetBoxes(fleet string) ([]registry.FleetBox, error) {
	if r.fail(&r.failBoxes) {
		return nil, errFlakyRegistry
	}
	return r.consoleRegistry.ListFleetBoxes(fleet)
}

func (r *flakyKeyRegistry) SetFleetSecretsKey(name, pub, fp, by string, at int64) error {
	r.mu.Lock()
	r.sets++
	r.mu.Unlock()
	if r.fail(&r.failSet) {
		if r.commitSet {
			if err := r.consoleRegistry.SetFleetSecretsKey(name, pub, fp, by, at); err != nil {
				return err
			}
		}
		return errFlakyRegistry
	}
	return r.consoleRegistry.SetFleetSecretsKey(name, pub, fp, by, at)
}

// useFlakyRegistry routes the door's registry through r for one test.
func useFlakyRegistry(t *testing.T, s *Server, r *flakyKeyRegistry) {
	t.Helper()
	real, err := openRegistry(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	r.consoleRegistry = real
	saved := managedKeyRegistry
	managedKeyRegistry = func(string) (consoleRegistry, error) { return r, nil }
	t.Cleanup(func() { managedKeyRegistry = saved })
}

// ownerPutStore shapes Puts of the fleet owner record: fail n of them,
// committing first when commit is set.
type ownerPutStore struct {
	release.Store
	mu     sync.Mutex
	fail   int
	commit bool
	puts   int
}

func (o *ownerPutStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key != release.FleetOwnerKey("abc", "shop") {
		return o.Store.Put(ctx, key, body, ifMatch)
	}
	o.mu.Lock()
	o.puts++
	failing := o.fail > 0
	if failing {
		o.fail--
	}
	o.mu.Unlock()
	if !failing {
		return o.Store.Put(ctx, key, body, ifMatch)
	}
	if o.commit {
		if _, err := o.Store.Put(ctx, key, body, ifMatch); err != nil {
			return "", err
		}
	}
	return "", errors.New("connection reset by peer")
}

func keyDoorReply(t *testing.T, w *httptest.ResponseRecorder) managedboot.FleetKeyReply {
	t.Helper()
	var reply managedboot.FleetKeyReply
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
		t.Fatalf("= %d %s, want 200", w.Code, w.Body)
	}
	return reply
}

func assertKeyDoorRetry(t *testing.T, w *httptest.ResponseRecorder, body string) {
	t.Helper()
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "5" || !strings.Contains(w.Body.String(), body) {
		t.Fatalf("= %d Retry-After %q %s, want 503, 5, %q", w.Code, w.Header().Get("Retry-After"), w.Body, body)
	}
}

func keyAuditCount(t *testing.T, s *Server) int {
	t.Helper()
	events, err := s.store.Events(77, "shop", 10)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Action == "fleet-secrets-key" {
			n++
		}
	}
	return n
}

// TestManagedFleetKeyDoorUnavailableEvidence: evidence the door could not
// read is retryable (503, Retry-After 5, nothing written), never the
// identical terminal 403; once the lookup recovers the same request
// succeeds.
func TestManagedFleetKeyDoorUnavailableEvidence(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(r *flakyKeyRegistry)
	}{
		{"fleet row", func(r *flakyKeyRegistry) { r.failFleet = 1 }},
		{"fleet owners", func(r *flakyKeyRegistry) { r.failOwners = 1 }},
		{"fleet boxes", func(r *flakyKeyRegistry) { r.failBoxes = 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, b, tunnel := keyDoorFixture(t)
			r := &flakyKeyRegistry{}
			c.set(r)
			useFlakyRegistry(t, s, r)
			pub, fp := fskKey(t)
			before, record := keyDoorState(t, s)
			assertKeyDoorRetry(t, keyDoorHTTP(s, tunnel, keyDoorBody(b, pub)), managedKeyUnavailable)
			if row, rec := keyDoorState(t, s); row != before || rec != record || r.sets != 0 {
				t.Fatal("unavailable evidence wrote")
			}
			if reply := keyDoorReply(t, keyDoorHTTP(s, tunnel, keyDoorBody(b, pub))); !reply.Changed || reply.Fingerprint != fp {
				t.Fatalf("after recovery %+v", reply)
			}
			// A real mismatch on the recovered registry is still the 403.
			if w := keyDoorHTTP(s, strings.Repeat("0", 64), keyDoorBody(b, pub)); w.Code != http.StatusForbidden {
				t.Fatalf("wrong token after recovery = %d", w.Code)
			}
		})
	}
	t.Run("no registry at all", func(t *testing.T) {
		s, b, tunnel := keyDoorFixture(t)
		path := s.cfg.Registry
		s.cfg.Registry = filepath.Join(t.TempDir(), "missing", "registry.db")
		pub, fp := fskKey(t)
		assertKeyDoorRetry(t, keyDoorHTTP(s, tunnel, keyDoorBody(b, pub)), managedKeyUnavailable)
		s.cfg.Registry = path
		if reply := keyDoorReply(t, keyDoorHTTP(s, tunnel, keyDoorBody(b, pub))); reply.Fingerprint != fp || !reply.Changed {
			t.Fatalf("after recovery %+v", reply)
		}
	})
}

// TestManagedFleetKeyDoorIncomplete: a failure once writing began is not a
// no-change answer. The owner record write failing (with or without its
// commit landing), or the registry write failing after the record (with or
// without its commit), is a retryable 503 that says the registration did
// not finish; the same key again completes it (one fingerprint listed, one
// changed registration audited), and another key is still refused.
func TestManagedFleetKeyDoorIncomplete(t *testing.T) {
	for _, c := range []struct {
		name          string
		owner         *ownerPutStore
		reg           *flakyKeyRegistry
		retryChanged  bool
		recordAtFirst bool
	}{
		{"owner record write fails", &ownerPutStore{fail: 1}, &flakyKeyRegistry{}, true, false},
		{"owner record commits, answer lost", &ownerPutStore{fail: 1, commit: true}, &flakyKeyRegistry{}, true, true},
		{"registry write fails after the record", nil, &flakyKeyRegistry{failSet: 1}, true, true},
		{"registry commits, answer lost", nil, &flakyKeyRegistry{failSet: 1, commitSet: true}, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, b, tunnel := keyDoorFixture(t)
			useFlakyRegistry(t, s, c.reg)
			if c.owner != nil {
				c.owner.Store = s.cfg.Releases
				s.cfg.Releases = c.owner
			}
			pub, fp := fskKey(t)
			assertKeyDoorRetry(t, keyDoorHTTP(s, tunnel, keyDoorBody(b, pub)), managedKeyIncomplete)
			rec, err := readFleetOwner(t, s.cfg.Releases, "abc", "shop")
			if listed := err == nil && len(rec.SecretsKeyFPs) == 1 && rec.SecretsKeyFPs[0] == fp; listed != c.recordAtFirst {
				t.Fatalf("owner record after the failure %+v %v, want listed=%v", rec, err, c.recordAtFirst)
			}
			if c.owner == nil && !c.recordAtFirst {
				t.Fatal("bad case")
			}
			// The retry converges on the same key.
			reply := keyDoorReply(t, keyDoorHTTP(s, tunnel, keyDoorBody(b, pub)))
			if reply.Fingerprint != fp || reply.Changed != c.retryChanged {
				t.Fatalf("retry %+v, want changed=%v", reply, c.retryChanged)
			}
			row, _ := keyDoorState(t, s)
			if row.SecretsKeyFP != fp || row.SecretsPub != pub {
				t.Fatalf("registry %+v", row)
			}
			if rec, err := readFleetOwner(t, s.cfg.Releases, "abc", "shop"); err != nil || len(rec.SecretsKeyFPs) != 1 || rec.SecretsKeyFPs[0] != fp {
				t.Fatalf("owner record %+v %v, want the one fingerprint", rec, err)
			}
			if want := map[bool]int{true: 1, false: 0}[c.retryChanged]; keyAuditCount(t, s) != want {
				t.Fatalf("%d audit lines, want %d", keyAuditCount(t, s), want)
			}
			// Never a replacement, retry or not.
			other, _ := fskKey(t)
			if w := keyDoorHTTP(s, tunnel, keyDoorBody(b, other)); w.Code != http.StatusConflict {
				t.Fatalf("another key after the retry = %d %s", w.Code, w.Body)
			}
		})
	}
}

// keyDoorFleet is keyDoorFixture with three enrolled boxes of fleet shop
// and each one's tunnel token.
func keyDoorFleet(t *testing.T) (*Server, []managedBox, []string) {
	t.Helper()
	ctx := context.Background()
	s, _ := managedPreparationFixture(t)
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
	r := managedReq("shop", "abc")
	r.Boxes = 3
	op, bs, _, err := s.reserveManagedFleet(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.prepareManagedFleet(ctx, op, bs); err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateAccount(77, "abc", "abc", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	s.cli = newCLILimits()
	s.cfg.TunnelHost = "tunnel.example.com"
	s.cfg.SecretsPub, _ = mustTestSecretsKey()
	key, _, err := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	_, boxes, err := s.store.ManagedFleet(ctx, "abc", "shop")
	if err != nil || len(boxes) != 3 {
		t.Fatalf("boxes %v %v", boxes, err)
	}
	var tunnels []string
	for _, b := range boxes {
		if err := s.stepManagedBox(ctx, b, now); err != nil {
			t.Fatal(err)
		}
		token, _ := deriveManagedEnrolToken(key, b.ClientToken)
		reply, err := s.enrolManagedBox(ctx, managedEnrolRequest{Token: token, DataDirEmpty: true}, now.Add(time.Second))
		if err != nil {
			t.Fatalf("enrol %s: %v", b.Label, err)
		}
		tunnels = append(tunnels, reply.TunnelToken)
	}
	_, boxes, _ = s.store.ManagedFleet(ctx, "abc", "shop")
	for _, b := range boxes {
		if b.State != "enrolled" {
			t.Fatalf("%s %s", b.Label, b.State)
		}
	}
	return s, boxes, tunnels
}

// TestManagedFleetKeyFirstBoxesRace: three first boxes race through the
// box protocol (read, mint, create-only PUT, adopt the stored object on a
// lost race) on one fleet bucket, then register at the same moment through
// the real door, core and registry. Exactly one registration changes
// anything, the registry holds the winning object's fingerprint, and no
// key or token reaches the console's log.
func TestManagedFleetKeyFirstBoxesRace(t *testing.T) {
	s, boxes, tunnels := keyDoorFleet(t)
	bucket := release.NewDirStore(t.TempDir())
	var logs bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(saved)

	ctx := context.Background()
	var put, register sync.WaitGroup
	put.Add(3)
	register.Add(3)
	keys := make([]managedboot.FleetKey, 3)
	replies := make([]*httptest.ResponseRecorder, 3)
	putErrs := make([]error, 3)
	var minted []string
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, b := range boxes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := managedboot.Identity{Fleet: b.Fleet, Label: b.Label, Op: b.OpID, ReleasePubkey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))}
			k, err := managedboot.MintFleetKey(id)
			if err != nil {
				putErrs[i] = err
				put.Done()
				register.Done()
				return
			}
			mu.Lock()
			minted = append(minted, k.Private)
			mu.Unlock()
			body, _ := managedboot.EncodeFleetKey(k)
			put.Done()
			put.Wait() // every box has read "absent" and minted
			if _, err := bucket.Put(ctx, managedboot.FleetKeyObject, body, ""); err != nil {
				putErrs[i] = err
				raw, _, gerr := bucket.Get(ctx, managedboot.FleetKeyObject)
				if gerr == nil {
					k, gerr = managedboot.ParseFleetKey(raw, b.Fleet)
				}
				if gerr != nil {
					putErrs[i] = gerr
				}
			}
			keys[i] = k
			register.Done()
			register.Wait()
			replies[i] = keyDoorHTTP(s, tunnels[i], keyDoorBody(b, k.Public))
		}()
	}
	wg.Wait()
	won := 0
	for _, err := range putErrs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, release.ErrCASConflict):
			t.Fatalf("box: %v", err)
		}
	}
	raw, _, err := bucket.Get(ctx, managedboot.FleetKeyObject)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := managedboot.ParseFleetKey(raw, "shop")
	if err != nil || won != 1 {
		t.Fatalf("stored %v, %d winners", err, won)
	}
	changed := 0
	for i, w := range replies {
		reply := keyDoorReply(t, w)
		if keys[i] != stored || reply.Fingerprint != stored.Fingerprint {
			t.Fatalf("box %d registered %s, the object is %s", i, reply.Fingerprint, stored.Fingerprint)
		}
		if reply.Changed {
			changed++
		}
	}
	row, _ := keyDoorState(t, s)
	if changed != 1 || row.SecretsKeyFP != stored.Fingerprint || row.SecretsPub != stored.Public {
		t.Fatalf("changed %d, registry %+v, object %s", changed, row, stored.Fingerprint)
	}
	if rec, err := readFleetOwner(t, s.cfg.Releases, "abc", "shop"); err != nil || len(rec.SecretsKeyFPs) != 1 || rec.SecretsKeyFPs[0] != stored.Fingerprint {
		t.Fatalf("owner record %+v %v", rec, err)
	}
	if n := keyAuditCount(t, s); n != 1 {
		t.Fatalf("%d audit lines", n)
	}
	for _, secret := range append(minted, tunnels...) {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("a private key or tunnel token reached the console log")
		}
	}
}
