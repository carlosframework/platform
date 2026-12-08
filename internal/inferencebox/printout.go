package inferencebox

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/inference/store"
)

// The printout's geometry (the copy note, "The printout, as approved").
const (
	printWidth = 80 // a prose line or summary value wraps past this column
	labelWidth = 21 // the summary rows' label field; values start at column 22
	timeLayout = "2006-01-02 15:04:05Z"
)

// renderEvidence is the approved printout of a pending database's evidence.
// Every string that came from the bucket or the database (labels, account
// names, currencies, error text) goes through shown, so nothing a bucket
// writer chose can reach the root terminal as a control sequence.
func renderEvidence(ev *Evidence) string {
	var p printout
	p.prose(fmt.Sprintf(msgPrintHeader, shown(ev.Reason)))
	p.prose(msgPrintServesNothing)
	p.blank()

	box := shown(ev.BoxLabel)
	p.prose(fmt.Sprintf(msgPrintThisBox, box))
	gatewayBox := ""
	if ev.Object != nil {
		gatewayBox = ev.Object.GatewayBox
	}
	switch {
	case gatewayBox == "":
		p.prose(msgPrintGatewayBoxUnknown)
	case gatewayBox == ev.BoxLabel:
		p.prose(fmt.Sprintf(msgPrintGatewayBoxSame, box))
	default:
		p.prose(fmt.Sprintf(msgPrintGatewayBoxOther, shown(gatewayBox)))
		p.prose(fmt.Sprintf(msgPrintMoveHint, box))
		p.prose(msgPrintNotMove)
	}
	p.blank()

	boxes := heartbeatOrder(ev)
	compared := comparedHeartbeat(ev, boxes)
	p.row(msgPrintSrcRestored, fmt.Sprintf(msgPrintFactRestored, showTime(ev.Restored.LastSettlementAt), ev.Restored.SeenRevision))
	for _, b := range boxes {
		p.row(fmt.Sprintf(msgPrintSrcHB, shown(b)), heartbeatValue(ev.Heartbeats[b], b == compared))
	}
	var hb *authority.Heartbeat
	if compared != "" {
		hb = ev.Heartbeats[compared].Body
	} else {
		p.prose(msgPrintNoComparison)
	}
	p.blank()

	p.balances(ev, hb)
	p.blank()
	p.credits(ev, hb)
	p.blank()

	p.prose(fmt.Sprintf(msgPrintCaptured, showTime(ev.CapturedAt)))
	p.blank()
	p.prose(msgPrintRun)
	p.b.WriteString("  " + fmt.Sprintf(msgPrintAcceptLine, shown(ev.Fingerprint)) + "\n")
	p.prose(msgPrintDont)
	return p.b.String()
}

// heartbeatOrder is the summary's heartbeat rows: the signed object's
// gateway_box's, then this box's if it differs.
func heartbeatOrder(ev *Evidence) []string {
	if ev.Object != nil && ev.Object.GatewayBox != "" && ev.Object.GatewayBox != ev.BoxLabel {
		return []string{ev.Object.GatewayBox, ev.BoxLabel}
	}
	return []string{ev.BoxLabel}
}

// pendingHeartbeat reports a heartbeat a pending gateway wrote (preflight
// F9): it shows the restored database, not the state before the restore.
func pendingHeartbeat(hb *authority.Heartbeat) bool {
	return strings.Contains(hb.AuthorityError, "restore_pending")
}

// comparedHeartbeat is the box whose heartbeat the tables compare with:
// the newest readable one by written_at that is not a pending gateway's,
// the first in order on a tie; "" for none.
func comparedHeartbeat(ev *Evidence, boxes []string) string {
	best := ""
	var at time.Time
	for _, b := range boxes {
		hb := ev.Heartbeats[b].Body
		if hb == nil || pendingHeartbeat(hb) {
			continue
		}
		if best == "" || hb.WrittenAt.After(at) {
			best, at = b, hb.WrittenAt
		}
	}
	return best
}

