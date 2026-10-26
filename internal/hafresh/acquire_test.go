package hafresh

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDecideAcquireTable(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	self := Self{Ref: "a", IID: "i-a"}
	exp := now.Add(-time.Minute)
	other, mine := OwnerFor(Self{"b", "i-b"}, 9, true), OwnerFor(self, 9, true)
	yes := Proofs{SameBoxEmpty: func() (bool, error) { return true, nil }}
	no := Proofs{SameBoxEmpty: func() (bool, error) { return false, nil }}
	broken := Proofs{SameBoxEmpty: func() (bool, error) { return true, errors.New("cgroup unreadable") }}
	for i, c := range []struct {
		v    View
		p    Proofs
		want Action
	}{
		{View{Absent: true}, Proofs{}, ActCreate},
		{View{Lock: Lock{ExpiresAt: exp, Owner: "ip-10-0-0-1:77"}}, Proofs{}, ActRefuse},
		{View{Lock: Lock{Owner: "released/v1;ref=b;iid=i-b", Release: &Marker{Box: "b"}}}, Proofs{}, ActTake},
		{View{Lock: Lock{ExpiresAt: now.Add(time.Minute), Owner: other}}, Proofs{}, ActHeld},
		{View{Lock: Lock{ExpiresAt: exp, Owner: other}}, yes, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, Proofs{}, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, yes, ActTake},
		// Beyond the plan's table: a proof that says "not empty", or that
		// fails, refuses; an unexpired lock of this very box is held; a
		// legacy box owner (no ;ha=1) is a leftover lock even when it is
		// this box's; a marker owner without its record is refused.
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, no, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, broken, ActRefuse},
		{View{Lock: Lock{ExpiresAt: now.Add(time.Minute), Owner: mine}}, yes, ActHeld},
		{View{Lock: Lock{ExpiresAt: exp, Owner: OwnerFor(self, 9, false)}}, yes, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: "released/v1;ref=b"}}, yes, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: other}}, Proofs{}, ActRefuse},
	} {
		if got := DecideAcquire(c.v, self, now, c.p).Action; got != c.want {
			t.Errorf("case %d: %v, want %v", i, got, c.want)
		}
	}
	// The reasons callers match on.
	for _, c := range []struct {
		v    View
		p    Proofs
		want string
	}{
		{View{Lock: Lock{ExpiresAt: exp, Owner: "ip-10-0-0-1:77"}}, Proofs{}, ReasonLeftoverLock},
		{View{Lock: Lock{ExpiresAt: exp, Owner: other}}, yes, ReasonOtherExpired},
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, Proofs{}, ReasonSameBoxUnsure},
		{View{Lock: Lock{ExpiresAt: now.Add(time.Minute), Owner: other}}, Proofs{}, other},
	} {
		if got := DecideAcquire(c.v, self, now, c.p).Reason; got != c.want {
			t.Errorf("reason %q, want %q", got, c.want)
		}
	}
	// A box whose instance id is still unknown never proves itself the
	// owner of an expired lock, even one with no iid either.
	noIID := OwnerFor(Self{Ref: "a"}, 9, true)
	if d := DecideAcquire(View{Lock: Lock{ExpiresAt: exp, Owner: noIID}}, Self{Ref: "a"}, now, yes); d.Action != ActRefuse {
		t.Fatalf("no iid: %+v", d)
	}
}

func TestMarkerBodyFormat(t *testing.T) {
	at := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	body, err := MarkerBody(7, Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: 12, FilesGen: "3:ab", At: at, Clean: true})
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["expires_at"] != "1970-01-01T00:00:00Z" || raw["owner"] != "released/v1;ref=a;iid=i-a" || raw["generation"] != float64(7) {
		t.Fatalf("marker %s", body)
	}
	rel, _ := raw["carlos_release"].(map[string]any)
	for k, want := range map[string]any{"v": float64(1), "box": "a", "iid": "i-a", "lifetime": "L1", "txid": float64(12), "files_gen": "3:ab", "at": "2026-10-26T12:00:00Z", "clean": true} {
		if rel[k] != want {
			t.Errorf("carlos_release.%s = %v, want %v", k, rel[k], want)
		}
	}
	v, err := DecodeLock(body, `"e"`)
	if err != nil || !v.HAOn() || v.Lock.Release == nil || v.Lock.Release.TXID != 12 || v.ETag != `"e"` {
		t.Fatalf("%+v %v", v, err)
	}
	if b, _ := MarkerBody(1, Marker{V: 1, Box: "a"}); !strings.Contains(string(b), `"owner":"released/v1;ref=a"`) {
		t.Fatalf("iid not left out: %s", b)
	}
	if _, err := MarkerBody(1, Marker{V: 1}); err == nil {
		t.Fatal("a marker with no box")
	}
}

func TestDecodeLockAndHAOn(t *testing.T) {
	if _, err := DecodeLock([]byte(`{"generation":1,"owner":"x"}`), ""); err == nil {
		t.Fatal("a lock with no expiry decoded")
	}
	if _, err := DecodeLock([]byte(`not json`), ""); err == nil {
		t.Fatal("garbage decoded")
	}
	for body, ha := range map[string]bool{
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"ip-10-0-0-1:77"}`:                       false,
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"box/v1;ref=a;iid=i-a;pid=7"}`:           false,
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"moved:abc"}`:                            false,
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"box/v1;ref=a;iid=i-a;pid=7;ha=1"}`:      true,
		`{"generation":1,"expires_at":"1970-01-01T00:00:00Z","owner":"released/v1;ref=a"}`:                    true,
		`{"generation":1,"expires_at":"1970-01-01T00:00:00Z","owner":"x","carlos_release":{"v":1,"box":"a"}}`: true,
	} {
		v, err := DecodeLock([]byte(body), "")
		if err != nil || v.HAOn() != ha {
			t.Errorf("%s: HAOn %v (err %v), want %v", body, v.HAOn(), err, ha)
		}
	}
	if (View{Absent: true}).HAOn() {
		t.Fatal("an absent lock is HA-format")
	}
}
