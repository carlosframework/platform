package pusher

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/pushsubmit"
)

// Each refusal is answered with no call to Apple (Review Focus 4).
func TestPusherPolicyRefusesBeforeApple(t *testing.T) {
	r := newRig(t, equipoConf+"grant "+testAcct+"/calls works.oficina.equipo\n")
	type tc struct {
		name   string
		mut    func(*pushsubmit.SendRequest)
		status int
		code   string
	}
	cases := []tc{
		{"ungranted app", func(q *pushsubmit.SendRequest) { q.App = "docs" }, 403, pushsubmit.CodeTopicNotAllowed},
		{"ungranted account", func(q *pushsubmit.SendRequest) { q.Account = "otheracct" }, 403, pushsubmit.CodeTopicNotAllowed},
		{"granted app, another topic", func(q *pushsubmit.SendRequest) { q.Topic = "works.oficina.calls" }, 403, pushsubmit.CodeTopicNotAllowed},
		{"liveactivity type without the suffix", func(q *pushsubmit.SendRequest) { q.PushType = "liveactivity" }, 400, pushsubmit.CodeBadRequest},
		{"the suffix on an alert", func(q *pushsubmit.SendRequest) { q.Topic = testBundle + pushsubmit.LiveActivitySuffix }, 400, pushsubmit.CodeBadRequest},
		{"development with only a production key", func(q *pushsubmit.SendRequest) { q.Environment = "development" }, 403, pushsubmit.CodeEnvironmentNotArmed},
		{"odd-length token", func(q *pushsubmit.SendRequest) { q.DeviceToken = testToken[1:] }, 400, pushsubmit.CodeBadRequest},
		{"payload too large", func(q *pushsubmit.SendRequest) {
			q.Payload = json.RawMessage(`{"a":"` + strings.Repeat("x", pushsubmit.MaxPayload) + `"}`)
		}, 400, pushsubmit.CodePayloadTooLarge},
		{"no stamp", func(q *pushsubmit.SendRequest) { q.Host = "" }, 400, pushsubmit.CodeBadRequest},
	}
	for _, c := range cases {
		q := push()
		c.mut(&q)
		status, ans, _ := r.send(t, q)
		if status != c.status || ans.Code != c.code {
			t.Errorf("%s: %d %q, want %d %q", c.name, status, ans.Code, c.status, c.code)
		}
	}
	if n := len(r.apple.requests()); n != 0 {
		t.Fatalf("Apple saw %d requests", n)
	}
	// A refused file refuses every send, with no call to Apple.
	writeFile(t, r.dir, ConfName, []byte(equipoConf+"nonsense\n"))
	r.watch.Check()
	status, ans, retry := r.send(t, push())
	if status != 503 || ans.Code != pushsubmit.CodePusherUnavailable || retry != "5" {
		t.Fatalf("broken file: %d %q Retry-After %q", status, ans.Code, retry)
	}
	if r.watch.Healthy() == nil {
		t.Fatal("a broken file is healthy")
	}
	if n := len(r.apple.requests()); n != 0 {
		t.Fatalf("Apple saw %d requests", n)
	}
	if r.log.count("ALERT pusher: the grant file") != 1 {
		t.Fatalf("want one ALERT line: %q", r.log.all())
	}
	// Fixed, it sends again.
	writeFile(t, r.dir, ConfName, []byte(equipoConf))
	r.watch.Check()
	if status, _, _ := r.send(t, push()); status != 200 {
		t.Fatalf("after the fix: %d", status)
	}
}

// The exact request Apple sees (design §5): path, headers, body bytes, and
// an authorization that verifies.
func TestHeadersSentToApple(t *testing.T) {
	r := newRig(t, equipoConf)
	q := push()
	exp := int64(1763683200)
	q.Expiration = &exp
	q.CollapseID = "card-123"
	q.APNsID = "0a6f8c1e-6c1b-4b8e-9d3c-2f0a1b2c3d4e"
	q.Priority = 5
	if status, _, _ := r.send(t, q); status != 200 {
		t.Fatalf("status %d", status)
	}
	reqs := r.apple.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	got := reqs[0]
	if got.path != "/3/device/"+testToken {
		t.Fatalf("path %q", got.path)
	}
	want := map[string]string{
		"apns-topic": testBundle, "apns-push-type": "alert", "apns-priority": "5",
		"apns-collapse-id": "card-123", "apns-expiration": "1763683200",
		"apns-id": q.APNsID,
	}
	for h, v := range want {
		if got.header.Get(h) != v {
			t.Errorf("%s = %q, want %q", h, got.header.Get(h), v)
		}
	}
	// The payload is compacted and never HTML-escaped.
	if string(got.body) != `{"aps":{"alert":{"title":"<b>`+testPayloadTag+`</b>"}}}` {
		t.Fatalf("body %s", got.body)
	}
	verifyToken(t, got.token, &r.priv.PublicKey, testKeyID, testTeam)

	// No optional header that was not given.
	r.send(t, push())
	plain := r.apple.requests()[1]
	for _, h := range []string{"apns-collapse-id", "apns-expiration", "apns-id"} {
		if _, ok := plain.header[http.CanonicalHeaderKey(h)]; ok {
			t.Errorf("%s sent though not given", h)
		}
	}
	// An expiration of 0 is sent as 0.
	zero := int64(0)
	q = push()
	q.Expiration = &zero
	r.send(t, q)
	if v := r.apple.requests()[2].header.Get("apns-expiration"); v != "0" {
		t.Fatalf("apns-expiration %q", v)
	}
}

