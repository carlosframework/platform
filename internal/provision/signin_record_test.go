package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"golang.org/x/crypto/bcrypt"
)

const signinTestGID = "0123456789abcdef0123456789abcdef"

func signinTestHash(t *testing.T) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte("nobody keeps this"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

// signinTestRecord is the v1 shape (§4): one static record at
// <app>.<sqid>.<apps-domain>, gated, carrying signin.
func signinTestRecord(t *testing.T) Record {
	t.Helper()
	return Record{
		Schema: 1, Host: "shop.bab.apps.example.com", Slug: "shop", App: "shop", Account: "bab",
		Region: "ie", Channel: "stable", CreatedAt: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC),
		Kind: "static", Gate: signinTestHash(t),
		SignIn: &SignInGate{Console: "https://console.example.com", Gen: 1, GID: signinTestGID},
	}
}

// seedRaw stores rec's bytes directly, as a record already in the bucket:
// WriteRecord never creates a record carrying signin.
func seedRaw(t *testing.T, s release.Store, rec Record, extra map[string]any) ([]byte, string) {
	t.Helper()
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(extra) > 0 {
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatal(err)
		}
		for k, v := range extra {
			m[k] = v
		}
		if body, err = json.Marshal(m); err != nil {
			t.Fatal(err)
		}
	}
	key := RecordKey(rec.Account, rec.App, rec.Host)
	if _, err := s.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
	raw, etag, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return raw, etag
}

