package status

import (
	"slices"
	"time"
)

// HAFileLoss is one way an HA restore would change an instance's files (HA
// conversion and moves design §5.1): how many entries, and a few of their
// names. internal/hostfiles finds them (SurveyAt); the type lives here
// because hostfiles imports this package.
type HAFileLoss struct {
	// Reason is one of hostfiles' Loss words.
	Reason string `json:"reason"`
	Count  int64  `json:"count"`
	// Examples are paths beneath the instance's files directory, quoted to
	// printable ASCII and cut short. An app chose them: they are data, and
	// private like everything under Box.Metrics.
	Examples []string `json:"examples,omitempty"`
}

// HAReadinessRow is what one instance's own box can say about converting it
// to HA: its files, and its replication class, which no record carries.
// Error is "timeout" or "failed" when the check did not finish, and then
// nothing about the files is known.
type HAReadinessRow struct {
	CheckedAt   time.Time    `json:"checked_at,omitzero"`
	Replication string       `json:"replication,omitempty"`
	Files       int64        `json:"files,omitempty"` // that a restore would keep
	Bytes       int64        `json:"bytes,omitempty"`
	Losses      []HAFileLoss `json:"losses,omitempty"`
	Error       string       `json:"error,omitempty"`
}

// withHAReadiness is b with its readiness block replaced; b is not altered.
func (b Box) withHAReadiness(rows map[string]HAReadinessRow) Box {
	if b.Metrics == nil {
		return b
	}
	m := *b.Metrics
	m.HAReadiness = rows
	b.Metrics = &m
	return b
}

// readinessWithoutNames is rows with every example dropped and every count
// kept.
func readinessWithoutNames(rows map[string]HAReadinessRow) map[string]HAReadinessRow {
	out := make(map[string]HAReadinessRow, len(rows))
	for host, r := range rows {
		r.Losses = slices.Clone(r.Losses)
		for i := range r.Losses {
			r.Losses[i].Examples = nil
		}
		out[host] = r
	}
	return out
}
