package console

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/status"
)

func TestDemoClaimSeedCommit(t *testing.T) {
	t.Run("verifyToken", func(t *testing.T) {
		s, _, _ := claimTestServer(t)
		id, _ := demobuild.NewJobID()
		token, err := s.demoClaimVerifyToken(id)
		if err != nil {
			t.Fatal(err)
		}
		mac := hmac.New(sha256.New, s.cfg.Key.Seed())
		mac.Write([]byte("carlos demo claim verify v1\n" + id))
		want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		if token != want {
			t.Fatal("wrong derivation")
		}
		again, err := s.demoClaimVerifyToken(id)
		if err != nil || again != token {
			t.Fatal("retry changed token")
		}
		old := seeds.HashToken(token)
		s.cfg.Key = ed25519.NewKeyFromSeed(make([]byte, 32))
		changed, err := s.demoClaimVerifyToken(id)
		if err != nil || seeds.TokenMatches(old, changed) {
			t.Fatal("key rotation bypassed gate")
		}
	})
	t.Run("oldReaders", func(t *testing.T) {
		fx := newConsoleFixture(t)
		fx.srv.demoClaimTestEnabled = true
		publishSeedsFloorFx(t, fx, "v0.27.0")
		seedReadyBox(t, fx, "box-a", "", 1, "v0.27.0", "v0.27.0", "nested", false)
		if err := fx.srv.demoClaimSeedReady(t.Context(), ""); err == nil {
			t.Fatal("old reader admitted")
		}
	})
}

