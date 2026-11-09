package execsandbox

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

type identity struct {
	dev, ino           uint64
	size, mtime, ctime int64
}
type verifiedIdentity struct {
	identity identity
	sha      string
}
type RunscVerifier struct {
	mu    sync.Mutex
	cache map[string]verifiedIdentity
}

func (v *RunscVerifier) Verify(path string, pin RunscPin) error {
	for _, dir := range []string{filepath.Dir(filepath.Dir(path)), filepath.Dir(path), filepath.Join(filepath.Dir(path), "gvisor-bin")} {
		if err := checkRunscDir(dir); err != nil {
			return err
		}
	}
	return v.verify(path, pin, func(path string) (*os.File, error) { return openCheckedFile(path, 0, true) })
}
func (v *RunscVerifier) verify(path string, pin RunscPin, open func(string) (*os.File, error)) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if pin.SetID() == "" || filepath.Base(path) != "runsc" {
		return ErrRunsc
	}
	if v.cache == nil {
		v.cache = make(map[string]verifiedIdentity)
	}
	for _, member := range pin.Files {
		p := filepath.Join(filepath.Dir(path), member.Path)
		f, err := open(p)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrRunsc, err)
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return err
		}
		id := fileIdentity(st)
		cached, ok := v.cache[p]
		if !ok || cached.identity != id || cached.sha != member.SHA256 {
			h := sha256.New()
			n, err := io.Copy(h, io.LimitReader(f, BinaryLimit+1))
			after, e := f.Stat()
			if err != nil || e != nil || n != st.Size() || n > BinaryLimit || fileIdentity(after) != id || fmt.Sprintf("%x", h.Sum(nil)) != member.SHA256 {
				f.Close()
				delete(v.cache, p)
				return fmt.Errorf("%w: %s", ErrRunsc, p)
			}
			v.cache[p] = verifiedIdentity{id, member.SHA256}
		}
		f.Close()
	}
	return nil
}

// VerifiedIdentity changes when any verified member's identity or pin changes.
// Call Verify immediately before taking the token; a failed Verify invalidates
// the caller's readiness regardless of its previous token.
func (v *RunscVerifier) VerifiedIdentity(path string, pin RunscPin) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	h := sha256.New()
	fmt.Fprintln(h, pin.SetID())
	for _, member := range pin.Files {
		cached, ok := v.cache[filepath.Join(filepath.Dir(path), member.Path)]
		if !ok || cached.sha != member.SHA256 {
			return ""
		}
		fmt.Fprintf(h, "%s:%+v:%s\n", member.Path, cached.identity, cached.sha)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
