package layout

import (
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/provision"
)

// HostsFromBoxListing maps a box's data-directory listing to the hostnames
// whose data it holds (nearest-region never-reuse spec §3 source 3, plan
// Task 6). Paths are relative to the data directory (find <dir> -maxdepth
// 3). It is pure, and here because this package owns the directory's names.
//
//   - A flat top-level name is a host's when it is the host or the host
//     plus a "." or "-" and more (belongsTo's rule): every host-like prefix
//     ending at such a boundary is marked, because an app may name its
//     files from its database path. A name with one of the platform's own
//     suffixes also marks its stem, and is the box's own (registry.db) when
//     its stem has no dot. A name with a dot that yields no valid hostname
//     is unmapped: nothing is normalised.
//   - instances/<id>/ and .instances/<id>/ map to <id>, or for a hashed id
//     ("_" + prefix + hash, provision.InstanceID) to the full host a file
//     inside names; a hashed id with none is unmapped. The readiness
//     probe's own directory (instancectl.ProbeDirName) is the box's and
//     skipped, by that exact name only.
//   - .offline-moves/<host>/ maps to <host>, or is unmapped.
//   - An offline move's parked or staged entry (.mvpark-, .mvstage-,
//     pubclass.IsMoveArtifact) and everything beneath it is skipped: it
//     names no host, and its children are one host's files.
//   - Any other hidden entry (.parked/<hash>/<host>/, .moves/, .hostexec/
//     and the like) marks every host-like segment of its path, after the
//     platform's .activator-, .journal- and .seed- prefixes; it is never
//     unmapped.
//
// Names that are neither host-like nor dotted (static/, versions/) are the
// box's own and skipped.
func HostsFromBoxListing(paths []string) (hosts, unmapped []string) {
	hs, um := map[string]bool{}, map[string]bool{}
	hashed := map[string][]string{} // "<root>/<id>" -> inner names
	for _, p := range paths {
		p = strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/")
		if p == "" || p == "." {
			continue
		}
		segs := strings.Split(p, "/")
		switch segs[0] {
		case "instances", RawInstancesDir:
			if len(segs) < 2 {
				continue
			}
			id := segs[1]
			// The readiness probe's own directory (made at bootstrap,
			// internal/host/bootstrap.go), and whatever the probe leaves in
			// it, is the box's. Only that exact name: no host can have it.
			if id == instancectl.ProbeDirName {
				continue
			}
			if strings.HasPrefix(id, "_") {
				dir := segs[0] + "/" + id
				if _, seen := hashed[dir]; !seen {
					hashed[dir] = nil
				}
				if len(segs) >= 3 {
					hashed[dir] = append(hashed[dir], segs[2])
				}
				continue
			}
			if controlname.ValidHostShape(id) {
				hs[id] = true
			} else {
				um[segs[0]+"/"+id] = true
			}
		case ".offline-moves":
			if len(segs) < 2 {
				continue
			}
			if controlname.ValidHostShape(segs[1]) {
				hs[segs[1]] = true
			} else {
				um[segs[0]+"/"+segs[1]] = true
			}
		default:
			// An offline move's own entries (pubclass.IsMoveArtifact):
			// what is inside one is a copy of the host it parked or staged
			// for, so no segment beneath it names a host.
			if pubclass.IsMoveArtifact(segs[0]) {
				continue
			}
			if strings.HasPrefix(segs[0], ".") && !strings.HasPrefix(segs[0], ".activator-") {
				for _, seg := range segs {
					for _, h := range hiddenSegmentHosts(seg) {
						hs[h] = true
					}
				}
				continue
			}
			found, malformed := flatNameHosts(segs[0])
			for _, h := range found {
				hs[h] = true
			}
			if malformed {
				um[segs[0]] = true
			}
		}
	}
	for dir, names := range hashed {
		_, id, _ := strings.Cut(dir, "/")
		found := false
		for _, name := range names {
			hosts, _ := flatNameHosts(name)
			for _, h := range hosts {
				if provision.InstanceID(h) == id {
					hs[h] = true
					found = true
				}
			}
		}
		if !found {
			um[dir] = true
		}
	}
	return provision.SortedKeys(hs), provision.SortedKeys(um)
}

// listingHostLike is a name that can be a served hostname: a valid shape
// with a dot in it.
func listingHostLike(x string) bool { return strings.Contains(x, ".") && controlname.ValidHostShape(x) }

// flatNameHosts is every host a flat top-level name may belong to, and
// whether it looks like a host's (it has a dot) yet names none. A name with
// one of the platform's suffixes names its stem, and still every host-like
// prefix too: shop.example.com.backup.db is the host
// shop.example.com.backup's database by its shape, and shop.example.com's
// file by belongsTo's rule, so both are marked. Its stem decides
// malformed: registry.db is the box's own, not a host's, and a dotted stem
// that is no valid hostname (shop.example.com..db) is unmapped whatever its
// prefixes name.
func flatNameHosts(name string) (hosts []string, malformed bool) {
	name = strings.TrimPrefix(name, ".activator-")
	stem, fixed := name, false
	for _, suffix := range pubclass.FixedSuffixes {
		if x, ok := strings.CutSuffix(name, suffix); ok && x != "" {
			if strings.Contains(x, ".") && !listingHostLike(x) {
				return nil, true
			}
			stem, fixed = x, true
			break
		}
	}
	for i := len(stem); i > 0; i-- {
		if i < len(stem) && stem[i] != '.' && stem[i] != '-' {
			continue
		}
		if x := stem[:i]; listingHostLike(x) && !slices.Contains(hosts, x) {
			hosts = append(hosts, x)
		}
	}
	return hosts, !fixed && len(hosts) == 0 && strings.Contains(name, ".")
}

// hiddenSegmentHosts is the hosts one segment of a hidden entry's path
// names, never malformed: a hidden entry's layout is not this mapper's to
// judge.
func hiddenSegmentHosts(seg string) []string {
	for _, prefix := range []string{".activator-", ".journal-", ".seed-"} {
		seg = strings.TrimPrefix(seg, prefix)
	}
	if strings.HasPrefix(seg, ".") {
		return nil
	}
	hosts, _ := flatNameHosts(seg)
	return hosts
}
