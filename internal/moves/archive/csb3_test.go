package archive

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/secretseal"
)

// csb3Archive builds the files fixture and seals it with a data key
// wrapped by wrap, as a CSB3 archive writer (slice 1b) will, through seal.
func csb3Archive(t *testing.T, wrap func(dataKey []byte) (string, error)) (tarz, sealed []byte, m Manifest) {
	t.Helper()
	dir, env := filesFixture(t)
	var tz bytes.Buffer
	plain, entries, n, err := Build(dir, env, &tz)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	key, sealedSHA, err := seal(bytes.NewReader(tz.Bytes()), wrap, &out)
	if err != nil {
		t.Fatal(err)
	}
	return tz.Bytes(), out.Bytes(), Manifest{V: ManifestVersion, Op: "mv_x", Incarnation: "i", Plain: plain,
		Sealed: sealedSHA, Bytes: n, Entries: entries, SealedDataKey: key, Chunk: ChunkSize}
}

// A CSB3 data key opens with both keys: Verify passes and Open round-trips
// the archive. With the P-256 key alone it is ErrSealed.
func TestOpenCSB3DataKey(t *testing.T) {
	p256, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kem, err := secretseal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	b := appconfig.Binding{Account: "bab", App: "app"}
	tarz, sealed, m := csb3Archive(t, func(dataKey []byte) (string, error) {
		return secretseal.Seal(kem.PublicKey(), secretseal.Binding{Account: b.Account, App: b.App}, dataKey)
	})
	if v := appconfig.EnvelopeVersionOf(m.SealedDataKey); v != appconfig.EnvelopeCSB3 {
		t.Fatalf("the fixture's data key is %v, want CSB3", v)
	}
	both := appconfigtest.Keys(t, p256, kem)
	if err := Verify(bytes.NewReader(sealed), m, both, b); err != nil {
		t.Fatalf("Verify with both keys: %v", err)
	}
	var opened bytes.Buffer
	if err := Open(bytes.NewReader(sealed), m.SealedDataKey, both, b, &opened); err != nil {
		t.Fatalf("Open with both keys: %v", err)
	}
	if !bytes.Equal(opened.Bytes(), tarz) {
		t.Fatal("Open of a CSB3 archive does not round-trip")
	}
	p256Only := appconfigtest.Keys(t, p256, nil)
	if err := Open(bytes.NewReader(sealed), m.SealedDataKey, p256Only, b, &bytes.Buffer{}); !errors.Is(err, ErrSealed) {
		t.Fatalf("Open with the P-256 key alone: %v, want ErrSealed", err)
	}
	if err := Verify(bytes.NewReader(sealed), m, p256Only, b); !errors.Is(err, ErrSealed) {
		t.Fatalf("Verify with the P-256 key alone: %v, want ErrSealed", err)
	}
}

// A data key wrapped unbound (v1) is still refused, whatever keys are held.
func TestOpenStillRefusesV1DataKey(t *testing.T) {
	p256, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kem, err := secretseal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	b := appconfig.Binding{Account: "bab", App: "app"}
	_, sealed, m := csb3Archive(t, func(dataKey []byte) (string, error) {
		return appconfig.SealUnbound(p256.PublicKey(), dataKey)
	})
	if err := Open(bytes.NewReader(sealed), m.SealedDataKey, appconfigtest.Keys(t, p256, kem), b, &bytes.Buffer{}); !errors.Is(err, ErrSealed) {
		t.Fatalf("Open of a v1 data key: %v, want ErrSealed", err)
	}
}
