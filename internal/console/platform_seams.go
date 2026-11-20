package console

// platformSeams is the platform accounts plan's one addition to Server
// (pre-flight C1): the platform lifecycle lock's table and the plan's test
// seams, embedded in Server with a single line. Later tasks of the plan add
// their seams here; nothing else of the plan becomes a Server field. Every
// field's zero value is ready, so &Server{} literals in tests stay safe.
//
// The test seams are unexported func fields, nil in production, the
// lapseBeforeConverge precedent (plangracepass.go).
type platformSeams struct {
	// platformLocks is the platform lifecycle lock's table
	// (lockPlatformLifecycle, applocks.go), keyed by the platform's sqid.
	platformLocks keyedLocks
	// platformMintStep, when set (tests only), is called with "lock" just
	// before customer create takes the platform lifecycle lock, "mint"
	// before MintLinkedAccount and "finish" before CreateLinkedAccount
	// (both in create and when a pending mint is finished). A non-nil error
	// is treated as that step failing. A test may block in it to
	// interleave.
	platformMintStep func(step string) error
	// deleteNowEnter, when set (tests only), is the first statement of
	// deleteAccountNow, before its re-run of deletionRefused: the deletion
	// holds the platform lifecycle lock and, with billing on, the billing
	// hold, and nothing else (Astra r3-2).
	deleteNowEnter func()
	// deleteBeforeTombstone, when set (tests only), is called after
	// deleteAccountNow's re-run of deletionRefused passed, before the
	// bucket's tombstone, under the same locks.
	deleteBeforeTombstone func()
	// updateBeforePlan, when set (tests only), is called by the customer
	// update door after its operator-row pre-check and before the plan
	// change, with no lock held: a test may assign an operator's plan there.
	updateBeforePlan func()
	// platformCredentialBeforeInsert, when set (tests only), is called by
	// the per-customer credential door after its checks (and after it has
	// finished pending mints), before the mint's insert transaction
	// begins, with no lock held: a test may revoke or re-grant there.
	platformCredentialBeforeInsert func()
	// platformHostBeforeCreate, when set (tests only), is called by the
	// platform-host door after its reads (the head, the domain, the
	// manifest and the HA row), just before it hands the request to the
	// create handler, with no lock held: a test may recreate the app there.
	platformHostBeforeCreate func()
}

// platformStep runs the platformMintStep seam, if one is set.
func (s *platformSeams) platformStep(step string) error {
	if s.platformMintStep == nil {
		return nil
	}
	return s.platformMintStep(step)
}
