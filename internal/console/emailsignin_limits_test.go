package console

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// limitClock is an injectable, advanceable clock for emailLimits tests.
type limitClock struct{ t time.Time }

func newLimitClock() *limitClock {
	return &limitClock{t: time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)}
}
func (c *limitClock) now() time.Time          { return c.t }
func (c *limitClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestLimits(c *limitClock) *emailLimits { return &emailLimits{now: c.now} }

func TestNewPersonBudget(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	for i := 0; i < 10; i++ {
		if !l.newPerson("a") {
			t.Fatalf("new person %d from a refused", i+1)
		}
	}
	for i := 0; i < 200; i++ {
		if l.newPerson("a") {
			t.Fatal("11th new person from a allowed")
		}
	}
	if !l.newPerson("b") {
		t.Fatal("new person from b refused")
	}
	// Refusals from a must leave all 189 remaining global slots available.
	for i := 0; i < 189; i++ {
		if !l.newPerson(fmt.Sprintf("other%d", i)) {
			t.Fatalf("global slot %d refused after IP refusals", i+12)
		}
	}
	c.advance(61 * time.Minute)
	if !l.newPerson("a") {
		t.Fatal("new person from a refused after the hour")
	}

	c = newLimitClock()
	l = newTestLimits(c)
	for i := 0; i < 200; i++ {
		if !l.newPerson(fmt.Sprintf("ip%d", i/10)) {
			t.Fatalf("new person %d console-wide refused", i+1)
		}
	}
	c.advance(30 * time.Minute)
	for i := 0; i < 20; i++ {
		if l.newPerson("fresh") {
			t.Fatal("201st new person console-wide allowed")
		}
	}
	c.advance(31 * time.Minute)
	for i := 0; i < 10; i++ {
		if !l.newPerson("fresh") {
			t.Fatalf("new person %d refused: global refusals charged a window", i+1)
		}
	}
}

func TestNewPersonBudgetConcurrentBoundary(t *testing.T) {
	for _, global := range []bool{false, true} {
		t.Run(fmt.Sprintf("global=%v", global), func(t *testing.T) {
			l := newTestLimits(newLimitClock())
			ip := func(i int) string { return "a" }
			cap := 10
			if global {
				ip = func(i int) string { return fmt.Sprintf("ip%d", i) }
				cap = 200
			}
			for i := 0; i < cap-1; i++ {
				if !l.newPerson(ip(i)) {
					t.Fatal("setup refused")
				}
			}
			var wg sync.WaitGroup
			var allowed atomic.Int32
			start := make(chan struct{})
			for i := 0; i < 32; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					if l.newPerson(ip(cap + i)) {
						allowed.Add(1)
					}
				}(i)
			}
			close(start)
			wg.Wait()
			if got := allowed.Load(); got != 1 {
				t.Fatalf("%d concurrent calls allowed at boundary, want 1", got)
			}
		})
	}
}

func TestNewPersonBudgetSwept(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	if !l.newPerson("old") {
		t.Fatal("first new person refused")
	}
	if got := limitKeyCount(l); got != 1 {
		t.Fatalf("%d keys before sweep, want new-person IP", got)
	}
	c.advance(25 * time.Hour)
	l.submit("live")
	if got := limitKeyCount(l); got != 1 {
		t.Fatalf("%d keys after sweep, want only live submit", got)
	}
}

func TestSigninSendLimits(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	const addr = "bob@example.com"

	if !l.signinSend(addr, "1.1.1.1") {
		t.Fatal("first send refused")
	}
	c.advance(30 * time.Second)
	if l.signinSend(addr, "1.1.1.1") {
		t.Fatal("second send within 60s allowed")
	}
	// The refusal recorded nothing: 30s later (60s after the first send) is
	// allowed. A refusal that pushed the window would still be refused.
	c.advance(30 * time.Second)
	if !l.signinSend(addr, "1.1.1.1") {
		t.Fatal("send at 60s refused: the earlier refusal must not have been recorded")
	}

	// Sends 3, 4 and 5 at 61s spacing; the 6th within the hour is refused.
	for i := 3; i <= 5; i++ {
		c.advance(61 * time.Second)
		if !l.signinSend(addr, "1.1.1.1") {
			t.Fatalf("send %d refused", i)
		}
	}
	c.advance(61 * time.Second)
	if l.signinSend(addr, "1.1.1.1") {
		t.Fatal("6th send within an hour allowed")
	}
	// Once the first send leaves the hour, one more fits.
	c.advance(time.Hour)
	if !l.signinSend(addr, "1.1.1.1") {
		t.Fatal("send after the hour rolled over refused")
	}
}

