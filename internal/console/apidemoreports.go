package console

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/svcrole"
)

const demoReportCookie = "__Host-carlos-demo-report"

var demoReportCopy = map[string]string{
	"title": "Report a demo", "host": "Demo address", "category": "Reason",
	"phishing": "Phishing", "harmful": "Harmful content", "other": "Other",
	"details": "Details", "hint": "Do not include passwords or personal information.",
	"submit": "Send report", "sent": "Your report was sent to the operator.",
	"refused": "We could not accept this report. Reload the form and try again.",
	"busy":    "Reports are temporarily limited. Try again later.",
}

func (s *Server) registerDemoReportOperatorRoutes() {
	s.cliRoute("GET /api/cli/system/demos/reports", svcrole.Set{}, s.handleAPIDemoReports)
	s.cliRoute("POST /api/cli/system/demos/reports/{id}/resolve", svcrole.Set{}, s.handleAPIDemoReportResolve)
}

func (s *Server) demoReportMAC(ctx context.Context, payload string) ([]byte, error) {
	var salt []byte
	if err := s.store.db.QueryRowContext(ctx, `SELECT ip_salt FROM demo_settings WHERE id=1`).Scan(&salt); err != nil {
		return nil, err
	}
	if len(salt) != 32 {
		return nil, ErrDemoReportRefused
	}
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte("demo-report-csrf\x00" + payload))
	return mac.Sum(nil), nil
}
func (s *Server) demoReportToken(ctx context.Context, now time.Time) (string, error) {
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	payload := fmt.Sprintf("%d.%s", now.Add(15*time.Minute).Unix(), base64.RawURLEncoding.EncodeToString(nonce[:]))
	mac, err := s.demoReportMAC(ctx, payload)
	if err != nil {
		return "", err
	}
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac), nil
}
func (s *Server) validDemoReportToken(r *http.Request, token string, now time.Time) bool {
	if len(token) > 128 {
		return false
	}
	cookies := r.CookiesNamed(demoReportCookie)
	if len(cookies) != 1 || subtle.ConstantTimeCompare([]byte(cookies[0].Value), []byte(token)) != 1 {
		return false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	expiry, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || expiry <= now.Unix() || expiry > now.Add(15*time.Minute).Unix() {
		return false
	}
	nonce, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil || len(nonce) != 32 {
		return false
	}
	got, err := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := s.demoReportMAC(r.Context(), parts[0]+"."+parts[1])
	return err == nil && hmac.Equal(got, want)
}
func (s *Server) demoReportOrigin() bool {
	u, err := url.Parse(s.cfg.Origin)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Opaque == "" && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && !strings.ContainsAny(s.cfg.Origin, "\\\r\n\t ")
}
func (s *Server) renderDemoReport(w http.ResponseWriter, status int, host, token, message string) {
	// Allow only the embedded console stylesheet under the report's CSP.
	var css strings.Builder
	if err := templates.ExecuteTemplate(&css, "fiesta_day", nil); err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	styleHash := sha256.Sum256([]byte(css.String()))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'sha256-"+base64.StdEncoding.EncodeToString(styleHash[:])+"'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	_ = s.writeTemplate(w, status, "demo_report", struct {
		Copy                 map[string]string
		Host, Token, Message string
		Style                template.CSS
	}{demoReportCopy, host, token, message, template.CSS(css.String())})
}
func (s *Server) demoReportError(w http.ResponseWriter, err error) {
	status, key := 400, "refused"
	if errors.Is(err, ErrDemoReportLimit) {
		status, key = 429, "busy"
	} else if !errors.Is(err, ErrDemoReportRefused) {
		status, key = 503, "busy"
	}
	s.renderDemoReport(w, status, "", "", demoReportCopy[key])
}
func (s *Server) handleDemoReport(w http.ResponseWriter, r *http.Request) {
	if s.cfg.HostClaim || !s.cfg.Demo.BoxMode() || !s.demoReportOrigin() {
		s.demoReportError(w, ErrDemoReportRefused)
		return
	}
	now := time.Now()
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 1 || len(q["host"]) != 1 {
			s.demoReportError(w, ErrDemoReportRefused)
			return
		}
		host := q.Get("host")
		if _, err = s.store.reportHost(r.Context(), host, now); err != nil {
			s.demoReportError(w, err)
			return
		}
		token, err := s.demoReportToken(r.Context(), now)
		if err != nil {
			s.demoReportError(w, err)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: demoReportCookie, Value: token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 900, Expires: now.Add(15 * time.Minute)})
		s.renderDemoReport(w, 200, host, token, "")
		return
	}
	// Failed forms consume the same durable budget as accepted reports.
	hash, err := s.store.spendDemoReport(r.Context(), s.clientIPWithProof(r, s.demoReportForwardedByEdge), now)
	if err != nil {
		s.demoReportError(w, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	defer r.Body.Close()
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != s.cfg.Origin || r.URL.RawQuery != "" || r.URL.ForceQuery || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ParseForm() != nil {
		s.demoReportError(w, ErrDemoReportRefused)
		return
	}
	if len(r.PostForm) != 4 {
		s.demoReportError(w, ErrDemoReportRefused)
		return
	}
	for _, key := range []string{"host", "category", "details", "csrf"} {
		if len(r.PostForm[key]) != 1 {
			s.demoReportError(w, ErrDemoReportRefused)
			return
		}
	}
	if !s.validDemoReportToken(r, r.PostForm.Get("csrf"), now) {
		s.demoReportError(w, ErrDemoReportRefused)
		return
	}
	_, err = s.store.addDemoReportSpent(r.Context(), r.PostForm.Get("host"), r.PostForm.Get("category"), r.PostForm.Get("details"), hash, now)
	if err != nil {
		s.demoReportError(w, err)
		return
	}
	s.renderDemoReport(w, 200, "", "", demoReportCopy["sent"])
}
func (s *Store) reportHost(ctx context.Context, host string, now time.Time) (string, error) {
	if s.claimGated() {
		return "", ErrDemoReportRefused
	}
	return reportHostID(ctx, s.db, host, now)
}
func (s *Server) handleAPIDemoReports(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.demoOperator(w, r); !ok {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	limit := 50
	if err != nil {
		jsonError(w, 400, demoReportCopy["refused"])
		return
	}
	for key, values := range q {
		if (key != "after" && key != "limit") || len(values) != 1 {
			jsonError(w, 400, demoReportCopy["refused"])
			return
		}
	}
	if values, ok := q["limit"]; ok {
		limit, err = strconv.Atoi(values[0])
		if err != nil {
			jsonError(w, 400, demoReportCopy["refused"])
			return
		}
	}
	reports, next, err := s.store.ListDemoReports(r.Context(), q.Get("after"), limit)
	if err != nil {
		status := 503
		if errors.Is(err, ErrDemoReportRefused) {
			status = 400
		}
		jsonError(w, status, demoReportCopy["refused"])
		return
	}
	writeJSON(w, 200, struct {
		Reports []DemoReport `json:"reports"`
		Next    string       `json:"next,omitempty"`
	}{reports, next})
}
func (s *Server) handleAPIDemoReportResolve(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.demoOperator(w, r)
	if !ok {
		return
	}
	if err := s.store.ResolveDemoReport(r.Context(), r.PathValue("id"), actor, time.Now()); err != nil {
		if errors.Is(err, ErrDemoReportRefused) {
			http.NotFound(w, r)
		} else {
			jsonError(w, 503, demoReportCopy["busy"])
		}
		return
	}
	writeJSON(w, 200, map[string]string{"state": "resolved"})
}

// Reports share login's cached key loader, but always require a signed chain.
func (s *Server) demoReportForwardedByEdge(r *http.Request, xff string) bool {
	proof := r.Header.Get(edgeproof.Header)
	if proof == "" {
		return false
	}
	current, next := s.edgeProofKeys(r.Context())
	return edgeproof.Verify(current, next, r.Host, xff, proof, time.Now())
}