func marshalRec(t *testing.T, rec Record) []byte {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSigninValidShape(t *testing.T) {
	rec := signinTestRecord(t)
	if err := validSignInShape(rec); err != nil {
		t.Fatalf("v1 shape: validSignInShape = %v", err)
	}
	if err := ValidateShape(rec); err != nil {
		t.Fatalf("v1 shape: ValidateShape = %v", err)
	}
	if got, want := rec.SignInColumn(), "https://console.example.com "+signinTestGID; got != want {
		t.Errorf("SignInColumn = %q, want %q", got, want)
	}
	if got := (Record{}).SignInColumn(); got != "" {
		t.Errorf("SignInColumn without signin = %q, want empty", got)
	}
	refused := []struct {
		name string
		mut  func(*Record)
	}{
		{"no gate", func(r *Record) { r.Gate = "" }},
		{"gen 0", func(r *Record) { r.SignIn.Gen = 0 }},
		{"negative gen", func(r *Record) { r.SignIn.Gen = -1 }},
		{"short gid", func(r *Record) { r.SignIn.GID = signinTestGID[:31] }},
		{"upper-case gid", func(r *Record) { r.SignIn.GID = strings.ToUpper(signinTestGID) }},
		{"non-hex gid", func(r *Record) { r.SignIn.GID = "z" + signinTestGID[1:] }},
		{"http console", func(r *Record) { r.SignIn.Console = "http://console.example.com" }},
		{"console with a path", func(r *Record) { r.SignIn.Console = "https://console.example.com/x" }},
		{"console with a slash", func(r *Record) { r.SignIn.Console = "https://console.example.com/" }},
		{"console with a port", func(r *Record) { r.SignIn.Console = "https://console.example.com:8443" }},
		{"console with a query", func(r *Record) { r.SignIn.Console = "https://console.example.com?a=b" }},
		{"console with a fragment", func(r *Record) { r.SignIn.Console = "https://console.example.com#a" }},
		{"console with userinfo", func(r *Record) { r.SignIn.Console = "https://u@console.example.com" }},
		{"console with no host", func(r *Record) { r.SignIn.Console = "https://" }},
		{"console with a space", func(r *Record) { r.SignIn.Console = "https://console example.com" }},
		{"host not under app.account", func(r *Record) { r.Host = "shop.other.apps.example.com" }},
		{"host is app.account only", func(r *Record) { r.Host = "shop.bab" }},
		{"addr", func(r *Record) { r.Kind = ""; r.Addr = "127.0.0.1:8080" }},
		{"addrs", func(r *Record) { r.Kind = ""; r.Addrs = []string{"127.0.0.1:8080"} }},
		{"fleet region", func(r *Record) { r.Region = "fleet/f1" }},
		{"fleet box", func(r *Record) { r.FleetBox = "box-1" }},
		{"role replica", func(r *Record) { r.Kind = ""; r.Role = "replica" }},
		{"replicas", func(r *Record) { r.Replicas = []string{"uk"} }},
		{"replica assignment", func(r *Record) { r.ReplicaAssignment = &replicas.Assignment{Desired: 1} }},
		{"ha", func(r *Record) { r.HA = true }},
	}
	for _, c := range refused {
		r := signinTestRecord(t)
		c.mut(&r)
		if err := validSignInShape(r); err == nil {
			t.Errorf("%s: validSignInShape = nil, want a refusal", c.name)
		}
		if err := ValidateShape(r); err == nil {
			t.Errorf("%s: ValidateShape = nil, want a refusal", c.name)
		}
	}
}

func TestSigninWriteRecordShapeBreakersRefused(t *testing.T) {
	ctx := context.Background()
	converge := WithSigninConverge(ctx)
	breakers := []struct {
		name         string
		mut          func(*Record)
		convergePass bool
	}{
		{"addr", func(r *Record) { r.Kind = ""; r.Addr = "127.0.0.1:8080" }, false},
		{"fleet region", func(r *Record) { r.Region = "fleet/f1" }, false},
		{"fleet box", func(r *Record) { r.FleetBox = "box-1" }, false},
		{"replica assignment", func(r *Record) { r.ReplicaAssignment = &replicas.Assignment{Desired: 1} }, false},
		{"ha", func(r *Record) { r.HA = true }, false},
		{"changed host", func(r *Record) { r.Host = "shop.bab.apps.example.org" }, false},
		{"changed gate", func(r *Record) { r.Gate = signinTestHash(t) }, true},
		{"changed signin", func(r *Record) {
			r.SignIn = &SignInGate{Console: r.SignIn.Console, Gen: 2, GID: "fedcba9876543210fedcba9876543210"}
		}, true},
		{"dropped signin", func(r *Record) { r.SignIn = nil }, true},
		{"dropped signin and gate", func(r *Record) { r.SignIn = nil; r.Gate = "" }, true},
	}
	for _, c := range breakers {
		for _, conv := range []bool{false, true} {
			s := dirStore(t)
			rec := signinTestRecord(t)
			before, etag := seedRaw(t, s, rec, nil)
			next := rec
			sg := *rec.SignIn
			next.SignIn = &sg
			c.mut(&next)
			wctx := ctx
			if conv {
				wctx = converge
			}
			key := RecordKey(rec.Account, rec.App, rec.Host)
			_, _, err := WriteRecord(wctx, s, key, before, marshalRec(t, next), etag)
			if conv && c.convergePass {
				if err != nil {
					t.Errorf("%s with the converge context: err = %v, want nil", c.name, err)
				}
				continue
			}
			if !errors.Is(err, ErrSigninProtected) {
				t.Errorf("%s (converge %v): err = %v, want ErrSigninProtected", c.name, conv, err)
			}
			if now, _, _ := s.Get(ctx, key); !bytes.Equal(now, before) {
				t.Errorf("%s (converge %v): the stored record moved", c.name, conv)
			}
		}
	}
	// A tombstone of a record carrying signin: the converge never retires.
	for _, conv := range []bool{false, true} {
		s := dirStore(t)
		rec := signinTestRecord(t)
		before, etag := seedRaw(t, s, rec, nil)
		tomb, err := TombstoneBody(before)
		if err != nil {
			t.Fatal(err)
		}
		wctx := WithRecordSequence(ctx)
		if conv {
			wctx = WithSigninConverge(wctx)
		}
		if _, _, err := WriteRecord(wctx, s, RecordKey(rec.Account, rec.App, rec.Host), before, tomb, etag); !errors.Is(err, ErrSigninProtected) {
			t.Errorf("tombstone (converge %v): err = %v, want ErrSigninProtected", conv, err)
		}
	}
	// A write that keeps the shape and moves nothing the rule guards passes
	// without the converge.
	s := dirStore(t)
	rec := signinTestRecord(t)
	before, etag := seedRaw(t, s, rec, nil)
	next := rec
	next.AssetGen = "0123456789abcdef"
	if _, _, err := WriteRecord(ctx, s, RecordKey(rec.Account, rec.App, rec.Host), before, marshalRec(t, next), etag); err != nil {
		t.Errorf("shape-keeping write: err = %v, want nil", err)
	}
	// A key spelled another way could reach the record past the rule.
	s = dirStore(t)
	before, etag = seedRaw(t, s, rec, nil)
	alias := bytes.Replace(before, []byte(`"signin":`), []byte(`"SignIn":`), 1)
	if _, _, err := WriteRecord(ctx, s, RecordKey(rec.Account, rec.App, rec.Host), before, alias, etag); err == nil {
		t.Error("signin spelled SignIn: err = nil, want a refusal")
	}
}

func TestSigninWriteRecordCreateRefused(t *testing.T) {
	ctx := context.Background()
	rec := signinTestRecord(t)
	key := RecordKey(rec.Account, rec.App, rec.Host)
	for _, wctx := range []context.Context{ctx, WithSigninConverge(ctx), WithRecordSequence(WithSigninConverge(ctx))} {
		s := dirStore(t)
		if _, _, err := WriteRecord(wctx, s, key, []byte(`{}`), marshalRec(t, rec), ""); !errors.Is(err, ErrSigninProtected) {
			t.Errorf("create carrying signin: err = %v, want ErrSigninProtected", err)
		}
		if err := CreateRecord(wctx, s, rec); !errors.Is(err, ErrSigninProtected) {
			t.Errorf("CreateRecord carrying signin: err = %v, want ErrSigninProtected", err)
		}
		if _, _, err := s.Get(ctx, key); err == nil {
			t.Error("a record was created")
		}
	}
	// A new life over a tombstone is a create too: the converge never lands
	// a sign-in record where none lives.
	s := dirStore(t)
	plain := rec
	plain.SignIn = nil
	before, etag := seedRaw(t, s, plain, nil)
	tomb, err := TombstoneBody(before)
	if err != nil {
		t.Fatal(err)
	}
	if etag, _, err = WriteRecord(ctx, s, key, before, tomb, etag); err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteRecord(WithSigninConverge(ctx), s, key, tomb, marshalRec(t, rec), etag); !errors.Is(err, ErrSigninProtected) {
		t.Errorf("signin record over a tombstone: err = %v, want ErrSigninProtected", err)
	}
	// The converge's on write to a live gated record passes; without the
	// context it is refused.
	s = dirStore(t)
	before, etag = seedRaw(t, s, plain, nil)
	if _, _, err := WriteRecord(ctx, s, key, before, marshalRec(t, rec), etag); !errors.Is(err, ErrSigninProtected) {
		t.Errorf("adding signin without the converge: err = %v, want ErrSigninProtected", err)
	}
	if _, _, err := WriteRecord(WithSigninConverge(ctx), s, key, before, marshalRec(t, rec), etag); err != nil {
		t.Errorf("adding signin with the converge: err = %v, want nil", err)
	}
	// Adding a signin that fails the shape is refused even by the converge.
	s = dirStore(t)
	before, etag = seedRaw(t, s, plain, nil)
	bad := rec
	bad.SignIn = &SignInGate{Console: "http://console.example.com", Gen: 1, GID: signinTestGID}
	if _, _, err := WriteRecord(WithSigninConverge(ctx), s, key, before, marshalRec(t, bad), etag); !errors.Is(err, ErrSigninProtected) {
		t.Errorf("converge adding a bad shape: err = %v, want ErrSigninProtected", err)
	}
}

func readEvidence(t *testing.T, s release.Store, key string) (int64, uint64, []byte) {
	t.Helper()
	raw, _, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	var r Record
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r.GateSince, r.GateIndexGen, raw
}

// nestingStore is a store wrapper that, like a claim boundary, calls
// WriteRecord again with the context and bytes it was handed.
type nestingStore struct{ release.Store }

func (n nestingStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	before, _, err := n.Store.Get(ctx, key)
	if err != nil {
		before = []byte(`{}`)
	}
	tag, _, err := WriteRecord(ctx, n.Store, key, before, body, etag)
	return tag, err
}

func TestSigninGateEvidence(t *testing.T) {
	ctx := context.Background()
	gated := signinTestRecord(t)
	gated.SignIn = nil
	key := RecordKey(gated.Account, gated.App, gated.Host)
	const since, gen = int64(1_800_000_000), uint64(1_800_000_000_123_456_789)
	withEvidence := map[string]any{"gate_since": since, "gate_index_gen": gen}

	t.Run("carried when the gate is unchanged; a writer's values ignored", func(t *testing.T) {
		s := dirStore(t)
		before, etag := seedRaw(t, s, gated, withEvidence)
		next := gated
		next.AssetGen = "0123456789abcdef"
		next.GateSince, next.GateIndexGen = 5, 6
		if _, _, err := WriteRecord(ctx, s, key, before, marshalRec(t, next), etag); err != nil {
			t.Fatal(err)
		}
		if gs, gg, raw := readEvidence(t, s, key); gs != since || gg != gen {
			t.Errorf("evidence = (%d, %d), want (%d, %d): %s", gs, gg, since, gen, raw)
		}
		// A typed writer that dropped them (as one decoded without the
		// fields would) still keeps them.
		before, etag2, _ := s.Get(ctx, key)
		next.GateSince, next.GateIndexGen = 0, 0
		next.AssetGen = "fedcba9876543210"
		if _, _, err := WriteRecord(ctx, s, key, before, marshalRec(t, next), etag2); err != nil {
			t.Fatal(err)
		}
		if gs, gg, _ := readEvidence(t, s, key); gs != since || gg != gen {
			t.Errorf("after a write without them: evidence = (%d, %d), want (%d, %d)", gs, gg, since, gen)
		}
	})
	t.Run("zeroed when the gate changes", func(t *testing.T) {
		for _, newGate := range []string{signinTestHash(t), ""} {
			s := dirStore(t)
			before, etag := seedRaw(t, s, gated, withEvidence)
			next := gated
			next.Gate = newGate
			next.GateSince, next.GateIndexGen = since, gen
			if _, _, err := WriteRecord(ctx, s, key, before, marshalRec(t, next), etag); err != nil {
				t.Fatal(err)
			}
			if gs, gg, raw := readEvidence(t, s, key); gs != 0 || gg != 0 || bytes.Contains(raw, []byte("gate_since")) || bytes.Contains(raw, []byte("gate_index_gen")) {
				t.Errorf("gate %q: evidence = (%d, %d), want absent: %s", newGate, gs, gg, raw)
			}
		}
	})
	t.Run("zeroed on a create", func(t *testing.T) {
		s := dirStore(t)
		next := gated
		next.GateSince, next.GateIndexGen = since, gen
		if err := CreateRecord(ctx, s, next); err != nil {
			t.Fatal(err)
		}
		if gs, gg, raw := readEvidence(t, s, key); gs != 0 || gg != 0 {
			t.Errorf("create: evidence = (%d, %d), want 0: %s", gs, gg, raw)
		}
	})
	t.Run("zeroed by the converge's gate change", func(t *testing.T) {
		s := dirStore(t)
		before, etag := seedRaw(t, s, gated, withEvidence)
		next := signinTestRecord(t)
		if _, _, err := WriteRecord(WithSigninConverge(ctx), s, key, before, marshalRec(t, next), etag); err != nil {
			t.Fatal(err)
		}
		if gs, gg, _ := readEvidence(t, s, key); gs != 0 || gg != 0 {
			t.Errorf("converge: evidence = (%d, %d), want 0", gs, gg)
		}
	})
	t.Run("reset", func(t *testing.T) {
		s := dirStore(t)
		before, etag := seedRaw(t, s, gated, withEvidence)
		if _, _, err := WriteRecord(WithGateReset(ctx), s, key, before, before, etag); err != nil {
			t.Fatal(err)
		}
		if gs, gg, raw := readEvidence(t, s, key); gs != 0 || gg != 0 {
			t.Errorf("reset: evidence = (%d, %d), want 0: %s", gs, gg, raw)
		}
	})
	t.Run("stamp follows a reset only", func(t *testing.T) {
		s := dirStore(t)
		before, etag := seedRaw(t, s, gated, nil)
		if _, _, err := WriteRecord(WithGateSince(ctx, since, gen), s, key, before, before, etag); err != nil {
			t.Fatal(err)
		}
		gs, gg, raw := readEvidence(t, s, key)
		if gs != since || gg != gen {
			t.Fatalf("stamp: evidence = (%d, %d), want (%d, %d)", gs, gg, since, gen)
		}
		// The generation is above 2^53; it round-trips exactly.
		if !bytes.Contains(raw, []byte(`"gate_index_gen":1800000000123456789`)) {
			t.Errorf("stamp bytes: %s", raw)
		}
		_, etag2, _ := s.Get(ctx, key)
		if _, _, err := WriteRecord(WithGateSince(ctx, since+1, gen+1), s, key, raw, raw, etag2); !errors.Is(err, ErrGateEvidence) {
			t.Errorf("stamp over a stamp: err = %v, want ErrGateEvidence", err)
		}
	})
	t.Run("reset and stamp need the same non-empty gate", func(t *testing.T) {
		open := gated
		open.Gate = ""
		for name, c := range map[string]struct {
			rec  Record
			next func(Record) Record
		}{
			"open record":  {open, func(r Record) Record { return r }},
			"gate changes": {gated, func(r Record) Record { r.Gate = signinTestHash(t); return r }},
			"gate cleared": {gated, func(r Record) Record { r.Gate = ""; return r }},
		} {
			for _, wctx := range []context.Context{WithGateReset(ctx), WithGateSince(ctx, since, gen)} {
				s := dirStore(t)
				before, etag := seedRaw(t, s, c.rec, nil)
				if _, _, err := WriteRecord(wctx, s, key, before, marshalRec(t, c.next(c.rec)), etag); !errors.Is(err, ErrGateEvidence) {
					t.Errorf("%s: err = %v, want ErrGateEvidence", name, err)
				}
			}
		}
		s := dirStore(t)
		if _, _, err := WriteRecord(WithGateSince(ctx, since, gen), s, key, []byte(`{}`), marshalRec(t, gated), ""); !errors.Is(err, ErrGateEvidence) {
			t.Errorf("stamp on a create: err = %v, want ErrGateEvidence", err)
		}
		s = dirStore(t)
		before, etag := seedRaw(t, s, gated, nil)
		if _, _, err := WriteRecord(WithGateSince(ctx, 0, gen), s, key, before, before, etag); !errors.Is(err, ErrGateEvidence) {
			t.Errorf("stamp of zero time: err = %v, want ErrGateEvidence", err)
		}
		if _, _, err := WriteRecord(WithGateSince(ctx, since, 0), s, key, before, before, etag); !errors.Is(err, ErrGateEvidence) {
			t.Errorf("stamp of generation zero: err = %v, want ErrGateEvidence", err)
		}
		if _, _, err := WriteRecord(WithGateSince(WithGateReset(ctx), since, gen), s, key, before, before, etag); !errors.Is(err, ErrGateEvidence) {
			t.Errorf("reset and stamp in one write: err = %v, want ErrGateEvidence", err)
		}
	})
	t.Run("legacy bytes kept when nothing moves", func(t *testing.T) {
		s := dirStore(t)
		before, etag := seedRaw(t, s, gated, nil)
		next := gated
		next.AssetGen = "0123456789abcdef"
		body := marshalRec(t, next)
		if _, _, err := WriteRecord(ctx, s, key, before, body, etag); err != nil {
			t.Fatal(err)
		}
		if _, _, raw := readEvidence(t, s, key); !bytes.Equal(raw, body) {
			t.Errorf("stored bytes differ from the body handed in:\n got %s\nwant %s", raw, body)
		}
	})
	t.Run("a nested call sees the prepared bytes", func(t *testing.T) {
		s := dirStore(t)
		before, etag := seedRaw(t, s, gated, nil)
		if _, _, err := WriteRecord(WithRecordSequence(WithGateSince(ctx, since, gen)), nestingStore{s}, key, before, before, etag); err != nil {
			t.Fatalf("nested stamp: %v", err)
		}
		if gs, gg, _ := readEvidence(t, s, key); gs != since || gg != gen {
			t.Errorf("nested stamp: evidence = (%d, %d)", gs, gg)
		}
		raw, etag2, _ := s.Get(ctx, key)
		next := gated
		next.AssetGen = "0123456789abcdef"
		var cur Record
		_ = json.Unmarshal(raw, &cur)
		next.RecordSeq = cur.RecordSeq
		if _, _, err := WriteRecord(ctx, nestingStore{s}, key, raw, marshalRec(t, next), etag2); err != nil {
			t.Fatalf("nested carry: %v", err)
		}
		if gs, gg, _ := readEvidence(t, s, key); gs != since || gg != gen {
			t.Errorf("nested carry: evidence = (%d, %d)", gs, gg)
		}
	})
	t.Run("old record parses unchanged", func(t *testing.T) {
		var r Record
		if err := json.Unmarshal(marshalRec(t, gated), &r); err != nil {
			t.Fatal(err)
		}
		if r.SignIn != nil || r.GateSince != 0 || r.GateIndexGen != 0 {
			t.Errorf("legacy record grew sign-in fields: %+v", r)
		}
		for _, k := range []string{`"signin"`, `"gate_since"`, `"gate_index_gen"`} {
			if bytes.Contains(marshalRec(t, gated), []byte(k)) {
				t.Errorf("legacy record marshals %s", k)
			}
		}
	})
}

func TestSigninRuleThroughNarrowSetter(t *testing.T) {
	ctx := context.Background()
	s := dirStore(t)
	rec := signinTestRecord(t)
	seedRaw(t, s, rec, map[string]any{"gate_since": 1_800_000_000, "gate_index_gen": 99})
	key := RecordKey(rec.Account, rec.App, rec.Host)
	if err := SetRecordRegion(ctx, s, rec.Account, rec.App, rec.Host, "fleet/f1"); !errors.Is(err, ErrSigninProtected) {
		t.Errorf("SetRecordRegion to a fleet: err = %v, want ErrSigninProtected", err)
	}
	if err := SetRecordAssetGen(ctx, s, rec.Account, rec.App, rec.Host, "0123456789abcdef"); err != nil {
		t.Fatalf("SetRecordAssetGen: %v", err)
	}
	raw, _, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var got Record
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.SignInColumn() != rec.SignInColumn() || got.Gate != rec.Gate || got.GateSince != 1_800_000_000 || got.GateIndexGen != 99 || got.Region != "ie" {
		t.Errorf("after the setter: %s", raw)
	}
}

// ParseSignInColumn reads back exactly what SignInColumn writes, and nothing
// else: the edge's one reader of the column (spec §5.2).
func TestSigninParseColumn(t *testing.T) {
	const gid = "0123456789abcdef0123456789abcdef"
	rec := Record{SignIn: &SignInGate{Console: "https://console.example.com", Gen: 1, GID: gid}}
	if c, g, ok := ParseSignInColumn(rec.SignInColumn()); !ok || c != "https://console.example.com" || g != gid {
		t.Fatalf("round trip = %q %q %v", c, g, ok)
	}
	for _, col := range []string{"", "https://console.example.com", "https://console.example.com  " + gid,
		"http://console.example.com " + gid, "https://console.example.com:8443 " + gid, "https://console.example.com/x " + gid,
		"https://console.example.com " + strings.ToUpper(gid), "https://console.example.com " + gid + " x",
		"https://Console.example.com " + gid, " https://console.example.com " + gid} {
		if _, _, ok := ParseSignInColumn(col); ok {
			t.Errorf("ParseSignInColumn(%q) accepted", col)
		}
	}
}

// TestSigninRecordCarries: signin counts under any spelling and any value,
// and a body that is not one JSON object is an error, never "no gate": null
// decodes into a map without one.
func TestSigninRecordCarries(t *testing.T) {
	for _, c := range []struct {
		body          string
		carries, fail bool
	}{
		{`{}`, false, false},
		{`{"host":"a","gate":"h"}`, false, false},
		{`{"signin":{"gen":1}}`, true, false},
		{`{"SignIn":null}`, true, false},
		{`null`, false, true},
		{" null\n", false, true},
		{``, false, true},
		{`[]`, false, true},
		{`"signin"`, false, true},
		{`7`, false, true},
		{`true`, false, true},
		{`{"host":"a"`, false, true},
		{`{"host":"a"}{}`, false, true},
	} {
		if carries, err := RecordCarriesSignin([]byte(c.body)); carries != c.carries || (err != nil) != c.fail {
			t.Errorf("%q = %v, %v; want %v, an error %v", c.body, carries, err, c.carries, c.fail)
		}
	}
}
