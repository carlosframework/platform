package boxid

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// signer stands in for AWS: one key and certificate per test.
type signer struct {
	key  *rsa.PrivateKey
	cert *x509.Certificate
}

func newSigner(t *testing.T) signer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return signer{key, cert}
}

func (s signer) record(t *testing.T, box, account, region, instance string) (Record, []byte) {
	t.Helper()
	doc, _ := json.Marshal(map[string]string{"accountId": account, "region": region, "instanceId": instance})
	sum := sha256.Sum256(doc)
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{V: 1, Box: box, IdentityDocument: base64.StdEncoding.EncodeToString(doc),
		IdentitySignature: base64.StdEncoding.EncodeToString(sig), WrittenAt: "2026-10-05T00:00:00Z"}
	raw, _ := json.Marshal(rec)
	return rec, raw
}

func (s signer) verifier() Verifier {
	return Verifier{Account: "111122223333", Certs: map[string]*x509.Certificate{"eu-west-1": s.cert}}
}

func TestAutoScalingBoxVerifiesWhenIDIsItsInstance(t *testing.T) {
	s := newSigner(t)
	rec, raw := s.record(t, "i-0abc", "111122223333", "eu-west-1", "i-0abc")
	id, err := s.verifier().Verify(rec, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if id.InstanceID != "i-0abc" || id.Region != "eu-west-1" || id.AccountID != "111122223333" {
		t.Fatalf("identity = %+v", id)
	}
}

// Review Focus 5: a valid document for instance A under box id B.
func TestRecordUnderAnotherInstancesIDIsRefused(t *testing.T) {
	s := newSigner(t)
	rec, raw := s.record(t, "i-0other", "111122223333", "eu-west-1", "i-0abc")
	if _, err := s.verifier().Verify(rec, raw, nil); !errors.Is(err, ErrUnverified) {
		t.Fatalf("err = %v, want ErrUnverified", err)
	}
}

func TestRefusals(t *testing.T) {
	s, other := newSigner(t), newSigner(t)
	cases := map[string]func() (Record, []byte, Verifier){
		"wrong account": func() (Record, []byte, Verifier) {
			r, raw := s.record(t, "i-0abc", "999999999999", "eu-west-1", "i-0abc")
			return r, raw, s.verifier()
		},
		"region with no certificate": func() (Record, []byte, Verifier) {
			r, raw := s.record(t, "i-0abc", "111122223333", "ap-south-1", "i-0abc")
			return r, raw, s.verifier()
		},
		"signed by someone else": func() (Record, []byte, Verifier) {
			r, raw := other.record(t, "i-0abc", "111122223333", "eu-west-1", "i-0abc")
			return r, raw, s.verifier()
		},
		"document altered after signing": func() (Record, []byte, Verifier) {
			r, _ := s.record(t, "i-0abc", "111122223333", "eu-west-1", "i-0abc")
			doc, _ := json.Marshal(map[string]string{"accountId": "111122223333", "region": "eu-west-1", "instanceId": "i-0zzz"})
			r.IdentityDocument, r.Box = base64.StdEncoding.EncodeToString(doc), "i-0zzz"
			raw, _ := json.Marshal(r)
			return r, raw, s.verifier()
		},
		"empty box": func() (Record, []byte, Verifier) {
			r, raw := s.record(t, "", "111122223333", "eu-west-1", "i-0abc")
			return r, raw, s.verifier()
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			r, raw, v := mk()
			if _, err := v.Verify(r, raw, nil); !errors.Is(err, ErrUnverified) {
				t.Fatalf("err = %v, want ErrUnverified", err)
			}
		})
	}
}

