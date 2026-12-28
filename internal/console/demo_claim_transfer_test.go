package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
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
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

func claimTransferFixture(t *testing.T, flowOut ...*string) (*Server, claimOp, []byte) {
	t.Helper()
	return claimTransferFixtureBefore(t, nil, flowOut...)
}
func claimTransferFixtureBefore(t *testing.T, before func(*Server, DemoRow, demobuild.Job, demobuild.Result), flowOut ...*string) (*Server, claimOp, []byte) {
	t.Helper()
	s, d, j, out := demoPublishFixture(t)
	s.demoClaimTestEnabled = true
	s.cfg.Releases = s.cfg.Releases.(*demoCountingStore).Store
	s.cfg.AppsDomain = "apps.example.com"
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state='published',publish_stage='live' WHERE id=?`, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_apps SET active_job_id='' WHERE demo_id=?`, d.ID); err != nil {
		t.Fatal(err)
	}
	if before != nil {
		before(s, d, j, out)
		var err error
		d, err = s.store.demoByID(t.Context(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := randomToken()
	if len(flowOut) > 0 {
		*flowOut[0] = raw
	}
	life, _ := s.store.AppLife(d.AccountID, d.App)
	f, err := s.store.createDemoClaimFlow(t.Context(), raw, "shop@example.com", d, *life, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, err = s.proveDemoClaim(t.Context(), f, MethodEmail, "shop@example.com", "192.0.2.1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	acct := claimAccount(t, s, 501, f.Person, RoleOwner)
	op, err := s.reserveDemoClaim(t.Context(), f, acct, regionReq{})
	if err != nil {
		t.Fatal(err)
	}
	claimSeedReadyFixture(t, s, 2, true, "v1.0.0")
	s.demoJobs.peers["box"].ready.ClaimCapability = democlaim.Capability
	s.demoJobs.peers["box"].ready.MovedCapability = democlaim.MovedCapability
	dataRoot := t.TempDir()
	s.cfg.SeedData = release.NewDirStore(dataRoot)
	locksFromSeedData(s)
	s.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
		return lsfile.NewReplicaClient(filepath.Join(dataRoot, prefix)), nil
	})
	s.cfg.HibernateBucket = "test-data"
	s.cfg.HibernatePrefix = "instances"
	s.seedScratch = newSeedScratch(t.TempDir(), func(string) (int64, error) { return 4 << 30, nil })
	s.demoTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != op.Target.Host {
			t.Fatalf("unexpected destination %s", r.URL)
		}
		if r.Header.Get("Carlos-Import-Verify") != "" {
			if _, err := provision.SetRecordSeed(r.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host, provision.SeedPlace(op.Target.SeedID)); err != nil {
				return nil, err
			}
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Carlos-Version": []string{op.Version}}, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})
	path := filepath.Join(t.TempDir(), "source.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE messages(body TEXT); INSERT INTO messages VALUES ('latest committed source data')`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return s, op, data
}

func claimAdvance(t *testing.T, s *Server, op claimOp) {
	t.Helper()
	if err := s.advanceDemoClaim(t.Context(), op.ID); err != nil {
		t.Fatal(err)
	}
}
func claimSnapshot(t *testing.T, s *Server, op claimOp, data []byte) error {
	t.Helper()
	h := sha256.Sum256(data)
	return s.acceptDemoClaimSnapshot(t.Context(), op.ID, bytes.NewReader(data), hex.EncodeToString(h[:]), int64(len(data)))
}
func claimToVerify(t *testing.T, s *Server, op claimOp, data []byte) {
	t.Helper()
	claimAdvance(t, s, op)
	if err := s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
		t.Fatal(err)
	}
	claimAdvance(t, s, op)
	if err := claimSnapshot(t, s, op, data); err != nil {
		t.Fatal(err)
	}
}
func claimPlace(t *testing.T, s *Server, op claimOp) {
	t.Helper()
	if _, err := provision.SetRecordSeed(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host, provision.SeedPlace(op.Target.SeedID)); err != nil {
		t.Fatal(err)
	}
}

func TestDemoClaimHoldJudgesLifetime(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	claimAdvance(t, s, op)
	d, err := s.store.demoByID(t.Context(), op.DemoID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := provision.WithLifetimes(t.Context(), provision.NewLifetimeJudge())
	if err := s.ensureDemoClaimHold(ctx, op, false); err != nil {
		t.Fatalf("valid lifetime: %v", err)
	}
	if _, err := provision.WriteHostIncarnation(t.Context(), s.cfg.Releases, d.Host,
		provision.HostIncarnation{Account: d.AccountSqid, App: d.App, Incarnation: 1, State: provision.SlotRetired}, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.ensureDemoClaimHold(ctx, op, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale lifetime authorized hold: %v", err)
	}
}

func TestDemoClaimTransfer(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	got, _, err := s.cfg.SeedData.Get(t.Context(), seeds.SnapshotKey(op.Target.Host, op.Target.SeedID))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("snapshot: %v", err)
	}
	m, err := release.GetManifest(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Version)
	if err != nil {
		t.Fatal(err)
	}
	if m.Artifacts["linux-arm64"].SHA256 != op.ArtifactSHA256 {
		t.Fatal("artifact changed")
	}
	rec, err := provision.GetRecord(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Demo != nil || rec.DemoClaim != nil || rec.FleetBox != "" {
		t.Fatal("source fields copied")
	}
	life, _ := s.store.AppLife(op.Target.AccountID, op.Target.App)
	if life.ExpiresAt != 0 {
		t.Fatal("permanent expiry")
	}
	claimAdvance(t, s, op)
	current, err := s.store.demoClaimOp(t.Context(), op.ID)
	if err != nil || current.Phase != "done" {
		t.Fatalf("completion %s: %v", current.Phase, err)
	}
}

func TestDemoClaimExpiryRace(t *testing.T) {
	t.Run("updateGuard", func(t *testing.T) {
		s, op, _ := claimTransferFixture(t)
		if err := s.store.SpendDemoUpdate(t.Context(), op.DemoID, time.Now()); !errors.Is(err, ErrDemoBusy) {
			t.Fatalf("update admitted: %v", err)
		}
	})
	t.Run("deadlineBeforeCommit", func(t *testing.T) {
		s, op, data := claimTransferFixture(t)
		claimToVerify(t, s, op, data)
		claimPlace(t, s, op)
		if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET deadline=1 WHERE id=?`, op.ID); err != nil {
			t.Fatal(err)
		}
		_ = s.advanceDemoClaim(t.Context(), op.ID)
		got, _ := s.store.demoClaimOp(t.Context(), op.ID)
		if got.Phase != "aborting" {
			t.Fatalf("deadline committed: %s", got.Phase)
		}
	})
}

func TestDemoClaimRetirement(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimPlace(t, s, op)
	claimAdvance(t, s, op)
	var token sql.NullString
	var expiry, purged int64
	if err := s.store.db.QueryRow(`SELECT claim_token_hash,purged_at FROM demo_apps WHERE demo_id=?`, op.DemoID).Scan(&token, &purged); err != nil {
		t.Fatal(err)
	}
	if token.Valid || purged != 0 {
		t.Fatal("token or offline live slot")
	}
	if err := s.store.db.QueryRow(`SELECT expires_at FROM apps WHERE demo_id=?`, op.DemoID).Scan(&expiry); err != nil {
		t.Fatal(err)
	}
	if expiry != op.SourceExpiresAt {
		t.Fatal("original expiry changed")
	}
	r, err := s.demoRetirement(t.Context(), op.DemoID)
	if err != nil || len(r.Wire) == 0 {
		t.Fatalf("receipt %v", err)
	}
}

func TestDemoClaimRequestCost(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimAdvance(t, s, op)
	st := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = st
	for range 3 {
		if err := s.ReconcileDemoClaims(t.Context(), false); err != nil {
			t.Fatal(err)
		}
	}
	if st.gets.Load() != 0 || st.puts.Load() != 0 {
		t.Fatal("waiting work polled object store")
	}
	if err := s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
		t.Fatal(err)
	}
	claimAdvance(t, s, op)
	if err := claimSnapshot(t, s, op, data); err != nil {
		t.Fatal(err)
	}
	seed := &demoCountingStore{Store: s.cfg.SeedData}
	s.cfg.SeedData = seed
	if err := claimSnapshot(t, s, op, data); err != nil {
		t.Fatal(err)
	}
	if seed.puts.Load() != 0 {
		t.Fatal("duplicate snapshot PUT")
	}
	work, err := s.pendingDemoClaims(t.Context(), "box")
	if err != nil || len(work) != 0 {
		t.Fatalf("duplicate export on reconnect: %v", err)
	}
}

func TestDemoClaimTransferVerifyRefusals(t *testing.T) {
	for _, status := range []int{302, 500, 200} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s, op, data := claimTransferFixture(t)
			claimToVerify(t, s, op, data)
			claimPlace(t, s, op)
			s.demoTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: status, Header: http.Header{"Location": []string{"https://other.example.com"}, "X-Carlos-Version": []string{"wrong"}}, Body: io.NopCloser(bytes.NewReader(nil))}, nil
			})
			_ = s.advanceDemoClaim(t.Context(), op.ID)
			got, _ := s.store.demoClaimOp(t.Context(), op.ID)
			if got.Phase == "done" || got.Phase == "committed" {
				t.Fatal("unverified commit")
			}
		})
	}
}

func TestDemoClaimTransferBoxGate(t *testing.T) {
	s, op, _ := claimAbortWaitFixture(t)
	s.demoClaimTestEnabled = false
	for _, verb := range []string{"pickup", "ack"} {
		body := fmt.Sprintf(`{"action":"abort","generation":%d}`, op.Generation)
		r := httptest.NewRequest("POST", "/api/box/demo-claims/"+op.ID+"/"+verb, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer worker-token")
		r.Header.Set("Carlos-Tunnel-Name", "demo/box")
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		want := 200
		if verb == "ack" {
			want = 204
		}
		if w.Code != want {
			t.Fatalf("%s: %d %s", verb, w.Code, w.Body)
		}
	}
	claimAdvance(t, s, op)
	current, _ := s.store.demoClaimOp(t.Context(), op.ID)
	if current.Phase != "aborted" {
		t.Fatal(current.Phase)
	}
}

func TestDemoClaimTransferSQLGate(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimPlace(t, s, op)
	s.demoClaimBoundary = func(at string) error {
		if at == "commit" {
			return errors.New("stop after commit")
		}
		return nil
	}
	_ = s.advanceDemoClaim(t.Context(), op.ID)
	gated, err := OpenGated(claimDatabasePath(t, s.store))
	if err != nil {
		t.Fatal(err)
	}
	defer gated.Close()
	seedGateApp(t, gated)
	tables := []string{"demo_claim_progress", "demo_claim_commits", "demo_claim_outbox", "demo_moved_notices"}
	if err = gated.withClaimSQL(t.Context(), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		for _, table := range tables {
			for _, q := range []string{"INSERT INTO " + table + " SELECT * FROM " + table, "DELETE FROM " + table} {
				_, e := v.db.Exec(q)
				requireDenied(t, q, e)
			}
			key := "operation_id"
			if table == "demo_moved_notices" {
				key = "demo_id"
			}
			q := "UPDATE " + table + " SET " + key + "=" + key
			_, e := v.db.Exec(q)
			requireDenied(t, q, e)
			if claimSQLTables[table].Refuse == "" || claimWriterReasons["sql/"+table] == "" {
				t.Fatal("missing gate inventory", table)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDemoClaimTransferSnapshotRefusals(t *testing.T) {
	for _, mode := range []string{"wrongDigest", "short", "extra", "notSQLite", "noScratch", "changedRetry"} {
		t.Run(mode, func(t *testing.T) {
			s, op, data := claimTransferFixture(t)
			claimAdvance(t, s, op)
			if err := s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
				t.Fatal(err)
			}
			claimAdvance(t, s, op)
			sum := sha256.Sum256(data)
			sha := hex.EncodeToString(sum[:])
			size := int64(len(data))
			switch mode {
			case "wrongDigest":
				sha = hex.EncodeToString(make([]byte, 32))
			case "short":
				data = data[:len(data)-1]
			case "extra":
				data = append(data, 1)
			case "notSQLite":
				data = []byte("not a database")
				size = int64(len(data))
				sum = sha256.Sum256(data)
				sha = hex.EncodeToString(sum[:])
			case "noScratch":
				s.seedScratch = nil
			case "changedRetry":
				if err := claimSnapshot(t, s, op, data); err != nil {
					t.Fatal(err)
				}
				data = append([]byte(nil), data...)
				data[len(data)-1] ^= 1
				sum = sha256.Sum256(data)
				sha = hex.EncodeToString(sum[:])
			}
			if err := s.acceptDemoClaimSnapshot(t.Context(), op.ID, bytes.NewReader(data), sha, size); err == nil {
				t.Fatal("invalid upload acknowledged")
			}
			current, _ := s.store.demoClaimOp(t.Context(), op.ID)
			if mode != "changedRetry" && current.Phase != "copying" {
				t.Fatal("invalid upload advanced phase")
			}
		})
	}
}

func TestDemoClaimTransferBoxBinding(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	claimAdvance(t, s, op)
	for _, mode := range []string{"valid", "wrongBox", "wrongToken", "wrongGeneration", "wrongAction", "expired"} {
		t.Run(mode, func(t *testing.T) {
			action := "freeze"
			gen := op.Generation
			if mode == "wrongGeneration" {
				gen++
			}
			if mode == "wrongAction" {
				action = "export"
			}
			if mode == "expired" {
				if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET deadline=1 WHERE id=?`, op.ID); err != nil {
					t.Fatal(err)
				}
			}
			body := fmt.Sprintf(`{"action":%q,"generation":%d}`, action, gen)
			r := httptest.NewRequest("POST", "/api/box/demo-claims/"+op.ID+"/pickup", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer worker-token")
			r.Header.Set("Carlos-Tunnel-Name", "demo/box")
			if mode == "wrongBox" {
				r.Header.Set("Carlos-Tunnel-Name", "demo/other")
			}
			if mode == "wrongToken" {
				r.Header.Set("Authorization", "Bearer other")
			}
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if mode == "valid" {
				if w.Code != 200 {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
			} else if w.Code == 200 {
				t.Fatal("foreign or stale work admitted")
			}
		})
	}
}

func TestDemoClaimTransferBusyBeforeFreeze(t *testing.T) {
	for _, mode := range []string{"active", "settling", "unpublished", "worker", "seedFloor"} {
		t.Run(mode, func(t *testing.T) {
			s, op, _ := claimTransferFixture(t)
			var err error
			switch mode {
			case "active":
				_, err = s.store.db.Exec(`UPDATE demo_apps SET active_job_id='pending' WHERE demo_id=?`, op.DemoID)
			case "settling":
				_, err = s.store.db.Exec(`UPDATE demo_jobs SET publish_stage='rollback:pending' WHERE demo_id=?`, op.DemoID)
			case "unpublished":
				_, err = s.store.db.Exec(`UPDATE demo_jobs SET state='failed' WHERE demo_id=?`, op.DemoID)
			case "worker":
				s.demoJobs.peers["box"].ready.ClaimCapability = ""
			case "seedFloor":
				claimSeedReadyFixture(t, s, 1, false, "")
			}
			if err != nil {
				t.Fatal(err)
			}
			_ = s.advanceDemoClaim(t.Context(), op.ID)
			d, _ := s.store.demoByID(t.Context(), op.DemoID)
			rec, err := provision.GetRecord(t.Context(), s.cfg.Releases, d.AccountSqid, d.App, d.Host)
			if err != nil {
				t.Fatal(err)
			}
			if rec.DemoClaim != nil {
				t.Fatal("refusal froze source")
			}
			current, _ := s.store.demoClaimOp(t.Context(), op.ID)
			if current.Phase != "aborted" && current.Phase != "aborting" {
				t.Fatal("unsafe phase", current.Phase)
			}
		})
	}
}

func TestDemoClaimTransferSnapshotHTTP(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimAdvance(t, s, op)
	if err := s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
		t.Fatal(err)
	}
	claimAdvance(t, s, op)
	s.demoClaimTestEnabled = false
	server := httptest.NewServer(s.mux)
	defer server.Close()
	sum := sha256.Sum256(data)
	for _, wrong := range []bool{true, false, false} {
		req, err := http.NewRequest("POST", server.URL+"/api/box/demo-claims/"+op.ID+"/snapshot", bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer worker-token")
		req.Header.Set("Carlos-Tunnel-Name", "demo/box")
		req.Header.Set("Content-Type", "application/vnd.sqlite3")
		req.Header.Set(democlaim.SnapshotBytesHeader, strconv.Itoa(len(data)))
		sha := hex.EncodeToString(sum[:])
		if wrong {
			sha = strings.Repeat("0", 64)
		}
		req.Header.Set(democlaim.SnapshotSHA256Header, sha)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		want := 204
		if wrong {
			want = 409
		}
		if resp.StatusCode != want {
			t.Fatalf("snapshot status %d, want %d", resp.StatusCode, want)
		}
	}
}

func TestDemoClaimTransferJobLoop(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.RunDemoJobs(ctx, nil) }()
	defer func() { cancel(); <-done }()
	await := func(phase string) {
		t.Helper()
		until := time.Now().Add(10 * time.Second)
		for time.Now().Before(until) {
			got, err := s.store.demoClaimOp(t.Context(), op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Phase == phase {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("job loop did not reach", phase)
	}
	await("freezing")
	// Phase precedes durable hold publication. Pickup is the readiness gate.
	until := time.Now().Add(10 * time.Second)
	for {
		_, err := s.demoClaimPickup(t.Context(), op.ID, "freeze", uint64(op.Generation))
		if err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
		t.Fatal(err)
	}
	await("copying")
	if err := claimSnapshot(t, s, op, data); err != nil {
		t.Fatal(err)
	}
	await("done")
}

func TestDemoClaimRetirementPurgeAndRetention(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimAdvance(t, s, op)
	d, err := s.store.demoByID(t.Context(), op.DemoID)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.demoRetirement(t.Context(), op.DemoID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ackDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, receipt.Wire); err != nil {
		t.Fatal(err)
	}
	if err = s.retireDemoLocked(t.Context(), testSigninHold(s), d, time.Now(), "claimed"); err != nil {
		t.Fatal(err)
	}
	held, _ := s.store.demoByID(t.Context(), d.ID)
	if held.PurgedAt != 0 {
		t.Fatal("purged before initialization cleanup")
	}
	if err = s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, receipt.Wire); err != nil {
		t.Fatal(err)
	}
	if err = s.retireDemoLocked(t.Context(), testSigninHold(s), d, time.Now(), "claimed"); err != nil {
		t.Fatal(err)
	}
	purged, _ := s.store.demoByID(t.Context(), d.ID)
	if purged.PurgedAt == 0 {
		t.Fatal("cleanup did not release ceiling")
	}
	var id string
	if err = s.store.db.QueryRow(`SELECT demo_id FROM demo_host_tombstones WHERE host=?`, d.Host).Scan(&id); err != nil || id != d.ID {
		t.Fatal("host tombstone missing", err)
	}
	later := time.Unix(purged.PurgedAt, 0).Add(7 * 24 * time.Hour)
	if err = s.store.WipeDemoAbuse(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.demoByID(t.Context(), d.ID); err != nil {
		t.Fatal("abuse pruning erased claim retention clock", err)
	}
	if err = s.pruneDemoClaims(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.demoClaimOp(t.Context(), op.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("terminal op retained", err)
	}
	if err = s.store.WipeDemoAbuse(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	if err = s.store.db.QueryRow(`SELECT demo_id FROM demo_host_tombstones WHERE host=?`, d.Host).Scan(&id); err != nil {
		t.Fatal("permanent tombstone pruned", err)
	}
	life, err := s.store.AppLife(op.Target.AccountID, op.Target.App)
	if err != nil || life == nil || life.ExpiresAt != 0 || life.Trashed() {
		t.Fatal("source purge retired permanent app", err)
	}
}

func TestDemoClaimTransferRequiresStreamingStore(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimAdvance(t, s, op)
	if err := s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
		t.Fatal(err)
	}
	claimAdvance(t, s, op)
	buffered := &demoCountingStore{Store: s.cfg.SeedData}
	s.cfg.SeedData = buffered
	if err := claimSnapshot(t, s, op, data); err == nil {
		t.Fatal("snapshot used buffered Put fallback")
	}
	if buffered.puts.Load() != 0 {
		t.Fatal("snapshot was buffered")
	}
}

// claimAbortWaitFixture reaches the real cleanup path before waiting for the
// assigned worker's abort acknowledgment.
func claimAbortWaitFixture(t *testing.T) (*Server, claimOp, []byte) {
	t.Helper()
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimLocalLeaseServer(t, s)
	if err := s.abortDemoClaim(t.Context(), op.ID, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := provision.SetRecordSeed(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host, provision.SeedRolledBack(op.Target.SeedID)); err != nil {
		t.Fatal(err)
	}
	claimAdvance(t, s, op)
	return s, op, data
}

func TestDemoClaimTransferDisabledReserved(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	s.demoClaimTestEnabled = false
	claimAdvance(t, s, op)
	current, _ := s.store.demoClaimOp(t.Context(), op.ID)
	if current.Phase != "aborted" {
		t.Errorf("disabled reservation phase = %s", current.Phase)
	}
	d, _ := s.store.demoByID(t.Context(), op.DemoID)
	rec, err := provision.GetRecord(t.Context(), s.cfg.Releases, d.AccountSqid, d.App, d.Host)
	if err != nil || rec.DemoClaim != nil {
		t.Errorf("source frozen: %v", err)
	}
	life, err := s.store.AppLife(op.Target.AccountID, op.Target.App)
	if err != nil || life != nil {
		t.Errorf("reservation retained: %v", err)
	}
}

func TestDemoClaimTransferDisabledStatus(t *testing.T) {
	for _, phase := range []string{"committed", "aborting"} {
		t.Run(phase, func(t *testing.T) {
			var flow string
			s, op, data := claimTransferFixture(t, &flow)
			claimToVerify(t, s, op, data)
			if phase == "committed" {
				s.demoClaimBoundary = func(at string) error {
					if at == "commit" {
						return errors.New("pause")
					}
					return nil
				}
				_ = s.advanceDemoClaim(t.Context(), op.ID)
			} else {
				claimLocalLeaseServer(t, s)
				if err := s.abortDemoClaim(t.Context(), op.ID, "test"); err != nil {
					t.Fatal(err)
				}
			}
			s.demoClaimTestEnabled = false
			r := httptest.NewRequest("GET", "/api/demo/claims/status", nil)
			r.Header.Set("Authorization", "Bearer "+flow)
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != 202 || !strings.Contains(w.Body.String(), phase) {
				t.Fatalf("status %d %s", w.Code, w.Body)
			}
			for _, path := range []string{"/api/demo/claims", "/api/demo/claims/verify", "/api/demo/claims/select"} {
				if got := claimRaw(s, path, "{}"); got.Code != 503 {
					t.Fatalf("admission %s: %d", path, got.Code)
				}
			}
			r.Header.Set("Origin", "https://other.example.com")
			w = httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Fatalf("origin %d", w.Code)
			}
			r.Header.Del("Origin")
			r.Header.Set("Authorization", "Bearer invalid")
			w = httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != 401 {
				t.Fatalf("token %d", w.Code)
			}
		})
	}
}

func TestDemoClaimRequestCostAbortWait(t *testing.T) {
	s, op, _ := claimAbortWaitFixture(t)
	st := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = st
	s.demoJobs.peers["box"].reconcile = false
	for range 3 {
		if _, err := s.store.db.Exec(`UPDATE demo_claim_progress SET retry_at=0 WHERE operation_id=?`, op.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.ReconcileDemoClaims(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		s.expireDemos(t.Context(), time.Now(), true)
	}
	if st.gets.Load() != 0 || st.puts.Load() != 0 || s.demoJobs.peers["box"].reconcile {
		t.Fatalf("unchanged abort wait: gets=%d puts=%d notify=%v", st.gets.Load(), st.puts.Load(), s.demoJobs.peers["box"].reconcile)
	}
}

func TestDemoClaimRequestCostCommittedWait(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	s.demoClaimBoundary = func(at string) error {
		if at == "commit" {
			return errors.New("pause")
		}
		return nil
	}
	_ = s.advanceDemoClaim(t.Context(), op.ID)
	s.demoClaimBoundary = nil
	s.demoTransport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })
	for attempt := 0; attempt < 10; attempt++ {
		if _, err := s.store.db.Exec(`UPDATE demo_claim_progress SET retry_at=0 WHERE operation_id=?`, op.ID); err != nil {
			t.Fatal(err)
		}
		before := time.Now()
		_ = s.ReconcileDemoClaims(t.Context(), false)
		p, err := s.claimProgress(t.Context(), op.ID)
		if err != nil {
			t.Fatal(err)
		}
		want := min(2*time.Second*time.Duration(1<<attempt), 5*time.Minute)
		delay := time.Unix(0, p.RetryAt).Sub(before)
		if delay < want || delay > want+time.Second {
			t.Fatalf("attempt %d retry delay %v, want %v", attempt, delay, want)
		}
		st := &demoCountingStore{Store: s.cfg.Releases}
		s.cfg.Releases = st
		s.demoJobs.peers["box"].reconcile = false
		for range 3 {
			if err := s.ReconcileDemoClaims(t.Context(), false); err != nil {
				t.Fatal(err)
			}
		}
		if st.gets.Load() != 0 || st.puts.Load() != 0 || s.demoJobs.peers["box"].reconcile {
			t.Fatal("committed wait polled or notified")
		}
		s.cfg.Releases = st.Store
	}
}

func TestDemoClaimTransferBusyPass(t *testing.T) {
	for _, pass := range []string{"reconcile", "expiry"} {
		t.Run(pass, func(t *testing.T) {
			s, op, _ := claimTransferFixture(t)
			claimAdvance(t, s, op)
			if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET source_expires_at=1,deadline=1 WHERE id=?`, op.ID); err != nil {
				t.Fatal(err)
			}
			unlock := s.acctLocks.lock("demo-claim:" + op.ID)
			done := make(chan struct{})
			go func() {
				defer close(done)
				if pass == "reconcile" {
					_ = s.ReconcileDemoClaims(t.Context(), false)
				} else {
					s.expireDemos(t.Context(), time.Now(), true)
				}
			}()
			select {
			case <-done:
				unlock()
			case <-time.After(time.Second):
				unlock()
				<-done
				t.Fatal("pass blocked on upload operation lock")
			}
		})
	}
}

func TestDemoClaimTransferAbortReason(t *testing.T) {
	s, op, _ := claimAbortWaitFixture(t)
	if err := s.abortDemoClaim(t.Context(), op.ID, "expired"); err != nil {
		t.Fatal(err)
	}
	p, err := s.claimProgress(t.Context(), op.ID)
	if err != nil || p.Reason != "test" {
		t.Fatalf("reason %q: %v", p.Reason, err)
	}
}

func TestDemoClaimRequestCostHoldCheckpoint(t *testing.T) {
	s, op, _ := claimAbortWaitFixture(t)
	st := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = st
	s.demoJobs.peers["box"].reconcile = false
	// A delivery-window refresh must not read the cleared source record again.
	for range 3 {
		claimAdvance(t, s, op)
	}
	if st.gets.Load() != 0 || st.puts.Load() != 0 || s.demoJobs.peers["box"].reconcile {
		t.Fatal("cleared hold replayed")
	}
	// Simulate a crash after clearing the object but before the SQL checkpoint.
	if _, err := s.store.db.Exec(`UPDATE demo_claim_progress SET hold_cleared=0 WHERE operation_id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	claimAdvance(t, s, op)
	if st.puts.Load() != 0 || s.demoJobs.peers["box"].reconcile {
		t.Fatal("unchanged hold notified box")
	}
}

func TestDemoClaimTransferProgressMigration(t *testing.T) {
	s, op, _ := claimAbortWaitFixture(t)
	for _, column := range []string{"hold_cleared", "retry_delay", "target_generation"} {
		if _, err := s.store.db.Exec("ALTER TABLE demo_claim_progress DROP COLUMN " + column); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := s.store.migrateDemoClaims(); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.claimProgress(t.Context(), op.ID)
	if err != nil || !p.Cleanup || p.HoldCleared || p.Reason != "test" {
		t.Fatalf("migration lost progress: %+v %v", p, err)
	}
	claimAdvance(t, s, op)
	p, err = s.claimProgress(t.Context(), op.ID)
	if err != nil || !p.HoldCleared {
		t.Fatalf("legacy clear not checkpointed: %+v %v", p, err)
	}
}

func TestDemoClaimRequestCostAbortRefresh(t *testing.T) {
	s, op, _ := claimAbortWaitFixture(t)
	if _, err := s.store.db.Exec(`UPDATE demo_claim_progress SET phase_until=1,work=X'',retry_at=0 WHERE operation_id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	st := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = st
	s.demoJobs.peers["box"].reconcile = false
	if err := s.ReconcileDemoClaims(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	p, err := s.claimProgress(t.Context(), op.ID)
	if err != nil || p.Until <= time.Now().UnixNano() {
		t.Fatal("abort delivery window not refreshed", err)
	}
	if st.gets.Load() != 0 || st.puts.Load() != 0 || s.demoJobs.peers["box"].reconcile {
		t.Fatal("refresh polled or notified")
	}
	if err := s.ackDemoClaim(t.Context(), op.ID, "abort", uint64(op.Generation)); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileDemoClaims(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	current, err := s.store.demoClaimOp(t.Context(), op.ID)
	if err != nil || current.Phase != "aborted" {
		t.Fatal("ack did not wake abort", err)
	}
}
