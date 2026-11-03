package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/status"
)

func managedE2E(t *testing.T, n int, disconnect ...bool) (*Server, *compute.Fake, time.Time) {
	t.Helper()
	s := managedAPIFixture(t)
	s.cfg.TunnelHost = "tunnel.example.com"
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.Key, s.cfg.ReleasePub = priv, pub
	readyStable(t, s, "v0.34.0")
	s.managed.snapshot.Config.Ceiling = 200
	s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pass"}}
	body := managedAPIBody("a", n)
	preview := managedAPICall(s, "plan", "abc", "", strings.Replace(body, `"managed":true`, `"kind":"create"`, 1))
	if preview.Code != 200 {
		t.Fatal(preview.Code, preview.Body)
	}
	var plan fleetShowPlan
	if err = json.Unmarshal(preview.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	var out fleetShowReply
	if len(disconnect) > 0 && disconnect[0] {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("account", "abc")
		r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: "member@example.com"}))
		s.handleAPIFleetNew(&enrolLostWriter{header: make(http.Header)}, r)
		out = managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	} else {
		out = managedAPIReply(t, managedAPICall(s, "create", "abc", "", body))
	}
	if out.Operation == nil || !reflect.DeepEqual(plan, *out.Operation.Plan) {
		t.Fatal("preview/reservation mismatch")
	}
	return s, s.cfg.ManagedCompute.(*compute.Fake), time.Now().UTC()
}
func e2eBoxes(t *testing.T, s *Server) []managedBox {
	t.Helper()
	_, bs, err := s.store.ManagedFleet(context.Background(), "abc", "production")
	if err != nil {
		t.Fatal(err)
	}
	return bs
}
func e2ePass(t *testing.T, s *Server, now time.Time) {
	t.Helper()
	if err := s.RunManagedFleetsPass(context.Background(), now); err != nil {
		t.Fatal(err)
	}
}
func e2eEnrol(t *testing.T, s *Server, b managedBox) managedEnrolReply {
	t.Helper()
	key, _, err := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	token, _ := deriveManagedEnrolToken(key, b.ClientToken)
	w := enrolHTTP(s, enrolBody(token))
	if w.Code != 200 {
		t.Fatalf("enrol %s: %d %s", b.Label, w.Code, w.Body)
	}
	var reply managedEnrolReply
	if err = json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if !reply.Joining || reply.Fleet != b.Fleet || reply.Label != b.Label {
		t.Fatal("wrong enrolment identity")
	}
	if again := enrolHTTP(s, enrolBody(token)); again.Code != 403 {
		t.Fatal("replayed enrolment", again.Code)
	}
	return reply
}
func e2eReady(t *testing.T, s *Server, now time.Time) {
	t.Helper()
	for _, b := range e2eBoxes(t, s) {
		if b.State == "enrolled" {
			readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}})
		}
	}
	e2ePass(t, s, now)
	e2ePass(t, s, now.Add(10*time.Second))
}

// This models the deferred box contract only. Console readiness and persistence
// are real; production bootstrap and workload enforcement are not exercised.
type joiningFakeBox struct {
	marker       string
	fleet, label string
}

