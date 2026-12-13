package appconfig

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func mapEnv(m map[string]string) func(string) string {
	return func(name string) string { return m[name] }
}

func TestLoadKeys(t *testing.T) {
	priv, _ := bindKeys(t)
	kpriv, _ := kemKeys(t)
	p256B64 := base64.StdEncoding.EncodeToString(priv.Bytes())
	kemB64 := base64.StdEncoding.EncodeToString(kpriv.Seed())

	for _, c := range []struct {
		name      string
		env       map[string]string
		p256, kem bool
	}{
		{"neither", map[string]string{}, false, false},
		{"P-256 only", map[string]string{"CARLOS_SECRETS_KEY": p256B64}, true, false},
		{"KEM only", map[string]string{"CARLOS_SECRETS_KEM_KEY": kemB64}, false, true},
		{"both", map[string]string{"CARLOS_SECRETS_KEY": p256B64, "CARLOS_SECRETS_KEM_KEY": kemB64}, true, true},
	} {
		k, err := LoadKeys(mapEnv(c.env))
		if err != nil {
			t.Errorf("%s: LoadKeys = %v", c.name, err)
			continue
		}
		if (k.P256() != nil) != c.p256 || (k.KEM() != nil) != c.kem || k.None() != (!c.p256 && !c.kem) || k.KEMProblem() != nil {
			t.Errorf("%s: P256 %v, KEM %v, None %v, KEMProblem %v", c.name, k.P256() != nil, k.KEM() != nil, k.None(), k.KEMProblem())
		}
		if c.p256 && !k.P256().Equal(priv) {
			t.Errorf("%s: P256 is not the key in the variable", c.name)
		}
		if c.kem && k.KEM().PublicKey().Fingerprint() != kpriv.PublicKey().Fingerprint() {
			t.Errorf("%s: KEM is not the key in the variable", c.name)
		}
	}

	_, err := LoadKeys(mapEnv(map[string]string{"CARLOS_SECRETS_KEY": "not a key", "CARLOS_SECRETS_KEM_KEY": kemB64}))
	if err == nil || !strings.Contains(err.Error(), "CARLOS_SECRETS_KEY") {
		t.Fatalf("malformed CARLOS_SECRETS_KEY: %v, want an error naming it", err)
	}
}

// A bad KEM key is reported, never fatal: it must not stop CSB2 delivery.
func TestLoadKeysToleratesAndReportsKEMKey(t *testing.T) {
	priv, _ := bindKeys(t)
	kpriv, _ := kemKeys(t)
	p256B64 := base64.StdEncoding.EncodeToString(priv.Bytes())
	kemB64 := base64.StdEncoding.EncodeToString(kpriv.Seed())
	_, csb2, csb3 := threeEnvelopes(t)

	k, err := LoadKeys(mapEnv(map[string]string{"CARLOS_SECRETS_KEM_KEY": " " + kemB64 + "\n"}))
	if err != nil || k.KEM() == nil || k.KEMProblem() != nil {
		t.Fatalf("KEM key with surrounding space: KEM %v, problem %v, err %v", k.KEM() != nil, k.KEMProblem(), err)
	}

	for _, bad := range []string{`"` + kemB64 + `"`, "garbage"} {
		k, err := LoadKeys(mapEnv(map[string]string{"CARLOS_SECRETS_KEY": p256B64, "CARLOS_SECRETS_KEM_KEY": bad}))
		if err != nil {
			t.Fatalf("KEM key %q: LoadKeys = %v, want no error", bad, err)
		}
		p := k.KEMProblem()
		if k.KEM() != nil || p == nil {
			t.Fatalf("KEM key %q: KEM %v, problem %v; want nil and a problem", bad, k.KEM() != nil, p)
		}
		if !strings.Contains(p.Error(), "CARLOS_SECRETS_KEM_KEY") || strings.Contains(p.Error(), bad) || strings.Contains(p.Error(), kemB64) {
			t.Errorf("KEM key %q: problem %q must name the variable and not the value", bad, p)
		}
		if got, err := OpenKeys(k, testBinding, csb2, ""); err != nil || string(got) != "plain" {
			t.Errorf("KEM key %q: CSB2 = %q, %v; want plain", bad, got, err)
		}
		_, err = OpenKeys(k, testBinding, csb3, "")
		if !errors.Is(err, ErrNoKEMKey) || !strings.Contains(err.Error(), p.Error()) {
			t.Errorf("KEM key %q: CSB3 = %v, want ErrNoKEMKey carrying %q", bad, err, p)
		}
		// A key that is set but malformed reads as the parse diagnostic,
		// never as the missing-key text (err.nokemkey), which would say
		// the variable is not set.
		if err != nil && (err.Error() != p.Error() || strings.Contains(err.Error(), noKEMKeyApproved)) {
			t.Errorf("KEM key %q: CSB3 error reads %q, want only the diagnostic %q and not %q", bad, err, p, noKEMKeyApproved)
		}
	}

	// With no KEM key at all, the error is the missing-key text itself.
	if _, err := OpenKeys(testKeys(t, priv, nil), testBinding, csb3, ""); err == nil || err.Error() != noKEMKeyApproved {
		t.Errorf("no KEM key: CSB3 error = %v, want %q", err, noKEMKeyApproved)
	}
}

// noKEMKeyApproved is copy id err.nokemkey as Paul approved it (review
// eqi3vvcitroy2gbx5rotjn7nee).
const noKEMKeyApproved = "envelope: sealed with the post-quantum key (CSB3), and no CARLOS_SECRETS_KEM_KEY is set here"
