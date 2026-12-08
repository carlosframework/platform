package main

import (
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/inferencebox"
)

// The copy gate of carlos inference's console verbs (inference plan 4 Task
// 9; preflight F15): section A of the approved note, the one section B
// line the CLI checks itself, the task 9 rows of "Follow-up 2", the usage
// text (preflight F1) and the section F docs text, against the code and
// the docs. internal/console's approved_inference_copy_test.go pins the
// doors' sections.
const inferenceConsoleCopyNote = "docs/superpowers/notes/inference-console-copy.md"

// inferenceConsoleCopyBuilt maps each key to the constant that carries it.
func inferenceConsoleCopyBuilt() map[string]string {
	return map[string]string{
		"usage.alias":              infUsageAlias,
		"usage.price":              infUsagePrice,
		"usage.authority":          infUsageAuthority,
		"usage.enable":             infUsageEnable,
		"usage.disable":            infUsageDisable,
		"usage.status":             infUsageStatus,
		"usage.models":             infUsageModels,
		"usage.credit":             infUsageCredit,
		"flag.app":                 infFlagApp,
		"flag.json":                infFlagJson,
		"flag.credit_account":      infFlagCreditAccount,
		"flag.amount":              infFlagAmount,
		"flag.currency":            infFlagCurrency,
		"flag.note":                infFlagNote,
		"flag.no_wait":             infFlagNoWait,
		"flag.vendor":              infFlagVendor,
		"flag.model":               infFlagModel,
		"flag.input_cap":           infFlagInputCap,
		"flag.max_tokens":          infFlagMaxTokens,
		"flag.max_tokens_cap":      infFlagMaxTokensCap,
		"flag.reasoning":           infFlagReasoning,
		"flag.efforts":             infFlagEfforts,
		"flag.reasoning_in_cap":    infFlagReasoningInCap,
		"flag.price_alias":         infFlagPriceAlias,
		"flag.price_currency":      infFlagPriceCurrency,
		"flag.price_vendor":        infFlagPriceVendor,
		"flag.input":               infFlagInput,
		"flag.cached_input":        infFlagCachedInput,
		"flag.output":              infFlagOutput,
		"flag.confirm":             infFlagConfirm,
		"enable.done":              infEnableDone,
		"enable.already":           infEnableAlready,
		"label.identity":           infLabelIdentity,
		"label.delivered":          infLabelDelivered,
		"enable.delivered_value":   infEnableDeliveredValue,
		"enable.next":              infEnableNext,
		"enable.next_cmd":          infEnableNextCmd,
		"disable.done":             infDisableDone,
		"disable.already":          infDisableAlready,
		"disable.unset":            infDisableUnset,
		"status.head_enabled":      infStatusHeadEnabled,
		"status.head_disabled":     infStatusHeadDisabled,
		"status.head_not_enabled":  infStatusHeadNotEnabled,
		"status.enable_hint":       infStatusEnableHint,
		"status.turning_on":        infStatusTurningOn,
		"status.turning_off":       infStatusTurningOff,
		"status.cleanup_failing":   infStatusCleanupFailing,
		"label.enabled_at":         infLabelEnabledAt,
		"label.routes":             infLabelRoutes,
		"route.adopted":            infRouteAdopted,
		"route.hibernating":        infRouteHibernating,
		"route.restart_failed":     infRouteRestartFailed,
		"route.pending":            infRoutePending,
		"route.agent_too_old":      infRouteAgentTooOld,
		"route.no_delivery":        infRouteNoDelivery,
		"status.no_routes":         infStatusNoRoutes,
		"label.gateway":            infLabelGateway,
		"label.gateway_box":        infLabelGatewayBox,
		"box.same":                 infBoxSame,
		"box.other":                infBoxOther,
		"box.unseen":               infBoxUnseen,
		"box.unset":                infBoxUnset,
		"box.unset_none":           infBoxUnsetNone,
		"label.published":          infLabelPublished,
		"published.value":          infPublishedValue,
		"published.never":          infPublishedNever,
		"status.publish_owed":      infStatusPublishOwed,
		"status.behind_since":      infStatusBehindSince,
		"label.last_recover":       infLabelLastRecover,
		"label.last_restore":       infLabelLastRestore,
		"value.never":              infValueNever,
		"value.none_detected":      infValueNoneDetected,
		"acct.head":                infAcctHead,
		"label.currency":           infLabelCurrency,
		"acct.currency_unset":      infAcctCurrencyUnset,
		"label.balance":            infLabelBalance,
		"acct.balance_unknown":     infAcctBalanceUnknown,
		"acct.stale":               infAcctStale,
		"label.open_grants":        infLabelOpenGrants,
		"label.heartbeat":          infLabelHeartbeat,
		"acct.heartbeat_value":     infAcctHeartbeatValue,
		"label.unapplied":          infLabelUnapplied,
		"acct.unapplied_none":      infAcctUnappliedNone,
		"acct.unknown":             infAcctUnknown,
		"label.apps":               infLabelApps,
		"app.adopted":              infAppAdopted,
		"app.no_routes":            infAppNoRoutes,
		"app.disabled":             infAppDisabled,
		"app.changing":             infAppChanging,
		"app.drifted":              infAppDrifted,
		"models.head":              infModelsHead,
		"models.billing_standin":   infModelsBillingStandin,
		"models.col_model":         infModelsColModel,
		"models.col_input":         infModelsColInput,
		"models.col_cached":        infModelsColCached,
		"models.col_output":        infModelsColOutput,
		"models.col_max":           infModelsColMax,
		"models.col_efforts":       infModelsColEfforts,
		"models.max_value":         infModelsMaxValue,
		"models.no_reasoning":      infModelsNoReasoning,
		"models.none_priced":       infModelsNonePriced,
		"credit.saved":             infCreditSaved,
		"credit.waiting":           infCreditWaiting,
		"credit.applied":           infCreditApplied,
		"credit.refused":           infCreditRefused,
		"credit.pending":           infCreditPending,
		"alias.saved":              infAliasSaved,
		"label.vendor":             infLabelVendor,
		"label.model":              infLabelModel,
		"label.input_cap":          infLabelInputCap,
		"alias.input_cap_value":    infAliasInputCapValue,
		"label.max_tokens":         infLabelMaxTokens,
		"alias.max_tokens_value":   infAliasMaxTokensValue,
		"label.reasoning":          infLabelReasoning,
		"alias.reasoning_value":    infAliasReasoningValue,
		"alias.reasoning_none":     infAliasReasoningNone,
		"price.saved":              infPriceSaved,
		"price.vendor_saved":       infPriceVendorSaved,
		"label.input":              infLabelInput,
		"label.cached_input":       infLabelCachedInput,
		"label.output":             infLabelOutput,
		"price.per_million":        infPricePerMillion,
		"label.price_version":      infLabelPriceVersion,
		"pub.done":                 infPubDone,
		"recover.plan_head":        infRecoverPlanHead,
		"label.bucket_rev":         infLabelBucketRev,
		"label.console_rev":        infLabelConsoleRev,
		"label.publishes_as":       infLabelPublishesAs,
		"label.signed_object":      infLabelSignedObject,
		"recover.obj_verified":     infRecoverObjVerified,
		"recover.obj_none":         infRecoverObjNone,
		"recover.obj_bad":          infRecoverObjBad,
		"recover.retire_head":      infRecoverRetireHead,
		"recover.import_head":      infRecoverImportHead,
		"recover.import_row":       infRecoverImportRow,
		"recover.accounts_head":    infRecoverAccountsHead,
		"recover.aliases_head":     infRecoverAliasesHead,
		"recover.prices_head":      infRecoverPricesHead,
		"recover.none":             infRecoverNone,
		"recover.run":              infRecoverRun,
		"recover.confirm_cmd":      infRecoverConfirmCmd,
		"recover.done":             infRecoverDone,
		"recover.done_retired":     infRecoverDoneRetired,
		"recover.done_imported":    infRecoverDoneImported,
		"recover.publish_failed":   infRecoverPublishFailed,
		"cli.needs_console":        infCliNeedsConsole,
		"cli.needs_flag":           infCliNeedsFlag,
		"cli.alias_needs_name":     infCliAliasNeedsName,
		"cli.price_one_of":         infCliPriceOneOf,
		"b.reasoning_needs_cap":    infBReasoningNeedsCap,
		"usage.credit_wait":        infUsageCreditWait,
		"label.refused":            infLabelRefused,
		"acct.balance_not_listed":  infAcctBalanceNotListed,
		"label.bucket_read":        infLabelBucketRead,
		"acct.bucket_read_value":   infAcctBucketReadValue,
		"acct.lease_lapsed":        infAcctLeaseLapsed,
		"status.turning_off_rerun": infStatusTurningOffRerun,
		"status.cleanup_failed":    infStatusCleanupFailed,
	}
}