// Apple's answers come back unchanged in a 200 (Review Focus 7).
func TestAppleAnswersPassThrough(t *testing.T) {
	r := newRig(t, equipoConf)
	cases := []struct {
		status int
		reason string
		ts     int64
	}{
		{200, "", 0},
		{410, "Unregistered", 1763683200000},
		{410, "ExpiredToken", 1763683200001},
		{400, "BadDeviceToken", 0},
		{400, "DeviceTokenNotForTopic", 0},
		{429, "TooManyRequests", 0},
		{413, "PayloadTooLarge", 0},
		{500, "InternalServerError", 0},
		{503, "ServiceUnavailable", 0},
	}
	for _, c := range cases {
		r.apple.setAnswer(func(seenReq) (int, string, int64) { return c.status, c.reason, c.ts })
		status, ans, retry := r.send(t, push())
		if status != 200 || ans.Code != "" || retry != "" {
			t.Errorf("Apple %d %s: verb %d %q Retry-After %q", c.status, c.reason, status, ans.Code, retry)
		}
		if ans.Status != c.status || ans.Reason != c.reason || ans.Timestamp != c.ts || ans.APNsID == "" {
			t.Errorf("Apple %d %s: answer %+v", c.status, c.reason, ans)
		}
	}
}

// ExpiredProviderToken re-mints once and retries once; it is 503 when it
// comes back, or when the token is too young to re-mint.
func TestExpiredProviderTokenRetriesOnce(t *testing.T) {
	r := newRig(t, equipoConf)
	if status, _, _ := r.send(t, push()); status != 200 {
		t.Fatal(status)
	}
	first := r.apple.requests()[0].token

	// Too young (10 minutes): no re-mint, no retry, 503.
	r.clk.add(10 * time.Minute)
	r.apple.setAnswer(func(seenReq) (int, string, int64) { return 403, "ExpiredProviderToken", 0 })
	status, ans, retry := r.send(t, push())
	if status != 503 || ans.Code != pushsubmit.CodeAPNsUnavailable || retry != "60" {
		t.Fatalf("too young: %d %q %q", status, ans.Code, retry)
	}
	if n := len(r.apple.requests()); n != 2 {
		t.Fatalf("too young: Apple saw %d requests, want 2 (no retry)", n)
	}

	// At 25 minutes: one re-mint, one retry, Apple's 200.
	r.clk.add(15 * time.Minute)
	r.apple.setAnswer(func(q seenReq) (int, string, int64) {
		if q.token == first {
			return 403, "ExpiredProviderToken", 0
		}
		return 200, "", 0
	})
	if status, ans, _ := r.send(t, push()); status != 200 || ans.Status != 200 {
		t.Fatalf("re-minted: %d %+v", status, ans)
	}
	reqs := r.apple.requests()
	if len(reqs) != 4 || reqs[3].token == first {
		t.Fatalf("want a retry with a new token, got %d requests", len(reqs))
	}

	// Expired again on the retry: 503.
	r.clk.add(25 * time.Minute)
	r.apple.setAnswer(func(seenReq) (int, string, int64) { return 403, "ExpiredProviderToken", 0 })
	if status, ans, _ := r.send(t, push()); status != 503 || ans.Code != pushsubmit.CodeAPNsUnavailable {
		t.Fatalf("expired twice: %d %q", status, ans.Code)
	}
	if n := len(r.apple.requests()); n != 6 {
		t.Fatalf("expired twice: Apple saw %d requests, want 6 (one retry)", n)
	}
	if r.log.count("ALERT pusher: a push") == 0 {
		t.Fatal("no ALERT line")
	}
}

