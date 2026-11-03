package provision

// Devbox identity (#486 A, Task 6) record-write claims, layered on the
// inventory at 9ca74dd0. These are the author's source classifications;
// the independent reviewer gives the census verdict separately.
// See docs/superpowers/notes/census-proposal-devbox-identity.md.
//
// All four units run in the carlos-devbox service account, not root. Handler
// obtains the caller UID from ConnContext/SO_PEERCRED, and each share calls
// claim under the registrar mutex before persisting a link. Links.Put writes
// the service's own links.json via commitLocked/write (0600 temporary file,
// fsync, rename, directory fsync). The other writes are local registry rows
// and, for folders, the local spool. None constructs a deployment record key
// or writes to an object store, so each remains nonrecord.
func devboxIdentityWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessReplicasWriteCensusInventory()...)
	repins := []censusEntry{
		// #486 A: clone Allow before storing the link so callers cannot mutate
		// the saved list through an alias. Same local links.json Put and commit.
		{"internal/devbox/links.go", "Links.Put", "nonrecord", "def:Put", "aded1d9f65b5d02e4646d3ddab41042e5d9b6aaaa747f2132c96891d11940fd8"},
		// #486 A: validate JSON Allow and replace it on the live link. Same
		// owner claim, Links.Put, local UpsertUnlessRootfs and rollback; the
		// response now filters allow names by caller UID.
		{"internal/devbox/registrar.go", "Registrar.serveShareLive", "nonrecord", "sel:Put", "1c7a4ee89befbe125f16b8e846270b6be2007f42f2dffb053f5aa60f5d401141"},
		// #486 A: strictly parse the query and validate repeated allow values
		// before the archive upload. Put the new allow list in links.json;
		// preserve the upload/spool limits, owner claim, snapshot swap, local
		// UpsertUnlessRootfs and rollback. Return owner-filtered allow names.
		{"internal/devbox/registrar.go", "Registrar.serveShareFolder", "nonrecord", "sel:Put", "dce50fcab6a2b64a712d58a6f236cdf19ec6264ce7bccba96116ab94c1a81d58"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("devbox-identity re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("devbox-identity re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	added := []censusEntry{
		// #486 A: the new socket share validates name/allow, checks a direct
		// child socket's inode owner and connected peer UID, then claims the
		// name and Puts the socket link/allow list in local links.json. The
		// local socket route uses UpsertUnlessRootfs, with link rollback on
		// failure and old folder spool cleanup only after success. No bucket.
		{"internal/devbox/registrar.go", "Registrar.serveShareSocket", "nonrecord", "sel:Put", "b3389aa29c77785657375b60208aac3ac4a086baf9b2c24be4d7d6d98e12791c"},
	}
	for _, a := range added {
		for _, e := range entries {
			if e.File == a.File && e.Unit == a.Unit {
				panic("devbox-identity addition of an already listed unit " + a.File + ":" + a.Unit)
			}
		}
		entries = append(entries, a)
	}
	return entries
}
