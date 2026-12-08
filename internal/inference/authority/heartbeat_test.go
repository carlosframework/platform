package authority

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
)

// hbKey is the harness box's heartbeat key.
var hbKey = HeartbeatKey(testBox)

// rawHeartbeat reads key straight from the DirStore, so the countingStore's
// counts are the Reader's alone.
func rawHeartbeat(t *testing.T, h *harness, key string) []byte {
	t.Helper()
	body, _, err := h.bucket.ds.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("no heartbeat at %s: %v", key, err)
	}
	return body
}

// readHeartbeat reads and decodes the harness box's heartbeat.
func readHeartbeat(t *testing.T, h *harness) Heartbeat {
	t.Helper()
	hb, err := DecodeHeartbeat(hbKey, rawHeartbeat(t, h, hbKey))
	if err != nil {
		t.Fatal(err)
	}
	return hb
}

// errorParts splits authority_error into its codes and details.
func errorParts(t *testing.T, ae string) (codes, details []string) {
	t.Helper()
	if ae == "" {
		return nil, nil
	}
	for _, p := range strings.Split(ae, "; ") {
		code, detail, ok := strings.Cut(p, ": ")
		if !ok || code == "" || detail == "" {
			t.Fatalf("authority_error part %q is not <code>: <detail> (in %q)", p, ae)
		}
		codes = append(codes, code)
		details = append(details, detail)
	}
	return codes, details
}

// spec72Keys is §7.2's key set.
var spec72Keys = []string{
	"v", "box", "read_at", "authority_revision", "credits_applied", "balances",
	"open_grants", "at_hold_settlements_24h", "authority_error", "written_at",
}

func jsonKeys(t *testing.T, body []byte) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(m))
}