func TestLegacyLabelNeedsABindNamingThisExactRecord(t *testing.T) {
	s := newSigner(t)
	rec, raw := s.record(t, "annie-welding", "111122223333", "eu-west-1", "i-0abc")
	if _, err := s.verifier().Verify(rec, raw, nil); !errors.Is(err, ErrUnverified) {
		t.Fatalf("no bind: err = %v, want ErrUnverified", err)
	}
	sum := sha256.Sum256(raw)
	good := &Bind{RecordSHA256: hex.EncodeToString(sum[:]), InstanceID: "i-0abc", TofuInstanceID: "i-0abc", Operator: "paul", At: "2026-10-05T00:00:00Z"}
	if _, err := s.verifier().Verify(rec, raw, good); err != nil {
		t.Fatalf("good bind: %v", err)
	}
	for name, b := range map[string]Bind{
		"another record's hash":  {RecordSHA256: "00", InstanceID: "i-0abc", TofuInstanceID: "i-0abc", Operator: "paul"},
		"tofu names another box": {RecordSHA256: good.RecordSHA256, InstanceID: "i-0abc", TofuInstanceID: "i-0zzz", Operator: "paul"},
		"bind names another box": {RecordSHA256: good.RecordSHA256, InstanceID: "i-0zzz", TofuInstanceID: "i-0zzz", Operator: "paul"},
		"no operator":            {RecordSHA256: good.RecordSHA256, InstanceID: "i-0abc", TofuInstanceID: "i-0abc"},
	} {
		b := b
		t.Run(name, func(t *testing.T) {
			if _, err := s.verifier().Verify(rec, raw, &b); !errors.Is(err, ErrUnverified) {
				t.Fatalf("err = %v, want ErrUnverified", err)
			}
		})
	}
}

func TestPublishIsCreateOnlyAndIdempotent(t *testing.T) {
	ctx, st, s := context.Background(), release.NewDirStore(t.TempDir()), newSigner(t)
	rec, _ := s.record(t, "i-0abc", "111122223333", "eu-west-1", "i-0abc")
	if err := Publish(ctx, st, rec); err != nil {
		t.Fatal(err)
	}
	if err := Publish(ctx, st, rec); err != nil {
		t.Fatalf("republishing the same record: %v", err)
	}
	other, _ := s.record(t, "i-0abc", "111122223333", "eu-west-1", "i-0abc")
	other.WrittenAt = "2027-01-01T00:00:00Z"
	if err := Publish(ctx, st, other); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("a different record for the same box: err = %v, want ErrCASConflict", err)
	}
	got, raw, bind, err := Load(ctx, st, "i-0abc")
	if err != nil || got.WrittenAt != rec.WrittenAt || len(raw) == 0 || bind != nil {
		t.Fatalf("Load = %+v, %d bytes, bind %v, err %v", got, len(raw), bind, err)
	}
}

func TestLoadReadsABindWhenThereIsOne(t *testing.T) {
	ctx, st, s := context.Background(), release.NewDirStore(t.TempDir()), newSigner(t)
	rec, _ := s.record(t, "annie-welding", "111122223333", "eu-west-1", "i-0abc")
	if err := Publish(ctx, st, rec); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(Bind{RecordSHA256: "aa", InstanceID: "i-0abc", TofuInstanceID: "i-0abc", Operator: "paul"})
	if _, err := st.Put(ctx, BindKey("annie-welding"), body, ""); err != nil {
		t.Fatal(err)
	}
	_, _, bind, err := Load(ctx, st, "annie-welding")
	if err != nil || bind == nil || bind.Operator != "paul" {
		t.Fatalf("bind = %+v, err %v", bind, err)
	}
}

// Review Focus 5, the storage half: box A's own record, unchanged and
// validly signed, stored under box B's key must not load as B.
func TestLoadRefusesAnotherBoxesRecordUnderThisKey(t *testing.T) {
	ctx, st, s := context.Background(), release.NewDirStore(t.TempDir()), newSigner(t)
	_, raw := s.record(t, "i-0aaa", "111122223333", "eu-west-1", "i-0aaa")
	if _, err := st.Put(ctx, Key("i-0bbb"), raw, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := Load(ctx, st, "i-0bbb"); !errors.Is(err, ErrUnverified) {
		t.Fatalf("err = %v, want ErrUnverified", err)
	}
}

func TestEmbeddedCertsCoverTheFlagshipRegions(t *testing.T) {
	certs, err := EmbeddedCerts()
	if err != nil {
		t.Fatal(err)
	}
	for _, region := range []string{"eu-west-1", "eu-west-2", "us-east-1", "ap-southeast-2"} {
		c := certs[region]
		if c == nil {
			t.Errorf("no certificate for %s", region)
			continue
		}
		if c.PublicKeyAlgorithm != x509.RSA {
			t.Errorf("%s: %v key; the base64-signature certificate is RSA (the PKCS7 one is DSA: wrong tab)", region, c.PublicKeyAlgorithm)
		}
	}
}