// Apple's refusals of the provider token are the platform's fault: 503.
func TestProviderTokenFailuresAre503(t *testing.T) {
	for _, c := range []struct {
		status int
		reason string
	}{{403, "InvalidProviderToken"}, {403, "MissingProviderToken"}, {429, "TooManyProviderTokenUpdates"}} {
		r := newRig(t, equipoConf)
		r.apple.setAnswer(func(seenReq) (int, string, int64) { return c.status, c.reason, 0 })
		status, ans, retry := r.send(t, push())
		if status != 503 || ans.Code != pushsubmit.CodeAPNsUnavailable || retry != "60" || ans.Reason != "" {
			t.Errorf("%s: %d %+v %q", c.reason, status, ans, retry)
		}
		if r.log.count("ALERT pusher: a push for "+testAcct+"/"+testApp) != 1 {
			t.Errorf("%s: want one ALERT line: %q", c.reason, r.log.all())
		}
	}
}

// A stream Apple resets after reading the body is 503, never 200.
func TestResetStreamIsNever200(t *testing.T) {
	r := newRig(t, equipoConf)
	r.apple.setAnswer(func(seenReq) (int, string, int64) { return -1, "", 0 })
	status, ans, _ := r.send(t, push())
	if status != 503 || ans.Code != pushsubmit.CodeAPNsUnavailable {
		t.Fatalf("reset: %d %+v", status, ans)
	}
	if len(r.apple.requests()) == 0 {
		t.Fatal("the request never reached the fake")
	}
}

// An Apple that does not answer inside the deadline is 503.
func TestAppleTimeoutIs503(t *testing.T) {
	r := newRig(t, equipoConf)
	r.apple.mu.Lock()
	r.apple.blockFor = func(seenReq) bool { return true }
	r.apple.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	status, ans, retry := r.sendCtx(t, ctx, push())
	if status != 503 || ans.Code != pushsubmit.CodeAPNsUnavailable || retry != "60" {
		t.Fatalf("timeout: %d %+v %q", status, ans, retry)
	}
}

// The host bucket and the key bucket each refuse at their boundary.
func TestHostAndKeyBuckets(t *testing.T) {
	r := newRig(t, equipoConf)
	for i := 0; i < HostBurst; i++ {
		if status, _, _ := r.send(t, push()); status != 200 {
			t.Fatalf("send %d: %d", i, status)
		}
	}
	status, ans, retry := r.send(t, push())
	if status != 429 || ans.Code != pushsubmit.CodeRate || retry != "1" {
		t.Fatalf("over the host burst: %d %q %q", status, ans.Code, retry)
	}
	// Another host of the app: its own bucket is full, but the key's is
	// spent (burst 50, shared by the box).
	other := push()
	other.Host = "campbells.equipo.oficina.works"
	if status, ans, retry := r.send(t, other); status != 429 || ans.Code != pushsubmit.CodeRate || retry != "1" {
		t.Fatalf("over the key burst: %d %q %q", status, ans.Code, retry)
	}
	// One second refills five of the host's and fifty of the key's.
	r.clk.add(time.Second)
	for i := 0; i < HostRate; i++ {
		if status, _, _ := r.send(t, push()); status != 200 {
			t.Fatalf("refilled send %d: %d", i, status)
		}
	}
	if status, _, _ := r.send(t, push()); status != 429 {
		t.Fatalf("past the refill: %d", status)
	}
	// The other host's refused send was refunded: it has its whole burst.
	for i := 0; i < KeyBurst-HostRate; i++ {
		if status, _, _ := r.send(t, other); status != 200 {
			t.Fatalf("other host send %d: %d", i, status)
		}
	}
	if n := len(r.apple.requests()); n != HostBurst+KeyBurst {
		t.Fatalf("Apple saw %d", n)
	}
}

// Twenty sends travel on one connection.
func TestOneConnectionReused(t *testing.T) {
	r := newRig(t, equipoConf)
	for i := 0; i < 20; i++ {
		if status, _, _ := r.send(t, push()); status != 200 {
			t.Fatal(status)
		}
	}
	opened, _ := r.apple.conns()
	if len(opened) != 1 {
		t.Fatalf("%d connections for twenty sends", len(opened))
	}
}

