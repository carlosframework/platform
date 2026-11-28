package console

import (
	"net/http"
	"net/url"
	"testing"
)

func TestHunt_H4_M2_MemberCannotTrash(t *testing.T) {
	fx, member := huntInstanceFixture(t, "hunt-m2")
	browser := newBrowser(t)
	signUp(t, fx, browser, "hunt-m2-browser")
	status, _, _ := postForm(t, browser, fx.u("/apps/titogo/delete"), url.Values{"csrf": {sessionToken(t, fx, browser)}})
	if status != http.StatusNotFound {
		t.Fatalf("browser member control: %d; want 404", status)
	}
	status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/delete", member, "")
	has, err := fx.st.HasTrashedAppIn(OpsAccountID, "titogo")
	if err != nil {
		t.Fatal(err)
	}
	tomb := tombstone(t, fx, "titogo")
	if status != http.StatusForbidden && status != http.StatusNotFound || tomb != nil || has {
		t.Errorf("member trashed app: status=%d tombstone=%v trashed_row=%v; want refusal and unchanged app; response=%s", status, tomb != nil, has, out)
	}
}
