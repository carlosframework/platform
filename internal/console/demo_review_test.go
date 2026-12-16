package console

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func TestDemoStatusOnlyShippedVersion(t *testing.T) {
	for _, tc := range []struct {
		state, stage, message string
		version               bool
	}{
		{"failed", "", "The demo build failed. Send another update with the same token.", false},
		{"ready", "", "The demo is starting.", false},
		{"ready", "policy", "The demo is starting.", false},
		{"ready", "shipped", "The demo is starting.", true},
		{"failed", "shipped", "The demo could not start. Send another update with the same token.", true},
		{"published", "starting", "The demo is live.", true},
	} {
		t.Run(tc.state+"/"+tc.stage, func(t *testing.T) {
			s, _, j, _ := demoPublishFixture(t)
			if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state=?,publish_stage=? WHERE id=?`, tc.state, tc.stage, j.ID); err != nil {
				t.Fatal(err)
			}
			if tc.state == "failed" && tc.stage == "" {
				raw, err := json.Marshal(demobuild.Result{Diagnostics: []demobuild.Diagnostic{{File: "main.go", Line: 1, Message: "syntax error"}}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.store.db.Exec(`UPDATE demo_jobs SET result=? WHERE id=?`, raw, j.ID); err != nil {
					t.Fatal(err)
				}
			}
			r := httptest.NewRequest("GET", "/api/demo/jobs/"+j.ID, nil)
			r.SetPathValue("jobID", j.ID)
			w := httptest.NewRecorder()
			s.handleDemoStatus(w, r)
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			_, has := out["version"]
			if has != tc.version || out["message"] != tc.message {
				t.Fatalf("status=%s", w.Body.String())
			}
		})
	}
}

func TestDemoRegionSetOperatorDoor(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	s.cli = newCLILimits()
	if err := s.store.AddMember(OpsAccountID, "operator@example.com", RoleOwner, time.Unix(d.CreatedAt, 0)); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPut, "/api/cli/apps/"+d.AccountSqid+"/"+d.App+"/region?exact=sqid", strings.NewReader(`{"region":"ie"}`))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("account", d.AccountSqid)
	r.SetPathValue("app", d.App)
	r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: "operator@example.com"}))
	w := httptest.NewRecorder()
	s.handleAPIAppRegionSet(w, r)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), demoCopy["DEMO-POLICY"]) {
		t.Fatalf("region: %d %s", w.Code, w.Body.String())
	}
}

func TestDemoZoneRecordCreators(t *testing.T) {
	for _, lifetime := range []bool{false, true} {
		for _, host := range []string{"demos.example.com", "shop.demos.example.com", "deep.shop.demos.example.com"} {
			t.Run(host+map[bool]string{false: "/marked", true: "/lifetime"}[lifetime], func(t *testing.T) {
				s, _, _, _ := demoPublishFixture(t)
				s.cfg.Demo.Domain = "demos.example.com"
				s.cfg.Demo.Enabled = false
				rec := provision.Record{Schema: 1, Account: "other", App: "shop", Host: host, Channel: "edge", Kind: "static"}
				var err error
				if lifetime {
					_, err = s.createRecordWithLifetime(t.Context(), testSigninHold(s), rec, "life")
				} else {
					_, err = s.createRecordMarked(t.Context(), rec)
				}
				var refusal *hostsUsedError
				if !errors.As(err, &refusal) || refusal.ref.Msg != demoCopy["DEMO-POLICY"] {
					t.Fatalf("reservation: %v", err)
				}
				if _, _, err = s.cfg.Releases.Get(t.Context(), provision.RecordKey(rec.Account, rec.App, rec.Host)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("record created: %v", err)
				}
			})
		}
	}
}

// Fail the next matching remote operation at a durable publication boundary.
// The serial is not one: the app-policy announcement after a round (#1357)
// logs a failure and never fails publication, so it is never the fault's
// target.
type demoPublishFaultStore struct {
	release.Store
	stage           func() string
	want, operation string
	fault           error
	hit             bool
}

func (s *demoPublishFaultStore) fail(op, key string) error {
	if !s.hit && op == s.operation && key != release.SerialKey && s.stage() == s.want {
		s.hit = true
		return s.fault
	}
	return nil
}
func (s *demoPublishFaultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := s.fail("get", key); err != nil {
		return nil, "", err
	}
	return s.Store.Get(ctx, key)
}
func (s *demoPublishFaultStore) Put(ctx context.Context, key string, b []byte, etag string) (string, error) {
	if err := s.fail("put", key); err != nil {
		return "", err
	}
	return s.Store.Put(ctx, key, b, etag)
}

type demoReadyTransport func(*http.Request) (*http.Response, error)

func (f demoReadyTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func demoAcceptReadiness(s *Server, version string) {
	s.demoTransport = demoReadyTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Carlos-Version": []string{version}}, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
}
func TestDemoPublishTransientStageRetry(t *testing.T) {
	for _, stage := range []string{"", "policy", "shipped", "promoted"} {
		for _, operation := range []string{"get", "put"} {
			for _, fault := range []error{errors.New("store: 503 unavailable"), context.Canceled} {
				t.Run(stage+"/"+operation+"/"+fault.Error(), func(t *testing.T) {
					s, d, j, _ := demoPublishFixture(t)
					until := int64(0)
					if err := s.store.db.QueryRow(`SELECT starting_until FROM demo_jobs WHERE id=?`, j.ID).Scan(&until); err != nil {
						t.Fatal(err)
					}
					base := s.cfg.Releases
					fs := &demoPublishFaultStore{Store: base, want: stage, operation: operation, fault: fault, stage: func() string {
						var got string
						if err := s.store.db.QueryRow(`SELECT publish_stage FROM demo_jobs WHERE id=?`, j.ID).Scan(&got); err != nil {
							t.Fatal(err)
						}
						return got
					}}
					s.cfg.Releases = fs
					demoAcceptReadiness(s, demoVersion(j))
					if err := s.publishReadyDemos(t.Context()); err != nil {
						t.Fatal(err)
					}
					row, err := s.readDemoJob(t.Context(), j.ID)
					if !fs.hit || err != nil || row.State != "ready" || fs.stage() != stage {
						t.Fatalf("transient failure lost progress: hit=%v state=%s stage=%s err=%v", fs.hit, row.State, fs.stage(), err)
					}
					// A fresh console reopens the SQL/spool after the failed attempt.
					s.cfg.Releases = base
					s = reopenDemoJobs(t, s)
					demoAcceptReadiness(s, demoVersion(j))
					if err := s.publishReadyDemos(t.Context()); err != nil {
						t.Fatal(err)
					}
					row, err = s.readDemoJob(t.Context(), j.ID)
					if err != nil || row.State != "published" {
						t.Fatalf("retry: %s %v", row.State, err)
					}
					current, err := s.store.demoByID(t.Context(), d.ID)
					if err != nil || current.Generation != d.Generation || current.UpdateAttempts != d.UpdateAttempts || current.ActiveJobID != "" {
						t.Fatalf("retry spent budget or retained slot: %+v %v", current, err)
					}
					var after int64
					if err := s.store.db.QueryRow(`SELECT starting_until FROM demo_jobs WHERE id=?`, j.ID).Scan(&after); err != nil || after != until {
						t.Fatalf("deadline changed: %d %d %v", until, after, err)
					}
					ptr, err := release.Channel(t.Context(), base, s.cfg.ReleasePub, j.Account, j.App, "edge")
					if err != nil || ptr.Version != demoVersion(j) {
						t.Fatalf("live/channel disagree: %+v %v", ptr, err)
					}
				})
			}
		}
	}
}

func TestDemoPublishLeaseHeldRetry(t *testing.T) {
	s, d, j, _ := demoPublishFixture(t)
	s.cfg.Bucket = "test-bucket"
	leaser := &fakePolicyLeaser{err: &lease.HeldError{Owner: "outgoing-console", ExpiresAt: time.Now().Add(time.Minute)}}
	s.cfg.PolicyLease = leaser.leaser
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil || row.State != "ready" {
		t.Fatalf("lease contention failed job: %s %v", row.State, err)
	}
	leaser.err = nil
	demoAcceptReadiness(s, demoVersion(j))
	t.Cleanup(func() { s.ReleasePolicyWriter(context.Background()) })
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	row, err = s.readDemoJob(t.Context(), j.ID)
	current, _ := s.store.demoByID(t.Context(), d.ID)
	if err != nil || row.State != "published" || current.UpdateAttempts != d.UpdateAttempts {
		t.Fatalf("lease retry: %s %+v %v", row.State, current, err)
	}
}

func TestDemoCapabilitiesBrowserDoors(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	if err := s.store.AddMember(d.AccountID, "owner@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	token, err := s.store.CreateSession("owner@example.com", "test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for name, handler := range map[string]http.HandlerFunc{"rename": s.handleAppRename, "controlPlane": s.handleAppControlPlaneSet} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/a/"+d.AccountSqid+"/apps/"+d.App+"/"+name, strings.NewReader("csrf="+token))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
			r.SetPathValue("sqid", d.AccountSqid)
			r.SetPathValue("app", d.App)
			w := httptest.NewRecorder()
			handler(w, r)
			if w.Code != 409 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), demoCopy["DEMO-POLICY"]) {
				t.Fatalf("browser refusal: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestDemoZoneSeedImportDoors(t *testing.T) {
	lifetimesFor(t, func(t *testing.T, on func(*testing.T, markCase)) {
		for _, door := range markDoors {
			if door.name != "seed" && door.name != "import" {
				continue
			}
			t.Run(door.name, func(t *testing.T) {
				c := door.build(t)
				on(t, c)
				c.fx.srv.cfg.Demo.Domain = fromDomain
				code, body := c.create(t)
				if code != 409 || !strings.Contains(body, demoCopy["DEMO-POLICY"]) {
					t.Fatalf("reserved host: %d %s", code, body)
				}
				if recordPresent(t, c, c.recordKey) {
					t.Fatal("reserved host record created")
				}
			})
		}
	})
}

func TestDemoZoneDescriptorDoesNotAuthorizeCreate(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	rec, err := provision.GetRecord(t.Context(), s.cfg.Releases, j.Account, j.App, j.Host)
	if err != nil {
		t.Fatal(err)
	}
	// Even the exact signed identity cannot grant an ordinary caller access.
	for _, create := range []func() error{
		func() error { _, err := s.createRecordMarked(t.Context(), *rec); return err },
		func() error {
			_, err := s.createRecordWithLifetime(t.Context(), testSigninHold(s), *rec, j.Lifetime)
			return err
		},
		func() error { return s.createSeedRecord(t.Context(), testSigninHold(s), seedCreate{}, *rec) },
	} {
		err := create()
		var ref *hostsUsedError
		if !errors.As(err, &ref) || ref.ref.Msg != demoCopy["DEMO-POLICY"] {
			t.Fatalf("descriptor authorized an ordinary create: %v", err)
		}
	}
}

func TestDemoPublishPrePromotionTerminalAndDeadline(t *testing.T) {
	for _, which := range []string{"policy", "timeout"} {
		t.Run(which, func(t *testing.T) {
			s, d, j, _ := demoPublishFixture(t)
			if which == "policy" {
				if err := provision.PutManifest(t.Context(), s.cfg.Releases, j.Account, j.App, provision.Manifest{Schema: 1, App: j.App, Domain: "other.example.com", Channel: "edge"}); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := s.store.db.Exec(`UPDATE demo_jobs SET starting_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixNano(), j.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.publishReadyDemos(t.Context()); err != nil {
				t.Fatal(err)
			}
			row, err := s.readDemoJob(t.Context(), j.ID)
			current, _ := s.store.demoByID(t.Context(), d.ID)
			if err != nil || row.State != "failed" || current.ActiveJobID != "" {
				t.Fatalf("terminal: %s %+v %v", row.State, current, err)
			}
			if _, _, err := s.cfg.Releases.Get(t.Context(), release.ChannelKey(j.Account, j.App, "edge")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("terminal published channel: %v", err)
			}
		})
	}
}

