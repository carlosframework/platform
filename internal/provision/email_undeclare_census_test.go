package provision

// emailUndeclareWriteCensusInventory is the record-write census for branch
// email-prefix-move (discussions #1895 and #1897: `carlos email undeclare`,
// and a declared prefix must end in _SMTP), layered on
// pqSlice1aWriteCensusInventory (main's newest layer at f8a9e5ea0).
// Reviewed by the branch author against the source. Both record writes
// below are the CAS Put of the app sender (mail.Put) the walks around them
// make; no other record is written and no class changes.
//
// Re-pinned, class and kinds unchanged:
//
//   - claimUnserializedDeclare (walk.go): refuses a prefix that does not end
//     in _SMTP before the same Put, unless the record says the app is
//     delivered under it, and refuses to move a prefix PrefixLocked says
//     variables may stand under.
//   - claimUnserializedEnable (walk.go): refuses the same prefix on an app
//     whose record names no delivery, before it writes anything. Same Put.
//   - claimUnserializedReapEnvironment (walk_environment.go): with no entry
//     for the environment, also deletes the IAM user and caller index entry
//     the index says are this app's. It still Puts only when it has an entry
//     to drop.
//   - routeDecls and linkedPolicies: one line each, the undeclare door,
//     Admin and refused for a linked app like the doors beside it.
//
// Added (reference / id:Put):
//
//   - claimUnserializedUndeclare (undeclare.go): clears the app sender's
//     Declared, Provisioned and Environments blocks and keeps its pause,
//     after the variables and the IAM users are gone.
func emailUndeclareWriteCensusInventory() []censusEntry {
	repins := map[[2]string]censusEntry{
		{"internal/mail/walk.go", "claimUnserializedEnable"}:                      {Class: "reference", Digest: "99c4a9d9509b2e344bedad9751b5d996ee77e9b1f8324c2f463beb003c894aaf"},
		{"internal/mail/walk_environment.go", "claimUnserializedReapEnvironment"}: {Class: "reference", Digest: "06e1a0d05b8164a10874c71954c345edb7b197c57c59267ba95e65c5ff0eddc5"},
		{"internal/mail/walk.go", "claimUnserializedDeclare"}:                     {Class: "reference", Digest: "ecabc61a599230cf49c00762d78b4e074048d74574ae90dd8c286b078a181831"},
		{"internal/console/routedecls.go", "var routeDecls"}:                      {Class: "key-site", Digest: "5edf9acdde64394a0de5a5ff9881d84a60de6ef67036bcd6514717c412733d43"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies"}:                {Class: "key-site", Digest: "398ae5e1ffe39fd71bf60795975110fb92c8b7edc3102490bbdd896b8da54c13"},
	}
	base := pqSlice1aWriteCensusInventory()
	entries := make([]censusEntry, 0, len(base)+1)
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if r, ok := repins[id]; ok {
			if e.Class != r.Class {
				panic("email-undeclare re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = r.Digest
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("email-undeclare re-pins an unlisted unit")
	}
	return append(entries,
		censusEntry{"internal/mail/undeclare.go", "claimUnserializedUndeclare", "reference", "id:Put", "9a90c0be9ce1d847ba066bb3675673a431e245cf8cb651ad1380d8af620c6668"},
	)
}
