package console

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const demoClaimSelectionCookie = "carlos_demo_claim_selection"
const demoClaimSelectionTTL = 2 * time.Minute

type demoClaimSelection struct {
	ID      string `json:"id"`
	Account string `json:"account,omitempty"`
	Create  bool   `json:"create,omitempty"`
	Nonce   string `json:"nonce"`
	Expires int64  `json:"expires"`
}

// A receipt is only a one-use rendering hint, never claim authority. Keep one
// per session and prune expired entries on issuance; a restart loses the hint
// and leaves the ordinary confirmation form. No durable state changes on GET.
type demoClaimSelectionReceipts struct {
	mu      sync.Mutex
	entries map[string]demoClaimSelectionReceipt
}

type demoClaimSelectionReceipt struct {
	digest  string
	expires time.Time
}

func (s *Server) demoClaimSelectionMAC(session, payload string) []byte {
	mac := hmac.New(sha256.New, s.store.codeKey)
	mac.Write([]byte("demo-claim-selection:" + hashToken(session) + ":" + payload))
	return mac.Sum(nil)
}

func (s *Server) demoClaimSelectionValue(session string, form url.Values, now time.Time) string {
	id, err := randomToken()
	if err != nil || len(s.store.codeKey) == 0 {
		return ""
	}
	selection := demoClaimSelection{ID: id, Account: form.Get("accountId"), Create: form.Get("create") == "1", Nonce: form.Get("nonce"), Expires: now.Add(demoClaimSelectionTTL).Unix()}
	if session == "" || selection.Nonce == "" || selection.Create != (selection.Account == "") {
		return ""
	}
	payload, _ := json.Marshal(selection)
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + base64.RawURLEncoding.EncodeToString(s.demoClaimSelectionMAC(session, encoded))
}

func (s *Server) setDemoClaimSelection(w http.ResponseWriter, session string, form url.Values) {
	now := time.Now()
	value := s.demoClaimSelectionValue(session, form, now)
	if value == "" {
		return
	}
	receipts := &s.demoClaimSelections
	receipts.mu.Lock()
	if receipts.entries == nil {
		receipts.entries = make(map[string]demoClaimSelectionReceipt)
	}
	for key, entry := range receipts.entries {
		if !entry.expires.After(now) {
			delete(receipts.entries, key)
		}
	}
	receipts.entries[hashToken(session)] = demoClaimSelectionReceipt{digest: hashToken(value), expires: now.Add(demoClaimSelectionTTL)}
	receipts.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: demoClaimSelectionCookie, Value: value, Path: "/demo/claim", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: 120, Expires: now.Add(demoClaimSelectionTTL)})
}

func (s *Server) takeDemoClaimSelection(w http.ResponseWriter, r *http.Request, session, nonce string) (demoClaimSelection, bool) {
	c, err := r.Cookie(demoClaimSelectionCookie)
	if err != nil {
		return demoClaimSelection{}, false
	}
	http.SetCookie(w, &http.Cookie{Name: demoClaimSelectionCookie, Path: "/demo/claim", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: -1, Expires: time.Unix(1, 0)})
	payload, signature, ok := strings.Cut(c.Value, ".")
	mac, err := base64.RawURLEncoding.DecodeString(signature)
	if !ok || err != nil || session == "" || !hmac.Equal(mac, s.demoClaimSelectionMAC(session, payload)) {
		return demoClaimSelection{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	var selection demoClaimSelection
	if err != nil || json.Unmarshal(raw, &selection) != nil {
		return demoClaimSelection{}, false
	}
	now := time.Now().Unix()
	if selection.Expires <= now || selection.Expires > now+int64(demoClaimSelectionTTL.Seconds()) || selection.Nonce != nonce || selection.Create != (selection.Account == "") {
		return demoClaimSelection{}, false
	}
	receipts := &s.demoClaimSelections
	receipts.mu.Lock()
	defer receipts.mu.Unlock()
	key := hashToken(session)
	receipt, ok := receipts.entries[key]
	if !ok || receipt.digest != hashToken(c.Value) || !receipt.expires.After(time.Now()) {
		return demoClaimSelection{}, false
	}
	delete(receipts.entries, key)
	return selection, true
}
