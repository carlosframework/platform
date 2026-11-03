package demobuild

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/instancefs"
)

// MANIFEST is UTF-8 with LF endings and a final LF. The first two lines are
// "go<TAB>1.26.10" and "modules<TAB><Lock.ModulesDigest()>". Remaining lines,
// sorted by relative path, are path<TAB>four-digit octal mode<TAB>decimal size
// <TAB>lowercase SHA-256. Every regular file except MANIFEST occurs exactly
// once. Symlinks, hard links, special files and writable bundle files fail.
// The bundle digest hashes these exact manifest bytes, including the final LF.
func CheckBundle(dir string, lock Lock) (string, error) {
	return checkBundle(dir, lock, immutableRootFile)
}

func checkBundle(dir string, lock Lock, trusted func(os.FileInfo) bool) (string, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" || strings.ContainsAny(dir, " \t\r\n%\\:,\x00") || lock.validate() != nil {
		return "", ErrBuild
	}
	// Ancestors cannot be exchanged by the agent. They may be root-writable;
	// the bundle itself is immutable until operators drain and replace it.
	for p := dir; p != "/"; p = filepath.Dir(p) {
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() || !trusted(st) {
			return "", ErrBuild
		}
	}
	f, err := instancefs.OpenBeneath(dir, "MANIFEST", os.O_RDONLY, 0)
	if err != nil {
		return "", ErrBuild
	}
	st, err := f.Stat()
	if err != nil || !trusted(st) {
		f.Close()
		return "", ErrBuild
	}
	b, err := io.ReadAll(io.LimitReader(f, 16<<20+1))
	f.Close()
	if err != nil || len(b) > 16<<20 || !strings.HasSuffix(string(b), "\n") {
		return "", ErrBuild
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) < 3 || lines[0] != "go\t"+ToolchainVersion || lines[1] != "modules\t"+lock.ModulesDigest() {
		return "", ErrBuild
	}
	type entry struct {
		mode   os.FileMode
		size   int64
		digest string
	}
	want := map[string]entry{}
	prev := ""
	for _, line := range lines[2:] {
		v := strings.Split(line, "\t")
		if len(v) != 4 || !validPath(v[0]) || v[0] == "MANIFEST" || v[0] <= prev {
			return "", ErrBuild
		}
		mode, e1 := strconv.ParseUint(v[1], 8, 32)
		size, e2 := strconv.ParseInt(v[2], 10, 64)
		if e1 != nil || e2 != nil || (mode != 0444 && mode != 0555) || fmt.Sprintf("%04o", mode) != v[1] || size < 0 || strconv.FormatInt(size, 10) != v[2] || !ValidDigest(v[3]) {
			return "", ErrBuild
		}
		want[v[0]] = entry{os.FileMode(mode), size, v[3]}
		prev = v[0]
	}
	required := []string{"VERSION", "bin/go", "pkg/tool/linux_arm64/compile", "pkg/tool/linux_arm64/link"}
	for _, name := range required {
		if _, ok := want[name]; !ok {
			return "", ErrBuild
		}
	}
	for _, prefix := range []string{"src/", "mod/", "cache/"} {
		found := false
		for name := range want {
			if strings.HasPrefix(name, prefix) {
				found = true
				break
			}
		}
		if !found {
			return "", ErrBuild
		}
	}
	err = filepath.WalkDir(dir, func(p string, de fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		st, e := de.Info()
		if e != nil || !trusted(st) {
			return ErrBuild
		}
		if st.IsDir() {
			return nil
		}
		if !st.Mode().IsRegular() {
			return ErrBuild
		}
		rel, e := filepath.Rel(dir, p)
		if e != nil {
			return e
		}
		if rel == "MANIFEST" {
			return nil
		}
		entry, ok := want[rel]
		if !ok || st.Mode().Perm() != entry.mode || st.Size() != entry.size {
			return ErrBuild
		}
		file, e := instancefs.OpenBeneath(dir, rel, os.O_RDONLY, 0)
		if e != nil {
			return e
		}
		defer file.Close()
		opened, e := file.Stat()
		if e != nil || !os.SameFile(st, opened) || !trusted(opened) {
			return ErrBuild
		}
		h := sha256.New()
		n, e := io.Copy(h, io.LimitReader(file, entry.size+1))
		if e != nil || n != entry.size || hex.EncodeToString(h.Sum(nil)) != entry.digest {
			return ErrBuild
		}
		delete(want, rel)
		return nil
	})
	if err != nil || len(want) != 0 {
		return "", ErrBuild
	}
	v, err := instancefs.OpenBeneath(dir, "VERSION", os.O_RDONLY, 0)
	if err != nil {
		return "", ErrBuild
	}
	version, err := io.ReadAll(io.LimitReader(v, 1024))
	v.Close()
	if err != nil || strings.SplitN(string(version), "\n", 2)[0] != "go"+ToolchainVersion {
		return "", ErrBuild
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}
