package appconfig

import (
	"encoding/base64"
	"errors"
	"testing"
)

func TestSealerSealsToItsKeyAndRecordsTheFingerprint(t *testing.T) {
	priv, pub := bindKeys(t)
	b := Binding{Account: "bab", App: "shop"}
	for _, bound := range []bool{true, false} {
		s := NewSealer(pub, b, bound)
		v, err := s.Seal(b, []byte("s3kr1t"))
		if err != nil {
			t.Fatal(err)
		}
		if v.Kind != "secret" || v.Envelope == "" || v.Value != "" {
			t.Fatalf("bound=%v: var = %+v", bound, v)
		}
		if v.SealedTo != KeyFingerprint(pub) || v.SealedTo != s.Fingerprint() {
			t.Fatalf("bound=%v: SealedTo = %q, want %q", bound, v.SealedTo, KeyFingerprint(pub))
		}
		got, err := Open(priv, b, v.Envelope)
		if err != nil || string(got) != "s3kr1t" {
			t.Fatalf("bound=%v: Open = %q, %v", bound, got, err)
		}
	}
}

func TestSealerAccessors(t *testing.T) {
	_, pub := bindKeys(t)
	b := Binding{Account: "bab", App: "shop"}
	s := NewSealer(pub, b, true)
	if s.Binding() != b || !s.Bound() || s.Fingerprint() != KeyFingerprint(pub) {
		t.Fatalf("accessors: %+v %v %q", s.Binding(), s.Bound(), s.Fingerprint())
	}
	if want := base64.StdEncoding.EncodeToString(pub.Bytes()); s.PublicKeyB64() != want {
		t.Fatalf("PublicKeyB64 = %q, want %q", s.PublicKeyB64(), want)
	}
	if NewSealer(pub, b, false).Bound() {
		t.Fatal("unbound sealer reports Bound")
	}
}

func TestSealerRefusesAnotherBinding(t *testing.T) {
	_, pub := bindKeys(t)
	s := NewSealer(pub, Binding{Account: "bab", App: "shop"}, true)
	v, err := s.Seal(Binding{Account: "bab", App: "other"}, []byte("x"))
	if !errors.Is(err, ErrSealerBinding) {
		t.Fatalf("err = %v, want ErrSealerBinding", err)
	}
	if v != (Var{}) {
		t.Fatalf("refused seal returned %+v", v)
	}
}

// A sealer's bound flag is fixed at construction: the deployment-wide switch
// (SetBoundSealing) does not change what it writes.
func TestSealerBoundIgnoresTheDeploymentSwitch(t *testing.T) {
	_, pub := bindKeys(t)
	b := Binding{Account: "bab", App: "shop"}
	prev := BoundSealing()
	SetBoundSealing(false)
	t.Cleanup(func() { SetBoundSealing(prev) })

	prefix := func(bound bool) string {
		v, err := NewSealer(pub, b, bound).Seal(b, []byte("x"))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := base64.StdEncoding.DecodeString(v.Envelope)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw[:4])
	}
	if got := prefix(true); got != "CSB2" {
		t.Fatalf("bound sealer prefix = %q, want CSB2", got)
	}
	if got := prefix(false); got == "CSB2" {
		t.Fatalf("unbound sealer wrote a v2 envelope")
	}
}
