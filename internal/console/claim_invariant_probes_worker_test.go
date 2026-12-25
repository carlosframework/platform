package console

// claim_invariant_probes_worker_test.go is the probe table for the recorded
// workers that are not doors. A worker answers nothing, so the proof is its
// work: a bucket object, a SQL row or the line it logs, read from the world
// after one bounded run. A run that did nothing (no pointer to expire, no
// alert to send, no box to report on) is not coverage.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/infraview"
	"github.com/carlosframework/platform/internal/media/mediatest"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// claimLogWorkerProbe runs a worker that only logs, and answers the log: the
// reply's body is what the worker said, so the probe's markers are the lines
// it must have said about a real finding.
func claimLogWorkerProbe(name string, setup func(*testing.T, *claimCase), want ...string) claimProbe {
	return claimProbe{
		serial: "captures the process-wide log output (captureLogTo): another case's log lines would land in its answer",
		setup:  setup,
		do: func(t *testing.T, cx *claimCase) claimReply {
			claimMustRunAlone(t, "log worker probe "+name)
			var logs strings.Builder
			restore := captureLogTo(&logs)
			reply := claimWorkerReply(name)(t, cx)
			restore()
			reply.Body = logs.String()
			return reply
		},
		body: want,
	}
}

// claimRegionalApp is app blog homed in uk with a no-region instance record
// created after it: the shape a console rolled below the floor writes, which
// the placement check lists as a discrepancy candidate.
func claimRegionalApp(t *testing.T, cx *claimCase) {
	t.Helper()
	scope := []claimSQLScope{{AccountID: OpsAccountID, App: "blog", AppID: "claim-bab-blog", Mode: claimModeEffect}}
	err := cx.st.withClaimSQL(gateCtx(t), scope, allowAllClaimSQL, func(v *Store) error {
		if _, err := v.CreateAppInRegion(OpsAccountID, "blog", claimFxOwner, "uk", "chosen", time.Now().Add(-time.Hour)); err != nil {
			return err
		}
		return v.BindClaimAppIdentity(OpsAccountID, "blog", "claim-bab-blog")
	})
	if err != nil {
		t.Fatalf("stage the regional app: %v", err)
	}
	cx.putAdmission(t, "bab", "blog", hostops.AppAdmission{V: 1, AppID: "claim-bab-blog", Revision: 1, Epoch: 1, State: "open",
		Registrations: map[string]hostops.Registration{}, Effects: map[string]hostops.Effect{}})
	rec := provision.Record{Schema: 1, Host: "drift.go.tito.io", App: "blog", Account: release.OpsAccount, Channel: "stable", CreatedAt: time.Now()}
	if err := provision.CreateRecord(context.Background(), cx.rel, rec); err != nil {
		t.Fatalf("stage the drifting record: %v", err)
	}
}

