package inferencebox

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/inference/store"
)

// fakeBucket is a Getter over a map; errs answers a key with an error.
type fakeBucket struct {
	objects map[string][]byte
	errs    map[string]error
	gets    []string
}

func (b *fakeBucket) Get(_ context.Context, key string) ([]byte, string, error) {
	b.gets = append(b.gets, key)
	if err := b.errs[key]; err != nil {
		return nil, "", err
	}
	body, ok := b.objects[key]
	if !ok {
		return nil, "", fmt.Errorf("get %s: %w", key, fs.ErrNotExist)
	}
	return body, "etag", nil
}

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

// evidenceNow is the capture time every evidence test uses.
var evidenceNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// signObject signs a small valid object naming gatewayBox, signed at
// signedAt for the full Lifetime, crediting account "shop" with creditA
// and creditB's ids.
func signObject(t *testing.T, priv ed25519.PrivateKey, gatewayBox string, signedAt time.Time) []byte {
	t.Helper()
	o := authority.Object{
		V: 1, Revision: 412, SignedAt: signedAt, ExpiresAt: signedAt.Add(authority.Lifetime),
		GatewayBox: gatewayBox,
		Accounts:   map[string]authority.AccountState{"shop": {Currency: "eur"}},
		Credits: []authority.Credit{
			{ID: creditA.ID, Account: "shop", Currency: "eur", Amount: creditA.Amount, At: creditA.At},
			{ID: creditB.ID, Account: "shop", Currency: "eur", Amount: creditB.Amount, At: creditB.At},
		},
	}
	wire, err := authority.Sign(priv, o)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return wire
}

