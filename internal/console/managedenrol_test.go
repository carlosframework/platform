package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func enrolFixture(t *testing.T) (*Server, managedBox, string, time.Time) {
	t.Helper()
	s, _, _, now := managedWorkerFixture(t)
	now = time.Now().UTC()
	b := workerStep(t, s, now)
	key, _, err := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	token, _ := deriveManagedEnrolToken(key, b.ClientToken)
	s.cli = newCLILimits()
	s.cfg.TunnelHost = "tunnel.example.com"
	return s, b, token, now.Add(time.Second)
}
func enrolHTTP(s *Server, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/fleet/enrol", strings.NewReader(body))
	r.RemoteAddr = "192.0.2.1:1234"
	r.Header.Set("X-Forwarded-For", fmt.Sprint(time.Now().UnixNano()))
	w := httptest.NewRecorder()
	s.handleManagedEnrol(w, r)
	return w
}
func enrolBody(token string) string {
	return fmt.Sprintf(`{"token":%q,"data_dir_empty":true,"data_dir_entries":0}`, token)
}
func TestManagedEnrolReplayAndRace(t *testing.T) {
	s, _, token, _ := enrolFixture(t)
	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- enrolHTTP(s, enrolBody(token)) }()
	}
	wg.Wait()
	close(results)
	wins := 0
	var reply managedEnrolReply
	for w := range results {
		if w.Code == 200 {
			wins++
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
		} else if w.Code != 403 {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
	if wins != 1 || !reply.Joining || len(reply.Credentials.Secret) == 0 {
		t.Fatalf("wins=%d joining=%v", wins, reply.Joining)
	}
	reg, _ := openRegistry(s.cfg.Registry)
	bs, _ := reg.ListFleetBoxes("shop")
	hash := sha256.Sum256([]byte(reply.TunnelToken))
	if len(bs) != 1 || bs[0].TokenHash != hex.EncodeToString(hash[:]) || bs[0].DrainingSince <= 0 {
		t.Fatal("wrong active authority")
	}
	s = restartManagedWorker(t, s)
	if _, err := s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, time.Now()); err != errManagedEnrolForbidden {
		t.Fatalf("restart replay: %v", err)
	}
}
func TestManagedEnrolInvalidTokens(t *testing.T) {
	for _, kind := range []string{"unknown", "expired", "used", "unlaunched"} {
		t.Run(kind, func(t *testing.T) {
			s, b, token, now := enrolFixture(t)
			switch kind {
			case "unknown":
				token = "unknown"
			case "expired":
				now = b.EnrolExpires
			case "used":
				b = workerAdvance(t, s, b, func(b *managedBox) { b.EnrolUsedAt = now })
			case "unlaunched":
				b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "reserved" })
			}
			if _, err := s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, now); err != errManagedEnrolForbidden {
				t.Fatalf("refusal %v", err)
			}
			reg, _ := openRegistry(s.cfg.Registry)
			bs, _ := reg.ListFleetBoxes("shop")
			if len(bs) != 0 {
				t.Fatal("active row on refusal")
			}
		})
	}
}
func TestManagedEnrolAttestation(t *testing.T) {
	for _, body := range []string{`{"token":%q}`, `{"token":%q,"data_dir_empty":true}`, `{"token":%q,"data_dir_entries":0}`, `{"token":%q,"data_dir_empty":true,"data_dir_entries":-1}`, `{"token":%q,"data_dir_empty":true,"data_dir_entries":0,"fleet":"other"}`, `{"token":%q,"data_dir_empty":null,"data_dir_entries":0}`} {
		t.Run(body, func(t *testing.T) {
			s, _, token, _ := enrolFixture(t)
			if w := enrolHTTP(s, fmt.Sprintf(body, token)); w.Code != 400 {
				t.Fatalf("%d", w.Code)
			}
		})
	}
	for _, in := range []managedEnrolRequest{{DataDirEmpty: false}, {DataDirEmpty: true, DataDirEntries: 1}} {
		s, _, token, now := enrolFixture(t)
		setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeActive})
		in.Token = token
		if _, err := s.enrolManagedBox(context.Background(), in, now); err == nil {
			t.Fatal("nonempty accepted")
		}
		b := workerBox(t, s)
		if b.State != "failed" || b.LastError != "data directory not empty" {
			t.Fatalf("state=%s reason=%s", b.State, b.LastError)
		}
		st, _, _ := provision.ReadHostsState(context.Background(), s.cfg.Releases)
		if len(st.FleetTargets) != 0 {
			t.Fatal("nonempty admitted history")
		}
	}
}
func TestManagedEnrolHistoryOrdering(t *testing.T) {
	for _, mode := range []string{"active", "invalidated"} {
		t.Run(mode, func(t *testing.T) {
			s, _, token, now := enrolFixture(t)
			setManagedHistory(t, s, provision.HostsState{Mode: mode})
			reply, err := s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, now)
			reg, _ := openRegistry(s.cfg.Registry)
			bs, _ := reg.ListFleetBoxes("shop")
			if mode == "invalidated" {
				if err == nil || len(bs) != 0 {
					t.Fatal("history refusal granted authority")
				}
				return
			}
			if err != nil || !reply.Joining {
				t.Fatal(err)
			}
			st, _, _ := provision.ReadHostsState(context.Background(), s.cfg.Releases)
			if len(st.FleetTargets["fleet:shop"]) != 2 {
				t.Fatal("missing history coverage")
			}
		})
	}
}
func TestManagedEnrolCrash(t *testing.T) {
	for _, stage := range []string{"claim", "insert", "enrolled"} {
		t.Run(stage, func(t *testing.T) {
			s, b, token, now := enrolFixture(t)
			b = workerAdvance(t, s, b, func(b *managedBox) {
				b.EnrolUsedAt = now
				b.EnrolDrainStart = now.UnixNano()
				if stage == "enrolled" {
					b.State = "enrolled"
				}
			})
			if stage != "claim" {
				reg, _ := openRegistry(s.cfg.Registry)
				_, hash, _ := mintFleetToken()
				if err := reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: hash}, b.EnrolDrainStart); err != nil {
					t.Fatal(err)
				}
			}
			s = restartManagedWorker(t, s)
			if _, err := s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, now); err != errManagedEnrolForbidden {
				t.Fatal("replayed claimed trade")
			}
			b = workerStep(t, s, now.Add(21*time.Minute))
			if b.State != "failed" {
				t.Fatalf("lost trade state %s", b.State)
			}
		})
	}
}
func TestManagedEnrolLimiter(t *testing.T) {
	s, _, _, _ := enrolFixture(t)
	for i := 0; i < 61; i++ {
		w := enrolHTTP(s, enrolBody("unknown"))
		want := 403
		if i == 60 {
			want = 429
			if w.Header().Get("Retry-After") == "" {
				t.Fatal("no retry delay")
			}
		}
		if w.Code != want {
			t.Fatalf("request %d: %d", i+1, w.Code)
		}
	}
}

