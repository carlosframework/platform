package provision

// Record-write census entries for devbox mode (#474, branch
// design-devbox-mode), layered on consoleProtectionTabWriteCensusInventory
// (main's newest at b4d8db83). Reviewed by the branch author
// against the source; the census approval is recorded on #280 with the
// root-read card (docs/superpowers/notes/census-proposal-devbox-mode.md).
//
// One re-pin, no class or kinds change:
//   - main.go main (key-site): dispatches the new `carlos devbox` verb
//     (case "devbox": runDevbox(args)); its instances and sidecars literals
//     are unchanged. It writes no record.
//
// Five new units, all nonrecord. internal/devbox's Links is devbox's own
// owner store: links.json in the devbox service's private data dir
// (runDevboxServe opens dataDir/links.json), written by temp file, fsync,
// rename and directory fsync. It is not an objstore, names no record key
// and no record path, and never reaches the deployment bucket. The
// registrar's other writes are to this box's local registry
// (Registry.UpsertUnlessRootfs, Registry.Delete), which the census does not
// match and which are not records either.
//   - internal/devbox/links.go Links.Put: the store's own Put, replacing
//     the link of that name in links.json.
//   - internal/devbox/registrar.go Registrar.restoreLink: rolls back a
//     failed share by Links.Put of the earlier link (or Links.Delete).
//   - internal/devbox/registrar.go Registrar.serveShareLive: Links.Put of
//     the new live link, then the local registry row.
//   - internal/devbox/registrar.go Registrar.serveShareFolder: Links.Put of
//     the new folder link, then the snapshot swap and the local registry
//     row.
//   - internal/devbox/registrar.go Registrar.undoUnshare: puts the link
//     back with Links.Put after an unsynced Links.Delete, then the local
//     registry row.
func devboxModeWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), consoleProtectionTabWriteCensusInventory()...)
	repins := []censusEntry{
		// devbox mode: the `carlos devbox` dispatch; the same literals.
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "0b32028ee730fcbd13f135cbcee2d45393c0a42b0b3ed60abf8a4075343f7450"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("devbox-mode re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("devbox-mode re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	added := []censusEntry{
		// Devbox's own owner store: replaces a link in links.json (temp file, fsync, rename) in the service's private data dir; no record key, no bucket.
		{"internal/devbox/links.go", "Links.Put", "nonrecord", "def:Put", "9488356a3202404a9f84eee9a7412c92a6aca1ea93ccf95d7f11510748284b1a"},
		// Rolls a failed share back with Links.Put (or Delete) on devbox's links.json; no record key, no bucket.
		{"internal/devbox/registrar.go", "Registrar.restoreLink", "nonrecord", "sel:Put", "75797d1ae897357abe9924c6f1dbedc298970deba926ce1af72693f5de3e6e5b"},
		// Links.Put of a live link in devbox's links.json, then this box's local registry row (UpsertUnlessRootfs); no record key, no bucket.
		{"internal/devbox/registrar.go", "Registrar.serveShareLive", "nonrecord", "sel:Put", "a3397fb5e2727304b6fee7ac932960314ec4b3529c73ec7bc8de0eb311287bbb"},
		// Puts the link back in devbox's links.json after an unsynced delete, then the local registry row; no record key, no bucket.
		{"internal/devbox/registrar.go", "Registrar.undoUnshare", "nonrecord", "sel:Put", "46544028be2cfac0439ff6a8c35fb702266d609653d382867cc6e0846dc4934f"},
		// Links.Put of a folder link in devbox's links.json, then the spool swap and the local registry row; no record key, no bucket.
		{"internal/devbox/registrar.go", "Registrar.serveShareFolder", "nonrecord", "sel:Put", "5997a8533d8b9fac76cedb071a4e26136fb0ad7e927ac7ff35b6a8be90628034"},
	}
	for _, a := range added {
		for _, e := range entries {
			if e.File == a.File && e.Unit == a.Unit {
				panic("devbox-mode addition of an already listed unit " + a.File + ":" + a.Unit)
			}
		}
		entries = append(entries, a)
	}
	return entries
}
