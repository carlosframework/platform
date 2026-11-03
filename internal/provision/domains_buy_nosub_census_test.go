package provision

// Author's record-write classification for domains-buy-nosub; independent
// census review is still required. NewServer adds POST /a/{sqid}/billing/card
// with the billing owner, CSRF, fresh-auth and billing-hold gates. The handler
// reuses customer creation and opens setup Checkout, writing billing state
// and provider customer/session objects only. No deployment record write or
// new read in NewServer; the existing instances literal stays key-site.
func domainsBuyNosubWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), devboxIdentityWriteCensusInventory()...)
	r := censusEntry{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "53e266e2e25e579c89471f34674b8b79dffc805a38151de303d44b2e528144c4"}
	for i, e := range entries {
		if e.File == r.File && e.Unit == r.Unit {
			if e.Class != r.Class || e.Kinds != r.Kinds {
				panic("domains-buy-nosub re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
			}
			entries[i] = r
			return entries
		}
	}
	panic("domains-buy-nosub re-pin of an unlisted unit " + r.File + ":" + r.Unit)
}