type inferenceConsoleCopyRow struct{ task, section, approved string }

func readInferenceConsoleCopyNote(t *testing.T) (string, map[string]inferenceConsoleCopyRow) {
	t.Helper()
	raw, err := os.ReadFile(inferenceConsoleCopyNote)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]inferenceConsoleCopyRow{}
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
		rows[key] = inferenceConsoleCopyRow{task: cells[1], section: section,
			approved: strings.ReplaceAll(cells[4], `\|`, "|")}
	}
	return string(raw), rows
}

// TestApprovedInferenceConsoleCopy: every built string is its approved
// text, and every task 9 key of section A and of Follow-up 2 is built.
func TestApprovedInferenceConsoleCopy(t *testing.T) {
	_, rows := readInferenceConsoleCopyNote(t)
	built := inferenceConsoleCopyBuilt()
	for key, got := range built {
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
	for key, row := range rows {
		ours := row.task == "9" && (strings.HasPrefix(row.section, "A.") || row.section == "Follow-up 2")
		if _, ok := built[key]; ours && !ok {
			t.Errorf("section %q key %s (task 9) is not pinned", row.section, key)
		}
	}
}

// inferenceNoteBlock is the fenced block that opens with fence after
// heading, up to the line that closes it.
func inferenceNoteBlock(t *testing.T, note, heading, fence, closing string) string {
	t.Helper()
	_, rest, ok := strings.Cut(note, heading)
	if !ok {
		t.Fatalf("no %q in the note", heading)
	}
	_, rest, ok = strings.Cut(rest, fence+"\n")
	if !ok {
		t.Fatalf("no %s block under %q", fence, heading)
	}
	block, _, ok := strings.Cut(rest, "\n"+closing+"\n")
	if !ok {
		t.Fatalf("the block under %q does not end", heading)
	}
	return block
}

// TestApprovedInferenceConsoleUsage: carlos inference's usage is section
// A's text (preflight F1), the same text plan 3's note pins
// (TestApprovedUsageInference), every line within 80 columns.
func TestApprovedInferenceConsoleUsage(t *testing.T) {
	note, _ := readInferenceConsoleCopyNote(t)
	block := inferenceNoteBlock(t, note, "## A. The usage text, as approved (Task 9, `usage.inference`)", "```text", "```")
	if inferencebox.UsageInference != block {
		t.Errorf("inferencebox.UsageInference\n%s\nwant section A's\n%s", inferencebox.UsageInference, block)
	}
	for _, l := range strings.Split(block, "\n") {
		if len(l) > 80 {
			t.Errorf("usage line over 80 columns: %q", l)
		}
	}
}

// TestApprovedInferenceConsoleDocs: section F's text is under ### carlos
// inference in docs/site/cli.md word for word (lines may be rewrapped),
// and its one inference guide sentence opens "What your app receives".
func TestApprovedInferenceConsoleDocs(t *testing.T) {
	note, _ := readInferenceConsoleCopyNote(t)
	words := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	f := inferenceNoteBlock(t, note, "## F. The docs text, as approved (Task 9)", "````markdown", "````")
	cli, err := os.ReadFile("docs/site/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(cli), "### carlos inference\n")
	if !ok {
		t.Fatal("docs/site/cli.md has no ### carlos inference")
	}
	section, _, _ = strings.Cut(section, "\n### ")
	for _, para := range strings.Split(f, "\n\n") {
		if !strings.Contains(words(section), words(para)) {
			t.Errorf("### carlos inference in docs/site/cli.md lacks section F's\n%s", para)
		}
	}
	if !strings.Contains(words(section), words(f)) {
		t.Error("section F is not whole and in order under ### carlos inference")
	}
	guide, err := os.ReadFile("docs/site/inference.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(guide), "## What your app receives\n")
	if want := "Turn it on for an app with `carlos inference enable -app <app>`."; !strings.HasPrefix(words(rest), want) {
		t.Errorf("the inference guide's What your app receives does not open with %q", want)
	}
}
