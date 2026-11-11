package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/smithy-go"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func bindScanIdentity(t *testing.T, x *scanRig, ref, iid string) *departureIdentities {
	t.Helper()
	signer := boxidtest.NewSigner(t)
	repo := &departureIdentities{Registry: x.r, Store: x.store, Verifier: boxid.Verifier{Account: x.d.Box.Account, Certs: signer.Certs()}, Fixed: map[string]string{ref: iid}, Region: x.d.Box.Scope.CloudRegion}
	_, raw := signer.Record(t, ref, x.d.Box.Account, x.d.Box.Scope.CloudRegion, iid)
	if _, err := x.store.Put(t.Context(), boxid.Key(ref), raw, ""); err != nil {
		t.Fatal(err)
	}
	if obs, err := repo.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: ref, Scope: x.d.Box.Scope}, EdgesKey: "control/edges/" + ref + ".json", EdgesETag: "identity-observation"}); err != nil {
		t.Fatal(err)
	} else if iid == x.d.Box.InstanceID {
		x.d.Box = obs.Box
		db, e := sql.Open("sqlite", x.r.Path())
		if e != nil {
			t.Fatal(e)
		}
		defer db.Close()
		raw, _ := json.Marshal(x.d)
		if _, e = db.Exec(`UPDATE ha_departures SET body=? WHERE id=?`, raw, x.d.ID); e != nil {
			t.Fatal(e)
		}
	}
	x.c.cfg.Identities = repo
	return repo
}

func TestDepartureReplacementRevision(t *testing.T) {
	for _, mode := range []string{"unchanged-binding", "verified-new-binding", "unverifiable-binding", "same-etag"} {
		t.Run(mode, func(t *testing.T) {
			x := newScanRigRef(t, 1, "dead")
			iid := x.d.Box.InstanceID
			if mode == "verified-new-binding" {
				iid = "i-2123456789abcdef0"
			}
			repo := bindScanIdentity(t, x, x.d.Box.Ref, iid)
			if mode == "unverifiable-binding" {
				repo.Verifier = boxid.Verifier{}
			}
			x.pass(t)
			s, err := x.r.DepartureScan(t.Context(), x.d.ID)
			if err != nil {
				t.Fatal(err)
			}
			s.Generation = departureInventoryDigest(x.inv)
			// This completion-only fixture supplies a finished rescan.
			for _, h := range x.inv.Records {
				s.Visited[h.Host] = registry.HADepartureVisit{RecordDigest: scanDigest(h)}
			}
			s.DeleteUncertain = true
			if err = x.r.SaveDepartureScan(t.Context(), x.d.ID, "authority_complete", s); err != nil {
				t.Fatal(err)
			}
			tag := x.d.EdgesETag
			if mode != "same-etag" {
				raw, _ := json.Marshal(edgesfile.PlacementView{V: 1, Box: x.d.Box.Ref, BoxID: x.d.Box.Ref, Region: x.d.Box.Scope.CloudRegion, Placement: x.d.Box.Scope.Placement, DataBucket: x.d.Box.Scope.DataBucket, SecretsKeyFP: x.d.Box.Scope.SecretsKeyFP})
				tag, err = x.store.Put(t.Context(), x.d.EdgesKey, raw, tag)
				if err != nil {
					t.Fatal(err)
				}
			}
			before := x.locks.reads
			err = x.c.Complete(t.Context(), x.d.ID)
			d, e := x.r.Departure(t.Context(), x.d.ID)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "verified-new-binding" {
				if err != nil || d.Phase != "complete" {
					t.Fatalf("phase=%s err=%v", d.Phase, err)
				}
			} else if err == nil || d.Phase != "authority_complete" || d.LastPage.IsZero() || d.LastError == "" {
				t.Fatalf("unverified replacement not held and paged: %+v %v", d, err)
			}
			if _, got, e := x.store.Get(t.Context(), x.d.EdgesKey); e != nil || got != tag {
				t.Fatalf("replacement altered: %s %v", got, e)
			}
			if x.locks.reads != before {
				t.Fatal("delete retry rescanned locks")
			}
		})
	}
}

