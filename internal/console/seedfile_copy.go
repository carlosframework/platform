package console

// The console's copy for file seeds (#1139), verbatim from the copy table
// of docs/superpowers/plans/2026-11-20-fleet-seeded-create.md. Every row
// here is approved (Paul, 2026-11-20). %s fill in the order the table
// names.
const (
	// FS-13: the delete door's 202 for a file seed it aborted; %s is the
	// host. The console sends it, the CLI prints it.
	fileSeedDeletingCopy = "%s is being deleted. Its hostname is free again once its box has cleaned up."
	// FS-15: a region record outside this console's region; %s is the
	// console's region, then the host. In place of the import's SD-N118.
	fileSeedRegionCopy = "a seeded instance runs in this console’s region, %s. To run %s elsewhere, create it here and then run carlos move."
	// FS-16: in place of haImportSentence for a file seed; %s is the region.
	fileSeedHACopy = "%s has high availability turned on. seeded instances are not available there yet"
	// FS-17: in place of SD-N51 for a file seed; the door aborts the seed
	// as it answers.
	fileSeedMismatchCopy = "the upload does not match the file this create began with, so it was not kept."
	// FS-20: %s is the app.
	fileSeedPoolCopy = "%s places its instances in a pool, so it cannot take a seeded instance."
	// FS-25: capital T, as its sibling SD-N3.
	fileSeedFloorCopy = "This deployment’s seeds floor does not allow seed files yet. An operator publishes it again with carlos system seeds-floor publish."

	// FS-41: an import object whose kind is neither absent nor "file". Only a hand-written API call reaches it; the CLI sends one or
	// the other.
	fileSeedKindCopy = "kind must be file, or left out for an import"
	// FS-42: the begin's audit row; %s is the host, then the
	// first 12 characters of the sha256, then %d the length.
	fileSeedBeganAudit = "began seeding %s from a file (%s, %d bytes)"
	// FS-43: the upload's audit row; %s is the host.
	fileSeedUploadedAudit = "uploaded the seed file for %s"
)
