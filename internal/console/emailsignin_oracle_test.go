package console

// "One flow, one rule" (H4-M5/M6 review 2, Paul's ruling): a requester who
// does not hold the target's mailbox must see exactly the same thing whether
// the console knows the target or not. Random sequences of what such a
// requester can do run twice, once with the target a known person and once
// not; every response (status, headers, body), and every email that goes to
// an address other than the target (one the requester might own), must be
// the same both times. Only the target's own mail may differ.

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var oracleSeed = flag.Uint64("oracle.seed", 0, "seed for TestKnownAddressOracleInvariant (0: time-based)")

const (
	oracleTarget    = "target@example.com"
	oracleSequences = 500
)

var serverTimingDur = regexp.MustCompile(`dur=[0-9.]+`)

var oracleSeeds = []string{"seed-a@example.org", "seed-b@example.org"}

// oracleOp is one requester action.
type oracleOp struct {
	kind string // continue, wrong, flow, ip, advance, fill
	addr string
	d    time.Duration
}

func (o oracleOp) String() string {
	switch o.kind {
	case "continue":
		return "continue " + o.addr
	case "advance":
		return "advance " + o.d.String()
	}
	return o.kind
}

func oracleSequence(r *rand.Rand) []oracleOp {
	ops := []oracleOp{}
	if r.IntN(2) == 0 {
		ops = append(ops, oracleOp{kind: "fill"})
	}
	addrs := append([]string{oracleTarget, oracleTarget}, oracleSeeds...)
	for n := 3 + r.IntN(12); n > 0; n-- {
		switch k := r.IntN(10); {
		case k < 4:
			ops = append(ops, oracleOp{kind: "continue", addr: addrs[r.IntN(len(addrs))]})
		case k < 7:
			ops = append(ops, oracleOp{kind: "wrong"})
		case k == 7:
			ops = append(ops, oracleOp{kind: []string{"flow", "ip"}[r.IntN(2)]})
		case k == 8:
			ops = append(ops, oracleOp{kind: "advance", d: []time.Duration{20 * time.Second, emailResendGap + time.Second, 16 * time.Minute, time.Hour + time.Second}[r.IntN(4)]})
		default:
			ops = append(ops, oracleOp{kind: "fill"})
		}
	}
	return ops
}

// oracleWorld is one fixture, known or not, reused across sequences.
type oracleWorld struct {
	fx   *consoleFixture
	mail *fakeConsoleMail
	off  atomic.Int64
}

func newOracleWorld(t *testing.T, known bool) *oracleWorld {
	fx, m := newEmailFixture(t, true)
	fx.srv.challengeSent = make(chan struct{}, 64)
	for _, a := range append([]string{oracleTarget}, oracleSeeds...) {
		lookupAnswers(fx, a, http.StatusNotFound)
	}
	if known {
		if err := fx.st.CreateAccount(42, "cdef", "target", oracleTarget, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	w := &oracleWorld{fx: fx, mail: m}
	return w
}

// newest is the flow's newest challenge row and whether it is held.
func (w *oracleWorld) newest(flow string) (id string, held bool) {
	w.fx.st.db.QueryRow(`SELECT id_hash, held FROM email_challenges WHERE flow_hash = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`,
		hashToken(flow)).Scan(&id, &held)
	return id, held
}

// run plays ops from a clean slate and returns the transcript.
func (w *oracleWorld) run(t *testing.T, seq int, ops []oracleOp) []string {
	fx := w.fx
	base := time.Now().Add(time.Duration(w.off.Load()))
	w.off.Store(0)
	var off atomic.Int64
	fx.srv.limits = emailLimits{now: func() time.Time { return base.Add(time.Duration(off.Load())) }}
	if _, err := fx.st.db.Exec(`DELETE FROM email_challenges`); err != nil {
		t.Fatal(err)
	}
	flowN, ipN := 0, 0
	flow := func() string {
		return fmt.Sprintf("oracle-%04d-flow-%02d-eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", seq, flowN)
	}
	ip := func() string { return fmt.Sprintf("203.0.%d.%d:40000", 1+ipN, 1+seq%250) }
	var out []string
	for i, op := range ops {
		var line string
		switch op.kind {
		case "fill":
			fillStrangerCap(t, fx, fmt.Sprintf("%d-%d", seq, i))
			line = "filled"
		case "flow":
			flowN++
			line = "new flow"
		case "ip":
			ipN++
			line = "new ip"
		case "advance":
			off.Add(int64(op.d))
			line = "advanced"
		case "continue", "wrong":
			path, form := "/auth/email/code", url.Values{"code": {"zzzzzz"}}
			if op.kind == "continue" {
				path, form = "/auth/continue", url.Values{"address": {op.addr}}
			}
			before, _ := w.newest(flow())
			sentBefore := len(w.mail.sentCopy())
			r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
			r.RemoteAddr = ip()
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.AddCookie(&http.Cookie{Name: flowCookie, Value: flow()})
			rec := httptest.NewRecorder()
			fx.srv.ServeHTTP(rec, r)
			if after, held := w.newest(flow()); op.kind == "continue" && after != "" && after != before && !held {
				select { // a send was scheduled: let it land
				case <-fx.srv.challengeSent:
				case <-time.After(5 * time.Second):
					t.Fatal("a scheduled send never finished")
				}
			}
			var others []string
			for _, m := range w.mail.sentCopy()[sentBefore:] {
				if to, _, _ := strings.Cut(m, "|"); to != oracleTarget {
					others = append(others, to)
				}
			}
			var hdr []string
			for k, vs := range rec.Result().Header {
				v := strings.Join(vs, ", ")
				if k == "Server-Timing" { // measured durations: noise, not state
					v = serverTimingDur.ReplaceAllString(v, "dur=N")
				}
				hdr = append(hdr, k+": "+v)
			}
			sort.Strings(hdr)
			line = fmt.Sprintf("%d\n%s\n%s\nmail to others: %v", rec.Code, strings.Join(hdr, "\n"), rec.Body.String(), others)
			line = strings.ReplaceAll(line, fx.ts.URL, "ORIGIN")
		}
		out = append(out, op.String()+" -> "+line)
	}
	w.off.Store(off.Load())
	return out
}

func TestKnownAddressOracleInvariant(t *testing.T) {
	seed := *oracleSeed
	if seed == 0 {
		seed = uint64(time.Now().UnixNano())
	}
	known, unknown := newOracleWorld(t, true), newOracleWorld(t, false)
	start := time.Now()
	for seq := 0; seq < oracleSequences; seq++ {
		ops := oracleSequence(rand.New(rand.NewPCG(seed, uint64(seq))))
		a, b := known.run(t, seq, ops), unknown.run(t, seq, ops)
		for i := range a {
			if a[i] != b[i] {
				t.Fatalf("seed %d (rerun with -oracle.seed=%d), sequence %d, step %d of %v differs between a known and an unknown target:\nknown:\n%s\n\nunknown:\n%s",
					seed, seed, seq, i+1, ops, a[i], b[i])
			}
		}
	}
	t.Logf("seed %d: %d sequences alike in %v", seed, oracleSequences, time.Since(start).Round(time.Millisecond))
}
