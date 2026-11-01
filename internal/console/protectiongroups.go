package console

// protectionGroupNames words the edge guard's catalogue groups for the
// Protection tab's "What they were after" table. A tally keys its groups
// "<tier>/<group>" (internal/edge/usagemeter.go), so a group that sits in
// both tiers (dumps) has a name per tier. Every catalogue group has a name
// here; TestEveryCatalogueGroupHasAName holds that true as the catalogue
// grows. The text is the approved copy deck's (PT-C20 to PT-C35); the burst group's is PB-C02.
var protectionGroupNames = map[string]string{
	"hard/traversal":     "Paths that try to climb out of the site's folder",
	"hard/secrets":       "Secret files such as .env and .git",
	"hard/keys":          "Private keys and cloud credentials",
	"hard/dumps":         "Database dumps",
	"hard/source":        "Editor and backup copies of PHP files",
	"probe/admin":        "Admin pages",
	"probe/cgi":          "Old CGI scripts and router pages",
	"probe/devconfig":    "Docker and CI config files",
	"probe/dumps":        "Backup and dump files",
	"probe/java":         "Java server pages and consoles",
	"probe/metadata":     "Cloud server metadata",
	"probe/phpframework": "PHP framework debug pages",
	"probe/phpmyadmin":   "phpMyAdmin",
	"probe/php":          "PHP scripts",
	"probe/status":       "Server status pages",
	"probe/wordpress":    "WordPress logins and admin pages",
	"burst/probe-burst":  "Bursts of probes from one address",
}

// protectionOtherGroup is the name of every group the table has no name
// for: one a newer edge counts under a group this console does not know
// (PT-C36).
const protectionOtherGroup = "Other"

// protectionGroupName is a tally group's name, or "Other" for one with none.
func protectionGroupName(key string) string {
	if name, ok := protectionGroupNames[key]; ok {
		return name
	}
	return protectionOtherGroup
}