// Two keys armed: alternating sends each travel on their own key's
// connection; the fake refuses a kid on a connection bound to another.
func TestKeysUseTheirOwnConnections(t *testing.T) {
	r := newRig(t, equipoConf+"key "+testKeyID2+" "+testTeam+" production works.oficina.calls\n"+
		"grant "+testAcct+"/calls works.oficina.calls\n")
	other, _ := genP8(t)
	writeFile(t, r.dir, "AuthKey_"+testKeyID2+".p8", other)
	r.watch.Reload()
	r.apple.setPortal(testKeyID2, "works.oficina.calls")
	calls := push()
	calls.App, calls.Topic = "calls", "works.oficina.calls"
	for i := 0; i < 6; i++ {
		q := push()
		if i%2 == 1 {
			q = calls
		}
		if status, ans, _ := r.send(t, q); status != 200 || ans.Status != 200 {
			t.Fatalf("send %d: %d %+v", i, status, ans)
		}
	}
	opened, _ := r.apple.conns()
	if len(opened) != 2 {
		t.Fatalf("%d connections for two keys", len(opened))
	}
}

// TestConnectionFollowsConnKey is option (c)'s guard (spec §11 item 5):
// every reload kind, against a fake that fixes a connection's key and
// topics when it opens. A pool keyed by anything less than connKeyOf's
// whole configuration fails one of these.
func TestConnectionFollowsConnKey(t *testing.T) {
	r := newRig(t, equipoConf)
	send := func(step string, q pushsubmit.SendRequest) {
		t.Helper()
		if status, ans, _ := r.send(t, q); status != 200 || ans.Status != 200 {
			t.Fatalf("%s: %d %+v", step, status, ans)
		}
	}
	lastConn := func() string { reqs := r.apple.requests(); return reqs[len(reqs)-1].conn }
	waitClosed := func(step, conn string) { t.Helper(); r.apple.waitClosed(t, step, conn) }
	send("first", push())
	c0 := lastConn()
	mints := r.watch.cur.tokens[r.watch.cur.Conf.Keys[0].identity()].mints

	// Grant only, and three SIGHUP-style reloads: the same connection,
	// nothing minted.
	writeFile(t, r.dir, ConfName, []byte(equipoConf+"grant "+testAcct+"/calls "+testBundle+"\n"))
	r.watch.Check()
	for i := 0; i < 3; i++ {
		r.watch.Reload()
	}
	send("grant only", push())
	if c := lastConn(); c != c0 {
		t.Fatal("grant only: a new connection")
	}
	cur := r.watch.cur
	if n := cur.tokens[cur.Conf.Keys[0].identity()].mints; n != mints {
		t.Fatalf("grant only: %d mints, want %d", n, mints)
	}

	// Topic added (in Apple's portal, then the line): a new connection
	// that carries it; the old one closed.
	r.apple.setPortal(testKeyID, testBundle, "works.oficina.calls")
	writeFile(t, r.dir, ConfName, []byte("key "+testKeyID+" "+testTeam+" production "+testBundle+" works.oficina.calls\n"+
		"grant "+testAcct+"/"+testApp+" "+testBundle+"\ngrant "+testAcct+"/calls works.oficina.calls\n"))
	r.watch.Check()
	calls := push()
	calls.App, calls.Topic = "calls", "works.oficina.calls"
	send("topic added", calls)
	c1 := lastConn()
	if c1 == c0 {
		t.Fatal("topic added: the old connection carried it")
	}
	waitClosed("topic added", c0)
	cur = r.watch.cur
	if n := cur.tokens[cur.Conf.Keys[0].identity()].mints; n != mints {
		t.Fatalf("topic added: %d mints (the token stays with the identity)", n)
	}

	// Topic removed: a new connection.
	r.apple.setPortal(testKeyID, testBundle)
	writeFile(t, r.dir, ConfName, []byte(equipoConf))
	r.watch.Check()
	send("topic removed", push())
	c2 := lastConn()
	if c2 == c1 {
		t.Fatal("topic removed: the old connection")
	}
	waitClosed("topic removed", c1)

	// Key replaced (a rotation's new .p8 under the same ID): a new
	// connection and a new token.
	p8, priv := genP8(t)
	writeFile(t, r.dir, "AuthKey_"+testKeyID+".p8", p8)
	r.watch.Check()
	send("key replaced", push())
	c3 := lastConn()
	if c3 == c2 {
		t.Fatal("key replaced: the old connection")
	}
	verifyToken(t, r.apple.requests()[len(r.apple.requests())-1].token, &priv.PublicKey, testKeyID, testTeam)
	waitClosed("key replaced", c2)

	// Environment changed: a new connection.
	writeFile(t, r.dir, ConfName, []byte(strings.Replace(equipoConf, "production", "development", 1)))
	r.watch.Check()
	dev := push()
	dev.Environment = "development"
	send("environment changed", dev)
	if c := lastConn(); c == c3 {
		t.Fatal("environment changed: the old connection")
	}
	waitClosed("environment changed", c3)
}

