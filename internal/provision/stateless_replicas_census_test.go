package provision

// Self-review only: the new writer uses the existing judged CAS scaffold
// under WithAppMutation. WriteRecord now refuses unrelated replica edits.
// The controller still needs an independent verdict before landing.
func statelessReplicasWriteCensusInventory() []censusEntry {
	// Merge origin/main c59715e7: retain app-list and region-HA transfer entries
	// beneath this branch's stateless entries; no record-write digest changes.
	entries := append([]censusEntry(nil), appListsWriteCensusInventory()...)
	// Task 3b self-review: WriteFleetBinding delegates its existing binding
	// Put/CAS retry to writeFleetBinding. The public wrapper has no write site.
	// The helper only writes fleets/<fleet>/bindings/<host>.json; it cannot
	// construct an instance record key. TestStatelessBindingOnlyCoordinator
	// witnesses follower refusal, the existing key, and loss before Put.
	for i, entry := range entries {
		if entry.File == "internal/host/fleetbind.go" && entry.Unit == "WriteFleetBinding" {
			entries = append(entries[:i], entries[i+1:]...)
			break
		}
	}
	// Self-review: release writes stay under the judged CAS and app mutation
	// lock; both API callsites hold withRecordLock after fleet ownership,
	// credential, assignment and payload identity checks. No direct Put added.
	for _, next := range []censusEntry{
		// Task 4 R21 self-review: the pin path reads the named release and
		// refuses stateless selections below the platform floor before the
		// existing typed UpdateRecord, under the same record lock and ETag.
		{"internal/console/updatescore.go", "Server.applyUpdates", "record-writer", "key:UpdateRecord", "e5e05fa023d7f235f971ee99935199f52b409cc567edaa4a21ce2aa3ef941a98"},
		// Task 4 R21 self-review: optional target checks run before the same
		// conditional channel-pointer Put. Account/channel validation, signing,
		// digest rules and app mutation admission remain. No record key or
		// write destination changes. Independent review is controller-owned.
		{"internal/release/release.go", "Signer.claimRawRollbackAuthorized", "nonrecord", "sel:Put", "24fcbd5b759e9658583508a57ca1b4766dac6a80f27d9d0798d481edbde0bfd0"},
		{"internal/release/release.go", "claimRawFastTrack", "nonrecord", "sel:Put", "bb9b5bbae8a083aa445f7a8735a74ce0e46b8bde3079397da3152c1cdf475f95"},

		// Task 3a fix 1 self-review: statelessRecordKey is an in-memory context
		// key carrying the attempt's registry row. These four declarations do not
		// construct a bucket key or add a record writer. prepareStateless still
		// delegates release transitions to the existing typed coordinator API.
		// The name-based census sees the RecordKey suffix; classify these references
		// explicitly. Independent review remains with the controller.
		{"internal/activator/stateless.go", "Service.prepareStateless", "reference", "key:statelessRecordKey", "aa447eb32ce8fdec8ef2b34327cb14ee3e3c6dea4197f237c55ff11680a0d602"},
		{"internal/activator/stateless.go", "Service.statelessCurrent", "reference", "key:statelessRecordKey", "2c53844f1a0b9096941e559725a38b6f9ebeae8354a471e6f94e6733f03aa46a"},
		{"internal/activator/stateless.go", "Service.statelessObservation", "reference", "key:statelessRecordKey", "3636a28194896125e2465d30e12de2c022fab1766d1f6cd9933fedc9b8ebc016"},
		{"internal/activator/stateless.go", "type statelessRecordKey", "reference", "key:statelessRecordKey", "61a4d5c9250fce38e996a7caa6ca13cf550f5b29dbc8c27774e4fbb1b1e78b58"},

		// Task 3b self-review: same binding key and CAS retry; an optional
		// coordinator authority is checked immediately before each Put.
		{"internal/host/fleetbind.go", "writeFleetBinding", "nonrecord", "sel:Put", "ec3c33783d12c9a8094b40038a1f5ec0e798418e572a91352e8b1f52afdde9e4"},
		// Task 3b self-review: instances is a local directory glob, not a record
		// write. Stateless paths are excluded, including overlapping unit trees.
		{"internal/ops/litestream.go", "FleetDBsWithSkipped", "key-site", "lit:instances", "5122a092c66f1d44fb98a7dbe1d8d4ac5d013ee8be178694548704af32441464"},
		// Task 3b self-review: only an applied-record callback was added. It
		// reaches the nonrecord binding writer above; existing typed writes and
		// record-key constructors retain their paths and checks. The witness is
		// TestStatelessBindingUsesExistingReconcile. Fix 3b round 1 I1 only
		// logs callback errors and retains applied bookkeeping; no writer or key
		// changed. TestStatelessBindingFailureContinuesReconcile covers this.
		// Independent review remains pending.
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "a450a5861aebb872209cf3b2da26c78dc0dea5b660ce31d7354fb8fe772b88e6"},
		// Trusted client only: both calls retain lifetime-judged typed CAS.
		// Fleet selection constructs only the HTTP adapter and cannot reach these.
		{"internal/host/replicacoordinator.go", "replicaCoordinatorStore.coordinator", "record-writer", "key:SetRecordCoordinator", "1856926de34983178e3d2b79dd34b4e7fe9f5b0a77d9a766aa899d09532c9946"},
		// CI fix 1 self-review: use the context lifetime judge for the prior
		// release observation. Nil judge keeps the old read; stale lifetimes
		// refuse before the unchanged typed CAS, app admission and serial bump.
		{"internal/host/replicacoordinator.go", "replicaCoordinatorStore.releaseState", "record-writer", "key:SetRecordReplicaRelease", "2d0e6c66799f42a108537b4cf0927b225ef5f9479fa5d27ed17874627fa3db02"},
		// Registration adds only the two fleet routes; the existing literal-only
		// instances/sidecars classification and all existing route handlers stay fixed.
		// Domain-registration merge 3f58b539 self-review: also registers the
		// check, purchase and purchase-status routes with empty service-role
		// sets. Registration writes no record; writes remain in the handlers.
		// PDF service Task 7c (R15), self-review: adds the Service PDF POST
		// route and the operator PDF status GET route with an empty role set.
		// Existing instance/sidecar routes and record-write sites are unchanged.
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "af3823a3d844ef3af37e9bf352c15ebaefa5af5bdc5e8332b1bea846ae86f17e"},
		// Fix round 1 self-review: identical pending replays keep sequence and
		// revision after lifetime/current-term checks. R11: a successor may retake or supersede
		// pending; releasing remains unknown-only across terms. Same typed CAS.
		{"internal/provision/replicadeploy.go", "SetRecordReplicaRelease", "record-writer", "key:SetRecordReplicaRelease,key:updateRecord", "8893ebca6b4effc10839847ba944808553b6e3375ccbc4befe01bf89463e84a8"},
		// Task 2 fix round 2 4283a83b: 409/503 status mapping only; reviewed by independent Opus re-review
		{"internal/console/replicacoordinator.go", "Server.handleReplicaCoordinator", "record-writer", "key:SetRecordCoordinator", "380771324a910074f17df61f18fc5c233ce0872bcd1268be0a0c05f0ed0ebef4"},
		{"internal/console/replicacoordinator.go", "Server.handleReplicaRelease", "record-writer", "key:SetRecordReplicaRelease", "f5e55675c4758d8e6f771230aaf62a15bd356afc03b37fdfb9175b59ee4ee62e"},
		{"internal/provision/record_sequence.go", "WriteRecord", "record-primitive", "key:IsRecordKey,key:WriteRecord,key:preparedRecordKey,sel:Put", "6bcdf4c07e3c583c013c396c5d02770eab83459b0eb5256a1e8c68c4240f31e8"},
		{"internal/provision/replicacoordinator.go", "SetRecordCoordinator", "record-writer", "key:SetRecordCoordinator,key:updateRecord", "096a002b9fd3a81955c571831a51f5690f7b272db8ec356dd0364d7e2aecc7db"},
	} {
		found := false
		for i, old := range entries {
			if old.File == next.File && old.Unit == next.Unit {
				entries[i] = next
				found = true
			}
		}
		if !found {
			entries = append(entries, next)
		}
	}
	return entries
}
