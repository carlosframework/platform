package provision

// secH4MemberDoorsWriteCensusInventory is the record-write census for branch
// sec-h4-member-doors, layered on s3Polling3WriteCensusInventory
// (main's newest; the inventory TestPlan9B8RecordWriteCensus used before this layer). Two
// console units are re-pinned; class and kinds are unchanged, no unit is
// added or moved:
//
//   - Server.handleAPIDomainAttach: apiOwnerOnly runs after domainsGate,
//     before any write. Still key-site, lit:instances.
//   - Server.handleAPIInstanceUpdate: a non-owner's gate:"" is refused
//     (apiOwnerOnly) before the write. Still record-writer, key:UpdateRecord.
func secH4MemberDoorsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), s3Polling3WriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/apidomains.go", "Server.handleAPIDomainAttach", "key-site", "lit:instances", "e0ca35fb3ce6c70c710342af322aff219dff05bc89b98db32f3a40198a11964e"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "cf112a7ad9622435b35ad06cb1ba5bda9f199eee5481973ed48f2db225347996"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("sec-h4-member-doors census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("sec-h4-member-doors census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
