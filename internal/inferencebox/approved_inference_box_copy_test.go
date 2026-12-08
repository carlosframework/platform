package inferencebox

import (
	"bufio"
	"os"
	"regexp"
	"strings"
	"testing"
)

// approvedBoxCopy is docs/superpowers/notes/inference-box-copy.md's
// "Approved strings" table, copied verbatim, for the tasks in pinnedTasks.
// A string changes only with a new copy review: change the note first, then
// this table, then the code. Tasks 2 to 4 add their rows and their task
// (preflight F25). Task 2's rows follow Task 1's, then Task 3's.
var approvedBoxCopy = []struct {
	key, task, text string
}{
	{"env.no_store", "1", "neither CARLOS_DEPLOYMENT_BUCKET nor CARLOS_DEPLOYMENT_DIR is set; this gateway runs only on a platform box"},
	{"env.fleet", "1", "CARLOS_FLEET is set; this gateway runs only on a platform box because its store must write to the deployment bucket"},
	{"env.no_pubkey", "1", "CARLOS_RELEASE_PUBKEY is not set; add it to /etc/carlos/host.env, then restart carlos-inference.service"},
	{"env.root", "1", "refusing to run as root: root-owned -wal or -shm files would lock carlos-inference out of its database; run this as carlos-inference"},
	// The note's Follow-up (plan 4 Task 0): a directory-only box's own line.
	{"env.dir_store", "1", "CARLOS_DEPLOYMENT_DIR is set but CARLOS_DEPLOYMENT_BUCKET is not; the gateway needs a deployment bucket and does not run on a directory store"},
	{"keyfile.missing", "1", "%s does not exist; place the vendor key file there (mode 0640, owner root:carlos-inference), then start carlos-inference.service"},
	{"keyfile.too_large", "1", "%s is over 64 KiB; check that the vendor key file contains only the required settings"},
	{"keyfile.mode", "1", "%s has mode %s; it must be a regular file with mode 0640"},
	{"keyfile.owner", "1", "%s is owned by %s; set its owner to root:carlos-inference"},
	{"keyfile.syntax", "1", "%s is not valid JSON (error at byte %d); fix the JSON at that position"},
	{"keyfile.unknown_field", "1", "%s has an unknown field %s; remove it or use a supported field"},
	{"keyfile.version", "1", "%s: v must be 1; set v to 1"},
	{"keyfile.no_vendors", "1", "%s names no vendor; add a vendor under vendors"},
	{"keyfile.bad_name", "1", "%s: vendor name %s must be 1 to 32 lower-case letters, digits or hyphens; rename it"},
	{"keyfile.empty_key", "1", "%s: vendor %s has an empty key; add its key"},
	{"keyfile.no_caps", "1", "%s: vendor %s has no caps; add the caps object for its provider"},
	{"keyfile.bad_caps", "1", "%s: vendor %s: caps: %s"},
	{"keyfile.bad_base_url", "1", "%s: vendor %s: base_url must start with https://, or use http:// only for a loopback address"},
	{"keyfile.alert", "1", "ALERT: vendor key file %s not reloaded: %s; the keys loaded before stay in use"},
	{"keyfile.restart", "1", "vendor key file %s: vendor %s was added or removed, or its base_url or caps changed; restart carlos-inference.service to apply the change"},
	{"usage.restore", "2", "usage: carlos inference restore confirm [-accept <fingerprint>]"},
	{"flag.accept", "2", "the fingerprint printed by restore confirm; the gateway then serves that database"},
	{"reason.new", "2", "new database"},
	{"reason.restored", "2", "restored from the replica"},
	{"reason.changed", "2", "the file changed, or the gateway restarted before a confirm"},
	{"confirm.not_root", "2", "run this as root: only root can confirm a restore"},
	{"confirm.gateway_down", "2", "the gateway is not running on this box; start carlos-inference.service, then run this again"},
	{"confirm.forbidden", "2", "the gateway refused this user; only root can confirm a restore"},
	{"confirm.not_pending", "2", "nothing to confirm: the database on this box is already confirmed"},
	{"confirm.mismatch", "2", "that fingerprint does not match this database; run carlos inference restore confirm and check the facts again"},
	{"confirm.ok", "2", "confirmed: the gateway starts serving this database, and the replicator ships it within 10 s"},
	{"confirm.recovery_failed", "2", "confirmed, but recovery failed: %s; the gateway retries every 30 s and the replicator ships the database meanwhile; see journalctl -u carlos-inference.service"},
	{"confirm.not_confirmed", "2", "not confirmed: %s; the database does not show as confirmed yet; run carlos inference restore confirm again to see its state"},
	{"confirm.unknown", "2", "confirm sent, but the result is unknown: %s; run carlos inference restore confirm to check the state"},
	{"print.header", "2", "restore pending: %s"},
	{"print.serves_nothing", "2", "the gateway on this box serves nothing until this database is confirmed"},
	{"print.this_box", "2", "this box       %s"},
	{"print.gateway_box_same", "2", "gateway_box    %s (the signed object names this box)"},
	{"print.gateway_box_other", "2", "gateway_box    %s (the signed object names another box)"},
	{"print.gateway_box_unknown", "2", "gateway_box    unknown"},
	{"print.move_hint", "2", "moving the gateway here? confirm, then set CONSOLE_INFERENCE_BOX to %s"},
	{"print.not_move", "2", "otherwise, do not confirm on this box"},
	{"print.src_restored", "2", "restored database"},
	{"print.src_hb", "2", "heartbeat %s"},
	{"print.fact_restored", "2", "last settlement %s, revision %d"},
	{"print.fact_hb", "2", "written %s, revision %d"},
	{"print.newest", "2", "(newest; compared below)"},
	{"print.hb_missing", "2", "none in the bucket"},
	{"print.hb_unreadable", "2", "could not be read: %s"},
	{"print.hb_pending", "2", "written %s by this gateway while pending; it shows the restored database, not the state before the restore"},
	{"print.no_comparison", "2", "no heartbeat from before the restore to compare with"},
	{"print.none", "2", "none"},
	{"print.balances_title", "2", "available balance, by account"},
	{"print.col_account", "2", "account"},
	{"print.col_restored", "2", "restored"},
	{"print.col_hb", "2", "heartbeat"},
	{"print.credits_title", "2", "credit ids applied, by account"},
	{"print.col_cr_restored", "2", "restored / all time"},
	{"print.col_cr_hb", "2", "heartbeat / 90 days"},
	{"print.col_cr_object", "2", "signed / object"},
	{"print.col_cr_missing", "2", "signed, not / restored"},
	{"print.signed_will_apply", "2", "the gateway applies signed credits it has not restored once it serves"},
	{"print.refused", "2", "refused credit ids, not counted above: %s"},
	{"print.object_expired", "2", "signed object revision %d expired at %s; its credits are shown for comparison only"},
	{"print.object_bad", "2", "signed object not shown: %s"},
	{"print.captured", "2", "facts captured at %s, when the gateway started"},
	{"print.run", "2", "to serve this database, run:"},
	{"print.accept_line", "2", "carlos inference restore confirm -accept %s"},
	{"print.dont", "2", "if anything looks wrong, do not confirm; stop carlos-inference.service and restore again"},
	// Task 3.
	{"flag.flush", "3", "wait for the replica to hold the database's final write, then exit (the replicator unit's stop step)"},
	{"ensure.remove", "3", "cannot remove %s before restoring: %s; check the error, then retry the restore"},
	{"ensure.list", "3", "cannot list the replica, so no database was created: %s; fix replica access, then retry"},
	{"ensure.restore", "3", "restoring from the replica failed: %s; fix the error, then retry"},
	{"ensure.check", "3", "the restored database failed its check and was not used: %s; fix the cause, then restore again"},
	{"replicate.waiting", "3", "waiting for carlos inference restore confirm: nothing is replicated until the database is confirmed"},
	{"replicate.confirm_error", "3", "cannot read whether the database is confirmed: %s; checking again in 10 s"},
	{"replicate.old_litestream", "3", "%s reports %s; the replicator needs litestream 0.5 or later (0.5.15 is tested); install a supported version"},
	{"replicate.config_header", "3", "# GENERATED by carlos inference replicate at every start; do not edit"},
	{"flush.nothing", "3", "nothing to ship: the database is not confirmed, so it was never replicated"},
	{"flush.shipped", "3", "final WAL shipped: write_seq %d"},
	{"flush.behind", "3", "replica behind: local %d (marker %s), replica %d (marker %s); delete nothing; fix bucket access, start both units, then stop them again"},
	{"flush.confirm_error", "3", "cannot read whether the database is confirmed: %s"},
	// The note's Follow-up (plan 4 Task 0): Flush's own line for a copy
	// that fails its check.
	{"flush.check", "3", "the replica's copy failed its check, so a restore from it would be refused: %s; delete nothing; start both units, then stop them again"},
	// Task 4.
	{"serve.label_empty", "4", "waiting for this box's label; the gateway starts when the label is set"},
	{"serve.label_invalid", "4", "waiting for a valid box label: %s is not one"},
	{"serve.pending", "4", "restore pending (%s): the gateway serves nothing until root runs carlos inference restore confirm on this box"},
	{"serve.vendor", "4", "vendor %s: %s"},
	{"serve.recover", "4", "recovery at start failed: %s; the unit will restart and try again"},
}

