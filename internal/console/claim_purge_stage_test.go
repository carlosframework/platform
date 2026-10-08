package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/release"
)

func TestClaimPurgeStageSettlesOnlyObservedEffects(t *testing.T) {
	transient := errors.New("transient read")
	for _, tc := range []struct {
		name          string
		write         bool
		callErr       error
		state, result string
	}{
		{"read failure", false, transient, "complete", "not-applied"},
		{"pending before effect", false, hostops.ErrPending, "complete", "not-applied"},
		{"pending after joined effect", true, hostops.ErrPending, "complete", "joined"},
		{"ambiguous effect", true, transient, "uncertain", ""},
		{"pending joined with transport error", true, errors.Join(hostops.ErrPending, transient), "uncertain", ""},
		{"nested not-applied after earlier effect", true, errors.Join(hostops.ErrNotApplied, transient), "uncertain", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cx := newClaimCase(t)
			cx.purgeWorld(t)
			p := cx.srv.cfg.ClaimPurge
			id, err := p.Request(t.Context(), "bab", "titogo", "stage-test", "owner", claimFxOwner)
			if id == "" || err != nil && !errors.Is(err, hostops.ErrPending) {
				t.Fatalf("request: %s %v", id, err)
			}
			a, err := hostops.ReadCanonicalAdmission(t.Context(), cx.srv.cfg.Releases, "bab", "titogo")
			if err != nil {
				t.Fatal(err)
			}
			h, err := cx.srv.cfg.ClaimAuthority.Control.ResumeExclusive(t.Context(), "bab", "titogo", a.Value.AppID, id, hostops.OpPurging, cx.srv.claimOwner)
			if err != nil {
				t.Fatal(err)
			}
			call := func(ctx context.Context) error {
				if tc.write {
					if _, err := cx.srv.cfg.Releases.Put(ctx, "apps/bab/titogo/stage-test.json", []byte(`{}`), ""); err != nil {
						t.Fatal(err)
					}
				}
				return tc.callErr
			}
			err = p.stage(t.Context(), h, "witness", call)
			if !errors.Is(err, tc.callErr) {
				t.Fatalf("lost error: %v", err)
			}
			a, err = hostops.ReadCanonicalAdmission(t.Context(), cx.srv.cfg.Releases, "bab", "titogo")
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, e := range a.Value.Effects {
				if e.Resource == "purge-stage:witness" {
					found = true
					if e.State != tc.state || e.ResultReference != tc.result {
						t.Fatalf("settlement=%+v, want %s/%s", e, tc.state, tc.result)
					}
				}
			}
			if !found {
				t.Fatal("no stage effect")
			}
			called := false
			err = p.stage(t.Context(), h, "witness", func(context.Context) error { called = true; return nil })
			if tc.state == "complete" {
				if err != nil || !called {
					t.Fatalf("settled stage cannot retry: %v %v", called, err)
				}
			} else if err == nil || called {
				t.Fatalf("uncertain stage retried: %v %v", called, err)
			}
		})
	}
}

func TestClaimAutomaticPurgeRemovesUntrashedProjection(t *testing.T) {
	cx := newClaimCase(t)
	cx.purgeWorld(t)
	ctx := t.Context()
	a, err := hostops.ReadCanonicalAdmission(ctx, cx.rel, "bab", "titogo")
	if err != nil {
		t.Fatal(err)
	}
	scope := claimSQLScope{AccountID: OpsAccountID, App: "titogo", AppID: a.Value.AppID, Mode: claimModeEffect}
	if err = cx.st.withClaimSQL(gateCtx(t), []claimSQLScope{scope}, allowAllClaimSQL, func(st *Store) error {
		_, err := st.db.Exec(`UPDATE apps SET deleted_at=0 WHERE account_id=? AND app='titogo'`, OpsAccountID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	key := release.AppTombstoneKey("bab", "titogo")
	body, etag, err := cx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var tomb release.AppTombstone
	if err = json.Unmarshal(body, &tomb); err != nil {
		t.Fatal(err)
	}
	tomb.DeletedAt = time.Now().Add(-release.TrashCooloff - time.Hour)
	body, err = json.Marshal(tomb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cx.rel.Put(ctx, key, body, etag); err != nil {
		t.Fatal(err)
	}
	p := cx.srv.cfg.ClaimPurge
	id, err := p.Request(ctx, "bab", "titogo", "auto-projection", "automatic", "auto-purge")
	if id == "" || err != nil && !errors.Is(err, hostops.ErrPending) {
		t.Fatalf("request %s: %v", id, err)
	}
	cx.publishPurgeCensus(t, id)
	for i := 0; i < 12 && cx.ownsPurge(t, "bab", "titogo", id); i++ {
		if err = p.Resume(ctx, "bab", "titogo", id, a.Value.AppID); err != nil && !errors.Is(err, hostops.ErrPending) {
			t.Fatal(err)
		}
	}
	if cx.ownsPurge(t, "bab", "titogo", id) {
		t.Fatal("automatic purge did not finish")
	}
	if _, err = cx.st.ClaimAppID(OpsAccountID, "titogo"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old row survived: %v", err)
	}
}