func heartbeatValue(r HeartbeatRead, compared bool) string {
	switch {
	case r.Err != "":
		return fmt.Sprintf(msgPrintHBUnreadable, shown(r.Err))
	case r.Body == nil:
		return msgPrintHBMissing
	case pendingHeartbeat(r.Body):
		return fmt.Sprintf(msgPrintHBPending, showTime(r.Body.WrittenAt))
	}
	v := fmt.Sprintf(msgPrintFactHB, showTime(r.Body.WrittenAt), r.Body.AuthorityRevision)
	if compared {
		v += " " + msgPrintNewest
	}
	return v
}

// balances prints every account in the restored facts or in the compared
// heartbeat, sorted.
func (p *printout) balances(ev *Evidence, hb *authority.Heartbeat) {
	accounts := map[string]bool{}
	for a := range ev.Restored.Balances {
		accounts[a] = true
	}
	if hb != nil {
		for a := range hb.Balances {
			accounts[a] = true
		}
	}
	rows := [][]string{{msgPrintColAccount, msgPrintColRestored, msgPrintColHB}}
	for _, a := range slices.Sorted(maps.Keys(accounts)) {
		restored := msgPrintNone
		if b, ok := ev.Restored.Balances[a]; ok {
			restored = showAmount(b.Available, b.Currency)
		}
		heartbeat := msgPrintNone
		if hb != nil {
			if b, ok := hb.Balances[a]; ok {
				heartbeat = showAmount(b.Available, b.Currency)
			}
		}
		rows = append(rows, []string{shown(a), restored, heartbeat})
	}
	p.prose(msgPrintBalancesTitle)
	p.table(rows, []int{11, 20})
}

// credits prints the credit id counts of every account in the restored
// facts, the compared heartbeat or the signed object, sorted. "signed, not
// restored" counts the object's ids that the restored database neither
// applied nor refused: the ones the gateway applies once it serves.
func (p *printout) credits(ev *Evidence, hb *authority.Heartbeat) {
	accounts := map[string]bool{}
	for a := range ev.Restored.CreditsApplied {
		accounts[a] = true
	}
	if hb != nil {
		for a := range hb.CreditsApplied {
			accounts[a] = true
		}
	}
	if ev.Object != nil {
		for a := range ev.Object.Credits {
			accounts[a] = true
		}
	}
	head := func(s string, line int) string { return strings.SplitN(s, " / ", 2)[line] }
	rows := [][]string{
		{"", head(msgPrintColCrRestored, 0), head(msgPrintColCrHB, 0), head(msgPrintColCrObject, 0), head(msgPrintColCrMissing, 0)},
		{msgPrintColAccount, head(msgPrintColCrRestored, 1), head(msgPrintColCrHB, 1), head(msgPrintColCrObject, 1), head(msgPrintColCrMissing, 1)},
	}
	willApply := false
	for _, a := range slices.Sorted(maps.Keys(accounts)) {
		restored := ev.Restored.CreditsApplied[a]
		row := []string{shown(a), fmt.Sprint(len(restored)), msgPrintNone, msgPrintNone, msgPrintNone}
		if hb != nil {
			row[2] = fmt.Sprint(len(hb.CreditsApplied[a]))
		}
		if ev.Object != nil {
			signed := ev.Object.Credits[a]
			missing := 0
			for _, id := range signed {
				if !slices.Contains(restored, id) && !slices.Contains(ev.Refused[a], id) {
					missing++
				}
			}
			row[3], row[4] = fmt.Sprint(len(signed)), fmt.Sprint(missing)
			willApply = willApply || missing > 0
		}
		rows = append(rows, row)
	}
	p.prose(msgPrintCreditsTitle)
	p.table(rows, []int{11, 11, 12, 10})
	if willApply {
		p.prose(msgPrintSignedWillApply)
	}
	var refused []string
	for _, a := range slices.Sorted(maps.Keys(ev.Refused)) {
		if n := len(ev.Refused[a]); n > 0 {
			refused = append(refused, fmt.Sprintf("%s %d", shown(a), n))
		}
	}
	if len(refused) > 0 {
		p.prose(fmt.Sprintf(msgPrintRefused, strings.Join(refused, ", ")))
	}
	switch {
	case ev.Object != nil && ev.ObjectExpired:
		p.prose(fmt.Sprintf(msgPrintObjectExpired, ev.Object.Revision, showTime(ev.Object.ExpiresAt)))
	case ev.Object == nil:
		why := ev.ObjectErr
		if why == "" {
			why = msgPrintNone
		}
		p.prose(fmt.Sprintf(msgPrintObjectBad, shown(why)))
	}
}

