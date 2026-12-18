package signin

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
	"time"
)

var (
	testRoot  = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	otherRoot = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))
	testNow   = time.Unix(1_800_000_000, 0)
)

func rootPub(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }

const (
	tAcct = "kqzvbmt"
	tApp  = "notes"
	tHost = "notes.kqzvbmt.apps.example.com"
	tGID  = "0123456789abcdef0123456789abcdef"
	tSub  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func testPass(t *testing.T) Pass {
	t.Helper()
	p, err := NewPass(tAcct, tApp, tHost, tSub, tGID, testNow)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func target() Target { return Target{Account: tAcct, App: tApp, Host: tHost, GID: tGID} }

// signRaw signs payload bytes as a pass would be, with a chosen separator,
// so tests can build passes the shape checks must refuse.
func signRaw(k ed25519.PrivateKey, sep string, payload []byte) string {
	b := base64.RawURLEncoding.EncodeToString(payload)
	return b + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(k, []byte(sep+b)))
}

func TestSigninPassSignVerify(t *testing.T) {
	p := testPass(t)
	if p.V != 1 || p.EXP-p.IAT != int64(PassLifetime/time.Second) || len(p.SID) != 32 {
		t.Fatalf("NewPass shape: %+v", p)
	}
	raw, err := SignPass(testRoot, p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyPass(rootPub(testRoot), raw, target(), testNow.Add(time.Minute))
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if got != p {
		t.Fatalf("round trip: %+v != %+v", got, p)
	}

	// The wire is exactly base64url(payload) "." base64url(sig over the
	// separator and the encoded payload).
	payload, _ := json.Marshal(p)
	if want := signRaw(testRoot, "carlos signin-pass v1\n", payload); raw != want {
		t.Fatalf("wire:\n got %s\nwant %s", raw, want)
	}

	pub := rootPub(testRoot)
	refuse := func(name, raw string, now time.Time) {
		t.Helper()
		if _, err := VerifyPass(pub, raw, target(), now); err == nil {
			t.Errorf("%s: admitted", name)
		}
	}
	// Expiry and skew.
	refuse("at exp", raw, time.Unix(p.EXP, 0))
	refuse("after exp", raw, time.Unix(p.EXP, 0).Add(time.Second))
	refuse("iat 5 min ahead", raw, time.Unix(p.IAT, 0).Add(-MaxClockSkew))
	if _, err := VerifyPass(pub, raw, target(), time.Unix(p.IAT, 0).Add(-MaxClockSkew+time.Second)); err != nil {
		t.Errorf("iat just inside skew refused: %v", err)
	}
	// Another key; no separator; another root-signed domain's separator.
	other, _ := SignPass(otherRoot, p)
	refuse("other key", other, testNow)
	refuse("no separator", signRaw(testRoot, "", payload), testNow)
	refuse("door-key separator", signRaw(testRoot, "carlos door-keys v1\n", payload), testNow)
	refuse("list separator", signRaw(testRoot, "carlos signin-revocations v1\n", payload), testNow)
	// Lifetime over 12 h, even when signed.
	long := p
	long.EXP = long.IAT + int64(PassLifetime/time.Second) + 1
	lp, _ := json.Marshal(long)
	refuse("lifetime over 12h", signRaw(testRoot, passDomain, lp), testNow)
	if _, err := SignPass(testRoot, long); err == nil {
		t.Error("SignPass signed a 12h+1s pass")
	}
	// Version.
	v2 := p
	v2.V = 2
	vp, _ := json.Marshal(v2)
	refuse("v2", signRaw(testRoot, passDomain, vp), testNow)
	// Parse ambiguity: every non-canonical payload is refused even when
	// signed, as are malformed wires.
	for name, js := range map[string]string{
		"duplicate key":  strings.Replace(string(payload), `"v":1,`, `"v":1,"v":1,`, 1),
		"case-folded":    strings.Replace(string(payload), `"sub":`, `"SUB":`, 1),
		"unknown field":  strings.Replace(string(payload), `"v":1,`, `"v":1,"x":1,`, 1),
		"whitespace":     strings.Replace(string(payload), `"v":1,`, `"v": 1,`, 1),
		"trailing bytes": string(payload) + " ",
		"reordered":      strings.TrimSuffix(strings.Replace(string(payload), `{"v":1,`, `{`, 1), "}") + `,"v":1}`,
	} {
		refuse(name, signRaw(testRoot, passDomain, []byte(js)), testNow)
	}
	parts := strings.Split(raw, ".")
	refuse("padded", parts[0]+"=."+parts[1], testNow)
	refuse("three parts", raw+".x", testNow)
	// Std alphabet: the same pass, both parts re-encoded with + and /. A
	// wire with no - or _ (about one random pass in fifteen) re-encodes to
	// itself, so walk fixed sids until one does not. Signing is
	// deterministic, so every run picks the same sid.
	for i := 0; ; i++ {
		if i == 256 {
			t.Fatal("std alphabet: no sid in 256 gives a wire with - or _")
		}
		q := p
		q.SID = hex.EncodeToString(append(make([]byte, 15), byte(i)))
		w, err := SignPass(testRoot, q)
		if err != nil {
			t.Fatal(err)
		}
		if std := stdAlphabet(t, w); std != w {
			if _, err := VerifyPass(pub, w, target(), testNow); err != nil {
				t.Fatalf("std alphabet control: %v", err)
			}
			refuse("std alphabet", std, testNow)
			break
		}
	}
	refuse("empty", "", testNow)
	refuse("huge", strings.Repeat("a", 5000)+"."+parts[1], testNow)
	refuse("tampered", tamperAt(parts[0], 10)+"."+parts[1], testNow)

	// Shape refusals at sign time.
	for name, mut := range map[string]func(*Pass){
		"bad sub":        func(q *Pass) { q.Sub = "AA" + q.Sub[2:] },
		"bad gid":        func(q *Pass) { q.GID = "xyz" },
		"bad sid":        func(q *Pass) { q.SID = "" },
		"bad account":    func(q *Pass) { q.Account = "Kq" },
		"bad app":        func(q *Pass) { q.App = "-x" },
		"host not sqid":  func(q *Pass) { q.Host = "notes.other.apps.example.com" },
		"host uppercase": func(q *Pass) { q.Host = "notes.kqzvbmt.Apps.example.com" },
		"host bare":      func(q *Pass) { q.Host = "notes.kqzvbmt." },
		"iat zero":       func(q *Pass) { q.IAT, q.EXP = 0, int64(PassLifetime/time.Second) },
		"exp before iat": func(q *Pass) { q.EXP = q.IAT },
	} {
		q := p
		mut(&q)
		if _, err := SignPass(testRoot, q); err == nil {
			t.Errorf("SignPass %s: signed", name)
		}
	}
	if _, err := SignPass(nil, p); err == nil {
		t.Error("SignPass with no key")
	}
	if _, err := VerifyPass(nil, raw, target(), testNow); err == nil {
		t.Error("VerifyPass with no key")
	}
}

func TestSigninPassOldGid(t *testing.T) {
	p := testPass(t)
	raw, _ := SignPass(testRoot, p)
	// The app is purged and recreated, or the gate goes off and on: the
	// route row now names a new gid, and the old pass is refused.
	tg := target()
	tg.GID = "fedcba9876543210fedcba9876543210"
	if _, err := VerifyPass(rootPub(testRoot), raw, tg, testNow); err == nil {
		t.Fatal("a pass with the old gid was admitted")
	}
	tg.GID = ""
	if _, err := VerifyPass(rootPub(testRoot), raw, tg, testNow); err == nil {
		t.Fatal("a route with no gid admitted a pass")
	}
}

func TestSigninPassMatchesRoute(t *testing.T) {
	p := testPass(t)
	raw, _ := SignPass(testRoot, p)
	for name, mut := range map[string]func(*Target){
		"account": func(g *Target) { g.Account = "zzzzzzz" },
		"app":     func(g *Target) { g.App = "other" },
		"host":    func(g *Target) { g.Host = "notes.kqzvbmt.apps.example.org" },
		"empty":   func(g *Target) { *g = Target{} },
	} {
		g := target()
		mut(&g)
		if _, err := VerifyPass(rootPub(testRoot), raw, g, testNow); err == nil {
			t.Errorf("%s mismatch admitted", name)
		}
	}
}

func testList() List {
	return List{V: 1, Account: tAcct, Revision: 4,
		Entries:  []Entry{{Sub: tSub, At: 1_799_999_000}, {All: true, At: 1_799_990_000}},
		SignedAt: testNow.Unix(), ValidUntil: testNow.Add(ListLifetime).Unix()}
}

func TestSigninListVerify(t *testing.T) {
	if got := ListKey(tAcct); got != "control/signin/revocations/kqzvbmt.json" {
		t.Fatalf("ListKey = %q", got)
	}
	for _, bad := range []string{"", "../x", "KQZ", "ab", "kqzvbmt/x"} {
		if got := ListKey(bad); got != "" {
			t.Errorf("ListKey(%q) = %q, want \"\"", bad, got)
		}
	}

	l := testList()
	wire, err := SignList(testRoot, l)
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenList(rootPub(testRoot), wire, tAcct)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got.Revision != 4 || len(got.Entries) != 2 || got.Entries[1] != l.Entries[1] {
		t.Fatalf("round trip: %+v", got)
	}
	// Wire: {"payload":b64,"sig":b64(sig over separator || payload)}.
	var w struct{ Payload, Sig string }
	if err := json.Unmarshal(wire, &w); err != nil {
		t.Fatal(err)
	}
	pb, _ := base64.StdEncoding.DecodeString(w.Payload)
	if !strings.Contains(string(pb), `"entries":[{"sub":"`+tSub+`","at":1799999000},{"all":true,"at":1799990000}]`) {
		t.Fatalf("payload shape: %s", pb)
	}
	sig, _ := base64.StdEncoding.DecodeString(w.Sig)
	if !ed25519.Verify(rootPub(testRoot), []byte("carlos signin-revocations v1\n"+w.Payload), sig) {
		t.Fatal("signature is not over the separator and the payload")
	}

	if _, err := OpenList(rootPub(testRoot), wire, "zzzzzzz"); err == nil {
		t.Error("a list for another account opened")
	}
	if _, err := OpenList(rootPub(otherRoot), wire, tAcct); err == nil {
		t.Error("a list under another key opened")
	}
	resign := func(sep string, payload []byte) []byte {
		b := base64.StdEncoding.EncodeToString(payload)
		out, _ := json.Marshal(map[string]string{"payload": b,
			"sig": base64.StdEncoding.EncodeToString(ed25519.Sign(testRoot, []byte(sep+b)))})
		return out
	}
	if _, err := OpenList(rootPub(testRoot), resign(listDomain, pb), tAcct); err != nil {
		t.Fatalf("resign control: %v", err)
	}
	for name, wire := range map[string][]byte{
		"no separator":      resign("", pb),
		"door-key domain":   resign("carlos door-keys v1\n", pb),
		"pass domain":       resign(passDomain, pb),
		"duplicate key":     resign(listDomain, []byte(strings.Replace(string(pb), `"v":1,`, `"v":1,"v":1,`, 1))),
		"unknown field":     resign(listDomain, []byte(strings.Replace(string(pb), `"v":1,`, `"v":1,"z":0,`, 1))),
		"null entries":      resign(listDomain, []byte(strings.Replace(string(pb), `"entries":[{"sub":"`+tSub+`","at":1799999000},{"all":true,"at":1799990000}]`, `"entries":null`, 1))),
		"sub and all":       resign(listDomain, []byte(strings.Replace(string(pb), `{"all":true,`, `{"sub":"`+tSub+`","all":true,`, 1))),
		"wrapper extra":     []byte(strings.Replace(string(wire), `{"payload"`, `{"x":1,"payload"`, 1)),
		"wrapper dup":       []byte(strings.Replace(string(wire), `{"payload"`, `{"sig":"","payload"`, 1)),
		"not json":          []byte("nope"),
		"empty":             nil,
		"oversize":          append(append([]byte{}, wire...), bytes.Repeat([]byte(" "), MaxListBytes)...),
		"payload is pass's": resign(listDomain, []byte(`{"v":1}`)),
	} {
		if _, err := OpenList(rootPub(testRoot), wire, tAcct); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	for name, mut := range map[string]func(*List){
		"v2":                func(x *List) { x.V = 2 },
		"revision 0":        func(x *List) { x.Revision = 0 },
		"lifetime > 10 min": func(x *List) { x.ValidUntil = x.SignedAt + 601 },
		"valid before sign": func(x *List) { x.ValidUntil = x.SignedAt },
		"bad sub":           func(x *List) { x.Entries[0].Sub = "nothex" },
		"neither":           func(x *List) { x.Entries[0].Sub = "" },
		"at zero":           func(x *List) { x.Entries[0].At = 0 },
		"dup sub":           func(x *List) { x.Entries[1] = x.Entries[0] },
		"two all":           func(x *List) { x.Entries[0] = x.Entries[1] },
		"bad account":       func(x *List) { x.Account = "X" },
	} {
		x := testList()
		mut(&x)
		if _, err := SignList(testRoot, x); err == nil {
			t.Errorf("SignList %s: signed", name)
		}
	}
	empty := testList()
	empty.Entries = nil
	ew, err := SignList(testRoot, empty)
	if err != nil {
		t.Fatalf("empty list: %v", err)
	}
	if !bytes.Contains(ew, []byte("payload")) {
		t.Fatal("empty list wire")
	}
	if el, err := OpenList(rootPub(testRoot), ew, tAcct); err != nil || el.Entries == nil || len(el.Entries) != 0 {
		t.Fatalf("empty list open: %+v %v", el, err)
	}

	// Admission window: signed_at < now + 5m and now + 5m < valid_until.
	if !got.Cutoffs().Current(testNow) || !got.Cutoffs().Current(testNow.Add(4*time.Minute+59*time.Second)) {
		t.Error("a fresh list is not current")
	}
	if got.Cutoffs().Current(testNow.Add(5 * time.Minute)) {
		t.Error("a list is current at valid_until - 5 min")
	}
	if got.Cutoffs().Current(testNow.Add(-5 * time.Minute)) {
		t.Error("a list signed 5 min in the future is current")
	}
	// Voids: a subject entry or an account-wide entry with at >= iat.
	if !got.Cutoffs().Voids(tSub, 1_799_999_000) || got.Cutoffs().Voids(tSub, 1_799_999_001) {
		t.Error("subject cutoff")
	}
	other := strings.Repeat("b", 64)
	if !got.Cutoffs().Voids(other, 1_799_990_000) || got.Cutoffs().Voids(other, 1_799_990_001) {
		t.Error("account-wide cutoff")
	}
}

func TestSigninAttemptToken(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	a, err := NewAttemptID()
	if err != nil || len(a) != 22 || !ValidAttemptID(a) {
		t.Fatalf("NewAttemptID = %q, %v", a, err)
	}
	for _, bad := range []string{"", strings.Repeat("A", 21), strings.Repeat("A", 23), strings.Repeat("A", 21) + "B", strings.Repeat("A", 21) + "+", strings.Repeat("A", 20) + "=="} {
		if ValidAttemptID(bad) {
			t.Errorf("ValidAttemptID(%q)", bad)
		}
	}
	at := Attempt{A: a, Host: tHost, Next: "/x?y=1", Exp: testNow.Add(AttemptLifetime).Unix()}
	tok, err := SignAttempt(key, at)
	if err != nil {
		t.Fatal(err)
	}
	b64, macB64, ok := strings.Cut(tok, ".")
	if !ok {
		t.Fatal("no dot")
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte("carlos-signin-attempt v1\n" + b64))
	if macB64 != base64.RawURLEncoding.EncodeToString(m.Sum(nil)) {
		t.Fatal("MAC is not over the label and the encoded payload")
	}
	if pl, _ := base64.RawURLEncoding.DecodeString(b64); string(pl) != `{"a":"`+a+`","h":"`+tHost+`","next":"/x?y=1","exp":`+itoa(at.Exp)+`}` {
		t.Fatalf("payload: %s", pl)
	}
	got, err := OpenAttempt(key, tok, testNow)
	if err != nil || got != at {
		t.Fatalf("open: %+v %v", got, err)
	}
	refuse := func(name, tok string, k []byte, now time.Time) {
		t.Helper()
		if _, err := OpenAttempt(k, tok, now); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	refuse("expired", tok, key, time.Unix(at.Exp, 0))
	refuse("other key", tok, bytes.Repeat([]byte{2}, 32), testNow)
	refuse("short key", tok, key[:16], testNow)
	refuse("tampered", b64+"."+tamperAt(macB64, 5), key, testNow)
	remac := func(payload string) string {
		pb := base64.RawURLEncoding.EncodeToString([]byte(payload))
		m := hmac.New(sha256.New, key)
		m.Write([]byte(attemptLabel + pb))
		return pb + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
	}
	base := `{"a":"` + a + `","h":"` + tHost + `","next":"/x?y=1","exp":` + itoa(at.Exp) + `}`
	if _, err := OpenAttempt(key, remac(base), testNow); err != nil {
		t.Fatalf("remac control: %v", err)
	}
	refuse("dup key", remac(strings.Replace(base, `"next"`, `"h":"x.y","next"`, 1)), key, testNow)
	refuse("unknown", remac(strings.Replace(base, `"next"`, `"z":1,"next"`, 1)), key, testNow)
	refuse("unsafe next", remac(strings.Replace(base, `/x?y=1`, `//evil.example`, 1)), key, testNow)
	refuse("carlos next", remac(strings.Replace(base, `/x?y=1`, `/.carlos/signin/key`, 1)), key, testNow)
	refuse("bad A", remac(strings.Replace(base, a, "short", 1)), key, testNow)
	refuse("far exp", remac(strings.Replace(base, itoa(at.Exp), itoa(at.Exp+60), 1)), key, testNow)
	refuse("host newline", remac(strings.Replace(base, tHost, `a\nb`, 1)), key, testNow)

	if _, err := SignAttempt(key, Attempt{A: a, Host: tHost, Next: "//evil", Exp: at.Exp}); err == nil {
		t.Error("SignAttempt with an unsafe next")
	}
	if _, err := SignAttempt(key[:31], at); err == nil {
		t.Error("SignAttempt with a short key")
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestSigninVoucher(t *testing.T) {
	cur, next := bytes.Repeat([]byte{3}, 32), bytes.Repeat([]byte{4}, 32)
	a, _ := NewAttemptID()
	sk, pk, err := NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if len(pk) != 87 || !bytes.Equal(mustB64URL(t, pk), sk.PublicKey().Bytes()) {
		t.Fatalf("pk is not the base64url uncompressed point: %q", pk)
	}
	if _, err := ParsePublicKey(pk); err != nil {
		t.Fatal(err)
	}
	state, err := NewState()
	if err != nil || !ValidState(state) || len(state) != 32 {
		t.Fatalf("state %q %v", state, err)
	}
	v, err := MakeVoucher(cur, a, tHost, pk, state)
	if err != nil {
		t.Fatal(err)
	}
	m := hmac.New(sha256.New, cur)
	m.Write([]byte("carlos-signin-voucher v1\n" + a + "\n" + tHost + "\n" + pk + "\n" + state))
	if v != base64.RawURLEncoding.EncodeToString(m.Sum(nil)) {
		t.Fatal("voucher is not the spec's MAC")
	}
	if !VerifyVoucher(cur, nil, a, tHost, pk, state, v) || !VerifyVoucher(nil, cur, a, tHost, pk, state, v) {
		t.Fatal("voucher under current refused")
	}
	vn, _ := MakeVoucher(next, a, tHost, pk, state)
	if !VerifyVoucher(cur, next, a, tHost, pk, state, vn) {
		t.Fatal("voucher under next refused")
	}
	a2, _ := NewAttemptID()
	_, pk2, _ := NewKeyPair()
	s2, _ := NewState()
	for name, ok := range map[string]bool{
		"other attempt": VerifyVoucher(cur, next, a2, tHost, pk, state, v),
		"other host":    VerifyVoucher(cur, next, a, "x."+tHost, pk, state, v),
		"other pk":      VerifyVoucher(cur, next, a, tHost, pk2, state, v),
		"other state":   VerifyVoucher(cur, next, a, tHost, pk, s2, v),
		"no keys":       VerifyVoucher(nil, nil, a, tHost, pk, state, v),
		"short key":     VerifyVoucher(cur[:31], nil, a, tHost, pk, state, v),
		"padded":        VerifyVoucher(cur, next, a, tHost, pk, state, v+"="),
		"empty v":       VerifyVoucher(cur, next, a, tHost, pk, state, ""),
		"newline host":  VerifyVoucher(cur, next, a, tHost+"\n", pk, state, v),
	} {
		if ok {
			t.Errorf("%s: verified", name)
		}
	}
	for name, args := range map[string][4]string{
		"bad attempt": {"x", tHost, pk, state},
		"bad host":    {a, "a\nb", pk, state},
		"bad pk":      {a, tHost, "AAAA", state},
		"bad state":   {a, tHost, pk, "ABCDEF"},
	} {
		if _, err := MakeVoucher(cur, args[0], args[1], args[2], args[3]); err == nil {
			t.Errorf("MakeVoucher %s: made", name)
		}
	}
	// A right MAC under a key shorter than 32 bytes, or over a field of
	// the wrong shape, is still refused.
	rawMAC := func(key []byte, a, h, pk, st string) string {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(voucherLabel + a + "\n" + h + "\n" + pk + "\n" + st))
		return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
	}
	if VerifyVoucher(cur[:31], nil, a, tHost, pk, state, rawMAC(cur[:31], a, tHost, pk, state)) {
		t.Error("a 31-byte key verified")
	}
	up := strings.ToUpper(state)
	if VerifyVoucher(cur, nil, a, tHost, pk, up, rawMAC(cur, a, tHost, pk, up)) {
		t.Error("an upper-case state verified")
	}
	if VerifyVoucher(cur, nil, a, "Notes."+tHost, pk, state, rawMAC(cur, a, "Notes."+tHost, pk, state)) {
		t.Error("an unnormalised host verified")
	}
	// The forwarded-for proof's label is not ours.
	if voucherLabel == "carlos-forwarded-for\n" {
		t.Fatal("labels collide")
	}
}

func mustB64URL(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSigninSealOpen(t *testing.T) {
	sk, pk, _ := NewKeyPair()
	a, _ := NewAttemptID()
	state, _ := NewState()
	pass, _ := SignPass(testRoot, testPass(t))
	sealed, err := Seal(pk, a, state, tHost, pass, "/after")
	if err != nil {
		t.Fatal(err)
	}
	gp, gn, err := Open(sk, sealed, a, state, tHost)
	if err != nil || gp != pass || gn != "/after" {
		t.Fatalf("open: %q %q %v", gp, gn, err)
	}
	a2, _ := NewAttemptID()
	s2, _ := NewState()
	sk2, _, _ := NewKeyPair()
	for name, args := range map[string][3]string{
		"wrong attempt": {a2, state, tHost},
		"wrong state":   {a, s2, tHost},
		"wrong host":    {a, state, "other.kqzvbmt.apps.example.com"},
	} {
		if _, _, err := Open(sk, sealed, args[0], args[1], args[2]); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	if _, _, err := Open(sk2, sealed, a, state, tHost); err == nil {
		t.Error("wrong sk: opened")
	}
	raw := mustB64URL(t, sealed)
	raw[len(raw)-1] ^= 1
	if _, _, err := Open(sk, base64.RawURLEncoding.EncodeToString(raw), a, state, tHost); err == nil {
		t.Error("tampered: opened")
	}
	if _, _, err := Open(sk, sealed+"=", a, state, tHost); err == nil {
		t.Error("padded: opened")
	}
	if _, _, err := Open(sk, "AAAA", a, state, tHost); err == nil {
		t.Error("short: opened")
	}

	// Info-string separation: the same layout under appconfig's info
	// strings (and with the right AAD) does not open.
	if sealInfo != "carlos-signin-v1" {
		t.Fatalf("sealInfo = %q", sealInfo)
	}
	pub, _ := ParsePublicKey(pk)
	aad := []byte(a + "\n" + state + "\n" + tHost)
	pt, _ := json.Marshal(sealedBody{P: pass, Next: "/after"})
	for _, info := range []string{"carlos-secrets-v1", "carlos-secrets-v2", ""} {
		eph, _ := ecdh.P256().GenerateKey(randReader)
		s, err := sealWith(eph, make([]byte, 12), pub, info, aad, pt)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := Open(sk, s, a, state, tHost); err == nil {
			t.Errorf("info %q: opened", info)
		}
	}
	eph, _ := ecdh.P256().GenerateKey(randReader)
	if s, _ := sealWith(eph, make([]byte, 12), pub, sealInfo, aad, pt); s == "" {
		t.Fatal("control seal")
	} else if _, _, err := Open(sk, s, a, state, tHost); err != nil {
		t.Fatalf("control open: %v", err)
	}
	// A non-canonical plaintext, an unsafe next, or no pass is refused.
	for name, body := range map[string]string{
		"dup":         `{"p":"x","p":"` + pass + `","next":"/"}`,
		"unsafe next": `{"p":"` + pass + `","next":"//evil"}`,
		"no pass":     `{"p":"","next":"/"}`,
		"extra":       `{"p":"` + pass + `","next":"/","x":1}`,
	} {
		eph, _ := ecdh.P256().GenerateKey(randReader)
		s, _ := sealWith(eph, make([]byte, 12), pub, sealInfo, aad, []byte(body))
		if _, _, err := Open(sk, s, a, state, tHost); err == nil {
			t.Errorf("plaintext %s: opened", name)
		}
	}
	if _, err := Seal(pk, a, state, tHost, pass, "//evil"); err == nil {
		t.Error("Seal with an unsafe next")
	}
	if _, err := Seal("AAAA", a, state, tHost, pass, "/"); err == nil {
		t.Error("Seal to a bad pk")
	}
	if _, err := Seal(pk, a, state, "a\nb", pass, "/"); err == nil {
		t.Error("Seal with a newline host")
	}
}

func TestSigninSubject(t *testing.T) {
	key := bytes.Repeat([]byte{5}, 32)
	got, err := Subject(key, tAcct, "Ann@Example.com")
	if err != nil {
		t.Fatal(err)
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(tAcct + "\n" + "Ann@Example.com"))
	if got != hex.EncodeToString(m.Sum(nil)) || !ValidSubject(got) {
		t.Fatalf("subject = %q", got)
	}
	// The address exactly as stored: no normalisation, so another
	// spelling is another subject.
	if again, _ := Subject(key, tAcct, "Ann@Example.com"); again != got {
		t.Fatal("not deterministic")
	}
	if low, _ := Subject(key, tAcct, "ann@example.com"); low == got {
		t.Fatal("normalised the address")
	}
	if o, _ := Subject(bytes.Repeat([]byte{6}, 32), tAcct, "Ann@Example.com"); o == got {
		t.Fatal("key ignored")
	}
	if o, _ := Subject(key, "zzzzzzz", "Ann@Example.com"); o == got {
		t.Fatal("sqid ignored")
	}
	for name, f := range map[string]func() (string, error){
		"short key":     func() (string, error) { return Subject(key[:31], tAcct, "a@b") },
		"bad sqid":      func() (string, error) { return Subject(key, "a\nb", "a@b") },
		"empty address": func() (string, error) { return Subject(key, tAcct, "") },
	} {
		if _, err := f(); err == nil {
			t.Errorf("%s: made a subject", name)
		}
	}
	if ValidSubject(strings.ToUpper(got)) || ValidSubject(got[:63]) {
		t.Error("ValidSubject too loose")
	}
}

func TestSigninNext(t *testing.T) {
	long := "/" + strings.Repeat("a", 2047)
	for in, want := range map[string]string{
		"/x?y=1#z":                  "/x?y=1#z",
		"":                          "/",
		"x":                         "/",
		"//evil.example":            "/",
		"/\\evil.example":           "/",
		"/\t/evil.example":          "/",
		"/.carlos/gate":             "/",
		"/.carlos/signin/key?a=b":   "/",
		"/.carlos/anything":         "/",
		"/.carlos":                  "/",
		"/.carlosx":                 "/.carlosx",
		"/a/../.carlos/signin/key":  "/",
		"/a\\..\\.carlos/signin":    "/",
		"/%2Ecarlos/signin/key":     "/",
		"/%2ecarlos/x":              "/",
		"/%zz":                      "/",
		"/.CARLOS/signin/key":       "/",
		"/ok\xff":                   "/",
		long:                        long,
		long + "a":                  "/",
		"/path?next=/.carlos/x":     "/path?next=/.carlos/x",
		"/docs/.carlos-not-special": "/docs/.carlos-not-special",
	} {
		if got := Next(in); got != want {
			t.Errorf("Next(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSigninIsLegPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/.carlos/signin/start":    true,
		"/.carlos/signin/key":      true,
		"/.carlos/signin/callback": true,
		"/.carlos/signin/other":    true,
		"/.carlos/signin/":         true,
		"/.carlos/signin":          true,
		"/.CARLOS/SignIn/key":      true,
		"/x/../.carlos/signin/key": true,
		"/%2Ecarlos/signin/key":    true,
		"/.carlos//signin/key":     true,
		"/.carlos/signinx":         false,
		"/.carlos/gate":            false,
		"/":                        false,
		"":                         false,
		"/app/.carlos/signin/key":  false,
	} {
		if got := IsLegPath(p); got != want {
			t.Errorf("IsLegPath(%q) = %v, want %v", p, got, want)
		}
	}
}

// Every root-key separator in the repo, pinned distinct from ours; none is
// a prefix of another of ours.
func TestSigninDomainSeparators(t *testing.T) {
	if passDomain != "carlos signin-pass v1\n" || listDomain != "carlos signin-revocations v1\n" {
		t.Fatal("separators")
	}
	others := []string{
		"carlos door-keys v1\n", "carlos app-policy v1\n", "carlos-interactive-grant/1\n",
		"carlos demo moved v1\n", "carlos demo claim work v1\n", "carlos demo-build v1\n",
		"carlos-demo-retirement-v1\x00",
	}
	for _, ours := range []string{passDomain, listDomain} {
		for _, o := range append(others, passDomain, listDomain) {
			if o != ours && (strings.HasPrefix(o, ours) || strings.HasPrefix(ours, o)) {
				t.Errorf("%q and %q overlap", ours, o)
			}
		}
	}
}

// Every next Next returns, however escape-heavy, round-trips through the
// attempt token and the sealed box at their largest (a 253-byte host), and
// the token stays inside the attempt cookie's 4096-byte budget.
func TestSigninNextFitsTokenAndSeal(t *testing.T) {
	host := "notes.kqzvbmt."
	for len(host) < 253-4 {
		host += "abc."
	}
	host += strings.Repeat("z", 253-len(host))
	if !validHost(host) || len(host) != 253 {
		t.Fatalf("host %d %q", len(host), host)
	}
	p, err := NewPass(tAcct, tApp, host, tSub, tGID, testNow)
	if err != nil {
		t.Fatal(err)
	}
	pass, err := SignPass(testRoot, p)
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{1}, 32)
	a, _ := NewAttemptID()
	state, _ := NewState()
	sk, pk, _ := NewKeyPair()
	var ins []string
	for _, c := range []string{"&", "<", ">", `"`, "\\", "\u2028", "a"} {
		for _, n := range []int{100, 200, 340, 341, 342, 1023, 1024, 2046, 4000} {
			ins = append(ins, "/?"+strings.Repeat(c, n), "/"+strings.Repeat(c, n), "/p?x="+strings.Repeat(c, n)+"#"+strings.Repeat(c, n))
		}
	}
	for _, in := range ins {
		nx := Next(in)
		if Next(nx) != nx {
			t.Fatalf("Next not idempotent on %.40q", in)
		}
		if jsonLen(nx) > MaxNext {
			t.Fatalf("Next(%.40q) encodes to %d", in, jsonLen(nx))
		}
		tok, err := SignAttempt(key, Attempt{A: a, Host: host, Next: nx, Exp: testNow.Add(AttemptLifetime).Unix()})
		if err != nil {
			t.Fatalf("SignAttempt(%.40q): %v", nx, err)
		}
		if n := len("__Host-carlos_signin_attempt=") + len(tok); n > 4096 {
			t.Fatalf("attempt cookie %d bytes", n)
		}
		if got, err := OpenAttempt(key, tok, testNow); err != nil || got.Next != nx {
			t.Fatalf("OpenAttempt(%.40q): %v", nx, err)
		}
		s, err := Seal(pk, a, state, host, pass, nx)
		if err != nil {
			t.Fatalf("Seal(%.40q): %v", nx, err)
		}
		if gp, gn, err := Open(sk, s, a, state, host); err != nil || gp != pass || gn != nx {
			t.Fatalf("Open(%.40q): %v", nx, err)
		}
	}
	// The fallbacks: query dropped first, then "/".
	amp := func(n int) string { return strings.Repeat("&", n) }
	for in, want := range map[string]string{
		"/p?" + amp(340):                       "/p?" + amp(340), // 3 + 2040 encoded
		"/p?" + amp(341):                       "/p",
		"/?" + amp(341):                        "/?" + amp(341), // 2 + 2046
		"/?" + amp(342):                        "/",
		"/" + strings.Repeat("<", 341):         "/" + strings.Repeat("<", 341),
		"/" + strings.Repeat("<", 342):         "/",
		"/" + strings.Repeat("a", 2047) + "?q": "/" + strings.Repeat("a", 2047),
	} {
		if got := Next(in); got != want {
			t.Errorf("Next(%.20q...) = %.20q..., want %.20q...", in, got, want)
		}
	}
	// A pass over its cap is not sealed.
	if _, err := Seal(pk, a, state, host, strings.Repeat("a", maxPassLen+1), "/"); err == nil {
		t.Error("Seal took an oversized pass")
	}
}

// breakLines returns s as a lenient base64 decoder still reads it: with a
// line break inside it and after it.
func breakLines(s string) []string {
	mid := len(s) / 2
	return []string{s[:mid] + "\n" + s[mid:], s[:mid] + "\r\n" + s[mid:], s + "\n", "\r" + s}
}

// TestSigninBase64OneSpelling: encoding/base64 skips CR and LF even in
// strict mode, so every reader in the package refuses a base64 text that is
// not the one encoding of its bytes, whoever signed or MACed that text.
func TestSigninBase64OneSpelling(t *testing.T) {
	url := base64.RawURLEncoding.EncodeToString
	key := bytes.Repeat([]byte{3}, 32)
	sk, pk, err := NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	a, _ := NewAttemptID()
	state, _ := NewState()
	for _, bad := range breakLines(pk) {
		if _, err := ParsePublicKey(bad); err == nil {
			t.Errorf("ParsePublicKey(%q) accepted", bad)
		}
		if _, err := MakeVoucher(key, a, tHost, bad, state); err == nil {
			t.Errorf("MakeVoucher made a voucher for pk %q", bad)
		}
		if VerifyVoucher(key, nil, a, tHost, bad, state, url(voucherMAC(key, a, tHost, bad, state))) {
			t.Errorf("a voucher over pk %q verified", bad)
		}
	}
	v, err := MakeVoucher(key, a, tHost, pk, state)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range breakLines(v) {
		if VerifyVoucher(key, nil, a, tHost, pk, state, bad) {
			t.Errorf("voucher %q verified", bad)
		}
	}

	// Each half of a pass and of an attempt token; the payload half under a
	// signature or MAC made over the broken text itself.
	pass, err := SignPass(testRoot, testPass(t))
	if err != nil {
		t.Fatal(err)
	}
	b, sig, _ := strings.Cut(pass, ".")
	if _, err := VerifyPass(rootPub(testRoot), pass, target(), testNow); err != nil {
		t.Fatal(err)
	}
	for _, bad := range breakLines(sig) {
		if _, err := VerifyPass(rootPub(testRoot), b+"."+bad, target(), testNow); err == nil {
			t.Errorf("a pass with signature %q verified", bad)
		}
	}
	for _, bad := range breakLines(b) {
		signed := bad + "." + url(ed25519.Sign(testRoot, []byte(passDomain+bad)))
		if _, err := VerifyPass(rootPub(testRoot), signed, target(), testNow); err == nil {
			t.Errorf("a pass with payload %q verified", bad)
		}
	}
	tok, err := SignAttempt(key, Attempt{A: a, Host: tHost, Next: "/", Exp: testNow.Unix() + 60})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenAttempt(key, tok, testNow); err != nil {
		t.Fatal(err)
	}
	b, mac, _ := strings.Cut(tok, ".")
	for _, bad := range breakLines(mac) {
		if _, err := OpenAttempt(key, b+"."+bad, testNow); err == nil {
			t.Errorf("an attempt with MAC %q verified", bad)
		}
	}
	for _, bad := range breakLines(b) {
		if _, err := OpenAttempt(key, bad+"."+url(attemptMAC(key, bad)), testNow); err == nil {
			t.Errorf("an attempt with payload %q verified", bad)
		}
	}

	// The list's two fields, as JSON strings holding the line break.
	wire, err := SignList(testRoot, testList())
	if err != nil {
		t.Fatal(err)
	}
	var w listWire
	if err := json.Unmarshal(wire, &w); err != nil {
		t.Fatal(err)
	}
	open := func(w listWire) error {
		raw, err := json.Marshal(w)
		if err != nil {
			t.Fatal(err)
		}
		_, err = OpenList(rootPub(testRoot), raw, tAcct)
		return err
	}
	if err := open(w); err != nil {
		t.Fatal(err)
	}
	for _, bad := range breakLines(w.Sig) {
		if open(listWire{Payload: w.Payload, Sig: bad}) == nil {
			t.Errorf("a list with signature %q opened", bad)
		}
	}
	for _, bad := range breakLines(w.Payload) {
		if open(listWire{Payload: bad, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(testRoot, []byte(listDomain+bad)))}) == nil {
			t.Errorf("a list with payload %q opened", bad)
		}
	}

	sealed, err := Seal(pk, a, state, tHost, pass, "/after")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range breakLines(sealed) {
		if _, _, err := Open(sk, bad, a, state, tHost); err == nil {
			t.Errorf("a sealed box %q opened", bad)
		}
	}
}

// voidsScan is admission's check as it was before Cutoffs: a walk over every
// entry of the list. TestSigninCutoffsMatchScan holds the index to it.
func voidsScan(l List, sub string, iat int64) bool {
	for _, e := range l.Entries {
		if e.At >= iat && (e.All || eq(e.Sub, sub)) {
			return true
		}
	}
	return false
}

// TestSigninCutoffsMatchScan: over random lists, the index voids exactly the
// passes the scan voids. The lists hold what OpenList refuses too (several
// entries for one subject, several account-wide ones, an account-wide one
// naming a subject, zero and negative stamps), and stamps and iats come from
// the same few values so that most checks sit on or next to a cutoff.
func TestSigninCutoffsMatchScan(t *testing.T) {
	seed := time.Now().UnixNano()
	rnd := rand.New(rand.NewSource(seed))
	subs := []string{""}
	for i := range 6 {
		subs = append(subs, strings.Repeat(string(rune('a'+i)), 64))
	}
	voided, let := 0, 0
	for range 5000 {
		l := List{V: 1, Account: tAcct, Revision: 1, SignedAt: testNow.Unix(), ValidUntil: testNow.Add(ListLifetime).Unix()}
		for range rnd.Intn(9) {
			e := Entry{Sub: subs[rnd.Intn(len(subs))], At: int64(rnd.Intn(12) - 3)}
			e.All = rnd.Intn(8) == 0
			l.Entries = append(l.Entries, e)
		}
		c := l.Cutoffs()
		for _, sub := range subs {
			for iat := int64(-4); iat <= 10; iat++ {
				want := voidsScan(l, sub, iat)
				if got := c.Voids(sub, iat); got != want {
					t.Fatalf("seed %d: Voids(%q, %d) = %v, the scan says %v, over %+v", seed, sub, iat, got, want, l.Entries)
				}
				if want {
					voided++
				} else {
					let++
				}
			}
		}
	}
	if voided < 1000 || let < 1000 {
		t.Fatalf("the lists were one-sided: %d voided, %d not", voided, let)
	}
}

// TestSigninCutoffsStandAlone: the index does not change when the list it
// was made from does.
func TestSigninCutoffsStandAlone(t *testing.T) {
	l := testList()
	c := l.Cutoffs()
	l.Entries[0].At, l.Entries[1].At = 1, 1
	if !c.Voids(tSub, 1_799_999_000) || !c.Voids(strings.Repeat("b", 64), 1_799_990_000) {
		t.Fatal("the index followed its list")
	}
}

// stdAlphabet re-encodes a base64url payload.signature wire in the
// standard alphabet, still unpadded.
func stdAlphabet(t *testing.T, wire string) string {
	t.Helper()
	a, b, ok := strings.Cut(wire, ".")
	if !ok {
		t.Fatalf("no dot in %q", wire)
	}
	return base64.RawStdEncoding.EncodeToString(mustB64URL(t, a)) + "." +
		base64.RawStdEncoding.EncodeToString(mustB64URL(t, b))
}

// tamperAt returns s with the character at i replaced by a different one.
// A fixed replacement is a no-op whenever s already has that character
// there, which a token with random content does 1 time in 64 (#2020).
func tamperAt(s string, i int) string {
	c := byte('A')
	if s[i] == c {
		c = 'B'
	}
	return s[:i] + string(c) + s[i+1:]
}
