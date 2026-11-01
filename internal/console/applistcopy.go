package console

type appListCopy struct {
	Starred, Regular, Temporary                  string
	Filter, FilterPlaceholder, NoMatches         string
	Star, Unstar, Expires, Extend                string
	OneDay, SevenDays, ThirtyDays, ExtensionHelp string
}

var approvedAppListCopy = appListCopy{
	Starred:           "Starred",
	Regular:           "Other apps",
	Temporary:         "Temporary apps",
	Filter:            "Filter apps",
	FilterPlaceholder: "By name or hostname",
	NoMatches:         "No apps match your filter.",
	Star:              "Star app",
	Unstar:            "Unstar app",
	Expires:           "Expires",
	Extend:            "Extend expiry",
	OneDay:            "1 day",
	SevenDays:         "7 days",
	ThirtyDays:        "30 days",
	ExtensionHelp:     "Adds time to the current expiry, up to 30 days from now.",
}
