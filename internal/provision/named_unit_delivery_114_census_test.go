package provision

// Record-write census entries for named-unit config delivery (#114 on
// main, branch named-unit-delivery-114), layered on
// regionalDomains447WriteCensusInventory (main's newest at a8b52609, after
// the merge of main into the branch).
// Reviewed by the branch author; PROPOSED-named-unit-delivery-114, for the
// same independent reviewer as the root-read card
// (docs/superpowers/notes/census-proposal-named-unit-delivery-114.md).
//
// Re-pinned:
//   - runRouteHibernate (cli): hibernateRail refuses hibernation on a row
//     that names a unit, before the daemon check (#114 spec §3.1, codex
//     R3-5); a refusal before the write, the record-key site unchanged.
//
// No new record write: the branch's root pass writes /etc/carlos/apps and
// /etc/systemd/system/<unit>.d, never a record.
func namedUnitDelivery114WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), regionalDomains447WriteCensusInventory()...)
	replacements := []censusEntry{
		{"cli.go", "runRouteHibernate", "key-site", "key:SidecarManifestKey", "48565b382ceb8a48814fdaac42260a8a05c599ced7ecb356e9d2cf7d067168f2"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("named-unit-delivery-114 re-pins an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
