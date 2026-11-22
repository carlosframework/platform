package console

import "fmt"

// versioningCopy is the store versioning doors' text by copy deck key
// (docs/superpowers/notes/store-versioning-copy-deck.md). DRAFT: it has not
// been through copy review yet. Apply the review's edits here and in the
// deck together, not by hand in one of them.
var versioningCopy = map[string]string{
	"versioning.not_configured":    "store versioning isn't switched on for this deployment (CARLOS_STORE_VERSIONING)",
	"versioning.claims_console":    "store versioning isn't available on this console while host claims are on",
	"versioning.unsupported":       "this deployment's storage service doesn't support bucket versioning",
	"versioning.no_store":          "%s has no store here; run carlos store create --app %s --versioning",
	"versioning.no_bucket":         "this store has no bucket yet",
	"versioning.bad_keep_days":     "old versions must be kept for 30 to 365 days",
	"versioning.keep_days_lowered": "this store keeps old versions for %d days; you can't lower that setting",
	"versioning.permanent":         "versioning can't be turned off once it is on; old versions still expire after the store's retention period",
	"versioning.person_only":       "sign in as a person to turn versioning on; a service credential can't do it",
	"versioning.in_use_by_media":   "this store is set up for media conversion or browser uploads, and both need versioning off",
	"versioning.lifecycle_in_use":  "the bucket has a lifecycle rule this platform didn't write; ask your deployment operator to remove it, then run this again",
	"versioning.bucket_failed":     "versioning is recorded, but the bucket wasn't changed; run the same command again",
	"versioning.create_existing":   "this store already exists; turn versioning on with carlos store versioning on",
	"versions.no_key":              "name the object with --key",
	"versions.bad_key":             "%q isn't an object key",
	"versions.not_versioned":       "this store has never had versioning on, so it keeps no old versions",
	"restore.not_enabled":          "versioning isn't enabled on this store's bucket; run carlos store versioning on for this store, then try again",
	"restore.no_version":           "object %s has no version %s; list its versions with carlos store versions",
	"restore.delete_marker":        "version %s marks a delete, so it holds nothing to restore",
	"restore.already_current":      "version %s is already the current one",
	"restore.too_large":            "version %s is larger than 5 GiB (gibibytes), so restore can't copy it",
	"restore.writes_denied":        "this store refuses uploads because its plan's storage is full; you can't restore into it until space is available",
	"restore.failed":               "object %s may not have been restored; check its current version with carlos store versions before trying again",
	"audit.versioning_on":          "turned versioning on%s, keeping old versions for %d days (cli)",
	"audit.restore":                "restored %s from version %s%s (cli)",
}

// versioningText is the deck's row for key, formatted with args.
func versioningText(key string, args ...any) string {
	if len(args) == 0 {
		return versioningCopy[key]
	}
	return fmt.Sprintf(versioningCopy[key], args...)
}
