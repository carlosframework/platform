package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Confirming an action from outside: the console asks each platform address
// of what was stopped, as a visitor would, and reads which page answers and
// which box gave it. A customer's own domain is never asked, since its DNS
// is theirs and could point the console anywhere.

const (
	confirmAtOnce  = 8
	confirmTimeout = 5 * time.Second
	confirmHostMax = 40
	// The edge's answer for a host its account's limits record turns off
	// (internal/edge/plandisabled.go).
	confirmAnswerHeader = "X-Carlos-Answer"
	confirmBoxHeader    = "X-Carlos-Box"
	confirmOffAnswer    = "plan-disabled"
)

// What one address answered.
const (
	hostOff       = "off"       // the turned-off page
	hostAnswering = "answering" // anything else, while it should be off
	hostOn        = "on"        // anything else, while it should be on
	hostUnknown   = "unknown"   // no answer
)

type confirmedHost struct {
	State string `json:"state"`
	// Want is the state the action, or its restore, is waiting for: off, or
	// on. After a restore it is off for a host something else keeps off.
	Want      string `json:"want"`
	Box       string `json:"box,omitempty"`
	Untrusted struct {
		Host string `json:"host"`
	} `json:"untrusted"`
}

// actionElsewhere is where part of what a stopped runs on a machine that is
// not the platform's: only its public traffic stops.
type actionElsewhere struct {
	Kind      string       `json:"kind"` // linked or fleet
	Untrusted operatorName `json:"untrusted"`
}

// actionRoutes is the routes a stops, linked and fleet ones included. An
// instance on another region's box has no route here, only its record, and
// counts when a box says it serves it. When a report or a record can't be
// read, every one there is a record of counts, so none is missed.
func (s *Server) actionRoutes(ctx context.Context, a OperatorAction) ([]registry.Route, error) {
	if a.Kind == actionPerson {
		return nil, nil
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return nil, err
	}
	all, err := reg.List()
	if err != nil {
		return nil, err
	}
	routes := slices.DeleteFunc(all, func(rt registry.Route) bool {
		return rt.Account != a.Account || a.Kind == actionApp && rt.App != a.App
	})
	if s.cfg.Releases == nil {
		return routes, nil
	}
	apps := []string{a.App}
	if a.Kind == actionAccount {
		if apps, err = s.store.AppsIn(a.AccountID); err != nil {
			return nil, err
		}
	}
	facts := s.remoteFactsFold(ctx)
	for _, app := range apps {
		recs, whole, err := s.pageRecordsWhole(ctx, a.Account, app)
		if err != nil {
			return nil, err
		}
		served := facts(a.Account, app)
		whole = whole && served.complete()
		for _, rec := range recs {
			if !whole || served.host(rec) != nil {
				routes = append(routes, registry.Route{Host: rec.Host, Account: a.Account, App: app, Region: rec.Region})
			}
		}
		if whole {
			continue
		}
		hosts, err := provision.RecordHosts(ctx, s.cfg.Releases, a.Account, app)
		if err != nil {
			return nil, err
		}
		for _, h := range hosts {
			routes = append(routes, registry.Route{Host: h, Account: a.Account, App: app})
		}
	}
	return routes, nil
}

// staysOff is whether a host is meant to be off now: every one while a is
// open, and after its restore those another action or the account's plan
// turns off, matched as a box matches them (planDisabledFor in
// internal/host/plans_pass.go).
func (s *Server) staysOff(ctx context.Context, a OperatorAction) (func(host string) bool, error) {
	if a.UndoneAt.IsZero() {
		return func(string) bool { return true }, nil
	}
	off := map[string]bool{}
	if a.Kind != actionPerson {
		row, err := s.store.AccountPlanContext(ctx, a.AccountID)
		if err != nil {
			return nil, err
		}
		if row != nil {
			for _, h := range mergedDisabled(*row) {
				off[h] = true
			}
		}
	}
	return func(host string) bool {
		_, parent, _ := strings.Cut(host, ".")
		return off[host] || off["*."+parent]
	}, nil
}

func (s *Server) actionElsewhere(ctx context.Context, routes []registry.Route) []actionElsewhere {
	out := []actionElsewhere{}
	seen := map[string]bool{}
	for _, rt := range routes {
		if seen[rt.Region] {
			continue
		}
		seen[rt.Region] = true
		e := actionElsewhere{}
		if fleet, ok := registry.FleetPlacement(rt.Region); ok {
			e.Kind, e.Untrusted.Name = "fleet", fleet
		} else if id, ok := registry.LinkPlacement(rt.Region); ok {
			e.Kind, e.Untrusted.Name = "linked", id
			if l, err := s.store.LinkByIDContext(ctx, id); err == nil && l != nil {
				e.Untrusted.Name = l.Name
			}
		} else {
			continue
		}
		out = append(out, e)
	}
	return out
}

// confirmHosts asks the platform addresses among routes. More is how many
// were left out.
func (s *Server) confirmHosts(ctx context.Context, routes []registry.Route, staysOff func(host string) bool) (hosts []confirmedHost, more int) {
	suffix := "." + strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
	var ask []string
	for _, rt := range routes {
		if h := strings.ToLower(rt.Host); suffix != "." && strings.HasSuffix(h, suffix) && !strings.Contains(h, "*") {
			ask = append(ask, h)
		}
	}
	slices.Sort(ask)
	ask = slices.Compact(ask)
	if len(ask) > confirmHostMax {
		ask, more = ask[:confirmHostMax], len(ask)-confirmHostMax
	}
	hosts = make([]confirmedHost, len(ask))
	if len(ask) == 0 {
		return hosts, more
	}
	boxes := map[string]string{}
	if s.cfg.Releases != nil {
		all, fleets, _, err := s.systemBoxesTagged(ctx, false, false)
		if err != nil {
			log.Printf("console: operator action: boxes: %v", err) // the hosts are still asked
		}
		for i, b := range all {
			if fleets[i] == "" { // a fleet's owner names its boxes
				boxes[boxAnswerTag(b.Label)] = b.Label
			}
		}
	}
	transport := s.confirmTransport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client := &http.Client{Transport: transport, Timeout: confirmTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	forEachLimit(len(ask), confirmAtOnce, func(i int) {
		off, tag, ok := askHost(ctx, client, ask[i])
		h := confirmedHost{State: hostUnknown, Want: hostOn, Box: boxes[tag]}
		if staysOff(ask[i]) {
			h.Want = hostOff
		}
		h.Untrusted.Host = ask[i]
		switch {
		case !ok:
		case off:
			h.State = hostOff
		case h.Want == hostOn:
			h.State = hostOn
		default:
			h.State = hostAnswering
		}
		hosts[i] = h
	})
	return hosts, more
}

// askHost asks host's front page once, and reads only the headers.
func askHost(ctx context.Context, client *http.Client, host string) (off bool, tag string, ok bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/", nil)
	if err != nil {
		return false, "", false
	}
	req.Header.Set("User-Agent", "carlos-console")
	res, err := client.Do(req)
	if err != nil {
		return false, "", false
	}
	_, _ = io.CopyN(io.Discard, res.Body, 4<<10)
	res.Body.Close()
	return res.StatusCode == http.StatusServiceUnavailable && res.Header.Get(confirmAnswerHeader) == confirmOffAnswer,
		res.Header.Get(confirmBoxHeader), true
}

// boxAnswerTag is the name a box signs its own answers with, as the edge
// works it out (internal/edge/unavailable.go).
func boxAnswerTag(label string) string {
	sum := sha256.Sum256([]byte(label))
	return hex.EncodeToString(sum[:])[:12]
}