// A known token and payload never reach a log line (Review Focus 5,
// pusher half): sent, refused, Apple's error, transport failure, a token
// in the topic field, a broken file.
func TestPushNeverLogsTokenOrPayload(t *testing.T) {
	r := newRig(t, equipoConf)
	r.send(t, push())
	r.apple.setAnswer(func(seenReq) (int, string, int64) { return 400, "BadDeviceToken", 0 })
	r.send(t, push())
	r.apple.setAnswer(func(seenReq) (int, string, int64) { return -1, "", 0 })
	r.send(t, push())
	r.apple.setAnswer(func(seenReq) (int, string, int64) { return 403, "InvalidProviderToken", 0 })
	r.send(t, push())
	q := push()
	q.App = "docs"
	r.send(t, q)
	q = push()
	q.Topic = testToken
	r.send(t, q)
	q = push()
	q.Payload = json.RawMessage(`{"a":"` + testPayloadTag + strings.Repeat("x", 5000) + `"}`)
	r.send(t, q)
	r.sendRaw(t, context.Background(), []byte(`{"device_token":"`+testToken+`","payload":{"x":"`+testPayloadTag+`"`))
	writeFile(t, r.dir, ConfName, []byte("key "+testToken+"\n"))
	r.watch.Check()
	r.send(t, push())
	all := r.log.all()
	if len(all) < 9 {
		t.Fatalf("only %d lines", len(all))
	}
	for _, l := range all {
		if strings.Contains(l, testToken) || strings.Contains(l, testToken[:16]) || strings.Contains(l, testPayloadTag) {
			t.Fatalf("a log line carries the token or payload: %q", l)
		}
	}
}

// The log line is the plan's shape.
func TestPushLogLineShape(t *testing.T) {
	r := newRig(t, equipoConf)
	r.send(t, push())
	want := "push acct=" + testAcct + " app=" + testApp + " host=" + testHost + " topic=" + testBundle + " type=alert prio=10 env=production bytes="
	if r.log.count(want) != 1 {
		t.Fatalf("no line %q in %q", want, r.log.all())
	}
}

// The in-flight bound is 32: the 33rd concurrent push is 503.
func TestPusherInFlightBound(t *testing.T) {
	r := newRig(t, equipoConf)
	release := make(chan struct{})
	var started sync.WaitGroup
	started.Add(maxInFlight)
	var once sync.Map
	r.apple.mu.Lock()
	r.apple.blockFor = func(q seenReq) bool {
		if _, dup := once.LoadOrStore(q.header.Get("apns-collapse-id"), true); !dup {
			started.Done()
		}
		<-release
		return false
	}
	r.apple.mu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < maxInFlight; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			q := push()
			q.Host = "h" + strconv.Itoa(i) + ".equipo.oficina.works"
			q.CollapseID = strconv.Itoa(i)
			r.send(t, q)
		}(i)
	}
	started.Wait()
	q := push()
	q.Host = "last.equipo.oficina.works"
	status, ans, retry := r.send(t, q)
	close(release)
	wg.Wait()
	if status != 503 || ans.Code != pushsubmit.CodePusherUnavailable || retry != "5" {
		t.Fatalf("33rd: %d %q %q", status, ans.Code, retry)
	}
}

// The production wiring builds over a directory and is unhealthy until a
// good file loads.
func TestBuildIsUnhealthyWithoutAFile(t *testing.T) {
	noOwnerCheck(t)
	dir := t.TempDir()
	_, healthy, _ := Build(dir, nil)
	if healthy() == nil {
		t.Fatal("healthy with no grant file")
	}
	p8, _ := genP8(t)
	writeFile(t, dir, "AuthKey_"+testKeyID+".p8", p8)
	writeFile(t, dir, ConfName, []byte(equipoConf))
	_, healthy, _ = Build(dir, nil)
	if err := healthy(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ConfName)); err != nil {
		t.Fatal(err)
	}
}

// A send that read the configuration before a reload gets a pool that is
// retired already: its connection closes when it ends.
func TestStaleKeyPoolIsNotKept(t *testing.T) {
	r := newRig(t, equipoConf)
	stale := r.watch.cur.Conf.Keys[0]
	r.send(t, push())
	writeFile(t, r.dir, ConfName, []byte(strings.Replace(equipoConf, "production", "development", 1)))
	r.watch.Check()
	p := r.apns.acquire(stale)
	if !p.retired {
		t.Fatal("a pool for a retired configuration was kept")
	}
	r.apns.release(p)
	r.apns.mu.Lock()
	n := len(r.apns.pools)
	r.apns.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d pools kept, want 0 (the new key has sent nothing yet)", n)
	}
}
