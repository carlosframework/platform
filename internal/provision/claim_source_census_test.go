package provision

// The source PUT is create-only at the validated reserved target's
// source/claims/<operation>/source.tar.gz key. It never writes an instance
// record. The route registries add person-only source GET doors and retain
// their existing instance/sidecar registrations. These are author
// classifications; Opus approved them on #280 (tip 08bf8193). NewServer's
// digest was re-pinned after 0d64f55f, whose only change there registers the
// browser source door under the named handleBrowserAppSource (same wrapper).
func claimSourceWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), regionHAG2FixesWriteCensusInventory()...)
	for _, next := range []censusEntry{
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "0a4379408122d8252e77f108c512c537fea272b830315a5d61354f6e57ce6151"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "e47072fc65d5a2ac941b2e19debec95cd9f906a1dd4924918342cdea6c6adbaa"},
		{"internal/console/app_source.go", "Server.copyDemoClaimSource", "nonrecord", "sel:Put", "d4f17ca3c5009fbef5c419ad5335178868361a409426a861b66180b6e733f36e"},
	} {
		found := false
		for i, old := range entries {
			if old.File == next.File && old.Unit == next.Unit {
				entries[i] = next
				found = true
				break
			}
		}
		if !found {
			entries = append(entries, next)
		}
	}
	return entries
}
