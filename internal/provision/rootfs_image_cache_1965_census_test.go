package provision

// rootfsImageCache1965WriteCensusInventory is the record-write census for
// branch rootfs-image-cache (discussion #1965: a rootfs image is read
// through the page cache), layered on
// hostsCheckPending1952WriteCensusInventory. Reviewed by the branch author
// against the source. No record write is added, moved or reclassified.
//
// One key-site is re-pinned, class and kinds unchanged (lit:instances, the
// same literal paths): tmpfilesConf gains two constant lines, the directory
// /etc/systemd/system.conf.d and the drop-in in it that turns direct I/O
// off for the loop devices PID 1's executor sets up.
func rootfsImageCache1965WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), hostsCheckPending1952WriteCensusInventory()...)
	for i, e := range entries {
		if e.File == "internal/host/bootstrap.go" && e.Unit == "const tmpfilesConf" {
			entries[i].Digest = "1150f31bbfa67485f1f0b8af65a8218f24ec9eb8455dc1ef12c2b4569aaafa4c"
			return entries
		}
	}
	panic("rootfs-image-cache: tmpfilesConf is not in the census it is layered on")
}
