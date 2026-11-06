package democlaim

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/carlosframework/platform/internal/lease"
)

const (
	MaxSnapshotBytes int64 = 268435456
	MaxScratchBytes  int64 = 805306368
	SnapshotWindow         = 120 * time.Second
)

var ErrSnapshot = errors.New("DEMO-CLAIM-SNAPSHOT")

type Snapshot struct {
	Path   string `json:"-"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// ExportSQLite runs only as an unprivileged caller on a stopped DB or a
// private copy. Production must additionally impose the helper's OS resource
// limits. On success the caller owns Path's private parent directory; on
// failure this function removes it. It never changes the input DB or WAL.
func ExportSQLite(ctx context.Context, dbDir, dbBase, scratchDir string) (out Snapshot, err error) {
	if os.Geteuid() == 0 || !filepath.IsAbs(scratchDir) {
		return out, ErrSnapshot
	}
	ctx, cancel := context.WithTimeout(ctx, SnapshotWindow)
	defer cancel()
	if err = ctx.Err(); err != nil {
		return out, err
	}
	source, err := OpenSource(dbDir, dbBase)
	if err != nil {
		return out, err
	}
	defer source.Close()
	// scratchDir is a caller-owned private directory, never a wire parameter.
	dir, err := os.MkdirTemp(scratchDir, "snapshot-")
	if err != nil {
		return out, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
			out = Snapshot{}
		}
	}()
	path := filepath.Join(dir, "snapshot.db")
	if err = copySnapshotFile(ctx, path, source.DB, source.DBBytes); err != nil {
		return out, err
	}
	if source.WAL != nil {
		if err = copySnapshotFile(ctx, path+"-wal", source.WAL, source.WALBytes); err != nil {
			return out, err
		}
	}
	if err = source.VerifyUnchanged(); err != nil {
		return out, err
	}
	if err = source.Close(); err != nil {
		return out, err
	}
	return finishSnapshot(ctx, path)
}

// finishSnapshot is called only by unprivileged code on a private copy.
func finishSnapshot(ctx context.Context, path string) (Snapshot, error) {
	if os.Geteuid() == 0 {
		return Snapshot{}, ErrSnapshot
	}
	if err := checkWALBounds(ctx, path+"-wal"); err != nil {
		return Snapshot{}, err
	}
	if err := lease.TruncateWAL(ctx, path); err != nil {
		return Snapshot{}, err
	}
	if err := lease.CheckDBContext(ctx, path); err != nil {
		return Snapshot{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return Snapshot{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	if st.Size() <= 0 || st.Size() > MaxSnapshotBytes {
		return Snapshot{}, ErrSnapshot
	}
	h := sha256.New()
	n, err := io.Copy(h, contextReader{ctx: ctx, r: io.LimitReader(f, MaxSnapshotBytes+1)})
	if err != nil {
		return Snapshot{}, err
	}
	if n != st.Size() {
		return Snapshot{}, ErrSnapshot
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Path: path, SHA256: hex.EncodeToString(h.Sum(nil)), Bytes: n}, nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

func copySnapshotFile(ctx context.Context, path string, r io.Reader, size int64) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	n, err := io.Copy(f, contextReader{ctx: ctx, r: io.LimitReader(r, size+1)})
	if err != nil {
		return err
	}
	if n != size {
		return ErrSnapshot
	}
	return f.Sync()
}

// A small WAL can name a huge page number. Refuse that before SQLite can
// grow the private DB while checkpointing. Match SQLite recovery: validate
// the header, then stop at the first invalid or partial frame. Trim this private
// copy to the last valid commit so SQLite sees exactly that committed prefix.
func checkWALBounds(ctx context.Context, path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() == 0 {
		return nil
	}
	var header [32]byte
	if _, err = io.ReadFull(f, header[:]); err != nil {
		return ErrSnapshot
	}
	magic := binary.BigEndian.Uint32(header[0:4])
	page := int64(binary.BigEndian.Uint32(header[8:12]))
	if (magic != 0x377f0682 && magic != 0x377f0683) || binary.BigEndian.Uint32(header[4:8]) != 3007000 || page < 512 || page > 65536 || page&(page-1) != 0 {
		return ErrSnapshot
	}
	var order binary.ByteOrder = binary.LittleEndian
	if magic == 0x377f0683 {
		order = binary.BigEndian
	}
	s0, s1 := litestream.WALChecksum(order, 0, 0, header[:24])
	if s0 != binary.BigEndian.Uint32(header[24:28]) || s1 != binary.BigEndian.Uint32(header[28:32]) {
		return ErrSnapshot
	}
	data := make([]byte, page)
	var frame [24]byte
	committedEnd := int64(32)
	for offset := int64(32); offset+page+24 <= st.Size(); offset += page + 24 {
		if err = ctx.Err(); err != nil {
			return err
		}
		if _, err = f.ReadAt(frame[:], offset); err != nil {
			return err
		}
		if !bytes.Equal(frame[8:16], header[16:24]) {
			break
		}
		if _, err = f.ReadAt(data, offset+24); err != nil {
			return err
		}
		s0, s1 = litestream.WALChecksum(order, s0, s1, frame[:8])
		s0, s1 = litestream.WALChecksum(order, s0, s1, data)
		if s0 != binary.BigEndian.Uint32(frame[16:20]) || s1 != binary.BigEndian.Uint32(frame[20:24]) {
			break
		}
		pg, commit := int64(binary.BigEndian.Uint32(frame[0:4])), int64(binary.BigEndian.Uint32(frame[4:8]))
		if pg == 0 || pg > MaxSnapshotBytes/page || commit > MaxSnapshotBytes/page {
			return ErrSnapshot
		}
		if commit != 0 {
			committedEnd = offset + page + 24
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.Truncate(committedEnd)
}
