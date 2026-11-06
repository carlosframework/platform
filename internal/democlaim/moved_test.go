package democlaim

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestDemoMovedWire(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, 32))
	row := Moved{DemoID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "shop.demos.example.com", TargetHost: "shop.bab.apps.example.com", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	wire, err := SignMoved(key, []Moved{row})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := VerifyMoved(key.Public().(ed25519.PublicKey), wire)
	if err != nil || len(rows) != 1 || rows[0] != row {
		t.Fatalf("roundtrip %v %v", rows, err)
	}
	wire[len(wire)/2] ^= 1
	if _, err = VerifyMoved(key.Public().(ed25519.PublicKey), wire); err == nil {
		t.Fatal("forged notice accepted")
	}
	for _, host := range []string{"https://shop.example.com", "shop.example.com:443", "shop.example.com/path", "shop.example.com\" onclick=\"x", "SHOP.example.com"} {
		bad := row
		bad.TargetHost = host
		if _, err := SignMoved(key, []Moved{bad}); err == nil {
			t.Fatalf("accepted %q", host)
		}
	}
	if _, err := SignMoved(key, []Moved{row, row}); err == nil {
		t.Fatal("duplicate host accepted")
	}
	if _, err := SignMoved(key, make([]Moved, MaxMovedEntries+1)); err == nil {
		t.Fatal("overflow accepted")
	}
}

func TestDemoMovedMonotonic(t *testing.T) {
	r := Moved{DemoID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "shop.demos.example.com", TargetHost: "shop.bab.apps.example.com", ExpiresAt: 100}
	if MovedMonotonic([]Moved{r}, nil, 99) {
		t.Fatal("live notice dropped")
	}
	if !MovedMonotonic([]Moved{r}, nil, 100) {
		t.Fatal("expired notice retained")
	}
	changed := r
	changed.ExpiresAt++
	if MovedMonotonic([]Moved{r}, []Moved{changed}, 100) {
		t.Fatal("expiry extended")
	}
	for _, domains := range [][2]string{{"example.com", "apps.example.com"}, {"demos.example.com", "example.com"}, {"", "apps.example.com"}} {
		if MovedDomains(r, domains[0], domains[1]) {
			t.Fatal("accepted nonexact labels")
		}
	}
}

func TestDemoMovedLargeSnapshot(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, 32))
	var rows []Moved
	for i := range 3000 {
		var id [16]byte
		binary.BigEndian.PutUint64(id[:8], uint64(i))
		rows = append(rows, Moved{DemoID: base64.RawURLEncoding.EncodeToString(id[:]), Host: fmt.Sprintf("shop-%d.demos.example.com", i), TargetHost: fmt.Sprintf("shop-%d.bab.apps.example.com", i), ExpiresAt: 100})
	}
	wire, err := SignMoved(key, rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) <= 64*1024 || len(wire) > MaxMovedWire {
		t.Fatal("wrong fixture size", len(wire))
	}
	got, err := VerifyMoved(key.Public().(ed25519.PublicKey), wire)
	if err != nil || len(got) != len(rows) {
		t.Fatal("large snapshot rejected", err)
	}
	if _, err = VerifyMoved(key.Public().(ed25519.PublicKey), make([]byte, MaxMovedWire+1)); err == nil {
		t.Fatal("wire overflow")
	}
	var env signedWork
	if err = json.Unmarshal(wire, &env); err != nil {
		t.Fatal(err)
	}
	env.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(workDomain+env.Payload)))
	wire, _ = json.Marshal(env)
	if _, err = VerifyMoved(key.Public().(ed25519.PublicKey), wire); err == nil {
		t.Fatal("wrong signing context")
	}
}
