package console

import (
	"context"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// What support can rely on for an instance whose start is refused for want
// of a saved copy (#1969): deleting it and creating another. The new one is
// a record that never moved, so its box lets it start empty
// (TestNewInstanceBootsFresh). The old address is free again only while the
// console's hostname history is not active: once active, a hostname that
// was ever an instance's is never created again, and the new instance needs
// another address.
func TestDeleteAndCreateAgainAfterARefusedStart(t *testing.T) {
	for _, mode := range []string{provision.HostsModeIncomplete, provision.HostsModeActive} {
		t.Run(mode, func(t *testing.T) {
			fx, token, _ := fleetBoxWorld(t, "code-recreate-"+mode, "pi-1", "pi-2")
			forceHostsState(t, fx.srv, provision.HostsState{Mode: mode, Examined: []string{"fleet:pi"}})
			const old, other = "a.example.com", "a2.example.com"
			created := createShopAt(t, fx, token, old)
			if code, _, raw := rawAccept(t, http.MethodPost, drainURL(fx, created.FleetBox), token, `{}`); code != http.StatusOK {
				t.Fatalf("drain = %d %s", code, raw)
			}
			if r := shopRec(t, fx, old); !r.FleetBoxMoved {
				t.Fatalf("record %+v; want moved, the state a refused start needs", r)
			}

			u := instancesURL(fx, fx.sqid, "shop")
			if code, _, raw := rawReq(t, http.MethodDelete, u+"/"+old, token, ""); code != http.StatusOK {
				t.Fatalf("delete = %d %s", code, raw)
			}
			if _, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", old); err == nil {
				t.Fatal("the record is still there")
			}

			code, _, raw := rawReq(t, http.MethodPost, u, token, `{"host":"`+old+`"}`)
			if mode == provision.HostsModeActive {
				if code != http.StatusConflict || errorOf(t, raw) != msgHostUsed(old) {
					t.Fatalf("create again at the old address = %d %s; want 409 %q", code, raw, msgHostUsed(old))
				}
			} else if code != http.StatusCreated && code != http.StatusOK {
				t.Fatalf("create again at the old address = %d %s", code, raw)
			} else {
				startsEmpty(t, shopRec(t, fx, old))
			}
			startsEmpty(t, createShopAt(t, fx, token, other))
		})
	}
}

// startsEmpty fails unless rec is tied to a box and has never moved: the
// record a box may start with an empty database.
func startsEmpty(t *testing.T, rec *provision.Record) {
	t.Helper()
	if rec.FleetBox == "" || rec.FleetBoxAt == "" || rec.FleetBoxMoved {
		t.Fatalf("record %+v; want tied and never moved", rec)
	}
}
