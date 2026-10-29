package provision

// Record-write census entries for the fleet secrets key (#366, branch
// design-fleet-secrets-key), layered on regionalDomains447WriteCensusInventory
// (main's newest at the merge of origin/main a8b52609; it was freshBox446WriteCensusInventory at the branch's merge base 1c5db50e). Reviewed by the branch
// author against the source; the census approval is recorded on #280 with the
// root-read card (docs/superpowers/notes/census-proposal-fleet-secrets-key.md).
//
// One new unit, ten re-pins. No re-pin changes a class or a site kind: each
// is a guard, a lock or a parameter type added around an existing site.
//
// New:
//   - Server.recordFleetKeyFP (console): creates the fleet's bucket owner
//     record at release.FleetOwnerKey(acct, fleet) when there is none, else
//     appends one secrets_key_fps fingerprint with If-Match on the etag it
//     read; never removes one, never writes over a record naming another
//     fleet or account. The body is release.FleetOwner, no instance or
//     sidecar record: nonrecord, as its neighbour Server.writeFleetOwner.
//     hostops admits it only as classifyFleetOwner's create or key append.
//
// Re-pinned:
//   - classifyFleetOwner (hostops): admits a second shape beside the create,
//     an If-Match Put that keeps created_at and the old fingerprints as a
//     prefix and appends at least one well-formed, unlisted one; every
//     delete and any other replacement is still refused. Writes nothing:
//     reference.
//   - ClassifyMutation (hostops): comment only, the fleet-owner arm now says
//     create or key append. Reference.
//   - claimUnserializedEnable, claimUnserializedRotate (mail),
//     claimUnserializedEnableEnvironment (mail): the sealPub *ecdh.PublicKey
//     parameter becomes an appconfig.Sealer, so the SMTP password is sealed
//     to the key the console chose (sealKeyFor); the same Put through
//     writeSMTPEnv and the same variables. Reference.
//   - Server.runFrom (console): holds s.lockAccount from the seal key's choice
//     through the grant, released by a defer so a recovered panic in the
//     provisioning does not keep it; the SetRecordSeed write is unchanged.
//   - Server.placeAppTarget (console): takes s.lockAccount before the app
//     lock and refuses, with staleSealedRefusal, an app that has sealed
//     values its target's boxes cannot open, before any write; the same
//     SetRecordRegion write.
//   - Server.handleAPIInstanceList (console): each row also carries the
//     config refusal and the capped flag joined from box reports; a read
//     only.
//   - Server.registerCLIRoutes (console): registers PUT
//     /api/cli/fleets/{account}/{fleet}/secrets-key with the zero svcrole.Set
//     (people only); the route writes no record.
//   - Server.PublishMovesConsole (console): publishes the same record at the
//     same key (control/moves-console.json, PutReplace) with the moves switch
//     off too when the console has a secrets key, so direct-mode secrets set
//     can check the deployment key (branch review R1); its gate moves into
//     publishesConsoleRecord. The body, a moves.ConsoleRecord, is unchanged.
func fleetSecretsKeyWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), namedUnitDelivery114WriteCensusInventory()...)
	repins := []censusEntry{
		// A comment only: the fleet-owner arm now reads "a create, or the fleet secrets key append".
		{"internal/hostops/mutation_classifier.go", "ClassifyMutation", "reference", "str:Put", "9bb6f3b00b65727c7542beda021e7febde8a84b7bdd0d1c068d1846d70552683"},
		// Admits the fleet secrets key append (an If-Match Put that only adds fingerprints) beside the create; still no delete.
		{"internal/hostops/fleetowner_classifier.go", "classifyFleetOwner", "reference", "str:Put", "be145a9c9f12fdf82bd81a1fd4121946cd16e6906e9233a7a205c24e3500acdf"},
		// fleet secrets key #366: the sealPub parameter is an appconfig.Sealer; the SMTP password is sealed to the key sealKeyFor chose; same Put through writeSMTPEnv.
		{"internal/mail/walk.go", "claimUnserializedEnable", "reference", "id:Put", "8b1dac371db42d52eb8268c291a819062b34891f16ae398e5e3b25a4b29daf63"},
		// fleet secrets key #366: as claimUnserializedEnable, for rotate, including each owned environment's writeSMTPEnvIn.
		{"internal/mail/walk.go", "claimUnserializedRotate", "reference", "id:Put", "a8d10072ee6ab6abe2cc2993ea0e99d9c70dd2f2297011b1eb5b06916b5c3caf"},
		// fleet secrets key #366: as claimUnserializedEnable, for an owned environment's enable.
		{"internal/mail/walk_environment.go", "claimUnserializedEnableEnvironment", "reference", "id:Put", "e2921ccb44582e27c23a5cd5866698e95d0c5ca9d65e6a94a1512be5356b2da4"},
		// fleet secrets key #366: holds s.lockAccount from the seal key's choice through the grant (spec 5.2.1), released by a defer in a closure so a recovered panic does not keep it (branch review R1); the SetRecordSeed write is unchanged.
		{"internal/console/apiinstanceseed.go", "Server.runFrom", "record-writer", "key:SetRecordSeed", "53641b306e6bf7e533c5da8fc51b3efcdfe22df6c1e1a92eebe5fb9d14f0afa2"},
		// fleet secrets key #366: takes s.lockAccount before the app lock and refuses an app with sealed values the target's boxes cannot open (staleForTarget, staleSealedRefusal) before any write; the same SetRecordRegion write.
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "4048a452049fd8d0cf60c2a241759469d68d80da16a1d46d7a359db3941d60d9"},
		// fleet secrets key #366: each list row also carries the box-reported config refusal (refusalFor) and the capped flag; a read join, no write.
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "f02c1a1d7f835fc7bcbb8cb80ffe4d43c04736cfb434c3b7db6797b7ae478b6a"},
		// fleet secrets key #366: registers PUT /api/cli/fleets/{account}/{fleet}/secrets-key with the zero svcrole.Set; the route writes no record. Digest recomputed at the merge of origin/main a8b52609, which added the two #447 placements routes to the same unit.
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "78764767c477dabcec653cd73e96517ed51e10fc97a9a38d81f4213f19c482e4"},
		// fleet secrets key #366 (branch review R1): publishes with the moves switch off too when the console has a secrets key (publishesConsoleRecord); the same moves.ConsoleRecord PutReplace at control/moves-console.json.
		{"internal/console/server.go", "Server.PublishMovesConsole", "nonrecord", "sel:PutReplace", "abac1f8d1da7273e7dc17636557acfdc2f31ba8715569d4df615212408787511"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fleet-secrets-key re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("fleet-secrets-key re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries,
		censusEntry{"internal/console/fleetowner.go", "Server.recordFleetKeyFP", "nonrecord", "sel:Put", "693aaab91d581dc53465b4aa7314769867d98cb65e81a2df5c71cb45f05e7a47"},
	)
}
