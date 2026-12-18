package console

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"

	"github.com/carlosframework/platform/internal/release"
)

func (s *Server) managedOperator(w http.ResponseWriter, r *http.Request) bool {
	p, ok := principalFrom(r.Context())
	if !ok || p.Kind != PrincipalUser || !s.systemOperator(p.Address) {
		http.NotFound(w, r)
		return false
	}
	return true
}

type managedSettingsView struct {
	*managedConfig
	AccountNames map[string]string `json:"account_names,omitempty"`
}

func (s *Server) managedSettingsView(w http.ResponseWriter, r *http.Request, c *managedConfig, writing bool) (managedSettingsView, bool) {
	view := managedSettingsView{managedConfig: c, AccountNames: make(map[string]string)}
	for _, id := range c.AllowAccounts {
		account, err := s.store.AccountBySqidContext(r.Context(), id)
		if err != nil {
			jsonError(w, 503, "could not read the accounts in allow_accounts")
			return view, false
		}
		if account == nil {
			if writing {
				jsonError(w, 400, "no account has the ID "+id)
				return view, false
			}
			continue
		}
		view.AccountNames[id] = account.Name
	}
	return view, true
}

// COPY: operator errors in this file await controller copy review.
func (s *Server) handleAPISystemManagedGet(w http.ResponseWriter, r *http.Request) {
	if !s.managedOperator(w, r) {
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, 503, "managed fleet settings store is unavailable")
		return
	}
	b, etag, err := s.cfg.Releases.Get(r.Context(), managedConfigKey)
	var c managedConfig
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	} else if err == nil {
		c, err = decodeManagedConfig(b)
	}
	if err != nil {
		jsonError(w, 503, "could not read managed fleet settings")
		return
	}
	view, ok := s.managedSettingsView(w, r, &c, false)
	if !ok {
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(view)
}
func (s *Server) handleAPISystemManagedSet(w http.ResponseWriter, r *http.Request) {
	if !s.managedOperator(w, r) {
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		jsonError(w, 400, "managed fleet settings are too large or unreadable")
		return
	}
	c, err := decodeManagedSettings(b, true)
	if err != nil {
		jsonError(w, 400, err.Error())
		return
	}
	view, ok := s.managedSettingsView(w, r, &c, true)
	if !ok {
		return
	}
	st := &s.managed
	st.mu.Lock()
	defer st.mu.Unlock()
	var gen uint64
	var usable bool
	if st.watch != nil {
		gen, usable = st.watch.Gen(managedConfigKey)
	}
	if c.Enabled && !usable {
		jsonError(w, 503, "managed fleets need a usable change index before enabling")
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, 503, "managed fleet settings store is unavailable")
		return
	}
	b, _ = json.Marshal(c)
	etag, err := s.cfg.Releases.Put(r.Context(), managedConfigKey, b, r.Header.Get("If-Match"))
	if errors.Is(err, release.ErrCASConflict) {
		jsonError(w, 409, "managed fleet settings changed. run carlos system managed-fleets show and check them before trying again")
		return
	}
	if err != nil {
		jsonError(w, 503, "could not save managed fleet settings")
		return
	}
	// Read after the successful write even if its best-effort generation bump
	// failed. Holding the lock prevents a prior read from replacing this value.
	if gen < st.snapshot.Generation {
		gen = st.snapshot.Generation
	}
	if err = s.readManagedConfigLocked(r.Context(), gen); err != nil {
		jsonError(w, 503, "managed fleet settings were saved but could not be reloaded")
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(view)
}
