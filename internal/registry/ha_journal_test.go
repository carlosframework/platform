package registry

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hadeparture"
)

func TestTerminationJournalDurability(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprint(remote), func(t *testing.T) {
			var r *Registry
			var path string
			if remote {
				r, path = remoteTestRegistry(t)
			} else {
				r, path = adoptRegistry(t)
			}
			ctx := context.Background()
			now := time.Now().UTC()
			body := []byte(`{"hint":"pending"}`)
			if err := r.RecordTermination(ctx, "message", body, now); err != nil {
				t.Fatal(err)
			}
			if err := r.RecordTermination(ctx, "message", body, now); err != nil {
				t.Fatal(err)
			}
			rows, err := r.TerminationInbox(ctx, now, 32)
			if err != nil || len(rows) != 1 {
				t.Fatalf("inbox %v %v", rows, err)
			}
			d := HADeparture{Departure: hadeparture.Departure{ID: "departure", Box: hadeparture.Box{Ref: "box", InstanceID: "i-12345678"}, ObservedAt: now}, ProofKey: "proof", ProofDigest: "digest"}
			if err = r.EnrollDeparture(ctx, d, rows[0].Key); err != nil {
				t.Fatal(err)
			}
			// Duplicate enrollment must not reset durable retry/page state.
			if ok, err := r.RetryDeparture(ctx, d.ID, now, now.Add(time.Hour), "blocked_host", true); err != nil || !ok {
				t.Fatalf("page %v %v", ok, err)
			}
			if err = r.EnrollDeparture(ctx, d, ""); err != nil {
				t.Fatal(err)
			}
			r.Close()
			r, err = Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			rows, err = r.TerminationInbox(ctx, now.Add(time.Hour), 32)
			if err != nil || len(rows) != 0 {
				t.Fatalf("normalized %v %v", rows, err)
			}
			pending, err := r.PendingDepartures(ctx, now.Add(time.Hour), 32)
			if err != nil || len(pending) != 1 || pending[0].LastError != "blocked_host" || !pending[0].LastPage.Equal(now) {
				t.Fatalf("pending %+v %v", pending, err)
			}
			if ok, err := r.RetryDeparture(ctx, d.ID, now.Add(time.Minute), now, "blocked_host", true); err != nil || ok {
				t.Fatalf("page throttling %v %v", ok, err)
			}
		})
	}
}
func TestTerminationJournalBounds(t *testing.T) {
	r, _ := adoptRegistry(t)
	ctx := context.Background()
	now := time.Now()
	if err := r.RecordTermination(ctx, "large", make([]byte, hadeparture.MaxBodyBytes+1), now); err == nil {
		t.Fatal("oversize accepted")
	}
	for n := 0; n < hadeparture.MaxInboxRows; n++ {
		if err := r.RecordTermination(ctx, fmt.Sprint(n), []byte("x"), now); err != nil {
			t.Fatal(n, err)
		}
	}
	if err := r.RecordTermination(ctx, "overflow", []byte("x"), now); err == nil {
		t.Fatal("cap not enforced")
	}
	if err := r.RecordTermination(ctx, "0", []byte("x"), now); err != nil {
		t.Fatal("duplicate at cap", err)
	}
	rows, err := r.TerminationInbox(ctx, now, 32)
	if err != nil || len(rows) != 32 {
		t.Fatalf("bounded page %d %v", len(rows), err)
	}
	if err := r.RetryTermination(ctx, rows[0].Key, now.Add(time.Hour), "identity"); err != nil {
		t.Fatal(err)
	}
	next, _ := r.TerminationInbox(ctx, now, 32)
	if next[0].Key == rows[0].Key {
		t.Fatal("retry starves next message")
	}
}
func TestDepartureIdentityPersistence(t *testing.T) {
	r, path := adoptRegistry(t)
	ctx := context.Background()
	raw := []byte("verified exact bytes")
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	b := HABoxIdentity{Ref: "box", IID: "i-12345678", Account: "123456789012", Region: "eu-west-1", Digest: digest, Raw: raw}
	if err := r.SaveHAIdentity(ctx, b); err != nil {
		t.Fatal(err)
	}
	b.Ref = "poison"
	if err := r.SaveHAIdentity(ctx, b); err == nil {
		t.Fatal("iid alias accepted")
	}
	b.Ref = "box"
	b.IID = "i-87654321"
	if err := r.SaveHAIdentity(ctx, b); err == nil {
		t.Fatal("ref rebound")
	}
	r.Close()
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, ok, err := r.HAIdentity(ctx, "box", "")
	if err != nil || !ok || string(got.Raw) != string(raw) || got.Digest != digest {
		t.Fatalf("reopen %+v %v %v", got, ok, err)
	}
}

