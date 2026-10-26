//go:build linux

package activator

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/hafresh"
)

// statFileID is path's identity: inode, size, and mtime and ctime in
// nanoseconds. A missing file answers an error that is fs.ErrNotExist.
func statFileID(path string) (hafresh.FileID, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return hafresh.FileID{}, &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	return fileIDOf(&st), nil
}

func fileIDOf(st *unix.Stat_t) hafresh.FileID {
	return hafresh.FileID{
		Inode:   uint64(st.Ino),
		Size:    uint64(st.Size),
		MtimeNs: st.Mtim.Nano(),
		CtimeNs: st.Ctim.Nano(),
	}
}

// treeDigest is the files tree digest: SHA-256 over every entry of
// filesDir (the directory itself included) and the env file, each as its
// path, type and mode, size, inode, mtime_ns and ctime_ns. It reads
// metadata only, never contents, and never follows a link: a link is an
// entry of its own. Entries go in WalkDir's lexical order, so the same
// tree always hashes the same. An absent filesDir, or an absent env file,
// hashes as "absent" in its place; an empty envFile is left out. A tree it
// cannot read completely is an error, never a digest.
func treeDigest(filesDir, envFile string) (string, error) {
	h := sha256.New()
	io.WriteString(h, "carlos-tree/v1\x00")
	if _, err := os.Lstat(filesDir); errors.Is(err, fs.ErrNotExist) {
		writeAbsent(h, "files")
	} else if err != nil {
		return "", err
	} else {
		err := filepath.WalkDir(filesDir, func(path string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(filesDir, path)
			if err != nil {
				return err
			}
			var st unix.Stat_t
			if err := unix.Lstat(path, &st); err != nil {
				return &fs.PathError{Op: "lstat", Path: path, Err: err}
			}
			writeEntry(h, "files/"+filepath.ToSlash(rel), &st)
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	if envFile != "" {
		var st unix.Stat_t
		switch err := unix.Lstat(envFile, &st); {
		case errors.Is(err, unix.ENOENT):
			writeAbsent(h, "env")
		case err != nil:
			return "", &fs.PathError{Op: "lstat", Path: envFile, Err: err}
		default:
			writeEntry(h, "env", &st)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeAbsent(h hash.Hash, name string) {
	writeField(h, []byte(name))
	writeField(h, []byte("absent"))
}

// writeEntry hashes one entry: its name, length-prefixed so no two
// entries' bytes can run together, then its fixed-width metadata.
func writeEntry(h hash.Hash, name string, st *unix.Stat_t) {
	writeField(h, []byte(name))
	var b [4 + 8*4]byte
	binary.BigEndian.PutUint32(b[0:], st.Mode) // type and permission bits
	id := fileIDOf(st)
	binary.BigEndian.PutUint64(b[4:], id.Size)
	binary.BigEndian.PutUint64(b[12:], id.Inode)
	binary.BigEndian.PutUint64(b[20:], uint64(id.MtimeNs))
	binary.BigEndian.PutUint64(b[28:], uint64(id.CtimeNs))
	writeField(h, b[:])
}

func writeField(h hash.Hash, b []byte) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(b)))
	h.Write(n[:])
	h.Write(b)
}

// readRecordFile reads the release record at path, never through a link
// and never blocking on a special file: it must be a regular file of at
// most maxRecordBytes. A missing record is fs.ErrNotExist.
func readRecordFile(path string) ([]byte, error) { return readCappedFile(path, maxRecordBytes) }

// readCappedFile reads path as readRecordFile does, with max as its cap.
func readCappedFile(path string, max int) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, max)
	}
	return b, nil
}
