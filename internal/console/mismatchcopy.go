package console

type MismatchCopy struct {
	Summary     string
	Link        string
	Title       string
	Intro       string
	Partial     string
	Repairable  string
	Empty       string
	NoInstances string
}

var approvedMismatchCopy = MismatchCopy{
	Summary:     "{count} addresses need account review.",
	Link:        "Review account use",
	Title:       "Review account use",
	Intro:       "These addresses use another account’s releases. Review ownership before making changes.",
	Partial:     "This account also has its own instances. Review each address before changing its account.",
	Repairable:  "Review this app’s account in Settings before deciding whether to move it.",
	Empty:       "No addresses need account review.",
	NoInstances: "No instances yet.",
}
