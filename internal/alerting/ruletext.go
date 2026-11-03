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
}
