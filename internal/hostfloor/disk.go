package hostfloor

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/release"
	"io"
	"os"
	"path/filepath"
)

type Disk struct {
	Dir, Bucket string
	PublicKey   ed25519.PublicKey
}

func (d Disk) Load() (Policy, Verified, error) {
	raw, err := os.ReadFile(filepath.Join(d.Dir, "policy.json"))
	if err != nil {
		return Policy{}, Verified{}, err
	}
	var p Policy
	if json.Unmarshal(raw, &p) != nil {
		return Policy{}, Verified{}, ErrFloor
	}
	f, err := p.Verify(d.PublicKey, d.Bucket)
	return p, f, err
}
func Durable(path string, raw []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".guard-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	fd, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer fd.Close()
	return fd.Sync()
}

// Persist never creates unpublished state implicitly. Bootstrap creates that
// explicit root-owned file before installing the guarded unit drop-ins.
func (d Disk) Persist(next Policy, identities map[string][]byte) error {
	_, nf, err := func() (Policy, Verified, error) { f, e := next.Verify(d.PublicKey, d.Bucket); return next, f, e }()
	if err != nil {
		return err
	}
	old, of, err := d.Load()
	if err != nil {
		return err
	}
	if old.Mode != "unpublished" {
		if next.Mode == "unpublished" || nf.Digest != of.Digest {
			return ErrFloor
		}
		if old.Mode == "enforced" && next.Mode != "enforced" {
			return ErrFloor
		}
	}
	for tag, raw := range identities {
		p, err := release.VerifySystemIdentity(d.PublicKey, raw)
		if err != nil || p.Current.ReleaseTag != tag {
			return ErrFloor
		}
		if err = Durable(filepath.Join(d.Dir, "identities", tag+".json"), raw, 0644); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	return Durable(filepath.Join(d.Dir, "policy.json"), raw, 0644)
}
func (d Disk) VerifyFile(f *os.File, platform string, roles ...string) (string, error) {
	component := "router"
	if len(roles) == 1 {
		component = roles[0]
	} else if len(roles) > 1 {
		return "", ErrFloor
	}
	p, floor, err := d.Load()
	if err != nil {
		return "", err
	}
	if p.Mode == "unpublished" {
		return "", nil
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	hash, err := DigestReader(io.LimitReader(f, 512<<20))
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(filepath.Join(d.Dir, "identities"))
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		wire, err := os.ReadFile(filepath.Join(d.Dir, "identities", entry.Name()))
		if err != nil {
			return "", err
		}
		identity, err := release.VerifySystemIdentity(d.PublicKey, wire)
		if err != nil {
			return "", err
		}
		if CheckComponent(d.PublicKey, floor, wire, identity.Current.Version, platform, hash, component) == nil {
			return hash, nil
		}
	}
	return "", ErrFloor
}
func (d Disk) Begin(id, dataDir string) error {
	if id == "" {
		return ErrFloor
	}
	marker := filepath.Join(d.Dir, "update-begun.json")
	if _, err := os.Stat(marker); err == nil {
		return ErrFloor
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, _ := json.Marshal(struct {
		ID string `json:"id"`
	}{id})
	if err := Durable(marker, raw, 0644); err != nil {
		return err
	}
	if err := CheckControllersIdle(dataDir); err != nil {
		removeErr := RemoveDurable(marker)
		return errors.Join(err, removeErr)
	}
	return nil
}

// CheckControllersIdle refuses while any controller state is present. The
// directory must also be readable: a missing or unreadable directory cannot
// prove that no controller is active.
func CheckControllersIdle(dataDir string) error {
	return CheckParticipation(dataDir, true)
}

func RemoveDurable(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
func UpdateIdle(guardDir, journal string) error {
	for _, p := range []string{filepath.Join(guardDir, "update-begun.json"), journal} {
		if _, err := os.Lstat(p); err == nil {
			return ErrFloor
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
