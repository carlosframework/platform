// Package backupswords holds the member backups phrases that both the
// console's instance page and `carlos instances backups` show (the labels,
// the chips, the reason lines and the db pull intros) and Show, the one
// set of decisions about which of them an instance gets. One home, so the
// page and the terminal never word or decide one fact two ways. Every string here is
// approved copy, pinned by the member backups copy records
// (docs/superpowers/plans/member-backups-slice1-copy.json and
// member-backups-slice2b-copy.json, ids backups.*).
// {host} and {region} are filled in when the line is shown.
//
// A leaf: it imports nothing of this repo's, so the root CLI can use it
// without taking on the console.
package backupswords

const (
	SavedLabel    = "Last change saved"
	SavedToday    = "today"
	HistoryLabel  = "Go back as far as"
	HistoryDetail = "about 7 days of history"
	TestLabel     = "Restore test"
	TestNone      = "not shown yet"

	// The Restore test tile's words (slice 2b, ids backups.test.*, record
	// docs/superpowers/plans/member-backups-slice2b-copy.json): the result
	// as the value, TestWhen as the detail ({day} is SavedToday or the
	// weekday and date, {time} the UTC clock), and TestAlerted on a second
	// line only when a failure reaches an operator.
	TestPassed  = "Passed"
	TestFailed  = "Failed"
	TestWhen    = "{day} at {time} UTC"
	TestAlerted = "We've been alerted."

	KeepDB    = "Database"
	KeepFiles = "Files on disk"

	ChipCopied      = "Copied"
	ChipNotCopied   = "Not copied"
	ChipNotShown    = "Not shown here"
	ChipNothingYet  = "Nothing yet"
	ChipUnavailable = "Can't read now"

	WhyNoSleep     = "This instance never sleeps, so we don't copy it yet."
	WhyOwnAddress  = "It runs outside the platform, so we can't copy it."
	WhyNotInstance = "{host} is a redirect or site, with no database."
	WhyDemo        = "Demo data isn't kept."
	WhyPooled      = "Copies of pooled instances aren't shown here yet."
	WhyFleet       = "Copies on your own servers aren't shown here yet."
	WhyOtherRegion = "Copies in {region} aren't shown here yet. Use the command line below to get one."
	WhyNothingYet  = "Check back in a minute."

	CLILatest = "The latest copy:"
	CLIAt     = "As it was at a given time:"

	// CLITestRow is the CLI's Restore test row (backups.cli.test.row):
	// {result} is TestPassed or TestFailed, {when} is TestWhen filled in.
	// CLITestRowAlerted (backups.cli.test.row.alerted) is the row when a
	// failure reaches an operator, the note on the same row as the failure
	// (layout decision, Task 0).
	CLITestRow        = "{result}, {when}"
	CLITestRowAlerted = "{result}, {when}. We've been alerted."

	// CLINeedInstance is `carlos instances backups` without --instance,
	// for a credential the console won't list the app's instances to.
	CLINeedInstance = "This credential can't list the app's instances. Name one with --instance."
)
