package host

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/safefile"
)

// appTLSEvery is how often the agent compares each granted route's
// certificate with the edge's cache. A renewal lands weeks before the old
// certificate expires, so this is about a first grant: the app waits at most
// this long for its file once the edge has a certificate.
const appTLSEvery = 30 * time.Second

// appTLSPublisher copies the certificate the edge holds for a route's own
// hostname to the folder that route's unit can read (the tls-cert grant,
// discussion #2082). Root makes the folders (caps.Converge) and binds each
// into its own unit; the agent, which already holds every certificate, only
// fills them. So root reads no certificate and the app reads no other name's.
type appTLSPublisher struct {
	routes  func() ([]registry.Route, error)
	acmeDir string
	root    string
	now     func() time.Time
	logf    func(string, ...any)

	said map[string]string // host (or "", "reap") -> the last line logged for it
}

func appTLSLoop(ctx context.Context, reg *registry.Registry, acmeDir string) {
	p := &appTLSPublisher{routes: reg.List, acmeDir: acmeDir, root: caps.TLSRoot, now: time.Now, logf: log.Printf}
	t := time.NewTicker(appTLSEvery)
	defer t.Stop()
	for {
		p.pass()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// pass brings every folder root has made up to date. It starts from the
// folders and not from the routes, so a route that lost its grant, or is
// gone, has its key removed too.
func (p *appTLSPublisher) pass() {
	entries, err := os.ReadDir(p.root)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(entries) == 0) {
		return // nothing on this box was ever granted tls-cert
	}
	if err != nil {
		p.say("", "agent: app certificates: %v", err)
		return
	}
	// A write a crash cut short leaves a private stage holding a key. Every
	// pass, because Reap takes only stages over an hour old: the one a
	// restarted agent finds at start is too young.
	if err := safefile.Reap(p.root); err != nil {
		p.say("reap", "agent: app certificates: %v", err)
	} else {
		p.say("reap", "")
	}
	routes, err := p.routes()
	if err != nil {
		// Not knowing the grants is no reason to take a key away from a
		// mail server, nor to hand one out.
		p.say("", "agent: app certificates: list routes: %v; every folder left as it is", err)
		return
	}
	p.say("", "")
	want := map[string]appTLSGrant{}
	for _, rt := range routes {
		want[rt.Host] = appTLSGrantOf(rt)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		switch host := e.Name(); want[host] {
		case appTLSGranted:
			p.publish(host)
		case appTLSUnreadable:
			p.say(host, "agent: %s: its grants cannot be read; its certificate folder is left as it is", host)
		default:
			p.withdraw(host)
		}
	}
}

type appTLSGrant int

const (
	appTLSNone appTLSGrant = iota
	appTLSGranted
	appTLSUnreadable
)

func appTLSGrantOf(rt registry.Route) appTLSGrant {
	if !release.CapabilityRoute(rt) {
		return appTLSNone
	}
	g, err := caps.ParseGrants(rt.Caps)
	switch {
	case err != nil:
		return appTLSUnreadable
	case g.TLSCert:
		return appTLSGranted
	}
	return appTLSNone
}

// publish writes host's certificate when it differs from what is there. With
// no usable certificate it leaves the last one: an app that restarts during
// an ACME outage should come back with what it had.
func (p *appTLSPublisher) publish(host string) {
	pem := domains.ExactHostCert(p.acmeDir, host, p.now())
	if pem == nil {
		p.say(host, "agent: %s is granted %s, but this box has no current certificate for exactly that name. The app gets one within %s of it arriving. A name covered by a wildcard certificate never gets its own", host, caps.TLSCertToken, appTLSEvery)
		return
	}
	path := filepath.Join(p.root, host, caps.TLSFileName)
	if cur, err := safefile.ReadFile(path); err == nil && bytes.Equal(cur, pem) {
		p.say(host, "")
		return
	}
	// 0444: the app reads it as its own uid. Every other user is stopped at
	// caps.TLSRoot, which is 0750 root:carlos.
	if err := safefile.WriteFile(path, pem, 0o444); err != nil {
		p.say(host, "agent: %s: write its certificate: %v", host, err)
		return
	}
	p.say(host, "")
	p.logf("agent: %s: certificate published to its app", host)
}

func (p *appTLSPublisher) withdraw(host string) {
	path := filepath.Join(p.root, host, caps.TLSFileName)
	err := safefile.Remove(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		p.say(host, "")
	case err != nil:
		p.say(host, "agent: %s: remove its certificate: %v", host, err)
	default:
		p.say(host, "")
		p.logf("agent: %s: certificate removed; the route no longer holds %s", host, caps.TLSCertToken)
	}
}

// say logs a line the first time it applies and stays quiet while it still
// does; an empty format clears it, so a problem that returns is logged again.
func (p *appTLSPublisher) say(host, format string, a ...any) {
	if p.said == nil {
		p.said = map[string]string{}
	}
	if format == "" {
		delete(p.said, host)
		return
	}
	if p.said[host] == format {
		return
	}
	p.said[host] = format
	p.logf(format, a...)
}
