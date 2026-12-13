package hostfiles

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/secretseal"
)

func newKEMKey(t *testing.T) *secretseal.PrivateKey {
	t.Helper()
	k, err := secretseal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// plantSealed stages body as item's object and marks the entry sealed with
// marker and the MAC of plain under s, then commits: a manifest as a box
// that seals CSB3 (slice 1b) would leave it, or one whose marker lies.
func plantSealed(t *testing.T, st release.Store, item, marker string, body, plain []byte, s *ItemSealer) Manifest {
	t.Helper()
	ctx := context.Background()
	p := open(t, st)
	if err := p.StagePlatform(ctx, item, body); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	e := p.man.Platform[item]
	e.Sealed, e.PlainMAC = marker, s.MAC(item, plain)
	p.man.Platform[item] = e
	p.mu.Unlock()
	commit(t, p)
	return loadM(t, st)
}

func csb3Body(t *testing.T, kem *secretseal.PrivateKey, b appconfig.Binding, plain []byte) []byte {
	t.Helper()
	env, err := secretseal.Seal(kem.PublicKey(), secretseal.Binding{Account: b.Account, App: b.App}, plain)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(env)
}

// A "v3" item whose object is a CSB3 envelope opens with both keys. With
// the P-256 key alone it is a SealedOpenError that says the KEM key is
// missing, so the caller treats it as a key conflict, not a failed read.
func TestReadSealedOpensCSB3(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	p256, kem := newKey(t), newKEMKey(t)
	both, err := NewItemSealer(appconfigtest.Keys(t, p256, kem), shopBinding, sealHost)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("CARLOS_ADMIN_TOKEN=pq-1\n")
	m := plantSealed(t, st, SealedEnvItem, "v3", csb3Body(t, kem, shopBinding, plain), plain, both)

	got, err := ReadSealed(ctx, st, pfx, m, SealedEnvItem, nil, both)
	if err != nil || string(got) != string(plain) {
		t.Fatalf("ReadSealed with both keys = %q, %v; want %q", got, err, plain)
	}

	p256Only := newSealer(t, p256, shopBinding, sealHost)
	got, err = ReadSealed(ctx, st, pfx, m, SealedEnvItem, nil, p256Only)
	var oe *SealedOpenError
	if got != nil || !errors.As(err, &oe) || !errors.Is(err, appconfig.ErrNoKEMKey) {
		t.Fatalf("ReadSealed with the P-256 key alone = %q, %v; want a *SealedOpenError wrapping ErrNoKEMKey", got, err)
	}
}

// The marker and the envelope must agree: v2 holds CSB2 and v3 holds
// CSB3. Anything else is refused before any open, and a v1 envelope is
// refused under either marker.
func TestReadSealedMarkerMustMatchEnvelope(t *testing.T) {
	ctx := context.Background()
	p256, kem := newKey(t), newKEMKey(t)
	s, err := NewItemSealer(appconfigtest.Keys(t, p256, kem), shopBinding, sealHost)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("SECRET=1\n")
	csb2, err := appconfig.SealBound(p256.PublicKey(), shopBinding, plain)
	if err != nil {
		t.Fatal(err)
	}
	v1, err := appconfig.SealUnbound(p256.PublicKey(), plain)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		marker string
		body   []byte
	}{
		"v2 marker, CSB3 body": {"v2", csb3Body(t, kem, shopBinding, plain)},
		"v3 marker, CSB2 body": {"v3", []byte(csb2)},
		"v3 marker, v1 body":   {"v3", []byte(v1)},
		"v2 marker, v1 body":   {"v2", []byte(v1)},
	} {
		st := release.NewDirStore(t.TempDir())
		m := plantSealed(t, st, SealedEnvItem, c.marker, c.body, plain, s)
		if got, err := ReadSealed(ctx, st, pfx, m, SealedEnvItem, nil, s); err == nil || got != nil {
			t.Errorf("%s: ReadSealed = %q, %v; want a refusal and nothing returned", name, got, err)
		}
	}
}

// What StageSealed writes, v2 and CSB2, reads back as it always has, with
// the P-256 key alone and with both keys.
func TestReadSealedStillOpensCSB2(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	p256 := newKey(t)
	s := newSealer(t, p256, shopBinding, sealHost)
	p := open(t, st)
	stageSealed(t, p, envRel(t), "A=1\n", s)
	commit(t, p)
	m := loadM(t, st)
	e := m.Platform[SealedEnvItem]
	body, _, err := st.Get(ctx, e.Object)
	if err != nil {
		t.Fatal(err)
	}
	if e.Sealed != "v2" || appconfig.EnvelopeVersionOf(string(body)) != appconfig.EnvelopeCSB2 {
		t.Fatalf("StageSealed wrote marker %q and a %v envelope; want v2 and CSB2 (nothing writes CSB3 in this slice)", e.Sealed, appconfig.EnvelopeVersionOf(string(body)))
	}
	for name, r := range map[string]*ItemSealer{
		"P-256 alone": s,
		"both keys":   mustSealer(t, appconfigtest.Keys(t, p256, newKEMKey(t))),
	} {
		if got, err := ReadSealed(ctx, st, pfx, m, SealedEnvItem, nil, r); err != nil || string(got) != "A=1\n" {
			t.Errorf("%s: ReadSealed = %q, %v; want %q", name, got, err, "A=1\n")
		}
	}
}

func mustSealer(t *testing.T, k appconfig.Keys) *ItemSealer {
	t.Helper()
	s, err := NewItemSealer(k, shopBinding, sealHost)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A v3 entry with the right MAC is acknowledged, and StageSealed of the
// same plaintext leaves it alone: an R box never rewrites an unchanged
// CSB3 item back to CSB2.
func TestSealedAcknowledgedAcceptsV3(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	p256, kem := newKey(t), newKEMKey(t)
	s := newSealer(t, p256, shopBinding, sealHost)
	plain := []byte("A=1\n")
	m := plantSealed(t, st, SealedEnvItem, "v3", csb3Body(t, kem, shopBinding, plain), plain, s)
	before := m.Platform[SealedEnvItem]
	if !SealedAcknowledged(m, SealedEnvItem, plain, s) {
		t.Fatal("a v3 entry with the right MAC is not acknowledged")
	}
	if SealedAcknowledged(m, SealedEnvItem, []byte("A=2\n"), s) {
		t.Fatal("a v3 entry is acknowledged for other bytes")
	}
	p := open(t, st)
	stageSealed(t, p, envRel(t), string(plain), s)
	commit(t, p)
	after := loadM(t, st).Platform[SealedEnvItem]
	if after.Object != before.Object || after.Sealed != "v3" || after.SHA256 != before.SHA256 {
		t.Fatalf("StageSealed rewrote an unchanged v3 item: %+v, was %+v", after, before)
	}
}

// The item sealer needs the P-256 key: it keys the MAC and seals CSB2.
// KEM-only keys, or none, are refused, not a panic.
func TestNewItemSealerNeedsP256(t *testing.T) {
	for name, k := range map[string]appconfig.Keys{
		"KEM only": appconfigtest.Keys(t, nil, newKEMKey(t)),
		"no keys":  {},
	} {
		if s, err := NewItemSealer(k, shopBinding, sealHost); err == nil || s != nil {
			t.Errorf("%s: NewItemSealer = %v, %v; want a refusal", name, s, err)
		}
	}
}
