package provision

// Record-write census entries for rootfs apps Plan 2 (box isolation),
// layered on plans4dWriteCensusInventory (main's newest at the merge
// of origin/main 542ad2c1). Reviewed by the branch author; PROPOSED, the
// census owner rules on #280 (census-ruling-rootfs-apps-2).
//
// Every site here is a key-site whose one kind is lit:instances, the
// "instances" path component of an instance's own directories on a box;
// none writes an instance or sidecar record, and none names a bucket key.
//
// Moved (the unit that held the literal no longer has a write site):
//   - gen.go GenDropIn -> hostMountLines: the Slice=, BindPaths=,
//     ReadWritePaths= and WorkingDirectory= lines of a per-start drop-in
//     (/data/instances/<iid>, /run/carlos/instances/<iid>), moved unchanged
//     so the binary gen, rootfs gen and worker drop-ins share them (Task 5).
//   - exit.go RunExit -> parseExitArgs: instance-exit's flag parsing, whose
//     -run-dir usage text names instances/<id>; it now takes --rootfs and
//     the worker role (Task 6). RunExit writes the same exit record.
//   - probe.go runChecks -> ownTreesCheck and symlinkChecks: the data-tree,
//     run-tree, symlink-eloop and nosymfollow lines, moved unchanged so
//     both probes share them (Task 7).
//
// New:
//   - exec_rootfs.go execRootfsLaunch: the trampoline's rootfs launch reads
//     the tenant launch file in <data dir>/instances/<iid> (instancefs.ReadBeneath),
//     as execLaunch does (Task 6).
//   - probe_rootfs.go foreignInstance: the rootfs probe's
//     mounts-allowlisted line refuses a mount naming "instances" or
//     the raw dot-prefixed alias (layout.RawInstancesDir, since the merge
//     prep: the probe spells it no more) followed by anything but the
//     probe's own directory; it
//     compares path components and writes nothing (Task 7).
func rootfsApps2WriteCensusInventory() []censusEntry {
	moved := map[string]bool{
		"internal/instancectl/gen.go:GenDropIn":    true,
		"internal/instanceexec/exit.go:RunExit":    true,
		"internal/instanceexec/probe.go:runChecks": true,
	}
	var entries []censusEntry
	for _, e := range plans4dWriteCensusInventory() {
		if moved[e.File+":"+e.Unit] {
			delete(moved, e.File+":"+e.Unit)
			continue
		}
		entries = append(entries, e)
	}
	if len(moved) != 0 {
		panic("rootfs-apps-2 moves an unlisted record-write unit")
	}
	return append(entries,
		censusEntry{"internal/instancectl/gen.go", "hostMountLines", "key-site", "lit:instances", "cead9b0cf129801e93100b0b0d9e483fd9baec3b9685e65a2617e974a74c0b5a"},
		censusEntry{"internal/instanceexec/exit.go", "parseExitArgs", "key-site", "lit:instances", "fa4b37d7203a51f29f7783aa741cfee2210c42a32c2a664b1bb8a23afeda958e"},
		censusEntry{"internal/instanceexec/probe.go", "ownTreesCheck", "key-site", "lit:instances", "b185ad889c0b7661b1dac7c85c7d5ff7fb5bd2596c4a44d67867c9aa64ea8b8a"},
		censusEntry{"internal/instanceexec/probe.go", "symlinkChecks", "key-site", "lit:instances", "ae6456ea50d360fc3c6967d8e9b7bcb0523e93365674e3c4c292ff2698110ced"},
		// Re-digested for rootfs-default-home (census-ruling-rootfs-default-home, 2026-11-01): the merged env passes through withDefaultHome (HOME=/tmp when no entry names HOME). Same single ReadBeneath of the tenant launch file under instances/<iid>; no write.
		censusEntry{"internal/instanceexec/exec_rootfs.go", "execRootfsLaunch", "key-site", "lit:instances", "6c16958b78174f2c5f58a6ce7b3d8edbe77df4d2cdef0f7505a66546d2f414b9"},
		censusEntry{"internal/instanceexec/probe_rootfs.go", "foreignInstance", "key-site", "lit:instances", "c4d5b15bdef79937583a9b149d8dc971af6be15b8b161c5083719c9ce6825568"},
	)
}