func TestDemoZoneFirstDeployAndAttach(t *testing.T) {
	f := newFromFixture(t, 0)
	s := f.fx.srv
	s.cfg.Demo.Domain = fromDomain
	// createDeployInstance and mintPlatformHost both use instanceCreate.
	for _, kind := range []string{"instance", "static"} {
		code, out := f.create(t, `{"host":"shop.`+fromDomain+`","kind":"`+kind+`"}`)
		if code != 409 || out["error"] != demoCopy["DEMO-POLICY"] {
			t.Fatalf("first deploy %s: %d %v", kind, code, out)
		}
	}
	acct, err := s.store.AccountBySqid("bab")
	if err != nil {
		t.Fatal(err)
	}
	_, ref := s.attachDomain(t.Context(), testSigninHold(s), acct, fromApp, "alias."+fromDomain, "static", "stable", "operator@example.com")
	if ref == nil || ref.Status != 409 || ref.Msg != demoCopy["DEMO-POLICY"] {
		t.Fatalf("attach: %+v", ref)
	}
}

func TestDemoPublishCancellationAfterChannelWrite(t *testing.T) {
	s, _, j, _ := demoPublishFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	base := s.cfg.Releases
	s.cfg.Releases = demoBoundaryStore{Store: base, after: func(key string) {
		if key == release.ChannelKey(j.Account, j.App, "edge") {
			cancel()
		}
	}}
	if err := s.publishReadyDemos(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil || row.State != "ready" {
		t.Fatalf("uncertain promotion failed: %s %v", row.State, err)
	}
	before, err := release.Channel(t.Context(), base, s.cfg.ReleasePub, j.Account, j.App, "edge")
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.Releases = base
	s = reopenDemoJobs(t, s)
	demoAcceptReadiness(s, demoVersion(j))
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := release.Channel(t.Context(), base, s.cfg.ReleasePub, j.Account, j.App, "edge")
	if err != nil || after.Version != before.Version || len(after.History) != len(before.History) {
		t.Fatalf("promotion replay: %+v %+v %v", before, after, err)
	}
	row, err = s.readDemoJob(t.Context(), j.ID)
	if err != nil || row.State != "published" {
		t.Fatalf("replay: %s %v", row.State, err)
	}
}

func TestDemoPublishUpdatePlacementRetry(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	demoAcceptReadiness(s, demoVersion(j))
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, err := s.store.demoByID(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.enqueueDemo(t.Context(), current, demoJobSource())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pickupDemo(t.Context(), next.ID, next.Attempt, next.Fleet, next.Box); err != nil {
		t.Fatal(err)
	}
	row, err := s.readDemoJob(t.Context(), next.ID)
	if err != nil {
		t.Fatal(err)
	}
	next = row.Job
	out.JobID, out.Attempt, out.BinaryPath = next.ID, next.Attempt, ""
	if err := s.storeDemoResult(t.Context(), next, out, []byte("demo executable bytes")); err != nil {
		t.Fatal(err)
	}
	fs := &demoPublishFaultStore{Store: s.cfg.Releases, want: "promoted", operation: "get", fault: errors.New("store: 503 unavailable"), stage: func() string {
		var stage string
		if err := s.store.db.QueryRow(`SELECT publish_stage FROM demo_jobs WHERE id=?`, next.ID).Scan(&stage); err != nil {
			t.Fatal(err)
		}
		return stage
	}}
	s.cfg.Releases = fs
	demoAcceptReadiness(s, demoVersion(next))
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	ptr, err := release.Channel(t.Context(), fs, s.cfg.ReleasePub, next.Account, next.App, "edge")
	if err != nil || ptr.Version != demoVersion(next) || next.Generation != 2 {
		t.Fatalf("update not promoted: %+v %v", ptr, err)
	}
	row, err = s.readDemoJob(t.Context(), next.ID)
	if err != nil || row.State != "ready" || !fs.hit {
		t.Fatalf("promoted update failed: %s %v", row.State, err)
	}
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	row, err = s.readDemoJob(t.Context(), next.ID)
	if err != nil || row.State != "published" {
		t.Fatalf("next pass: %s %v", row.State, err)
	}
}
