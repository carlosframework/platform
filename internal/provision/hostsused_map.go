package provision

import (
	"sort"
	"strings"
)

// The inventory's listing-to-hostname mapping (nearest-region never-reuse,
// spec §3 sources 2 and 3, plan Task 6). Pure: an adapter lists a data
// bucket's current objects or a box's data directory, and these functions
// say which hostnames that data belongs to. A box's data directory is
// mapped by layout.HostsFromBoxListing, beside the layout that owns its
// names. Nothing is normalised: a name
// ValidHostShape refuses (uppercase, a trailing dot, an empty label) maps to
// no hostname. An entry that should name a hostname and does not is
// returned unmapped, and the inventory refuses to complete while any
// remains. Each result is sorted and has no duplicates.

// HostsFromBucketListing maps a data bucket's object keys:
// <replicaPrefix>/<host>/..., moves/<host>/..., moves/@offline/<host>/...
// and seeds/<host>/.... moves/@lanes/... is no hostname's data and is
// skipped. Any other key is unmapped. replicaPrefix is the box's configured
// prefix (activator.Config.Prefix); "" puts replicas at the bucket's top
// level, where any key outside moves/ and seeds/ is a replica.
func HostsFromBucketListing(replicaPrefix string, keys []string) (hosts, unmapped []string) {
	rp := strings.Trim(replicaPrefix, "/")
	hs, um := map[string]bool{}, map[string]bool{}
	for _, key := range keys {
		host, ok, skip := bucketKeyHost(rp, key)
		switch {
		case skip:
		case ok:
			hs[host] = true
		default:
			um[key] = true
		}
	}
	return SortedKeys(hs), SortedKeys(um)
}

func bucketKeyHost(rp, key string) (host string, ok, skip bool) {
	segAfter := func(prefix string) (string, bool) {
		rest, found := strings.CutPrefix(key, prefix)
		if !found {
			return "", false
		}
		seg, _, _ := strings.Cut(rest, "/")
		return seg, true
	}
	if strings.HasPrefix(key, "moves/@lanes/") {
		return "", false, true
	}
	if seg, found := segAfter("moves/@offline/"); found {
		return seg, ValidHostShape(seg), false
	}
	if seg, found := segAfter("moves/"); found {
		return seg, ValidHostShape(seg), false
	}
	if seg, found := segAfter("seeds/"); found {
		return seg, ValidHostShape(seg), false
	}
	if rp == "" {
		seg, _, _ := strings.Cut(key, "/")
		return seg, ValidHostShape(seg), false
	}
	if seg, found := segAfter(rp + "/"); found {
		return seg, ValidHostShape(seg), false
	}
	return "", false, false
}

// SortedKeys is m's keys, sorted.
func SortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TargetListing is one roster target's listing, one JSON line of the
// adapter's output (plan Task 6). Kind is "bucket" (Target is the bucket,
// Prefix the boxes' configured replica prefix, Entries its object keys) or
// "box" (Target is the box, Entries the data directory's paths). A listing
// that did not complete has OK false and says why in Error.
type TargetListing struct {
	Target  string   `json:"target"`
	Kind    string   `json:"kind"`
	Prefix  string   `json:"prefix,omitempty"`
	OK      bool     `json:"ok"`
	Error   string   `json:"error,omitempty"`
	Entries []string `json:"entries"`
}
