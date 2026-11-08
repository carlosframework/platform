package console

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
)

// Source download is a GET with an app-scoped audit write. Exercise its
// real success and its foreign-exclusive refusal, like the DB download.
func claimSourceDownloadFixture(browser bool) claimFixture {
	return claimFixture{door: &claimDoor{
		apps: claimRefs("bab/titogo"),
		setup: func(t *testing.T, cx *claimCase) {
			id, err := cx.st.ClaimAppID(OpsAccountID, "titogo")
			if err != nil {
				t.Fatal(err)
			}
			life, err := cx.st.AppLife(OpsAccountID, "titogo")
			if err != nil {
				t.Fatal(err)
			}
			op, err := demobuild.NewJobID()
			if err != nil {
				t.Fatal(err)
			}
			src := demoJobSource()
			raw, err := json.Marshal(claimedSource{Schema: 1, Operation: op, Lifetime: life.Lifetime, Job: op, SHA256: src.SHA256, Bytes: int64(len(src.Archive)), Version: "v0.0.0-demo.1", ClaimedAt: time.Now().UTC()})
			if err != nil {
				t.Fatal(err)
			}
			scope := []claimSQLScope{{AccountID: OpsAccountID, App: "titogo", AppID: id, Mode: claimModeEffect}}
			err = cx.st.withClaimSQL(gateCtx(t), scope, allowAllClaimSQL, func(v *Store) error {
				_, err := v.db.Exec(`UPDATE apps SET claimed_source=? WHERE account_id=? AND app=?`, string(raw), OpsAccountID, "titogo")
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = cx.rel.Put(t.Context(), claimedSourceKey("bab", "titogo", op), src.Archive, ""); err != nil {
				t.Fatal(err)
			}
		},
		do: func(t *testing.T, cx *claimCase) int {
			if browser {
				return cx.pageReply(t, "/a/bab/apps/titogo/source").Status
			}
			return cx.api(t, http.MethodGet, "/api/cli/apps/bab/titogo/source", "")
		},
		check: func(t *testing.T, cx *claimCase, open bool) string {
			n := cx.sqlCount(t, `SELECT COUNT(*) FROM audit WHERE account_id=? AND app=? AND action='app-source-download'`, OpsAccountID, "titogo")
			if open && n != 1 {
				return "source download did not write exactly one audit row"
			}
			if !open && n != 0 {
				return "source download audited under a foreign exclusive operation"
			}
			return ""
		},
	}}
}
