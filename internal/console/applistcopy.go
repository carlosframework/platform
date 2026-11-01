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
	Star:              "Star app",
	Unstar:            "Unstar app",
	Expires:           "Expires",
}
