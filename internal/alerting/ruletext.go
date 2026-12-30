package alerting

// The words the console and a box's own alert path both say about the
// rules a box evaluates, so the two cannot drift: the console's alertCopy
// reads them from here, and the box's formatAlert (internal/host) does too.
// Approved by the copy review of fleet alerts plan 1 (the deck is
// docs/superpowers/notes/copy-fleet-alerts-1.md). A box message never names
// a channel, so none of these may.

// Labels in front of a message's lines.
const (
	LabelHowLong  = "How long you have"
	LabelWhatToDo = "What to do"
)

// ReadingFormat introduces a rule's last reading in a message.
const ReadingFormat = "Reading: %s."

// RuleText is one rule's display name and its "how long you have" and "what
// to do" lines.
type RuleText struct {
	Title    string
	HowLong  string
	WhatToDo string
}

// BoxRuleText is the text of each rule a box evaluates, by rule ID.
var BoxRuleText = map[string]RuleText{
	"disk_eta": {
		Title:    "Disk full forecast",
		HowLong:  "The last reading gives the time to full.",
		WhatToDo: "Free space on it, or give it a bigger disk before it is full.",
	},
	"disk": {
		Title:    "Disk nearly full",
		HowLong:  "Once it is full, writes fail. It may fill soon.",
		WhatToDo: "Free space on it now, or give it a bigger disk.",
	},
	"mem": {
		Title:    "High memory use",
		HowLong:  "There is no fixed time. If memory runs out, the system stops processes, and apps on the box go down with them.",
		WhatToDo: "Check what is using memory on it.",
	},
	"cpu": {
		Title:    "High CPU use",
		HowLong:  "Nothing is down, but requests are slower while it stays this busy.",
		WhatToDo: "Check what is using it, or move apps to another box.",
	},
	"lag": {
		Title:    "Mail relay behind",
		HowLong:  "Messages are already late. The delay grows until the relay catches up.",
		WhatToDo: "Check the relay on that box.",
	},
	"geoip": {
		Title:    "Location database",
		HowLong:  "Lookups keep using the old data. If the database expires, they stop.",
		WhatToDo: "Check the location data feed.",
	},
	"engine_silent": {
		Title:    "Alert engine silent",
		HowLong:  "Until it runs again, the console sends no alerts. Each box still sends its own.",
		WhatToDo: "Check the console service on that box and restart it if it is stuck.",
	},
	// restarts is per unit: a box reports it as "restarts@<unit>".
	"restarts": {
		Title:    "Restart loop",
		HowLong:  "The service may be down or unreliable after repeated restarts.",
		WhatToDo: "Read the service's journal on that box to find out why it restarted repeatedly.",
	},
	// The nightly restore drill's rules (member backups slice 2a,
	// approved 2026-11-11, docs/superpowers/plans/member-backups-slice2a-copy.json).
	// verify_failed and verify_unverified are per host, reported as
	// "verify_failed@<host>", as is verify_snapshot; verify_coverage is
	// one per box.
	"verify_failed": {
		Title:    "Restore test failed",
		HowLong:  "The live instance is not affected, but its copy may not restore if it's needed.",
		WhatToDo: "Read the drill's journal on that box, then restore the copy by hand with carlos db pull to see what fails.",
	},
	"verify_unverified": {
		Title:    "Restore test not running",
		HowLong:  "Nothing is down, but nobody knows whether this copy would restore.",
		WhatToDo: "Check the reason above. If the instance is moving or was just recreated, it clears on its own.",
	},
	"verify_snapshot": {
		Title:    "No recent full copy",
		HowLong:  "The live instance is not affected, but a restore would take longer. It starts from the older full copy and adds every change backed up since.",
		WhatToDo: "Read the agent's journal on that box for \"compaction failed\" lines with level 9. They say why the full copy failed. If there are none, the instance may never be awake long enough to finish one.",
	},
	"verify_coverage": {
		Title:    "Restore tests behind",
		HowLong:  "Nothing is down. Owners see an old test date until it catches up.",
		WhatToDo: "Give the nightly run more time on that box, or spread its instances over more boxes.",
	},
	// ha_crash_copy is per host (#2176): copies of the database that crashes
	// left are on the box.
	"ha_crash_copy": {
		Title:    CrashCopyTitle,
		HowLong:  CrashCopyHowLong,
		WhatToDo: CrashCopyWhatToDo,
	},
	"backhaul_shed": {
		Title:    BackhaulShedTitle,
		HowLong:  BackhaulShedHowLong,
		WhatToDo: BackhaulShedWhatToDo,
	},
}