func TestDepartureAgeRetryBudget(t *testing.T) {
	r, _ := adoptRegistry(t)
	ctx := context.Background()
	raw := []byte("verified")
	b := HABoxIdentity{Ref: "box", IID: "i-12345678", Account: "111122223333", Region: "eu-west-1", Raw: raw, Digest: fmt.Sprintf("%x", sha256.Sum256(raw))}
	if err := r.SaveHAIdentity(ctx, b); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, wait := range []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 300 * time.Second, 300 * time.Second} {
		if ok, err := r.ClaimHAConfirmation(ctx, b.Ref, now); err != nil || !ok {
			t.Fatalf("due %v %v", ok, err)
		}
		if ok, err := r.ClaimHAConfirmation(ctx, b.Ref, now.Add(wait-time.Nanosecond)); err != nil || ok {
			t.Fatalf("early %v %v", ok, err)
		}
		now = now.Add(wait)
	}
}

func TestDepartureResumeRequiresFreshEvidence(t *testing.T) {
	r, _ := adoptRegistry(t)
	at := time.Now()
	d := HADeparture{Departure: hadeparture.Departure{ID: "departure", Box: hadeparture.Box{Ref: "box", InstanceID: "i-12345678"}, ObservedAt: at}, ProofKey: "proof", ProofDigest: "digest"}
	if err := r.EnrollDeparture(t.Context(), d, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.ReobserveDeparture(t.Context(), d.ID, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rows, err := r.PendingDepartures(t.Context(), at.Add(2*time.Hour), 32)
	if err != nil || len(rows) != 1 || !rows[0].ObservedAt.Equal(at.Add(time.Hour)) {
		t.Fatalf("resume %+v %v", rows, err)
	}
}

func TestTerminationPendingDurability(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprint(remote), func(t *testing.T) {
			var r *Registry
			var path string
			if remote {
				r, path = remoteTestRegistry(t)
			} else {
				r, path = adoptRegistry(t)
			}
			ctx := t.Context()
			at := time.Now().UTC()
			if err := r.RecordTermination(ctx, "old", []byte("old body"), at); err != nil {
				t.Fatal(err)
			}
			rows, err := r.TerminationInbox(ctx, at, 1)
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			h := HAPendingTermination{Account: "111122223333", Region: "eu-west-1", IID: "i-1123456789abcdef0", ReceivedAt: at}
			if err = r.ParkTermination(ctx, h, rows[0].Key); err != nil {
				t.Fatal(err)
			}
			if rows, err = r.TerminationInbox(ctx, at, 1); err != nil || len(rows) != 0 {
				t.Fatal(rows, err)
			}
			if page, e := r.RetryPendingTermination(ctx, h, at, "identity_unbound"); e != nil || !page {
				t.Fatal(page, e)
			}
			h.ReceivedAt = at.Add(time.Second)
			if err = r.ParkTermination(ctx, h, ""); err != nil {
				t.Fatal(err)
			}
			r.Close()
			r, err = Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			hints, err := r.PendingTerminations(ctx, at.Add(time.Minute), 32)
			if err != nil || len(hints) != 1 || hints[0].LastError != "identity_unbound" || !hints[0].LastPage.Equal(at) || !hints[0].ReceivedAt.Equal(h.ReceivedAt) {
				t.Fatal(hints, err)
			}
			if page, e := r.RetryPendingTermination(ctx, h, at.Add(time.Minute), "identity_unbound"); e != nil || page {
				t.Fatal("hourly page", page, e)
			}
			old := h
			old.ReceivedAt = at
			if err = r.RemovePendingTermination(ctx, old); err != nil {
				t.Fatal(err)
			}
			hints, err = r.PendingTerminations(ctx, at.Add(time.Hour), 32)
			if err != nil || len(hints) != 1 {
				t.Fatal("new event deleted by old walk", hints, err)
			}
			if page, e := r.RetryPendingTermination(ctx, h, at.Add(time.Hour), "identity_unbound"); e != nil || !page {
				t.Fatal("next hourly page", page, e)
			}
			if err = r.RemovePendingTermination(ctx, h); err != nil {
				t.Fatal(err)
			}
			hints, err = r.PendingTerminations(ctx, at.Add(2*time.Hour), 32)
			if err != nil || len(hints) != 0 {
				t.Fatal(hints, err)
			}
		})
	}
}