func TestManagedEnrolSeparateStores(t *testing.T) {
	s, _, token, now := enrolFixture(t)
	var seq int
	var name, path string
	if err := s.store.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	second := &Server{store: other, cfg: s.cfg}
	var wg sync.WaitGroup
	results := make(chan error, 20)
	for i := 0; i < 20; i++ {
		srv := s
		if i%2 == 1 {
			srv = second
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := srv.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, now)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else if err != errManagedEnrolForbidden {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("cross-store winners %d", wins)
	}
}

type enrolHistoryStore struct {
	release.Store
	t     *testing.T
	reg   consoleRegistry
	fail  error
	calls int
}

func (p *enrolHistoryStore) Put(ctx context.Context, key string, data []byte, tag string) (string, error) {
	if key == provision.HostsModeKey {
		p.calls++
		bs, err := p.reg.ListFleetBoxes("shop")
		if err != nil || len(bs) != 0 {
			p.t.Fatal("registry insertion before history admission")
		}
		if p.fail != nil {
			return "", p.fail
		}
	}
	return p.Store.Put(ctx, key, data, tag)
}
func TestManagedEnrolHistoryCAS(t *testing.T) {
	for _, failure := range []error{nil, release.ErrCASConflict, errors.New("private storage error")} {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			s, _, token, now := enrolFixture(t)
			setManagedHistory(t, s, provision.HostsState{Mode: "active"})
			reg, _ := openRegistry(s.cfg.Registry)
			probe := &enrolHistoryStore{Store: s.cfg.Releases, t: t, reg: reg, fail: failure}
			s.cfg.Releases = probe
			_, err := s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, now)
			if probe.calls == 0 {
				t.Fatal("no admission")
			}
			if failure != nil {
				bs, _ := reg.ListFleetBoxes("shop")
				if err == nil || len(bs) != 0 || !workerBox(t, s).EnrolUsedAt.IsZero() {
					t.Fatal("failed history granted authority")
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestManagedEnrolCredentialFailure(t *testing.T) {
	s, _, token, now := enrolFixture(t)
	if _, err := s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_sealed=X'00'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, now); err == nil {
		t.Fatal("bad credentials accepted")
	}
	b := workerBox(t, s)
	if b.EnrolUsedAt.IsZero() || b.State != "failed" {
		t.Fatal("claim not consumed into cleanup")
	}
	reg, _ := openRegistry(s.cfg.Registry)
	bs, _ := reg.ListFleetBoxes("shop")
	if len(bs) != 0 {
		t.Fatal("active authority after credential failure")
	}
}
func TestManagedEnrolUnrelatedRow(t *testing.T) {
	for _, status := range []string{"active", "detached"} {
		t.Run(status, func(t *testing.T) {
			s, b, token, now := enrolFixture(t)
			reg, _ := openRegistry(s.cfg.Registry)
			_, hash, _ := mintFleetToken()
			if err := reg.AddFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: hash, Status: status}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, now); err == nil {
				t.Fatal("unrelated row replaced")
			}
			workerStep(t, s, now.Add(time.Second))
			workerStep(t, s, now.Add(2*time.Hour))
			bs, _ := reg.ListFleetBoxes(b.Fleet)
			if len(bs) != 1 || bs[0].TokenHash != hash || bs[0].Status != status {
				t.Fatal("cleanup mutated unrelated row")
			}
		})
	}
}
func TestManagedEnrolSecrets(t *testing.T) {
	s, _, token, _ := enrolFixture(t)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	w := enrolHTTP(s, enrolBody(token))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("response %d", w.Code)
	}
	var reply managedEnrolReply
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.TunnelToken == token || reply.Credentials.ID == "" || len(reply.Credentials.Secret) == 0 {
		t.Fatal("bad reply")
	}
	replay := enrolHTTP(s, enrolBody(token))
	unknown := enrolHTTP(s, enrolBody(strings.Repeat("b", 64)))
	if replay.Code != 403 || unknown.Code != 403 || replay.Body.String() != unknown.Body.String() {
		t.Fatal("different token refusals")
	}
	var launch, sealed []byte
	var delivered string
	if err := s.store.db.QueryRow(`SELECT launch FROM managed_boxes`).Scan(&launch); err != nil {
		t.Fatal(err)
	}
	if err := s.store.db.QueryRow(`SELECT credential_sealed,delivered_key_id FROM managed_fleet_storage`).Scan(&sealed, &delivered); err != nil {
		t.Fatal(err)
	}
	if delivered != reply.Credentials.ID {
		t.Fatal("delivered key not pinned")
	}
	var seq int
	var name, path string
	if err := s.store.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	artifacts := [][]byte{logs.Bytes(), launch, sealed, replay.Body.Bytes()}
	for _, p := range []string{path, path + "-wal"} {
		b, err := os.ReadFile(p)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		artifacts = append(artifacts, b)
	}
	for _, secret := range [][]byte{[]byte(token), []byte(reply.TunnelToken), reply.Credentials.Secret} {
		for _, data := range artifacts {
			if bytes.Contains(data, secret) {
				t.Fatal("plaintext secret in persistent or refusal output")
			}
		}
	}
}

