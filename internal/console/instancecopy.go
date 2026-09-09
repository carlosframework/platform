package console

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