func TestDepartureUnrelatedLockCensus(t *testing.T) {
	for _, mode := range []string{"legacy-peer", "legacy-dead", "legacy-hostpid", "legacy-pid", "no-iid", "marker-no-iid", "ha-peer", "other-placement", "old-marker-peer", "old-marker-dead", "tombstone", "malformed-ha", "dead-ha"} {
		t.Run(mode, func(t *testing.T) {
			x := newScanRig(t, 1)
			h := x.inv.Records[0]
			v := x.locks.views[h.Host]
			v.Lock.Release = nil
			v.Lock.ExpiresAt = x.now.Add(-time.Hour)
			ref, iid := "live", "i-2123456789abcdef0"
			if mode == "legacy-dead" || mode == "old-marker-dead" || mode == "dead-ha" {
				ref, iid = x.d.Box.Ref, x.d.Box.InstanceID
			}
			if mode == "no-iid" {
				iid = ""
			}
			v.Lock.Owner = hafresh.OwnerFor(hafresh.Self{Ref: ref, IID: iid, Boot: "boot"}, 1, mode == "ha-peer" || mode == "dead-ha" || mode == "other-placement")
			switch mode {
			case "legacy-peer", "legacy-dead":
				x.inv.Records[0].HA = false
			case "legacy-hostpid":
				v.Lock.Owner = "live:123"
			case "legacy-pid":
				v.Lock.Owner = "pid-123"
			case "marker-no-iid":
				v.Lock.Release = &hafresh.Marker{V: 1, Box: "live", Lifetime: "life"}
				v.Lock.Owner = hafresh.MarkerOwner(*v.Lock.Release)
				v.Lock.ExpiresAt = time.Unix(0, 0)
			case "other-placement":
				x.inv.Records[0].Placement = "other"
			case "old-marker-peer", "old-marker-dead":
				v.Lock.Release = &hafresh.Marker{V: 1, Box: ref, IID: iid, Lifetime: "old"}
				v.Lock.Owner = hafresh.MarkerOwner(*v.Lock.Release)
				v.Lock.ExpiresAt = time.Unix(0, 0)
			case "tombstone":
				v.Lock.Owner = "moved:operation"
				v.Lock.ExpiresAt = time.Unix(0, 0)
			case "malformed-ha":
				v.Lock.Owner = "box/v1;ref=dead;iid=bad;ha=1"
			}
			x.locks.views[h.Host] = v
			validations := 0
			x.c.cfg.ValidateSuccessor = func(context.Context, string, string) (bool, error) { validations++; return false, nil }
			for range 3 {
				x.pass(t)
			}
			d, err := x.r.Departure(t.Context(), x.d.ID)
			if err != nil {
				t.Fatal(err)
			}
			blocked := mode == "malformed-ha" || mode == "old-marker-dead" || mode == "dead-ha"
			if (d.Phase != "complete") != blocked {
				t.Fatalf("phase=%s imports=%d", d.Phase, x.imports)
			}
			if !blocked && (validations != 0 || x.imports != 0) {
				t.Fatalf("unrelated lock validated/imported: %d/%d", validations, x.imports)
			}
		})
	}
}

type timedScanReader struct {
	x      *scanRig
	expiry time.Time
}

func (r timedScanReader) ReadLock(ctx context.Context, b, p string) (hafresh.View, error) {
	v, e := r.x.locks.ReadLock(ctx, b, p)
	r.x.now = r.expiry.Add(time.Nanosecond)
	return v, e
}
func TestDepartureReadMustStartPastExpiry(t *testing.T) {
	x := newScanRig(t, 1)
	h := x.inv.Records[0]
	v := x.locks.views[h.Host]
	v.Lock.Release = nil
	v.Lock.Owner = hafresh.OwnerFor(hafresh.Self{Ref: x.d.Box.Ref, IID: x.d.Box.InstanceID}, 1, true)
	v.Lock.ExpiresAt = x.now.Add(time.Second)
	x.locks.views[h.Host] = v
	x.c.cfg.NewReader = func(context.Context, string) (DepartureLockReader, error) {
		return timedScanReader{x, v.Lock.ExpiresAt}, nil
	}
	x.pass(t)
	if x.imports != 0 {
		t.Fatal("import used a read started before expiry")
	}
	x.c.cfg.NewReader = func(context.Context, string) (DepartureLockReader, error) { return x.locks, nil }
	x.pass(t)
	if x.imports != 1 || x.locks.reads != 2 {
		t.Fatal(x.imports, x.locks.reads)
	}
}

type failedCompletionGet struct {
	*completionStore
	err error
}

