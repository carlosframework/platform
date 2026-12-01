package provision

// instanceSenders1WriteCensusInventory is the instance senders slice 1
// review of the record-write census (design
// 2026-11-30-instance-senders-on-submission, plan
// 2026-11-30-instance-senders-1-own-address). The slice adds instance
// senders' address grants: create-only keys under
// apps/<account>/<app>/email/addresses/ (mail.AddressKey), beside the sender
// records under email/senders/. Neither is an instance record
// (apps/<account>/<app>/instances/); none of it builds a record key, calls a
// record writer or writes a record.
func instanceSenders1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), secH2FlatTierWriteCensusInventory()...)
	reviewed := []censusEntry{
		// The address uniqueness key: claimAddressKey's one Put of
		// apps/<account>/<app>/email/addresses/<canonical>.json
		// (mail.AddressKey), conditional on the etag it read (create-only
		// when absent). Not a record key.
		// SwitchOff gains a read-only refusal before its first write: off is
		// refused while any instance sender exists (instance senders
		// decision 1). Its existing Put of the sender record is unchanged;
		// kinds and class unchanged, only the digest moves.
		{"internal/mail/submission.go", "claimUnserializedSwitchOff", "reference", "id:Put", "98aebeb90079f8a6e4fc1fe39f8ad04d26f77704f5b9b48c30371201f965ca12"},
		// The route table gains the instance-sender doors
		// (/api/cli/apps/{account}/{app}/instances/{host}/email...) and the
		// per-instance switch: route patterns, not record keys. Kinds and
		// class unchanged, only the digest moves.
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "4e887a6dcce4fc86007b76641843413168cac5d6466a31ff5a43b175b82f3d59"},
		// The linked-deployment policy refuses those same doors. Map
		// entries only; kinds and class unchanged, only the digest moves.
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "28ae50ebd0506ab5f037c5183ec28853a1fd81ef8c1f2f6fed61771544642974"},
		// The CLI builds the doors' URL path (.../instances/<host>/email):
		// a request path, never a record key. Writes nothing.
		{"mail_instance_cli.go", "instanceSenderPath", "key-site", "lit:instances", "6ae1ac8ad58e4253dfc85ffd588b1fc071708924bccb631ce899040b596c8e3b"},
		{"internal/mail/addresses.go", "claimAddressKey", "nonrecord", "sel:Put", "3fe6cf3dcebeba663fd5d3f4925baa8c15240ac29572b09a57d271611f655a15"},
	}
	for _, r := range reviewed {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			entries = append(entries, r)
		}
	}
	return entries
}
