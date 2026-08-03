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
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/release"
)

// ledgerWriteAllowed is the write budget every ledger WRITE door passes, in
// the same shape and with the same key as promote/rollback/new-account: the
// principal a write budget belongs to is the PERSON, not the terminal they
// happen to be typing on. The two GET doors below are unlimited, matching
// their read-only siblings (channels, apps).
func (s *Server) ledgerWriteAllowed(w http.ResponseWriter, addr string) bool {
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return false
	}
	return true
}

// ledgerStoreError answers a failure that is NOT the caller's fault. Two
// things matter here. First, contention is retry-worthy and a broken bucket
// is not, so they must not share a status: a 503 tells a CLI to try again,
// a 500 tells it to stop. Second, the store's own error text — bucket names,
// key paths, AWS request ids — never reaches the client; it goes to the log,
// where the operator who can act on it will see it.
func (s *Server) ledgerStoreError(w http.ResponseWriter, what string, err error) {
	log.Printf("console: %s: %v", what, err)
	if errors.Is(err, ledger.ErrBusy) || errors.Is(err, release.ErrCASConflict) {
		jsonError(w, http.StatusServiceUnavailable,
			"the ledger is busy right now — try again in a moment")
		return
	}
	jsonError(w, http.StatusInternalServerError, "could not reach the ledger store")
}

func (s *Server) handleAPILedgerAppend(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.ledgerWriteAllowed(w, addr) {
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
	// The cap, checked HERE so an over-cap payload is the caller's 413 and
	// not swept into ledger.Append's generic error return below. A body
	// under MaxBytesReader's allowance can still carry an over-cap payload:
	// the reader bounds the request, this bounds the entry.
	if len(in.Payload) > ledger.MaxPayload {
		jsonError(w, http.StatusRequestEntityTooLarge, "payload exceeds the 64 KiB cap")
		return
	}
	a, err := ledger.Append(r.Context(), s.cfg.Releases, acct.Sqid, app, name, addr,
		in.Payload, time.Now)
	if err != nil {
		// Every caller-caused failure has been answered above — an invalid
		// name, a payload over the cap, a body that isn't JSON. What's left
		// is contention or a broken store, neither of which is the caller's
		// fault and neither of which they should read raw.
		s.ledgerStoreError(w, fmt.Sprintf("ledger append %s/%s/%s", acct.Sqid, app, name), err)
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
		s.ledgerStoreError(w, fmt.Sprintf("ledger head %s/%s/%s", acct.Sqid, app, name), err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

// handleAPILedgerBlob takes raw bytes. It is rate-limited on the write
// budget and hard-bounded at 4 MiB by MaxBytesReader, and deliberately does
// NOT take ship's semaphore: a blob is 64× smaller than a ship's cap, so a
// bounded 4 MiB read is not the unbounded-buffer hazard shipSem exists for,
// and sharing that two-slot semaphore would let blob traffic starve the
// deploy path.
func (s *Server) handleAPILedgerBlob(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.ledgerWriteAllowed(w, addr) {
		return
	}
	name := r.PathValue("ledger")
	if !ledger.ValidName(name) {
		jsonError(w, http.StatusBadRequest, "invalid ledger name")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, ledger.MaxBlob))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			jsonError(w, http.StatusRequestEntityTooLarge, "blob exceeds the 4 MiB cap")
			return
		}
		jsonError(w, http.StatusBadRequest, "could not read the request body")
		return
	}
	sha, err := ledger.PutBlob(r.Context(), s.cfg.Releases, acct.Sqid, app, name, body)
	if err != nil {
		s.ledgerStoreError(w, fmt.Sprintf("ledger blob %s/%s/%s", acct.Sqid, app, name), err)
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
		s.ledgerStoreError(w, fmt.Sprintf("ledger manifest %s/%s", acct.Sqid, app), err)
		return
	}
	// The ledger names are the immediate child directories of the app's
	// prefix — one delimiter-aware listing, whose cost is the number of
	// chains rather than the total length of their histories. A flat List
	// here would walk every entry and every blob ever written under this
	// app just to learn a handful of names. Blobs live INSIDE a chain's
	// directory, so the children are exactly the chain names; ledgers.json
	// is a file at this level, and ListDirs never returns files.
	prefix := "ledgers/" + acct.Sqid + "/" + app + "/"
	dirs, err := s.cfg.Releases.ListDirs(r.Context(), prefix)
	if err != nil {
		s.ledgerStoreError(w, fmt.Sprintf("ledger list %s/%s", acct.Sqid, app), err)
		return
	}
	var names []string
	for _, d := range dirs {
		n := strings.TrimSuffix(strings.TrimPrefix(d, prefix), "/")
		if n == "" {
			continue
		}
		names = append(names, n)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"manifest": manifest, "ledgers": names})
}

func (s *Server) handleAPILedgerPublish(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.ledgerWriteAllowed(w, addr) {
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
		s.ledgerStoreError(w, fmt.Sprintf("ledger publish %s/%s", acct.Sqid, app), err)
		return
	}
	// Flipping an app's ledgers public is exactly the kind of act the audit
	// trail exists for, and the ONLY one on this API that changes what the
	// world can see — the same trail promote, rollback and ship write to.
	s.audit(acct, app, addr, "ledger-publish",
		"set ledgers public="+strconv.FormatBool(in.Public)+
			" ["+strings.Join(in.Ledgers, " ")+"] (cli)")
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte("{}"))
}
