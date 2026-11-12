package dbreads

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// identity is the identity of the fixture's record as it stands.
func (fx *fixture) identity() Identity {
	fx.t.Helper()
	rec := fx.record()
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		fx.t.Fatal(err)
	}
	return Identity{Account: fxAccount, App: fxApp, Host: fxHost, Region: "uk", Incarnation: inc}
}

// CaptureIdentity reads the record fresh and refuses anything the platform
// keeps no database copy for, or that is not where it was asked for. The
// fleet row asks in the record's own region, so only the fleet guard can
// refuse it.
func TestCaptureIdentityRefusals(t *testing.T) {
	t.Parallel()
	const badHost = "bad_host.example.com"
	if provision.ValidHostShape(badHost) {
		t.Fatalf("%s has a valid shape; the bad-shape row tests nothing", badHost)
	}
	no := false
	type ask struct{ region, account, app, host string }
	asked := ask{"uk", fxAccount, fxApp, fxHost}
	for name, c := range map[string]struct {
		change func(fx *fixture)
		ask    ask
		want   string
	}{
		"unchanged":         {func(*fixture) {}, asked, ""},
		"missing":           {func(*fixture) {}, ask{"uk", fxAccount, fxApp, "other.example.com"}, CodeRecordChanged},
		"retired":           {func(fx *fixture) { r := fx.record(); r.Retired = true; fx.putRecord(r) }, asked, CodeRecordChanged},
		"another region":    {func(fx *fixture) { r := fx.record(); r.Region = "ie"; fx.putRecord(r) }, asked, CodeRecordChanged},
		"asked another":     {func(*fixture) {}, ask{"ie", fxAccount, fxApp, fxHost}, CodeRecordChanged},
		"pooled":            {func(fx *fixture) { r := fx.record(); r.Pool = "shared"; fx.putRecord(r) }, asked, CodeRecordChanged},
		"placed on a fleet": {func(fx *fixture) { r := fx.record(); r.Region = "fleet/acme"; fx.putRecord(r) }, ask{"fleet/acme", fxAccount, fxApp, fxHost}, CodeRecordChanged},
		"does not sleep":    {func(fx *fixture) { r := fx.record(); r.Hibernate = &no; fx.putRecord(r) }, asked, CodeRecordChanged},
		"not an instance":   {func(fx *fixture) { r := fx.record(); r.Kind = "static"; fx.putRecord(r) }, asked, CodeRecordChanged},
		"own address":       {func(fx *fixture) { r := fx.record(); r.Addr = "10.0.0.1:8080"; fx.putRecord(r) }, asked, CodeRecordChanged},
		"bad shape": {func(fx *fixture) {
			r := fx.record()
			r.Host = badHost
			body, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fx.store.Put(context.Background(), provision.RecordKey(fxAccount, fxApp, badHost), body, ""); err != nil {
				t.Fatal(err)
			}
		}, ask{"uk", fxAccount, fxApp, badHost}, CodeRecordChanged},
		"moving": {func(fx *fixture) {
			r := fx.record()
			r.Move = &provision.MoveState{ID: "mv_x", To: "ie", State: "requested"}
			fx.putRecord(r)
		}, asked, CodeMoving},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t, 0)
			wantID := fx.identity()
			c.change(fx)
			id, rec, code, err := CaptureIdentity(context.Background(), fx.store, c.ask.region, c.ask.account, c.ask.app, c.ask.host)
			if err != nil || code != c.want {
				t.Fatalf("CaptureIdentity = %q, %v; want %q", code, err, c.want)
			}
			switch code {
			case CodeRecordChanged:
				if id != (Identity{}) {
					t.Fatalf("a refused capture named %+v", id)
				}
			default:
				if id != wantID {
					t.Fatalf("identity %+v, want %+v", id, wantID)
				}
				if rec.Host != fxHost || rec.Account != fxAccount {
					t.Fatalf("record %s/%s, want the fixture's", rec.Account, rec.Host)
				}
			}
		})
	}
}

// ConfirmIdentity refuses an instance recreated under the same name, in the
// same account or in another one: a new CreatedAt is a new incarnation.
func TestConfirmIdentityDetectsRecreate(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(fx *fixture)
		want   string
	}{
		"unchanged": {func(*fixture) {}, ""},
		"recreated in the account": {func(fx *fixture) {
			r := fx.record()
			r.CreatedAt = r.CreatedAt.Add(time.Hour)
			fx.putRecord(r)
		}, CodeRecordChanged},
		"recreated in another account": {func(fx *fixture) {
			created := fx.record().CreatedAt
			fx.store.Delete(context.Background(), provision.RecordKey(fxAccount, fxApp, fxHost))
			fx.putRecordUnder("bac", provision.Record{Region: "uk", CreatedAt: created.Add(time.Hour)})
		}, CodeRecordChanged},
		"recreated in another account, same moment": {func(fx *fixture) {
			created := fx.record().CreatedAt
			fx.store.Delete(context.Background(), provision.RecordKey(fxAccount, fxApp, fxHost))
			fx.putRecordUnder("bac", provision.Record{Region: "uk", CreatedAt: created})
		}, CodeRecordChanged},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t, 0)
			want := fx.identity()
			c.change(fx)
			_, code, err := ConfirmIdentity(context.Background(), fx.store, want)
			if err != nil || code != c.want {
				t.Fatalf("ConfirmIdentity = %q, %v; want %q", code, err, c.want)
			}
		})
	}
	// An identity naming the other account is refused against the
	// original, even though the host and the moment agree.
	t.Run("another account's identity", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, 0)
		rec := fx.record()
		inc, err := provision.Incarnation("bac", fxApp, fxHost, rec.CreatedAt)
		if err != nil {
			t.Fatal(err)
		}
		want := Identity{Account: "bac", App: fxApp, Host: fxHost, Region: "uk", Incarnation: inc}
		fx.putRecordUnder("bac", provision.Record{Region: "uk", CreatedAt: rec.CreatedAt.Add(time.Hour)})
		if _, code, err := ConfirmIdentity(context.Background(), fx.store, want); err != nil || code != CodeRecordChanged {
			t.Fatalf("ConfirmIdentity = %q, %v; want %q", code, err, CodeRecordChanged)
		}
	})
}

// ConfirmIdentity answers moving for the same instance mid-move, and
// record-changed for a recreated one that is also moving: a changed record
// outranks a move, as the agent's check always had it.
func TestConfirmIdentityDetectsMove(t *testing.T) {
	t.Parallel()
	move := &provision.MoveState{ID: "mv_x", To: "ie", State: "requested"}
	for name, c := range map[string]struct {
		change func(fx *fixture)
		want   string
	}{
		"moving": {func(fx *fixture) { r := fx.record(); r.Move = move; fx.putRecord(r) }, CodeMoving},
		"recreated and moving": {func(fx *fixture) {
			r := fx.record()
			r.Move, r.CreatedAt = move, r.CreatedAt.Add(time.Hour)
			fx.putRecord(r)
		}, CodeRecordChanged},
		"moved": {func(fx *fixture) { r := fx.record(); r.Region = "ie"; fx.putRecord(r) }, CodeRecordChanged},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t, 0)
			want := fx.identity()
			c.change(fx)
			rec, code, err := ConfirmIdentity(context.Background(), fx.store, want)
			if err != nil || code != c.want {
				t.Fatalf("ConfirmIdentity = %q, %v; want %q", code, err, c.want)
			}
			if c.want == CodeMoving && rec.Move == nil {
				t.Fatal("a moving answer without the record's move")
			}
		})
	}
}
