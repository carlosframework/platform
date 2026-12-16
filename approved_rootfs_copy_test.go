// approved_rootfs_copy_test.go
package main

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The copy gate of the rootfs apps series (Plan 1 Task 1), over the one deck
// every rootfs plan's string table was assembled into:
//
//   - TestRootfsCopyRecordIsComplete: the deck names exactly rootfsCopyIDs;
//   - TestRootfsCopyHasNoEmDash;
//   - TestRootfsBuiltCopyIsApproved: an id in rootfsCopyBuilt is an approved
//     row, so no pending string reaches code or docs;
//   - TestRootfsBuiltCopyIsApplied: a built row's text is in the file it
//     names.
const rootfsCopyRecordPath = "docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md"

// Canonical ids only: two digits from C01 to C99, three digits from C100
// (Plan 4 runs to RFS-4-C146; RFS-4-C147 is the rootfs-default-home follow-up, RFS-4-C155 the /etc/hosts one, RFS-4-C156 the netlink one). No leading zero on a three-digit id, no C00.
var rootfsCopyIDPattern = regexp.MustCompile(`^RFS-[1-6]-C(0[1-9]|[1-9][0-9]{1,2})$`)

// rootfsCopyIDs is the deck's inventory, pinned as a literal list in the
// deck's order: RFS-1-C01 to RFS-1-C99, then each later plan's rows. A
// struck row stays in it: the deck keeps the row for history.
var rootfsCopyIDs = []string{
	// Plan 1
	"RFS-1-C01", "RFS-1-C02", "RFS-1-C03", "RFS-1-C04",
	"RFS-1-C05", "RFS-1-C06", "RFS-1-C07", "RFS-1-C08",
	"RFS-1-C09", "RFS-1-C10", "RFS-1-C11", "RFS-1-C12",
	"RFS-1-C13", "RFS-1-C14", "RFS-1-C15", "RFS-1-C16",
	"RFS-1-C17", "RFS-1-C18", "RFS-1-C19", "RFS-1-C20",
	"RFS-1-C21", "RFS-1-C22", "RFS-1-C23", "RFS-1-C24",
	"RFS-1-C25", "RFS-1-C26", "RFS-1-C27", "RFS-1-C28",
	"RFS-1-C29", "RFS-1-C30", "RFS-1-C31", "RFS-1-C32",
	"RFS-1-C33", "RFS-1-C34", "RFS-1-C35", "RFS-1-C36",
	"RFS-1-C37", "RFS-1-C38", "RFS-1-C39", "RFS-1-C40",
	"RFS-1-C41", "RFS-1-C42", "RFS-1-C43", "RFS-1-C44",
	"RFS-1-C45", "RFS-1-C46", "RFS-1-C47", "RFS-1-C48",
	"RFS-1-C49", "RFS-1-C50", "RFS-1-C51", "RFS-1-C52",
	"RFS-1-C53", "RFS-1-C54", "RFS-1-C55", "RFS-1-C56",
	"RFS-1-C57", "RFS-1-C58", "RFS-1-C59", "RFS-1-C60",
	"RFS-1-C61", "RFS-1-C62", "RFS-1-C63", "RFS-1-C64",
	"RFS-1-C65", "RFS-1-C66", "RFS-1-C67", "RFS-1-C68",
	"RFS-1-C69", "RFS-1-C70", "RFS-1-C71", "RFS-1-C72",
	"RFS-1-C73", "RFS-1-C74", "RFS-1-C75", "RFS-1-C76",
	"RFS-1-C77", "RFS-1-C78", "RFS-1-C79", "RFS-1-C80",
	"RFS-1-C81", "RFS-1-C82", "RFS-1-C83", "RFS-1-C84",
	"RFS-1-C85", "RFS-1-C86", "RFS-1-C87", "RFS-1-C88",
	"RFS-1-C89", "RFS-1-C90", "RFS-1-C91", "RFS-1-C92",
	"RFS-1-C93", "RFS-1-C94", "RFS-1-C95", "RFS-1-C96",
	"RFS-1-C97", "RFS-1-C98", "RFS-1-C99",
	// Plan 2
	"RFS-2-C01", "RFS-2-C02", "RFS-2-C03", "RFS-2-C04",
	"RFS-2-C05", "RFS-2-C06", "RFS-2-C07", "RFS-2-C08",
	"RFS-2-C09", "RFS-2-C10", "RFS-2-C11", "RFS-2-C12",
	// Plan 3
	"RFS-3-C01", "RFS-3-C02", "RFS-3-C03", "RFS-3-C04",
	"RFS-3-C05", "RFS-3-C06", "RFS-3-C07", "RFS-3-C08",
	"RFS-3-C09", "RFS-3-C10", "RFS-3-C11", "RFS-3-C12",
	"RFS-3-C13", "RFS-3-C14", "RFS-3-C15", "RFS-3-C16",
	"RFS-3-C17", "RFS-3-C18", "RFS-3-C19", "RFS-3-C20",
	"RFS-3-C21", "RFS-3-C22", "RFS-3-C23", "RFS-3-C24",
	"RFS-3-C25", "RFS-3-C26", "RFS-3-C27", "RFS-3-C28",
	"RFS-3-C29", "RFS-3-C30", "RFS-3-C31", "RFS-3-C32",
	"RFS-3-C33", "RFS-3-C34",
	// Task 11 end-to-end (approved 2026-10-30): a worker exit with no status
	"RFS-3-C35",
	// Plan 4
	"RFS-4-C01", "RFS-4-C02", "RFS-4-C03", "RFS-4-C04",
	"RFS-4-C05", "RFS-4-C06", "RFS-4-C07", "RFS-4-C08",
	"RFS-4-C09", "RFS-4-C10", "RFS-4-C11", "RFS-4-C12",
	"RFS-4-C13", "RFS-4-C14", "RFS-4-C15", "RFS-4-C16",
	"RFS-4-C17", "RFS-4-C18", "RFS-4-C19", "RFS-4-C20",
	"RFS-4-C21", "RFS-4-C22", "RFS-4-C23", "RFS-4-C24",
	"RFS-4-C25", "RFS-4-C26", "RFS-4-C27", "RFS-4-C28",
	"RFS-4-C29", "RFS-4-C30", "RFS-4-C31", "RFS-4-C32",
	"RFS-4-C33", "RFS-4-C34", "RFS-4-C35", "RFS-4-C36",
	"RFS-4-C37", "RFS-4-C38", "RFS-4-C39", "RFS-4-C40",
	"RFS-4-C41", "RFS-4-C42", "RFS-4-C43", "RFS-4-C44",
	"RFS-4-C45", "RFS-4-C46", "RFS-4-C47", "RFS-4-C147", "RFS-4-C155", "RFS-4-C48",
	"RFS-4-C49", "RFS-4-C50", "RFS-4-C51", "RFS-4-C52",
	"RFS-4-C53", "RFS-4-C54", "RFS-4-C55", "RFS-4-C56",
	"RFS-4-C57", "RFS-4-C156", "RFS-4-C58", "RFS-4-C59", "RFS-4-C60",
	"RFS-4-C61", "RFS-4-C62", "RFS-4-C63", "RFS-4-C64",
	"RFS-4-C65", "RFS-4-C66", "RFS-4-C67", "RFS-4-C68",
	"RFS-4-C69", "RFS-4-C70", "RFS-4-C71", "RFS-4-C72",
	"RFS-4-C73", "RFS-4-C74", "RFS-4-C75", "RFS-4-C76",
	"RFS-4-C77", "RFS-4-C78", "RFS-4-C79", "RFS-4-C80",
	"RFS-4-C81", "RFS-4-C82", "RFS-4-C83", "RFS-4-C84",
	"RFS-4-C85", "RFS-4-C86", "RFS-4-C87", "RFS-4-C88",
	"RFS-4-C89", "RFS-4-C90", "RFS-4-C91", "RFS-4-C92",
	"RFS-4-C93", "RFS-4-C94", "RFS-4-C95", "RFS-4-C96",
	"RFS-4-C97", "RFS-4-C98", "RFS-4-C99", "RFS-4-C100",
	"RFS-4-C148", "RFS-4-C149", "RFS-4-C150", "RFS-4-C151", "RFS-4-C152", "RFS-4-C153", "RFS-4-C154",
	"RFS-4-C101", "RFS-4-C102", "RFS-4-C103", "RFS-4-C104",
	"RFS-4-C105", "RFS-4-C106", "RFS-4-C107", "RFS-4-C108",
	"RFS-4-C109", "RFS-4-C110", "RFS-4-C111", "RFS-4-C112",
	"RFS-4-C113", "RFS-4-C114", "RFS-4-C115", "RFS-4-C116",
	"RFS-4-C117", "RFS-4-C118", "RFS-4-C119", "RFS-4-C120",
	"RFS-4-C121", "RFS-4-C122", "RFS-4-C123", "RFS-4-C124",
	"RFS-4-C125", "RFS-4-C126", "RFS-4-C127", "RFS-4-C128",
	"RFS-4-C129", "RFS-4-C130", "RFS-4-C131", "RFS-4-C132",
	"RFS-4-C133", "RFS-4-C134", "RFS-4-C135", "RFS-4-C136",
	"RFS-4-C137", "RFS-4-C138",
	// Whole-branch review round 2: the mixed-version refusals
	"RFS-4-C139", "RFS-4-C140",
	// Task 8b: carlos ship --check --env
	"RFS-4-C141", "RFS-4-C142", "RFS-4-C143", "RFS-4-C144", "RFS-4-C145", "RFS-4-C146",
	// Plan 5
	"RFS-5-C01", "RFS-5-C02", "RFS-5-C03", "RFS-5-C04",
	"RFS-5-C05", "RFS-5-C06", "RFS-5-C07", "RFS-5-C08",
	"RFS-5-C09", "RFS-5-C10", "RFS-5-C11", "RFS-5-C12",
	"RFS-5-C13", "RFS-5-C14", "RFS-5-C15", "RFS-5-C16",
	"RFS-5-C17", "RFS-5-C18", "RFS-5-C19", "RFS-5-C20",
	"RFS-5-C21", "RFS-5-C22", "RFS-5-C23", "RFS-5-C24",
	"RFS-5-C25", "RFS-5-C26", "RFS-5-C27", "RFS-5-C28",
	"RFS-5-C29", "RFS-5-C30", "RFS-5-C31", "RFS-5-C32",
	"RFS-5-C33", "RFS-5-C34", "RFS-5-C35", "RFS-5-C36",
	"RFS-5-C37", "RFS-5-C38", "RFS-5-C39", "RFS-5-C40",
	"RFS-5-C41", "RFS-5-C42", "RFS-5-C43", "RFS-5-C44",
	// Plan 6
	"RFS-6-C01", "RFS-6-C02", "RFS-6-C03", "RFS-6-C04",
	"RFS-6-C05", "RFS-6-C06", "RFS-6-C07", "RFS-6-C08",
	"RFS-6-C09", "RFS-6-C10", "RFS-6-C11", "RFS-6-C12",
	"RFS-6-C13", "RFS-6-C14", "RFS-6-C15", "RFS-6-C16",
	"RFS-6-C17", "RFS-6-C18", "RFS-6-C19", "RFS-6-C20",
	"RFS-6-C21", "RFS-6-C22", "RFS-6-C23", "RFS-6-C24",
	"RFS-6-C25", "RFS-6-C26", "RFS-6-C27", "RFS-6-C28",
	"RFS-6-C29", "RFS-6-C30", "RFS-6-C31", "RFS-6-C32",
	"RFS-6-C33", "RFS-6-C34", "RFS-6-C35", "RFS-6-C36",
	"RFS-6-C37", "RFS-6-C38", "RFS-6-C39", "RFS-6-C40",
	"RFS-6-C41", "RFS-6-C42", "RFS-6-C43", "RFS-6-C44",
	"RFS-6-C45", "RFS-6-C46", "RFS-6-C47", "RFS-6-C48",
	"RFS-6-C49", "RFS-6-C50", "RFS-6-C51", "RFS-6-C52",
	"RFS-6-C53", "RFS-6-C54", "RFS-6-C55", "RFS-6-C56",
	"RFS-6-C57", "RFS-6-C58", "RFS-6-C59", "RFS-6-C60",
	"RFS-6-C61", "RFS-6-C62", "RFS-6-C63", "RFS-6-C64",
	// Added by the Plan 6 preflight (PF-11), approved by Paul 2026-10-30
	"RFS-6-C65",
	// Plan 6's copy gaps, approved by Paul 2026-10-31
	"RFS-6-C66", "RFS-6-C67", "RFS-6-C68", "RFS-6-C69",
	"RFS-6-C70", "RFS-6-C71", "RFS-6-C72", "RFS-6-C73", "RFS-6-C74", "RFS-6-C75",
	"RFS-6-C76", "RFS-6-C77", "RFS-6-C78", "RFS-6-C79", "RFS-6-C80", "RFS-6-C81", "RFS-6-C82", "RFS-6-C83", "RFS-6-C84",
}

