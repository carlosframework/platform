package mailer

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"time"
)

// KeyPath is the mailer's key file (design §5): written by an operator by
// hand, 0640 root:carlos-mailer, under a 0750 root:carlos-mailer directory
// that uid carlos cannot traverse.
const KeyPath = "/etc/carlos-mailer/keys"

// mailerGroup is the group the key file must carry.
const mailerGroup = "carlos-mailer"

// maxKeys is IAM's limit of access keys per user: rotation arms the second
// key beside the first, then deletes the old one.
const maxKeys = 2

// Key is one access key of the region's mailer IAM user.
type Key struct {
	ID      string
	Secret  string
	Created time.Time
}

// keyOwnerCheck refuses a key file not owned by root and group
// carlos-mailer. A test seam: tests cannot chown to root.
var keyOwnerCheck = rootAndMailerGroup

func rootAndMailerGroup(fi os.FileInfo) error {
	uid, gid, ok := fileOwner(fi)
	if !ok {
		return errors.New("cannot read the key file's owner on this system")
	}
	g, err := user.LookupGroup(mailerGroup)
	if err != nil {
		return fmt.Errorf("group %s: %w", mailerGroup, err)
	}
	want, err := strconv.Atoi(g.Gid)
	if err != nil {
		return fmt.Errorf("group %s gid %q: %w", mailerGroup, g.Gid, err)
	}
	if uid != 0 || gid != want {
		return fmt.Errorf("owned by %d:%d, want root:%s (0:%d)", uid, gid, mailerGroup, want)
	}
	return nil
}

// LoadKeys reads the key file: up to two lines of
// "<access-key-id> <secret-access-key> <created RFC 3339>", with "#"
// comments and blank lines skipped. It refuses a file that is not mode
// 0640, not owned by root, or not group carlos-mailer; one with no key or
// more than two; and any line it cannot read. The error never carries a
// secret.
func LoadKeys(path string) ([]Key, error) {
	keys, _, err := loadKeys(path)
	return keys, err
}

func loadKeys(path string) ([]Key, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o640 {
		return nil, nil, fmt.Errorf("%s: mode %v, want a regular file 0640", path, fi.Mode())
	}
	if err := keyOwnerCheck(fi); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(f); err != nil {
		return nil, nil, err
	}
	var keys []Key
	sc := bufio.NewScanner(&buf)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] == "" || fields[1] == "" {
			return nil, nil, fmt.Errorf("%s:%d: want \"<key id> <secret> <created RFC 3339>\"", path, n)
		}
		created, err := time.Parse(time.RFC3339, fields[2])
		if err != nil {
			return nil, nil, fmt.Errorf("%s:%d: created is not RFC 3339", path, n)
		}
		keys = append(keys, Key{ID: fields[0], Secret: fields[1], Created: created})
	}
	if err := sc.Err(); err != nil {
		return nil, nil, err
	}
	switch {
	case len(keys) == 0:
		return nil, nil, fmt.Errorf("%s: no key", path)
	case len(keys) > maxKeys:
		return nil, nil, fmt.Errorf("%s: %d keys, at most %d (IAM allows two per user)", path, len(keys), maxKeys)
	}
	return keys, fi, nil
}

// KeyFile is the loaded key file, and how to tell it changed. The mailer
// asks Changed before each send; a change reloads the file and rebuilds
// both clients, so a rotation needs no restart (design §5, Rotation).
type KeyFile struct {
	path string

	mu   sync.Mutex
	keys []Key
	fi   os.FileInfo
}

// OpenKeyFile loads path.
func OpenKeyFile(path string) (*KeyFile, error) {
	keys, fi, err := loadKeys(path)
	if err != nil {
		return nil, err
	}
	return &KeyFile{path: path, keys: keys, fi: fi}, nil
}

// Newest is the key with the newest created time: the one the mailer
// signs with. With two keys armed during a rotation, that is the new one.
func (k *KeyFile) Newest() Key {
	k.mu.Lock()
	defer k.mu.Unlock()
	best := k.keys[0]
	for _, key := range k.keys[1:] {
		if key.Created.After(best.Created) {
			best = key
		}
	}
	return best
}

// Changed reports whether the file on disk is no longer the one loaded:
// another modification time, size or inode, or gone.
func (k *KeyFile) Changed() bool {
	fi, err := os.Stat(k.path)
	if err != nil {
		return true
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return !fi.ModTime().Equal(k.fi.ModTime()) || fi.Size() != k.fi.Size() || !os.SameFile(fi, k.fi)
}

// Reload reads the file again. On an error the loaded keys stay as they
// were; the caller decides whether to keep sending with them.
func (k *KeyFile) Reload() error {
	keys, fi, err := loadKeys(k.path)
	if err != nil {
		return err
	}
	k.mu.Lock()
	k.keys, k.fi = keys, fi
	k.mu.Unlock()
	return nil
}
