package provision

// Record-write census entries for rootfs apps Plan 6 (interactive sessions),
// layered on managedFleets1bWriteCensusInventory (main's newest at the
// merge of origin/main 6f1f6ca6; first layered on
// fleetPublicRoutesWriteCensusInventory, the branch base).
// Reviewed by the branch author; the branch's task reviewers re-read them.
//   - Task 3: SetRecordInteractive is a new typed record writer, one call
//     of updateRecord exactly as SetRecordRun is, so it reads and writes
//     under the lifetime judge when the context carries one
//     (TestSetRecordInteractiveIsJudged). "setrecordinteractive" joins
//     censusKeyExact so every caller of it is a census site.
//   - Task 3: Reconcile calls cfg.InteractiveSeen beside cfg.RunSeen on a
//     record with a marker; the same record keys and literal, nothing
//     written.
//   - Task 4: Server.registerCLIRoutes registers PUT
//     /api/cli/apps/{account}/{app}/interactive beside the swap door; the
//     same record literals, no record touched. claimRawSetInteractive is the
//     interactive setting's CAS write of the app's config.json
//     (apps/<acct>/<app>/config.json), claimRawSetSwapPolicy's shape: not a
//     record, nonrecord.
//   - Task 7: instance-exit's parseExitArgs names tty in its usage line
//     (<run|seed|sidecar|cmd|worker|tty>), since every tty unit's
//     ExecStopPost= runs it (PF-9); the role parsing, its refusals and the
//     -run-dir usage text naming instances/<id> are unchanged, nothing
//     written.
//   - Task 7a: runsWorker.finish passes a removeDir argument through to
//     cleanUp (true only for the incarnation refusal before RunCmd: the run
//     directory otherwise waits for CmdSpec.AfterSettled, INV-2); the
//     result write and the one SetRecordRun (runFinishOurs) are unchanged.
//   - Task 10: the console's session door (internal/console/apiinteractive.go).
//     Server.admitSession is a record-writer: its one record write is
//     SetRecordInteractive(InteractiveAdmit), under the step's unit (judged
//     when lifetimes are on). Server.endWrites is a record-writer: one
//     SetRecordInteractive(InteractiveClear). Server.putGrant is the grant's
//     Put to apps/<acct>/<app>/interactive/<id>.json, not a record:
//     nonrecord. Server.registerCLIRoutes registers GET
//     …/instances/{host}/interactive beside the run doors (the same record
//     literals, no record touched); NewServer mints bootID and the hub (no
//     record touched); consolePerfSkip names the session door's path
//     ("/instances/" is a URL segment, not a record key).
//   - Task 10 fix round 1: admitSession's grant cleanup and endWrites's
//     grant delete now return a failure (so an end stays pending and the
//     row is written once, after every write). The same one
//     SetRecordInteractive in each; re-pinned.
//   - Task 10 fix round 2: admitSession no longer bumps the serial (the
//     bump runs after the admission step, outside any unit). The same one
//     SetRecordInteractive; re-pinned.
//   - Task 11: the box door and the sweep's interactive phase.
//     Server.clearDeadMarker (internal/console/runsweep.go) is a
//     record-writer: its one record write is
//     SetRecordInteractive(InteractiveClear) of a dead session's marker,
//     under the run sweep pass's unit (lifetimesIteration, mutating; judged
//     when lifetimes are on), through runWriteCtx as the sweep's other
//     transitions. NewServer registers GET /api/box/interactive/{id} (the
//     box door reads the hub, the token and the registry, and touches no
//     record); re-pinned, the same lit:instances.
//   - Task 11 fix round 1: admitSession wraps InteractiveAdmit to learn the
//     dead marker its write replaced and writes that session's lost row
//     once; endWrites writes its row through auditInteractiveEnd (one row
//     per session, checked in the audit table); clearDeadMarker writes a
//     replaced marker's lost row the same way. Each still has its one
//     SetRecordInteractive, same class; re-pinned.
//   - Task 11 fix round 2: admitSession leaves the replaced session's row
//     to the sweep (an endPending row-only entry, in memory) when its
//     write's outcome is unknown or the row check fails. The same one
//     SetRecordInteractive; re-pinned.
//   - Copy gaps (ecb0f086, C68): handleAPIImportAbort answers 409 with the
//     C68 words when SeedAbort refuses because an interactive session is
//     open (provision.ErrInteractiveOpen), beside the open-run case. The
//     same one SetRecordSeed write, same class; re-pinned.
//   - Task 13: main's dispatch gains case "console" (runConsole), the same
//     record literals and nothing written; re-pinned. openSession, the CLI's
//     session, builds the console door's API path
//     (/api/cli/apps/<acct>/<app>/instances/<host>/interactive), as
//     runAPI.path builds the run routes' path: a key-site on the literal,
//     no record key built and nothing written.
//   - Task 13 fix round 1: openSession wraps stdin in newInput; the same
//     path literal, nothing written; re-pinned.
//   - Task 13 fix round 2: openSession wraps stdout and stderr in
//     newOutput; the same path literal, nothing written; re-pinned.
//   - Task 16 (carlos run on fleet boxes over the run door, ruling R7). The
//     runs worker's writes move behind a runSink (internal/host/runrelay.go):
//     bucketRunSink.Pickup is today's pickup CAS (one SetRecordRun(RunPick)
//     and pickedAnyway's read-back), moved unchanged out of
//     runsWorker.pickup, which now writes nothing itself (removed);
//     bucketRunSink.Finish is today's result write and its one
//     SetRecordRun(runFinishOurs), moved unchanged out of runsWorker.finish
//     (removed). The chunker writes through a ChunkPut: StorePut is today's
//     create-only Put of a runs/<id>/out/ chunk, moved out of
//     Chunker.flushLocked (removed); not a record, nonrecord. On the
//     console (internal/console/apirunsbox.go), each a step of its own
//     under lifetimesStep (judged when lifetimes are on):
//     Server.relayPickup is a record-writer, one SetRecordRun(RunPick) for
//     the hello's box and agent boot with a judged read-back;
//     Server.relayFinish is a record-writer, one SetRecordRun(RunFinishBy)
//     under the hello's box and boot. Server.putRunGrant is the run grant's
//     create-only Put to apps/<acct>/<app>/runs/<id>/grant.json and
//     Server.relayChunk a chunk's to runs/<id>/out/: not records,
//     nonrecord. NewServer builds the run relay hub and registers GET
//     /api/box/runs/{id}, and consolePerfSkip skips the run door: the same
//     lit:instances, no record touched; re-pinned.
//   - Merge of origin/main 6f1f6ca6: the base moves to
//     managedFleets1bWriteCensusInventory. Four units both sides touched are
//     re-pinned at the merged source, each this branch's change plus main's
//     unchanged, same kinds, no new record write: Reconcile (main's fleet-box
//     ownsRecord skip in the record scan and the removal phase), main (main's
//     devbox dispatch and usage line), Server.registerCLIRoutes (main's fleet
//     box drain route) and NewServer (main's fleet alert, alert link and
//     Protection routes).
//   - Branch review R1: Server.relayPickup's one SetRecordRun is now
//     RunPickBefore (RunPick that refuses a queued run past its pickup
//     deadline, the record's or the grant's, inside the mutation), and the
//     hub's clock seam; same class, re-pinned. Server.registerCLIRoutes
//     registers the interactive door through cliRouteJournaled, the same
//     zero role set with the gate's service refusal journaled (P2); the
//     same record literals, nothing written; re-pinned.
func rootfsApps6WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), managedFleets1bWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "9df6bc87e3680b4340c9edcc3fa1156b6b6d4964ea81e75bea26e408b6ed7be9"},
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "5f4d79750935a15f58e0328d1894857913ab9d08412183be27bdd5d63e7b4bfd"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "4ba01dc8aac6752e12f7971276520e76cf3aaacad90662148ba64aa72761f10b"},
		{"internal/instanceexec/exit.go", "parseExitArgs", "key-site", "lit:instances", "be3a7828e292b4977c42f21d8283fc9d185505ced9ffdf2543267a88bc8033a9"},
		{"internal/console/apiinstanceimport.go", "Server.handleAPIImportAbort", "record-writer", "key:SetRecordSeed", "2f8ff7416ac0508b33bb9791ae314c144e6d26bdc7773e859b1f04c7d9b3d2d0"},
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "5314d035895021f9dad8575cc7e2cbff7dacc77099b68f442d7af2686c11e3dd"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("rootfs-apps-6 replacement reclassifies " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("rootfs-apps-6 replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	removed := []struct{ file, unit string }{
		{"internal/host/runexec.go", "runsWorker.finish"},
		{"internal/host/runs.go", "runsWorker.pickup"},
		{"internal/runs/chunker.go", "Chunker.flushLocked"},
	}
	for _, r := range removed {
		found := false
		for i, e := range entries {
			if e.File == r.file && e.Unit == r.unit {
				entries = append(entries[:i], entries[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			panic("rootfs-apps-6 removal of an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	added := []censusEntry{
		{"internal/provision/interactive.go", "SetRecordInteractive", "record-writer", "key:SetRecordInteractive,key:updateRecord", "f2f8c0ad8647cc048a0be0fa3edc051ddd8e3157eba038123f9e5bab79f4530e"},
		{"internal/appconfig/interactive.go", "claimRawSetInteractive", "nonrecord", "sel:Put", "d4c768601d1b9bdb44c0fd0c2c6f058c18c1434856e357f00628d2f600ce039b"},
		{"internal/console/apiinteractive.go", "Server.admitSession", "record-writer", "key:SetRecordInteractive", "78f735fab523bbc6aae6c15d568fd20bcdf37bfce69bb8d0479830c624e392dd"},
		{"internal/console/apiinteractive.go", "Server.endWrites", "record-writer", "key:SetRecordInteractive", "8fb7e6e57049398f1221b4dbb6eb338d6ac414345cd197bcb39188617f0e27e7"},
		{"internal/console/apiinteractive.go", "Server.putGrant", "nonrecord", "sel:Put", "22a18ef45051da8cfb8a6a62ad8891afd28e3bf71cc26a541639cd2a1dc0a1ff"},
		{"internal/console/server.go", "consolePerfSkip", "key-site", "lit:instances", "87ad616ce4d31003979a0d13c1ac5ab3ade01cccac2f3fa0ce8532e6cc119362"},
		{"internal/console/runsweep.go", "Server.clearDeadMarker", "record-writer", "key:SetRecordInteractive", "3e26dfe2a13a9e3b6525fb3c4f4a54da79a464c061f95eaa9fadbaf1ee041f9a"},
		{"interactive_cli.go", "openSession", "key-site", "lit:instances", "b9c99fbe10d5483f3531ef9d7c51b033deeb3fdf1ca2d64aa23900cf77802512"},
		{"internal/host/runrelay.go", "bucketRunSink.Pickup", "record-writer", "key:SetRecordRun", "4a6697ba281c55c20f24d5d98b93c97d98f707aaa036fd1c38f121e32f92b775"},
		{"internal/host/runrelay.go", "bucketRunSink.Finish", "record-writer", "key:SetRecordRun", "f2b4f7d8552f1fb674fda3ba5581e7bad73381df9f66bc63b640d6aa2a166929"},
		{"internal/runs/chunker.go", "StorePut", "nonrecord", "sel:Put", "f0f32756f9a7620ff2c6022606663918de07f7d914f3b41568c1e076cbbd3805"},
		{"internal/console/apirunsbox.go", "Server.relayPickup", "record-writer", "key:SetRecordRun", "d06ff8cfee5c391e13559bb504b72d6f4748c4758a2b19fce220f4846b51c628"},
		{"internal/console/apirunsbox.go", "Server.relayFinish", "record-writer", "key:SetRecordRun", "111f2d0b82df1a5a43db9de4db42460f0f2da68bc7bb1bf4e654ba978733d241"},
		{"internal/console/apirunsbox.go", "Server.putRunGrant", "nonrecord", "sel:Put", "dfe2af1b1ddc08230e1ec91de8714a6e0f18d61b21225934dfbf8ffb1f197e28"},
		{"internal/console/apirunsbox.go", "Server.relayChunk", "nonrecord", "sel:Put", "88ae3066378d390befb706ac5fd2911827f56a731154b2040f3b5e72ea17c856"},
	}
	for _, a := range added {
		for _, e := range entries {
			if e.File == a.File && e.Unit == a.Unit {
				panic("rootfs-apps-6 addition of a listed unit " + a.File + ":" + a.Unit)
			}
		}
	}
	return append(entries, added...)
}
