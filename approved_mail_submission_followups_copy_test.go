package main

import (
	"encoding/json"
	"os"
	"testing"
)

// mailSubmissionFollowupsCopyIDs is the copy inventory of the mail
// submission follow-ups (carlos deploy and carlos canary take --mail
// submit): the two usage lines, the docs page's three passages, and the
// canary promotion sentence in the usage and the docs.
var mailSubmissionFollowupsCopyIDs = []string{"MSF-C1", "MSF-C2", "MSF-C3", "MSF-C4", "MSF-C5", "MSF-C6", "MSF-C7"}

// Every string of the follow-ups' copy record is in the file it names,
// byte for byte. A draft record (no approved_by) is checked the same way,
// so the record and the code cannot drift apart while its review is
// pending, and the test says it is pending.
func TestApprovedMailSubmissionFollowupsCopy(t *testing.T) {
	raw, err := os.ReadFile("docs/superpowers/plans/mail-submission-followups-copy.json")
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec["approved_by"] == "" {
		t.Log("mail submission follow-ups copy: DRAFT, awaiting its copy review")
		rec["approved_by"], rec["approved_on"] = "draft", "draft"
		if raw, err = json.Marshal(rec); err != nil {
			t.Fatal(err)
		}
	}
	checkApprovedCopy(t, raw, ".", mailSubmissionFollowupsCopyIDs, nil)
}
