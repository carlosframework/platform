package provision

// Record-write census entries for the console's Fiesta styling and phone
// navigation (branch console-fiesta-depth, UI commit d54fda7e), layered on
// probeBurstLimitWriteCensusInventory (main's newest at b7802fd8). Reviewed
// independently against the source; no write site, record key or storage
// change is added.
//
// One re-pin, no class or kinds change:
//   - internal/console/server.go NewServer (key-site): registers four GET
//     index pages, /accounts (handleAccountsIndex, behind the session),
//     /a/{sqid}/index (handleAccountIndex, behind account),
//     /a/{sqid}/apps/{app}/index and /a/{sqid}/apps/{app}/settings/index
//     (handleAppIndex, handleAppSettingsIndex, behind accountApp). Each only
//     renders links; none writes. The instances route literal is unchanged.
//
// Three new units in internal/console/mobilenav.go, each key-site for the
// "instances" literal, as the console's other route-literal sites are:
//   - page.AppLinks: the app's tab links; "instances" is the Running tab's
//     key and URL path segment.
//   - page.MobileBack: the phone's back link; "instances" names the Running
//     tab to label the instance detail page's back link.
//   - page.MobileTitle: an app page's phone heading; "instances" looks up
//     the Running tab's label for the instance detail page.
//
// All three are pure methods on page that build navigation links from the
// page's fields. They read no store and write nothing.
func consoleFiestaWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), probeBurstLimitWriteCensusInventory()...)
	repins := []censusEntry{
		// console fiesta: the four GET index routes; the same literal.
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "d3c7f7518b10b470526d97862a58219a21db26fbeb64aae4aea06044fe8f196e"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("console-fiesta re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("console-fiesta re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	additions := []censusEntry{
		// console fiesta: the app's tab links, the Running tab's key and path.
		{"internal/console/mobilenav.go", "page.AppLinks", "key-site", "lit:instances", "2b6d244a05d37ad29a551026a6dcd29d00772ed89273f1c3ff8a67a7d3af1fb5"},
		// console fiesta: the phone back link, labelled from the Running tab.
		{"internal/console/mobilenav.go", "page.MobileBack", "key-site", "lit:instances", "541ff03e4343f63f55e394032bc00733e54aa37af7584655f155ca1f67e9677e"},
		// console fiesta: the phone heading, labelled from the Running tab.
		{"internal/console/mobilenav.go", "page.MobileTitle", "key-site", "lit:instances", "87f0b265943fa52a83295b7f0bacd8e92545dbeda749e655c742877619303b00"},
	}
	for _, a := range additions {
		for _, e := range entries {
			if e.File == a.File && e.Unit == a.Unit {
				panic("console-fiesta addition of an already listed unit " + a.File + ":" + a.Unit)
			}
		}
	}
	return append(entries, additions...)
}
