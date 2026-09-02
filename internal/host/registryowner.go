package host

import (
	"fmt"
	"log"
	"os"
	"os/user"
	"strconv"
	"strings"
)

// The registry is written by TWO users. `carlos agent` (carlos-edge.service)
// runs as serviceUser; every adoption-shaped pass — carlos-adopt,
// carlos-stage, carlos-restart, carlos-config-sync — runs as root, because a
// pass writes /opt/carlos and cycles units via systemctl. Both open
// /data/registry.db, and SQLite creates the database and its -wal/-shm
// sidecars owned by whoever got there first.
//
// On an established box the edge got there first, the files are carlos-owned,
// and root writing to them is fine. On a FRESH box it is a race that root can
// win: `carlos bootstrap` arms adopt's .path and .timer before the edge has
// ever started, so adopt can create the registry as root and leave the edge
// unable to start at all:
//
//	agent: open registry /data/registry.db: attempt to write a readonly database (8)
//
// systemd gives up after five restarts in three seconds, so the box then sits
// failed with no further attempts. All three region boxes brought up on
// 2026-08-31 landed exactly there (discussion #8).
//
// Two fences, because one is not enough:
//
//  1. bootstrap creates the file itself, before the units that could race for
//     it are armed (see bootstrap.go) — so root never gets to create it.
//  2. every root pass converges the ownership afterwards, below. Chowning by
//     hand once is NOT enough on a live box and the report says so: the armed
//     path/timer units fire again and re-create the sidecars as root in
//     between. Two of the three boxes needed the chown twice.

// chownRegistryToService leaves the registry and its WAL sidecars owned by
// serviceUser. It is a no-op unless this process is root: a pass running as
// the service user already creates everything with the right owner.
//
// Failures are logged, never fatal. An adoption pass that can read the
// registry has real work to do — releases to stage, units to cycle — and
// refusing to do it because a chown failed would turn a cosmetic problem into
// an outage. The next pass tries again.
func chownRegistryToService(path string) {
	// Geteuid reports -1 on platforms without the concept (the CLI
	// cross-compiles to windows), which takes the same early exit.
	if os.Geteuid() != 0 {
		return
	}
	u, err := user.Lookup(serviceUser)
	if err != nil {
		log.Printf("adopt: registry ownership: no %s user: %v", serviceUser, err)
		return
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return
	}
	for _, p := range registryFiles(path) {
		fi, err := os.Stat(p)
		if err != nil {
			// The -wal/-shm sidecars only exist while some connection is
			// open. Their absence is the normal state, not a problem.
			continue
		}
		if fuid, fgid, ok := fileOwner(fi); ok && fuid == uid && fgid == gid {
			continue
		}
		if err := os.Chown(p, uid, gid); err != nil {
			log.Printf("adopt: chown %s to %s: %v", p, serviceUser, err)
			continue
		}
		// Worth a line every time it fires: on a healthy box it never does,
		// so a run of these is the box telling you something armed root is
		// creating the registry ahead of the edge.
		log.Printf("adopt: %s was not owned by %s — fixed; the edge runs as %s and could not have written it", p, serviceUser, serviceUser)
	}
}

// registryFiles is the database and the two sidecars SQLite keeps beside it
// in WAL mode. Ownership has to cover all three: a carlos-owned database with
// a root-owned -wal is just as unwritable as a root-owned database.
func registryFiles(path string) []string {
	return []string{path, path + "-wal", path + "-shm"}
}

// registryOpenHint turns SQLite's words into the box's words.
//
// "attempt to write a readonly database (8)" is what the edge printed on all
// three boxes, and it sent the operator looking at disk space and mount
// options before file ownership — which is the actual cause every time so far,
// because the registry is the one file on the box two different users write.
// The hint names the owner it found, the owner it needs, and the command that
// fixes it. It returns "" for any other error, so a genuinely full disk still
// reads as itself.
func registryOpenHint(path string, err error) string {
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "readonly database") {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "the registry is not writable by this process (uid %d).", os.Geteuid())
	if fi, statErr := os.Stat(path); statErr == nil {
		if uid, gid, ok := fileOwner(fi); ok {
			owner := strconv.Itoa(uid)
			if u, lookupErr := user.LookupId(owner); lookupErr == nil {
				owner = u.Username
			}
			fmt.Fprintf(&b, " %s is owned by %s (uid %d, gid %d)", path, owner, uid, gid)
		}
	}
	fmt.Fprintf(&b, " — it and its -wal/-shm sidecars must be owned by %s, the user carlos-edge.service runs as."+
		" A root `carlos adopt` pass that reached the file before the edge did is the usual cause."+
		" Fix: chown %s:%s %s*", serviceUser, serviceUser, serviceUser, path)
	return b.String()
}