func TestSigninSendDailyCap(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	const addr = "bob@example.com"
	// Four sends per hour-ish block, spaced so the hourly cap of 5 never binds,
	// until 20 have gone out within the day.
	sent := 0
	for sent < 20 {
		for i := 0; i < 4 && sent < 20; i++ {
			if !l.signinSend(addr, "1.1.1.1") {
				t.Fatalf("send %d refused", sent+1)
			}
			sent++
			c.advance(61 * time.Second)
		}
		c.advance(time.Hour)
	}
	// 20 sends, the last about 20h in. The 21st must be refused by the daily cap.
	if l.signinSend(addr, "1.1.1.1") {
		t.Fatal("21st send within a day allowed")
	}
	// A refusal records nothing: after the first send ages out of the day, the
	// address can send again.
	c.advance(24 * time.Hour)
	if !l.signinSend(addr, "1.1.1.1") {
		t.Fatal("send after the day rolled over refused")
	}
}

func TestSigninSendIPAndGlobal(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	for i := 0; i < 10; i++ {
		if !l.signinSend(fmt.Sprintf("u%d@example.com", i), "2.2.2.2") {
			t.Fatalf("send %d from one IP refused", i+1)
		}
	}
	if l.signinSend("u10@example.com", "2.2.2.2") {
		t.Fatal("11th send from one IP allowed")
	}
	// All-or-nothing: the refused address was not charged, so it can still
	// send from another IP straight away.
	if !l.signinSend("u10@example.com", "3.3.3.3") {
		t.Fatal("address charged by a send refused for its IP")
	}

	// Console-wide: 200 per hour in total.
	c2 := newLimitClock()
	g := newTestLimits(c2)
	for i := 0; i < 200; i++ {
		if !g.signinSend(fmt.Sprintf("g%d@example.com", i), fmt.Sprintf("10.0.%d.%d", i/250, i%250)) {
			t.Fatalf("send %d console-wide refused", i+1)
		}
	}
	if g.signinSend("g200@example.com", "10.9.9.9") {
		t.Fatal("201st send console-wide allowed")
	}
	c2.advance(time.Hour + time.Second)
	if !g.signinSend("g200@example.com", "10.9.9.9") {
		t.Fatal("send after the hour refused")
	}
}

// The console-wide cap counts and refuses only unknown addresses (H4-M5): a
// known address still gets its email when strangers have spent the hour, its
// own limits still apply, and its sends leave the strangers' budget alone.
func TestSigninSendKnownAddressSkipsTheGlobalCap(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	for i := 0; i < signinGlobalHour; i++ {
		if !l.signinSend(fmt.Sprintf("g%d@example.com", i), fmt.Sprintf("10.0.%d.%d", i/250, i%250)) {
			t.Fatalf("stranger send %d refused", i+1)
		}
	}
	if l.signinSendTo("stranger@example.com", "10.9.9.9", false) {
		t.Fatal("a stranger was sent past the console-wide cap")
	}
	if !l.signinSendTo("member@example.com", "10.9.9.9", true) {
		t.Fatal("a known address was refused by the console-wide cap")
	}
	if l.signinSendTo("member@example.com", "10.9.9.8", true) {
		t.Fatal("a known address skipped its own 60-second gap")
	}
	if len(l.globalSend) != signinGlobalHour {
		t.Fatalf("console-wide window holds %d, want %d: a known send was charged to it", len(l.globalSend), signinGlobalHour)
	}
}

func TestSigninSendRefusalByIPDoesNotChargeGlobal(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	for i := 0; i < 10; i++ {
		l.signinSend(fmt.Sprintf("u%d@example.com", i), "2.2.2.2")
	}
	// 190 refusals from the saturated IP must leave the global budget alone.
	for i := 0; i < 190; i++ {
		if l.signinSend(fmt.Sprintf("x%d@example.com", i), "2.2.2.2") {
			t.Fatal("saturated IP allowed")
		}
	}
	for i := 0; i < 190; i++ {
		if !l.signinSend(fmt.Sprintf("y%d@example.com", i), fmt.Sprintf("10.1.%d.%d", i/100, i%100)) {
			t.Fatalf("send %d refused: refusals charged the global window", i+1)
		}
	}
}

