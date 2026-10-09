package console

import (
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/release"
	"testing"
	"time"
)

func TestPlan9SQLRecoveryWithoutSQLNeedsNoDatabase(t *testing.T) {
	raw := release.NewDirStore(t.TempDir())
	w := claimTestWriter(t, raw)
	seedClaimAdmission(t, raw, "bab", "demo", hostops.AppAdmission{V: 1, AppID: "app", Revision: 1, Epoch: 1, State: "closed", Op: &hostops.AppOperation{ID: "unused", Kind: hostops.OpAppMutation, AppID: "app", Intent: map[string]string{"action": "settings"}}, Registrations: map[string]hostops.Registration{}, Effects: map[string]hostops.Effect{}})
	st := openGatedStore(t)
	if err := st.rawBoot.Close(); err != nil {
		t.Fatal(err)
	}
	s := &Server{store: st, cfg: Config{HostClaimOps: &hostops.Controller{Store: raw, Control: w, Now: time.Now}}}
	if err := s.sweepOneClaimAdmission(t.Context(), hostops.App{Account: "bab", Name: "demo"}); err != nil {
		t.Fatalf("unrelated operation stopped by SQL receipt failure: %v", err)
	}
	a, err := hostops.ReadAdmission(t.Context(), raw, "bab", "demo", "app")
	if err != nil {
		t.Fatal(err)
	}
	if a.Value.Op != nil || a.Value.State != "open" {
		t.Fatal("unissued operation did not recover")
	}
}

func TestPlan9SQLRecoveryFailureStillDrainsIndependentRegistration(t *testing.T) {
	raw := release.NewDirStore(t.TempDir())
	w := claimTestWriter(t, raw)
	reg := hostops.Registration{Kind: hostops.RegistrationIngest, Owner: claimTestOwner, AppID: "app", Epoch: 1, Expires: time.Now().Add(-time.Hour)}
	other := reg
	other.Kind = "create"
	other.Host = "unused.example"
	other.Claim = hostops.SavedClaim{Absent: true}
	seedClaimAdmission(t, raw, "bab", "demo", hostops.AppAdmission{V: 1, AppID: "app", Revision: 1, Epoch: 1, State: "open", Registrations: map[string]hostops.Registration{"sql": reg, "non-sql": other}, Effects: map[string]hostops.Effect{"sql": {ID: "sql", OperationID: "sql", AppID: "app", Resource: "app-sql:sql", Action: "sql-ingest", Owner: claimTestOwner, State: "issued", Inputs: map[string]string{"sql_database": "original"}}}})
	st := openGatedStore(t)
	if err := st.rawBoot.Close(); err != nil {
		t.Fatal(err)
	}
	s := &Server{store: st, cfg: Config{HostClaimOps: &hostops.Controller{Store: raw, Control: w, Now: time.Now}}}
	if err := s.sweepOneClaimAdmission(t.Context(), hostops.App{Account: "bab", Name: "demo"}); err == nil {
		t.Fatal("SQL identity error disappeared")
	}
	a, err := hostops.ReadAdmission(t.Context(), raw, "bab", "demo", "app")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Value.Registrations["non-sql"]; ok {
		t.Fatal("unrelated non-SQL registration was not drained")
	}
	if a.Value.Effects["sql"].State != "issued" {
		t.Fatal("SQL failure settled uncertain work")
	}
}
