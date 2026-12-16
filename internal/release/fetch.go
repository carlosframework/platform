package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/safefile"
)

// ErrTooLarge: the object exceeded the caller's limit. The reader is cut at
// limit+1 bytes, so an object EXACTLY at the limit is told from one over it.
var ErrTooLarge = errors.New("store: object larger than the caller's limit")

// FetchToFile streams key into dst with a running sha256, never holding the
// object in memory: temp file, fsync, rename, directory fsync. Any failure
// removes the temp and leaves dst untouched.
func FetchToFile(ctx context.Context, s Store, key, dst string, limit int64, wantSHA256 string) (err error) {
	rc, _, err := OpenObject(ctx, s, key)
	if err != nil {
		return err
	}
	defer rc.Close()
	return safefile.Write(dst, 0o600, func(f io.Writer) error {
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(rc, limit+1))
		if err != nil {
			return fmt.Errorf("fetch %s: %w", key, err)
		}
		if n > limit {
			return fmt.Errorf("fetch %s: %w (limit %d)", key, ErrTooLarge, limit)
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA256 {
			return fmt.Errorf("fetch %s: sha256 %s does not match the signed %s", key, got, wantSHA256)
		}
		return nil
	})
}

// GetLimited reads key whole, but never more than limit+1 bytes of it: an
// object over limit is ErrTooLarge, refused before anything past limit+1 is
// read or buffered. That bound needs a store that streams (Opener), as every
// production store does (DirStore, S3Store and prefixStore, asserted above);
// a store that can only Get, a test fake, is read through Get and judged by
// the same limit afterwards.
func GetLimited(ctx context.Context, s Store, key string, limit int64) ([]byte, error) {
	b, _, err := getLimited(ctx, s, key, limit, false)
	return b, err
}

// GetLimitedETag is GetLimited with the object's etag, for a conditional
// replace: returned with the body, and also with ErrTooLarge, so a caller
// may overwrite an oversized object it never buffered. S3's etag comes with
// the stream. DirStore's Open has none (a plain read must not pay for a
// hash), so for a file stream with no etag the content sha256 DirStore uses
// as its etag is computed here: teed off the limited read, and for an
// oversized object finished by streaming the rest of the same handle into
// the hash, never buffered. "" only from a wrapper that streams neither.
func GetLimitedETag(ctx context.Context, s Store, key string, limit int64) ([]byte, string, error) {
	return getLimited(ctx, s, key, limit, true)
}

// contentHashedReads counts the reads getLimited hashed, so a test can check
// that only GetLimitedETag pays for it.
var contentHashedReads atomic.Int64

func getLimited(ctx context.Context, s Store, key string, limit int64, wantETag bool) ([]byte, string, error) {
	rc, etag, err := OpenObject(ctx, s, key)
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	var r io.Reader = rc
	var h hash.Hash
	if _, isFile := rc.(*os.File); wantETag && etag == "" && isFile {
		// The same convention as the edge store door: an *os.File with no
		// etag is a DirStore object, whose etag is its content sha256. The
		// handle is the opened inode, so the hash and the bytes agree even
		// if a Put renames a new version in meanwhile.
		contentHashedReads.Add(1)
		h = sha256.New()
		r = io.TeeReader(rc, h)
	}
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, "", fmt.Errorf("get %s: %w", key, err)
	}
	over := int64(len(b)) > limit
	if h != nil {
		if over {
			b = nil
			if _, err := io.Copy(h, rc); err != nil {
				return nil, "", fmt.Errorf("get %s: %w", key, err)
			}
		}
		etag = hex.EncodeToString(h.Sum(nil))
	}
	if over {
		return nil, etag, fmt.Errorf("get %s: %w (limit %d)", key, ErrTooLarge, limit)
	}
	return b, etag, nil
}

// syncDir makes a rename durable: the directory entry is what fsync(file)
// does not cover.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
