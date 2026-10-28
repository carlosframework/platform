package provision

// Record-write census entries for team-scoped credentials (#449), layered
// on consolePerfHotRoutesWriteCensusInventory (main's newest at the
// landing merge, ee0661836). Reviewed by the
// branch author; census approval on #280 (Astra). The NEW units write no
// instance or sidecar record: a config bundle (apps/<acct>/<app>/config.json
// or environments/<name>.json), a mail sender record, the relay authority,
// or a route listing. The re-pinned instance writers keep their writer
// classification: each gains a refusal before its existing write.
//
// New:
//   - putManifestAt (appconfig): the ONE write of a config manifest, which
//     applyAt and claimRawSetExecDeliveryAt now call instead of naming Put
//     themselves. It stamps the schema (2 for an owned environment,
//     Manifest.OwnerScope, 1 otherwise) beside the app, so the owner mark
//     and the schema number always travel together: nonrecord.
//   - claimUnserializedEnableEnvironment, claimUnserializedReapEnvironment
//     (mail): an owned environment's own SES credential minted into, and
//     reaped out of, the app sender through the record's Put like every
//     other walk; the five variables go to the environment's bundle
//     through appconfig.ApplyEnvironment: reference.
//
// Re-pinned (classes and kinds unchanged):
//   - Server.handleAPIInstanceList: a team principal's rows filtered
//     before total, counts and the cursor (lit:instances in the URL).
//   - Server.handleAPIInstanceUpdate: a team's addrs and steering refused,
//     a rebind into an owned environment gated on the person's scope and
//     the floor barrier, before the same UpdateRecord, and the binding
//     re-checked under the lock (whole-branch review P2-1).
//   - Server.createRecordMarked, Server.createRecordWithLifetimeLocked:
//     the same lock-held re-check after firstKindRecheck, before the
//     write (P2-1).
//   - Server.handleAPIDomainAttach: a team's shape refusals and the taken
//     answer for a hostname held for an out-of-scope route, before the
//     same claim write.
//   - Server.registerCLIRoutes: thirteen doors registered through
//     cliScopedRoute and the three environment ownership doors added.
//   - Server.relayPublishOnce: one authority entry per owned environment
//     beside the app's, in the same Put of control/relay.json.
//   - claimUnserializedRotate, claimUnserializedRotateFinish (mail): each
//     owned environment's user rotated and finished beside the app's, in
//     the same record Put.
//   - apiSession.instanceSetEnvironment (CLI) is now
//     apiSession.instanceSetEnvironmentScoped, carrying the person's scope.
//
// Removed: applyAt and claimRawSetExecDeliveryAt no longer name Put (they
// write through putManifestAt).

func teamScopedCredentialsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), consolePerfHotRoutesWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apidomains.go", "Server.handleAPIDomainAttach", "key-site", "lit:instances", "7af2bbd201000f8bfc8cefea7fccc13a1177ab73cb55db1bbf903a5a7a789f62"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "4ca69cc1f314f082976cdc6208e1c8710949ee3f9e0f7234bfdbcf2648c38a3f"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "7d63be4a2b85e8d75511be0f58a63e50c63220dddb01f3d88f1a4d75c24a8377"},
		// Whole-branch review P2-1: the owned-environment binding re-checked
		// under the app lock (ownedBindingRecheck, teamenv.go) before the
		// same CreateRecord, lifetime create and UpdateRecord; a refusal
		// before the write, the record-key sites unchanged.
		{"internal/console/hostsused.go", "Server.createRecordMarked", "record-writer", "key:CreateRecord,key:RecordKey", "43ffd805c51807e4840eff5caf1bbd0c32db2329e0c536d27bc710a8f6c47087"},
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked", "key-site", "key:RecordKey", "d2cb529a4f473132b45b06cec3036f67bdaf7b347ab271f60e0ca1ec42a06d56"},
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "2177f3a66b2366239d4e227817b7d9389261e9fef26e01413490d6812889d91c"},
		{"internal/console/relayops.go", "Server.relayPublishOnce", "nonrecord", "sel:Put", "a00c45b447e8bd0d45ed87b2714d13abf610e61152cef6c6495853121b215439"},
		{"internal/mail/walk.go", "claimUnserializedRotate", "reference", "id:Put", "64e0c92ea3de19019fead1c77edd73cbdb20c1b8b25172305139b90fd27f1e00"},
		{"internal/mail/walk.go", "claimUnserializedRotateFinish", "reference", "id:Put", "645ab67dbab23ffec6be0cbd27a24596a6ae2d862bcda286405442cbbf3f0ebe"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("team-scoped-credentials re-pins an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	// Removed and renamed units leave the inventory; the renamed one comes
	// back under its new name below with its class and kinds unchanged.
	removed := map[string]bool{
		"internal/appconfig/store.go:applyAt":                   true,
		"internal/appconfig/store.go:claimRawSetExecDeliveryAt": true,
		"apimode.go:apiSession.instanceSetEnvironment":          true,
	}
	var kept []censusEntry
	var setEnvironment *censusEntry
	for _, e := range entries {
		if e.File == "apimode.go" && e.Unit == "apiSession.instanceSetEnvironment" {
			x := e
			setEnvironment = &x
		}
		if !removed[e.File+":"+e.Unit] {
			kept = append(kept, e)
		}
	}
	if setEnvironment == nil {
		panic("team-scoped-credentials renames an unlisted unit apimode.go:apiSession.instanceSetEnvironment")
	}
	return append(kept,
		censusEntry{"apimode.go", "apiSession.instanceSetEnvironmentScoped", setEnvironment.Class, setEnvironment.Kinds, "731366d973084201853f20525442635ef9792e4629471420b88157efaeb65814"},
		censusEntry{"internal/appconfig/store.go", "putManifestAt", "nonrecord", "sel:Put", "aae1a6c28c72b69a89b28cc6685a646c26f6739c2e74f289f4705bf555c3fd06"},
		censusEntry{"internal/mail/walk_environment.go", "claimUnserializedEnableEnvironment", "reference", "id:Put", "56718c55e7ed930e390042967fb189effa2f6e5bf4c322895e1837e4c6ab56fa"},
		censusEntry{"internal/mail/walk_environment.go", "claimUnserializedReapEnvironment", "reference", "id:Put", "cace8a92e690fc3060e4eb0ef585217f2b3d6c870d9a449cb8821e6c5ac5a7ce"},
	)
}
