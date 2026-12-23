package provision

// leaseUnusableBackupWriteCensusInventory is the record-write census for
// branch lease-unusable-backup-stays-stopped (#2053), layered on
// appTLSCertWriteCensusInventory, main's newest. Reviewed by the
// branch author against the source; the approval is recorded on #280 with
// the root-read card
// (docs/superpowers/notes/census-proposal-lease-unusable-backup-stays-stopped.md).
// No record field and no record writer is new, and no class or kinds change.
// Round 9 adds a file per host owed a page under .unrestorable-paged/owed/
// (activator.writeOwedFile, safefile.WriteFile in the agent's own data
// directory): no Put, record key or record literal, so not a unit here, and
// it lives under a platform name already listed, so platformNames is not
// re-pinned for it:
//   - internal/layout/extras.go var platformNames (key-site), re-pinned:
//     two more platform names, activator.UnrestorablePagedDir
//     (".unrestorable-paged", when each host's unrestorable-backup page was
//     last delivered, one stamp file per host named by a hash of the host)
//     and activator.PromoteProofDir (".promote-proof", a staged copy's
//     trial restore before it is promoted, one file per host while it is
//     proven; removal is attempted on every return, and the boot sweep
//     clears any a failed removal or a crash leaves), so UnattributedEntries never reports
//     them. Both are directories in the agent's own data directory, not
//     records. The same "instances" literal, a directory name: still
//     key-site.
//   - internal/lease/mirror.go MirrorPrefixKeep (versioned-transport) moved
//     whole to mirrorPrefix (review round 5): MirrorPrefixKeep and the new
//     MirrorPrefixPromote are one-line wrappers that call it, with promote
//     false and true, and neither holds a write site. mirrorPrefix is the
//     former body with one addition: in promote mode, a round with a copy
//     deferred because its source changed saves its receipts
//     (receiptLedger.save, unchanged) and returns ErrPromotionIncomplete
//     before the delete phase. Promote mode writes the same copies (Copy or
//     CopyVersioned, onto the destination prefix only) and saves receipts
//     the same way, though a deferred promotion returns before the receipt
//     prune, so it can keep a receipt an ordinary round would drop (the
//     production promotion passes no receipts); it can only skip the
//     deletes, never add a write. Still
//     versioned-transport, sel:CopyVersioned, under the new unit name.
func leaseUnusableBackupWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), appTLSCertWriteCensusInventory()...)
	repins := map[[2]string]string{
		{"internal/layout/extras.go", "var platformNames"}: "2adfedb2841b69a4916b175ed6568e973fe44d4220b6357c3c415a60c4994d38",
	}
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("lease-unusable-backup-stays-stopped re-pins an unlisted unit")
	}
	// moves: a unit whose body moved whole under another name, keeping
	// its class and site kinds.
	moves := []struct {
		from string
		to   censusEntry
	}{
		{"MirrorPrefixKeep", censusEntry{"internal/lease/mirror.go", "mirrorPrefix", "versioned-transport", "sel:CopyVersioned", "d43d202e9480b9287582c22d92b0649f05a0a4621eb9c71993e4e52ce57bfc64"}},
	}
	for _, m := range moves {
		found := false
		for i, e := range entries {
			if e.File == m.to.File && e.Unit == m.from {
				if e.Class != m.to.Class || e.Kinds != m.to.Kinds {
					panic("lease-unusable-backup-stays-stopped move changes the class or kinds of " + e.File + ":" + e.Unit)
				}
				entries[i], found = m.to, true
			}
		}
		if !found {
			panic("lease-unusable-backup-stays-stopped move of an unlisted unit " + m.to.File + ":" + m.from)
		}
	}
	return entries
}
