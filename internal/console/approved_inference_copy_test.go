package console

import (
	"os"
	"strings"
	"testing"
)

// The copy gate of inference plan 4 in this package (preflight F15). The
// approved text is docs/superpowers/notes/inference-console-copy.md, whose
// tables are "| `key` | task | where | status | approved |". Task 2 created
// this gate for section C; Tasks 4 to 8 add their keys (D, E, the journal
// lines, B and Task 8's A lines) to inferenceCopyBuilt in the commit that
// writes them. The
// root package's approved_inference_copy_test.go (Task 9) pins A.
const inferenceCopyNotePath = "../../docs/superpowers/notes/inference-console-copy.md"

// inferenceCopyBuilt maps each built key to the text the code carries.
func inferenceCopyBuilt() map[string]string {
	return map[string]string{
		// Task 2: section C.
		"c.rename_page": inferenceRenamePage,
		"c.move_page":   inferenceMovePage,
		"c.err":         strings.TrimPrefix(errInferenceEnabled.Error(), "console: "),
		"c.place_stale": inferencePlaceStale,
		// Task 4: the publisher's refusals and lines (B, D, E).
		"b.no_gateway":     errInferenceNoGateway.Error(),
		"b.no_box":         errInferenceNoBox.Error(),
		"b.no_signing_key": errInferenceNoSigningKey.Error(),
		"b.no_bucket":      errInferenceNoBucket.Error(),
		"b.unsignable":     inferenceUnsignableText,
		"d.behind":         inferenceBehindRun.Error(),
		"e.job_label":      jobLabels["StartInferencePublisher"],
		"log.off_claim":    inferenceOffClaimLog,
		"log.off":          inferenceOffLog,
		"log.bad_url":      InferenceBadURLLog,
		"log.bad_box":      InferenceBadBoxLog,
		"log.unverifiable": inferenceUnverifiableLog,
		// Task 5: enable, disable and drift (B, D).
		"b.behind_enable":        inferenceBehindEnable.Error(),
		"b.lease_held":           inferenceLeaseHeldText,
		"b.lease_held_no_owner":  inferenceLeaseHeldNoOwnerText,
		"b.lease_unavailable":    inferenceLeaseUnavailableText,
		"b.lease_lost":           inferenceLeaseLostText,
		"b.undeliverable":        inferenceUndeliverableText,
		"b.no_seal_key":          errInferenceNoSealKey.Error(),
		"b.keyless_fleet":        inferenceKeylessFleetText,
		"b.not_enabled":          inferenceNotEnabledText,
		"b.no_app":               inferenceNoAppText,
		"b.enabled_unpublished":  inferenceEnabledUnpubText,
		"b.disabled_cleanup":     inferenceDisabledCleanText,
		"b.disabled_unpublished": inferenceDisabledUnpubText,
		// Task 13 (Follow-up 3, awaiting a Luna pass).
		"b.disabled_cleanup_rerun": inferenceDisabledCleanRerunText,
		"d.drifted":                errInferenceDrifted.Error(),
		// Task 6: the operator doors (B), and the section A line the credit
		// wait answers with (credit.pending).
		"b.not_operator":        inferenceNotOperatorText,
		"b.unknown_account":     inferenceUnknownAccountText,
		"b.currency_needed":     inferenceCurrencyNeededText,
		"b.currency_fixed":      inferenceCurrencyFixedText,
		"b.currency_unoffered":  inferenceCurrencyUnofferedText,
		"b.amount_invalid":      inferenceAmountInvalidText,
		"b.amount_zero":         inferenceAmountZeroText,
		"b.amount_too_large":    inferenceAmountTooLargeText,
		"b.note_invalid":        inferenceNoteInvalidText,
		"b.alias_refused":       inferenceAliasRefusedText,
		"b.reasoning_needs_cap": inferenceReasoningNeedsCapText,
		"b.effort_unknown":      inferenceEffortUnknownText,
		"b.price_refused":       inferencePriceRefusedText,
		"b.price_unknown_alias": inferencePriceUnknownAliasText,
		"b.saved_retry":         inferenceSavedRetryText,
		"credit.pending":        inferenceCreditPendingText,
		// Task 7: recover's 409 lines (B).
		"b.recover_conflict": inferenceRecoverConflictText,
		"b.recover_clash":    inferenceRecoverClashText,
		// Task 8: the customer doors (A's cut-offs and no-currency line, D).
		"cutoff.title":           inferenceCutOffTitle,
		"cutoff.reachable":       inferenceCutOffReachable,
		"cutoff.reachable_value": inferenceCutOffReachableValue,
		"cutoff.failing":         inferenceCutOffFailing,
		"cutoff.failing_value":   inferenceCutOffFailingValue,
		"cutoff.replay":          inferenceCutOffReplay,
		"cutoff.replay_value":    inferenceCutOffReplayValue,
		"d.drifted_since":        inferenceDriftedSinceText,
		"models.no_currency":     inferenceModelsNoCurrencyText,
		// Follow-up 2: the door lines that replaced stand-ins.
		"b.price_one_of":    inferencePriceOneOfText,
		"b.recover_busy":    inferenceRecoverBusyText,
		"b.recover_timeout": inferenceRecoverTimeoutText,
		"b.enable_timeout":  inferenceEnableTimeoutText,
	}
}