func (s *failedCompletionGet) Get(ctx context.Context, k string) ([]byte, string, error) {
	return nil, "", s.err
}
func TestDepartureFailureBackoff(t *testing.T) {
	for _, mode := range []string{"identity", "identity-unknown", "identity-invalid", "edges-key", "get", "get-permission", "open", "unsupported", "index", "delete"} {
		t.Run(mode, func(t *testing.T) {
			x := newScanRig(t, 0)
			if !strings.HasPrefix(mode, "identity") {
				x.pass(t)
				s, _ := x.r.DepartureScan(t.Context(), x.d.ID)
				s.DeleteUncertain = true
				if e := x.r.SaveDepartureScan(t.Context(), x.d.ID, "authority_complete", s); e != nil {
					t.Fatal(e)
				}
			} else {
				x.c.evidence = nil
				if mode == "identity-unknown" {
					x.c.cfg.Identities = &departureIdentities{Registry: x.r}
				}
				if mode == "identity-invalid" {
					repo := bindScanIdentity(t, x, x.d.Box.Ref, x.d.Box.InstanceID)
					repo.Verifier = boxid.Verifier{}
				}
			}
			store := &completionStore{Store: x.store, raw: x.store, indexFail: mode == "index"}
			switch mode {
			case "edges-key":
				db, e := sql.Open("sqlite", x.r.Path())
				if e != nil {
					t.Fatal(e)
				}
				defer db.Close()
				d := x.d
				d.EdgesKey = "wrong"
				raw, _ := json.Marshal(d)
				if _, e = db.Exec(`UPDATE ha_departures SET body=? WHERE id=?`, raw, d.ID); e != nil {
					t.Fatal(e)
				}
			case "get-permission":
				x.c.cfg.OpenStore = func(context.Context) (release.Store, error) {
					return &failedCompletionGet{store, &smithy.GenericAPIError{Code: "AccessDenied"}}, nil
				}
			case "delete":
				store.deleteErr = errors.New("delete_failed")
				x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return store, nil }
			case "get":
				x.c.cfg.OpenStore = func(context.Context) (release.Store, error) {
					return &failedCompletionGet{store, errors.New("get_denied")}, nil
				}
			case "open":
				x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return nil, errors.New("open_failed") }
			case "unsupported":
				x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return struct{ release.Store }{x.store}, nil }
			case "index":
				x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return store, nil }
			}
			pages := 0
			x.c.cfg.Page = func(context.Context, registry.HADeparture, []provision.DepartureHost) error { pages++; return nil }
			for _, wait := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute} {
				var err error
				if strings.HasPrefix(mode, "identity") {
					_, err = x.c.ScanPass(t.Context())
				} else {
					err = x.c.Complete(t.Context(), x.d.ID)
				}
				if err == nil {
					t.Fatal("error swallowed")
				}
				d, e := x.r.Departure(t.Context(), x.d.ID)
				if e != nil || d.NextAttempt.Sub(x.now) != wait || d.LastPage.IsZero() {
					t.Fatalf("wait=%s departure=%+v err=%v", wait, d, e)
				}
				x.now = d.NextAttempt
			}
			want := 1
			if mode == "get-permission" {
				want = 0
			}
			if pages != want {
				t.Fatal("page count", pages)
			}
		})
	}
}

func TestDeparturePermissionFaultNotice(t *testing.T) {
	x := newScanRig(t, 0)
	store := &completionStore{Store: x.store, raw: x.store, deny: true}
	x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return store, nil }
	var logs []string
	x.c.cfg.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	pages := 0
	x.c.cfg.Page = func(context.Context, registry.HADeparture, []provision.DepartureHost) error { pages++; return nil }
	x.pass(t)
	_, _ = x.c.ScanPass(t.Context())
	for range 2 {
		_ = x.c.Complete(t.Context(), x.d.ID)
	}
	count := 0
	for _, l := range logs {
		if strings.Contains(l, "ha_departure_permission_fault") && strings.Contains(l, x.d.EdgesKey) {
			count++
		}
		if strings.Contains(l, "Check the box's wake state") {
			t.Fatal("permission fault used C3")
		}
	}
	if count != 1 || pages != 0 {
		t.Fatal(logs, pages)
	}
	store.deny = false
	store.indexFail = true
	_ = x.c.Complete(t.Context(), x.d.ID)
	s, e := x.r.DepartureScan(t.Context(), x.d.ID)
	if e != nil || s.PermissionAlerted {
		t.Fatal("permission fault not cleared", s, e)
	}
}

type heldDeleteQueue struct{ entered, release chan struct{} }

