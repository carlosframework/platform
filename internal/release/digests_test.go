package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestManifestDigestIsTheStoredBytes(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	shipRelease(t, s, "bab", "km", "v1", adoptPlatform, []byte("bin one"))
	raw, _, err := s.Get(ctx, ManifestKey("bab", "km", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	m, got, err := GetManifestRaw(ctx, s, "bab", "km", "v1")
	if err != nil || m.Version != "v1" || !bytes.Equal(got, raw) {
		t.Fatalf("GetManifestRaw = %+v, %q, %v; want the stored bytes", m, got, err)
	}
	if d := ManifestDigest(raw); d != etagOf(raw) || !validDigest(d) {
		t.Fatalf("ManifestDigest = %q, want the hex sha256 of the stored bytes", d)
	}
}

func TestCheckManifestDigest(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	shipRelease(t, s, "bab", "km", "v1", adoptPlatform, []byte("bin one"))
	raw, _, _ := s.Get(ctx, ManifestKey("bab", "km", "v1"))
	want := ManifestDigest(raw)

	if m, _, err := CheckManifestDigest(ctx, s, "bab", "km", "v1", want); err != nil || m == nil {
		t.Fatalf("matching digest: %v", err)
	}
	if _, _, err := CheckManifestDigest(ctx, s, "bab", "km", "v1", ""); err != nil {
		t.Fatalf("no digest asked for: %v", err)
	}
	other := ManifestDigest([]byte("some other manifest"))
	if _, _, err := CheckManifestDigest(ctx, s, "bab", "km", "v1", other); !errors.Is(err, ErrManifestDigest) {
		t.Fatalf("mismatched digest: %v, want ErrManifestDigest", err)
	}
}

func TestValidDigest(t *testing.T) {
	for d, ok := range map[string]bool{
		ManifestDigest([]byte("x")): true,
		"":                          false,
		"ABCDEF" + ManifestDigest([]byte("x"))[6:]: false, // upper case is not canonical
		ManifestDigest([]byte("x"))[:63]:           false,
	} {
		if validDigest(d) != ok {
			t.Errorf("validDigest(%q) = %v, want %v", d, !ok, ok)
		}
	}
}

// failingGetStore fails every Get of one key, as a transient bucket error
// would, while listing still names it.
type failingGetStore struct {
	Store
	key string
}

var errTransient = errors.New("transient read failure")

func (f failingGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.key {
		return nil, "", errTransient
	}
	return f.Store.Get(ctx, key)
}

// Astra r1 #4: a channel whose pointer cannot be read is not skipped. It
// comes back with Err set, so no consumer can count it as carrying digests.
func TestDigestReportMarksAChannelItCannotRead(t *testing.T) {
	base := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	shipRelease(t, base, "bab", "km", "v1", adoptPlatform, []byte("one"))
	if err := Promote(ctx, base, priv, "bab", "km", "beta", "v1"); err != nil { // no digests
		t.Fatal(err)
	}
	markerOn(t, base, priv, "bab")
	if err := Promote(ctx, base, priv, "bab", "km", "canary/x", "v1"); err != nil { // digests
		t.Fatal(err)
	}
	s := failingGetStore{Store: base, key: ChannelKey("bab", "km", "beta")}
	rows, _, err := DigestReport(ctx, s, pub, "bab", "km")
	if err != nil || len(rows) != 2 {
		t.Fatalf("report = %+v, %v; want both channels", rows, err)
	}
	got := map[string]ChannelDigestState{}
	for _, r := range rows {
		got[r.Channel] = r
	}
	if b := got["beta"]; b.Err == "" || !strings.Contains(b.Err, errTransient.Error()) || b.HeadDigest {
		t.Fatalf("beta = %+v; want its read error, never a digest state", b)
	}
	if c := got["canary/x"]; c.Err != "" || !c.HeadDigest {
		t.Fatalf("canary/x = %+v; want it read as carrying digests", c)
	}
}

// The account binding's rollout listing (fix round 1, Astra P1-6, Fable
// P2-3/P2-4): with the digest marker OFF, DigestReport names every head a
// fresh or replaced box would refuse. An account-less pointer is a line to
// repair, filled in from the pointer, not an unreadable one; a digestless
// head whose promotion record is gone is a line too; a recorded head is not.
func TestDigestReportListsHeadsAFreshBoxWouldRefuse(t *testing.T) {
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	priv, pub := testKeys(t)
	for _, v := range []string{"v1", "v2", "v3"} {
		shipRelease(t, s, "bab", "km", v, adoptPlatform, []byte(v))
	}
	for ch, v := range map[string]string{"canary": "v1", "beta": "v2", "stable": "v3"} {
		if err := Promote(ctx, s, priv, "bab", "km", ch, v); err != nil {
			t.Fatal(err)
		}
	}
	// beta's head loses its record: promoted before records existed.
	if err := s.Delete(ctx, PromotionRecordKey("bab", "km", "v2")); err != nil {
		t.Fatal(err)
	}
	// canary is re-signed the pre-binding way: no account.
	legacy := ChannelPointer{Schema: 1, App: "km", Channel: "canary", Version: "v1", PromotedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
	payload, _ := json.MarshalIndent(legacy, "", "  ")
	b64 := base64.StdEncoding.EncodeToString(payload)
	wire, _ := json.MarshalIndent(signedWrapper{Payload: b64, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64)))}, "", "  ")
	_, etag, _ := s.Get(ctx, ChannelKey("bab", "km", "canary"))
	if _, err := s.Put(ctx, ChannelKey("bab", "km", "canary"), wire, etag); err != nil {
		t.Fatal(err)
	}
	if m, _ := ReadDigestMarker(ctx, s, pub, "bab"); m != nil {
		t.Fatal("setup: the marker is on")
	}
	rows, _, err := DigestReport(ctx, s, pub, "bab", "km")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ChannelDigestState{}
	for _, r := range rows {
		got[r.Channel] = r
	}
	if c := got["canary"]; c.Err != "" || !c.Unbound || c.Version != "v1" || !c.NeedsRepair() {
		t.Errorf("account-less canary = %+v, want an unbound line naming v1", c)
	}
	if b := got["beta"]; b.Err != "" || !b.NoRecord || b.Unbound || !b.NeedsRepair() {
		t.Errorf("record-less beta = %+v, want a no-record line", b)
	}
	if st := got["stable"]; st.NeedsRepair() || st.Err != "" || st.RecordErr != "" {
		t.Errorf("recorded stable = %+v, want nothing to repair", st)
	}
}
