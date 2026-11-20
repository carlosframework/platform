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
		{"FS-12", "instances_seedfile.go", "the hostname is free again once its box has cleaned up"},
		{"FS-14", "instances_seedfile.go", "a restore is a plain instance. Drop --seed-file."},
		{"FS-15", "internal/console/seedfile_copy.go", "a seeded instance runs in this console’s region, %s. To run %s elsewhere, create it here and then run carlos move."},
		{"FS-16", "internal/console/seedfile_copy.go", "%s has high availability turned on. seeded instances are not available there yet"},
		{"FS-17", "internal/console/seedfile_copy.go", "the upload does not match the file this create began with, so it was not kept."},
		{"FS-20", "internal/console/seedfile_copy.go", "%s places its instances in a pool, so it cannot take a seeded instance."},
		{"FS-13", "internal/console/seedfile_copy.go", "%s is being deleted. Its hostname is free again once its box has cleaned up."},
		{"FS-41", "internal/console/seedfile_copy.go", "kind must be file, or left out for an import"},
		{"FS-42", "internal/console/seedfile_copy.go", "began seeding %s from a file (%s, %d bytes)"},
		{"FS-43", "internal/console/seedfile_copy.go", "uploaded the seed file for %s"},
		{"FS-25", "internal/console/seedfile_copy.go", "This deployment’s seeds floor does not allow seed files yet. An operator publishes it again with carlos system seeds-floor publish."},
		{"FS-40", "internal/activator/seedfleet.go", "%s could not start from its seed: a copy of data already exists for this hostname."},
		{"docs seed-file", "docs/site/cli.md", "To start a new instance from a SQLite database file you already have, add --seed-file. The file can be up to 4 GiB. The CLI uploads it, the console checks that it is a sound database, and the new instance starts from it the first time it wakes. This is for an app that runs in a region. You can't combine it with --from, and the new instance is an ordinary one, so --kind, --addr and --role don't apply. If the upload or the check fails, nothing is created, and the hostname is free again once its box has cleaned up."},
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