func TestDeparturePendingPagesGloballyBounded(t *testing.T) {
	r, path := adoptRegistry(t)
	at := time.Now()
	pages := 0
	for i := 0; i < 10; i++ {
		h := HAPendingTermination{Account: "111122223333", Region: "eu-west-1", IID: fmt.Sprintf("i-%017d", i), ReceivedAt: at}
		if err := r.ParkTermination(t.Context(), h, ""); err != nil {
			t.Fatal(err)
		}
		page, err := r.RetryPendingTermination(t.Context(), h, at, "identity_unbound")
		if err != nil {
			t.Fatal(err)
		}
		if page {
			pages++
		}
	}
	if pages != 1 {
		t.Fatalf("pages=%d, want 1", pages)
	}
	r.Close()
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h := HAPendingTermination{Account: "111122223333", Region: "eu-west-1", IID: "i-00000000000000000", ReceivedAt: at}
	if page, err := r.RetryPendingTermination(t.Context(), h, at.Add(time.Minute), "identity_unbound"); err != nil || page {
		t.Fatal(page, err)
	}
}

func TestDepartureScanPhasesAndReplay(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprint(remote), func(t *testing.T) {
			var r *Registry
			var path string
			if remote {
				r, path = remoteTestRegistry(t)
			} else {
				r, path = adoptRegistry(t)
			}
			d := HADeparture{Departure: hadeparture.Departure{ID: "dead", Box: hadeparture.Box{Ref: "dead", InstanceID: "i-dead"}, ObservedAt: time.Now()}, ProofKey: "proof", ProofDigest: "digest"}
			if err := r.EnrollDeparture(t.Context(), d, ""); err != nil {
				t.Fatal(err)
			}
			s := HADepartureScan{Generation: "full", Rescan: true, Hosts: map[string]HADepartureHostScan{"shop.example.com": {Lifetime: "life", Result: "adopted"}}}
			if err := r.SaveDepartureScan(t.Context(), d.ID, "complete", s); !errors.Is(err, ErrHAJournal) {
				t.Fatal("phase skip", err)
			}
			for _, phase := range []string{"scanning", "authority_complete", "edges_deleted_or_absent", "indexed", "complete"} {
				if err := r.SaveDepartureScan(t.Context(), d.ID, phase, s); err != nil {
					t.Fatal(phase, err)
				}
				if phase == "scanning" {
					if err := r.SaveDepartureScan(t.Context(), d.ID, phase, s); !errors.Is(err, ErrHAChanged) {
						t.Fatal("stale checkpoint", err)
					}
				}
				s.Version++
				r.Close()
				var err error
				r, err = Open(path)
				if err != nil {
					t.Fatal(err)
				}
				got, e := r.DepartureScan(t.Context(), d.ID)
				if e != nil || got.Version != s.Version || got.Hosts["shop.example.com"].Result != "adopted" {
					t.Fatal(got, e)
				}
				gotd, e := r.Departure(t.Context(), d.ID)
				if e != nil || gotd.Phase != phase {
					t.Fatal(gotd, e)
				}
			}
			r.Close()
		})
	}
}

func TestDepartureIdentitySummaryClaim(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprint(remote), func(t *testing.T) {
			var r *Registry
			var path string
			if remote {
				r, path = remoteTestRegistry(t)
			} else {
				r, path = adoptRegistry(t)
			}
			now := time.Now().UTC()
			h := HAPendingTermination{Account: "111122223333", Region: "eu-west-1", IID: "i-12345678", ReceivedAt: now}
			if err := r.ParkTermination(t.Context(), h, ""); err != nil {
				t.Fatal(err)
			}
			if page, err := r.ClaimHAIdentityPage(t.Context(), now); err != nil || !page {
				t.Fatalf("replacement page: %v %v", page, err)
			}
			if page, err := r.RetryPendingTermination(t.Context(), h, now, "identity_unbound"); err != nil || page {
				t.Fatalf("hint exceeded receiver limit: %v %v", page, err)
			}
			r.Close()
			var err error
			r, err = Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if page, err := r.ClaimHAIdentityPage(t.Context(), now.Add(time.Hour-time.Nanosecond)); err != nil || page {
				t.Fatalf("restart forgot page: %v %v", page, err)
			}
			if page, err := r.RetryPendingTermination(t.Context(), h, now.Add(time.Hour), "identity_unbound"); err != nil || !page {
				t.Fatalf("hourly hint page: %v %v", page, err)
			}
			if page, err := r.ClaimHAIdentityPage(t.Context(), now.Add(time.Hour)); err != nil || page {
				t.Fatalf("replacement exceeded receiver limit: %v %v", page, err)
			}
		})
	}
}

