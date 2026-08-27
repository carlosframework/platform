package main

import "flag"

// flags.go is the single home of the CLI's claimed short-flag namespace
// (spec 2026-08-19-cli-flag-conventions-design.md): four letters, four
// helpers, one usage printer. --app is the documented face; -app parses
// forever (Go's flag treats one and two dashes alike). Letters already
// claimed elsewhere and untouched: -f (logs, follow), -n (logs, line
// count), -y (update, skip prompt). -vv is reserved for a future verbose
// mode so it can never quietly claim -v and collide with --version;
// -console stays long-only by ruling.

// cliAliases maps a primary flag name to its short alias. flagWasSet
// resolves through this same table, which is what keeps "did the user
// type it" true no matter which spelling was typed.
var cliAliases = map[string]string{
	"app":         "a",
	"channel":     "c",
	"environment": "e",
	"version":     "v",
}

// aliasedString registers name and its short form against one variable.
// The alias's StringVar assigns through the shared pointer, so both
// registrations MUST pass the same default — repeating def here is the
// reason this helper exists rather than two open-coded calls (a
// mismatched alias default silently clobbers the primary's).
func aliasedString(fs *flag.FlagSet, name, def, usage string) *string {
	p := fs.String(name, def, usage)
	fs.StringVar(p, cliAliases[name], def, "alias for --"+name)
	return p
}

// The four helpers below are the only way the aliased flags are
// registered. An empty usage takes the flag's common wording; sites with
// something bespoke to say pass it through.

func appFlag(fs *flag.FlagSet, usage string) *string {
	if usage == "" {
		usage = "app name"
	}
	return aliasedString(fs, "app", "", usage)
}

func channelFlag(fs *flag.FlagSet, usage string) *string {
	if usage == "" {
		usage = "release channel"
	}
	return aliasedString(fs, "channel", "", usage)
}

func environmentFlag(fs *flag.FlagSet, usage string) *string {
	if usage == "" {
		usage = "named environment bundle (omit for the default bundle)"
	}
	return aliasedString(fs, "environment", "", usage)
}

func versionFlag(fs *flag.FlagSet, usage string) *string {
	if usage == "" {
		usage = "version (git short sha)"
	}
	return aliasedString(fs, "version", "", usage)
}

// flagWasSet reports whether the user typed a flag, by its primary name
// OR its short alias — the wizard and the saved deploy block must never
// override an explicit choice. fs.Visit reports the spelling actually
// typed (measured in the spec), so matching the primary alone would go
// false when -a was given: a wizard that then re-prompts for a value
// the user just named. alias is "" for unaliased names, and f.Name is
// never "", so the extra compare is inert there.
func flagWasSet(fs *flag.FlagSet, name string) bool {
	alias := cliAliases[name]
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name || f.Name == alias {
			set = true
		}
	})
	return set
}
