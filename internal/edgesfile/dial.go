package edgesfile

// DialOrder is what decides between two home-role entries for one host
// that are both dial targets: whether each is an alias, its installation
// stamp, and its lifetime pair and target. The edge's home map
// (internal/edge homemap.go dialBeats) and the console's asset status door
// elect the same entry through DialBeats.
type DialOrder struct {
	Alias       bool
	Stamp       int64
	Incarnation uint64
	ServingSeq  uint64
	TargetHost  string
}

// DialBeats reports whether in, a later file's dial target, takes the dial
// from prev, the one already folded. In order: a route beats an alias
// whatever else is true; between two of the same kind a stamped entry beats
// an unstamped one and a higher stamp a lower one; between two unstamped
// entries the higher lifetime pair (incarnation, serving_seq) wins, an
// entry without the pair counting as (0, 0), where two routes always
// compare and two aliases only when they name the same non-empty target;
// otherwise, equal pairs included, the earlier file keeps it.
func DialBeats(in, prev DialOrder) bool {
	if prev.Alias != in.Alias {
		return prev.Alias && !in.Alias
	}
	if in.Stamp != 0 || prev.Stamp != 0 {
		return in.Stamp > prev.Stamp
	}
	if !in.Alias || (prev.TargetHost != "" && prev.TargetHost == in.TargetHost) {
		if in.Incarnation != prev.Incarnation {
			return in.Incarnation > prev.Incarnation
		}
		if in.ServingSeq != prev.ServingSeq {
			return in.ServingSeq > prev.ServingSeq
		}
	}
	return false
}
