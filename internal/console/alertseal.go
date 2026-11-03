package console

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// The connector seal (fleet alerts spec §5.1): Slack and webhook URLs are
// secrets, so alert_connectors keeps them sealed with an AES-256-GCM key
// that lives in its own 0600 file beside console.db, never in the database.
// console.db is replicated to the bucket, so a replica or a backup alone
// must not reveal a Slack URL.
//
// A lost key (a restore from the replica alone) is not repaired by
// generating a fresh one over the old file: the key is created only when the
// path does not exist at all, and every other failure to read it is an
// error. The caller (the alert engine) then marks sealed connectors as
// needing re-entry and raises seal_key, so nothing fails silently.

// alertSealKeyLen is AES-256's key length.
const alertSealKeyLen = 32

// connectorSeal seals and opens connector targets with the key file's key.
type connectorSeal struct {
	aead cipher.AEAD
}

// openConnectorSeal reads the key at path, or creates a fresh 32-byte key
// there at 0600 when (and only when) the path does not exist. created
// reports the second case: anything sealed before it can no longer be
// opened. An existing file that cannot be read, or holds anything but 32
// bytes, is an error and is left untouched.
func openConnectorSeal(path string) (seal *connectorSeal, created bool, err error) {
	key, created, err := loadConnectorSealKey(path)
	if err != nil {
		return nil, false, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, false, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, false, err
	}
	return &connectorSeal{aead: aead}, created, nil
}

func loadConnectorSealKey(path string) (key []byte, created bool, err error) {
	key, err = os.ReadFile(path)
	if os.IsNotExist(err) {
		key, err = createAlertSealKey(path)
		if errors.Is(err, fs.ErrExist) {
			// Created by someone else between the read and our O_EXCL
			// create: theirs is the key, so read it like any other.
			key, err = os.ReadFile(path)
		} else if err == nil {
			created = true
		}
	}
	if err != nil {
		return nil, false, fmt.Errorf("alert seal key: %w", err)
	}
	if len(key) != alertSealKeyLen {
		return nil, false, fmt.Errorf("alert seal key %s: %d bytes, want %d", path, len(key), alertSealKeyLen)
	}
	return key, created, nil
}

func openManagedEnrolKey(path string) ([]byte, bool, error) {
	key, created, err := loadConnectorSealKey(path)
	if err != nil {
		return nil, false, err
	}
	derived, err := hkdf.Key(sha256.New, key, nil, "managed-enrol", 32)
	return derived, created, err
}

// createAlertSealKey writes a fresh key to path with O_EXCL, so it can never
// replace a file that appeared in the meantime, and syncs the file and its
// directory so a key that has sealed anything survives a power cut. A
// failed write removes the file it created: nothing was sealed with it.
func createAlertSealKey(path string) ([]byte, error) {
	key := make([]byte, alertSealKeyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	// The umask can only take bits away from 0600; Chmod pins it exactly.
	werr := f.Chmod(0o600)
	if werr == nil {
		_, werr = f.Write(key)
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(path)
		return nil, werr
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return key, nil
}

// Seal encrypts p under a fresh random nonce and returns nonce‖ciphertext.
func (c *connectorSeal) Seal(p []byte) ([]byte, error) {
	nonce := make([]byte, c.aead.NonceSize(), c.aead.NonceSize()+len(p)+c.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return c.aead.Seal(nonce, nonce, p, nil), nil
}

// Open reverses Seal. A blob sealed under another key, or altered, is an
// error.
func (c *connectorSeal) Open(sealed []byte) ([]byte, error) {
	n := c.aead.NonceSize()
	if len(sealed) < n+c.aead.Overhead() {
		return nil, errors.New("alert seal: sealed target too short")
	}
	return c.aead.Open(nil, sealed[:n], sealed[n:], nil)
}
