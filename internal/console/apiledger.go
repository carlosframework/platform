// The CLI's ledger API: the ONLY write path to ledgers/ from outside a
// box. Contributor machines hold no bucket credentials — the console
// performs the CAS append server-side and stamps the writer from the
// authenticated identity. Member-level, same gate as promote: publishing
// an app's ledger is ordinary member work.
//
// Every route here begins with apiAccountApp, so an unknown account and one
// the caller doesn't belong to are the same 404 on the WRITE doors too, and
// none of them consult the manifest's public flag — opt-in gates serving,
// not writing (spec §2.3).
//
// `publish` and `head` are effectively reserved ledger names: they are
// literal path segments in this API's URL space, and Go 1.22's mux prefers a
// literal segment over a {ledger} wildcard. ValidName allows both, so a
// ledger so named can still be written and read at its own sub-routes, but
// nothing in this API should ever grow a route where the two would collide.
// Acceptable: they are our own API's words.
//
// Spec: docs/superpowers/specs/2026-08-03-open-ledgers-design.md §2.3.
package console

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
)

func (s *Server) handleAPILedgerAppend(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	name := r.PathValue("ledger")
	if !ledger.ValidName(name) {
		jsonError(w, http.StatusBadRequest, "invalid ledger name")
		return
	}
	// Only the payload is read off the wire: there is no field on this
	// shape by which a caller could name a writer other than themselves.
	var in struct {
		Payload json.RawMessage `json:"payload"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, ledger.MaxPayload+8<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			jsonError(w, http.StatusRequestEntityTooLarge, "payload exceeds the 64 KiB cap")
			return
		}
		jsonError(w, http.StatusBadRequest, "malformed body — want {\"payload\": ...}")
		return
	}
	if len(in.Payload) == 0 {
		jsonError(w, http.StatusBadRequest, "missing payload")
		return
	}
	a, err := ledger.Append(r.Context(), s.cfg.Releases, acct.Sqid, app, name, addr,
		in.Payload, time.Now)
	if err != nil {
		log.Printf("console: ledger append %s/%s/%s: %v", acct.Sqid, app, name, err)
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(a)
}

func (s *Server) handleAPILedgerHead(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	name := r.PathValue("ledger")
	if !ledger.ValidName(name) {
		jsonError(w, http.StatusBadRequest, "invalid ledger name")
		return
	}
	b, _, err := s.cfg.Releases.Get(r.Context(), ledger.HeadKey(acct.Sqid, app, name))
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "could not read ledger head")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

func (s *Server) handleAPILedgerBlob(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	name := r.PathValue("ledger")
	if !ledger.ValidName(name) {
		jsonError(w, http.StatusBadRequest, "invalid ledger name")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, ledger.MaxBlob))
	if err != nil {
		jsonError(w, http.StatusRequestEntityTooLarge, "blob exceeds the 4 MiB cap")
		return
	}
	sha, err := ledger.PutBlob(r.Context(), s.cfg.Releases, acct.Sqid, app, name, body)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"sha256": sha})
}

func (s *Server) handleAPILedgerList(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	m, err := ledger.ReadManifest(r.Context(), s.cfg.Releases, acct.Sqid, app)
	var manifest *ledger.Manifest
	switch {
	case err == nil:
		manifest = &m
	case errors.Is(err, os.ErrNotExist):
		// no manifest yet — null in the response
	default:
		jsonError(w, http.StatusInternalServerError, "could not read ledger manifest")
		return
	}
	// Distinct ledger names, derived from the HEAD keys under this app.
	keys, err := s.cfg.Releases.List(r.Context(), "ledgers/"+acct.Sqid+"/"+app+"/")
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "could not list ledgers")
		return
	}
	var names []string
	for _, k := range keys {
		if !strings.HasSuffix(k, "/HEAD.json") {
			continue
		}
		rest := strings.TrimPrefix(k, "ledgers/"+acct.Sqid+"/"+app+"/")
		names = append(names, strings.TrimSuffix(rest, "/HEAD.json"))
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"manifest": manifest, "ledgers": names})
}

func (s *Server) handleAPILedgerPublish(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	var in ledger.Manifest
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		jsonError(w, http.StatusBadRequest, "malformed manifest")
		return
	}
	for _, n := range in.Ledgers {
		if !ledger.ValidName(n) {
			jsonError(w, http.StatusBadRequest, "invalid ledger name "+n)
			return
		}
	}
	if err := ledger.WriteManifest(r.Context(), s.cfg.Releases, acct.Sqid, app, in); err != nil {
		log.Printf("console: ledger publish %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError, "could not write manifest")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte("{}"))
}