var claimWorkerProbes = map[string]claimProbe{
	// ---- reads: they say what they found ----
	"worker ReportApexSquats": claimLogWorkerProbe("ReportApexSquats", func(t *testing.T, cx *claimCase) {
		// A route at titogo's platform apex that belongs to another app.
		cx.addRoute(t, registry.Route{Host: "titogo.bab.oncarlos.com", Kind: "instance", Status: "ready",
			App: "kass", Account: "bab", Addr: "127.0.0.1:9301"})
	}, "apex squat", "titogo.bab.oncarlos.com"),
	"worker StartRunSweep":                 claimLogWorkerProbe("StartRunSweep", nil, "run sweep", "host-claim console"),
	"worker FleetRelabel":                  claimLogWorkerProbe("FleetRelabel", nil, "fleet relabel", "host-claim console"),
	"worker ManagedFleets":                 claimLogWorkerProbe("ManagedFleets", nil, "managed fleets", "host-claim console"),
	"worker ManagedOrphanSweep":            claimLogWorkerProbe("ManagedOrphanSweep", nil, "managed orphan sweep", "host-claim console"),
	"worker StartSeedsPass":                claimLogWorkerProbe("StartSeedsPass", nil, "seeds pass", "host-claim console"),
	"worker StartDomainPurchasePass":       claimLogWorkerProbe("StartDomainPurchasePass", nil, "domain purchase pass", "host-claim console"),
	"worker StartInferencePublisher":       claimLogWorkerProbe("StartInferencePublisher", nil, "inference publisher", "host-claim console"),
	"worker StartLifetimesCutoverWatch":    claimLogWorkerProbe("StartLifetimesCutoverWatch", nil, "lifetimes cutover watch", "host-claim console"),
	"worker StartLifetimeRecoveryPass":     claimLogWorkerProbe("StartLifetimeRecoveryPass", nil, "lifetime recovery pass", "host-claim console"),
	"worker StartIncarnationMigrationPass": claimLogWorkerProbe("StartIncarnationMigrationPass", nil, "incarnation migration pass", "host-claim console"),
	// The sign-in workers' line is their job label and the sign-in claims
	// refusal (copy ids jobs.signin_* and claims.unsupported).
	"worker SigninAttemptSweep":    claimLogWorkerProbe("SigninAttemptSweep", nil, "Sign-in attempt cleanup", claimSigninUnsupportedMsg),
	"worker SigninRevocationSweep": claimLogWorkerProbe("SigninRevocationSweep", nil, "Old member removals cleanup", claimSigninUnsupportedMsg),
	"worker SigninDrain":           claimLogWorkerProbe("SigninDrain", nil, "Member removals to boxes", claimSigninUnsupportedMsg),
	"worker IconFinder":            claimLogWorkerProbe("IconFinder", nil, "App icons", "off on a host-claim console"),
	"worker SigninRenew":           claimLogWorkerProbe("SigninRenew", nil, "Member list renewal", claimSigninUnsupportedMsg),
	"worker SigninFinish":          claimLogWorkerProbe("SigninFinish", nil, "Sign-in gate switching", claimSigninUnsupportedMsg),
	"worker StartMediaPass": claimLogWorkerProbe("StartMediaPass", func(t *testing.T, cx *claimCase) {
		// With an engine, so the worker reaches its host-claim refusal.
		cx.srv.cfg.MediaEngine = mediatest.NewFakeEngine(time.Now)
	}, "media pass", "host-claim console"),
	"worker LogPlacementDiscrepancies": claimLogWorkerProbe("LogPlacementDiscrepancies", claimRegionalApp,
		msgPlacementDiscrepancy("drift.go.tito.io", "blog", "uk")),

	// ---- nonApp: they write deployment state ----
	"worker LinkSync": {
		// A link minted with no channel written (the poll's first sync
		// skipped, as when it fails): the worker's first pass writes the
		// channel from the links row and records the sync on it.
		setup: func(t *testing.T, cx *claimCase) {
			now := time.Now()
			userCode, deviceCode, err := cx.st.NewLinkAuth("shop-home", "operator@home", "192.0.2.9", now)
			if err != nil {
				t.Fatal(err)
			}
			if err := cx.st.ApproveLinkAuth(userCode, claimFxOwner, OpsAccountID, now); err != nil {
				t.Fatal(err)
			}
			if res, err := cx.st.pollCLIAuth(deviceCode, now); err != nil || res.LinkID == "" {
				t.Fatalf("mint the link: %+v %v", res, err)
			}
		},
		do: claimWorkerReply("LinkSync"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var id, hash string
			if err := cx.st.db.QueryRow(`SELECT id, token_hash FROM links`).Scan(&id, &hash); err != nil {
				return "no links row: " + err.Error()
			}
			if ids, err := cx.st.linksNeedingSync(); err != nil || len(ids) != 0 {
				return fmt.Sprintf("links still unsynced after the worker: %v %v", ids, err)
			}
			reg, err := cx.srv.linkReg()
			if err != nil {
				return err.Error()
			}
			auth, err := reg.LinkChannelAuth()
			if err != nil {
				return err.Error()
			}
			if auth[registry.LinkChannelName(id)] != hash {
				return "the worker did not write the link's channel"
			}
			return ""
		},
	},
	"worker PublishMovesConsole": {
		setup: func(t *testing.T, cx *claimCase) { cx.srv.cfg.MovesEnabled = true },
		do:    claimWorkerReply("PublishMovesConsole"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var rec moves.ConsoleRecord
			if !cx.bucketJSON(moves.ConsoleKey, &rec) {
				return "no " + moves.ConsoleKey + " was published"
			}
			if rec.V != 1 || rec.Protocol != moves.ProtocolVersion || rec.At.IsZero() {
				return "the published moves console record is not this console's"
			}
			return ""
		},
	},
	"worker StartAlertEngine": {
		// The world is a host-claim console, so the engine is off (R2 #2,
		// R-23). One box with a disk alert firing: an engine that ran would
		// read it and write alert_* rows. Successful incident creation is
		// pinned off host-claim in alertengine_pass_test.go.
		serial: "captures the process-wide log output (captureLogTo): another case's log lines would land in its answer",
		setup: func(t *testing.T, cx *claimCase) {
			now := time.Now().UTC()
			state := metrics.AlertState{V: 1, Box: "box1", UpdatedAt: now,
				Rules: map[string]metrics.RuleState{"disk": {Firing: true, FiredAt: now, Value: 91}}}
			body, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cx.rel.Put(context.Background(), metrics.AlertKey("box1"), body, ""); err != nil {
				t.Fatal(err)
			}
		},
		// The reply is what the worker logged and its count of store calls,
		// through a counting store swapped in for the run (after quiesce, so
		// nothing else is reading cfg.Releases).
		do: func(t *testing.T, cx *claimCase) claimReply {
			claimMustRunAlone(t, "worker StartAlertEngine")
			counting := &claimCountingStore{Store: cx.srv.cfg.Releases}
			cx.srv.cfg.Releases = counting
			var logs strings.Builder
			restore := captureLogTo(&logs)
			reply := claimWorkerReply("StartAlertEngine")(t, cx)
			restore()
			cx.srv.cfg.Releases = counting.Store
			reply.Body = fmt.Sprintf("%s; store calls %d", logs.String(), counting.calls.Load())
			return reply
		},
		body: []string{"alert engine: off on a host-claim console", "; store calls 0"},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if st, ok := jobStatusOf(cx.srv, "StartAlertEngine"); ok {
				return fmt.Sprintf("the job is still listed (%+v): an off worker drops off the list", st)
			}
			for _, table := range []string{"alert_connectors", "alert_incidents", "alert_fires", "alert_outbox", "alert_meta"} {
				if n := cx.sqlCount(t, "SELECT COUNT(*) FROM "+table); n != 0 {
					return fmt.Sprintf("the engine wrote %d %s rows", n, table)
				}
			}
			return ""
		},
	},
	"worker StartEconomicsPass": {
		setup: func(t *testing.T, cx *claimCase) {
			// The bill pull is the one stage that would reach AWS: a seam answers it.
			cx.srv.ceCosts = func(context.Context, ceQuery) (map[string]float64, error) {
				return map[string]float64{"AmazonEC2": 1}, nil
			}
		},
		do: claimWorkerReply("StartEconomicsPass"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			day := usage.DayOf(time.Now())
			var census usage.CensusDay
			if !cx.bucketJSON(usage.CensusDayKey(day), &census) || census.Date != day {
				return "no census day was written for " + day
			}
			var bill economics.Bill
			if !cx.bucketJSON(economics.BillKey(time.Now().UTC().Format("2006-01")), &bill) || bill.TotalUSD != 1 {
				return "no bill was pulled for the month"
			}
			return ""
		},
	},
	"worker StartGeoipJobs": {
		setup: func(t *testing.T, cx *claimCase) {
			// A blob no pointer names: the orphan a crashed publish leaves.
			if _, err := cx.rel.Put(context.Background(), geoip.BlobKey(strings.Repeat("a", 64)), []byte("x"), ""); err != nil {
				t.Fatal(err)
			}
		},
		do: claimWorkerReply("StartGeoipJobs"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.bucketHas(geoip.BlobKey(strings.Repeat("a", 64))) {
				return "the orphan blob survived the sweep"
			}
			return ""
		},
	},
	"worker StartHostReports": {
		serial: "swaps the package variable hostRunningImage",
		setup: func(t *testing.T, cx *claimCase) {
			claimMustRunAlone(t, "worker StartHostReports")
			// The box's guard files are not here; the seam says what this
			// process is running, as the guard would.
			prev := hostRunningImage
			hostRunningImage = func() (hostfloor.Running, error) {
				return hostfloor.Running{ReleaseTag: "v1.0.0", Hash: claimFxConsoleSHA, Protocol: 1, BootID: "claim-fixture-boot", GuardReady: true}, nil
			}
			t.Cleanup(func() { hostRunningImage = prev })
		},
		do: claimWorkerReply("StartHostReports"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var report struct {
				Actor     string `json:"actor"`
				Component string `json:"component"`
			}
			if !cx.bucketJSON("status/consoles/"+claimFxConsole+".json", &report) {
				return "this console's census report was not written"
			}
			if report.Actor != claimFxConsole || report.Component != "console" {
				return "the census report is not this console's"
			}
			return ""
		},
	},
	"worker StartInfraPass": {
		setup: claimInventorySeam,
		do:    claimWorkerReply("StartInfraPass"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var inv infraview.Inventory
			if !cx.bucketJSON(infraview.InventoryKey, &inv) || inv.Provider != "aws" {
				return "no inventory snapshot was stored"
			}
			return ""
		},
	},
	"worker PublishPlansMarker": {
		setup: func(t *testing.T, cx *claimCase) { cx.srv.cfg.PlanCatalog = examplePlanCatalog(t) },
		do:    claimWorkerReply("PublishPlansMarker"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var m plans.Marker
			if !cx.bucketJSON(plans.MarkerKey(), &m) || !m.Enabled {
				return "no enabled plans marker was published"
			}
			return ""
		},
	},
	"worker StartEgressReport": {
		setup: func(t *testing.T, cx *claimCase) {
			// titogo allows 10.0.5.20, which box annie then publishes; the
			// alert goes to the server's own sink, not process-wide state.
			claimPolicyLease(cx)
			if st, _, out := rawReqHeader(t, http.MethodPut, cx.ts.URL+"/api/cli/apps/bab/titogo/policy", cx.bearer,
				`{"egress_allow":["10.0.5.20"]}`, map[string]string{"If-None-Match": "*"}); st != http.StatusOK {
				t.Fatalf("stage the egress allow = %d %s", st, out)
			}
			putEdgesAddrs(t, cx.rel, "annie", []string{"10.0.5.20"})
			cx.srv.egressReport.page = func(context.Context, string, string, string) error { return nil }
		},
		do: claimWorkerReply("StartEgressReport"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if got := cx.srv.egressConflicts()["10.0.5.20"]; got != "annie" {
				return "the report did not find titogo's allowed 10.0.5.20 on box annie"
			}
			return ""
		},
	},
	"worker StartPlanGracePass": {
		setup: func(t *testing.T, cx *claimCase) { cx.srv.cfg.PlanCatalog = examplePlanCatalog(t) },
		do:    claimWorkerReply("StartPlanGracePass"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			acct, err := cx.srv.store.AccountBySqid("bab")
			if err != nil || acct == nil {
				return "no bab account"
			}
			if states, err := cx.srv.store.CapStates(acct.ID); err != nil || len(states) == 0 {
				return "no plan cap state was written for bab"
			}
			return ""
		},
	},
	"worker StartBillingSyncPass": {
		setup: claimBillingWorld,
		do:    claimWorkerReply("StartBillingSyncPass"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			return claimBillingPlanIs(t, cx, "personal")
		},
	},
	"worker StartOperatorEmails": {
		setup: func(t *testing.T, cx *claimCase) {
			cx.srv.consoleMail, cx.srv.sendFederated = &fakeConsoleMail{ready: true}, nil
			if _, err := cx.st.OpenAction(context.Background(), OperatorAction{Kind: actionPerson, Address: "a@example.com", Reason: "r", By: modOwner},
				[]operatorMailRow{{Kind: opMailOwner, To: "a@example.com", State: opMailQueued}}, 0, time.Now()); err != nil {
				t.Fatal(err)
			}
		},
		do: claimWorkerReply("StartOperatorEmails"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if n := countWhere(t, cx.st, "operator_mail", "state = 'sent'"); n != 1 {
				return "the owner's email was not sent"
			}
			return ""
		},
	},
	"worker StartPlanLimitsPass": {
		setup: func(t *testing.T, cx *claimCase) { cx.srv.cfg.PlanCatalog = examplePlanCatalog(t) },
		do:    claimWorkerReply("StartPlanLimitsPass"),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var rec plans.Record
			if !cx.bucketJSON(plans.LimitsKey("bab"), &rec) {
				return "no limits record was published for bab"
			}
			if rec.Plan != "free" || rec.Limits.RunningThings != 3 {
				return "the published limits record is not the default plan's"
			}
			return ""
		},
	},
}

// claimCountingStore counts every call through the release.Store methods.
// It implements none of the optional extensions, so a reader that would use
// one falls back to List or Get, which are counted.
type claimCountingStore struct {
	release.Store
	calls atomic.Int64
}

func (c *claimCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.calls.Add(1)
	return c.Store.Get(ctx, key)
}
func (c *claimCountingStore) List(ctx context.Context, prefix string) ([]string, error) {
	c.calls.Add(1)
	return c.Store.List(ctx, prefix)
}
func (c *claimCountingStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	c.calls.Add(1)
	return c.Store.ListDirs(ctx, prefix)
}
func (c *claimCountingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	c.calls.Add(1)
	return c.Store.Put(ctx, key, body, ifMatch)
}
func (c *claimCountingStore) Delete(ctx context.Context, key string) error {
	c.calls.Add(1)
	return c.Store.Delete(ctx, key)
}
