package release

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"sync"
	"time"
)

// A staged build was hashed whole on every wake, by the agent
// (VerifyStaged) and again by root (instance control's staged-exe check):
// 24 ms for a 9 MB binary on a dev box, so a 100 MB bundle paid a quarter
// of a second a wake. The agent's check now keeps its digest per file
// identity. Root's check does not, and hashes in full before every bind
// into a tenant's namespace (Paul's ruling, 2026-10-25, on Astra's
// finding): a write through a mapping that is already writable changes the
// bytes without moving a timestamp, so no identity proves a file
// unchanged, and root's check is the boundary. The agent's is a duplicate
// of it on the nested path. The identity is: device,
// inode, size, and the modification and change times to the nanosecond,
// read from the descriptor being hashed. An ordinary write moves its
// ctime, which no unprivileged caller can set back, and a replacement by
// rename (how the version store installs a build) is a new inode, so such
// a change is a new identity and is hashed again; a write through an
// existing writable mapping may not be, which is why root does not cache. Where the platform gives no
// such identity (fileIdentity is linux-only), every call hashes, as before.
//
// File times are coarse (a clock tick), so a file changed moments before
// it is hashed could be rewritten within the same tick and keep its
// identity. As git does for its index, a digest is cached only for a file
// whose last change was at least digestSettle before the hash: any later
// write then lands at a visibly later time.
var (
	digestMu    sync.Mutex
	digestCache = map[string]string{} // identity -> sha256 hex
	// digestHashHook, when set (tests only), runs each time a file is
	// actually hashed.
	digestHashHook func()
	// digestNow is the clock the settle rule reads (tests move it).
	digestNow = time.Now
)

// digestSettle is how long a file must have been unchanged for its digest
// to be cached.
const digestSettle = 2 * time.Second

// digestCacheMax bounds the cache: identities of replaced builds are never
// asked again, so past the bound it starts over rather than grow.
const digestCacheMax = 4096

func resetDigestCache() {
	digestMu.Lock()
	defer digestMu.Unlock()
	digestCache = map[string]string{}
}

// SHA256Cached is the sha256 of the open file f, from the cache when f's
// identity was hashed before. It reads from f's current offset, as
// io.Copy would, so callers pass a freshly opened file.
func SHA256Cached(f *os.File) (string, error) {
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	id, changed, ok := fileIdentity(fi)
	settled := ok && digestNow().Sub(changed) >= digestSettle
	if ok {
		digestMu.Lock()
		sum, hit := digestCache[id]
		digestMu.Unlock()
		if hit {
			return sum, nil
		}
	}
	if digestHashHook != nil {
		digestHashHook()
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if settled {
		// The identity is read again after the hash: a file that changed
		// while it was read is not cached under either identity.
		if fi2, err := f.Stat(); err == nil {
			if id2, _, ok2 := fileIdentity(fi2); ok2 && id2 == id {
				digestMu.Lock()
				if len(digestCache) >= digestCacheMax {
					digestCache = map[string]string{}
				}
				digestCache[id] = sum
				digestMu.Unlock()
			}
		}
	}
	return sum, nil
}

// FileSHA256Cached is SHA256Cached on the file at path.
func FileSHA256Cached(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return SHA256Cached(f)
}