func (b joiningFakeBox) reconcile(raw []byte) []string {
	if _, err := os.Stat(b.marker); err == nil {
		var ready managedReadyObject
		if json.Unmarshal(raw, &ready) != nil || ready.Fleet != b.fleet || ready.Label != b.label || ready.ReadyAt.IsZero() || ready.Op == "" {
			return nil
		}
		if os.Remove(b.marker) != nil {
			return nil
		}
	}
	return []string{"labelled", "unlabelled", "static"}
}
func TestManagedFleetFakeEndToEnd(t *testing.T) {
	s, p, now := managedE2E(t, 3)
	e2ePass(t, s, now)
	locals := map[string]joiningFakeBox{}
	for _, b := range e2eBoxes(t, s) {
		e2eEnrol(t, s, b)
		marker := filepath.Join(t.TempDir(), "joining")
		if err := os.WriteFile(marker, []byte("joining"), 0600); err != nil {
			t.Fatal(err)
		}
		locals[b.Label] = joiningFakeBox{marker, b.Fleet, b.Label}
		for _, raw := range []string{"", `{`, `{"fleet":"wrong","label":"box-1","op":"op","ready_at":"2026-11-01T00:00:00Z"}`, `{"fleet":"production","label":"wrong","op":"op","ready_at":"2026-11-01T00:00:00Z"}`} {
			rebooted := joiningFakeBox{marker, b.Fleet, b.Label}
			if len(rebooted.reconcile([]byte(raw))) != 0 {
				t.Fatal("joining box started work")
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatal("lost marker", err)
			}
		}
	}
	e2eReady(t, s, now.Add(time.Minute))
	for _, b := range e2eBoxes(t, s) {
		if b.State != "ready" || len(b.Checks) != 6 {
			t.Fatalf("not ready: %+v", b)
		}
		for name, c := range b.Checks {
			if c.State != "pass" {
				t.Fatal(name, c)
			}
		}
		raw, _, err := s.cfg.Releases.Get(context.Background(), managedReadyKey(b))
		if err != nil {
			t.Fatal(err)
		}
		if got := locals[b.Label].reconcile(raw); len(got) != 3 {
			t.Fatal("ready box cannot reconcile", got)
		}
		if got := locals[b.Label].reconcile(nil); len(got) != 3 {
			t.Fatal("ready box depends on object polling")
		}
	}
	out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.Operation.State != "done" || len(out.Boxes) != 3 {
		t.Fatalf("show: %+v", out)
	}
	resources, err := p.ListDeployment(context.Background(), "eu-west-1", s.cfg.ManagedDeployment)
	if err != nil || len(resources) != 3 || p.Calls()["Launch"] != 3 {
		t.Fatal("untracked resources", resources, err)
	}
	for _, r := range resources {
		found := false
		for _, b := range e2eBoxes(t, s) {
			found = found || b.CloudID == r.CloudID
		}
		if !found {
			t.Fatal("untracked", r.CloudID)
		}
	}
}

type crashLaunch struct {
	*compute.Fake
	close func() error
}

func (p *crashLaunch) Launch(ctx context.Context, spec compute.LaunchSpec) (compute.Instance, error) {
	i, err := p.Fake.Launch(ctx, spec)
	if err == nil {
		if e := p.close(); e != nil {
			return i, e
		}
	}
	return i, err
}
func TestManagedFailureMatrix(t *testing.T) {
	t.Run("restart", func(t *testing.T) {
		s, p, now := managedE2E(t, 1)
		var seq int
		var name, path string
		if err := s.store.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
			t.Fatal(err)
		}
		s.cfg.ManagedCompute = &crashLaunch{p, s.store.Close}
		if err := s.RunManagedFleetsPass(context.Background(), now); err == nil {
			t.Fatal("crash did not interrupt persistence")
		}
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		cfg := s.cfg
		cfg.ManagedCompute = p
		s = &Server{store: db, cfg: cfg, cli: newCLILimits(), managedExtra: readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pass"}}}
		db.managedRegistry = managedRegistryPath(cfg.Registry)
		e2ePass(t, s, now.Add(10*time.Second))
		b := e2eBoxes(t, s)[0]
		if b.CloudID == "" || p.Calls()["Launch"] != 1 || p.Calls()["Find"] != 1 {
			t.Fatal("duplicate launch", p.Calls())
		}
		e2eEnrol(t, s, b)
		e2eReady(t, s, now.Add(time.Minute))
		if e2eBoxes(t, s)[0].State != "ready" {
			t.Fatal("recovery did not finish")
		}
	})
	t.Run("ambiguous", func(t *testing.T) {
		s, p, now := managedE2E(t, 3)
		p.LoseLaunchResponse = true
		e2ePass(t, s, now)
		e2ePass(t, s, now.Add(10*time.Second))
		for _, b := range e2eBoxes(t, s) {
			if b.CloudID == "" {
				t.Fatal("missing recovered identity")
			}
			e2eEnrol(t, s, b)
		}
		e2eReady(t, s, now.Add(time.Minute))
		if p.Calls()["Launch"] != 3 || p.Calls()["Find"] != 3 {
			t.Fatal(p.Calls())
		}
	})
	t.Run("interrupted_create", func(t *testing.T) {
		s, p, now := managedE2E(t, 3, true)
		// The response writer disconnected after commit. No client drives the worker.
		e2ePass(t, s, now)
		for _, b := range e2eBoxes(t, s) {
			e2eEnrol(t, s, b)
		}
		e2eReady(t, s, now.Add(time.Minute))
		retry := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 3)))
		if retry.Operation.State != "done" || p.Calls()["Launch"] != 3 {
			t.Fatal("retry bought capacity")
		}
	})
	t.Run("retry", func(t *testing.T) {
		s, p, now := managedE2E(t, 3)
		var wg sync.WaitGroup
		replies := make(chan *httptest.ResponseRecorder, 3)
		for i := 0; i < 3; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); replies <- managedAPICall(s, "create", "abc", "", managedAPIBody("a", 3)) }()
		}
		wg.Wait()
		close(replies)
		id := ""
		for w := range replies {
			out := managedAPIReply(t, w)
			if id != "" && id != out.Operation.ID {
				t.Fatal("multiple operations")
			}
			id = out.Operation.ID
		}
		e2ePass(t, s, now)
		if p.Calls()["Launch"] != 3 {
			t.Fatal(p.Calls())
		}
	})
	t.Run("partial_capacity", func(t *testing.T) {
		s, p, now := managedE2E(t, 3)
		p.FailLaunchNumber = 2
		p.FailLaunch = compute.ErrLaunchRejected
		e2ePass(t, s, now)
		for _, b := range e2eBoxes(t, s) {
			if b.CloudID != "" {
				e2eEnrol(t, s, b)
			}
		}
		e2eReady(t, s, now.Add(time.Minute))
		e2ePass(t, s, now.Add(21*time.Minute))
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if out.Operation.State != "done" || out.Operation.Outcome != "failed" {
			t.Fatal("missing partial failure", out.Operation)
		}
		ready := 0
		for _, b := range e2eBoxes(t, s) {
			if b.State == "ready" {
				ready++
			}
		}
		if ready != 2 || p.Calls()["Terminate"] != 0 {
			t.Fatal("lost ready siblings", ready, p.Calls())
		}
	})
	t.Run("quota", TestManagedQuotaAcrossAccounts)
	t.Run("account_quota", TestManagedAccountQuota)
	t.Run("cleanup_quota", TestManagedPartialFailureSiblings)
	t.Run("closed_publication", TestManagedPublishDeadline)
}