// The ha_crash_copy rule's words, every one in this block.
const (
	CrashCopyTitle   = "Database copy kept after a crash"
	CrashCopyHowLong = "There is no fixed time. Up to about a second of writes from just before the crash may be only in this copy. The box keeps up to three of these for an instance, and doesn't keep the copy of a later crash."
	// Plain text and quotes, no backticks: an alert message is plain text.
	CrashCopyWhatToDo = "Follow \"Recover writes after a crash\" in the region HA runbook. The alert clears when you delete the copies."
	// CrashCopyWhat and CrashCopyWhatNone open a message; %s is the box.
	CrashCopyWhat     = "An instance on %s crashed and restarted from the store. The box kept its database from before the crash."
	CrashCopyWhatNone = "An instance crashed and restarted from the store. Its box kept its database from before the crash."
	// CrashCopyWhen and CrashCopyThreshold are the Rules page's.
	CrashCopyWhen      = "A box still has the database an instance left when it crashed. Each instance is its own alert."
	CrashCopyThreshold = "Fixed at one copy. Not configurable."
	// CrashCopyValueOne and CrashCopyValue are the last reading: how many
	// copies there are.
	CrashCopyValueOne = "1 copy"
	CrashCopyValue    = "%d copies"
)

// The backhaul_shed rule's words (#1535), every one in this block: a box
// refused requests it was forwarding to the box that hosts their app (the
// backhaul) because its limit toward that box was reached. The console's
// messages and Rules page read the rest of them from here too. Approved by
// Luna passes 1 and 2.
const (
	BackhaulShedTitle   = "Forwarded requests refused"
	BackhaulShedHowLong = "Forwarded requests are being refused while the limit is reached. This is a warning in the console's alert engine. The box does not page for it."
	// Plain text and quotes, no backticks: an alert message is plain text.
	BackhaulShedWhatToDo = "Read the box's journal for \"backhaul to\" lines. They show which destination box was limiting traffic and why. If traffic needs more room, raise the relevant limit in host.env, or set it as a /carlos/<deployment>/<region>/ or /shared/ parameter on a box launched by its region's group."
	// BackhaulShedWhat and BackhaulShedWhatNone open a message; %s is
	// the box.
	BackhaulShedWhat     = "%s refused forwarded requests."
	BackhaulShedWhatNone = "A box refused forwarded requests."
	// BackhaulShedWhen and BackhaulShedThreshold are the Rules page's
	// lines. The numbers are metrics.DefaultRules()'s BackhaulShedCount
	// and BackhaulShedQuiet. Only refusals at a limit count, not a
	// visitor's fair-share refusals.
	BackhaulShedWhen      = "A box refuses more than 10 forwarded requests in a minute because its limit for the destination box is reached."
	BackhaulShedThreshold = "Fixed at more than 10 forwarded requests refused because a limit was reached in one minute. Clears after three minutes with none. Not configurable."
	// BackhaulShedValue is the last reading; %d is the count.
	BackhaulShedValue = "%d forwarded requests refused in a minute"
)

// VerifyReason is one reason code a restore test's verdict carries
// (dbverify.Verdict.Reason) and the words for it.
type VerifyReason struct {
	Code  string
	Label string
}

// VerifyReasons are the restore drill's reason codes and their labels, in
// the order that numbers them: a verify_unverified alert carries its reason
// as its value, the reason's place here counted from 1, because a box rule's
// value is a number. Append only: a console reads the number a box of any
// version wrote.
var VerifyReasons = []VerifyReason{
	{"record_changed", "the instance was deleted or recreated during the test"},
	{"moving", "the instance was moving to another box"},
	{"not_reached", "the night's run ran out of time before reaching it"},
	{"nothing_replicated", "nothing has been copied yet"},
	{"no_assignment", "no box was given this instance to test"},
	{"restore_error", "the copy couldn't be restored"},
	{"stale", "the copy is behind the live database"},
	{"plan_moved", "the copy was tidied up while the test was starting, on both tries"},
	{"record_unreadable", "the instance's details couldn't be read"},
	{"no_record", "there's no instance record for it"},
	{"storage_unavailable", "the copy's storage couldn't be reached"},
	{"import_aborted", "the instance's import was stopped and is still being undone"},
	{"hidden_files", "restoring the copy would leave out newer files it holds"},
}

// VerifyReasonValue is code's alert value, 0 for a code VerifyReasons does
// not have.
func VerifyReasonValue(code string) float64 {
	for i, r := range VerifyReasons {
		if r.Code == code {
			return float64(i + 1)
		}
	}
	return 0
}

// VerifyReasonLabel is the label of the reason whose alert value is v;
// false for a value no reason has (0, or a newer box's reason).
func VerifyReasonLabel(v float64) (string, bool) {
	i := int(v)
	if float64(i) != v || i < 1 || i > len(VerifyReasons) {
		return "", false
	}
	return VerifyReasons[i-1].Label, true
}
