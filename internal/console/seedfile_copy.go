package console

// The console's copy for file seeds (#1139), verbatim from the copy table
// of docs/superpowers/plans/2026-11-20-fleet-seeded-create.md. Every row
// here is approved (Paul, 2026-11-20). %s fill in the order the table
// names.
const (
	// FS-13: the delete door's 202 for a file seed it aborted; %s is the
	// host. The console sends it, the CLI prints it.
	fileSeedDeletingCopy = "%s is being deleted. Its hostname is free again once its box has cleaned up, unless other data is stored under it."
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
	// FS-21: %s is the fleet. A file seed's record is created unlabelled,
	// so its fleet must have one active box to own it (decision D8).
	fileSeedFleetBoxesCopy = "fleet %s has more than one active box. A seeded instance needs a fleet with one active box for now."
	// FS-22: %s is the fleet. A 503: a box with no fresh, whole heartbeat,
	// or none active; the log names the box.
	fileSeedFleetUnconfirmedCopy = "could not confirm every box in fleet %s. Try again in a minute."
	// FS-23: %s is the boxes, then the fleet.
	fileSeedFleetBelowFloorCopy = "the platform on %s in fleet %s is below the seeds floor. Update it, then try again."
	// FS-24: %s is the boxes, then the fleet.
	fileSeedFleetClaimCopy = "claim control is on for %s in fleet %s. Seeded instances are not supported there yet."
	// FS-26: %s is the boxes, then the fleet. Shown for any box whose
	// layout is not nested (decision D13).
	fileSeedFleetLayoutCopy = "%s in fleet %s keeps all its instances in one shared directory. A seed file needs a box that keeps each instance in its own."
	// FS-25: capital T, as its sibling SD-N3.
	fileSeedFloorCopy = "This deployment’s seeds floor does not allow seed files yet. An operator publishes it again with carlos system seeds-floor publish."

	// FS-27 to FS-30: the reason a fleet file seed's record keeps, mapped
	// from the code its box reports to the fleet seeds door
	// (apifleetseeds.go; the box sends no text, decision D4).
	// FS-27, code mismatch.
	fileSeedBoxMismatchCopy = "the seed file on the box did not match the upload"
	// FS-28, code not-a-database.
	fileSeedBoxIntegrityCopy = "the seed file on the box failed its integrity check"
	// FS-29, code copy-exists.
	fileSeedCopyExistsCopy = "a copy of data already exists for this hostname"
	// FS-30, code copy-in-storage; the record keeps where (held) beside it.
	fileSeedCopyInStorageCopy = "a copy of its data is still in the fleet’s storage"

	// FS-33: %s is the host. The delete door's 409 for an aborted fleet
	// file seed whose box has not yet proved it clean.
	fileSeedHeldCopy = "%s was not created. Its hostname is free again once its box has cleaned up, unless other data is stored under it."
	// FS-34: %s is the host, then the location (FS-36, FS-37 or FS-38).
	// The delete door's 409 for FS-30 with a held place (decision D12).
	fileSeedHeldInStorageCopy = "%s keeps its hostname while a copy of its data is still in the fleet’s storage, under %s. Remove everything there, and the hostname is free again after the box’s next pass."
	// FS-36: held replica; %s is the host. The box's CARLOS_HIBERNATE_PREFIX
	// goes before it, if set: the console never sees that prefix.
	fileSeedHeldReplicaCopy = "%s/ (after the box’s CARLOS_HIBERNATE_PREFIX, if set)"
	// FS-37: held staging; %s is the host.
	fileSeedHeldStagingCopy = "moves/%s/"
	// FS-38: held both; FS-36, then FS-37.
	fileSeedHeldBothCopy = "%s and %s"
	// FS-35: %s is the app, then the hosts. The Trash page's "Delete now"
	// and the trash sweeps' log, while a fleet file seed holds a hostname.
	fileSeedPurgeHeldCopy = "%s can’t be deleted permanently until its fleet box has cleaned up %s."

	// FS-39 (approved, Paul 2026-11-20; slice 3 review P2-1): %s is the app,
	// then the hosts. The trash doors' refusal, and the expiry pass's log,
	// while a fleet file seed holds a hostname: a trashed app's records are
	// skipped by its box, so a seed trashed unfinished could never be
	// rolled back, and the app never purged.
	fileSeedTrashHeldCopy = "%s can’t be moved to the trash until its fleet box has cleaned up %s. Delete each with carlos instances delete, then try again."

	// FS-41: an import object whose kind is neither absent nor "file". Only a hand-written API call reaches it; the CLI sends one or
	// the other.
	fileSeedKindCopy = "kind must be file, or left out for an import"
	// FS-42: the begin's audit row; %s is the host, then the
	// first 12 characters of the sha256, then %d the length.
	fileSeedBeganAudit = "began seeding %s from a file (%s, %d bytes)"
	// FS-43: the upload's audit row; %s is the host.
	fileSeedUploadedAudit = "uploaded the seed file for %s"
)
