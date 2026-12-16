package main

// notScanned names the tracked files the gate does not scan at all. Nothing
// in them is read by gitleaks, so a credential committed in one of them is
// NOT found.
//
// They hold sha256 digests of source, not secrets: the census test files pin
// a digest per unit, and the design checklist pins a digest per file in its
// source_hashes. gitleaks' generic rule reads a digest after a key-like word
// as a key, and no allowance can tell a digest from a 64-character hex key,
// so these files are left out whole, by name, rather than judged by shape.
//
// Each entry is a whole repository path, compared for equality: no globs, no
// directory prefixes, no patterns. A file renamed away from its entry is
// scanned under its new name, and the gate fails while an entry names a path
// that git does not track, so a stale entry cannot later cover a new file.
//
// The list holds only the files gitleaks flags. A census file not listed here
// is scanned like any other; if a new census layer turns the step red with
// digest findings, check that every finding is a digest, then add the file's
// exact path below.
var notScanned = []string{
	"implementation/always-awake-consumers.json",
	"internal/provision/agent_start_demo_3_census_test.go",
	"internal/provision/claim_empty_cohort_fix1_census_test.go",
	"internal/provision/console_remote_instances_census_test.go",
	"internal/provision/demo_census_test.go",
	"internal/provision/domains_plan_2a_census_test.go",
	"internal/provision/edge_asset_cache_1_census_test.go",
	"internal/provision/fleet_first_reconcile_speed_5_census_test.go",
	"internal/provision/fleet_public_routes_census_test.go",
	"internal/provision/fleet_seeded_create_1_census_test.go",
	"internal/provision/fleet_seeded_create_2_census_test.go",
	"internal/provision/fleet_seeded_create_3_census_test.go",
	"internal/provision/instance_egress_sizes_census_test.go",
	"internal/provision/instance_restore_658_census_test.go",
	"internal/provision/linked_deployments_slice1_census_test.go",
	"internal/provision/named_units_param_114_census_test.go",
	"internal/provision/nearest_region_a_census_test.go",
	"internal/provision/nearest_region_b_census_test.go",
	"internal/provision/operator_pages_census_test.go",
	"internal/provision/plan14_e_write_census_test.go",
	"internal/provision/plan14_p3_census_test.go",
	"internal/provision/plan9_b8_census_test.go",
	"internal/provision/platform_mail_submission_census_test.go",
	"internal/provision/region_ha_g2_fixes_census_test.go",
	"internal/provision/regional_domains_447_census_test.go",
	"internal/provision/retire_app_lock_407_census_test.go",
	"internal/provision/retire_window_415_census_test.go",
	"internal/provision/rootfs_apps_4_census_test.go",
	"internal/provision/s3_polling_4_task1_census_test.go",
	"internal/provision/s3_polling_4_task2_census_test.go",
	"internal/provision/s3_polling_4_task7_census_test.go",
	"internal/provision/sec_h2_flat_tier_census_test.go",
	"internal/provision/self_serve_moves1_census_test.go",
	"internal/provision/signin_gate_census_test.go",
	"internal/provision/stateless_placement_census_test.go",
	"internal/provision/stateless_replicas_4_drill1_census_test.go",
	"internal/provision/stateless_scale_2_fleet_sizes_census_test.go",
	"internal/provision/team_scoped_credentials_census_test.go",
}