type enrolLostWriter struct{ header map[string][]string }

func (w *enrolLostWriter) Header() http.Header       { return w.header }
func (w *enrolLostWriter) WriteHeader(int)           {}
func (w *enrolLostWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestManagedEnrolLostResponse(t *testing.T) {
	s, _, token, now := enrolFixture(t)
	r := httptest.NewRequest("POST", "/api/fleet/enrol", strings.NewReader(enrolBody(token)))
	s.handleManagedEnrol(&enrolLostWriter{header: make(http.Header)}, r)
	if b := workerBox(t, s); b.State != "enrolled" || b.EnrolUsedAt.IsZero() {
		t.Fatal("lost response undid claim")
	}
	s = restartManagedWorker(t, s)
	if _, err := s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, now); err != errManagedEnrolForbidden {
		t.Fatal("lost response replay")
	}
	if b := workerStep(t, s, now.Add(21*time.Minute)); b.State != "failed" {
		t.Fatal("lost response missed readiness deadline")
	}
}

func TestManagedEnrolGlobalLimiterAndSize(t *testing.T) {
	s, _, _, _ := enrolFixture(t)
	if w := enrolHTTP(s, enrolBody(strings.Repeat("a", 4096))); w.Code != 400 {
		t.Fatalf("oversize status %d", w.Code)
	}
	s.cli = newCLILimits()
	for i := 0; i < 601; i++ {
		r := httptest.NewRequest("POST", "/api/fleet/enrol", strings.NewReader(enrolBody("unknown")))
		r.RemoteAddr = fmt.Sprintf("192.0.%d.%d:1234", i/250, i%250+1)
		w := httptest.NewRecorder()
		s.handleManagedEnrol(w, r)
		want := 403
		if i == 600 {
			want = 429
		}
		if w.Code != want {
			t.Fatalf("global request %d: %d", i+1, w.Code)
		}
	}
}
func TestManagedEnrolClaimCAS(t *testing.T) {
	s, b, _, now := enrolFixture(t)
	stale := b
	next := b
	next.EnrolUsedAt = now
	next.EnrolDrainStart = now.UnixNano()
	ok, err := s.store.AdvanceManagedBox(context.Background(), b, next)
	if err != nil || !ok {
		t.Fatal("claim", err)
	}
	stale.State = "booting"
	if ok, err := s.store.AdvanceManagedBox(context.Background(), b, stale); err != nil || ok {
		t.Fatal("stale writer erased claim", err)
	}
	b = workerBox(t, s)
	next = b
	next.EnrolUsedAt = time.Time{}
	if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err == nil || ok {
		t.Fatal("claim reset accepted")
	}
}

