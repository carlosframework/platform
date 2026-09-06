package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestPrintStatusInstancesLabelsPlatformAndStatesItsLimits is the CLI half of
// what the console door promises. Two things have to survive rendering.
//
// A row that matched no route is the box's own overhead — the console, the
// agent, a system unit — and it prints under its unit name and the word
// (platform) rather than as two blank cells a reader would take for missing
// data.
//
// And the table is followed, every time, by the two ways it misleads: a
// hibernating instance has no process and so no reading, and the readings are
// fleet-wide while the account each is attributed to comes from the console's
// own box's registry. Neither caveat is conditional, because both are ways a
// SHORT list reads as a complete one, and short is exactly when nobody thinks
// to ask.
func TestPrintStatusInstancesLabelsPlatformAndStatesItsLimits(t *testing.T) {
	rows := []statusInstanceRow{
		{Box: "box-a", Host: "app.example.com", Account: "cdef", App: "widgets",
			CPU: f64(0.25), Mem: i64(1 << 20)},
		{Box: "box-a", Unit: "console.service", Account: "bab", Platform: true},
	}
	var buf bytes.Buffer
	printStatusInstances(&buf, rows, "")
	out := buf.String()

	for _, want := range []string{
		"app.example.com", "cdef", "widgets", "0.250", "1MB",
		"console.service", "(platform)",
		"awake instances only",
		"console's own box's route registry",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
