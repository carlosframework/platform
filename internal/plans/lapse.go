package plans

// LimitsFell reports whether next is lower than old in a limit the lapse
// lifecycle governs (plans 4d): running things, workers per app, custom
// domains, fleets and the schedule minimum. Other limits have their own
// stages (plans 4b, 4c) and never lead to anything being turned off. A zero
// count is "not set", which is unlimited.
func LimitsFell(old, next Limits) bool {
	countFell := func(o, n int) bool { return n > 0 && (o == 0 || n < o) }
	switch {
	case countFell(old.RunningThings, next.RunningThings),
		countFell(old.SidecarsPerApp, next.SidecarsPerApp),
		old.CustomDomains && !next.CustomDomains,
		old.Fleets && !next.Fleets,
		next.MinScheduleSeconds > old.MinScheduleSeconds:
		return true
	}
	return false
}