func TestStepUpSendSeparate(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	const addr = "bob@example.com"

	// A sign-in send does not consume step-up budget.
	if !l.signinSend(addr, "1.1.1.1") {
		t.Fatal("sign-in send refused")
	}
	if !l.stepUpSend(addr) {
		t.Fatal("step-up send refused after a sign-in send")
	}
	// And a step-up send does not consume sign-in budget.
	c.advance(61 * time.Second)
	if !l.signinSend(addr, "1.1.1.1") {
		t.Fatal("sign-in send refused after a step-up send")
	}
	if l.stepUpSend(addr) != true {
		t.Fatal("step-up send at 61s refused")
	}

	// 1 per 60 s.
	if l.stepUpSend(addr) {
		t.Fatal("step-up send inside 60s allowed")
	}
	// 10 per hour: 8 more (10 total) at 61s spacing, then the 11th refused.
	for i := 3; i <= 10; i++ {
		c.advance(61 * time.Second)
		if !l.stepUpSend(addr) {
			t.Fatalf("step-up send %d refused", i)
		}
	}
	c.advance(61 * time.Second)
	if l.stepUpSend(addr) {
		t.Fatal("11th step-up send within an hour allowed")
	}
	// Step-up sends never touched the sign-in per-address budget beyond the
	// two sign-in sends above.
	if !l.signinSend(addr, "1.1.1.1") {
		t.Fatal("sign-in send refused after step-up sends")
	}
}

// signinCode and stepUpCode are challenges a code can be typed against.
func signinCode(addr string) *EmailChallenge {
	return &EmailChallenge{Purpose: ChallengeSignIn, Address: addr}
}

func stepUpCode(addr, session string) *EmailChallenge {
	return &EmailChallenge{Purpose: ChallengeStepUp, Address: addr, SessionHash: session}
}

// wrongGuess reserves one guess and keeps it, as a wrong code does.
func wrongGuess(t *testing.T, l *emailLimits, c *EmailChallenge, ip string) {
	t.Helper()
	done, ok := l.reserveCodeGuess(c, ip)
	if !ok {
		t.Fatalf("guess for %s from %s refused", c.Address, ip)
	}
	done(false)
}

// guessAllowed reports whether a guess would be allowed now, taking the
// reservation straight back as a right code does.
func guessAllowed(l *emailLimits, c *EmailChallenge, ip string) bool {
	done, ok := l.reserveCodeGuess(c, ip)
	done(true)
	return ok
}

// No per-address budget (H4-M6): any number of wrong codes against an
// address, from IPs under their own cap, leave its next code checkable, sent
// or held, sign-in or step-up.
func TestCodeGuessNoAddressBudget(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	const addr = "bob@example.com"
	held := &EmailChallenge{Purpose: ChallengeSignIn, Address: addr, held: true}
	for i := 0; i < 100; i++ {
		wrongGuess(t, l, signinCode(addr), fmt.Sprintf("9.9.%d.1", i))
		wrongGuess(t, l, held, fmt.Sprintf("9.9.%d.2", i))
		wrongGuess(t, l, &EmailChallenge{Purpose: ChallengeDemoClaim, Address: addr}, fmt.Sprintf("9.9.%d.3", i))
	}
	if !guessAllowed(l, signinCode(addr), "1.1.1.1") || !guessAllowed(l, held, "1.1.1.1") {
		t.Fatal("wrong codes from other IPs locked the address's sign-in")
	}
	if !guessAllowed(l, stepUpCode(addr, "bob-session"), "1.1.1.1") {
		t.Fatal("sign-in wrong codes locked the address's step-up")
	}
}