// inferenceCopyElsewhere are keys built outside this package, each with the
// test that pins it, so the section checks below can account for them.
var inferenceCopyElsewhere = map[string]string{
	"c.fleet_stale_key": "TestFleetsSecretsKeyCLINamesTheInferenceStep (root package)",
}

// inferenceCopyRow is one keyed row of the note.
type inferenceCopyRow struct {
	key, task, section, approved string
}

func parseInferenceCopyNote(t *testing.T) map[string]inferenceCopyRow {
	t.Helper()
	raw, err := os.ReadFile(inferenceCopyNotePath)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]inferenceCopyRow{}
	section := ""
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "## ") {
			section = strings.TrimPrefix(line, "## ")
			continue
		}
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), "| "), " |"), " | ")
		if len(cells) != 5 {
			t.Fatalf("note row has %d cells, want 5: %.60q", len(cells), line)
		}
		key := strings.Trim(cells[0], "`")
		if _, dup := rows[key]; dup {
			t.Fatalf("note key %s appears twice", key)
		}
		rows[key] = inferenceCopyRow{key: key, task: cells[1], section: section, approved: cells[4]}
	}
	return rows
}

func TestApprovedInferenceCopy(t *testing.T) {
	rows := parseInferenceCopyNote(t)
	for key, got := range inferenceCopyBuilt() {
		row, ok := rows[key]
		if !ok {
			t.Errorf("%s is built but the note has no such key", key)
			continue
		}
		if got != row.approved {
			t.Errorf("%s differs from the approved text:\n code %q\n note %q", key, got, row.approved)
		}
		if strings.ContainsAny(got, "—–") {
			t.Errorf("%s carries an em or en dash: %q", key, got)
		}
	}
	// c.err is the store's error, so it keeps the package prefix.
	if !strings.HasPrefix(errInferenceEnabled.Error(), "console: ") {
		t.Errorf("errInferenceEnabled = %q, want the console: prefix", errInferenceEnabled)
	}
	// Every key of a section built so far is accounted for, and every key
	// a built task owns.
	built := inferenceCopyBuilt()
	for _, row := range rows {
		whole := strings.HasPrefix(row.section, "C.") || strings.HasPrefix(row.section, "E.")
		if !whole && row.task != "4" && row.task != "5" && row.task != "6" && row.task != "7" && row.task != "8" {
			continue
		}
		if _, ok := built[row.key]; !ok && inferenceCopyElsewhere[row.key] == "" {
			t.Errorf("section %.1s key %s (task %s) is not pinned", row.section, row.key, row.task)
		}
	}
}
