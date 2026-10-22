package provision

// Record-write census entries for db region forward plan 2, layered on
// s3ChangeIndexWriteCensusInventory (main's last at 26fbd042). census-ruling-db-region-forward-2, accepted
// in full by the census owner on #280
// (docs/superpowers/notes/census-proposal-db-region-forward-2.md). The reads
// route is one more key-site line in registerCLIRoutes, and NewServer sets
// the forwarded read's limits and timing beside the db door's; the request,
// the queue entry and cancel are conditional creates under db-reads/ in the
// deployment bucket (admitDBRead, cancelDBRead), never an instance or
// sidecar record: nonrecord. There is no Delete site.
func dbRegionForward2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), s3ChangeIndexWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "35d3200c17e185d556104b3e2662f3ceea3c862b0b4baeeb9c40753db63a7a2e"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "7493342296b6dfa6bc6d2e68e3789fad49e400dbb32a012cee09e215089aa473"},
		{"internal/console/apidbforward.go", "Server.admitDBRead", "nonrecord", "sel:Put", "88e0c06d0210f123d1201642919ac29487053fe1b5225b9e6f65da528b12389c"},
		// BumpSerial checks its context before every write (Astra round 1, P2);
		// still a nonrecord Put of control/serial.
		{"internal/release/serial.go", "BumpSerial", "nonrecord", "sel:Put", "3a85292a5c882fa0d5c10cda06bcef916d033f8adc07db36c6f29bedaed54e72"},
		{"internal/console/apidbforward.go", "Server.cancelDBRead", "nonrecord", "sel:Put", "6d98027ee782321cfbc7cb2c45cf856b959b2c4cd27d95dfbb8a5753fdfbd3a8"},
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
