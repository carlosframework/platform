package console

// Approved copy for the inference operator doors (plan 4 Tasks 6 and 7), verbatim
// from docs/superpowers/notes/inference-console-copy.md section B, pinned by
// approved_inference_copy_test.go. The placeholders fill as that note's
// "How the placeholders fill" says. Tasks 4 and 5 keep their own lines
// beside the code that answers them (inference_publish.go, inference_ops.go).
const (
	// b.not_operator: an operator door, a person off CARLOS_SYSTEM_OPERATORS.
	inferenceNotOperatorText = "inference credits, aliases, prices and recovery need a system operator (CARLOS_SYSTEM_OPERATORS)"
	// b.unknown_account: credit, an account that does not exist or is
	// tombstoned. Names nothing.
	inferenceUnknownAccountText = "no such account"
	// b.currency_needed: an account's first credit with no currency and no
	// billing currency to default to.
	inferenceCurrencyNeededText = "this account has no inference currency and no billing currency; add -currency usd, eur or gbp"
	// b.currency_fixed: the account's fixed currency.
	inferenceCurrencyFixedText = "this account's inference currency is already %s and cannot change; leave out -currency"
	// b.currency_unoffered: the refused currency code.
	inferenceCurrencyUnofferedText = "%s is not offered; use usd, eur or gbp"
	// b.amount_invalid: the amount as sent.
	inferenceAmountInvalidText  = "%s is not an amount: use a number with at most six decimal places"
	inferenceAmountZeroText     = "the amount must not be zero"
	inferenceAmountTooLargeText = "the amount must be between -1000000 and 1000000"
	inferenceNoteInvalidText    = "the note must be at most 200 bytes of printable text"
	// b.alias_refused: the alias, then the validator's rule text with the
	// authority: prefix stripped.
	inferenceAliasRefusedText      = "alias %s refused: %s; nothing was saved"
	inferenceReasoningNeedsCapText = "-reasoning needs -reasoning-in-cap: confirm that the vendor counts reasoning tokens inside max_completion_tokens"
	// b.effort_unknown: the effort as sent.
	inferenceEffortUnknownText = "reasoning effort %s is not one of low, medium, high"
	// b.price_refused: the alias, then the validator's rule text.
	inferencePriceRefusedText = "price for %s refused: %s; nothing was saved"
	// b.price_unknown_alias: the alias.
	inferencePriceUnknownAliasText = "no alias named %s; create it with carlos inference alias set first"
	// b.saved_retry: alias set, price set or credit saved, the publication
	// after the commit failed (202).
	inferenceSavedRetryText = "saved; publishing failed, and the console retries every minute"

	// Task 7, recover's 409 lines, one per difference after the plan.
	// b.recover_conflict: account, console currency, signed list currency.
	inferenceRecoverConflictText = "recover refused: account %s has currency %s in the console and %s in the signed list; nothing changed"
	// b.recover_clash: the credit id.
	inferenceRecoverClashText = "recover refused: credit %s differs between the console and the signed list; nothing changed"

	// Follow-up 2 (the note's "Follow-up 2" table): the door lines that
	// replaced stand-ins.
	//
	// b.price_one_of: price set naming both a currency and vendor, or
	// neither.
	inferencePriceOneOfText = "price set needs exactly one of -currency and -vendor"
	// b.recover_busy: recover gave up on a held lock or rows that kept
	// moving (errInferenceRecoverBusy, errInferenceRecoverMoved).
	inferenceRecoverBusyText = "recover could not finish while inference changes were running; nothing changed, so try again"
	// b.recover_timeout: a recover read ran past its budget.
	inferenceRecoverTimeoutText = "recover timed out reading the bucket or the console's database; nothing changed, so try again"
	// b.enable_timeout: the app. Enable ran past its budget.
	inferenceEnableTimeoutText = "enable did not finish in time; carlos inference status -app %s shows whether it went through, and running enable again is safe"
	// credit.pending (section A): the credit id. The credit wait's pending
	// answer, pointing the operator at the credit wait itself (decision
	// 13), which the answer's "wait" path also names.
	inferenceCreditPendingText = "pending: the gateway has not applied it yet; check again with carlos inference credit wait %s"
)