// pinnedTasks are the plan tasks whose rows approvedBoxCopy carries.
var pinnedTasks = map[string]bool{"1": true, "2": true, "3": true, "4": true}

// pinnedAhead are rows of a later task that the code already uses, pinned
// early. Empty since Task 3 pinned flush.confirm_error, which restore
// confirm and Flush both print.
var pinnedAhead = map[string]bool{}

// boxCopyInCode maps each pinned key to the text the code uses.
var boxCopyInCode = map[string]string{
	"env.no_store":              msgEnvNoStore,
	"env.fleet":                 msgEnvFleet,
	"env.no_pubkey":             msgEnvNoPubkey,
	"env.root":                  msgEnvRoot,
	"env.dir_store":             msgEnvDirStore,
	"keyfile.missing":           msgKeyMissing,
	"keyfile.too_large":         msgKeyTooLarge,
	"keyfile.mode":              msgKeyMode,
	"keyfile.owner":             msgKeyOwner,
	"keyfile.syntax":            msgKeySyntax,
	"keyfile.unknown_field":     msgKeyUnknownField,
	"keyfile.version":           msgKeyVersion,
	"keyfile.no_vendors":        msgKeyNoVendors,
	"keyfile.bad_name":          msgKeyBadName,
	"keyfile.empty_key":         msgKeyEmptyKey,
	"keyfile.no_caps":           msgKeyNoCaps,
	"keyfile.bad_caps":          msgKeyBadCaps,
	"keyfile.bad_base_url":      msgKeyBadBaseURL,
	"keyfile.alert":             msgKeyAlert,
	"keyfile.restart":           msgKeyRestart,
	"usage.restore":             UsageRestore,
	"flag.accept":               FlagAccept,
	"reason.new":                ReasonNew,
	"reason.restored":           ReasonRestored,
	"reason.changed":            ReasonChanged,
	"confirm.not_root":          msgConfirmNotRoot,
	"confirm.gateway_down":      msgConfirmGatewayDown,
	"confirm.forbidden":         msgConfirmForbidden,
	"confirm.not_pending":       msgConfirmNotPending,
	"confirm.mismatch":          msgConfirmMismatch,
	"confirm.ok":                msgConfirmOK,
	"confirm.recovery_failed":   msgConfirmRecoveryFailed,
	"confirm.not_confirmed":     msgConfirmNotConfirmed,
	"confirm.unknown":           msgConfirmUnknown,
	"print.header":              msgPrintHeader,
	"print.serves_nothing":      msgPrintServesNothing,
	"print.this_box":            msgPrintThisBox,
	"print.gateway_box_same":    msgPrintGatewayBoxSame,
	"print.gateway_box_other":   msgPrintGatewayBoxOther,
	"print.gateway_box_unknown": msgPrintGatewayBoxUnknown,
	"print.move_hint":           msgPrintMoveHint,
	"print.not_move":            msgPrintNotMove,
	"print.src_restored":        msgPrintSrcRestored,
	"print.src_hb":              msgPrintSrcHB,
	"print.fact_restored":       msgPrintFactRestored,
	"print.fact_hb":             msgPrintFactHB,
	"print.newest":              msgPrintNewest,
	"print.hb_missing":          msgPrintHBMissing,
	"print.hb_unreadable":       msgPrintHBUnreadable,
	"print.hb_pending":          msgPrintHBPending,
	"print.no_comparison":       msgPrintNoComparison,
	"print.none":                msgPrintNone,
	"print.balances_title":      msgPrintBalancesTitle,
	"print.col_account":         msgPrintColAccount,
	"print.col_restored":        msgPrintColRestored,
	"print.col_hb":              msgPrintColHB,
	"print.credits_title":       msgPrintCreditsTitle,
	"print.col_cr_restored":     msgPrintColCrRestored,
	"print.col_cr_hb":           msgPrintColCrHB,
	"print.col_cr_object":       msgPrintColCrObject,
	"print.col_cr_missing":      msgPrintColCrMissing,
	"print.signed_will_apply":   msgPrintSignedWillApply,
	"print.refused":             msgPrintRefused,
	"print.object_expired":      msgPrintObjectExpired,
	"print.object_bad":          msgPrintObjectBad,
	"print.captured":            msgPrintCaptured,
	"print.run":                 msgPrintRun,
	"print.accept_line":         msgPrintAcceptLine,
	"print.dont":                msgPrintDont,
	"flag.flush":                FlagFlush,
	"ensure.remove":             msgEnsureRemove,
	"ensure.list":               msgEnsureList,
	"ensure.restore":            msgEnsureRestore,
	"ensure.check":              msgEnsureCheck,
	"replicate.waiting":         msgReplicateWaiting,
	"replicate.confirm_error":   msgReplicateConfirmError,
	"replicate.old_litestream":  msgReplicateOldLitestrm,
	"replicate.config_header":   msgReplicateConfigHeader,
	"flush.nothing":             msgFlushNothing,
	"flush.shipped":             msgFlushShipped,
	"flush.behind":              msgFlushBehind,
	"flush.confirm_error":       msgConfirmStateUnreadable,
	"flush.check":               msgFlushCheck,
	"serve.label_empty":         msgServeLabelEmpty,
	"serve.label_invalid":       msgServeLabelInvalid,
	"serve.pending":             msgServePending,
	"serve.vendor":              msgServeVendor,
	"serve.recover":             msgServeRecover,
}

