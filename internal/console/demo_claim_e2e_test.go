package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

func claimE2ESource(t *testing.T) (*Server, string, DemoRow) {
	t.Helper()
	s, _ := demoJobServer(t)
	s.cfg.Releases = s.cfg.Releases.(*demoCountingStore).Store
	s.cfg.Demo.Account = domains.Sqid(42)
	if _, err := s.store.db.Exec(`UPDATE accounts SET sqid=? WHERE id=42`, s.cfg.Demo.Account); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err = reg.UpsertFleet(registry.Fleet{Name: s.cfg.Demo.Fleet, Account: s.cfg.Demo.Account, Bucket: "demo-data"}); err != nil {
		t.Fatal(err)
	}
	acct, err := s.store.AccountByID(42)
	if err != nil {
		t.Fatal(err)
	}
	if err = WriteAccountManifest(t.Context(), s.cfg.Releases, acct.ID, acct.Sqid, acct.Name, acct.CreatedAt); err != nil {
		t.Fatal(err)
	}
	in := demoTestAdmission(t, s.cfg.Demo)
	in.AccountSqid = s.cfg.Demo.Account
	d, err := s.store.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	claimActivationFixture(t, s)
	s.challengeSem = make(chan struct{}, challengeSendSlots)
	s.challengeSent = make(chan struct{}, 512)
	// Mail and OAuth discovery are local; no external provider is contacted.
	s.km.httpc = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}
	dataRoot := t.TempDir()
	s.cfg.SeedData = release.NewDirStore(dataRoot)
	locksFromSeedData(s)
	s.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
		return lsfile.NewReplicaClient(filepath.Join(dataRoot, prefix)), nil
	})
	s.seedScratch = newSeedScratch(t.TempDir(), func(string) (int64, error) { return 4 << 30, nil })
	return s, in.ClaimCode, d
}

