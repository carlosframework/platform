package provision

// plan14ClaimStep6ArtifactsWriteCensusInventory is the record-write
// inventory with claims run's putAttempts.Put (fix round 1, F4), ruled
// nonrecord as census-ruling-claim-step6-artifacts-fix1 (platform-1e,
// 2026-10-18; docs/superpowers/notes/census-proposal-claim-step6-artifacts.md).
//
// putAttempts wraps the store that claims run hands sign-policy and
// publish-identity, only to record that a write was attempted, so a failed
// phase keeps its reserved --out file once the bucket may have changed. It
// adds no key, etag or body: every Put it passes on comes from the runner's
// checkedStore, whose allow-list admits only the phase's identity key.
// Hence nonrecord.
func plan14ClaimStep6ArtifactsWriteCensusInventory() []censusEntry {
	return append(plan14BoxPublishRecordWriteCensusInventory(), censusEntry{
		"internal/host/activation_artifacts_linux.go", "putAttempts.Put", "nonrecord", "def:Put,sel:Put", "0c8bbda8e6f648b10ab1ec26bc3155c9c1755e11f4e7133e4dedd32f06c8b848",
	})
}
