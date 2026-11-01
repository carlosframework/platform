package provision

// Record-write census entries for the probe-burst limit (#491, branch
// design-probe-burst-491), layered on durability3aBranchFix3bWriteCensusInventory
// (main's newest at 5887f944). Reviewed by the branch author against the
// source; the census approval is recorded on #280 with the root-read card
// (docs/superpowers/notes/census-proposal-probe-burst-limit.md).
//
// Three re-pins, no class or kinds change, no unit added:
//   - main.go main (key-site): dispatches the new `carlos protection` verb
//     (case "protection": runProtection(args)) and names it in the usage
//     text; its instances and sidecars literals are unchanged. It writes no
//     record.
//   - internal/console/server.go NewServer (key-site): registers the
//     Protection tab's switch, POST /a/{sqid}/apps/{app}/protection/setting
//     (handleAppProtectionSetting). The handler writes the app's
//     telemetry.json through the existing updateAppTelemetry (telemetry.Update
//     of telemetry.AppKey), as the Analytics tab's switch does; not an
//     instance or sidecar record. The instances literal is unchanged.
//   - internal/console/authcli.go Server.registerCLIRoutes (key-site):
//     registers GET /api/cli/apps/{account}/{app}/telemetry
//     (handleAPITelemetryGet), a read of the app's telemetry.json under the
//     PUT's own gate. It writes nothing. The instances and sidecars literals
//     are unchanged.
func probeBurstLimitWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), durability3aBranchFix3bWriteCensusInventory()...)
	repins := []censusEntry{
		// probe-burst limit: the `carlos protection` dispatch; the same literals.
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "75ce67235056e9f639ae00999d41a095748937cfc5210d3aa92135043d1f342f"},
		// probe-burst limit: the Protection tab's switch route; the same literal.
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "ce1da6771104c3cbef44283bed3e1d5b3543ddbd83ec78966848da94496d5b63"},
		// probe-burst limit: the CLI's telemetry GET route; the same literals.
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "705416a19e491a6dfeb5925c5da061a84afeeb7c27909a83f9cc6977a13ab07b"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("probe-burst-limit re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("probe-burst-limit re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
