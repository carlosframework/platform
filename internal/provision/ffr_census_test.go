package provision

// ffrWriteCensusInventory is the fleet-first-reconcile-speed branch's review
// of the record-write census (plan 2026-11-15-fleet-first-reconcile), layered
// on omrRunWriteCensusInventory. Self-review; the independent #280 verdict is
// the reviewer's.
//
// No record write is added and no class or kind changes elsewhere. Two new
// units, both in the agent's startup timing wrapper (internal/host
// startuptiming.go), which counts and times deployment store calls for the
// first pass after an agent start:
//   - opCountingStore.Put and dirCountingStore.PutFrom: pure pass-through
//     forwarders to the store they wrap, with the caller's own key, body and
//     condition, unchanged. They write exactly what their caller writes and
//     nothing else, so they are record-transport, like prefixStore.Put and
//     snapStore.PutFrom.
//
// sec-console-csrf-derive re-pins five existing console units whose only
// change is the CSRF check (subtle.ConstantTimeCompare on r.FormValue("csrf")
// becomes csrfFormOK) and, in handleBrowserRestart and handleInstanceRetry,
// the confirm card's csrf field (raw becomes csrfToken(raw)). Which records
// they write, and how, is unchanged; class and kinds are as before.
//
// sec-h4-member-doors re-pins three console units whose only change is an
// owner gate before any write (security hunt H4-M7, H4-M12):
// handleAPIDomainAttach calls apiOwnerOnly after domainsGate;
// handleAPIInstanceUpdate refuses a non-owner's gate:"" (apiOwnerOnly);
// handleAppGate refuses a member's clear (404) and asks requireFreshAuth
// before a clear's write. Which records they write, and how, is unchanged;
// class and kinds are as before.
func ffrWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), omrRunWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/host/startuptiming.go", "opCountingStore.Put", "record-transport", "def:Put,sel:Put", "3c40a2e5877b6d0bc189d8d5bf1229d7eafd08dd70655773f1ea9ff75c62ebc5"},
		{"internal/host/startuptiming.go", "dirCountingStore.PutFrom", "record-transport", "def:PutFrom,sel:PutFrom", "90b82a86936f37c9dd53d3afd6c5d9ebbaab9df6e8d2b883a69dcf52a125b2fc"},
		{"internal/console/appsettings.go", "Server.handleAppGate", "record-writer", "key:UpdateRecord", "262bf3d96c9b9236c735122c5a2f1e43bc28e515ab6178da5424e1307ef976b0"},
		{"internal/console/apidomains.go", "Server.handleAPIDomainAttach", "key-site", "lit:instances", "10b12e14c4a2d26d767d0b6c4d81f0245e67c47dd974d392f856d452dfb9e74e"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "2ba3c3eab8f66a3902d8c9634e2f33bac640384cdf8a1dd92a2e402342cd8ae4"},
		{"internal/console/appsettings.go", "Server.handleAppRateLimit", "record-writer", "key:UpdateRecord", "9e34ff9f2347c591ce0b4668b385b2edd4c2d8dd2a3a535a870becdc33842516"},
		{"internal/console/browserrestart.go", "Server.handleBrowserRestart", "key-site", "lit:instances", "d1f4000a3212a5124bafb0c1275228b1648bf6cf4cefe8ba27fcace6ad03534e"},
		{"internal/console/browserretry.go", "Server.handleInstanceRetry", "key-site", "lit:instances", "871e5a4672eedc5bd8b80b42ed34e424b3031adde25f1b779125e8b5eca28658"},
		{"internal/console/browserupdates.go", "Server.updatesFormGate", "key-site", "lit:instances", "6d15e442848429a6fb8ab398673af68b9fb67b8a9e6edd6765562c62e57154d6"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			entries = append(entries, r)
		}
	}
	return entries
}
