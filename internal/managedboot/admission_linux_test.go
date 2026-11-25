//go:build linux

package managedboot

import (
	"bytes"
	"crypto/ed25519"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

type admissionRoot struct {
	root  string
	owner RootOwner
	priv  ed25519.PrivateKey
	id    Identity
	wire  []byte
}

func (a admissionRoot) path(p string) string { return filepath.Join(a.root, p) }

// newAdmissionRoot is a fake managed root the test's own uid owns, laid out
// as the first boot's commit leaves it: identity, empty 0700 admission dir.
func newAdmissionRoot(t *testing.T) admissionRoot {
	t.Helper()
	priv, id, rec := readyFixture(t)
	a := admissionRoot{root: t.TempDir(), owner: RootOwner{UID: os.Getuid(), GID: os.Getgid()}, priv: priv, id: id}
	for _, d := range []struct {
		p    string
		mode os.FileMode
	}{{"etc", 0o755}, {"etc/carlos", 0o755}, {"var", 0o755}, {"var/lib", 0o755}, {RootAdmissionDir, 0o700}} {
		if err := os.Mkdir(a.path(d.p), d.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(a.path(d.p), d.mode); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := os.Stat(a.path(RootAdmissionDir)); err == nil {
		a.owner.GID = int(st.Sys().(*syscall.Stat_t).Gid)
	}
	body, err := EncodeIdentity(id)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(a.path(IdentityPath), body, 0o644); err != nil {
		t.Fatal(err)
	}
	if a.wire, err = SignReady(priv, rec); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a admissionRoot) state(t *testing.T) (bool, bool, error) {
	t.Helper()
	return RootAdmissionAs(a.root, a.owner)
}

func (a admissionRoot) mustAdmitted(t *testing.T, want bool, wantErr bool) {
	t.Helper()
	managed, admitted, err := a.state(t)
	if !managed || admitted != want || (err != nil) != wantErr {
		t.Fatalf("RootAdmission = managed %v admitted %v err %v; want admitted %v err %v", managed, admitted, err, want, wantErr)
	}
}

func TestManagedRootAdmissionChecks(t *testing.T) {
	t.Run("byo", func(t *testing.T) {
		managed, admitted, err := RootAdmissionAs(t.TempDir(), RootOwner{UID: os.Getuid(), GID: os.Getgid()})
		if managed || !admitted || err != nil {
			t.Fatalf("no identity: %v %v %v", managed, admitted, err)
		}
	})
	t.Run("commit and replay", func(t *testing.T) {
		a := newAdmissionRoot(t)
		a.mustAdmitted(t, false, false)
		if err := CommitAdmissionAs(a.root, a.wire, a.owner); err != nil {
			t.Fatal(err)
		}
		a.mustAdmitted(t, true, false)
		for _, p := range []string{AdmissionPath, AdmittedMarker} {
			st, err := os.Lstat(a.path(p))
			if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
				t.Fatalf("%s: %v %v", p, st, err)
			}
		}
		if got, _ := os.ReadFile(a.path(AdmissionPath)); !bytes.Equal(got, a.wire) {
			t.Fatal("record bytes differ from the relayed object")
		}
		if err := CommitAdmissionAs(a.root, a.wire, a.owner); err != nil {
			t.Fatalf("replay: %v", err)
		}
		if got, _ := os.ReadFile(a.path(AdmissionPath)); !bytes.Equal(got, a.wire) {
			t.Fatal("replay changed the record")
		}
		entries, _ := os.ReadDir(a.path(RootAdmissionDir))
		if len(entries) != 2 {
			t.Fatalf("admission dir holds %d entries, want 2 (no temporaries left)", len(entries))
		}
	})
	t.Run("record without marker is not admitted and replay completes it", func(t *testing.T) {
		a := newAdmissionRoot(t)
		if err := os.WriteFile(a.path(AdmissionPath), a.wire, 0o600); err != nil {
			t.Fatal(err)
		}
		a.mustAdmitted(t, false, false)
		if err := CommitAdmissionAs(a.root, a.wire, a.owner); err != nil {
			t.Fatal(err)
		}
		a.mustAdmitted(t, true, false)
	})
	t.Run("an existing valid record is kept", func(t *testing.T) {
		a := newAdmissionRoot(t)
		if err := CommitAdmissionAs(a.root, a.wire, a.owner); err != nil {
			t.Fatal(err)
		}
		_, _, rec := readyFixture(t)
		rec.ReadyAt = rec.ReadyAt.Add(1)
		other, _ := SignReady(a.priv, rec)
		if err := CommitAdmissionAs(a.root, other, a.owner); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(a.path(AdmissionPath)); !bytes.Equal(got, a.wire) {
			t.Fatal("a second valid object replaced the record")
		}
	})
	t.Run("refused objects write nothing", func(t *testing.T) {
		a := newAdmissionRoot(t)
		_, other, _ := ed25519.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{8}, 64)))
		_, _, rec := readyFixture(t)
		foreign, _ := SignReady(other, rec)
		for name, w := range map[string][]byte{"foreign": foreign, "empty": nil, "trailing": append(append([]byte(nil), a.wire...), '{', '}')} {
			if err := CommitAdmissionAs(a.root, w, a.owner); err == nil {
				t.Errorf("%s: committed", name)
			}
		}
		if entries, _ := os.ReadDir(a.path(RootAdmissionDir)); len(entries) != 0 {
			t.Fatalf("refused commits left %d entries", len(entries))
		}
	})
	t.Run("not root", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("the euid refusal needs an unprivileged run; the root runner covers root")
		}
		a := newAdmissionRoot(t)
		if err := CommitAdmission(a.root, a.wire); err == nil {
			t.Fatal("an unprivileged CommitAdmission committed")
		}
		if managed, admitted, err := RootAdmission(a.root); !managed || admitted || err == nil {
			t.Fatalf("root-expecting RootAdmission over a non-root tree: %v %v %v", managed, admitted, err)
		}
	})
	refusals := map[string]func(t *testing.T, a admissionRoot){
		"symlinked record": func(t *testing.T, a admissionRoot) {
			real := a.path(RootAdmissionDir + "/real.json")
			_ = os.Rename(a.path(AdmissionPath), real)
			_ = os.Symlink("real.json", a.path(AdmissionPath))
		},
		"symlinked marker": func(t *testing.T, a admissionRoot) {
			_ = os.Remove(a.path(AdmittedMarker))
			_ = os.WriteFile(a.path("var/lib/elsewhere"), nil, 0o600)
			_ = os.Symlink("../elsewhere", a.path(AdmittedMarker))
		},
		"hard-linked record": func(t *testing.T, a admissionRoot) {
			_ = os.Link(a.path(AdmissionPath), a.path(RootAdmissionDir+"/copy"))
		},
		"record mode 0644": func(t *testing.T, a admissionRoot) { _ = os.Chmod(a.path(AdmissionPath), 0o644) },
		"marker mode 0666": func(t *testing.T, a admissionRoot) { _ = os.Chmod(a.path(AdmittedMarker), 0o666) },
		"dir mode 0770":    func(t *testing.T, a admissionRoot) { _ = os.Chmod(a.path(RootAdmissionDir), 0o770) },
		"dir mode 0755":    func(t *testing.T, a admissionRoot) { _ = os.Chmod(a.path(RootAdmissionDir), 0o755) },
		"group-writable ancestor": func(t *testing.T, a admissionRoot) {
			_ = os.Chmod(a.path("var/lib"), 0o775)
		},
		"symlinked dir": func(t *testing.T, a admissionRoot) {
			_ = os.Rename(a.path(RootAdmissionDir), a.path("var/lib/real"))
			_ = os.Symlink("real", a.path(RootAdmissionDir))
		},
		"marker without record": func(t *testing.T, a admissionRoot) { _ = os.Remove(a.path(AdmissionPath)) },
		"tampered record": func(t *testing.T, a admissionRoot) {
			_ = os.WriteFile(a.path(AdmissionPath), bytes.Replace(a.wire, []byte(`"sig":"`), []byte(`"sig":"A`), 1), 0o600)
		},
		"record is a directory": func(t *testing.T, a admissionRoot) {
			_ = os.Remove(a.path(AdmissionPath))
			_ = os.Mkdir(a.path(AdmissionPath), 0o700)
		},
		"dir missing": func(t *testing.T, a admissionRoot) { _ = os.RemoveAll(a.path(RootAdmissionDir)) },
		"identity tampered": func(t *testing.T, a admissionRoot) {
			_ = os.Chmod(a.path("etc/carlos"), 0o775)
		},
	}
	for name, mutate := range refusals {
		t.Run(name, func(t *testing.T) {
			a := newAdmissionRoot(t)
			if err := CommitAdmissionAs(a.root, a.wire, a.owner); err != nil {
				t.Fatal(err)
			}
			mutate(t, a)
			a.mustAdmitted(t, false, true)
		})
	}
	t.Run("a file elsewhere claiming admission has no effect", func(t *testing.T) {
		a := newAdmissionRoot(t)
		for _, p := range []string{"var/lib/admitted", "etc/carlos/admitted", "var/lib/admission.json"} {
			if err := os.WriteFile(a.path(p), a.wire, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		a.mustAdmitted(t, false, false)
	})
	t.Run("commit refuses a doubtful directory or record", func(t *testing.T) {
		a := newAdmissionRoot(t)
		_ = os.Chmod(a.path(RootAdmissionDir), 0o770)
		if err := CommitAdmissionAs(a.root, a.wire, a.owner); err == nil {
			t.Fatal("committed into a 0770 directory")
		}
		b := newAdmissionRoot(t)
		_ = os.WriteFile(b.path(AdmissionPath), []byte(`{}`), 0o600)
		if err := CommitAdmissionAs(b.root, b.wire, b.owner); err == nil {
			t.Fatal("committed over an unverified record")
		}
		if got, _ := os.ReadFile(b.path(AdmissionPath)); string(got) != `{}` {
			t.Fatal("an unverified record was replaced")
		}
		if _, err := os.Lstat(b.path(AdmittedMarker)); err == nil {
			t.Fatal("marker written over an unverified record")
		}
	})
}