// rootfsCopyStruck is every id the deck marks struck, pinned, so a row can
// neither become struck nor stop being struck without this list changing in
// the same commit. RFS-3-C13 was struck by the Plan 3 pre-flight (row 3.1,
// claims shelved), RFS-3-C25 by Paul's Task 15 round 3 ruling (the floor
// refuses by version), and RFS-4-C03 and C04 by the Plan 4 pre-flight (row
// 4.4): Paul's Task 13 ruling refuses every rootfs place with RFS-3-C24, so
// the plan's own place refusal was never built. RFS-3-C28 by Plan 6 Task 16
// (2026-10-31): runs reach fleet boxes over the console's run door (ruling
// R7), and RFS-6-C62 says so; it was never built. RFS-4-C100 on 2026-11-06
// (rails-guide-run-console): Plan 6 brought carlos run to rootfs rows, and
// RFS-4-C148 to C154 replace it. RFS-1-C15 is live until
// Plan 5 Task 2a strikes it. RFS-1-C13 and RFS-1-C84 on 2026-12-15 (binary
// jit #405 Task 2): jit is no longer rootfs-only, and BJ-C2 and BJ-C1
// replace them.
var rootfsCopyStruck = []string{"RFS-1-C13", "RFS-1-C84", "RFS-3-C13", "RFS-3-C25", "RFS-3-C28", "RFS-4-C03", "RFS-4-C04", "RFS-4-C100"}

