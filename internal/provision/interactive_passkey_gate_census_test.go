package provision

// interactivePasskeyGateWriteCensusInventory is the interactive passkey
// gate's review of the record-write census (feat/interactive-approve; spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md).
// None of the four units gains a record write: kinds and class unchanged,
// only the digests move.
//
//   - Server.endWrites (internal/console/apiinteractive.go): the record
//     write is unchanged (SetRecordInteractive with InteractiveClear of the
//     session's own id, conflict and not-found still tolerated, then the
//     grant delete). Only its audit call changes, auditInteractiveEnd to
//     auditInteractiveEndAt, which adds when the box attached to the end
//     row's detail: a console activity row, not a record.
//   - Server.finishDemoClaimAbort (internal/console/demo_claim_transfer.go):
//     after the abort deletes the target's apps row, the same SQL
//     transaction calls forgetDeadLifetimesTx, which deletes the
//     interactive_policies rows and cancels the live session_approvals rows
//     of lifetimes no apps row holds any more. Console SQL only; the purge
//     still excludes record keys (key:IsRecordKey unchanged).
//   - var routeDecls (internal/console/routedecls.go): five new route
//     declarations, GET and POST /sessions/approve (the approve page), GET
//     /api/cli/apps/{account}/{app}/interactive (the policy read) and GET
//     and DELETE .../interactive/approvals/{id} (a settings approval's poll
//     and cancel). Route patterns, never record keys; the table's
//     instances/sidecars literals are the existing declarations'.
//   - var linkedPolicies (internal/console/linkedpolicy.go): the three new
//     CLI routes, each linkedRefuse. Route patterns, never record keys.
func interactivePasskeyGateWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), memberRolesWriteCensusInventory()...)
	reviewed := []censusEntry{
		{"internal/console/apiinteractive.go", "Server.endWrites", "record-writer", "key:SetRecordInteractive", "305d401066459a407c0ee048645bb50afb5ed6c972fcf572263688e9085fba1e"},
		{"internal/console/demo_claim_transfer.go", "Server.finishDemoClaimAbort", "key-site", "key:IsRecordKey", "18e19c5d506ceb4ba6599e4e9b80503bf7670cd2e6198d36a45c1b45bc4daa00"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "dc0534c6c855b3f6785bb38736d5be0f8b9e09152d11240298e7c23c002dea86"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "cc50f0637bbe6004d75094b4101f19e5535a2f74f7a5e691dd068d233089dc36"},
	}
	for _, r := range reviewed {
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
