package provision

// statelessReplicas4Task1WriteCensusInventory is stateless replicas Plan 4
// Task 1's review of the record-write census, layered on
// linkedDeploymentsSlice1WriteCensusInventory (main's layer, merged in;
// it was billingOverviewSpeedWriteCensusInventory). Self-review only; the
// independent #280 verdict is the controller's.
//
//   - Two new typed writers, both under WithAppMutation and the judged
//     updateRecord CAS with the replica_deploy field key, so no other
//     replica field can change in the same write:
//     SetRecordReplicaDeploy (swap transitions through replicas.NextDeploy;
//     rechecks lifetime, F8 proof, coordinator term and box, assignment
//     membership and revision on every CAS attempt) and
//     RequestRecordReplicaRetry (writes RetryOf on the record's own failed,
//     unknown or halted attempt; refuses while a permit is open).
//   - Their only callers are console handlers holding the app lock:
//     handleReplicaDeploy (withRecordLock after fleet identity and
//     assignment checks, as handleReplicaRelease) and
//     requestReplicaRetryLocked (withRecordLock for the host retry door,
//     beginCopiesMutation's app lock for promote --retry).
//   - SetRecordReplicaRelease: R9 new-attempt rule, R2 open-permit refusal,
//     writer-owned LastGood and RetryOf. Same CAS, keys and lock.
//   - SetRecordReplicaAssignment, HaltRecordReplicaDeploy: the active-swap
//     guard reads ReplicaSwapFrozen; halt keeps the phase and the permit.
//   - RecordReplicaRetired: field key replica_retired lets the retiring
//     box's stop proof resolve its own halted permit in the same write
//     (replicaFieldsFixed allows exactly assignment and deploy there).
//   - handleReplicaRelease, replicaCoordinatorStore.releaseState: pass the
//     begin's RetryOf through; no other change.
//   - prepareStateless: the ID selector moved after term acquisition; no
//     record write here. routeDecls: one /deploy route. replicaAction,
//     handleAPIInstanceList, handleInstanceRetry: reads and a refusal only.
//
// Fix round 1 (review r0 findings 1-4 as amended), self-review:
//   - RequestReplicaRetries is the arming half of an explicit retry: one
//     idempotent RequestRecordReplicaRetry per target chosen by the
//     read-only ReplicaRetryTargets. Its only caller is
//     armReplicaRetriesLocked, run after every target and the door's own
//     preconditions passed, so a refusal writes nothing: the host retry
//     under withRecordLock after the signed grant, promote --retry under
//     the promote door's app lock after PromoteOnLadder accepted.
//     requestReplicaRetryLocked is gone. The direct-bucket CLI writes no
//     record: it refuses a retry on a replicated channel.
//   - RequestRecordReplicaRetry answers an open permit with
//     ErrReplicaSwitchOpen instead of ErrFenced; same CAS and checks.
//   - SetRecordReplicaDeploy: the grant-membership check is keyed on op
//     permit (Grant is read by no other op); same CAS, keys and lock.
//     handleReplicaDeploy: the order
//     now reads the fleet's heartbeats (fleetBoxView.Fresh) under the same
//     lock before the same typed write.
//
// Fix round 2 (re-review 1, #2 and #3), self-review:
//   - RequestRecordReplicaRetry takes the request's key and the attempt it
//     validated: a record this request already reached, or whose current
//     attempt is newer, is unchanged, so a replay never re-arms; it writes
//     RetryRequest beside RetryOf. Same CAS, field key and lock.
//   - RequestReplicaRetries and armReplicaRetriesLocked pass the key. The
//     console judges the app through listRecordsStrict and refuses any
//     unreadable record before any write; the direct CLI writes no record.
//   - SetRecordReplicaRelease carries RetryRequest onto the consuming
//     attempt and through its own transitions, and refuses it from a box.
func statelessReplicas4Task1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), accountSubdomainsWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/activator/stateless.go", "Service.prepareStateless", "reference", "key:statelessRecordKey", "c5bcac73de222c9e4a6c9b76ec541bad32c37a66eff1e5638cb68b2fc0592a5d"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "0d04c22e1f8b2cddc7180209ad72a736cc7cf86767d2e80d7e5a66e1281def27"},
		{"internal/console/browserretry.go", "Server.handleInstanceRetry", "key-site", "lit:instances", "5bb3b3c0a6719b57bc4f97a3f0ed64cec48c6917b0bf5a22e322bbdeb0f6b3e2"},
		{"internal/console/replicacoordinator.go", "Server.handleReplicaRelease", "record-writer", "key:SetRecordReplicaRelease", "7545f866084af5d8069df94d978de65791d5acf18601371193ea445edb765110"},
		{"internal/console/replicadeploy.go", "Server.handleReplicaDeploy", "record-writer", "key:SetRecordReplicaDeploy", "f1a98b514a08ff9cf5ddae4eab48e027e00ad9d0406f36073943b35c46fd48cd"},
		{"internal/console/replicaplacement.go", "Server.replicaAction", "key-site", "key:replicaRecordKey", "4ea765ce2d3131f8a9b26fb256493c2b68efebe928711f11e9570ec2c3212321"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "71de6f3bd690ea07da6b2740429dbe90e1925174709807087b9274aa80454040"},
		{"internal/host/replicacoordinator.go", "replicaCoordinatorStore.releaseState", "record-writer", "key:SetRecordReplicaRelease", "e1ae48005ee0663fa337cdeb50dcda09a9c5c34ad41eace7fc2db4b946f7b065"},
		{"internal/provision/replicaassignment.go", "HaltRecordReplicaDeploy", "record-writer", "key:HaltRecordReplicaDeploy,key:updateRecord", "f8044b6f03638c0098266b603a49203537980572438a9d657a1474998d2ab6b8"},
		{"internal/provision/replicaassignment.go", "RecordReplicaRetired", "record-writer", "key:RecordReplicaRetired,key:updateRecord", "c5ee5437291b4f39966cb6bd7e155ae98a9eaa041125be0b6195a488bd6da9e9"},
		{"internal/provision/replicaassignment.go", "SetRecordReplicaAssignment", "record-writer", "key:SetRecordReplicaAssignment,key:updateRecord", "504fc1b4e3e2af75fe2088d033370e881d7e8be7ecc291b4a60c81eb16283754"},
		{"internal/provision/replicadeploy.go", "RequestRecordReplicaRetry", "record-writer", "key:RequestRecordReplicaRetry,key:updateRecord", "ea328eb39d8a097b232d394db18c66d4044c4ec428bab12ddee0c51c5967a893"},
		{"internal/provision/replicadeploy.go", "SetRecordReplicaDeploy", "record-writer", "key:SetRecordReplicaDeploy,key:updateRecord", "483c43a7982c699d0939910786ca9d01f41760a5724965d0ef4a6106a08844c1"},
		{"internal/provision/replicadeploy.go", "SetRecordReplicaRelease", "record-writer", "key:SetRecordReplicaRelease,key:updateRecord", "79d300ee48a49ca76a43f876a17d3d48e541bc7e22deb64a638e1d09d3ee3689"},
		{"internal/console/replicadeploy.go", "Server.armReplicaRetriesLocked", "record-writer", "key:RequestReplicaRetries", "c00b09cd8cd01006ded2f3e0ede4a0ebb56ca90d0a54e2f8df06745258935b9e"},
		{"internal/provision/replicadeploy.go", "RequestReplicaRetries", "record-writer", "key:RequestRecordReplicaRetry,key:RequestReplicaRetries", "5359b151b81566b13793595e1876645155d3c06d489d4c1c1d95fcd8711f2341"},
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
