// Code generated from the approved copy reviews of 2026-11-15 (#1076,
// reviews nsylvafbb5botywl3ptw475hrm and fcgjjoxcauzpiycl3g752zxlca, both
// approved without edits). Apply later edits through copy review, not by
// hand.

package console

// freeStorageCopy is the member-facing text for self-serve storage, forced
// scanning and the hourly email limit (#1076).
var freeStorageCopy = map[string]string{
	"store.scan_required.environment": "your plan's object storage is always scanned for viruses, and scanning covers only the app's own store. leave out --environment",
	"store.scan_required.no_engine":   "your plan's object storage is always scanned for viruses, and this deployment can't scan right now. try again later",
	"store.scan_required.encrypted":   "your plan's object storage is always scanned for viruses, and a scanner can't read client-encrypted objects. use --plaintext for a store on this plan",
	"store.scan_required.unfinished":  "the store was created, but virus scanning didn't switch on. run `carlos store create` again to finish",
	"store.pane.included":             "Included with your plan",
	"billing.limit.email_hour":        "%s emails an hour",
	"billing.limit.storage_scanned":   "Object storage scanned for viruses",
	"mail.plan_hour.paused":           "plan: %d of %d emails this hour, held back until the next UTC hour",
	"store.scan_required.instance":    "your plan's object storage is always scanned for viruses, and scanning covers only the app's own store, so its instances can't have storage of their own",
	"mail.plan_hour.resumed":          "hourly email hold cleared on the UTC hour roll",
}
