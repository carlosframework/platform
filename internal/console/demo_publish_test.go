package console

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func demoPublishFixture(t *testing.T) (*Server, DemoRow, demobuild.Job, demobuild.Result) {
	t.Helper()
	s, _ := demoJobServer(t)
	s.cfg.Demo.Account = domains.Sqid(42)
	if _, err := s.store.db.Exec(`UPDATE accounts SET sqid=? WHERE id=42`, s.cfg.Demo.Account); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	if err = reg.UpsertFleet(registry.Fleet{Name: s.cfg.Demo.Fleet, Account: s.cfg.Demo.Account, Bucket: "demo-data"}); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	acct, err := s.store.AccountByID(42)
	if err != nil {
		t.Fatal(err)
	}
	if err = WriteAccountManifest(t.Context(), s.cfg.Releases, acct.ID, acct.Sqid, acct.Name, acct.CreatedAt); err != nil {
		t.Fatal(err)
	}
	in := demoTestAdmission(t, s.cfg.Demo)
	in.AccountSqid = s.cfg.Demo.Account
	src := demoJobSource()
	in.job = func(ctx context.Context, tx *sql.Tx, d DemoRow, life AppLife) error {
		_, err := s.insertDemoJob(ctx, tx, d, life, src)
		return err
	}
	d, err := s.store.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	j, err := s.enqueueDemo(t.Context(), d, src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pickupDemo(t.Context(), j.ID, j.Attempt, j.Fleet, j.Box); err != nil {
		t.Fatal(err)
	}
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	j = row.Job
	b := []byte("demo executable bytes")
	sum := sha256.Sum256(b)
	out := demobuild.Result{JobID: j.ID, Attempt: j.Attempt, SourceSHA256: j.SourceSHA256, BundleSHA256: j.BundleSHA256, BinarySHA256: hex.EncodeToString(sum[:]), BinarySize: int64(len(b))}
	if err := s.storeDemoResult(t.Context(), j, out, b); err != nil {
		t.Fatal(err)
	}
	if err := s.store.db.QueryRow(`SELECT spool_path FROM demo_jobs WHERE id=?`, j.ID).Scan(&out.BinaryPath); err != nil {
		t.Fatal(err)
	}
	d, err = s.store.demoByID(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s, d, j, out
}

func TestDemoPublishRechecksLifetime(t *testing.T) {
	for _, which := range []string{"expired", "deleted", "replaced", "generation", "attempt", "result", "path"} {
		t.Run(which, func(t *testing.T) {
			s, d, j, out := demoPublishFixture(t)
			switch which {
			case "expired":
				_, _ = s.store.db.Exec(`UPDATE apps SET expires_at=1 WHERE demo_id=?`, d.ID)
			case "deleted":
				_, _ = s.store.db.Exec(`UPDATE apps SET deleted_at=1 WHERE demo_id=?`, d.ID)
			case "replaced":
				_, _ = s.store.db.Exec(`UPDATE apps SET lifetime='replacement' WHERE demo_id=?`, d.ID)
			case "generation":
				_, _ = s.store.db.Exec(`UPDATE demo_apps SET generation=generation+1 WHERE demo_id=?`, d.ID)
			case "attempt":
				j.Attempt++
			case "result":
				out.BinarySHA256 = hex.EncodeToString(make([]byte, 32))
			case "path":
				out.BinaryPath = "/not-a-console-spool"
			}
			if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err == nil {
				t.Fatal("fenced publication accepted")
			}
			if _, _, err := s.cfg.Releases.Get(t.Context(), release.ChannelKey(j.Account, j.App, "edge")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("promotion occurred: %v", err)
			}
		})
	}
}

func TestDemoUsesRealReleasePath(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	for range 2 {
		if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
			t.Fatal(err)
		}
	}
	version := "v0.0.0-demo.1"
	m, err := release.GetManifest(t.Context(), s.cfg.Releases, j.Account, j.App, version)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != "binary" || m.Swap != release.DemandHold || m.Stateless || m.Capabilities != nil || len(m.Artifacts) != 1 {
		t.Fatalf("manifest: %+v", m)
	}
	b, _, err := s.cfg.Releases.Get(t.Context(), release.ArtifactKey(j.Account, j.App, version, "linux-arm64"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != out.BinarySHA256 {
		t.Fatal("artifact digest changed")
	}
	rec, err := provision.GetRecord(t.Context(), s.cfg.Releases, j.Account, j.App, j.Host)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Demo == nil || rec.Demo.ID != d.ID || rec.Region != "fleet/"+j.Fleet || rec.FleetBox != j.Box || rec.FleetBoxAt == "" || !rec.HibernateOrDefault() {
		t.Fatalf("record: %+v", rec)
	}
	pm, err := provision.GetManifest(t.Context(), s.cfg.Releases, j.Account, j.App)
	if err != nil || pm.Domain != s.cfg.Demo.Domain {
		t.Fatalf("domain: %+v %v", pm, err)
	}
	var state string
	if err := s.store.db.QueryRow(`SELECT state FROM demo_jobs WHERE id=?`, j.ID).Scan(&state); err != nil || state != "ready" {
		t.Fatalf("premature live: %s %v", state, err)
	}
}

func TestDemoFleetOnly(t *testing.T) {
	for _, which := range []string{"account", "fleet", "stale", "box", "flat"} {
		t.Run(which, func(t *testing.T) {
			s, d, j, out := demoPublishFixture(t)
			switch which {
			case "account":
				s.cfg.Demo.Account = "other"
			case "fleet":
				s.cfg.Demo.Fleet = "other"
			case "stale":
				s.demoJobs.peers["box"].seen = time.Now().Add(-time.Hour)
			case "box":
				d.AssignedBox = "other"
			case "flat":
				s.demoJobs.peers["box"].ready.Capability = ""
			}
			if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err == nil {
				t.Fatal("ineligible placement published")
			}
		})
	}
}

func TestDemoCapabilities(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	acct, err := s.store.AccountByID(d.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	life, _ := s.store.AppLife(d.AccountID, d.App)
	for _, action := range []string{"email", "store", "schedules", "sidecars", "customDomain", "rename", "move", "seed", "run", "interactive", "controlPlane"} {
		msg, code := s.temporaryRefusal(acct, d.App, action)
		if code != 409 || msg != demoCopy["DEMO-POLICY"] {
			t.Errorf("%s: %d %s", action, code, msg)
		}
	}
	if err := s.keepApp(context.Background(), acct, d.App, time.Now()); err == nil {
		t.Error("keep accepted")
	}
	if _, err := s.setAppTTL(context.Background(), acct, d.App, time.Hour, time.Now()); err == nil {
		t.Error("TTL accepted")
	}
	after, _ := s.store.AppLife(d.AccountID, d.App)
	if after.ExpiresAt != life.ExpiresAt {
		t.Error("expiry changed")
	}
}

func TestDemoDomainRouting(t *testing.T) {
	s, _, _, _ := demoPublishFixture(t)
	for _, host := range []string{s.cfg.Demo.Domain, "unknown." + s.cfg.Demo.Domain, "*." + s.cfg.Demo.Domain, "deep.unknown." + s.cfg.Demo.Domain} {
		if s.domainHostPolicy(namespaceView{}, host, "other") != hostReserved {
			t.Errorf("reserved demo zone accepted: %s", host)
		}
	}
	if s.domainHostPolicy(namespaceView{}, "shop.example.com", "other") != hostOpen {
		t.Error("ordinary domain changed")
	}
}

func TestDemoPublishRestartWaitsForWorker(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	// A restarted server has recovered SQL and spools before any stream connects.
	peers := s.demoJobs.peers
	s.demoJobs.peers = nil
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil || row.State != "ready" {
		t.Fatalf("restart lost durable publication: state=%s err=%v", row.State, err)
	}
	s.demoJobs.peers = peers
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
}

func TestDemoPublishCrashReplay(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	first, _, err := s.cfg.Releases.Get(t.Context(), release.ChannelKey(j.Account, j.App, "edge"))
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after the remote effect but before each progress write.
	for _, stage := range []string{"", "policy", "shipped", "promoted"} {
		if _, err := s.store.db.Exec(`UPDATE demo_jobs SET publish_stage=? WHERE id=?`, stage, j.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		got, _, err := s.cfg.Releases.Get(t.Context(), release.ChannelKey(j.Account, j.App, "edge"))
		if err != nil || string(got) != string(first) {
			t.Fatalf("replay changed pointer: %s %v", stage, err)
		}
	}
}

func TestDemoPublishStartingDeadlineSurvivesReplay(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(-time.Second).UnixNano()
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET publish_stage='promoted',starting_until=? WHERE id=?`, until, j.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err == nil {
		t.Fatal("replay extended starting deadline")
	}
	var got int64
	if err := s.store.db.QueryRow(`SELECT starting_until FROM demo_jobs WHERE id=?`, j.ID).Scan(&got); err != nil || got != until {
		t.Fatalf("deadline moved: %d %v", got, err)
	}
}

func TestDemoPublishLeaseRecheckedAfterShip(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET publish_stage='shipped' WHERE id=?`, j.ID); err != nil {
		t.Fatal(err)
	}
	s.cfg.Bucket = "configured-bucket"
	s.cfg.PolicyLease = nil
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err == nil {
		t.Fatal("promotion boundary accepted without writer lease")
	}
}

func TestDemoCapabilitiesHTTPDoors(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	s.interactive = newInteractiveHub()
	s.cli = newCLILimits()
	if err := s.store.AddMember(d.AccountID, "owner@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	doors := map[string]http.HandlerFunc{
		"email": s.handleAPIEmailDeclare, "store": s.handleAPIStoreCreate, "schedules": s.handleAPIScheduleSet,
		"sidecars": s.handleAPISidecarCreate, "customDomain": s.handleAPIDomainAttach, "keep": s.handleAPIAppKeep, "ttl": s.handleAPIAppTTL,
		"move": s.handleAPIInstanceMoveRequest, "seed": s.handleAPIInstanceCreate, "run": s.handleAPIRunCreate, "interactive": s.handleAPIInteractive, "ship": s.handleAPIShip,
	}
	for name, handler := range doors {
		t.Run(name, func(t *testing.T) {
			method := "POST"
			if name == "interactive" {
				method = "GET"
			}
			r := httptest.NewRequest(method, "/api/cli/apps/"+d.AccountSqid+"/"+d.App+"/"+name, strings.NewReader(`{}`))
			r.SetPathValue("account", d.AccountSqid)
			r.SetPathValue("app", d.App)
			r.SetPathValue("host", d.Host)
			r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: "owner@example.com"}))
			w := httptest.NewRecorder()
			handler(w, r)
			if w.Code != 409 || !strings.Contains(w.Body.String(), demoCopy["DEMO-POLICY"]) {
				t.Errorf("door status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

type demoBoundaryStore struct {
	release.Store
	after func(string)
}

func (s demoBoundaryStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	tag, err := s.Store.Put(ctx, key, body, etag)
	if err == nil && s.after != nil {
		s.after(key)
	}
	return tag, err
}
func TestDemoPublishBoundaryLifetimeFences(t *testing.T) {
	for _, boundary := range []string{"policy", "manifest", "promotion"} {
		t.Run(boundary, func(t *testing.T) {
			s, d, j, out := demoPublishFixture(t)
			key := release.ManifestKey(j.Account, j.App, demoVersion(j))
			if boundary == "policy" {
				key = "control/app-policy/" + j.Account + "/" + j.App + ".json"
			}
			if boundary == "promotion" {
				key = release.ChannelKey(j.Account, j.App, "edge")
			}
			fired := false
			s.cfg.Releases = demoBoundaryStore{Store: s.cfg.Releases, after: func(got string) {
				if got == key {
					fired = true
					_, err := s.store.db.Exec(`UPDATE apps SET expires_at=1 WHERE demo_id=?`, d.ID)
					if err != nil {
						t.Fatal(err)
					}
				}
			}}
			if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err == nil {
				t.Fatal("expired publication continued")
			}
			if !fired {
				t.Fatal("boundary not exercised")
			}
			if _, _, err := s.cfg.Releases.Get(t.Context(), provision.RecordKey(j.Account, j.App, j.Host)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expired result created startable record: %v", err)
			}
			if boundary != "promotion" {
				if _, _, err := s.cfg.Releases.Get(t.Context(), release.ChannelKey(j.Account, j.App, "edge")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expired result promoted: %v", err)
				}
			}
		})
	}
}

func TestDemoPublishTimeoutReleasesSlot(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET starting_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixNano(), j.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil || row.State != "failed" {
		t.Fatalf("timeout state=%s err=%v", row.State, err)
	}
	current, err := s.store.demoByID(t.Context(), d.ID)
	if err != nil || current.ActiveJobID != "" {
		t.Fatal("timeout retained active slot")
	}
	r := httptest.NewRequest("GET", "/api/demo/jobs/"+j.ID, nil)
	r.RemoteAddr = "192.0.2.1:1000"
	r.SetPathValue("jobID", j.ID)
	w := httptest.NewRecorder()
	s.handleDemoStatus(w, r)
	if !strings.Contains(w.Body.String(), demoCopy["DEMO-BUILD-FAILED"]) || strings.Contains(w.Body.String(), demoVersion(j)) {
		t.Fatalf("timeout status: %s", w.Body.String())
	}
}

func TestDemoPublishPlacementValidationBeforePromotion(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	if err := provision.PutManifest(t.Context(), s.cfg.Releases, j.Account, j.App, provision.Manifest{Schema: 1, App: j.App, Domain: "other.example.com", Channel: "edge"}); err != nil {
		t.Fatal(err)
	}
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err == nil {
		t.Fatal("conflicting placement accepted")
	}
	if _, _, err := s.cfg.Releases.Get(t.Context(), release.ChannelKey(j.Account, j.App, "edge")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("placement validation changed current version: %v", err)
	}
}

func TestDemoPublishResultStartsDeadline(t *testing.T) {
	s, _, j, _ := demoPublishFixture(t)
	var until int64
	if err := s.store.db.QueryRow(`SELECT starting_until FROM demo_jobs WHERE id=?`, j.ID).Scan(&until); err != nil {
		t.Fatal(err)
	}
	remaining := time.Until(time.Unix(0, until))
	if remaining <= 0 || remaining > demoStartWindow {
		t.Fatalf("ready result has no bounded starting deadline: %v", remaining)
	}
}

func TestDemoProbeStillChecksApp(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	for _, tt := range []struct {
		name, version, body string
		status              int
		want                bool
	}{
		{"app", "v1", "<body>shop</body>", 200, true},
		{"empty", "v1", "", 200, true},
		{"no-content", "v1", "", 204, true},
		{"wrong-version", "v0", "<body>shop</body>", 200, false},
		{"redirect", "v1", "<body>shop</body>", 302, false},
		{"app-failure", "v1", "<body>shop</body>", 500, false},
		{"reserved-stylesheet", "", "body{}", 200, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != "GET" || r.URL.Path != "/" || r.Host != d.Host || r.Header.Get("Cache-Control") != "no-cache" {
					t.Error("probe changed")
				}
				w.Header().Set("X-Carlos-Version", tt.version)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				if tt.status == 302 {
					w.Header().Set("Location", "/next")
				}
				w.WriteHeader(tt.status)
				if tt.status != 204 {
					_, _ = io.WriteString(w, tt.body)
				}
			}))
			defer server.Close()
			base := server.Client().Transport
			s.demoTransport = demoReadyTransport(func(r *http.Request) (*http.Response, error) {
				// Change only the test dial target. The production probe and HTTP Host
				// still use the canonical demo identity and never follow a redirect.
				q := r.Clone(r.Context())
				q.URL.Host = strings.TrimPrefix(server.URL, "https://")
				return base.RoundTrip(q)
			})
			ready, err := s.demoReady(t.Context(), d, "v1")
			if err != nil || ready != tt.want || calls != 1 {
				t.Fatalf("ready=%v err=%v requests=%d", ready, err, calls)
			}
		})
	}
}

// demoOrderStore records every Get and Put key, in order.
type demoOrderStore struct {
	release.Store
	mu  *sync.Mutex
	ops *[]string
}

func (s demoOrderStore) note(op string) {
	s.mu.Lock()
	*s.ops = append(*s.ops, op)
	s.mu.Unlock()
}

func (s demoOrderStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.note("get " + key)
	return s.Store.Get(ctx, key)
}

func (s demoOrderStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	s.note("put " + key)
	return s.Store.Put(ctx, key, body, etag)
}

// Fable final P3 (#1357): the demo's deny-all policy is announced after its
// policy attempt is released, as every other writer's is, so the bump never
// spends the attempt's window before the pipeline read. Fails if the serial
// moves before the stage's pipeline read.
func TestDemoPublishAnnouncesThePolicyAfterItsAttempt(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	var mu sync.Mutex
	var ops []string
	s.cfg.Releases = demoOrderStore{Store: s.cfg.Releases, mu: &mu, ops: &ops}
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	doc, _, err := release.ReadSerial(t.Context(), s.cfg.Releases)
	if err != nil || doc.AppPolicyRev == "" {
		t.Fatalf("the demo policy write was not announced: %+v %v", doc, err)
	}
	mu.Lock()
	defer mu.Unlock()
	pipeline, serial := slices.Index(ops, "get "+release.PipelineKey(j.Account, j.App)), slices.Index(ops, "put "+release.SerialKey)
	if pipeline < 0 || serial < 0 || serial < pipeline {
		t.Fatalf("the serial moved at op %d, the pipeline was read at op %d; want the announcement after the policy stage: %q", serial, pipeline, ops)
	}
}