// printout builds the text line by line.
type printout struct{ b strings.Builder }

func (p *printout) blank() { p.b.WriteByte('\n') }

// prose writes s wrapped at printWidth, continuation lines flush left.
func (p *printout) prose(s string) {
	for _, l := range wrapWords(s, printWidth) {
		p.b.WriteString(l)
		p.b.WriteByte('\n')
	}
}

// row writes a summary row: the label in a labelWidth field, the value
// wrapped with a hanging indent to column labelWidth+1. A label too long
// for the field takes a line of its own.
func (p *printout) row(label, value string) {
	indent := strings.Repeat(" ", labelWidth)
	lines := wrapWords(value, printWidth-labelWidth)
	if utf8.RuneCountInString(label) >= labelWidth {
		p.b.WriteString(label + "\n")
	} else {
		p.b.WriteString(pad(label, labelWidth) + lines[0] + "\n")
		lines = lines[1:]
	}
	for _, l := range lines {
		p.b.WriteString(indent + l + "\n")
	}
}

// table writes rows indented two spaces. Each column but the last is as
// wide as its minimum, or its widest cell plus two; trailing spaces are
// trimmed.
func (p *printout) table(rows [][]string, minWidths []int) {
	widths := slices.Clone(minWidths)
	for _, r := range rows {
		for i := range widths {
			widths[i] = max(widths[i], utf8.RuneCountInString(r[i])+2)
		}
	}
	for _, r := range rows {
		var line strings.Builder
		line.WriteString("  ")
		for i, cell := range r {
			if i < len(widths) {
				cell = pad(cell, widths[i])
			}
			line.WriteString(cell)
		}
		p.b.WriteString(strings.TrimRight(line.String(), " ") + "\n")
	}
}

func pad(s string, width int) string {
	if n := utf8.RuneCountInString(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}
	return s
}

// wrapWords breaks s at single spaces into lines of at most width runes; a
// word longer than width stands on a line of its own. It always returns at
// least one line.
func wrapWords(s string, width int) []string {
	var lines []string
	cur := ""
	for _, w := range strings.Split(s, " ") {
		switch {
		case cur == "":
			cur = w
		case utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(w) <= width:
			cur += " " + w
		default:
			lines = append(lines, cur)
			cur = w
		}
	}
	return append(lines, cur)
}

// shown makes text from outside this binary safe to print: a newline or tab
// becomes a space, and any other rune that is not graphic (control
// characters, escape sequences, bidi overrides, invalid UTF-8) becomes "?".
func shown(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case r == utf8.RuneError || !unicode.IsGraphic(r):
			return '?'
		}
		return r
	}, s)
}

// showTime is a UTC time as the printout writes it, or "none" for zero.
func showTime(t time.Time) string {
	if t.IsZero() {
		return msgPrintNone
	}
	return t.UTC().Format(timeLayout)
}

// showAmount is micro-units with six decimals, a space and the currency.
func showAmount(m store.Micro, currency string) string {
	return m.Decimal() + " " + shown(currency)
}
