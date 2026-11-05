package console

import (
	"database/sql"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/svcrole"
)

func (s *Server) registerDemoOperatorRoutes() {
	if s.cfg.HostClaim {
		return
	}
	s.registerDemoReportOperatorRoutes()
	s.cliRoute("GET /api/cli/system/demos", svcrole.Set{}, s.handleAPIDemosStatus)
	s.cliRoute("PUT /api/cli/system/demos/serving", svcrole.Set{}, s.handleAPIDemosServing)
	s.cliRoute("POST /api/cli/system/demos/takedown", svcrole.Set{}, s.handleAPIDemosTakedown)
	s.cliRoute("GET /api/cli/system/demos/takedown", svcrole.Set{}, s.handleAPIDemosTakedownStatus)
}
func (s *Server) demoOperator(w http.ResponseWriter, r *http.Request) (string, bool) {
	actor, _, ok := s.apiSystemRoller(w, r)
	if !ok {
		return "", false
	}
	if s.cfg.HostClaim || !s.cfg.Demo.BoxMode() {
		http.NotFound(w, r)
		return "", false
	}
	return actor, true
}
func (s *Server) handleAPIDemosStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.demoOperator(w, r); !ok {
		return
	}
	s.writeDemoOperatorStatus(w, r, "")
}
func (s *Server) handleAPIDemosServing(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.demoOperator(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeDemoOperator(r, &in) || in.Enabled == nil {
		http.NotFound(w, r)
		return
	}
	if err := s.setDemoServing(r.Context(), *in.Enabled, actor, time.Now()); err != nil {
		jsonError(w, 503, demoCopy["DEMO-BUILD"])
		return
	}
	s.auditSystem(actor, "demo-serving", map[bool]string{true: "on", false: "off"}[*in.Enabled])
	s.writeDemoOperatorStatus(w, r, "")
}
func decodeDemoOperator(r *http.Request, v any) bool {
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	return err == nil && len(raw) <= 4096 && demobuild.DecodeMessage(raw, v) == nil
}
func (s *Server) handleAPIDemosTakedown(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.demoOperator(w, r)
	if !ok {
		return
	}
	var in struct {
		Host string `json:"host"`
	}
	if !decodeDemoOperator(r, &in) || !demoExactHost(in.Host) {
		http.NotFound(w, r)
		return
	}
	d, err := scanDemo(s.store.db.QueryRowContext(r.Context(), `SELECT `+demoCols+` FROM demo_apps WHERE host=?`, in.Host))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			jsonError(w, 503, demoCopy["DEMO-BUILD"])
		} else if !s.writeDemoTombstone(w, r, in.Host) {
			http.NotFound(w, r)
		}
		return
	}
	unlock := s.lockApp(d.AccountSqid, d.App)
	current, err := s.store.demoByID(r.Context(), d.ID)
	if err != nil || current.AccountID != d.AccountID || current.AccountSqid != d.AccountSqid || current.App != d.App || current.Host != in.Host {
		unlock()
		http.NotFound(w, r)
		return
	}
	if s.cfg.Releases == nil {
		unlock()
		jsonError(w, 503, demoCopy["DEMO-BUILD"])
		return
	}
	err = s.retireDemoLocked(r.Context(), current, time.Now(), "operator")
	// Only a committed identity fence permits an accepted response. External
	// cleanup failures stay pending and are retried by the existing expiry loop.
	fenced, readErr := s.store.demoByID(r.Context(), d.ID)
	unlock()
	if readErr != nil || (fenced.State != "retiring" && fenced.State != "retired") {
		jsonError(w, 503, demoCopy["DEMO-BUILD"])
		return
	}
	if err != nil {
		log.Printf("console: demo cleanup pending host=%s reason=operator: %v", d.Host, err)
	}
	s.auditSystem(actor, "demo-takedown", d.Host+" reason=operator")
	s.writeDemoOperatorStatus(w, r, d.Host)
}
func (s *Server) handleAPIDemosTakedownStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.demoOperator(w, r); !ok {
		return
	}
	host := r.URL.Query().Get("host")
	if !demoExactHost(host) {
		http.NotFound(w, r)
		return
	}
	s.writeDemoOperatorStatus(w, r, host)
}
func (s *Server) writeDemoOperatorStatus(w http.ResponseWriter, r *http.Request, host string) {
	out, err := s.demoOperatorView(r.Context(), time.Now())
	if err != nil {
		jsonError(w, 503, demoCopy["DEMO-BUILD"])
		return
	}
	status := http.StatusOK
	if host != "" {
		for _, d := range out.Demos {
			if d.Host == host {
				if !d.ServingConfirmed || d.Cleanup == "pending" {
					status = http.StatusAccepted
				}
				demoOperatorJSON(w, status, d)
				return
			}
		}
		if !s.writeDemoTombstone(w, r, host) {
			http.NotFound(w, r)
		}
		return
	}
	if !out.ServingConfirmed {
		status = http.StatusAccepted
	}
	demoOperatorJSON(w, status, out)
}

func demoOperatorPath(path string) bool {
	if path == "/api/cli/system/demos/reports" || (strings.HasPrefix(path, "/api/cli/system/demos/reports/") && strings.HasSuffix(path, "/resolve")) {
		return true
	}
	switch path {
	case "/api/cli/system/demos", "/api/cli/system/demos/serving", "/api/cli/system/demos/takedown":
		return true
	}
	return false
}

func (s *Server) writeDemoTombstone(w http.ResponseWriter, r *http.Request, host string) bool {
	var n int
	err := s.store.db.QueryRowContext(r.Context(), `SELECT 1 FROM demo_host_tombstones WHERE host=?`, host).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		jsonError(w, 503, demoCopy["DEMO-BUILD"])
		return true
	}
	demoOperatorJSON(w, 200, demoOperatorDemo{Host: host, State: "retired", ServingConfirmed: true, Cleanup: "complete"})
	return true
}
