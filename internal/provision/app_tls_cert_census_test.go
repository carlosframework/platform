package provision

// appTLSCertWriteCensusInventory is the record-write census for branch
// app-tls-cert (#2082: a route granted tls-cert reads its own hostname's
// certificate), layered on importNameCheckWriteCensusInventory, main's newest.
// No record field, record writer or write site is new.
//
// Re-pinned, class and kinds unchanged:
//   - runRoute's help and usage text name the tls-cert token;
//   - bootstrapWithGroup stages one more directory, etc/carlos/tls (0750);
//   - tmpfilesConf gains the line for it.
func appTLSCertWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), importNameCheckWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"cli.go", "runRoute", "key-site", "lit:instances", "071514f8305ed98c72ef919fcc0f66189f49381b36ccb6ae7a24aebce8466b7c"},
		{"internal/host/bootstrap.go", "bootstrapWithGroup", "key-site", "lit:instances", "c6350e359869807f7f00b959960a79e6266d9481664b3d51ca068277a66640ea"},
		{"internal/host/bootstrap.go", "const tmpfilesConf", "key-site", "lit:instances", "a4a7ceb02a92487c02a4303c0d3fcc656701d484d28988db65a00218511cbfc9"},
	} {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("app-tls-cert census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("app-tls-cert census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
