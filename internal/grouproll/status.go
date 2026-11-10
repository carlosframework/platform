package grouproll

import (
	"io"
	"strings"
)

// SavedStatus is the script's Operator.saved_status: the saved
// transaction as one object, read from its journal alone. Times are the
// format 2 journal's integer milliseconds (last_observed_at is the last
// snapshot's at_ms).
func SavedStatus(j *Journal) map[string]any {
	rows := j.Rows()
	header := rows[0]
	last := func(kind string) Row {
		r, _ := j.Last(kind, nil)
		return r
	}
	valid, phase, observed := last("validated"), last("phase"), last("snapshot")
	newSHA, ok := valid["new"]
	if !ok {
		newSHA = header["new"]
	}
	phaseName, ok := phase["phase"]
	if !ok {
		phaseName = "preflight"
	}
	var done any
	if r := last("done"); r != nil {
		done = r
	}
	sessions := 0
	for _, r := range rows {
		if r["kind"] == "intent" && r["op"] == "session" {
			sessions++
		}
	}
	return map[string]any{
		"transaction": header["transaction"], "iid": header["iid"],
		"old_sha256": valid["old"], "new_sha256": newSHA,
		"phase": phaseName, "done": done,
		"last_observed_at": observed["at_ms"], "last_observed_group": observed["group"],
		"sessions": sessions, "last_event": rows[len(rows)-1], "journal": j.Path(),
	}
}

// Status is the status verb (script main's status branch): open the
// group's state read-only, load transaction tx read-only, and print its
// SavedStatus as one line of json.dumps(sort_keys=True). It takes no lock
// and contacts no provider.
func Status(stateDir string, c Config, tx string, w io.Writer) error {
	return printStatus(stateDir, c, tx, w, false)
}

// ProbeStatus is the probe's status verb: Status, for probe journals only
// (the script's Probe.check_journal_kind before saved_status). The roll's
// Status reads a probe journal too, as the script's did.
func ProbeStatus(stateDir string, c Config, tx string, w io.Writer) error {
	return printStatus(stateDir, c, tx, w, true)
}

func printStatus(stateDir string, c Config, tx string, w io.Writer, probe bool) error {
	s, err := OpenState(stateDir, c, true)
	if err != nil {
		return err
	}
	j, err := s.Load(tx, true)
	if err != nil {
		return err
	}
	defer j.Close()
	if probe {
		e := &Engine{j: j, probe: true}
		if err := e.checkJournalKind(); err != nil {
			return err
		}
	}
	line, err := pythonDumps(SavedStatus(j))
	if err != nil {
		return refuse("record")
	}
	if _, err := io.WriteString(w, line+"\n"); err != nil {
		return refuse("record")
	}
	return nil
}

// pythonDumps is json.dumps(v, sort_keys=True): Python's default ", " and
// ": " separators and ensure_ascii. A saved non-integral number prints in
// its journal form (0.5); an integral one was saved as an integer.
func pythonDumps(v any) (string, error) {
	n, err := normalize(v)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := writePythonSep(&b, n, ", ", ": "); err != nil {
		return "", err
	}
	return b.String(), nil
}
