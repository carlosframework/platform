package main

import (
	"os"
	"strings"
	"testing"
)

// Fleet seeded create, slice 1 (docs/superpowers/plans/2026-11-20-fleet-
// seeded-create.md, "Copy table"). Approved: Paul, 2026-11-20. These are the
// rows the first slice wires: the CLI's --seed-file sentences, the console's
// refusals for a file seed on a region, and the docs paragraph. Rows later
// slices wire are pinned when they land. Like approved_platform_accounts_
// copy_test.go, Go rows compare decoded literals byte for byte; the docs row
// is a paragraph of docs/site/cli.md. The table's "was" column is history and
// is not read here.
func TestApprovedFleetSeededCopy(t *testing.T) {
	rows := []struct{ key, path, want string }{
		{"FS-1", "instances_seedfile.go", "start the new instance from this SQLite database file, at most 4 GiB. Not with --from"},
		{"FS-2", "instances_seedfile.go", "use --seed-file or --from, not both"},
		{"FS-3", "instances_seedfile.go", "could not read %s. Check the path, then try again."},
		{"FS-4", "instances_seedfile.go", "%s must be more than 0 bytes and at most 4 GiB"},
		{"FS-5", "instances_seedfile.go", "uploading %s (%s)"},
		{"FS-6", "instances_seedfile.go", "checking %s. A large database can take several minutes."},
		{"FS-7", "instances_seedfile.go", "seed file awaiting upload"},
		{"FS-8", "instances_seedfile.go", "seed file awaiting first start"},
		{"FS-9", "instances_seedfile.go", "seeded from a file %s"},
		{"FS-10", "instances_seedfile.go", "not created: %s"},
		{"FS-11", "instances_seedfile.go", "the seed file was not kept, so %s was not created. Try again."},
		{"FS-12", "instances_seedfile.go", "the hostname is free again once its box has cleaned up, unless other data is stored under it"},
		{"FS-14", "instances_seedfile.go", "a restore is a plain instance. Drop --seed-file."},
		{"FS-15", "internal/console/seedfile_copy.go", "a seeded instance runs in this console’s region, %s. To run %s elsewhere, create it here and then run carlos move."},
		{"FS-16", "internal/console/seedfile_copy.go", "%s has high availability turned on. seeded instances are not available there yet"},
		{"FS-17", "internal/console/seedfile_copy.go", "the upload does not match the file this create began with, so it was not kept."},
		{"FS-20", "internal/console/seedfile_copy.go", "%s places its instances in a pool, so it cannot take a seeded instance."},
		{"FS-13", "internal/console/seedfile_copy.go", "%s is being deleted. Its hostname is free again once its box has cleaned up, unless other data is stored under it."},
		{"FS-41", "internal/console/seedfile_copy.go", "kind must be file, or left out for an import"},
		{"FS-42", "internal/console/seedfile_copy.go", "began seeding %s from a file (%s, %d bytes)"},
		{"FS-43", "internal/console/seedfile_copy.go", "uploaded the seed file for %s"},
		{"FS-25", "internal/console/seedfile_copy.go", "This deployment’s seeds floor does not allow seed files yet. An operator publishes it again with carlos system seeds-floor publish."},
		{"FS-21", "internal/console/seedfile_copy.go", "fleet %s has more than one active box. A seeded instance needs a fleet with one active box for now."},
		{"FS-22", "internal/console/seedfile_copy.go", "could not confirm every box in fleet %s. Try again in a minute."},
		{"FS-23", "internal/console/seedfile_copy.go", "the platform on %s in fleet %s is below the seeds floor. Update it, then try again."},
		{"FS-24", "internal/console/seedfile_copy.go", "claim control is on for %s in fleet %s. Seeded instances are not supported there yet."},
		{"FS-26", "internal/console/seedfile_copy.go", "%s in fleet %s keeps all its instances in one shared directory. A seed file needs a box that keeps each instance in its own."},
		{"FS-27", "internal/console/seedfile_copy.go", "the seed file on the box did not match the upload"},
		{"FS-28", "internal/console/seedfile_copy.go", "the seed file on the box failed its integrity check"},
		{"FS-29", "internal/console/seedfile_copy.go", "a copy of data already exists for this hostname"},
		{"FS-30", "internal/console/seedfile_copy.go", "a copy of its data is still in the fleet’s storage"},
		{"FS-33", "internal/console/seedfile_copy.go", "%s was not created. Its hostname is free again once its box has cleaned up, unless other data is stored under it."},
		{"FS-34", "internal/console/seedfile_copy.go", "%s keeps its hostname while a copy of its data is still in the fleet’s storage, under %s. Remove everything there, and the hostname is free again after the box’s next pass."},
		{"FS-35", "internal/console/seedfile_copy.go", "%s can’t be deleted permanently until its fleet box has cleaned up %s."},
		{"FS-39", "internal/console/seedfile_copy.go", "%s can’t be moved to the trash until its fleet box has cleaned up %s. Delete each with carlos instances delete, then try again."},
		{"FS-36", "internal/console/seedfile_copy.go", "%s/ (after the box’s CARLOS_HIBERNATE_PREFIX, if set)"},
		{"FS-37", "internal/console/seedfile_copy.go", "moves/%s/"},
		{"FS-38", "internal/console/seedfile_copy.go", "%s and %s"},
		{"FS-40", "internal/activator/seedfleet.go", "%s could not start from its seed: a copy of data already exists for this hostname."},
		// Approved: Paul, 2026-12-24, with the "unless" in FS-12, FS-13, FS-33,
		// SD-N132 and the docs row: an undone copy leaves other data where it is.
		{"undo page subject", "internal/console/seedfinish.go", "An undone copy left stored data"},
		{"undo page body", "internal/console/seedfinish.go", "CARLOS undid an instance that %[2]s was creating at %[1]s from a copy. %[1]s still has stored data. CARLOS can't tell whose it is, so it left it there. It may be a customer's.\n\nFind out whose it is before anyone deletes it. CARLOS has no command for that yet."},
		{"SD-N132", "internal/console/apiinstanceseed.go", "could not copy %s, so no instance was created. %s is free again within about 5 minutes, unless other data is stored under it. Try again then."},
		{"docs seed-file", "docs/site/cli.md", "To start a new instance from a SQLite database file you already have, add --seed-file. The file can be up to 4 GiB. The CLI uploads it, the console checks that it is a sound database, and the new instance starts from it the first time it wakes. This works for an app that runs in a region and for an app on a fleet of your own. You can't combine it with --from, and the new instance is an ordinary one, so --kind, --addr and --role don't apply. If the upload or the check fails, nothing is created, and the hostname is free again once its box has cleaned up, unless other data is stored under it."},
		{"docs fleet seed-file", "docs/site/cli.md", "On a fleet of your own, the fleet must have exactly one active box, and that box must keep each instance in its own directory. If the upload or the check fails, or you delete the instance before it first wakes, the hostname stays taken until the fleet's box has cleaned up. If a copy of the data is still in the fleet's bucket, the hostname stays taken after that too, and the delete answer names where the copy is. Remove that host's copy from the fleet's bucket, and the hostname is free again on the box's next pass. For example, if fleet main holds a leftover copy of new.example.com, remove it from main's bucket."},
	}
	for _, row := range rows {
		t.Run(row.key, func(t *testing.T) {
			body, err := os.ReadFile(row.path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(row.path, ".md") {
				if !strings.Contains(string(body), row.want) {
					t.Errorf("%s: missing approved sentence %q", row.path, row.want)
				}
				return
			}
			if !goLiteralMatches(body, func(s string) bool { return s == row.want }) {
				t.Errorf("%s: missing approved string %q", row.path, row.want)
			}
		})
	}
}
