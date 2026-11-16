package console

import "net/http"

const indexAccounts = "accounts"

func (s *Server) handleAccountsIndex(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	accounts, err := s.store.AccountsFor(addr)
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not open your account. Please try again.")
		return
	}
	for i := range accounts {
		accounts[i].Seg = preferredSeg(accounts, &accounts[i])
	}
	p := page{
		Title: "Accounts", Address: addr, CSRF: csrfToken(raw),
		Accounts: accounts, IndexOf: indexAccounts,
	}
	p.Flash, p.FlashErr = s.takeFlash(w, r)
	s.render(w, http.StatusOK, "nav_index", p)
}