func claimSeedReadyFixture(t *testing.T, s *Server, protocol int, capable bool, prev string) {
	t.Helper()
	st := s.cfg.Releases
	if err := seeds.PublishFloor(t.Context(), st, seeds.Floor{Min: 2, MinRelease: "v1.0.0"}); err != nil {
		t.Fatal(err)
	}
	caps := []string{"lifetimes-1"}
	if capable {
		caps = append(caps, seeds.DemoClaimCapability, democlaim.MovedCapability)
	}
	raw, _ := json.Marshal(map[string]any{"v": 1, "box": "box-a", "eip": "192.0.2.10", "placement": s.cfg.Region, "hibernation_configured": true, "capabilities": caps, "hosts": map[string]any{}, "seeds_protocol": protocol, "seeds_floor_min_release": "v1.0.0", "prev_release": "v1.0.0", "prev_seeds_allowed_for": prev})
	key := "control/edges/box-a.json"
	_, etag, _ := st.Get(t.Context(), key)
	if _, err := st.Put(t.Context(), key, raw, etag); err != nil {
		t.Fatal(err)
	}
	b := status.CollectBox(nil, status.Probes{DemoClaimSeedReady: capable, DemoMovedReady: capable, Release: "v1.0.0", Platform: "linux-arm64", Layout: &status.LayoutReport{Mode: "nested"}}, time.Now())
	b.Label = "box-a"
	if err := status.WriteBox(t.Context(), st, b); err != nil {
		t.Fatal(err)
	}
}
func claimSeedConsole(t *testing.T) (*Server, claimOp) {
	t.Helper()
	s, _, token := claimTestServer(t)
	f, _ := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	op, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
	if err != nil {
		t.Fatal(err)
	}
	claimSeedReadyFixture(t, s, 2, true, "v1.0.0")
	root := t.TempDir()
	s.cfg.SeedData = release.NewDirStore(root)
	locksFromSeedData(s)
	s.cfg.HibernateBucket = "data-test"
	s.cfg.HibernatePrefix = "instances"
	s.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
		return lsfile.NewReplicaClient(filepath.Join(root, prefix)), nil
	})
	return s, op
}
func TestDemoClaimFreshSeed(t *testing.T) {
	s, op := claimSeedConsole(t)
	files := "instances/" + op.Target.Host + "/files/0/app.env"
	if _, err := s.cfg.SeedData.Put(t.Context(), files, []byte("x"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.createDemoClaimSeed(t.Context(), testSigninHold(s), op); err == nil || err.Error() != demoClaimReserveFailed {
		t.Fatalf("a claim over leftover files: %v", err)
	}
	if err := s.cfg.SeedData.Delete(t.Context(), files); err != nil {
		t.Fatal(err)
	}
	rec, err := s.createDemoClaimSeed(t.Context(), testSigninHold(s), op)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := s.store.AccountByID(op.Target.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := s.runningThings(t.Context(), acct); err != nil || count != 1 {
		t.Fatalf("count after reserved record: %d %v", count, err)
	}
	if rec.Host != op.Target.Host || rec.Demo != nil || rec.DemoClaim != nil || rec.Region != op.Target.Region || rec.Seed.ClaimID != op.ID {
		t.Fatalf("record: %+v", rec)
	}
	again, err := s.createDemoClaimSeed(t.Context(), testSigninHold(s), op)
	if err != nil || again.Seed.ID != rec.Seed.ID {
		t.Fatalf("retry %v %v", again, err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase='copying' WHERE id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	snapshot := []byte("checked private snapshot bytes")
	sum := sha256.Sum256(snapshot)
	sha := hex.EncodeToString(sum[:])
	path := filepath.Join(t.TempDir(), "snapshot.db")
	if err := os.WriteFile(path, snapshot, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.publishDemoClaimSeed(t.Context(), op, path, sha, int64(len(snapshot))); err != nil {
			t.Fatal(err)
		}
	}
	rec, _, err = s.readRecord(t.Context(), op.Target.Sqid, op.Target.App, op.Target.Host)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.demoClaimSeedVerifyToken(t.Context(), op)
	if err != nil || !seeds.TokenMatches(rec.Seed.VerifyHash, token) {
		t.Fatalf("verify %v", err)
	}
	s.cfg.Key = ed25519.NewKeyFromSeed(make([]byte, 32))
	if _, err := s.demoClaimSeedVerifyToken(t.Context(), op); err == nil {
		t.Fatal("key rotation bypassed proof")
	}
	if err := s.publishDemoClaimSeed(t.Context(), op, path, sha, int64(len(snapshot))); err == nil {
		t.Fatal("rotated key republished hash")
	}
	if rec.Seed.State != seeds.StateReady {
		t.Fatalf("state %s", rec.Seed.State)
	}
}
func TestDemoClaimSeedCommitReadiness(t *testing.T) {
	s, _, _ := claimTestServer(t)
	for _, c := range []struct {
		name     string
		protocol int
		capable  bool
		prev     string
		ok       bool
	}{
		{"ready", 2, true, "v1.0.0", true}, {"oldCurrent", 1, true, "v1.0.0", false}, {"oldIngress", 2, false, "v1.0.0", false}, {"oldRollback", 2, true, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			claimSeedReadyFixture(t, s, c.protocol, c.capable, c.prev)
			err := s.demoClaimSeedReady(t.Context(), s.cfg.Region)
			if (err == nil) != c.ok {
				t.Fatalf("readiness: %v", err)
			}
		})
	}
}
func TestDemoClaimSeedCommitCleanup(t *testing.T) {
	for _, mode := range []string{"matching", "heldLease", "otherLifetime", "committed", "lifetimeOn"} {
		t.Run(mode, func(t *testing.T) {
			s, op := claimSeedConsole(t)
			ctx := t.Context()
			if mode == "lifetimeOn" {
				s.cutover = newCutoverGate(time.Now)
				s.cutover.state = cutoverOn
				s.judge = provision.NewLifetimeJudge()
				ctx = onCtx(t, s)
			}
			rec, err := s.createDemoClaimSeed(ctx, testSigninHold(s), op)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase='aborting' WHERE id=?`, op.ID); err != nil {
				t.Fatal(err)
			}
			for _, step := range []func(*provision.Record) error{provision.SeedAbort(rec.Seed.ID), provision.SeedRolledBack(rec.Seed.ID)} {
				if _, err := provision.SetRecordSeed(t.Context(), s.cfg.Releases, rec.Account, rec.App, rec.Host, step); err != nil {
					t.Fatal(err)
				}
			}
			key := "instances/" + rec.Host + "/0000/0000000000000001-0000000000000001.ltx"
			other := "instances/other.example.com/0000/file.ltx"
			for _, k := range []string{key, other} {
				if _, err := s.cfg.SeedData.Put(t.Context(), k, []byte("replica"), ""); err != nil {
					t.Fatal(err)
				}
			}
			bucket := leasetest.NewVersionedBucket()
			bucket.AddBucket(s.cfg.HibernateBucket)
			handler, _ := leasetest.NewS3Server(bucket)
			server := httptest.NewServer(handler)
			t.Cleanup(server.Close)
			t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
			t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
			t.Setenv("AWS_SESSION_TOKEN", "")
			t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
			t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
			t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
			t.Setenv("CARLOS_S3_ENDPOINT", server.URL)
			s.cfg.HibernateRegion = "test-region"
			if mode == "lifetimeOn" && rec.Incarnation == 0 {
				t.Fatal("lifetime not allocated")
			}
			if mode == "heldLease" {
				bucket.Put(s.cfg.HibernateBucket, "instances/"+rec.Host+"/lock.json", []byte(fmt.Sprintf(`{"generation":1,"expires_at":%q,"owner":"box-a"}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))))
			}
			if mode == "otherLifetime" {
				_, err = s.store.db.Exec(`UPDATE apps SET lifetime='other' WHERE account_id=? AND app=?`, op.Target.AccountID, op.Target.App)
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "committed" {
				_, err = s.store.db.Exec(`UPDATE demo_claim_ops SET phase='committed' WHERE id=?`, op.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			done, err := s.abortDemoClaimSeed(ctx, testSigninHold(s), op)
			if mode == "matching" || mode == "lifetimeOn" {
				if err != nil || !done {
					t.Fatalf("cleanup: %v %v", done, err)
				}
				if _, _, err := s.cfg.SeedData.Get(t.Context(), key); err != nil {
					t.Fatalf("what was stored at the hostname: %v, want it left", err)
				}
				if _, _, err := s.readRecord(t.Context(), rec.Account, rec.App, rec.Host); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("record retained")
				}
				if done, err := s.abortDemoClaimSeed(ctx, testSigninHold(s), op); !done || err != nil {
					t.Fatalf("retry: %v %v", done, err)
				}
			} else {
				if err == nil || done {
					t.Fatalf("unsafe finish: %v %v", done, err)
				}
				if _, _, err := s.cfg.SeedData.Get(t.Context(), key); err != nil {
					t.Fatal("foreign or live data deleted")
				}
			}
			if _, _, err := s.cfg.SeedData.Get(t.Context(), other); err != nil {
				t.Fatal("unrelated replica deleted")
			}
		})
	}
}

func TestDemoClaimSeedWaitsForAccountLock(t *testing.T) {
	s, op := claimSeedConsole(t)
	unlock := s.lockAccount(op.Target.Sqid)
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	done := make(chan error, 1)
	go func() { _, err := s.createDemoClaimSeed(t.Context(), testSigninHold(s), op); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("seed creator passed a held account lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if _, _, err := s.readRecord(t.Context(), op.Target.Sqid, op.Target.App, op.Target.Host); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created a record before the account lock: %v", err)
	}
	unlock()
	locked = false
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("seed creator stayed blocked after account unlock")
	}
}
