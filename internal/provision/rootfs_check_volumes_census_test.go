package provision

// Record-write census entries for the ship --check data volume fix (#366,
// branch rootfs-check-volumes), layered on fleetSecretsKeyWriteCensusInventory
// (main's newest at the branch's base 1fa2a99b). Reviewed by the branch
// author against the source; the census approval is recorded on #280 with
// the root-read card
// (docs/superpowers/notes/census-proposal-rootfs-check-volumes.md).
//
// One re-pin, no new unit:
//   - main.go main (key-site): dispatches __rootfs-check-prepare, the
//     carlos ship --check verb that makes the check's data volume its user's
//     inside a container on the person's machine, beside
//     __rootfs-check-probe and before the command switch; its instances and
//     sidecars literals are unchanged. It writes no record.
func rootfsCheckVolumesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetSecretsKeyWriteCensusInventory()...)
	repins := []censusEntry{
		// rootfs-check-volumes: the __rootfs-check-prepare dispatch beside __rootfs-check-probe; the same literals.
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "9ce797683088785d55882487096e45cdbbd664fc692ccfe67c4eaea76c1be863"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("rootfs-check-volumes re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("rootfs-check-volumes re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
