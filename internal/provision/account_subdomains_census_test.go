package provision

// accountSubdomainsWriteCensusInventory is the account subdomains review of
// the record-write census (spec 2026-11-11-account-subdomains-design.md),
// layered on memberBackups2aWriteCensusInventory (main's tip at the second
// merge of main into this branch, 178dcfe5, member backups slice 2a). It
// was first written on linkedDeploymentsSlice1WriteCensusInventory, then
// layered on memberBackups1WriteCensusInventory at the first merge. The
// 2a merge needed no re-pin here: slice 2a's units (dbverify Publish,
// PublishOver and RemoveHost, moves.OfflineManifest) and this inventory's
// do not overlap. Later tasks of the plan add their re-pins and new units
// here.
//
// Task 2 (the namespace claim in internal/domains) adds one unit; no record
// write is added and no existing unit changes:
//   - AttachAccountNamespace (new): writes the account namespace claim at
//     domains.ClaimKey("*.<name>.<apps-domain>"), create-only (Put with
//     ifMatch ""), after a getClaimETag that answers created=false for any
//     claim already at the key. A domains/ claim key, never a record key
//     or prefix. nonrecord / sel:Put, the class of
//     claimRawAttachInstanceCatchall, the claim writer it models.
//     DetachAccountNamespaceAt deletes through release.DeleteIfMatch, which
//     the census does not count as a write site.
//
// Task 5 (console namespace enforcement, spec §4.2 and §4.5) re-digests
// two console units, narrows one provision unit's kinds and adds two
// provision units. No record write is added, moved or removed:
//   - Server.handleAPIDomainAttach (re-pinned): the request context is made
//     before the policy check instead of after the shape checks; the door
//     loads the namespace view (doorNamespaces: one claim listing, only for
//     a host under the apps domain) and refuses before any write when the
//     listing fails or the label's namespace claim did not read; passes the
//     view to domainHostPolicy, domainProver, setDomainCapabilities and the
//     attach core; and refuses a new host, or a catch-all, under a label
//     that is not the account's (attachCreateRefusal, which reads only the
//     host's claim). Refusals and reads only; the instances-literal sites
//     are unchanged. key-site / lit:instances, as before.
//   - Server.attachDomainAs (re-pinned): takes the caller's namespace view
//     (nil loads it, as above), passes it to domainHostPolicy,
//     domainProver, firstRouteOutsideNamespace and attachClaimFirstRoute,
//     and refuses a new host under a label that is not the account's
//     (attachCreateRefusal) right after the policy check, before any claim
//     or record is built. The CreateRecord path after it is unchanged.
//     record-writer / key:CreateRecord, as before.
//   - RecordHostDeclared (kinds narrowed): its record-key walk moved into
//     declaredRecordKeys unchanged (knownAccounts, then
//     listAppSubtree(..., "instances/"), strict on a manifest that does not
//     read and on a partial listing), so the instances literal now sits
//     there; it still matches each key with ParseRecordKey and reads no
//     body. key-site, kinds key:ParseRecordKey (was
//     key:ParseRecordKey,lit:instances).
//   - declaredRecordKeys (new): that walk, returning the keys and the known
//     set; lists keys, reads only account manifests, writes nothing.
//     key-site / lit:instances.
//   - RecordHostDeclaredUnder (new): the same walk, returning every key
//     whose host is a suffix or under it with the account and app the key
//     names (ParseRecordKey); keys only, refuses an empty suffix, writes
//     nothing. The console's walk of what lives under an account
//     subdomain. key-site / key:ParseRecordKey.
//
// Task 5 fix round 1 re-digests the same two console units and adds one; no
// record write is added and no class or kind changes:
//   - Server.handleAPIDomainAttach (re-pinned again): attachCreateRefusal
//     now also returns a pin of the claim revision its decision read, which
//     the door puts on the request context (withClaimPin) for the alias
//     claim write, and a pinned write refused because the claim went or
//     changed answers with the pin's refusal. Refusals only. key-site /
//     lit:instances, as before.
//   - Server.attachDomainAs (re-pinned again): the same pin on the context
//     for its claim writes, and the host-claim first route refused when the
//     decision rested on an existing claim (that path cannot carry the
//     pin). The CreateRecord path is unchanged. record-writer /
//     key:CreateRecord, as before.
//   - pinnedClaimStore.Put (new): the release.Store wrapper the attach's
//     claim write goes through when pinned. Its one key is the claim key
//     (domains.ClaimKey(host)); a Put there is admitted only conditional
//     on the pinned ETag (or create-only when the pin read no claim), any
//     other is refused; other keys pass through unchanged. Never a record
//     key. nonrecord / def:Put,sel:Put, the class of checkedStore.Put.
//
// Task 6 (the console door and canonical URLs, spec §4.3 and §4.8) re-digests
// five console units. No record write is added, moved or removed, and no
// class or kind changes; every change is in what an answer or page shows:
//   - Server.handleAPIInstanceList (re-pinned): one hostCanon for the
//     request (s.canon(ctx)) and PublicHost on each row
//     (recordPublicHost: at most one claim listing, lazily, read only). The
//     listing and the instances-literal sites are unchanged. key-site /
//     lit:instances, as before.
//   - Server.handleAPIInstanceUpdate (re-pinned): answers through
//     publicRecordView instead of recordView, after the write and the
//     serial bump: one claim listing, a failed one logged and the host
//     left as it is. The UpdateRecord path is unchanged. record-writer /
//     key:UpdateRecord, as before.
//   - Server.handleAPIInstanceChannel (re-pinned): the same answer change,
//     in both its no-op and its written answer. record-writer /
//     key:UpdateRecord, as before.
//   - Server.handleAppInstance (re-pinned, fix round 1): the alias list
//     drops the host's own derived name alias when the heading already
//     shows it; a filter over rows already read. key-site /
//     lit:instances, as before.
//   - var routeDecls (re-pinned): four declarations added, the account
//     subdomain door (GET, POST, DELETE /api/cli/accounts/{account}/
//     subdomain) and GET /api/cli/system/subdomain-inventory, all kindCLI
//     with the empty role set; none names a record path, and the
//     instances and sidecars literals are the existing entries'. key-site
//     / lit:instances,lit:sidecars, as before.
//
// The merge of main (member backups slice 1, #898) re-digests two units
// both sides changed; each new digest is the union of the two reviewed
// changes, nothing else, and no class or kind changes:
//   - Server.handleAppInstance: main's detail.Backups read
//     (s.instanceBackups, reads only) after this branch's alias filter.
//     key-site / lit:instances, as before.
//   - var routeDecls: main's backups door
//     (GET /api/cli/apps/{account}/{app}/instances/{host}/backups) beside
//     this branch's four subdomain declarations. key-site /
//     lit:instances,lit:sidecars, as before.
//
// The final review fix wave (spec rev 4, §4.3: remove retires the name)
// re-digests two units and adds one; no record write is added, moved or
// removed, and no class or kind changes:
//   - AttachAccountNamespace (re-pinned): the same create-only Put at
//     domains.ClaimKey("*.<name>.<apps-domain>"), now also answering the
//     ETag that Put returned, so the console's rollback is conditioned on
//     its own write (Astra P2-3). nonrecord / sel:Put, as before.
//   - putNamespace (new): the one Put of the four new namespace writers
//     (RetireAccountNamespace, UnretireAccountNamespace,
//     ReplaceRetiredAccountNamespace, and, until round 2 removed it,
//     RestoreRetiredAccountNamespace), at
//     the same claim key, always conditional on the ETag of the revision
//     the writer read and judged (never create-only, never unconditional);
//     a lost CAS writes nothing. A domains/ claim key, never a record key or
//     prefix. nonrecord / sel:Put, the class of AttachAccountNamespace.
//   - Server.handleAPIInstanceList (re-pinned again): the q filter also
//     matches the row's public_host (recordPublicHost, computed once per
//     row and reused for the answer) as the page filter does (Astra
//     P2-5). Display only; the listing and the instances-literal sites are
//     unchanged. key-site / lit:instances, as before.
//
// Final fix round 2 (Astra final re-review, Important 2) re-digests the two
// namespace Put units; no class or kind changes:
//   - AttachAccountNamespace and putNamespace (re-pinned): each write now
//     also stamps Claim.Revision, 128 random bits in hex, so no two
//     namespace writes have the same bytes or the same ETag. The same Put
//     at the same claim key, create-only and ETag-conditional
//     respectively, as before. nonrecord / sel:Put, as before.
//     RestoreRetiredAccountNamespace is gone (it reached the store only
//     through putNamespace, so it was never a unit): the set door's rollback
//     of an unretire or a replace now retires through
//     RetireAccountNamespace at the door's clock (Important 1).
//
// The create, import and seed doors answer through publicRecordView too;
// the census does not count those functions as units, so they need no pin.
func accountSubdomainsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), memberBackups2aWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/apidomains.go", "Server.handleAPIDomainAttach", "key-site", "lit:instances", "3e0501dbc4e79c6f51274c3e02ac34853d20557474e57dbcae8d30e7742e9b9d"},
		{"internal/console/domainattach.go", "Server.attachDomainAs", "record-writer", "key:CreateRecord", "cad4da6801d2d1fae6381a9420beda4b881ffdc237c84c05877ac68ba509f609"},
		// Task 6.
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "533e9bbe969670811273fdf6aa4c024fdea89205711d19feb893176eeb6050e0"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "88e986f3e2974be31856296d319d74ffb88733c0840283c3ba410fa557e279ec"},
		{"internal/console/channelmove.go", "Server.handleAPIInstanceChannel", "record-writer", "key:UpdateRecord", "ddbabf888417ae76dfdd381d936248585e937698521cdec43a4207427cf0bffc"},
		{"internal/console/instancepage.go", "Server.handleAppInstance", "key-site", "lit:instances", "b9339349258fbdc24c9516d42c833148003aead7207d49308775339285e07d00"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "70d4e4ad42f927ee31ae6d5ffaf57bc9dff39fd074bf5062292fee0d6d845392"},
	}
	// The one classification change, stated as such rather than slipped
	// through a re-pin: the kinds narrow, the class stays.
	reclassified := map[string]censusEntry{
		"internal/provision/recordhost.go:RecordHostDeclared": {"internal/provision/recordhost.go", "RecordHostDeclared", "key-site", "key:ParseRecordKey", "633c6e9bb80c716c98efb708f060060abf6b3eccd9fbc8376e670ffa63f20d72"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("account-subdomains census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("account-subdomains census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	for id, r := range reclassified {
		found := false
		for i, e := range entries {
			if e.File+":"+e.Unit == id {
				if e.Class != r.Class {
					panic("account-subdomains census: class changed for " + id)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("account-subdomains census: reclassification of an unlisted unit " + id)
		}
	}
	return append(entries,
		censusEntry{"internal/domains/namespace.go", "AttachAccountNamespace", "nonrecord", "sel:Put", "93653b4a10e6135e457ae12242d57b1e93a3bcbc3c27d2c4fa2aee19560d4c4f"},
		censusEntry{"internal/domains/namespace.go", "putNamespace", "nonrecord", "sel:Put", "de037943b54b6a95519f21d677bebd28dc8fa0e78c019408507e3f2ef3482b28"},
		censusEntry{"internal/provision/recordhost.go", "declaredRecordKeys", "key-site", "lit:instances", "f396f0bd46328f209ff9f0d966d735a9c25fc3f691298e8815cd29e2ee47c2cf"},
		censusEntry{"internal/provision/recordhost.go", "RecordHostDeclaredUnder", "key-site", "key:ParseRecordKey", "d465d7382b20167ed49b28f4c9c59f45bfe3debea6882aefb4233a443fc9f162"},
		censusEntry{"internal/console/subdomains.go", "pinnedClaimStore.Put", "nonrecord", "def:Put,sel:Put", "a7d301a0ea7fd1f7b48bfa8cd2687a000b38f311715d3458acba4fc35e6500b2"},
	)
}