// The controller falls back to the hourly retry only on ErrHAJournal, the
// error an older server gives for an op it does not know (and that
// remoteErrors carries across the registry RPC).
func TestPendingTerminationOnceRefusalIsErrHAJournal(t *testing.T) {
	r, _ := adoptRegistry(t)
	h := HAPendingTermination{Account: "111122223333", Region: "eu-west-1", IID: "i-1123456789abcdef0", ReceivedAt: time.Now()}
	if _, err := r.haJournal(t.Context(), haJournalRequest{Op: "retry_hint_twice", Hint: h, At: time.Now(), Code: "x"}); !errors.Is(err, ErrHAJournal) {
		t.Fatal("unknown op", err)
	}
}

// Guard for the paged-marker invariant (hintLastError): after a page-once
// code is delivered and marked, no sequence of journal writes on the hint
// replaces the marker or claims that page again; only removal clears it.
// Every sequence of up to two writes from the full op set runs (the property
// is inductive: each op from each reachable marked state), each step
// an hour apart so every hourly window is open.
func TestPendingTerminationPagedMarkerSurvivesEveryOpSequence(t *testing.T) {
	const once = "evidence_no_observation"
	h := HAPendingTermination{Account: "111122223333", Region: "eu-west-1", IID: "i-1123456789abcdef0"}
	type op struct {
		name string
		run  func(r *Registry, at time.Time) (paged bool, err error)
	}
	retry := func(code string) op {
		return op{"retry:" + code, func(r *Registry, at time.Time) (bool, error) {
			_, err := r.RetryPendingTermination(t.Context(), h, at, code)
			return false, err
		}}
	}
	ops := []op{
		retry("evidence"), retry("identity_unbound"), retry(once),
		{"once", func(r *Registry, at time.Time) (bool, error) {
			return r.RetryPendingTerminationOnce(t.Context(), h, at, once)
		}},
		{"once:other", func(r *Registry, at time.Time) (bool, error) {
			return r.RetryPendingTerminationOnce(t.Context(), h, at, "evidence_other")
		}},
		{"mark", func(r *Registry, _ time.Time) (bool, error) {
			return false, r.MarkPendingTerminationPaged(t.Context(), h, once)
		}},
		{"mark:other", func(r *Registry, _ time.Time) (bool, error) {
			return false, r.MarkPendingTerminationPaged(t.Context(), h, "evidence_other")
		}},
		{"park", func(r *Registry, at time.Time) (bool, error) {
			p := h
			p.ReceivedAt = at
			return false, r.ParkTermination(t.Context(), p, "")
		}},
		{"remove:old", func(r *Registry, _ time.Time) (bool, error) {
			p := h
			p.ReceivedAt = time.Unix(1, 0)
			return false, r.RemovePendingTermination(t.Context(), p)
		}},
	}
	r, _ := adoptRegistry(t)
	start := time.Now().Add(-24 * time.Hour)
	var seq []int
	var walk func(depth int)
	sequences := 0
	walk = func(depth int) {
		if depth > 0 {
			sequences++
			if _, err := r.sql.Exec(`DELETE FROM ha_pending_terminations; DELETE FROM ha_identity_pages`); err != nil {
				t.Fatal(err)
			}
			p := h
			p.ReceivedAt = start
			if err := r.ParkTermination(t.Context(), p, ""); err != nil {
				t.Fatal(err)
			}
			if page, err := r.RetryPendingTerminationOnce(t.Context(), h, start, once); err != nil || !page {
				t.Fatal("setup claim", page, err)
			}
			if err := r.MarkPendingTerminationPaged(t.Context(), h, once); err != nil {
				t.Fatal(err)
			}
			at := start
			var names []string
			for _, i := range seq {
				at = at.Add(time.Hour + time.Minute)
				names = append(names, ops[i].name)
				paged, err := ops[i].run(r, at)
				if err != nil {
					t.Fatalf("%v: %v", names, err)
				}
				if paged {
					t.Fatalf("%v: delivered page claimed again", names)
				}
				hints, err := r.PendingTerminations(t.Context(), at.Add(24*time.Hour), 32)
				if err != nil || len(hints) != 1 || hints[0].LastError != pagedHintCode(once) {
					t.Fatalf("%v: marker lost: %+v %v", names, hints, err)
				}
			}
		}
		if depth == 2 {
			return
		}
		for i := range ops {
			seq = append(seq, i)
			walk(depth + 1)
			seq = seq[:len(seq)-1]
		}
	}
	walk(0)
	if sequences != 9+81 {
		t.Fatalf("sequences=%d", sequences)
	}
	// Removal is the one way out.
	if err := r.RemovePendingTermination(t.Context(), HAPendingTermination{Account: h.Account, Region: h.Region, IID: h.IID, ReceivedAt: time.Now().Add(48 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if hints, err := r.PendingTerminations(t.Context(), time.Now().Add(72*time.Hour), 32); err != nil || len(hints) != 0 {
		t.Fatal(hints, err)
	}
}