// The fake builder returns workstation-built bytes through the existing result
// store. Enqueue, publication, generation changes and signed artifacts are real.
func claimE2EPublish(t *testing.T, s *Server, d DemoRow, archive, binary []byte) DemoRow {
	t.Helper()
	h := sha256.Sum256(archive)
	src := demobuild.Source{Archive: archive, SHA256: hex.EncodeToString(h[:])}
	j, err := s.enqueueDemo(t.Context(), d, src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.pickupDemo(t.Context(), j.ID, j.Attempt, j.Fleet, j.Box); err != nil {
		t.Fatal(err)
	}
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	j = row.Job
	h = sha256.Sum256(binary)
	out := demobuild.Result{JobID: j.ID, Attempt: j.Attempt, SourceSHA256: j.SourceSHA256, BundleSHA256: j.BundleSHA256, BinarySHA256: hex.EncodeToString(h[:]), BinarySize: int64(len(binary))}
	if err = s.storeDemoResult(t.Context(), j, out, binary); err != nil {
		t.Fatal(err)
	}
	if err = s.store.db.QueryRow(`SELECT spool_path FROM demo_jobs WHERE id=?`, j.ID).Scan(&out.BinaryPath); err != nil {
		t.Fatal(err)
	}
	d, err = s.store.demoByID(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	if err = s.finishDemoPublish(t.Context(), j, true); err != nil {
		t.Fatal(err)
	}
	d, err = s.store.demoByID(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func claimSocketClient(socket string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
}
func claimSocketValue(t *testing.T, c *http.Client, method, value, want string) {
	t.Helper()
	r, err := http.NewRequest(method, "http://app/?value="+value, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || string(b) != want {
		t.Fatalf("app: %d %q %v, want %q", resp.StatusCode, b, err, want)
	}
}

func TestDemoClaimEmailToPermanent(t *testing.T) {
	archives, arm, native := demoE2EBuilds(t)
	for _, accountMode := range []string{"newAccount", "selectedExisting"} {
		t.Run(accountMode, func(t *testing.T) {
			s, token, d := claimE2ESource(t)
			dir, err := os.MkdirTemp(os.Getenv("TMPDIR"), "claim-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			dbPath := filepath.Join(dir, "source.db")
			d = claimE2EPublish(t, s, d, archives[0], arm[0])
			stop := demoE2EStart(t, native[0], dbPath, filepath.Join(dir, "one.sock"))
			client := claimSocketClient(filepath.Join(dir, "one.sock"))
			defer client.CloseIdleConnections()
			claimSocketValue(t, client, "POST", "before", "one:before")
			stop()
			d = claimE2EPublish(t, s, d, archives[1], arm[1])
			stop = demoE2EStart(t, native[1], dbPath, filepath.Join(dir, "two.sock"))
			client = claimSocketClient(filepath.Join(dir, "two.sock"))
			defer client.CloseIdleConnections()
			claimSocketValue(t, client, "GET", "", "two:before")
			claimSocketValue(t, client, "POST", "latest", "two:latest")
			var selected *Account
			if accountMode == "selectedExisting" {
				claimAccount(t, s, 501, "shop@example.com", RoleOwner)
				selected = claimAccount(t, s, 502, "shop@example.com", RoleMember)
			}
			started := time.Now()
			flow, w := claimStart(t, s, token, "shop@example.com", "")
			if w.Code != 202 {
				t.Fatalf("email start: %d %s", w.Code, w.Body)
			}
			code, _ := claimMail(t, s, s.consoleMail.(*fakeConsoleMail))
			w = claimVerify(s, flow, code)
			if selected != nil {
				if w.Code != 200 || !strings.Contains(w.Body.String(), "account_required") {
					t.Fatalf("picker: %d %s", w.Code, w.Body)
				}
				w = claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": flow, "accountId": selected.Sqid})
			}
			if w.Code != 202 {
				t.Fatalf("reserve: %d %s", w.Code, w.Body)
			}
			op, err := s.store.demoClaimOpForFlow(t.Context(), hashToken(flow))
			if err != nil {
				t.Fatal(err)
			}
			if selected != nil && op.Target.AccountID != selected.ID {
				t.Fatal("wrong account")
			}
			if op.Generation != d.Generation || op.Version != "v0.0.0-demo."+strconv.FormatInt(d.Generation, 10) {
				t.Fatalf("old generation: %+v", op)
			}
			// The mutation witness disconnects coordinator execution, leaving
			// the ordinary pickup/data/result assertions unchanged.
			if os.Getenv("CARLOS_DEMO_CLAIM_DISCONNECT_TEST") != "1" {
				claimAdvance(t, s, op)
			}
			if _, err = s.demoClaimPickup(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
				t.Fatal(err)
			}
			stop() // Fake root proves stop before the exporter reads SQLite.
			if st, err := os.Stat(dbPath + "-wal"); err != nil || st.Size() == 0 {
				t.Fatalf("no actual WAL to copy: %v", err)
			}
			if err = s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
				t.Fatal(err)
			}
			claimAdvance(t, s, op)
			snapshot, err := democlaim.ExportSQLite(t.Context(), dir, "source.db", dir)
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(filepath.Dir(snapshot.Path))
			f, err := os.Open(snapshot.Path)
			if err != nil {
				t.Fatal(err)
			}
			api := httptest.NewServer(s.mux)
			defer api.Close()
			r, err := http.NewRequest("POST", api.URL+"/api/box/demo-claims/"+op.ID+"/snapshot", f)
			if err != nil {
				t.Fatal(err)
			}
			r.ContentLength = snapshot.Bytes
			r.Header.Set("Authorization", "Bearer worker-token")
			r.Header.Set("Carlos-Tunnel-Name", "demo/box")
			r.Header.Set(democlaim.SnapshotBytesHeader, strconv.FormatInt(snapshot.Bytes, 10))
			r.Header.Set(democlaim.SnapshotSHA256Header, snapshot.SHA256)
			r.Header.Set("Content-Type", "application/vnd.sqlite3")
			resp, err := api.Client().Do(r)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 204 {
				t.Fatalf("snapshot: %d %s %v", resp.StatusCode, body, err)
			}
			data, _, err := s.cfg.SeedData.Get(t.Context(), seeds.SnapshotKey(op.Target.Host, op.Target.SeedID))
			if err != nil {
				t.Fatal(err)
			}
			destDB := filepath.Join(dir, "destination.db")
			if err = os.WriteFile(destDB, data, 0600); err != nil {
				t.Fatal(err)
			}
			destStop := demoE2EStart(t, native[1], destDB, filepath.Join(dir, "dest.sock"))
			defer destStop()
			destClient := claimSocketClient(filepath.Join(dir, "dest.sock"))
			defer destClient.CloseIdleConnections()
			// Fake ordinary seed placement and its first replica acknowledgment. The
			// production coordinator still checks the exact gated host and version.
			s.demoTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != op.Target.Host {
					t.Fatalf("foreign probe %s", r.URL)
				}
				rec, e := provision.GetRecord(r.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host)
				if e != nil {
					return nil, e
				}
				if rec.Seed.State != seeds.StateCommitted {
					if r.Header.Get("Carlos-Import-Verify") == "" {
						t.Fatal("destination ungated before commit")
					}
					if _, e = provision.SetRecordSeed(r.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host, provision.SeedPlace(op.Target.SeedID)); e != nil {
						return nil, e
					}
				}
				req, _ := http.NewRequestWithContext(r.Context(), "GET", "http://app/", nil)
				resp, e := destClient.Do(req)
				if e == nil {
					resp.Header.Set("X-Carlos-Version", op.Version)
				}
				return resp, e
			})
			claimAdvance(t, s, op)
			current, err := s.store.demoClaimOp(t.Context(), op.ID)
			if err != nil || current.Phase != "done" {
				t.Fatalf("completion: %s %v", current.Phase, err)
			}
			claimSocketValue(t, destClient, "GET", "", "two:latest")
			stored, _, err := s.cfg.Releases.Get(t.Context(), release.ArtifactKey(op.Target.Sqid, op.Target.App, op.Version, "linux-arm64"))
			if err != nil || !bytes.Equal(stored, arm[1]) {
				t.Fatal("artifact differs", err)
			}
			rec, err := provision.GetRecord(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host)
			if err != nil || rec.Demo != nil || rec.DemoClaim != nil || rec.FleetBox != "" || rec.Region != s.cfg.Region {
				t.Fatalf("not ordinary placement: %+v %v", rec, err)
			}
			life, err := s.store.AppLife(op.Target.AccountID, op.Target.App)
			if err != nil || life.ExpiresAt != 0 {
				t.Fatal("not permanent", err)
			}
			if _, err = s.store.LookupDemoClaim(t.Context(), token); !errors.Is(err, ErrDemoToken) {
				t.Fatal("claim token lives", err)
			}
			acct, err := s.store.AccountByID(op.Target.AccountID)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.appMutation(t.Context(), acct, op.Target.App, "deploy", func(context.Context) error { return nil }); err != nil {
				t.Fatal("ordinary workflow blocked", err)
			}
			claimSocketValue(t, destClient, "POST", "ordinary", "two:ordinary")
			var credentials int
			if err = s.store.db.QueryRow(`SELECT count(*) FROM cli_tokens WHERE account_id=?`, acct.ID).Scan(&credentials); err != nil || credentials != 0 {
				t.Fatal("claim issued credential", credentials, err)
			}
			notice, _, err := s.cfg.Releases.Get(t.Context(), democlaim.MovedKey)
			if err != nil {
				t.Fatal(err)
			}
			moved, err := democlaim.VerifyMoved(s.cfg.ReleasePub, notice)
			if err != nil || len(moved) != 1 || moved[0].ExpiresAt != op.SourceExpiresAt {
				t.Fatal("moved expiry", moved, err)
			}
			t.Logf("email to permanent: %s, elapsed=%s, artifact=%s, actual WAL restored; fake root/seed placement", accountMode, time.Since(started), op.ArtifactSHA256)
		})
	}
}

func TestDemoClaimFailureKeepsDemo(t *testing.T) {
	for _, failure := range []string{"cap", "wrongCode", "unsupportedPlacement", "copyFailure"} {
		t.Run(failure, func(t *testing.T) {
			if failure == "copyFailure" {
				s, op, _ := claimTransferFixture(t)
				claimAdvance(t, s, op)
				if err := s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
					t.Fatal(err)
				}
				claimAdvance(t, s, op)
				if err := claimSnapshot(t, s, op, []byte("broken SQLite copy")); err == nil {
					t.Fatal("corrupt copy accepted")
				}
				rec, err := provision.GetRecord(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host)
				if err != nil || rec.Seed.State == seeds.StateCommitted {
					t.Fatal("failed copy exposed destination", err)
				}
				claimLocalLeaseServer(t, s)
				if err := s.abortDemoClaim(t.Context(), op.ID, "copy-failed"); err != nil {
					t.Fatal(err)
				}
				if _, err := provision.SetRecordSeed(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host, provision.SeedRolledBack(op.Target.SeedID)); err != nil {
					t.Fatal(err)
				}
				claimAdvance(t, s, op)
				if err := s.ackDemoClaim(t.Context(), op.ID, "abort", uint64(op.Generation)); err != nil {
					t.Fatal(err)
				}
				claimAdvance(t, s, op)
				current, err := s.store.demoClaimOp(t.Context(), op.ID)
				if err != nil || current.Phase != "aborted" {
					t.Fatal(current, err)
				}
				life, err := s.store.AppLife(op.Target.AccountID, op.Target.App)
				if err != nil || life != nil {
					t.Fatal("destination retained", err)
				}
				d, err := s.store.demoByID(t.Context(), op.DemoID)
				if err != nil {
					t.Fatal(err)
				}
				source, err := provision.GetRecord(t.Context(), s.cfg.Releases, d.AccountSqid, d.App, d.Host)
				if err != nil || source.DemoClaim != nil {
					t.Fatal("source still held", err)
				}
				original, err := s.store.AppLife(d.AccountID, d.App)
				if err != nil || original.ExpiresAt != op.SourceExpiresAt {
					t.Fatal("TTL reset", err)
				}
				if err = s.withDemoLocked(t.Context(), d.ID, func(DemoRow, AppLife) error { return nil }); err != nil {
					t.Fatal("demo unavailable after confirmed abort", err)
				}
				return
			}
			s, m, token := claimTestServer(t)
			d, err := s.store.LookupDemoClaim(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			before, _ := s.store.AppLife(d.AccountID, d.App)
			if failure == "wrongCode" {
				flow, _ := claimStart(t, s, token, "shop@example.com", "")
				code, _ := claimMail(t, s, m)
				wrong := "000000"
				if wrong == code {
					wrong = "111111"
				}
				if w := claimVerify(s, flow, wrong); w.Code != 401 {
					t.Fatal("wrong code accepted", w.Code)
				}
			} else {
				f, _ := claimProved(t, s, token, "shop@example.com")
				a := claimAccount(t, s, 501, f.Person, RoleOwner)
				if failure == "cap" {
					s.cfg.PlanCatalog = examplePlanCatalog(t)
					for _, name := range []string{"one", "two", "three"} {
						if _, err = s.store.CreateAppIn(a.ID, name, f.Person, time.Now()); err != nil {
							t.Fatal(err)
						}
					}
				} else {
					s.cfg.AppsDomain = ""
				}
				if _, err = s.reserveDemoClaim(t.Context(), f, a, regionReq{}); err == nil {
					t.Fatal("reservation accepted")
				}
			}
			if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
				t.Fatal("failure reserved destination")
			}
			after, err := s.store.AppLife(d.AccountID, d.App)
			if err != nil || after.ExpiresAt != before.ExpiresAt {
				t.Fatal("TTL reset", err)
			}
			if _, err = s.store.LookupDemoClaim(t.Context(), token); err != nil {
				t.Fatal("source token lost", err)
			}
		})
	}
}

func TestDemoClaimOffCompatibility(t *testing.T) {
	t.Run("unsetNoStorePolls", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		s.demoClaimTestEnabled = false
		counted := &demoDisabledStore{demoCountingStore: &demoCountingStore{Store: s.cfg.Releases}}
		s.cfg.Releases = counted
		for range 3 {
			if s.demoClaimEnabled() {
				t.Fatal("unset enabled")
			}
			if w := claimPost(s, "/api/demo/claims", map[string]string{"claimToken": token, "email": "shop@example.com"}); w.Code != 503 {
				t.Fatal(w.Code)
			}
			if err := s.ReconcileDemoClaims(t.Context(), false); err != nil {
				t.Fatal(err)
			}
		}
		if counted.gets.Load()+counted.puts.Load()+counted.lists.Load()+counted.polls.Load()+counted.deletes.Load() != 0 {
			t.Fatal("off added store traffic")
		}
	})
	t.Run("admissionOffIdle", func(t *testing.T) {
		for _, ready := range []bool{false, true} {
			t.Run(strconv.FormatBool(ready), func(t *testing.T) {
				var s *Server
				if ready {
					s, _, _, _ = demoPublishFixture(t)
					next, err := s.nextDemoJobDeadline(t.Context())
					if err != nil || !next.Valid {
						t.Fatalf("ready job has no publication deadline: %+v %v", next, err)
					}
				} else {
					s, _, _ = claimTestServer(t)
				}
				s.demoClaimTestEnabled = false
				s.cfg.Demo.Enabled = false
				counted := &demoDisabledStore{demoCountingStore: &demoCountingStore{Store: s.cfg.Releases}}
				s.cfg.Releases = counted
				next, err := s.nextDemoJobDeadline(t.Context())
				if err != nil || next.Valid {
					t.Fatalf("admission off scheduled publication: %+v %v", next, err)
				}
				var logs bytes.Buffer
				old := log.Writer()
				log.SetOutput(&logs)
				defer log.SetOutput(old)
				ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
				defer cancel()
				s.RunDemoJobs(ctx, nil)
				if strings.Contains(logs.String(), "demo publication") {
					t.Fatalf("admission off attempted publication: %s", &logs)
				}
				if counted.gets.Load()+counted.puts.Load()+counted.lists.Load()+counted.polls.Load()+counted.deletes.Load() != 0 {
					t.Fatal("admission-off idle recovery added store requests")
				}
			})
		}
	})

	t.Run("switchedOffMidClaim", func(t *testing.T) {
		s, op, data := claimTransferFixture(t)
		claimToVerify(t, s, op, data)
		s.demoClaimBoundary = func(at string) error {
			if at == "commit" {
				return errors.New("restart")
			}
			return nil
		}
		_ = s.advanceDemoClaim(t.Context(), op.ID)
		s.demoClaimBoundary = nil
		s.demoClaimTestEnabled = false
		s.cfg.Demo.Enabled = false
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() { defer close(done); s.RunDemoJobs(ctx, nil) }()
		defer func() { cancel(); <-done }()
		until := time.Now().Add(3 * time.Second)
		for time.Now().Before(until) {
			current, err := s.store.demoClaimOp(t.Context(), op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if current.Phase == "done" {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("admission-off job loop stranded committed claim")
	})
}