// TestHeartbeatShapeIsSpec72 (preflight F4, F14): the keys are §7.2's,
// plus credits_refused when an id was refused, and available is a string.
func TestHeartbeatShapeIsSpec72(t *testing.T) {
	t.Run("no refused id", func(t *testing.T) {
		h := newHarness(t)
		h.accept(at(0))
		body := rawHeartbeat(t, h, hbKey)
		if got, want := jsonKeys(t, body), slices.Sorted(slices.Values(spec72Keys)); !slices.Equal(got, want) {
			t.Fatalf("keys %v, want %v", got, want)
		}
		var wire struct {
			Balances map[string]map[string]json.RawMessage `json:"balances"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			t.Fatal(err)
		}
		if got := string(wire.Balances["shopacct"]["available"]); got != `"8000000"` {
			t.Fatalf("available on the wire is %s, want the string \"8000000\"", got)
		}
		hb := readHeartbeat(t, h)
		want := Heartbeat{
			V: 1, Box: testBox, ReadAt: at(0), AuthorityRevision: 1,
			CreditsApplied: map[string][]string{"shopacct": {fixID1, fixID3}, "blogacct": {fixID2}},
			Balances: map[string]HeartbeatBalance{
				"shopacct": {Currency: "eur", Available: fixShop},
				"blogacct": {Currency: "usd", Available: fixBlog},
			},
			OpenGrants: map[string]int{}, WrittenAt: at(0),
		}
		if !reflect.DeepEqual(hb, want) {
			t.Fatalf("heartbeat\n %+v\nwant\n %+v", hb, want)
		}
	})
	t.Run("a refused id", func(t *testing.T) {
		h := newHarness(t)
		h.state.mu.Lock()
		h.state.currencies["blogacct"] = "eur" // fixed before; its usd credit is refused
		h.state.mu.Unlock()
		h.accept(at(0))
		want := slices.Sorted(slices.Values(append(slices.Clone(spec72Keys), "credits_refused")))
		if got := jsonKeys(t, rawHeartbeat(t, h, hbKey)); !slices.Equal(got, want) {
			t.Fatalf("keys %v, want %v", got, want)
		}
		hb := readHeartbeat(t, h)
		if !reflect.DeepEqual(hb.CreditsRefused, map[string][]string{"blogacct": {fixID2}}) {
			t.Fatalf("credits_refused %v", hb.CreditsRefused)
		}
		if _, ok := hb.CreditsApplied["blogacct"]; ok {
			t.Fatalf("credits_applied %v lists the refused account", hb.CreditsApplied)
		}
	})
	t.Run("no facts yet", func(t *testing.T) {
		h := newHarness(t)
		h.state.fail("HeartbeatFacts", errors.New("database is locked"))
		_ = h.tickAt(at(0))
		body := string(rawHeartbeat(t, h, hbKey))
		for _, k := range []string{`"credits_applied":{}`, `"balances":{}`, `"open_grants":{}`} {
			if !strings.Contains(body, k) {
				t.Fatalf("heartbeat %s, want %s", body, k)
			}
		}
	})
}

// TestHeartbeatFirstTickBeforeConfigured (§7 step 1): with no object in
// the bucket the first tick writes the box's heartbeat, under its label,
// at revision 0; with an object whose gateway_box is unset, it says so.
func TestHeartbeatFirstTickBeforeConfigured(t *testing.T) {
	const label = "g-0123456789abcdef0123"
	h := newHarness(t)
	pub, _ := testKey(1)
	r, err := NewReader(ReaderConfig{Store: h.bucket, Pub: pub, BoxLabel: label, State: h.state, Now: h.clock.Now, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ReadOnce(context.Background()); err == nil {
		t.Fatal("ReadOnce on an empty bucket succeeded")
	}
	key := "control/inference-ack/" + label + ".json"
	hb, err := DecodeHeartbeat(key, rawHeartbeat(t, h, key))
	if err != nil {
		t.Fatal(err)
	}
	codes, _ := errorParts(t, hb.AuthorityError)
	if hb.Box != label || hb.AuthorityRevision != 0 || !hb.ReadAt.IsZero() || !slices.Equal(codes, []string{CodeNoObject}) {
		t.Fatalf("first heartbeat %+v, want box %s, revision 0, no read, %s", hb, label, CodeNoObject)
	}

	o := h.obj
	o.GatewayBox = ""
	h.pub.publish(o, at(minutes(1)))
	h.clock.Set(at(minutes(1)))
	if err := r.ReadOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	hb, err = DecodeHeartbeat(key, rawHeartbeat(t, h, key))
	if err != nil {
		t.Fatal(err)
	}
	codes, details := errorParts(t, hb.AuthorityError)
	if hb.AuthorityRevision != 1 || !slices.Equal(codes, []string{CodeWrongBox}) || !strings.Contains(details[0], "no gateway box") {
		t.Fatalf("heartbeat %+v, want revision 1 and %s for an unset gateway_box", hb, CodeWrongBox)
	}
}

// TestHeartbeatReadAtIsLeaseClock: read_at is the last successful read's
// lease clock, however long the reads have failed since.
func TestHeartbeatReadAtIsLeaseClock(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	h.bucket.failNextN("get", 20)
	for m := 1; m <= 20; m++ {
		_ = h.tickAt(at(minutes(m)))
	}
	hb := readHeartbeat(t, h)
	codes, _ := errorParts(t, hb.AuthorityError)
	if !hb.ReadAt.Equal(at(0)) || hb.WrittenAt.Before(at(minutes(16))) || !slices.Equal(codes, []string{CodeReadFailed, CodeLeaseLapsed}) {
		t.Fatalf("after 20 failed minutes: read_at %v, written_at %v, codes %v; want read_at %v, written at or after minute 16, read_failed and lease_lapsed",
			hb.ReadAt, hb.WrittenAt, codes, at(0))
	}
	// The next good read (a 304) moves it to that read's clock.
	if err := h.tickAt(at(minutes(21))); err != nil {
		t.Fatal(err)
	}
	if hb := readHeartbeat(t, h); !hb.ReadAt.Equal(at(minutes(21))) || hb.AuthorityError != "" {
		t.Fatalf("after a good read: read_at %v, error %q", hb.ReadAt, hb.AuthorityError)
	}
}

// TestHeartbeatGaps (§7.2, §10): over 2 h of 30-second ticks with a
// re-sign every 15 min, consecutive writes are 60 s to 10 min apart. A
// new credit is written by the tick that applies it, or, inside the
// minimum gap, by the first tick after it.
func TestHeartbeatGaps(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	writes := []time.Time{at(0)}
	newCredit := func(id string, amount inference.Micro, m time.Duration) {
		h.obj.Credits = append(slices.Clone(h.obj.Credits), credit(id, "shopacct", "eur", amount, at(m)))
		mustValid(t, h.obj)
		h.pub.publish(h.obj, at(m))
	}
	idA, idB := strings.Repeat("a", 32), strings.Repeat("b", 32)
	wantIn := map[string]time.Time{}
	for step := 1; step <= 240; step++ {
		now := at(time.Duration(step) * 30 * time.Second)
		switch d := now.Sub(at(0)); {
		case d == minutes(37): // 7 min after the 30-minute write: written at once
			newCredit(idA, 1_000_000, d)
			wantIn[idA] = now
		case d == minutes(45)+30*time.Second: // 30 s after the 45-minute write
			newCredit(idB, 2_000_000, d)
			wantIn[idB] = now.Add(30 * time.Second)
		case d%minutes(15) == 0:
			h.pub.publish(h.obj, now)
		}
		puts := h.bucket.count("put", hbKey)
		if err := h.tickAt(now); err != nil {
			t.Fatalf("tick at %v: %v", now, err)
		}
		if h.bucket.count("put", hbKey) == puts {
			continue
		}
		writes = append(writes, now)
		hb := readHeartbeat(t, h)
		if !hb.WrittenAt.Equal(now) {
			t.Fatalf("written_at %v at %v", hb.WrittenAt, now)
		}
		for id, when := range wantIn {
			if slices.Contains(hb.CreditsApplied["shopacct"], id) {
				if !now.Equal(when) {
					t.Fatalf("credit %s first written at %v, want %v", id, now, when)
				}
				delete(wantIn, id)
			}
		}
	}
	if len(wantIn) != 0 {
		t.Fatalf("credits never written: %v", wantIn)
	}
	end := at(120 * time.Minute)
	for i, w := range writes {
		next := end
		if i+1 < len(writes) {
			next = writes[i+1]
		}
		if gap := next.Sub(w); gap > HeartbeatMaxGap || i+1 < len(writes) && gap < HeartbeatMinGap {
			t.Fatalf("writes at %v and %v are %v apart", w.Sub(at(0)), next.Sub(at(0)), gap)
		}
	}
	// 8 re-signs, 2 credits and the 10-minute floor in between.
	if n := len(writes); n < 16 || n > 24 {
		t.Fatalf("%d writes in 2 h: %v", n, writes)
	}
}

// TestHeartbeatOnePutPerWrite (§10): a write is one PUT and no GET. A
// conflict costs one GET and one more PUT, and the next write is back to
// one PUT.
func TestHeartbeatOnePutPerWrite(t *testing.T) {
	counts := func(h *harness) (int, int) { return h.bucket.count("put", hbKey), h.bucket.count("get", hbKey) }
	write := func(t *testing.T, h *harness, m int, wantPuts, wantGets int) {
		t.Helper()
		p0, g0 := counts(h)
		h.pub.publish(h.obj, at(minutes(m)))
		if err := h.tickAt(at(minutes(m))); err != nil {
			t.Fatal(err)
		}
		p1, g1 := counts(h)
		if p1-p0 != wantPuts || g1-g0 != wantGets {
			t.Fatalf("minute %d: %d PUTs and %d GETs, want %d and %d", m, p1-p0, g1-g0, wantPuts, wantGets)
		}
		if hb := readHeartbeat(t, h); !hb.WrittenAt.Equal(at(minutes(m))) || hb.AuthorityRevision != h.pub.rev {
			t.Fatalf("minute %d: heartbeat %+v is not this write", m, hb)
		}
	}
	foreign := func(t *testing.T, h *harness) {
		newDirWriter(h.bucket.ds).write(t, hbKey, []byte(`{"v":1,"box":"box-1"}`))
	}
	t.Run("a foreign write", func(t *testing.T) {
		h := newHarness(t)
		write(t, h, 0, 1, 0) // create-only, on an empty key
		for m := 1; m <= 3; m++ {
			write(t, h, m, 1, 0)
		}
		foreign(t, h)
		write(t, h, 4, 2, 1)
		write(t, h, 5, 1, 0)
	})
	t.Run("present before the first write", func(t *testing.T) {
		h := newHarness(t)
		foreign(t, h) // a previous Reader's heartbeat
		write(t, h, 0, 2, 1)
		write(t, h, 1, 1, 0)
	})
	t.Run("a failed write is tried again", func(t *testing.T) {
		h := newHarness(t)
		write(t, h, 0, 1, 0)
		h.bucket.failNextN("put", 1)
		h.pub.publish(h.obj, at(minutes(1)))
		_ = h.tickAt(at(minutes(1)))
		if !h.logged("authority: heartbeat:") {
			t.Fatal("a failed write was not logged")
		}
		// The content is unchanged since minute 1, and nothing has
		// landed since minute 0: the next tick writes it.
		p0, g0 := counts(h)
		if err := h.tickAt(at(minutes(2))); err != nil {
			t.Fatal(err)
		}
		if p, g := counts(h); p-p0 != 1 || g-g0 != 0 {
			t.Fatalf("retry: %d PUTs, %d GETs", p-p0, g-g0)
		}
		if hb := readHeartbeat(t, h); hb.AuthorityRevision != 2 || !hb.WrittenAt.Equal(at(minutes(2))) {
			t.Fatalf("heartbeat after the retry %+v", hb)
		}
	})
}

// The fixture's accounts and apps, and the harness label: no
// authority_error detail names any of them.
var hbForbidden = []string{"shopacct", "blogacct", "otheracct", "shop", "blog", testBox}

// namingErr is an injected error whose text names an account and an app.
var namingErr = errors.New("shopacct/shop on box-1: database is locked")

// TestHeartbeatErrorCodes: one row per code, each detail free of every
// account, app and label, though the injected errors name them (preflight
// F17). restore_pending is written with no object held (R7).
func TestHeartbeatErrorCodes(t *testing.T) {
	for _, row := range []struct {
		code string
		run  func(h *harness) // ends with the tick whose heartbeat is read
	}{
		{CodeWrongBox, func(h *harness) {
			o := h.obj
			o.GatewayBox = "other-box"
			h.pub.publish(o, at(0))
			_ = h.tickAt(at(0))
		}},
		{CodeNoObject, func(h *harness) { _ = h.tickAt(at(0)) }},
		{CodeReadFailed, func(h *harness) {
			h.bucket.failNextN("get", 1)
			h.bucket.failErr = namingErr
			_ = h.tickAt(at(0))
		}},
		{CodeUnverifiable, func(h *harness) {
			h.pub.replay([]byte(`{"payload":"shopacct shop"}`))
			_ = h.tickAt(at(0))
		}},
		{CodeExpired, func(h *harness) {
			h.pub.publishFor(h.obj, at(0), 5*time.Minute)
			_ = h.tickAt(at(0))
			_ = h.tickAt(at(5 * time.Minute))
		}},
		{CodeRollback, func(h *harness) {
			h.state.setSeen(5)
			h.pub.publish(h.obj, at(0))
			_ = h.tickAt(at(0))
		}},
		{CodeStateFailed, func(h *harness) {
			h.state.fail("SeenRevision", namingErr)
			h.pub.publish(h.obj, at(0))
			_ = h.tickAt(at(0))
		}},
		{CodeLeaseLapsed, func(h *harness) {
			h.accept(at(0))
			h.bucket.failNextN("get", 16)
			for m := 1; m <= 16; m++ {
				_ = h.tickAt(at(minutes(m)))
			}
		}},
		{CodeRestorePending, func(h *harness) {
			h.state.setPending()
			h.pub.publish(h.obj, at(0))
			_ = h.tickAt(at(0))
			if h.r.snap.Load() != nil {
				h.t.Fatal("an object is held while restore is pending")
			}
		}},
		{CodeFoldFailed, func(h *harness) {
			h.state.fail("EnsureAccountCurrency", namingErr)
			h.pub.publish(h.obj, at(0))
			_ = h.tickAt(at(0))
		}},
		{CodeFactsFailed, func(h *harness) {
			h.state.fail("HeartbeatFacts", namingErr)
			_ = h.tickAt(at(0))
		}},
	} {
		t.Run(row.code, func(t *testing.T) {
			h := newHarness(t)
			row.run(h)
			hb := readHeartbeat(t, h)
			codes, details := errorParts(t, hb.AuthorityError)
			if !slices.Contains(codes, row.code) {
				t.Fatalf("authority_error %q has no %s", hb.AuthorityError, row.code)
			}
			for _, d := range details {
				for _, name := range hbForbidden {
					if strings.Contains(d, name) {
						t.Fatalf("detail %q names %q", d, name)
					}
				}
			}
			for _, c := range codes {
				if n := strings.Count(hb.AuthorityError, c+": "); n != 1 {
					t.Fatalf("%s listed %d times in %q", c, n, hb.AuthorityError)
				}
			}
		})
	}
}

// TestHeartbeatErrorOrder: wrong_box, the read codes, the lease, then
// restore_pending, fold_failed and facts_failed, whatever order the tick
// recorded them in.
func TestHeartbeatErrorOrder(t *testing.T) {
	for _, row := range []struct {
		name string
		run  func(h *harness)
		want []string
	}{
		{"wrong box first", func(h *harness) {
			o := h.obj
			o.GatewayBox = "other-box"
			h.pub.publish(o, at(0))
			_ = h.tickAt(at(0))
			h.bucket.failNextN("get", 1)
			h.state.setPending()
			h.state.fail("HeartbeatFacts", namingErr)
			_ = h.tickAt(at(minutes(1)))
		}, []string{CodeWrongBox, CodeReadFailed, CodeRestorePending, CodeFactsFailed}},
		{"lease after the read", func(h *harness) {
			h.accept(at(0))
			h.bucket.failNextN("get", 16)
			for m := 1; m <= 16; m++ {
				if m == 16 {
					h.state.setPending()
				}
				_ = h.tickAt(at(minutes(m)))
			}
		}, []string{CodeReadFailed, CodeLeaseLapsed, CodeRestorePending}},
		{"fold before facts", func(h *harness) {
			h.state.fail("EnsureAccountCurrency", namingErr)
			h.state.fail("HeartbeatFacts", namingErr)
			h.pub.publish(h.obj, at(0))
			_ = h.tickAt(at(0))
		}, []string{CodeFoldFailed, CodeFactsFailed}},
		{"expired once", func(h *harness) {
			// The tick refuses the renewal as expired and Serving answers
			// expired: listed once (preflight F18).
			h.pub.publishFor(h.obj, at(0), 5*time.Minute)
			_ = h.tickAt(at(0))
			_ = h.tickAt(at(5 * time.Minute))
		}, []string{CodeExpired}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			row.run(h)
			if codes, _ := errorParts(t, readHeartbeat(t, h).AuthorityError); !slices.Equal(codes, row.want) {
				t.Fatalf("codes %v, want %v", codes, row.want)
			}
		})
	}
}

// TestHeartbeatFactsFailureKeepsLastMaps: a failed HeartbeatFacts keeps
// the last good facts' maps and adds facts_failed.
func TestHeartbeatFactsFailureKeepsLastMaps(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	good := readHeartbeat(t, h)
	if len(good.Balances) != 2 || len(good.CreditsApplied) != 2 {
		t.Fatalf("first heartbeat %+v", good)
	}
	h.state.fail("HeartbeatFacts", namingErr)
	if err := h.tickAt(at(minutes(1))); err != nil {
		t.Fatal(err)
	}
	hb := readHeartbeat(t, h)
	codes, _ := errorParts(t, hb.AuthorityError)
	if !slices.Equal(codes, []string{CodeFactsFailed}) || !hb.WrittenAt.Equal(at(minutes(1))) {
		t.Fatalf("heartbeat %+v, want facts_failed written at minute 1", hb)
	}
	if !reflect.DeepEqual(hb.Balances, good.Balances) || !reflect.DeepEqual(hb.CreditsApplied, good.CreditsApplied) ||
		!reflect.DeepEqual(hb.OpenGrants, good.OpenGrants) || hb.AtHoldSettlements24h != good.AtHoldSettlements24h {
		t.Fatalf("maps after a failed read %+v, want the last good %+v", hb, good)
	}
	if err := h.tickAt(at(minutes(2))); err != nil {
		t.Fatal(err)
	}
	if hb := readHeartbeat(t, h); hb.AuthorityError != "" {
		t.Fatalf("error %q after facts came back", hb.AuthorityError)
	}
}

// TestDecodeHeartbeatChecksKey: plan 4's decoder takes only a v1 body
// whose box is the key's label.
func TestDecodeHeartbeatChecksKey(t *testing.T) {
	hb := Heartbeat{
		V: 1, Box: testBox, ReadAt: at(0), AuthorityRevision: 3,
		CreditsApplied: map[string][]string{"shopacct": {fixID1}},
		CreditsRefused: map[string][]string{"blogacct": {fixID2}},
		Balances:       map[string]HeartbeatBalance{"shopacct": {Currency: "eur", Available: -1_500_000}},
		OpenGrants:     map[string]int{"shopacct": 2}, AtHoldSettlements24h: 1,
		AuthorityError: CodeNoObject + ": x", WrittenAt: at(time.Minute),
	}
	body, err := json.Marshal(hb)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeHeartbeat(hbKey, body)
	if err != nil || !reflect.DeepEqual(got, hb) {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	if !strings.Contains(string(body), `"available":"-1500000"`) {
		t.Fatalf("available is not a decimal string: %s", body)
	}
	replace := func(old, new string) []byte { return []byte(strings.Replace(string(body), old, new, 1)) }
	for _, tc := range []struct {
		name, key string
		body      []byte
	}{
		{"another box's body", HeartbeatKey("box-2"), body},
		{"a body naming another box", hbKey, replace(`"box":"box-1"`, `"box":"box-2"`)},
		{"no box", hbKey, replace(`"box":"box-1"`, `"box":""`)},
		{"version 2", hbKey, replace(`"v":1`, `"v":2`)},
		{"no version", hbKey, replace(`"v":1,`, ``)},
		{"available as a number", hbKey, replace(`"available":"-1500000"`, `"available":-1500000`)},
		{"available in major units", hbKey, replace(`"available":"-1500000"`, `"available":"-1.5"`)},
		{"not JSON", hbKey, []byte("{")},
		{"the authority key", Key, body},
		{"no suffix", HeartbeatPrefix + testBox, body},
		{"an unsafe label", HeartbeatPrefix + "../box-1.json", body},
		{"an empty label", HeartbeatPrefix + ".json", body},
	} {
		if got, err := DecodeHeartbeat(tc.key, tc.body); err == nil {
			t.Errorf("%s: decoded %+v", tc.name, got)
		}
	}
	if HeartbeatKey("g-0123456789abcdef0123") != "control/inference-ack/g-0123456789abcdef0123.json" {
		t.Fatal(HeartbeatKey("g-0123456789abcdef0123"))
	}
}

// TestHeartbeatFactsCarryDeadline: the facts call and the write carry
// their bounds.
func TestHeartbeatFactsCarryDeadline(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	for what, c := range map[string]struct {
		ds    []time.Duration
		bound time.Duration
	}{
		"HeartbeatFacts": {h.state.deadlinesOf("HeartbeatFacts"), stateTimeout},
		"PUT":            {h.bucket.deadlinesOf("put"), writeTimeout},
	} {
		if len(c.ds) == 0 {
			t.Fatalf("%s: no calls", what)
		}
		for _, d := range c.ds {
			if d <= 0 || d > c.bound {
				t.Fatalf("%s: deadline %v away, want within (0, %v]", what, d, c.bound)
			}
		}
	}
}