func heartbeatBody(t *testing.T, box string, written time.Time, authErr string) []byte {
	t.Helper()
	b, err := json.Marshal(authority.Heartbeat{
		V: 1, Box: box, AuthorityRevision: 411, AuthorityError: authErr, WrittenAt: written,
		CreditsApplied: map[string][]string{"shop": {creditA.ID}},
		Balances:       map[string]authority.HeartbeatBalance{"shop": {Currency: "eur", Available: 5_000_000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// pendingStoreWithCredits is a confirmed store given creditA (and a
// refused usd credit), then set pending again, as a restored file reads.
func pendingStoreWithCredits(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	st := openStore(t, filepath.Join(t.TempDir(), "inference.db"))
	t.Cleanup(func() { st.Close() })
	if err := st.ConfirmRestore(ctx); err != nil {
		t.Fatal(err)
	}
	applyCredit(t, st, creditA)
	refusedCredit := store.CreditEntry{ID: "cccccccccccccccccccccccccccccccc", Account: "shop", Currency: "usd",
		Amount: 1_000_000, At: creditA.At}
	if _, refused, err := st.ApplyCredit(ctx, refusedCredit); err != nil || refused == "" {
		t.Fatalf("refused credit: refused %q, err %v", refused, err)
	}
	if err := st.SetRestorePending(ctx); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestEvidenceCapturesFacts(t *testing.T) {
	ctx := context.Background()
	pub, priv := newKey(t)
	st := pendingStoreWithCredits(t)
	b := &fakeBucket{objects: map[string][]byte{
		authority.Key:                     signObject(t, priv, "box-old", evidenceNow.Add(-time.Minute)),
		authority.HeartbeatKey("box-old"): heartbeatBody(t, "box-old", evidenceNow.Add(-2*time.Minute), ""),
	}}
	ev, err := CaptureEvidence(ctx, st, b, pub, "box-a1", ReasonRestored, evidenceNow)
	if err != nil {
		t.Fatalf("CaptureEvidence: %v", err)
	}
	facts, err := st.RestoreFacts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fp, err := fingerprint(facts)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case ev.Reason != ReasonRestored, ev.BoxLabel != "box-a1", !ev.CapturedAt.Equal(evidenceNow):
		t.Fatalf("reason %q, box %q, captured %v", ev.Reason, ev.BoxLabel, ev.CapturedAt)
	case ev.Fingerprint != fp || len(fp) != 16:
		t.Fatalf("fingerprint %q, want %q (16 hex)", ev.Fingerprint, fp)
	case ev.Object == nil || ev.ObjectErr != "" || ev.ObjectExpired:
		t.Fatalf("object %+v, err %q, expired %v", ev.Object, ev.ObjectErr, ev.ObjectExpired)
	case ev.Object.GatewayBox != "box-old" || ev.Object.Revision != 412:
		t.Fatalf("object %+v", ev.Object)
	case strings.Join(ev.Object.Credits["shop"], ",") != creditA.ID+","+creditB.ID:
		t.Fatalf("object credits %v", ev.Object.Credits)
	case strings.Join(ev.Restored.CreditsApplied["shop"], ",") != creditA.ID:
		t.Fatalf("restored credits %v", ev.Restored.CreditsApplied)
	case strings.Join(ev.Refused["shop"], ",") != "cccccccccccccccccccccccccccccccc":
		t.Fatalf("refused %v (F15)", ev.Refused)
	}
	old, mine := ev.Heartbeats["box-old"], ev.Heartbeats["box-a1"]
	if old.Body == nil || old.Body.Box != "box-old" || !old.Body.WrittenAt.Equal(evidenceNow.Add(-2*time.Minute)) {
		t.Fatalf("box-old heartbeat %+v", old)
	}
	if !mine.Missing || mine.Body != nil || mine.Err != "" {
		t.Fatalf("box-a1 heartbeat %+v, want missing", mine)
	}
	if len(ev.Heartbeats) != 2 {
		t.Fatalf("heartbeats %v", ev.Heartbeats)
	}

	// The evidence crosses the socket as JSON and comes back equal.
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var back Evidence
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if fp2, err := fingerprint(back.Restored); err != nil || fp2 != ev.Fingerprint {
		t.Fatalf("fingerprint after a JSON round trip %q (%v), want %q", fp2, err, ev.Fingerprint)
	}
}

func TestEvidenceShowsBadObject(t *testing.T) {
	ctx := context.Background()
	pub, priv := newKey(t)
	_, otherPriv := newKey(t)
	hbMine := heartbeatBody(t, "box-a1", evidenceNow.Add(-time.Minute), "restore_pending: awaiting confirm")
	hbOld := heartbeatBody(t, "box-old", evidenceNow.Add(-2*time.Hour), "")
	cases := []struct {
		name        string
		object      []byte
		objectErr   error
		wantObject  bool
		wantExpired bool
		wantErr     string
		wantBoxes   []string
	}{
		{name: "wrong key", object: signObject(t, otherPriv, "box-old", evidenceNow.Add(-time.Minute)),
			wantErr: "bad signature", wantBoxes: []string{"box-a1"}},
		{name: "not json", object: []byte("{"), wantErr: "unverifiable", wantBoxes: []string{"box-a1"}},
		{name: "absent", wantErr: "not exist", wantBoxes: []string{"box-a1"}},
		{name: "unreadable", objectErr: errors.New("bucket says no"), wantErr: "bucket says no",
			wantBoxes: []string{"box-a1"}},
		// F8: an expired object is still shown, with when it expired.
		{name: "expired", object: signObject(t, priv, "box-old", evidenceNow.Add(-2*time.Hour)),
			wantObject: true, wantExpired: true, wantErr: "expired", wantBoxes: []string{"box-old", "box-a1"}},
		{name: "names this box", object: signObject(t, priv, "box-a1", evidenceNow.Add(-time.Minute)),
			wantObject: true, wantBoxes: []string{"box-a1"}},
		{name: "names no box", object: signObject(t, priv, "", evidenceNow.Add(-time.Minute)),
			wantObject: true, wantBoxes: []string{"box-a1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := pendingStoreWithCredits(t)
			b := &fakeBucket{
				objects: map[string][]byte{
					authority.HeartbeatKey("box-a1"):  hbMine,
					authority.HeartbeatKey("box-old"): hbOld,
				},
				errs: map[string]error{},
			}
			if tc.object != nil {
				b.objects[authority.Key] = tc.object
			}
			if tc.objectErr != nil {
				b.errs[authority.Key] = tc.objectErr
			}
			ev, err := CaptureEvidence(ctx, st, b, pub, "box-a1", ReasonChanged, evidenceNow)
			if err != nil {
				t.Fatalf("CaptureEvidence: %v (a bad object is never fatal)", err)
			}
			if (ev.Object != nil) != tc.wantObject || ev.ObjectExpired != tc.wantExpired {
				t.Fatalf("object %+v, expired %v", ev.Object, ev.ObjectExpired)
			}
			if tc.wantErr == "" && ev.ObjectErr != "" || !strings.Contains(ev.ObjectErr, tc.wantErr) {
				t.Fatalf("ObjectErr %q, want it to contain %q", ev.ObjectErr, tc.wantErr)
			}
			if len(ev.Heartbeats) != len(tc.wantBoxes) {
				t.Fatalf("heartbeats %v, want %v", ev.Heartbeats, tc.wantBoxes)
			}
			for _, box := range tc.wantBoxes {
				hb := ev.Heartbeats[box]
				if hb.Body == nil || hb.Body.Box != box {
					t.Fatalf("heartbeat %s not read: %+v", box, hb)
				}
			}
			// F9: the pending gateway's own heartbeat keeps its
			// authority_error and written_at for the printout.
			mine := ev.Heartbeats["box-a1"].Body
			if !strings.Contains(mine.AuthorityError, "restore_pending") || !mine.WrittenAt.Equal(evidenceNow.Add(-time.Minute)) {
				t.Fatalf("box-a1 heartbeat lost its authority_error or written_at: %+v", mine)
			}
		})
	}
}

func TestEvidenceHeartbeatUnreadable(t *testing.T) {
	ctx := context.Background()
	pub, _ := newKey(t)
	st := pendingStoreWithCredits(t)
	b := &fakeBucket{
		objects: map[string][]byte{},
		errs:    map[string]error{authority.HeartbeatKey("box-a1"): errors.New("timeout")},
	}
	ev, err := CaptureEvidence(ctx, st, b, pub, "box-a1", ReasonNew, evidenceNow)
	if err != nil {
		t.Fatal(err)
	}
	if hb := ev.Heartbeats["box-a1"]; hb.Body != nil || hb.Missing || !strings.Contains(hb.Err, "timeout") {
		t.Fatalf("heartbeat %+v, want the read error", hb)
	}
	// A body naming another box is refused by DecodeHeartbeat.
	b = &fakeBucket{objects: map[string][]byte{
		authority.HeartbeatKey("box-a1"): heartbeatBody(t, "box-zz", evidenceNow, ""),
	}}
	ev, err = CaptureEvidence(ctx, st, b, pub, "box-a1", ReasonNew, evidenceNow)
	if err != nil {
		t.Fatal(err)
	}
	if hb := ev.Heartbeats["box-a1"]; hb.Body != nil || hb.Err == "" {
		t.Fatalf("heartbeat %+v, want a decode error", hb)
	}
}

func TestEvidenceRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	pub, _ := newKey(t)
	st := pendingStoreWithCredits(t)
	b := &fakeBucket{}
	for _, box := range []string{"", "..", "a/b", "-x", strings.Repeat("a", 129)} {
		if _, err := CaptureEvidence(ctx, st, b, pub, box, ReasonNew, evidenceNow); err == nil {
			t.Errorf("box %q accepted", box)
		}
	}
	if _, err := CaptureEvidence(ctx, st, b, pub, "box-a1", "file changed", evidenceNow); err == nil {
		t.Error("a reason that is not approved copy was accepted")
	}
	if len(b.gets) != 0 {
		t.Errorf("a refused capture read the bucket: %v", b.gets)
	}
}

func TestEvidenceFingerprintStable(t *testing.T) {
	base := func() store.RestoreFacts {
		return store.RestoreFacts{
			LastSettlementAt: time.Date(2026, 11, 30, 14, 2, 11, 0, time.UTC),
			Balances: map[string]store.Balance{
				"shop": {Currency: "eur", Available: 41_250_000},
				"cafe": {Currency: "usd", Available: 0},
			},
			CreditsApplied: map[string][]string{"shop": {creditA.ID, creditB.ID}, "cafe": {"dddddddddddddddddddddddddddddddd"}},
			SeenRevision:   412,
		}
	}
	fp := func(f store.RestoreFacts) string {
		t.Helper()
		s, err := fingerprint(f)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	want := fp(base())
	if len(want) != 16 || strings.Trim(want, "0123456789abcdef") != "" {
		t.Fatalf("fingerprint %q is not 16 lower-case hex", want)
	}
	if got := fp(base()); got != want {
		t.Fatalf("same facts: %q then %q", want, got)
	}
	// The same instant in another zone, and lists in another order, are
	// the same facts.
	same := base()
	same.LastSettlementAt = same.LastSettlementAt.In(time.FixedZone("x", 3600))
	same.CreditsApplied["shop"] = []string{creditB.ID, creditA.ID}
	if got := fp(same); got != want {
		t.Fatalf("same facts, other zone and order: %q, want %q", got, want)
	}
	for name, change := range map[string]func(*store.RestoreFacts){
		"one credit id more": func(f *store.RestoreFacts) {
			f.CreditsApplied["shop"] = append(f.CreditsApplied["shop"], "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee")
		},
		"a credit moved account": func(f *store.RestoreFacts) {
			f.CreditsApplied["cafe"] = append(f.CreditsApplied["cafe"], creditB.ID)
			f.CreditsApplied["shop"] = []string{creditA.ID}
		},
		"a balance": func(f *store.RestoreFacts) {
			f.Balances["shop"] = store.Balance{Currency: "eur", Available: 41_250_001}
		},
		"a currency":        func(f *store.RestoreFacts) { f.Balances["cafe"] = store.Balance{Currency: "gbp"} },
		"the revision":      func(f *store.RestoreFacts) { f.SeenRevision = 413 },
		"no settlement":     func(f *store.RestoreFacts) { f.LastSettlementAt = time.Time{} },
		"a settlement time": func(f *store.RestoreFacts) { f.LastSettlementAt = f.LastSettlementAt.Add(time.Nanosecond) },
	} {
		f := base()
		change(&f)
		if got := fp(f); got == want {
			t.Errorf("%s: fingerprint unchanged", name)
		}
	}
}