// A step-up's budget is its session's: ten wrong codes in a day lock that
// session's step-up from any IP, and nothing else.
func TestCodeGuessStepUpSessionCap(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	const addr = "bob@example.com"
	for i := 0; i < wrongCodesPerSessDay-1; i++ {
		wrongGuess(t, l, stepUpCode(addr, "s1"), fmt.Sprintf("9.9.9.%d", i))
	}
	if !guessAllowed(l, stepUpCode(addr, "s1"), "1.1.1.1") {
		t.Fatal("session blocked after 9 wrong codes")
	}
	wrongGuess(t, l, stepUpCode(addr, "s1"), "9.9.9.99")
	if guessAllowed(l, stepUpCode(addr, "s1"), "1.1.1.1") || guessAllowed(l, stepUpCode(addr, "s1"), "4.4.4.4") {
		t.Fatal("session allowed after 10 wrong codes")
	}
	if !guessAllowed(l, stepUpCode(addr, "s2"), "1.1.1.1") {
		t.Fatal("another session of the same address blocked")
	}
	if !guessAllowed(l, signinCode(addr), "1.1.1.1") {
		t.Fatal("a step-up lockout locked sign-in")
	}
	c.advance(24*time.Hour + time.Second)
	if !guessAllowed(l, stepUpCode(addr, "s1"), "1.1.1.1") {
		t.Fatal("session still blocked after 24h")
	}
}

func TestCodeGuessIPCap(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	for i := 0; i < 29; i++ {
		wrongGuess(t, l, signinCode(fmt.Sprintf("a%d@example.com", i)), "5.5.5.5")
	}
	if !guessAllowed(l, signinCode("fresh@example.com"), "5.5.5.5") {
		t.Fatal("IP blocked after 29 wrong codes")
	}
	wrongGuess(t, l, stepUpCode("a29@example.com", "s"), "5.5.5.5")
	// 30 wrong codes from one IP, of any kind, block that IP for any code.
	if guessAllowed(l, signinCode("fresh@example.com"), "5.5.5.5") || guessAllowed(l, stepUpCode("x@example.com", "t"), "5.5.5.5") {
		t.Fatal("IP allowed after 30 wrong codes")
	}
	if !guessAllowed(l, signinCode("fresh@example.com"), "6.6.6.6") {
		t.Fatal("another IP blocked")
	}
	c.advance(time.Hour + time.Second)
	if !guessAllowed(l, signinCode("fresh@example.com"), "5.5.5.5") {
		t.Fatal("IP still blocked after an hour")
	}
}

// A right code takes its reservation back, against every key, once.
func TestCodeGuessRightCodeRefunds(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	step := stepUpCode("bob@example.com", "s1")
	for i := 0; i < 9; i++ {
		wrongGuess(t, l, step, "1.1.1.1")
	}
	for i := 0; i < 5; i++ {
		done, ok := l.reserveCodeGuess(step, "1.1.1.1")
		if !ok {
			t.Fatalf("right code %d refused after 9 wrong", i+1)
		}
		done(true)
		done(true) // a second report changes nothing
	}
	if n := l.stepWrong.count("s1", c.now().Add(-24*time.Hour)); n != 9 {
		t.Fatalf("session holds %d guesses, want the 9 wrong", n)
	}
	if n := l.ipWrong.count("1.1.1.1", c.now().Add(-time.Hour)); n != 9 {
		t.Fatalf("IP holds %d guesses, want the 9 wrong", n)
	}
	// A kept reservation is the tenth wrong code.
	done, _ := l.reserveCodeGuess(step, "1.1.1.1")
	done(false)
	done(true) // too late: done acts once
	if guessAllowed(l, step, "1.1.1.1") {
		t.Fatal("session allowed after 10 kept guesses")
	}
}

// The cap is one step: one short of a cap, any number of guesses arriving
// together let exactly one through.
func TestCodeGuessConcurrentBoundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		code func(i int) *EmailChallenge
		ip   func(i int) string
		have int
	}{
		{"session", func(int) *EmailChallenge { return stepUpCode("bob@example.com", "s1") }, func(i int) string { return fmt.Sprintf("10.0.0.%d", i) }, wrongCodesPerSessDay - 1},
		{"ip", func(i int) *EmailChallenge { return signinCode(fmt.Sprintf("u%d@example.com", i)) }, func(int) string { return "5.5.5.5" }, wrongCodesPerIPHour - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newLimitClock()
			l := newTestLimits(c)
			for i := 0; i < tc.have; i++ {
				wrongGuess(t, l, tc.code(1000+i), tc.ip(1000+i))
			}
			const n = 32
			var (
				start   = make(chan struct{})
				wg      sync.WaitGroup
				allowed atomic.Int32
			)
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if done, ok := l.reserveCodeGuess(tc.code(i), tc.ip(i)); ok {
						allowed.Add(1)
						done(false)
					}
				}()
			}
			close(start)
			wg.Wait()
			if got := allowed.Load(); got != 1 {
				t.Fatalf("%d of %d concurrent guesses allowed at the boundary, want exactly 1", got, n)
			}
		})
	}
}

