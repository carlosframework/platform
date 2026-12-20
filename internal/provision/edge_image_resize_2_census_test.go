package provision

// edgeImageResize2WriteCensusInventory is the record-write census for branch
// edge-image-resize-2 (edge image resizing, plan 2: the image helper),
// layered on importConfigEnvWriteCensusInventory, main's newest. Reviewed by the branch
// author against the source.
//
// No record field and no record writer is new.
//
// New, no record: Server.mirrorImageHelper copies a release's image helper
// into the deployment bucket under imagehelper.ObjectKey(platform, sha256),
// the key boxes fetch it by, after checking its bytes against the release's
// signed checksum list. It Puts that one object, as the console's other
// system artifacts are mirrored, and leaves an object already holding those
// bytes alone.
//
// Re-pinned, kinds and class unchanged: bootstrapWithGroup keeps the image
// helper's slot count when it refuses the box's other instance-control
// settings (one assignment). tmpfilesConf gains the line that makes the
// helper socket's directory, /run/carlos-image, root's; claimBoundTemplate
// hides that directory from a claim-bound instance (InaccessiblePaths).
// None of them writes a record.
func edgeImageResize2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), importConfigEnvWriteCensusInventory()...)
	repins := map[[2]string]string{
		{"internal/host/bootstrap.go", "bootstrapWithGroup"}:                "2e624daabcf7e1782ec60717a56f4b5bf33a64c72a9eeb3ca5b93b6cc205cc17",
		{"internal/host/bootstrap.go", "const tmpfilesConf"}:                "7a1cae3cd8732d1b8cc39b62a69190143135f62a97631181b69bac9f9bdcd8ee",
		{"internal/host/claimunit_template.go", "const claimBoundTemplate"}: "1b7d8c9dfd7a77bca0d1240ef6e2111acc970a4ef8f8a42c574bf1ce4aeaf929",
	}
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("edge-image-resize-2 re-pins an unlisted unit")
	}
	return append(entries,
		censusEntry{"internal/console/imagehelpermirror.go", "Server.mirrorImageHelper", "nonrecord", "sel:Put", "fbf5d3c2a0f3451773eea9696c0684dcc076ab55c96f1adadc6513f21328609d"},
	)
}