func TestManagedEnrolInterruptedCommit(t *testing.T) {
	s, b, token, now := enrolFixture(t)
	if _, err := s.store.db.Exec(`CREATE TRIGGER interrupt_enrolled BEFORE UPDATE OF state ON managed_boxes WHEN NEW.state='enrolled' BEGIN SELECT RAISE(ABORT,'interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, now); err == nil {
		t.Fatal("interrupted commit returned secrets")
	}
	b = workerBox(t, s)
	if b.State != "failed" || b.EnrolUsedAt.IsZero() || b.EnrolDrainStart <= 0 {
		t.Fatal("interrupted trade not recoverable")
	}
	reg, _ := openRegistry(s.cfg.Registry)
	bs, _ := reg.ListFleetBoxes(b.Fleet)
	if len(bs) != 1 || bs[0].DrainingSince != b.EnrolDrainStart {
		t.Fatal("interrupted insertion was not drained")
	}
	oldHash := bs[0].TokenHash
	s = restartManagedWorker(t, s)
	workerStep(t, s, now.Add(time.Second))
	bs, _ = reg.ListFleetBoxes(b.Fleet)
	if bs[0].TokenHash == oldHash {
		t.Fatal("lost trade token not revoked")
	}
	b = workerStep(t, s, now.Add(2*time.Hour))
	if b.State != "terminated" {
		t.Fatalf("lost trade not cleaned: %s", b.State)
	}
}
func TestManagedEnrolUnclaimedCleanup(t *testing.T) {
	s, b, _, now := enrolFixture(t)
	reg, _ := openRegistry(s.cfg.Registry)
	_, hash, _ := mintFleetToken()
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: hash}); err != nil {
		t.Fatal(err)
	}
	workerStep(t, s, now.Add(21*time.Minute))
	workerStep(t, s, now.Add(21*time.Minute))
	workerStep(t, s, now.Add(3*time.Hour))
	bs, _ := reg.ListFleetBoxes(b.Fleet)
	if len(bs) != 1 || bs[0].TokenHash != hash || bs[0].Status != "active" {
		t.Fatal("unclaimed cleanup changed unrelated authority")
	}
}

func TestManagedEnrolLimiterPreservesGlobalBudget(t *testing.T) {
	s, _, _, _ := enrolFixture(t)
	body := enrolBody(strings.Repeat("b", 64))
	for i := 0; i < 650; i++ {
		w := enrolHTTP(s, body)
		want := http.StatusForbidden
		if i >= 60 {
			want = http.StatusTooManyRequests
		}
		if w.Code != want {
			t.Fatalf("first IP request %d: status %d, want %d", i+1, w.Code, want)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/api/fleet/enrol", strings.NewReader(body))
	r.RemoteAddr = "192.0.2.2:1234"
	w := httptest.NewRecorder()
	s.handleManagedEnrol(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("second IP status %d, want ordinary token refusal 403", w.Code)
	}
}
