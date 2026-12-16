package provision

// signinGateWriteCensusInventory is the record-write census for branch
// signin-gate (the sign-in gate, #852; plan
// docs/superpowers/plans/2026-12-07-signin-gate-plan.md), layered on
// hubRestart1981WriteCensusInventory (the inventory
// TestPlan9B8RecordWriteCensus used on main at f8855891d), keeping every
// repin of that layer and the ones under it. Every task of the plan that
// adds or changes a write site re-pins or classifies it here, in the same
// commit, with a one-line reason.
//
//   - WriteRecord (internal/provision/record_sequence.go), re-pinned (Task
//     2): calls signinFixed on the body handed in and on the bytes Put
//     stores, beside replicaFieldsFixed and runtimeFixed, and gateEvidence
//     on the prepared body before the exact comparison and the nested-call
//     check. Both only refuse or rewrite the two evidence fields; the sole
//     Put is unchanged. record-primitive, as before.
//   - BumpChangeIndexPast (internal/release/changeindex.go), new (Task 3):
//     the floored change-index bump, beside BumpChangeIndex; it passes the
//     store's Put for the index object, never a record. nonrecord / sel:Put.
//   - Reconcile (internal/provision/reconcile.go), re-pinned (Task 4): the
//     owned branch's gate converge compares the (gate, signin) pair
//     (signinPairDiffers) and SetGate writes both, the log naming the
//     pair's state (gatePairWord). A registry write only; the same record
//     reads and keys. key-site, as before.
//   - Edge.serveDemoTraffic (internal/edge/demo_traffic.go), re-pinned (Task
//     6): opens with signinDemoGuard, which answers a sign-in leg (404) or a
//     sign-in-marked demo route (the Sign-in page) or strips the two sign-in
//     cookies, before anything below. No store call is added; its one
//     sel:Put (the gzip writer's pool) is unchanged. nonrecord, as before.
//   - Server.finishDemoClaimAbort (internal/console/demo_claim_transfer.go),
//     re-pinned (Task 8): after the apps DELETE, one SQL DELETE of the
//     name's signin_gates row. No store call; the purge still excludes
//     record keys (IsRecordKey). key-site, as before.
//   - Task 9 (the shape lock and protected-app refusals), re-pinned, kinds
//     and store calls unchanged: every unit below now takes or passes the
//     caller's signinHold, and the doors among them refuse a protected app
//     (refuseIfSigninProtected) before any write. deleteRead,
//     retireLegacyInstanceRecord and finishSeedOnce move their record-key
//     release.DeleteIfMatch onto s.deleteRecordIfMatch, which reads the
//     gate in SQL and then makes the same conditional delete; the
//     lifetimes steps pass the hold into it. Each keeps its class.
//   - refuseSigninRecords (accounts_signin.go), new (Task 9): reads each
//     record key of an accounts migrate plan (IsRecordKey) once and
//     refuses one carrying signin; writes nothing. key-site.
//   - Server.handleAPIImportAbort, re-pinned again (Task 9 fix round 1):
//     the shared hold is taken after importGate rather than before it.
//     Same store calls; record-writer, as before.
//   - Server.handleAPIInstanceMoveRequest, re-pinned again (Task 9 fix
//     round 2): the request body is buffered (bufferBodyBeforeSignin)
//     before the shared hold. Same store calls; record-writer, as before.
//   - Server.handleAPIInstanceUpdate and Server.handleAppGate, re-pinned
//     again (Task 10): after a write that set a password, the door runs
//     the sign-in touch (signinTouchAfterPassword) under the hold it
//     already holds. The door's own write is unchanged; record-writer, as
//     before.
//   - Server.signinTouchOnce (internal/console/signin_touch.go), new (Task
//     10): the touch's reset and stamp, each provision.WriteRecord of the
//     observed bytes on their ETag under WithGateReset / WithGateSince,
//     which only move the two evidence fields; the stamp time is rounded
//     up to the second (fix round 1). record-writer.
//   - Server.signinOnlyRecord, new (Task 10): lists RecordsPrefix and
//     SidecarsPrefix of the app and GETs any other key; writes nothing.
//     key-site.
//   - Server.signinEvidence, new (Task 10): names the record key only to
//     find its change scope; writes nothing itself (the touch it calls is
//     signinTouchOnce). key-site.
//   - Server.publishSigninListOnce (internal/console/signin_publish.go),
//     new (Task 12): the sign-in revocation list's conditional Put, to
//     control/signin/revocations/<sqid>.json (signin.ListKey), never a
//     record. nonrecord / sel:Put.
//   - Task CF1 (catch-up review): Server.finishDemoClaimAbort, re-pinned
//     again, and Server.retireClaimHostRecord
//     (internal/console/claim_retire.go), re-pinned: each asks the app's
//     sign-in gate in SQL first (signinGuard, signinClaimGuard) and returns
//     before any store call when it is protected. The store calls are
//     unchanged; key-site, as before.
//   - AppCarriesSignin (internal/provision/signin_record.go), new (CF1 fix
//     round 2): lists an app's RecordsPrefix and GETs each record key, the
//     sign-in evidence that headless `carlos apps delete`, the claim chain's
//     guard and its trash projection share; writes nothing. key-site.
//   - refuseSigninRecords, re-pinned (CF1 fix round 2): asks
//     provision.RecordCarriesSignin, its own helper moved. key-site, as
//     before.
//   - refuseSigninRecords, re-pinned again (merge of main, step 1): a record
//     it cannot decode, null included, now refuses the plan instead of
//     passing. key-site, as before.
//   - The merge of main at a0c73058b (v0.61.1) re-pins the units both sides
//     changed. Classes and store calls are the ones each side reviewed:
//     deleteRead, retireClaimHostRecord, retireHostRecord,
//     retirementStepsLocked and finishSeedOnce now begin the deletion
//     through main's beginRecordDeletion (the note, then the hostname
//     history's check) under this branch's hold and protected-app refusals;
//     in deleteRead the conditional delete is deleteRecordIfMatch, which
//     begins it itself. retireClaimHostRecord still asks the gate first.
//     attachDomainAs gains main's recordedRouteHost read and its plan count.
//     placeAppTarget gains main's name lock and size checks, taken below the
//     hold its door took. createRecordWithLifetimeLocked gains main's
//     sizedCreate judgement before the allocation. finishDemoClaimAbort
//     gains main's alert-settings delete beside the gate row's. Reconcile
//     gains main's app-policy stamp beside the (gate, signin) pair converge.
//   - Server.convergeSigninOnce (internal/console/signin_converge.go), new
//     (Task 13): the converge's one provision.WriteRecord, on the observed
//     bytes and their ETag under WithSigninConverge: it sets or removes gate
//     and signin and nothing else. One caller, the finisher. record-writer.
//   - Server.signinFinishAnnounce (internal/console/signin_finish.go), new
//     (Task 13): names the record key only to bump its change scope
//     (BumpChangeIndexPast). Writes no record. key-site.
//   - Server.signinOneRecord (internal/console/signin_set.go), new (Task
//     13): names the record key to list the app's other records and read the
//     one. Writes nothing. key-site.
//   - Server.signinIndexContinuous (internal/console/signin_touch.go), new
//     (Task 13): the change-index read moved out of signinEvidence, which
//     names no key any more and leaves the inventory. Writes nothing.
//     key-site.
//   - Task 13 fix round 1, re-pinned, kinds and store calls unchanged:
//     convergeSigninOnce and signinFinishAnnounce take the record's host from
//     the gate's row (signin_gates.host) instead of rebuilding it from the
//     apps domain; migratePreLifetimeRecords takes each candidate's shape
//     lock through withSigninShape, which releases it on a panic too.
//   - Task 13 fix round 2 (ruling R16): signinCalls.Put (internal/console/
//     signin_calls.go), new, is the wrapper every store call of set and its
//     touch goes through, which gives each call its own limit and hands it
//     on unchanged: the touch's WriteRecord Puts reach the store through it.
//     record-transport. signinTouchOnce, signinOnlyRecord,
//     signinIndexContinuous and signinOneRecord re-pinned: they read and
//     write through it in place of their own per-read limits. Store calls
//     and kinds unchanged.
//   - var routeDecls and var linkedPolicies, re-pinned (Task 13): the three
//     sign-in gate doors are declared, closed to service credentials and
//     refused on a linked app. They write no record. key-site, as before.
//   - var routeDecls and var linkedPolicies, re-pinned (Task 14): sign-in
//     begin and authorize, and the watch door's signin-pass, closed to
//     service credentials and refused on a linked app. They write no
//     record. key-site, as before.
//   - const signinPassPattern (internal/console/signin_flow.go), new (Task 14
//     fix round 2; replaces round 1's signinFlowDoor): the watch door's route
//     pattern as routeDecls declares it, which signinRoute names.
//     signinRouteOf, new: matches a request to the three sign-in routes as
//     http.ServeMux does (cleaned path, unescaped segments), so the checks
//     made before the mux decide the route as the router does; it names the
//     instances segment. Neither names a key or writes anything. key-site.
//   - Server.finishSeedOnce, re-pinned again (MF1): with lifetimes off the
//     guarded delete alone begins the deletion, so the hostname history is
//     asked once. Same store calls; key-site, as before.
//   - Server.handleAPIInstanceList, re-pinned (Task 15): one SQL read of
//     the app's signin_gates row (signinStateRead) for signin_state, and
//     gated and gate_kind from the record (recordGated, recordGateKind).
//     No store call added; key-site, as before.
//   - signinRouteOf, re-pinned (Task 15, for 62b225ab8, which changed it
//     after Task 14's pin): a lone escaped slash fills no wildcard. Path
//     matching only; names no key, writes nothing. key-site, as before.
//   - signinRouteOf, re-pinned (branch review P2 #6): it also names the
//     set, clear and settings-form routes (PUT and DELETE
//     /api/cli/apps/{account}/{app}/signin-gate, POST
//     /a/{sqid}/apps/{app}/signin-gate) by the same decoded matching, so
//     serveAdmitted's exemption and signinFront's claims 409 agree with the
//     mux. Path matching only; names no key, writes nothing. key-site, as
//     before.
//   - apiSession.instanceSigninPass (signinpass_cli.go), new (Task 16): the
//     CLI client of the watch door, like instanceGatePass: it builds the
//     console's .../instances/<host>/signin-pass path and POSTs an empty
//     body; it writes nothing itself and the door writes no record.
//     key-site.
//   - apiSession.instanceSigninPass, re-pinned (Task 16 fix round 3, ruling
//     R21): each failure is its status's fixed reason, with no console
//     text. Same path, same single POST; writes nothing. key-site, as
//     before.
//   - apiSession.instanceSigninPass, re-pinned (Task 16, census finding
//     3): its request is marked quiet, so no console-moved offer and no
//     plan warning reach the terminal. Same path, same single POST; writes
//     nothing. key-site, as before.
//   - apiSession.instanceSigninPass, re-pinned, and apiSession.instanceGatePass
//     (apimode.go, from gated-deploy-watch-164), re-pinned here (Task 16,
//     ruling R23): each builds the pass's Cookie header through passCookie,
//     which checks the RFC 6265 grammar instead of http.Cookie.String, whose
//     sanitizer logs. Same paths, same single POST; write nothing. key-site,
//     as before.
//   - The merge of main at f8855891d re-pins five units both sides changed,
//     each the two changes side by side, kinds unchanged:
//     handleAPIInstanceList (main's start_refusal view, #1969, beside
//     signin_state); attachDomainAs (main's image keys published under the
//     app lock after CreateRecord, beside the branch's hold); var
//     linkedPolicies and var routeDecls (main's three image-key doors beside
//     the sign-in doors); Edge.serveDemoTraffic (main's guardServed in place
//     of the inline guard, after the branch's signinDemoGuard at its entry).
//     No store call added by the merge itself.
//   - Server.publishSigninListOnce, re-pinned (branch review P2 #4): step
//     1 reads the list through release.GetLimitedETag, at most
//     MaxListBytes+1 bytes, and an oversized object is overwritten against
//     the etag that comes back with ErrTooLarge. The same one conditional
//     Put of the list, never a record. nonrecord, as before.
func signinGateWriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"apimode.go", "apiSession.instanceGatePass"}:                                     "31e4086c963b0c78d9c7c782031bc41711cc4502364adcf97ab5450799073664",
		{"internal/console/linkedpolicy.go", "var linkedPolicies"}:                        "2172e4426534020857ef47fe68aad8850f0c055f05da3e9a33d263f2965b14d1",
		{"internal/console/routedecls.go", "var routeDecls"}:                              "325bb2d5434dbf6e0d2c7482316401f5145bcc162b7b8b30c44eb9293d4a4259",
		{"internal/console/hostclaimops.go", "Server.retireHostRecord"}:                   "4c3cd21a1100e7c2180b61cfe58c6c40f09ca46ac27092975e0f811f74244453",
		{"internal/provision/record_sequence.go", "WriteRecord"}:                          "3bffe22255127c7b4c9784d0102135670e04af02743bb373e515f6621904091d",
		{"internal/provision/reconcile.go", "Reconcile"}:                                  "6e191b6f31a0c03d885a1d1df4621f662a4f6c40b57b7f376fd413ea93f39ab3",
		{"internal/edge/demo_traffic.go", "Edge.serveDemoTraffic"}:                        "277ecbf75842e2260aad61afaa9bdab41395433a7bfbaef1a0fa89f632a74a31",
		{"internal/console/demo_claim_transfer.go", "Server.finishDemoClaimAbort"}:        "ad7f04c19f33f2a19bdb365f9c0357a3d89b05c830aa9a6a00a2847d007949c3",
		{"internal/console/claim_retire.go", "Server.retireClaimHostRecord"}:              "27bd8988b5fd8ac08a82207102e395744592c1e578f0f8fa58c2767d46bd8972",
		{"internal/console/apidomains.go", "Server.handleAPIDomainAttach"}:                "18fef9261db4eb8abd91a0b04647524211a57b15b4d51c5962be57ccf6c360a1",
		{"internal/console/apiinstanceimport.go", "Server.deleteRead"}:                    "0c0731716f80463bb28feacf9f8dbe79f5ad1549bbd21998f3008e7951d5804e",
		{"internal/console/apiinstanceimport.go", "Server.handleAPIImportAbort"}:          "3f594d584f9def8be4361fecba99507f60cb1edff2cba2c61e85576bbf074eed",
		{"internal/console/apiinstanceimport.go", "Server.importDeleteRule"}:              "a6d8db2fb08573dbc0a9c4a9715abaa5d5c740d56db7d53532b064fdefaf99c2",
		{"internal/console/apiinstanceimport.go", "Server.unbeginImport"}:                 "eef2b3102653e0afc76a1c51fdc5a5f0dd8552c665ac39f4fd6f341bf672a1b5",
		{"internal/console/apiinstancemove.go", "Server.handleAPIInstanceMoveRequest"}:    "2430f0b9ea938e5142aafb33864f2e165828339b467d6181b036234ff2c87a27",
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate"}:            "db7506e31aae3009f2190abd5ead4d6ed94d48f6b699a884096e0952eddc5930",
		{"internal/console/appsettings.go", "Server.handleAppGate"}:                       "b5ffa5036b05c86afe83e4ff1ff3f7752bdf83993c6fae4cb7a1da95f310a4a6",
		{"internal/console/demo_claim_transfer.go", "Server.finishDemoClaim"}:             "4db990bea1f6d460644bf590f6c23734e30890e79a6ceb4bf1652542fd3f2689",
		{"internal/console/domainattach.go", "Server.attachDomainAs"}:                     "e9d9b46a97203b324d2c2e6a52ddbc2d30ec3d83c5666e03a3cfae525c7dc510",
		{"internal/console/fleets.go", "Server.placeAppTarget"}:                           "a673cba86d62b813704527bd2ff31cd5f00f37aa001a184f56296d9d2cc104ad",
		{"internal/console/hostclaimops.go", "Server.retireLegacyInstanceRecord"}:         "4acf84d7e476853f9578662a43a3d0d2a85fd9d4119b976b7cd076fcec2eb714",
		{"internal/console/lifetimes_create.go", "Server.allocCleanLocked"}:               "501587f5187e1495491f704e49861dc5a4fb2e12f6fcbf6f7beb20d7c245abb7",
		{"internal/console/lifetimes_create.go", "Server.allocPrevOwnerCleanLocked"}:      "ed472478f790edff63114f146945c9746ed5cb83a63248b2a4920b0ebcecbebe",
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked"}: "3de098af7b256685b0f26b5d211e579626b1692a974790cad1e8a4705f2faf0e",
		{"internal/console/lifetimes_create.go", "Server.deleteUnderRetiredSlot"}:         "68169ed2d47d1976e0b93579c678fe6c6533db26b6ac2d3217b288da0fe81a73",
		{"internal/console/lifetimes_migrate.go", "Server.migratePreLifetimeRecords"}:     "45634da2c772f27e5edd910bd91f846740c61d41412ad2a62eea94b4ed7fd397",
		{"internal/console/lifetimes_migrate.go", "Server.migrationStepsLocked"}:          "1eba5f7a3d65c999af0368480f1a5ba8954971970b20d06a398776fddb71ccad",
		{"internal/console/lifetimes_retire.go", "Server.retirementStepsLocked"}:          "f143fd8eba4b083cc0e28891c7681f322e1c28653052f202a1749b8ba458872c",
		{"internal/console/lifetimes_retire.go", "Server.retireRecordWithLifetimeLocked"}: "c48faad66520fd38386d729bf5d14f7105b0a7fea2db7d55f92d624e1979a14c",
		{"internal/console/lifetimes_retire.go", "Server.retireStaleLocked"}:              "dd6084cdbbc257777d4105b59c103d2b9e94d9f16a838c820cfa230052a24cc7",
		{"internal/console/seedfile.go", "Server.fileSeedDeleteRule"}:                     "286b7c2029891a2c2925254bc6a604e12a8d8d45c4c76c2a093aa52d3bc70e7d",
		{"internal/console/seedfinish.go", "Server.finishSeedOnce"}:                       "dade66a228615af56e7969ea49a43afb1e37584db5375e86ca804e17a001bde3",
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList"}:              "d7f3a5f6bc12bc21acfa284961ad7432906464304030b96d154c61d54cacc6a7",
	}
	base := hubRestart1981WriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			e.Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("signin-gate re-pins an unlisted unit")
	}
	return append(entries,
		censusEntry{"internal/release/changeindex.go", "BumpChangeIndexPast", "nonrecord", "sel:Put", "2714addb3e0e00ea429ebe2011739f145b3ee6ed7251b68a65b2a1e2679aeb8b"},
		censusEntry{"accounts_signin.go", "refuseSigninRecords", "key-site", "key:IsRecordKey", "dbd363fd54af0825950e4595b0e098f08911390f5aad26a7883f17379906fe96"},
		censusEntry{"internal/provision/signin_record.go", "AppCarriesSignin", "key-site", "key:IsRecordKey,key:RecordsPrefix", "81d5b3bc015c0cffc89eae52f59cb438f71cfa8011d261f3fa6b1fd487c72a6e"},
		censusEntry{"internal/console/signin_touch.go", "Server.signinTouchOnce", "record-writer", "key:RecordKey,key:WriteRecord", "e22c16a331876e26e9a34bce92c33ecb1cf8d1274730b856871f2dcf10b1654b"},
		censusEntry{"internal/console/signin_touch.go", "Server.signinOnlyRecord", "key-site", "key:RecordsPrefix,key:SidecarsPrefix", "bf4138d6378197db5b17af8e79a68beee4fe75bf70e1d6f08233cbce6eaa8c31"},
		censusEntry{"internal/console/signin_touch.go", "Server.signinIndexContinuous", "key-site", "key:RecordKey", "3f36aecfd3806c89206cd3fbe275be0bed435b34d99e3483b564b04db7b7d6ce"},
		censusEntry{"internal/console/signin_set.go", "Server.signinOneRecord", "key-site", "key:RecordKey", "8905cd59901c7f932399b37c25b519d6ea0113df90c91da5431d56a6d9c1e656"},
		censusEntry{"internal/console/signin_calls.go", "signinCalls.Put", "record-transport", "def:Put,sel:Put", "02ca1c796d2298a1974f2b33318289c22876cc3e784dee220d5eb100e06e4ecb"},
		censusEntry{"internal/console/signin_converge.go", "Server.convergeSigninOnce", "record-writer", "key:RecordKey,key:WriteRecord", "dedbc6a9fec7cc6c520be22923ce215450cd1d8f4d0e7e9f509c02d521bb073f"},
		censusEntry{"internal/console/signin_finish.go", "Server.signinFinishAnnounce", "key-site", "key:RecordKey", "0cb1d11554028a7ad6c3e77fa41edf4bdfce147d244d195e1180447d88a7d7cc"},
		censusEntry{"internal/console/signin_flow.go", "signinRouteOf", "key-site", "lit:instances", "79d6662fd11b876b07e33626d63961afff43e257212bd0b244bf46f06b516451"},
		censusEntry{"internal/console/signin_flow.go", "const signinPassPattern", "key-site", "lit:instances", "f54ce70e1ad42484173e360be51b6eacccf81e0a1234b8ec61abe142fac3db56"},
		censusEntry{"internal/console/signin_publish.go", "Server.publishSigninListOnce", "nonrecord", "sel:Put", "d9fa7edae795a0c044ef1465b115c2b52b1cb8367e9850fa54dcf65f7e7ac769"},
		censusEntry{"signinpass_cli.go", "apiSession.instanceSigninPass", "key-site", "lit:instances", "efb57222aea4dae95414f35b84f894e03787d7e797356078d8a9303f870f3bc1"},
	)
}
