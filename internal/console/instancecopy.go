package console

import "github.com/carlosframework/platform/internal/backupswords"

type instanceCopyStrings struct {
	AllChannels, GroupChannel, Open, Observed, Target, LastReading, NoReadings, PendingVersion string
}

var instanceCopy = instanceCopyStrings{
	AllChannels:    "All channels",
	GroupChannel:   "Group by channel",
	Open:           "Open instance",
	Observed:       "Observed version",
	Target:         "Target version",
	LastReading:    "Last reading",
	NoReadings:     "The platform operator needs to enable health reporting for this instance.",
	PendingVersion: "The target version has not been reported yet.",
}

func (p page) InstanceCopy() instanceCopyStrings { return instanceCopy }
func (p page) InstanceQuerySuffix() string       { return instanceQuerySuffix(p.InstanceQuery) }
func (p page) InstanceAllURL() string {
	q := p.InstanceQuery
	q.Health, q.Cursor = "", ""
	suffix := instanceQuerySuffix(q)
	if suffix == "" {
		return "?"
	}
	return suffix
}

// backupsCopyStrings is the instance page's Backups section, the member
// backups copy reviews of 2026-11-11 (record:
// docs/superpowers/plans/member-backups-slice1-copy.json, ids backups.*)
// and 2026-11-12, the Restore test tile (member-backups-slice2b-copy.json,
// ids backups.test.*).
// {host} and {region} are filled in when the line is shown. The strings
// `carlos instances backups` shows too live in internal/backupswords; the
// page-only ones are here.
type backupsCopyStrings struct {
	Heading, SavedLabel, SavedToday, HistoryLabel, HistoryDetail, TestLabel, TestNone string
	KeepHeading, KeepDB, KeepFiles                                                    string
	ChipCopied, ChipNotCopied, ChipNotShown, ChipNothingYet, ChipUnavailable          string
	WhyNoSleep, WhyOwnAddress, WhyNotInstance, WhyDemo, WhyPooled, WhyFleet           string
	WhyOtherRegion, WhyNothingYet                                                     string
	CLISummary, CLILatest, CLIAt                                                      string
	TestPassed, TestFailed, TestWhen, TestAlerted                                     string
}

var backupsCopy = backupsCopyStrings{
	Heading:         "Backups",
	SavedLabel:      backupswords.SavedLabel,
	SavedToday:      backupswords.SavedToday,
	HistoryLabel:    backupswords.HistoryLabel,
	HistoryDetail:   backupswords.HistoryDetail,
	TestLabel:       backupswords.TestLabel,
	TestNone:        backupswords.TestNone,
	KeepHeading:     "What we keep",
	KeepDB:          backupswords.KeepDB,
	KeepFiles:       backupswords.KeepFiles,
	ChipCopied:      backupswords.ChipCopied,
	ChipNotCopied:   backupswords.ChipNotCopied,
	ChipNotShown:    backupswords.ChipNotShown,
	ChipNothingYet:  backupswords.ChipNothingYet,
	ChipUnavailable: backupswords.ChipUnavailable,
	WhyNoSleep:      backupswords.WhyNoSleep,
	WhyOwnAddress:   backupswords.WhyOwnAddress,
	WhyNotInstance:  backupswords.WhyNotInstance,
	WhyDemo:         backupswords.WhyDemo,
	WhyPooled:       backupswords.WhyPooled,
	WhyFleet:        backupswords.WhyFleet,
	WhyOtherRegion:  backupswords.WhyOtherRegion,
	WhyNothingYet:   backupswords.WhyNothingYet,
	CLISummary:      "Use the command line",
	CLILatest:       backupswords.CLILatest,
	CLIAt:           backupswords.CLIAt,
	TestPassed:      backupswords.TestPassed,
	TestFailed:      backupswords.TestFailed,
	TestWhen:        backupswords.TestWhen,
	TestAlerted:     backupswords.TestAlerted,
}

func (p page) BackupsCopy() backupsCopyStrings { return backupsCopy }
