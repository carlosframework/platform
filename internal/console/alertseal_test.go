package console

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestConnectorSealRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alert-connectors.key")
	seal, created, err := openConnectorSeal(path)
	if err != nil || !created {
		t.Fatalf("open = %v, created %v", err, created)
	}
	secret := []byte("https://hooks.slack.com/services/T0/B0/sekrit-XYZ")
	a, err := seal.Seal(secret)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := seal.Seal(secret)
	if bytes.Equal(a, b) {
		t.Fatal("two seals of one target are identical: the nonce is not fresh")
	}
	if bytes.Contains(a, []byte("sekrit")) {
		t.Fatal("sealed target carries the plaintext")
	}

	// A second start reads the same key and opens what the first sealed.
	again, created, err := openConnectorSeal(path)
	if err != nil || created {
		t.Fatalf("reopen = %v, created %v", err, created)
	}
	got, err := again.Open(a)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("open = %q, %v", got, err)
	}

	tampered := append([]byte(nil), a...)
	tampered[len(tampered)-1] ^= 1
	if _, err := again.Open(tampered); err == nil {
		t.Fatal("a tampered target opened")
	}
	if _, err := again.Open(a[:5]); err == nil {
		t.Fatal("a truncated target opened")
	}
	other, _, err := openConnectorSeal(filepath.Join(t.TempDir(), "other.key"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Open(a); err == nil {
		t.Fatal("another key opened the target")
	}
}

func TestConnectorSealKeyMode0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alert-connectors.key")
	if _, _, err := openConnectorSeal(path); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 || fi.Size() != 32 {
		t.Fatalf("key file mode %v size %d, want 0600 and 32", fi.Mode().Perm(), fi.Size())
	}
}

// An existing key that cannot be read is an error, and the file is left
// exactly as it was: generating a fresh key over it would orphan every
// sealed connector without a word (Review Focus 5).
func TestConnectorSealUnreadableKeyErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	path := filepath.Join(t.TempDir(), "alert-connectors.key")
	orig := bytes.Repeat([]byte{7}, 32)
	if err := os.WriteFile(path, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o600) })
	seal, created, err := openConnectorSeal(path)
	if err == nil || seal != nil || created {
		t.Fatalf("unreadable key: seal %v, created %v, err %v", seal, created, err)
	}
	os.Chmod(path, 0o600)
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, orig) {
		t.Fatalf("key file changed: %x, %v", got, err)
	}

	// A key of the wrong length is refused too, and kept.
	short := filepath.Join(t.TempDir(), "short.key")
	if err := os.WriteFile(short, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, created, err := openConnectorSeal(short); err == nil || created {
		t.Fatalf("short key: created %v, err %v", created, err)
	}
	if got, _ := os.ReadFile(short); string(got) != "abc" {
		t.Fatalf("short key rewritten: %q", got)
	}

	// A path whose directory cannot be listed is an error, not a new key.
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	if _, created, err := openConnectorSeal(filepath.Join(dir, "k.key")); err == nil || created {
		t.Fatalf("locked dir: created %v, err %v", created, err)
	}
}

func TestConnectorSealExistingKeyModePreserved(t *testing.T) {
	for _, mode := range []os.FileMode{0400, 0640} {
		t.Run(mode.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "connector.key")
			original := bytes.Repeat([]byte{7}, alertSealKeyLen)
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			seal, created, err := openConnectorSeal(path)
			if err != nil || created {
				t.Fatalf("existing key: created=%v err=%v", created, err)
			}
			sealed, err := seal.Seal([]byte("target"))
			if err != nil {
				t.Fatal(err)
			}
			again, created, err := openConnectorSeal(path)
			if err != nil || created {
				t.Fatalf("reopen: created=%v err=%v", created, err)
			}
			got, err := again.Open(sealed)
			if err != nil || string(got) != "target" {
				t.Fatalf("open=%q err=%v", got, err)
			}
			if _, created, err := openManagedEnrolKey(path); err != nil || created {
				t.Fatalf("enrol key: created=%v err=%v", created, err)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatalf("mode changed: info=%v err=%v", info, err)
			}
			data, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(data, original) {
				t.Fatal("key bytes changed", err)
			}
		})
	}
}