// TestApprovedBoxCopyPinned: the code's text is the pinned table's.
func TestApprovedBoxCopyPinned(t *testing.T) {
	seen := map[string]bool{}
	for _, row := range approvedBoxCopy {
		if seen[row.key] {
			t.Fatalf("%s pinned twice", row.key)
		}
		seen[row.key] = true
		got, ok := boxCopyInCode[row.key]
		if !ok {
			t.Errorf("%s: no code text mapped", row.key)
			continue
		}
		if got != row.text {
			t.Errorf("%s: code\n got %q\nwant %q", row.key, got, row.text)
		}
		if strings.ContainsRune(row.text, '—') {
			t.Errorf("%s: em dash in approved text", row.key)
		}
	}
	if len(boxCopyInCode) != len(approvedBoxCopy) {
		t.Errorf("code maps %d keys, the table pins %d", len(boxCopyInCode), len(approvedBoxCopy))
	}
}

// TestApprovedBoxCopyMatchesNote: every note row of a pinned task is in
// the table with the same text, and nothing else is.
func TestApprovedBoxCopyMatchesNote(t *testing.T) {
	f, err := os.Open("../../docs/superpowers/notes/inference-box-copy.md")
	if err != nil {
		t.Fatalf("open the copy note: %v", err)
	}
	defer f.Close()
	row := regexp.MustCompile("^\\| `([a-z_.]+)` \\| ([0-9]+) \\| [^|]+ \\| [^|]+ \\| (.+) \\|$")
	note := map[string][2]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if m := row.FindStringSubmatch(sc.Text()); m != nil && (pinnedTasks[m[2]] || pinnedAhead[m[1]]) {
			note[m[1]] = [2]string{m[2], m[3]}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(note) == 0 {
		t.Fatal("no rows read from the note")
	}
	pinned := map[string][2]string{}
	for _, r := range approvedBoxCopy {
		pinned[r.key] = [2]string{r.task, r.text}
	}
	for k, n := range note {
		if p, ok := pinned[k]; !ok {
			t.Errorf("%s: in the note, not pinned", k)
		} else if p != n {
			t.Errorf("%s: note %q, pinned %q", k, n, p)
		}
	}
	for k := range pinned {
		if _, ok := note[k]; !ok {
			t.Errorf("%s: pinned, not in the note for tasks %v", k, pinnedTasks)
		}
	}
}

// TestApprovedUsageInference: UsageInference is the note's approved
// usage.inference block, byte for byte.
func TestApprovedUsageInference(t *testing.T) {
	note, err := os.ReadFile("../../docs/superpowers/notes/inference-box-copy.md")
	if err != nil {
		t.Fatalf("read the copy note: %v", err)
	}
	_, rest, ok := strings.Cut(string(note), "## The usage text, as approved (Task 4, `usage.inference`)")
	if !ok {
		t.Fatal("no usage section in the note")
	}
	_, rest, ok = strings.Cut(rest, "```text\n")
	if !ok {
		t.Fatal("no usage block in the note")
	}
	block, _, ok := strings.Cut(rest, "\n```")
	if !ok {
		t.Fatal("the usage block does not end")
	}
	if UsageInference != block {
		t.Errorf("UsageInference\n%s\nwant the note's\n%s", UsageInference, block)
	}
	if strings.ContainsRune(UsageInference, '—') {
		t.Error("em dash in the usage")
	}
}