func TestSigninSendSubmitCap(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	for i := 0; i < 30; i++ {
		if !l.submit("7.7.7.7") {
			t.Fatalf("submission %d refused", i+1)
		}
	}
	if l.submit("7.7.7.7") {
		t.Fatal("31st submission within an hour allowed")
	}
	if !l.submit("8.8.8.8") {
		t.Fatal("another IP refused")
	}
	// The submit budget is separate from the sign-in send IP budget.
	if !l.signinSend("a@example.com", "7.7.7.7") {
		t.Fatal("sign-in send refused by the submit window")
	}
	c.advance(time.Hour + time.Second)
	if !l.submit("7.7.7.7") {
		t.Fatal("submission after the hour refused")
	}
}

func limitKeyCount(l *emailLimits) int {
	n := 0
	for _, w := range l.sweepWindows() {
		n += len(w.hits)
	}
	return n
}

func TestSigninSendSweepIsBounded(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	// 10,000 live keys in one window: one call inspects at most 64 and drops none.
	for i := 0; i < 10000; i++ {
		l.submits.add(fmt.Sprintf("ip%d", i), c.now())
	}
	l.mu.Lock()
	inspected := l.sweep(c.now())
	l.mu.Unlock()
	if inspected > limitSweepBudget || inspected == 0 {
		t.Fatalf("sweep inspected %d keys, want 1..%d", inspected, limitSweepBudget)
	}
	if got := len(l.submits.hits); got != 10000 {
		t.Fatalf("sweep dropped live keys: %d left", got)
	}
	// The same bound holds through submit, spread over several large windows.
	for i := 0; i < 10000; i++ {
		l.addrSends.add(fmt.Sprintf("a%d", i), c.now())
		l.stepUps.add(fmt.Sprintf("s%d", i), c.now())
	}
	for i := 0; i < 5; i++ {
		l.mu.Lock()
		inspected = l.sweep(c.now())
		l.mu.Unlock()
		if inspected > limitSweepBudget {
			t.Fatalf("sweep inspected %d keys, budget is %d", inspected, limitSweepBudget)
		}
	}
	if !l.submit("probe") {
		t.Fatal("submit refused")
	}
	if got := limitKeyCount(l); got != 30001 {
		t.Fatalf("live keys changed: %d, want 30001", got)
	}
}

func TestSigninSendSweepCleansStaleAcrossCalls(t *testing.T) {
	c := newLimitClock()
	l := newTestLimits(c)
	// 50 stale keys in each window, well over one call's budget.
	stale := 50 * len(l.sweepWindows())
	for i := 0; i < 50; i++ {
		for _, w := range l.sweepWindows() {
			w.add(fmt.Sprintf("old%d", i), c.now())
		}
	}
	if got := limitKeyCount(l); got != stale {
		t.Fatalf("setup: %d keys", got)
	}
	c.advance(25 * time.Hour)
	l.submit("11.0.0.1")
	left := limitKeyCount(l)
	if left == 0 || left < stale+1-limitSweepBudget {
		t.Fatalf("one submit left %d of %d keys; want a bounded step (dropped at most %d)", left, stale+1, limitSweepBudget)
	}
	for i := 0; i < 20 && limitKeyCount(l) > 1; i++ {
		l.submit("11.0.0.1")
	}
	// Only the live submit key remains, and every window was cleaned, stepUps too.
	if got := limitKeyCount(l); got != 1 {
		t.Fatalf("%d keys left after repeated submits, want 1", got)
	}
	if len(l.stepUps.hits) != 0 || len(l.alertConfirms.hits) != 0 {
		t.Fatal("stepUps or alertConfirms not swept")
	}
}
