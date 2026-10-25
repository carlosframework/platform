package provision

// Record-write census entries for design-edge-rate-limit-358 (#358, the
// per-instance edge rate limit), layered on
// edgeRequestRecordsWriteCensusInventory (main's newest at the second merge
// of origin/main, 9623e47c; main's chain since wake-latency-3 is plans3b,
// rootfsApps1, edgeRequestRecords).
// Reviewed by the branch author; the census owner rules on #280
// (census-ruling-design-edge-rate-limit-358, with the root-read card
// docs/superpowers/notes/census-proposal-design-edge-rate-limit-358.md).
// The record gains rate_limit; both doors that write it are the existing
// typed path, one provision.UpdateRecord under the record's etag. No raw
// record write is added.
//   - Server.handleAPIInstanceUpdate (the instance PATCH) gains a rate_limit
//     field: absent leaves the settings alone, {} clears them, anything else
//     replaces them whole. checkRateLimit (Validate, then the account plan's
//     ceiling) refuses before any write; the record still passes
//     ValidateShape and is written by the same UpdateRecord, and the audit
//     line names rate_limit. Still record-writer.
//   - Server.handleAppRateLimit is new: the Settings page's rate-limit form,
//     handleAppGate's twin (session, CSRF, ValidHostShape, GetRecordETag,
//     checkRateLimit, ValidateShape, then one UpdateRecord under the etag,
//     an audit row and bumpSerial). It sets the four numbers and keeps the
//     record's path rules, or clears the settings. record-writer, like the
//     gate's form.
//   - Server.registerCLIRoutes gains GET .../instances/{host}/rate-limit
//     (handleAPIInstanceRateLimitGet, svcrole Instance), a read that writes
//     nothing; its instance and sidecar literals are unchanged: key-site.
//     Its digest is taken on main's body as of wake-latency-3, which already
//     carries service-runs' run doors (svcrole.Exactly(svcrole.Run) and the
//     GET .../runs key lookup); the one line this branch adds is the route.
//     Re-digested at the second main merge on main's body as of
//     edge-request-records (its GET .../edge-refs/{code} route) plus this
//     branch's one route line.
//   - NewServer registers POST /a/{sqid}/apps/{app}/ratelimit
//     (handleAppRateLimit) beside the gate's form; its instances literal is
//     unchanged: key-site.
//   - Reconcile converges a row's rate_limit column from its record
//     (Registry.SetRateLimit), a registry write, never a record write; its
//     record-key reads (RecordKey, ParseRecordKey) are unchanged: key-site.
//   - main dispatches the new `carlos ratelimit` verb (runRatelimit); its
//     instance and sidecar literals are unchanged: key-site. Re-digested at
//     the second main merge on main's body as of rootfs-apps-1 (its
//     __rootfs-check-probe dispatch) plus this branch's case and help line.
//   - apiSession.instanceRateLimit and instanceSetRateLimit are new CLI
//     clients: they build the console's .../instances/<host> paths (a GET
//     of .../rate-limit, and a PATCH carrying only rate_limit) and write
//     nothing themselves; the console's PATCH door does the write. key-site,
//     like instanceGet and instanceSetGate.
//   - apiSession.instanceRateLimitSettings is new (the final fix wave): a
//     read, not a write. It GETs the console's .../instances/<host> and
//     returns the record's rate_limit as stored (none is the defaults), so
//     `carlos ratelimit set` overlays the stored settings without the
//     counts-bearing .../rate-limit GET; it writes nothing. key-site, like
//     instanceGet.
func edgeRateLimitWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), edgeRequestRecordsWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "6a6979202eb5aba5edda74d60b8939a5db9dc815335221d70a323aed2dc42374"},
		{"internal/console/appsettings.go", "Server.handleAppRateLimit", "record-writer", "key:UpdateRecord", "1da799b014d1e05cd045c8125552737c9a6d4b8cb2c19d9a4b81c4052db7a9cf"},
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "282aeff2566f840477751c10916a3283b58c0e8e6cb6db0f4ac6a0ef0f931c43"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "4343f2a14894c83e13d92b6d6355de37dac460f60e6e1c0695ea1cf6ed3546ad"},
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "5fd01d0295ed60c16c718c0825e0b4ce75d2e541ece2c40fcf07545c26bcc3b3"},
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "9890def95eecd59b9d23e91a01f799b8012ea9574cf89504bd62844eb729a54d"},
		{"apimode.go", "apiSession.instanceRateLimit", "key-site", "lit:instances", "909e1f6e4dd9e800c09f9a956f2457dac9dcfb8955584e26c453608a3d8144b8"},
		{"apimode.go", "apiSession.instanceSetRateLimit", "key-site", "lit:instances", "566a98be38b8b1cde03397b2d1c6edd5633b7fe21c58a14e2c5d8e16be68ab4f"},
		{"apimode.go", "apiSession.instanceRateLimitSettings", "key-site", "lit:instances", "36af94a811d8aae5178b88ac365018a348a3709368aee6b52a02359a5f301421"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			entries = append(entries, r)
		}
	}
	return entries
}