// rootfsCopyStatuses are the statuses the deck may carry. struck is the
// rootfs deck's own: a struck row is never reviewed, never built and never
// checked as applied. The older decks keep parseCopyTable's two statuses.
var rootfsCopyStatuses = []string{"pending", "approved", "struck"}

// rootfsCopyBuilt is every id whose text the code or docs carry. The task
// that writes a row's text adds its id here in the same commit, once Paul
// has approved the row.
var rootfsCopyBuilt = []string{
	// Task 2: the manifest's rootfs kind (internal/release/rootfs.go)
	"RFS-1-C01", "RFS-1-C02", "RFS-1-C03", "RFS-1-C04", "RFS-1-C05", "RFS-1-C06", "RFS-1-C07", "RFS-1-C08", "RFS-1-C09", "RFS-1-C10", "RFS-1-C11", "RFS-1-C12", "RFS-1-C14", "RFS-1-C15", "RFS-1-C16", "RFS-1-C17",
	// Task 3: kind and hibernation fixed at ship (internal/release/rootfs_ship.go)
	"RFS-1-C18", "RFS-1-C19", "RFS-1-C20", "RFS-1-C21", "RFS-1-C80", "RFS-1-C81", "RFS-1-C82", "RFS-1-C83",
	// Task 4: image sources and flattening (internal/rootfsimage/errors.go)
	"RFS-1-C45", "RFS-1-C46", "RFS-1-C50", "RFS-1-C51", "RFS-1-C53", "RFS-1-C55", "RFS-1-C78",
	// Task 5: directory sources, mount points, program architecture (internal/rootfsimage/errors.go, dir_other.go)
	"RFS-1-C47", "RFS-1-C52", "RFS-1-C56",
	// Task 6: the squashfs writer's size refusals (internal/rootfsimage/errors.go)
	"RFS-1-C86", "RFS-1-C87",
	// Task 7: processes meet the image (internal/rootfsimage/errors.go)
	"RFS-1-C48", "RFS-1-C54",
	// Task 8: the console's ship door takes rootfs (internal/console/apicli.go, apiship_rootfs.go)
	"RFS-1-C22", "RFS-1-C23", "RFS-1-C24", "RFS-1-C25", "RFS-1-C26", "RFS-1-C27", "RFS-1-C28", "RFS-1-C29", "RFS-1-C79",
	// Task 9: carlos ship --rootfs (cli.go, ship_rootfs.go, apimode_rootfs.go)
	"RFS-1-C30", "RFS-1-C31", "RFS-1-C32", "RFS-1-C33", "RFS-1-C34", "RFS-1-C35", "RFS-1-C36", "RFS-1-C37", "RFS-1-C38", "RFS-1-C39", "RFS-1-C40", "RFS-1-C41", "RFS-1-C42", "RFS-1-C43", "RFS-1-C44",
	// Task 10: the local container runtime (ship_runtime.go)
	"RFS-1-C49", "RFS-1-C57", "RFS-1-C58", "RFS-1-C59", "RFS-1-C88",
	// Task 11: carlos ship --check (ship_check.go, ship_check_probe.go, ship_rootfs.go)
	"RFS-1-C60", "RFS-1-C61", "RFS-1-C62", "RFS-1-C63", "RFS-1-C64", "RFS-1-C65", "RFS-1-C66", "RFS-1-C67", "RFS-1-C68", "RFS-1-C69", "RFS-1-C70", "RFS-1-C71", "RFS-1-C72", "RFS-1-C73", "RFS-1-C74", "RFS-1-C75", "RFS-1-C76", "RFS-1-C77", "RFS-1-C85", "RFS-1-C89",
	// Task 12: the Luna pass on the build strings (internal/rootfsimage/errors.go, archive.go)
	"RFS-1-C90", "RFS-1-C91", "RFS-1-C92", "RFS-1-C93", "RFS-1-C94", "RFS-1-C95", "RFS-1-C96", "RFS-1-C97", "RFS-1-C98",
	// Final review: the scratch pool's per-account refusal names no app (internal/console/seedscratch.go)
	"RFS-1-C99",
	// Plan 2 Task 5: the control service's rootfs start (internal/instancectl/rootfs.go)
	"RFS-2-C07", "RFS-2-C08", "RFS-2-C10",
	// Plan 2 Task 8: the box-side placement refusal (internal/host/rootfsplacement.go)
	"RFS-2-C01", "RFS-2-C02", "RFS-2-C03", "RFS-2-C04", "RFS-2-C05", "RFS-2-C06", "RFS-2-C11", "RFS-2-C12",
	// Plan 2 Task 9: the agent's rootfs start (internal/activator/rootfs.go)
	"RFS-2-C09",
	// Plan 3 Task 7: the rootfs refusal event and its unarmed reason
	// (internal/rolloutwords/words.go), the served-never-empty reason
	// (internal/activator/rootfs_service.go)
	"RFS-3-C12", "RFS-3-C14", "RFS-3-C15",
	// Plan 3 Task 8: the resident restart event (internal/rolloutwords/words.go)
	// and the resident backoff's 503 body (internal/activator/activator.go)
	"RFS-3-C11", "RFS-3-C16",
	// Plan 3 Task 13: the move doors and carlos apps place refuse rootfs
	// instances (internal/console/seedmove.go)
	"RFS-3-C23", "RFS-3-C24",
	// Plan 3 Task 15: the rootfs floor at the console (internal/console/rootfsfloor.go),
	// the override's help (internal/release/layoutintent.go) and a hand-run
	// apply's refusal and warning (internal/host/systemapply.go)
	"RFS-3-C30", "RFS-3-C31", "RFS-3-C32", "RFS-3-C33", "RFS-3-C34",
	// Plan 3 Group R, R1b: the release command's events
	// (internal/rolloutwords/words.go)
	"RFS-3-C03", "RFS-3-C04", "RFS-3-C05", "RFS-3-C06", "RFS-3-C07", "RFS-3-C29",
	// Plan 3 Group R, R2: the release's failure reasons
	// (internal/rolloutwords/words.go)
	"RFS-3-C01", "RFS-3-C02",
	// Plan 3 Group W, W1b: the worker events
	// (internal/rolloutwords/words.go)
	"RFS-3-C08", "RFS-3-C09", "RFS-3-C10",
	// Task 11 end-to-end: a worker exit with no status to tell
	// (internal/rolloutwords/words.go)
	"RFS-3-C35",
	// Plan 4 Task 2: what the creating release says, and where a rootfs row
	// may run (internal/console/rootfs.go)
	"RFS-4-C01", "RFS-4-C02", "RFS-4-C05", "RFS-4-C06", "RFS-4-C07", "RFS-4-C08",
	// Plan 4 Task 3: instance create refuses a seeded or replica rootfs
	// instance (internal/console/rootfs.go)
	"RFS-4-C09", "RFS-4-C10",
	// Plan 4 Task 5: the first rootfs release of an app with binary
	// instances (internal/console/rootfs.go)
	"RFS-4-C11",
	// Plan 4 Task 6: RUNTIME and WORKERS, and the create line (instances_rootfs.go)
	"RFS-4-C12", "RFS-4-C13", "RFS-4-C14", "RFS-4-C15", "RFS-4-C16", "RFS-4-C17", "RFS-4-C18", "RFS-4-C19",
	// Plan 4 Task 8: the sample app's page and README (examples/rails-shop)
	"RFS-4-C20", "RFS-4-C21", "RFS-4-C22", "RFS-4-C23", "RFS-4-C24", "RFS-4-C25", "RFS-4-C26", "RFS-4-C27", "RFS-4-C28", "RFS-4-C29",
	// Plan 4 Task 7: the rootfs contract page, its nav entry and the CLI page's paragraphs (docs/site/rootfs.md, nav.json, cli.md)
	"RFS-4-C30", "RFS-4-C31", "RFS-4-C32", "RFS-4-C33", "RFS-4-C34", "RFS-4-C35", "RFS-4-C36", "RFS-4-C37",
	"RFS-4-C38", "RFS-4-C39", "RFS-4-C40", "RFS-4-C41", "RFS-4-C42", "RFS-4-C43", "RFS-4-C44", "RFS-4-C45",
	"RFS-4-C46", "RFS-4-C47", "RFS-4-C48", "RFS-4-C49", "RFS-4-C50", "RFS-4-C51", "RFS-4-C52", "RFS-4-C53",
	"RFS-4-C54", "RFS-4-C55", "RFS-4-C56", "RFS-4-C57", "RFS-4-C58", "RFS-4-C59", "RFS-4-C60", "RFS-4-C61",
	"RFS-4-C62", "RFS-4-C136", "RFS-4-C137", "RFS-4-C138", "RFS-4-C127", "RFS-4-C128", "RFS-4-C129", "RFS-4-C130",
	// Whole-branch review round 2: a placement with a box below the
	// rootfs floor (internal/console/rootfs.go)
	"RFS-4-C139", "RFS-4-C140",
	// Task 8b: carlos ship --check --env (ship_rootfs.go, docs/site/cli.md);
	// C145 is Task 9's, in rails.md
	"RFS-4-C141", "RFS-4-C142", "RFS-4-C143", "RFS-4-C144", "RFS-4-C146",
	// rootfs-default-home (2026-11-01): HOME is /tmp unless set (docs/site/rootfs.md)
	"RFS-4-C147",
	// rootfs-etc-hosts-1349 (2026-11-22): carlos ship adds /etc/hosts (docs/site/rootfs.md)
	"RFS-4-C155",
	// rootfs-netlink-route-1419 (2026-11-25): rootfs processes read NETLINK_ROUTE (docs/site/rootfs.md)
	"RFS-4-C156",
	// rails-guide-run-console (2026-11-06): Commands and consoles on the
	// Rootfs page and the Rails guide's pointer; RFS-4-C100 struck
	"RFS-4-C148", "RFS-4-C149", "RFS-4-C150", "RFS-4-C151", "RFS-4-C152", "RFS-4-C153", "RFS-4-C154",
	// Plan 4 Task 9: the Rails guide, the Laravel and Django notes, and the Guides nav (docs/site/rails.md, laravel-and-django.md, nav.json)
	"RFS-4-C63", "RFS-4-C64", "RFS-4-C65", "RFS-4-C66", "RFS-4-C67", "RFS-4-C68", "RFS-4-C69", "RFS-4-C70",
	"RFS-4-C71", "RFS-4-C72", "RFS-4-C73", "RFS-4-C74", "RFS-4-C75", "RFS-4-C76", "RFS-4-C77", "RFS-4-C78",
	"RFS-4-C79", "RFS-4-C80", "RFS-4-C81", "RFS-4-C82", "RFS-4-C83", "RFS-4-C84", "RFS-4-C85", "RFS-4-C86",
	"RFS-4-C87", "RFS-4-C88", "RFS-4-C89", "RFS-4-C90", "RFS-4-C91", "RFS-4-C92", "RFS-4-C93", "RFS-4-C94",
	"RFS-4-C95", "RFS-4-C96", "RFS-4-C97", "RFS-4-C98", "RFS-4-C99", "RFS-4-C101", "RFS-4-C102",
	"RFS-4-C103", "RFS-4-C104", "RFS-4-C105", "RFS-4-C106", "RFS-4-C107", "RFS-4-C108", "RFS-4-C109", "RFS-4-C110",
	"RFS-4-C111", "RFS-4-C112", "RFS-4-C113", "RFS-4-C114", "RFS-4-C115", "RFS-4-C116", "RFS-4-C117", "RFS-4-C118",
	"RFS-4-C119", "RFS-4-C120", "RFS-4-C121", "RFS-4-C122", "RFS-4-C123", "RFS-4-C124", "RFS-4-C125", "RFS-4-C126",
	"RFS-4-C131", "RFS-4-C132", "RFS-4-C133", "RFS-4-C134", "RFS-4-C135", "RFS-4-C145",
	// Plan 6 Task 4: the interactive sessions setting
	// (internal/console/apiinteractivesetting.go, apps_swap.go)
	"RFS-6-C38", "RFS-6-C39", "RFS-6-C40", "RFS-6-C41", "RFS-6-C42", "RFS-6-C43", "RFS-6-C44", "RFS-6-C45", "RFS-6-C46", "RFS-6-C47",
	// Plan 6 Task 7a: carlos run on rootfs rows, the rootfs argv on the
	// image's PATH (docs/site/cli.md)
	"RFS-3-C27",
	// Plan 6 Task 10: the console's session door
	// (internal/console/apiinteractive.go)
	"RFS-6-C27", "RFS-6-C32", "RFS-6-C33", "RFS-6-C34", "RFS-6-C35", "RFS-6-C36", "RFS-6-C37",
	// Plan 6 Task 12: the box's session lines in carlos logs
	// (internal/host/interactive.go)
	"RFS-6-C48", "RFS-6-C49", "RFS-6-C50", "RFS-6-C51", "RFS-6-C52", "RFS-6-C53", "RFS-6-C54", "RFS-6-C55", "RFS-6-C56", "RFS-6-C57",
	// Plan 6's copy gaps (approved 2026-10-31): the apps set usage line and
	// its 404 (apps_swap.go), the import abort while a session is open
	// (internal/console/apiinstanceimport.go) and a replaced session's
	// reason (internal/host/interactive.go)
	"RFS-6-C66", "RFS-6-C67", "RFS-6-C68", "RFS-6-C69",
	// Plan 6 Task 13's copy gaps (approved 2026-10-31): carlos help's console
	// line (main.go), C21's three reasons, the signal line and the
	// restore-failure line (interactive_cli.go)
	"RFS-6-C70", "RFS-6-C71", "RFS-6-C72", "RFS-6-C73", "RFS-6-C74", "RFS-6-C75",
	// The Activity sentences for terminal session rows (approved 2026-11-01;
	// internal/console/auditdetail.go)
	"RFS-6-C76", "RFS-6-C77", "RFS-6-C78", "RFS-6-C79", "RFS-6-C80", "RFS-6-C81", "RFS-6-C82", "RFS-6-C83", "RFS-6-C84",
	// Plan 6 Task 13: carlos run -it and carlos console (run.go,
	// interactive_cli.go, interactive_term_other.go); RFS-6-C27 is Task 10's
	"RFS-6-C01", "RFS-6-C02", "RFS-6-C03", "RFS-6-C04", "RFS-6-C05", "RFS-6-C06", "RFS-6-C07", "RFS-6-C08",
	"RFS-6-C09", "RFS-6-C10", "RFS-6-C11", "RFS-6-C12", "RFS-6-C13", "RFS-6-C14", "RFS-6-C15", "RFS-6-C16",
	"RFS-6-C17", "RFS-6-C18", "RFS-6-C19", "RFS-6-C20", "RFS-6-C21", "RFS-6-C22", "RFS-6-C23", "RFS-6-C24",
	"RFS-6-C25", "RFS-6-C26", "RFS-6-C28", "RFS-6-C29", "RFS-6-C30", "RFS-6-C31", "RFS-6-C65",
	// Plan 6 Task 14: the docs (docs/site/cli.md)
	"RFS-6-C58", "RFS-6-C59", "RFS-6-C60", "RFS-6-C61",
	// Plan 6 Task 16: carlos run on fleet boxes over the run door
	// (docs/site/cli.md; the box's lines, internal/host/runrelay.go)
	"RFS-6-C62", "RFS-6-C63", "RFS-6-C64",
}

func mustParseRootfsRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(rootfsCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTableStatuses(string(raw), rootfsCopyRecordPath, rootfsCopyIDPattern, "an RFS-<plan>-C<nn>", rootfsCopyStatuses...)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestRootfsCopyIDPattern(t *testing.T) {
	for _, ok := range []string{"RFS-1-C01", "RFS-6-C99", "RFS-4-C100", "RFS-4-C138"} {
		if !rootfsCopyIDPattern.MatchString(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"RFS-1-C1", "RFS-7-C01", "RFS-0-C01", "RFS-1-C00", "RFS-1-C001", "RFS-4-C0100", "RFS-4-C1000", "RUN-C1", "rfs-1-c01"} {
		if rootfsCopyIDPattern.MatchString(bad) {
			t.Errorf("%s accepted", bad)
		}
	}
}

// The real deck, not a fixture (Astra R2 finding 5): it parses under the
// rootfs statuses, holds three-digit ids, and its struck rows are exactly
// rootfsCopyStruck.
func TestRootfsCopyDeckParses(t *testing.T) {
	rows := mustParseRootfsRecord(t)
	if len(rows) != len(rootfsCopyIDs) {
		t.Fatalf("the deck has %d rows, the inventory %d", len(rows), len(rootfsCopyIDs))
	}
	var three bool
	var struck []string
	for _, r := range rows {
		three = three || r.ID == "RFS-4-C100"
		if r.Status == "struck" {
			struck = append(struck, r.ID)
		}
	}
	if !three {
		t.Error("the deck has no RFS-4-C100: three-digit ids did not parse")
	}
	if !slices.Equal(struck, rootfsCopyStruck) {
		t.Errorf("struck rows %v, pinned %v", struck, rootfsCopyStruck)
	}
	// The older decks' parser still refuses the rootfs-only status.
	src := "| id | file | text | status |\n|---|---|---|---|\n| RFS-1-C01 | a.go | one | struck |\n"
	if _, err := parseCopyTable(src, "x.md", rootfsCopyIDPattern, "an RFS-<plan>-C<nn>"); err == nil || !strings.Contains(err.Error(), "neither pending nor approved") {
		t.Errorf("parseCopyTable accepted struck: %v", err)
	}
	// The variadic form names its statuses in the refusal.
	src = "| id | file | text | status |\n|---|---|---|---|\n| RFS-1-C01 | a.go | one | maybe |\n"
	if _, err := parseCopyTableStatuses(src, "x.md", rootfsCopyIDPattern, "an RFS-<plan>-C<nn>", rootfsCopyStatuses...); err == nil || !strings.Contains(err.Error(), "not one of pending, approved, struck") {
		t.Errorf("parseCopyTableStatuses accepted maybe: %v", err)
	}
}

func TestRootfsCopyRecordIsComplete(t *testing.T) {
	reportAll(t, checkMovesInventory(mustParseRootfsRecord(t), rootfsCopyIDs))
}

func TestRootfsCopyHasNoEmDash(t *testing.T) {
	reportAll(t, checkMovesNoEmDash(mustParseRootfsRecord(t)))
}

func TestRootfsBuiltCopyIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(mustParseRootfsRecord(t), rootfsCopyBuilt))
}

// rootfsAppliedText is a row's text as the code prints it: the deck writes a
// newline as a literal backslash-n, and Markdown needs a backslash before a
// pipe inside a table cell (RFS-1-C34, RFS-5-C36, RFS-6-C41), which Go must
// not print.
func rootfsAppliedText(s string) string {
	return strings.NewReplacer(`\n`, "\n", `\|`, "|").Replace(s)
}

func TestRootfsAppliedTextUnescapes(t *testing.T) {
	if got, want := rootfsAppliedText(`a \| b\nc`), "a | b\nc"; got != want {
		t.Errorf("rootfsAppliedText = %q, want %q", got, want)
	}
}

func TestRootfsBuiltCopyIsApplied(t *testing.T) {
	rows := builtRows(mustParseRootfsRecord(t), rootfsCopyBuilt)
	for i := range rows {
		rows[i].Text = rootfsAppliedText(rows[i].Text)
	}
	reportAll(t, checkRunApplied(rows, "."))
}
