package release

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/safefile"
)

// watermark is one channel's floor on this box: the promoted_at, version and
// identity (PointerIdentity) of the newest pointer it admitted (hunt H3-M5).
// It is the app-pointer twin of the system pointer's seen.json floor
// (internal/host/systemstate.go): a verified pointer not newer than the
// floor, other than the floor's own pointer read again, is a saved pointer
// put back, and is refused however good its signature.
//
// durable says the floor on disk is at least this one. A floor remembered
// after a write failed is not; it still refuses what it must, and the write
// is tried again on the next admission.
type watermark struct {
	At      time.Time `json:"promoted_at"`
	Version string    `json:"version"`
	ID      string    `json:"pointer,omitempty"`
	durable bool
}

// PointerIdentity names one signed channel pointer by its exact signed
// representation: the sha256 of the wrapper bytes it was verified from,
// payload, signature and grant as they were read, unknown signed fields
// included (signedIdentity). Two reads of the same object have the same
// identity; two different signed objects, the same stamp and content or
// not, do not. Every pointer a floor sees in production comes through a
// parse site; one built in memory (a test of the ratchet) is named by its
// content under a prefix no signed identity has (unsignedIdentity).
func PointerIdentity(p *ChannelPointer) string {
	if p.identity != "" {
		return p.identity
	}
	return unsignedIdentity(p)
}

// signedIdentity is the identity of one verified signed wrapper.
func signedIdentity(wrapper []byte) string {
	sum := sha256.Sum256(wrapper)
	return hex.EncodeToString(sum[:])
}

// unsignedIdentity names a pointer that was never verified by its content,
// marked so it can never equal the identity of a signed one.
func unsignedIdentity(p any) string {
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return "unsigned:" + hex.EncodeToString(sum[:])
}

// is reports whether p is exactly the pointer this floor records. A floor
// with no identity is never that pointer: at the
// floor's own stamp only the recorded pointer passes, and with nothing
// recorded nothing does (Astra round 2, P1-1).
func (wm watermark) is(p *ChannelPointer) bool {
	return wm.ID != "" && PointerIdentity(p) == wm.ID
}

// watermarkPath is a channel's floor: <dir>/<acct>/<app>/<channel>.watermark,
// beside the channel's digest mark, with "/" escaped as markPath does.
func watermarkPath(dir, acct, app, channel string) string {
	return filepath.Join(dir, watermarkRel(acct, app, channel))
}

// admits reports whether p may follow this floor: a strictly later
// promoted_at, or the very pointer the floor records, read again (every
// pass re-reads the head). Every signer stamps a new head strictly after
// the one it replaces (waitPastPromotedAt), so a different pointer at the
// floor's stamp, or an older one, is never a legitimate successor: it is a
// replay, whatever its history lists (fix round 1: History names versions,
// not an order of promotions, so it cannot tell a successor from a saved
// pointer).
func (wm watermark) admits(p *ChannelPointer) bool {
	switch {
	case wm.At.IsZero() || p.PromotedAt.After(wm.At):
		return true
	case p.PromotedAt.Equal(wm.At):
		return wm.is(p)
	}
	return false
}

// later is the higher of two floors; at the same instant a (this process's
// memory, which saw the latest admission) wins.
func later(a, b watermark) watermark {
	if b.At.After(a.At) {
		return b
	}
	return a
}

// admitWatermark holds a pointer the digest verdict let through to the
// channel's floor, and raises the floor to it when it is newer. The floor is
// read from every directory the ratchet reads marks from and written to its
// own, like a mark. A floor that cannot be read refuses the pointer, the way
// an unreadable mark does, and marks the refusal retryable; one that cannot
// be written refuses it too (ErrWatermarkUnpersisted), since a restart would
// otherwise forget it.
//
// A pointer with no promoted_at is left alone: verifyPointer refuses one
// before it gets here, so only a hand-built pointer in a test of the digest
// verdict ever arrives without a stamp.
func (r *DigestRatchet) admitWatermark(acct string, p *ChannelPointer) error {
	if p.PromotedAt.IsZero() {
		return nil
	}
	k := acct + "|" + p.App + "|" + p.Channel
	r.mu.Lock()
	defer r.mu.Unlock()
	mem, known := r.floor[k]
	if known {
		// Memory alone settles the two common cases: the pointer this process
		// already admitted, and a replay. Anything else (a newer pointer, a
		// same-second successor, a floor not yet on disk) goes to the disk.
		if mem.durable && p.PromotedAt.Equal(mem.At) && mem.is(p) {
			return nil
		}
		if p.PromotedAt.Before(mem.At) {
			return r.replayed(acct, p, mem)
		}
	}
	disk, err := r.readWatermark(acct, p.App, p.Channel)
	if err != nil {
		return markUnreadable{fmt.Errorf("release: %s/%s/%s: this box cannot read its channel watermark: %w", acct, p.App, p.Channel, err)}
	}
	floor := disk
	if known {
		floor = later(mem, disk)
	}
	if !floor.admits(p) {
		floor.durable = floor.At.Equal(disk.At) && floor.Version == disk.Version && floor.ID == disk.ID
		r.floor[k] = floor
		return r.replayed(acct, p, floor)
	}
	next := watermark{At: p.PromotedAt, Version: p.Version, ID: PointerIdentity(p), durable: true}
	if r.own == "" || (disk.At.Equal(p.PromotedAt) && disk.ID == next.ID) {
		r.floor[k] = next // nothing to persist, or the disk already says so
		return nil
	}
	path := watermarkPath(r.own, acct, p.App, p.Channel)
	body, _ := json.Marshal(next)
	werr := safefile.MkdirAll(filepath.Dir(path), 0o755)
	if werr == nil {
		werr = WriteFileAtomic(path, append(body, '\n'), 0o644)
	}
	if werr != nil {
		next.durable = false
		r.floor[k] = next // remembered at once, whatever the disk says
		log.Printf("release: channel watermark: %v", werr)
		return fmt.Errorf("%w: %s/%s/%s: %v", ErrWatermarkUnpersisted, acct, p.App, p.Channel, werr)
	}
	r.floor[k] = next
	return nil
}

