package boxchoice

import (
	"bytes"
	"crypto/sha256"
)

// HRW is rendezvous hashing over box references: the reference whose
// sha256(host, NUL, ref) is highest, the smaller reference on a tie, and
// false when refs holds no non-empty reference. The HA duties pick a
// host's duty box with it (activator dutyHRW), and the nightly restore
// drill picks the group box that tests a host with it, from the same
// serving set, so the two agree. Removing a reference moves only the
// hosts it won.
func HRW(host string, refs []string) (string, bool) {
	best := ""
	var score [32]byte
	for _, ref := range refs {
		if ref == "" {
			continue
		}
		h := sha256.Sum256([]byte(host + "\x00" + ref))
		cmp := bytes.Compare(h[:], score[:])
		if best == "" || cmp > 0 || (cmp == 0 && ref < best) {
			best = ref
			score = h
		}
	}
	return best, best != ""
}
