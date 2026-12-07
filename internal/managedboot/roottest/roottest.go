//go:build linux

// Package roottest lays out a fake managed box root, owned by the test's own
// uid, for root admission tests. Only tests import it.
package roottest

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/managedboot"
)

// ManagedRoot is a fake managed box root owned by the test's own uid and
// gid: the identity file and an empty root admission directory, laid out
// with the modes the first boot's commit gives them.
type ManagedRoot struct {
	Root  string
	Owner managedboot.RootOwner
	ID    managedboot.Identity
	Key   ed25519.PrivateKey
	Ready managedboot.ReadyRecord
}

// NewManagedRoot lays out a fake root under a fresh temporary directory.
func NewManagedRoot(t testing.TB) *ManagedRoot {
	t.Helper()
	return NewManagedRootIn(t, t.TempDir())
}

// NewManagedRootIn lays out the fake root in dir, an existing empty
// directory the caller owns and removes.
func NewManagedRootIn(t testing.TB, dir string) *ManagedRoot {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{3}, 64)))
	if err != nil {
		t.Fatal(err)
	}
	m := &ManagedRoot{
		Root:  dir,
		Owner: managedboot.RootOwner{UID: os.Getuid(), GID: os.Getgid()},
		ID:    managedboot.Identity{Fleet: "shop", Label: "box-1", Op: "0123456789abcdef0123456789abcdef", ReleasePubkey: base64.StdEncoding.EncodeToString(pub)},
		Key:   priv,
	}
	m.Ready = managedboot.ReadyRecord{Schema: 1, Kind: managedboot.ReadyKind, Fleet: m.ID.Fleet, Label: m.ID.Label, Op: m.ID.Op, ReadyAt: time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}
	body, err := managedboot.EncodeIdentity(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"etc", "etc/carlos", "var", "var/lib"} {
		m.mkdir(t, d, 0o755)
	}
	m.mkdir(t, managedboot.RootAdmissionDir, 0o700)
	// Files take the directory's group where it is setgid: expect that one.
	if st, err := os.Stat(m.Path(managedboot.RootAdmissionDir)); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			m.Owner.GID = int(sys.Gid)
		}
	}
	m.write(t, managedboot.IdentityPath, body, 0o644)
	return m
}

// Path is p under the fake root.
func (m *ManagedRoot) Path(p string) string { return filepath.Join(m.Root, p) }

// Wire is the console's signed ready object for this box.
func (m *ManagedRoot) Wire(t testing.TB) []byte {
	t.Helper()
	w, err := managedboot.SignReady(m.Key, m.Ready)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// Commit runs root's admission against the fake root.
func (m *ManagedRoot) Commit(wire []byte) error {
	return managedboot.CommitAdmissionAs(m.Root, wire, m.Owner)
}

// Admission is root's answer for the fake root.
func (m *ManagedRoot) Admission() (managed, admitted bool, err error) {
	return managedboot.RootAdmissionAs(m.Root, m.Owner)
}

func (m *ManagedRoot) mkdir(t testing.TB, rel string, mode os.FileMode) {
	t.Helper()
	p := m.Path(rel)
	if err := os.Mkdir(p, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func (m *ManagedRoot) write(t testing.TB, rel string, body []byte, mode os.FileMode) {
	t.Helper()
	p := m.Path(rel)
	if err := os.WriteFile(p, body, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

// HoldWire is the console's signed hold for this box carrying holdID
// (managed fleets 2c-lite Task 1).
func (m *ManagedRoot) HoldWire(t testing.TB, holdID string) []byte {
	t.Helper()
	w, err := managedboot.SignHold(m.Key, managedboot.HoldRecord{Schema: 1, Kind: managedboot.HoldKind, Fleet: m.ID.Fleet, Label: m.ID.Label,
		Op: m.ID.Op, HoldID: holdID, DrainStart: 1700000000000000000, IssuedAt: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// CommitHold runs root's hold commit against the fake root.
func (m *ManagedRoot) CommitHold(wire []byte) (string, error) {
	return managedboot.CommitHoldAs(m.Root, wire, m.Owner)
}

// CheckHold runs root's no-write hold check against the fake root.
func (m *ManagedRoot) CheckHold(wire []byte) error {
	return managedboot.CheckHoldAs(m.Root, wire, m.Owner)
}

// HeldMarker is root's cheap held answer for the fake root.
func (m *ManagedRoot) HeldMarker() (bool, error) {
	return managedboot.RootHeldMarkerAs(m.Root, m.Owner)
}

// Hold is root's hold state for the fake root.
func (m *ManagedRoot) Hold() (string, bool, error) {
	return managedboot.RootHoldAs(m.Root, m.Owner)
}

// WriteDropIns writes body as the admission drop-in, 0644, of each unit
// under the fake root's etc/systemd/system.
func (m *ManagedRoot) WriteDropIns(t testing.TB, body string, units ...string) {
	t.Helper()
	for _, d := range []string{"etc/systemd", "etc/systemd/system"} {
		if _, err := os.Lstat(m.Path(d)); err != nil {
			m.mkdir(t, d, 0o755)
		}
	}
	for _, u := range units {
		dir := filepath.Join("etc/systemd/system", u+".d")
		if _, err := os.Lstat(m.Path(dir)); err != nil {
			m.mkdir(t, dir, 0o755)
		}
		m.write(t, filepath.Join(dir, managedboot.AdmissionDropInName), []byte(body), 0o644)
	}
}