func (r *DigestRatchet) replayed(acct string, p *ChannelPointer, wm watermark) error {
	return fmt.Errorf("%w: %s/%s/%s names %s promoted %s, and this box has already followed %s promoted %s (a rollback re-signs the channel with a fresh promoted_at)",
		ErrPointerReplayed, acct, p.App, p.Channel, p.Version, p.PromotedAt.UTC().Format(time.RFC3339),
		wm.Version, wm.At.UTC().Format(time.RFC3339))
}

// readWatermark is the highest floor in the directories this process reads
// floors from (floorDirs). Only a confirmed absence counts as no floor: the
// ratchet directory not made yet, or no entry at the floor's name beneath
// it. Any other answer, a file that does not parse included, is an error
// the caller treats as fail-closed, as marked does for a mark.
//
// Each floor is read descriptor-safe (readFloorFile), never by path: the
// directory is opened with no symlink at any component of its path, and
// the floor beneath that descriptor with openat2 (RESOLVE_BENEATH,
// RESOLVE_NO_SYMLINKS, RESOLVE_NO_MAGICLINKS), O_NONBLOCK, accepted only
// as a regular file and read to at most watermarkReadLimit bytes
// (instancefs.ReadBeneathLimitOrAbsent). A symlink, a FIFO, a directory or
// an oversized file where the floor belongs refuses; none is followed,
// waited on or read whole.
func (r *DigestRatchet) readWatermark(acct, app, channel string) (watermark, error) {
	var out watermark
	rel := watermarkRel(acct, app, channel)
	for _, dir := range r.floorDirs() {
		raw, absent, err := readFloorFile(dir, rel)
		if err != nil {
			return watermark{}, err
		}
		if absent {
			continue
		}
		var wm watermark
		if err := json.Unmarshal(raw, &wm); err != nil || wm.At.IsZero() {
			return watermark{}, fmt.Errorf("channel watermark %s is malformed", filepath.Join(dir, rel))
		}
		out = later(out, wm)
	}
	out.durable = true
	return out, nil
}

// floorDirs is where this process reads channel floors from: its own
// directory always, and the ratchet's other directories only when it is
// not root. Root's own directory is <opt>/pointer-digests, root-owned; its
// other one is the agent's <data>/pointer-digests, where the agent, and
// any flat workload running as the agent's uid, can create and name
// entries. Root opens nothing there (the census finding on readWatermark,
// 2026-10-25): its floor is the one it wrote itself, for the pointers it
// followed. The agent and the edge (uid carlos) read their own directory
// and root's, which they cannot write, so a floor root raised holds for
// them too.
func (r *DigestRatchet) floorDirs() []string {
	var dirs []string
	if r.own != "" {
		dirs = append(dirs, r.own)
	}
	if ratchetIsRoot() {
		return dirs
	}
	for _, d := range r.also {
		if d != "" {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// watermarkRel is watermarkPath beneath its ratchet directory.
func watermarkRel(acct, app, channel string) string {
	return filepath.Join(acct, app, strings.ReplaceAll(channel, "/", "%2F")+".watermark")
}

// readFloorFile reads rel beneath dir as readWatermark describes. absent is
// true only for a ratchet directory that does not exist (a fresh box, before
// its first mark) or no entry at rel beneath the directory's descriptor
// (ENOENT, a missing account or app directory included). A directory that
// is a symlink, or cannot be opened for any other reason, is an error.
func readFloorFile(dir, rel string) (raw []byte, absent bool, err error) {
	raw, absent, err = instancefs.ReadBeneathLimitOrAbsent(dir, rel, watermarkReadLimit)
	if err != nil && errors.Is(err, instancefs.ErrDirUnopened) && errors.Is(err, fs.ErrNotExist) {
		return nil, true, nil
	}
	return raw, absent, err
}

// watermarkReadLimit caps a floor file; one is a single short JSON line.
const watermarkReadLimit = 4 << 10

// ratchetIsRoot reports whether this process runs as root. A test seam.
var ratchetIsRoot = func() bool { return os.Geteuid() == 0 }
