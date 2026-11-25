package provision

// Record-write census entries for managed fleets 2b-2, layered on
// releaseCopyWriteCensusInventory (main's newest layer at the merge of
// origin/main 65951fbb; billingOverviewSpeed at 173c7033; first written on
// managedFleets2b1WriteCensusInventory). Reviewed by the branch author;
// independent approval is the controller's, with the 2b-2 census card.
// Merge of origin/main 173c7033: main moved every console route into the
// declaration table (var routeDecls), so NewServer holds no record-key
// site any more and is not listed; the two routes below are declarations
// in routeDecls, whose billing-overview-speed entry is re-pinned here.
// main's own bytes also moved bootstrapWithGroup (gVisor demos
// directories) and Edge.serveDemoTraffic (edge page cache slice 1); both
// are re-pinned on the merged source, class and kinds unchanged.
// Merge of origin/main 65951fbb: the layer now chains from
// releaseCopyWriteCensusInventory, main's newest. Main's own bytes moved
// var routeDecls (release copy across consoles and main's other routes),
// Edge.serveDemoTraffic (linked deployments' LinkAppHeader scrub, geo
// #962), bootstrapWithGroup (sysusersConf, mailer user) and Reconcile
// (link-placed log line, drill 1 F4 row re-read, abortRetiresRow); the four
// are re-pinned on the merged source, class and kinds unchanged.
//
// Task 1 adds no record write:
//   - routeDecls declares POST /api/fleet/enrol/seed beside enrolment. The
//     handler (managedseed.go) reads the managed box row by token hash and
//     streams the frozen seed object (bootstrap/router/<v>/carlos-linux-arm64)
//     from s.cfg.Releases. It writes no SQL row and no store object and never
//     consumes the token. The table's literals stay key-site.
//     Witnessed by TestManagedSeedDoor and TestManagedCloudInitScriptRun.
//
// Task 2 adds no record write:
//   - managedboot.ManagedHostEnv builds a managed box's host.env map. Its
//     "instances" literal is the CARLOS_HIBERNATE_PREFIX value (the fleet
//     bucket's instance prefix the agent already uses), not a record key; it
//     writes nothing. Witnessed by TestManagedBootNoDeploymentAuthority.
//
// Task 3 adds no record write; three reviewed units are re-pinned:
//   - Server.managedPublishFresh signs the ready object
//     (managedboot.SignReady with Config.Key) instead of marshalling plain
//     JSON, and issues no PUT without a usable key. The same one create-only
//     PUT of fleets/<fleet>/boxes/<label>/ready.json and its GET; class and
//     kinds unchanged. Witnessed by TestManagedReadySigned.
//   - Reconcile and ReconcileSidecars return nil before any list, mint or
//     removal while ReconcileConfig.Joining answers true (a joining managed
//     box); the record-key sites are unchanged. Witnessed by
//     TestReconcileJoiningOwnsNothing.
//
// Task 3 fix round 1 adds no record write; one reviewed unit is re-pinned:
//   - bootstrapWithGroup gates the unit set it is about to write
//     (managedGateUnits: admission drop-ins, control drop-in, reload) before
//     writing any unit file on a managed box. Its "instances" literal (the
//     data/instances directory) is unchanged. Witnessed by
//     TestManagedPublicationGated.
//
// Task 4 adds one non-record write and re-pins routeDecls:
//   - host.ensureFleetKey (root, managed-boot's key step) PUTs
//     system/fleet-secrets-key.json create-only (ifMatch "") into the
//     fleet's OWN bucket (lease.NewFilesStore over the fleet user's
//     committed credentials, no change index), only after a GET found it
//     absent, and again only after an answerless PUT whose re-read is still
//     absent; a CAS loss or ambiguity is settled by reading back and
//     adopting the stored object. The body is a managedboot.FleetKey, no
//     instance or sidecar record and no deployment-store key: nonrecord.
//     Witnessed by TestManagedFleetKeyFirstWriterWins and
//     TestManagedFleetKeyAmbiguousPut.
//   - routeDecls declares POST /api/fleet/managed/secrets-key
//     (managedfleetkey.go): a managed box's tunnel token registers its
//     fleet's FIRST secrets key through registerFleetSecretsKey
//     (initialOnly), whose only writes are recordFleetKeyFP (the reviewed
//     owner-record append) and the registry's SetFleetSecretsKey; no
//     instance or sidecar record. The table's literals stay key-site.
//
// Task 5 adds one non-record write and re-pins serveDemoTraffic:
//   - host.managedProber.challenge (the agent, as carlos, answering the
//     console's readiness probe on a managed box) PUTs
//     _carlos/probes/<label>/<nonce> create-only (ifMatch "") into the
//     fleet's OWN bucket (lease.NewStaticFilesStore, signed with exactly
//     the delivered key pair from the credentials file, one attempt per
//     request), reads it back and deletes it (the DELETE on its own 2 s
//     budget even after the probe's context ends). Random bytes, no
//     instance or sidecar record and no deployment-store key: nonrecord.
//     Witnessed by TestManagedProbeResponder,
//     TestManagedProbeSignsWithDeliveredKey and
//     TestManagedProbeBudgetBucketCalls.
//   - Edge.serveDemoTraffic also scrubs the managed probe marker and the
//     hub's channel attestation from demo requests (two names added to its
//     header scrub list); its gzip-pool Put is unchanged. Witnessed by
//     TestFleetProbeAuth.
//
// Task 6 adds no record write (NewServer, no longer a listed site):
//   - NewServer sets managedExtra to the storage and router probe bridge
//     built from the live server (managedExtraFor), nil without a hub host.
//     The bridge only signs and POSTs probes to the hub and reads SQL and
//     the registry; it writes no SQL row, store object or record.
//     Witnessed by TestManagedExtraWired.
//
// The code-health split (make code-health) adds no record write; one
// reviewed unit is re-pinned:
//   - Reconcile's start (the joining guard, withdrawPools, the demo claim
//     holds and the Now default) moved, in order, to
//     ReconcileConfig.passStart, which holds no record-key site and is not
//     listed. Reconcile's record-key sites are unchanged.
func managedFleets2b2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), releaseCopyWriteCensusInventory()...)
	entries = append(entries, censusEntry{"internal/managedboot/hostenv.go", "ManagedHostEnv", "key-site", "lit:instances", "475c33aef5f55a5ffcaa97f8caa8eb30b0027a0d19486e88f1980909e468b5f5"})
	entries = append(entries, censusEntry{"internal/host/managedkey.go", "ensureFleetKey", "nonrecord", "sel:Put", "2c319a1f3d4c4920f120b91e1b9f5063257225d161399934160d08a23c6b9984"})
	entries = append(entries, censusEntry{"internal/host/managedprobe.go", "managedProber.challenge", "nonrecord", "sel:Put", "53a26637a4adf4b07a8f5aace39443f5b1abe83226b5ed1f498c9d4a327184d2"})
	repins := []censusEntry{
		{"internal/console/managedworker.go", "Server.managedPublishFresh", "nonrecord", "sel:Put", "a9345cd73b16e931e72637adf34274479ce2c7ad001eb8d53d088844a8af9c53"},
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:RecordKey", "5937e6f269b3624196cfe5a9341c43c8027d65ccff13bae45d70c271a3133e9c"},
		{"internal/provision/sidecar_reconcile.go", "ReconcileSidecars", "key-site", "key:ParseSidecarKey,key:SidecarRecordKey,lit:sidecars", "5e3401e3cb68a5bd7688a0e53aa0791fa5ac54b4d14bcd7bcc6cd3daf521db5e"},
		{"internal/host/bootstrap.go", "bootstrapWithGroup", "key-site", "lit:instances", "eaf8b8dd5aea54d32e68b26d76f97a3d14fc35f85e7347d07824205fc8fc2fb7"},
		{"internal/edge/demo_traffic.go", "Edge.serveDemoTraffic", "nonrecord", "sel:Put", "9d5c10b899be285c6ad621d82a3ff3dbc68bd2089aeadc30e0ced8a500d20ca7"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "66846507e6767964068a268be9f4e222e23c07024b61e48176a671ecb80a2067"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("managed-fleets-2b2 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i] = r
				found = true
				break
			}
		}
		if !found {
			panic("managed-fleets-2b2 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
