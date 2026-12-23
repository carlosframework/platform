package main

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// apiLimitNotice is who the console emailed about a limit an operator
// raised (internal/console/limitnotice.go). Absent when nobody was to be
// told, and from a console without it.
type apiLimitNotice struct {
	Emailed []string `json:"emailed"`
	Failed  []string `json:"failed,omitempty"`
}

func printLimitNotice(w io.Writer, n *apiLimitNotice) {
	if n == nil {
		return
	}
	if len(n.Emailed) > 0 {
		fmt.Fprintf(w, cliNoticeCopySent+"\n", strings.Join(n.Emailed, ", "))
	}
	if len(n.Failed) > 0 {
		warnf(w, cliNoticeCopyFailed, strings.Join(n.Failed, ", "))
	}
	if len(n.Emailed) == 0 && len(n.Failed) == 0 {
		fmt.Fprintln(w, cliNoticeCopyNobody)
	}
}

// limitChangeTimeout is how long a command that raises a limit waits: the
// change, any reminders a plan change sends, then the emails about the
// raise. The usual 30 seconds could end during the emails and report a
// change that was made as one that failed.
const limitChangeTimeout = 2 * time.Minute

// notifyQuery asks for no email, in the query rather than the body: a
// console without the email refuses a body field it does not know, and this
// way still makes the change.
func notifyQuery(noNotify bool) string {
	if noNotify {
		return "?notify=false"
	}
	return ""
}