func (q *heldDeleteQueue) Receive(ctx context.Context, _ time.Duration) ([]hadeparture.Message, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (q *heldDeleteQueue) Delete(ctx context.Context, _ string) error {
	close(q.entered)
	select {
	case <-q.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func TestDepartureAckDoesNotBlockRecord(t *testing.T) {
	x := newScanRig(t, 0)
	x.c.cfg.Self.Account = x.d.Box.Account
	x.c.cfg.Self.InstanceID = "i-0123456789abcdef0"
	q := &heldDeleteQueue{make(chan struct{}), make(chan struct{})}
	ready := make(chan struct{})
	// Initialize the real consumer's queue without sending an event.
	x.c.consumer = hadeparture.NewConsumer(func(context.Context) error { return nil }, x.c.record, nil)
	life, e := x.c.Start(t.Context(), func(context.Context) (hadeparture.Queue, error) { close(ready); return q, nil })
	if e != nil {
		t.Fatal(e)
	}
	defer life.Stop(context.Background())
	<-ready
	x.c.receipts = map[string]string{x.d.Box.InstanceID: "old"}
	ack := make(chan error, 1)
	go func() {
		// Queue installation follows MakeQueue; retry only that startup refusal.
		for {
			e := x.c.ackIID(t.Context(), x.d.Box.InstanceID)
			if e == nil || e.Error() != "ha_receipt_unavailable" {
				ack <- e
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	select {
	case <-q.entered:
	case <-time.After(time.Second):
		t.Fatal("delete never started")
	}
	recorded := make(chan error, 1)
	go func() {
		recorded <- x.c.record(t.Context(), hadeparture.Message{Receipt: "new", Body: terminationHint(x.d.Box.InstanceID)})
	}()
	blocked := false
	select {
	case e = <-recorded:
		if e != nil {
			t.Error(e)
		}
	case <-time.After(time.Second):
		blocked = true
	}
	close(q.release)
	if e = <-ack; e != nil {
		t.Error(e)
	}
	if blocked {
		if e = <-recorded; e != nil {
			t.Error(e)
		}
		t.Error("record blocked on network Delete")
	}
	x.c.receiptMu.Lock()
	defer x.c.receiptMu.Unlock()
	if x.c.receipts[x.d.Box.InstanceID] != "new" {
		t.Error("old acknowledgement removed current receipt")
	}
}

func installScanSuccessorValidator(t *testing.T, x *scanRig, boxes ...hadeparture.Box) {
	t.Helper()
	a, _, _ := departureArmFixtureBucket(t, x.d.Box.Scope.DataBucket)
	signer := boxidtest.NewSigner(t)
	// The armed controller keeps the fixture's own registry. Its work loop
	// steps as soon as the journal is ready, with the real clock; on the
	// rig's registry that step reserved the rig's departure until wall time
	// plus 30 s, so the rig's next pass at its fixed clock found nothing due
	// (CI flake "0 0" in TestDeparturePoolCoverage). The validator only reads
	// identities the loop below records, so it needs no shared journal.
	a.Self = x.c.cfg.Self
	a.Verifier = boxid.Verifier{Account: x.d.Box.Account, Certs: signer.Certs()}
	a.OpenStore = x.c.cfg.OpenStore
	fixed := map[string]string{}
	for _, b := range boxes {
		fixed[b.Ref] = b.InstanceID
		_, raw := signer.Record(t, b.Ref, b.Account, b.Scope.CloudRegion, b.InstanceID)
		if _, e := x.store.Put(t.Context(), boxid.Key(b.Ref), raw, ""); e != nil {
			t.Fatal(e)
		}
	}
	raw, _ := json.Marshal(fixed)
	getenv := a.Getenv
	a.Getenv = func(k string) string {
		if k == departureBindingsEnv {
			return string(raw)
		}
		return getenv(k)
	}
	armed, life, e := armHADepartures(t.Context(), a)
	if e != nil {
		t.Fatal(e)
	}
	select {
	case <-life.Started():
	case <-time.After(5 * time.Second):
		_ = life.Stop(context.Background())
		t.Fatal("successor fixture did not start")
	}
	if e = life.Stop(context.Background()); e != nil {
		t.Fatal(e)
	}
	for _, b := range boxes {
		if _, e = armed.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: b, EdgesKey: "control/edges/" + b.Ref + ".json", EdgesETag: "known"}); e != nil {
			t.Fatal(e)
		}
	}
	x.c.cfg.ValidateSuccessor = armed.cfg.ValidateSuccessor
}

func TestDeparturePermissionFaultEpisodes(t *testing.T) {
	x := newScanRig(t, 0)
	store := &completionStore{Store: x.store, raw: x.store, deny: true}
	x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return store, nil }
	notices := 0
	x.c.cfg.Logf = func(f string, _ ...any) {
		if strings.Contains(f, "ha_departure_permission_fault") {
			notices++
		}
	}
	x.pass(t)
	_, _ = x.c.ScanPass(t.Context())
	if notices != 1 {
		t.Fatal(notices)
	}

	store.deny = false
	store.deleteErr = errors.New("transient")
	_ = x.c.Complete(t.Context(), x.d.ID)
	s, e := x.r.DepartureScan(t.Context(), x.d.ID)
	if e != nil || !s.PermissionAlerted {
		t.Fatal("transient error cleared durable permission episode", s, e)
	}
	store.deleteErr = nil
	store.deny = true
	_ = x.c.Complete(t.Context(), x.d.ID)
	if notices != 1 {
		t.Fatal("transient failure caused duplicate alert", notices)
	}
	store.deny = false
	store.indexDenied = true
	_ = x.c.Complete(t.Context(), x.d.ID)
	if notices != 2 {
		t.Fatal("index denial after successful delete not re-alerted", notices)
	}
	_ = x.c.Complete(t.Context(), x.d.ID)
	if notices != 2 {
		t.Fatal("same index denial re-alerted", notices)
	}
	store.indexDenied = false
	if e = x.c.Complete(t.Context(), x.d.ID); e != nil {
		t.Fatal(e)
	}

}

func TestDepartureRequestBudgetDuplicateCompleted(t *testing.T) {
	x := newScanRig(t, 0)
	bindScanIdentity(t, x, x.d.Box.Ref, x.d.Box.InstanceID)
	oldID := x.d.ID
	x.c.cfg.DeploymentBucket = "deployment"
	x.d.ID = departureID(x.c.cfg.DeploymentBucket, x.d.Box)
	db, e := sql.Open("sqlite", x.r.Path())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	raw, _ := json.Marshal(x.d)
	if _, e = db.Exec(`UPDATE ha_departures SET id=?,body=? WHERE id=?`, x.d.ID, raw, oldID); e != nil {
		t.Fatal(e)
	}
	x.c.evidence = map[string]bool{x.d.ID: true}
	q := x.start(t, "receipt")
	x.pass(t)
	x.pass(t)
	if q.deleted.Load() != 1 {
		t.Fatal("first completion did not acknowledge", q.deleted.Load())
	}
	reads := x.locks.reads
	if e = x.c.record(t.Context(), hadeparture.Message{Receipt: "receipt", Body: terminationHint(x.d.Box.InstanceID)}); e != nil {
		t.Fatal(e)
	}
	if q.deleted.Load() != 2 || x.locks.reads != reads || x.imports != 0 {
		t.Fatal("duplicate budget", q.deleted.Load(), x.locks.reads-reads, x.imports)
	}
}

func TestDepartureCanceledReadBackoff(t *testing.T) {
	x := newScanRig(t, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	x.c.cfg.NewReader = func(context.Context, string) (DepartureLockReader, error) { cancel(); return nil, context.Canceled }
	if _, e := x.c.ScanPass(ctx); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	d, e := x.r.Departure(t.Context(), x.d.ID)
	if e != nil || d.LastPage.IsZero() || d.LastError != "reader" || d.RetryCount != 1 {
		t.Fatal("canceled read lost durable retry", d, e)
	}
}

func TestDepartureSameRevisionRetrySkipsScan(t *testing.T) {
	x := newScanRig(t, 1)
	store := &completionStore{Store: x.store, raw: x.store, deleteErr: errors.New("transient")}
	x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return store, nil }
	x.pass(t)
	if _, e := x.c.ScanPass(t.Context()); e == nil {
		t.Fatal("delete failure swallowed")
	}
	d, e := x.r.Departure(t.Context(), x.d.ID)
	if e != nil {
		t.Fatal(e)
	}
	reads := x.locks.reads
	x.now = d.NextAttempt
	store.deleteErr = nil
	if _, e = x.c.ScanPass(t.Context()); e != nil {
		t.Fatal(e)
	}
	d, e = x.r.Departure(t.Context(), x.d.ID)
	if e != nil || d.Phase != "complete" || x.locks.reads != reads || store.deletes != 2 || x.imports != 1 {
		t.Fatal(d, e, x.locks.reads-reads, store.deletes, x.imports)
	}
}
