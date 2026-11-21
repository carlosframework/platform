package domains

import (
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"log"
	"sync"

	"github.com/carlosframework/platform/internal/registry"
)

// The reconcile pass's route_paths write (path routes across boxes, spec §6
// cost budget). A box may hold 10 hosts × 10,000 prefixes, and the pass runs
// every few seconds on every box, so the steady state must neither rewrite
// the table nor read it whole.

// pathSet is a pass's desired route_paths rows, keyed host + "\x00" +
// prefix, and a digest of the rows in the order the pass derived them.
//
// The order is the claim listing's, then each claim's sorted prefixes. Equal
// digests mean the same rows were added in the same order, so the same set.
// A listing that came back in another order only costs one full diff.
type pathSet struct {
	rows map[string]registry.RoutePath
	h    hash.Hash
	buf  []byte
}

func newPathSet() *pathSet {
	return &pathSet{rows: map[string]registry.RoutePath{}, h: sha256.New()}
}

// add makes p desired. Each field is length-prefixed in the digest, so no
// field's bytes can be read as another's.
func (s *pathSet) add(p registry.RoutePath) {
	s.rows[p.Host+"\x00"+p.Prefix] = p
	s.buf = s.buf[:0]
	for _, f := range [...]string{p.Host, p.Prefix, p.Target, p.Account, p.App} {
		s.buf = binary.AppendUvarint(s.buf, uint64(len(f)))
		s.buf = append(s.buf, f...)
	}
	s.h.Write(s.buf)
}

func (s *pathSet) sum() (d [sha256.Size]byte) {
	s.h.Sum(d[:0])
	return d
}

// pathMemo is what this process knows about one registry's route_paths: at
// generation gen the table held exactly the set whose digest is digest,
// because a pass compared or wrote it so.
type pathMemo struct {
	digest [sha256.Size]byte
	gen    registry.PathsGen // the counter and the registry file's epoch
}

// pathMemos holds a pathMemo per *registry.Registry. Production holds one
// registry for the life of the process; the map keeps each key alive, so a
// pointer is never reused for another registry while its memo is here.
var pathMemos sync.Map

// writePaths brings route_paths to desired.
//
// When the desired digest and the table's generation both equal the memo of
// the last pass that left the table equal to a set, nothing can differ, and
// the pass neither reads the table nor writes it. Any mismatch (the claims
// changed, another writer or a hand edit moved the generation, a restart has
// no memo, the generation could not be read) falls back to the full diff:
// only a row that differs from the stored one is written, and a row no longer
// desired is deleted unless noRemoval (the startup pass) leaves it for the
// next ordinary pass, or its host is in unread (a claim the listing shows
// but whose body this pass did not read), which keeps it as it is. The
// writes go in one transaction (registry.ApplyPaths).
//
// It reports whether the result is incomplete: the write failed, or a row
// was left or kept. The error is the listing's, which aborts the pass.
func writePaths(reg *registry.Registry, desired *pathSet, noRemoval bool, unread map[string]bool) (incomplete bool, err error) {
	digest := desired.sum()
	gen, genErr := reg.PathsGeneration()
	memo := genErr == nil
	if m, ok := pathMemos.Load(reg); ok && memo && m.(pathMemo) == (pathMemo{digest, gen}) {
		return false, nil
	}
	existing, err := reg.ListPaths()
	if err != nil {
		return false, err
	}
	existingByKey := make(map[string]registry.RoutePath, len(existing))
	for _, p := range existing {
		existingByKey[p.Host+"\x00"+p.Prefix] = p
	}
	var upserts []registry.RoutePath
	for k, p := range desired.rows {
		if cur, ok := existingByKey[k]; ok && cur == p {
			continue
		}
		if upsertPathHook != nil {
			upsertPathHook(p)
		}
		upserts = append(upserts, p)
	}
	var deletes [][2]string
	for _, p := range existing {
		if _, ok := desired.rows[p.Host+"\x00"+p.Prefix]; !ok {
			if unread[p.Host] {
				incomplete = true // kept as it is: the claim was not read
				continue
			}
			if noRemoval {
				incomplete = true // left for the next ordinary pass
				continue
			}
			deletes = append(deletes, [2]string{p.Host, p.Prefix})
		}
	}
	if len(upserts) > 0 || len(deletes) > 0 {
		before, after, err := reg.ApplyPaths(upserts, deletes)
		if err != nil {
			log.Printf("domains: write %d path row(s) and remove %d: %v", len(upserts), len(deletes), err)
			return true, nil
		}
		// Another writer between this pass's generation read and its
		// transaction means the table is not exactly what was decided.
		memo = memo && before == gen
		gen = after
	}
	if memo && !incomplete {
		pathMemos.Store(reg, pathMemo{digest, gen})
	}
	return incomplete, nil
}