func TestManagedFleetCredentialsIntegration(t *testing.T) {
	s, _, now := managedE2E(t, 3)
	spy := &managedStorageSpy{Fake: s.cfg.ManagedStorage.(*fleetstore.Fake)}
	s.cfg.ManagedStorage = spy
	e2ePass(t, s, now)
	rotations := spy.rotations
	var secret []byte
	var id string
	for _, b := range e2eBoxes(t, s) {
		r := e2eEnrol(t, s, b)
		if id != "" && (id != r.Credentials.ID || !reflect.DeepEqual(secret, r.Credentials.Secret)) {
			t.Fatal("credentials not reused")
		}
		id = r.Credentials.ID
		secret = r.Credentials.Secret
	}
	if id == "" || len(secret) == 0 || spy.rotations != rotations {
		t.Fatal("enrolment minted credentials")
	}
}

func e2ePage(t *testing.T, s *Server) []byte {
	t.Helper()
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := reg.GetFleet("production")
	if err != nil {
		t.Fatal(err)
	}
	acct, err := s.store.AccountBySqid("abc")
	if err != nil {
		t.Fatal(err)
	}
	boxes, apps, warn := s.loadFleetPage(context.Background(), reg, acct, fleet)
	if warn != "" {
		t.Fatal(warn)
	}
	w := httptest.NewRecorder()
	s.render(w, 200, "fleetdetail", page{Account: acct, FleetDetail: fleet, FleetBoxes: boxes, FleetApps: apps})
	if w.Code != 200 {
		t.Fatal("page render", w.Code)
	}
	return w.Body.Bytes()
}
func TestManagedSecretSurfaces(t *testing.T) {
	s, _, now := managedE2E(t, 3)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	e2ePass(t, s, now)
	var secrets [][]byte
	for _, b := range e2eBoxes(t, s) {
		key, _, err := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
		if err != nil {
			t.Fatal(err)
		}
		token, _ := deriveManagedEnrolToken(key, b.ClientToken)
		reply := e2eEnrol(t, s, b)
		secrets = append(secrets, []byte(token), []byte(reply.TunnelToken), reply.Credentials.Secret, []byte(base64.StdEncoding.EncodeToString(reply.Credentials.Secret)))
	}
	surfaces := [][]byte{managedAPICall(s, "show", "abc", "production", "").Body.Bytes(), e2ePage(t, s)}
	var seq int
	var name, path string
	if err := s.store.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		raw, err := os.ReadFile(p)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		surfaces = append(surfaces, raw)
	}
	for _, b := range e2eBoxes(t, s) {
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		surfaces = append(surfaces, raw)
	}
	surfaces = append(surfaces, logs.Bytes())
	for _, secret := range secrets {
		if len(secret) == 0 {
			t.Fatal("empty secret")
		}
		for i, raw := range surfaces {
			if bytes.Contains(raw, secret) {
				t.Fatalf("secret in surface %d", i)
			}
		}
	}
}
