package console

import (
	"context"
	"errors"
	"log"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
)

// appRegionsOn is spec §5.6: the switch AND a named home, and (the
// nearest-region never-reuse spec §4) the hostname history active. Until
// then the switch has no effect, and StartHostsCheck says so once.
func (s *Server) appRegionsOn() bool {
	return s.cfg.AppRegions && s.cfg.HomeRegion != "" && s.hostsActive()
}

// msgAppRegionsPending answers a request that would store an app's region
// while app regions are pending (appRegionsNow).
const msgAppRegionsPending = "The console has just restarted and can't choose a region yet. Try again in a minute."

// errAppRegionsPending is msgAppRegionsPending as resolveNewAppRegion's error.
var errAppRegionsPending = errors.New(msgAppRegionsPending)

// appRegionsNow is whether app regions are in effect, for a door about to
// store an app's region: one read of the switch and the history under one
// lock, so the two answers always agree. pending is "not known yet": the
// history cannot be read, or is active with its start-up check still
// running. A region stored then would be a guess that later instances
// follow, so the door refuses instead (#1951). A history that is not active
// is an answer, off. The read is bounded like the check's own, as it holds
// the history's lock.
func (s *Server) appRegionsNow(ctx context.Context) (on, pending bool) {
	if !s.cfg.AppRegions || s.cfg.HomeRegion == "" {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, s.hostsCheckTimeout())
	defer cancel()
	s.hosts.mu.Lock()
	defer s.hosts.mu.Unlock()
	if err := s.loadHostsLocked(ctx); err != nil {
		log.Printf("console: hosts used: read the mode to place an app: %v", err)
		return false, true
	}
	active := s.hosts.state.Mode == provision.HostsModeActive
	return active && s.hosts.verified, active && !s.hosts.verified
}

// expectedSecretsFP is the fingerprint a box must publish to receive
// placed instances (spec R9): the console's own CARLOS_SECRETS_PUBKEY,
// the key the CLI seals config to. "" means the console cannot judge, and
// then no coded region is eligible for automatic placement.
func (s *Server) expectedSecretsFP() string {
	if s.cfg.SecretsPub == "" {
		return ""
	}
	fp, err := appconfig.PublicFingerprint(s.cfg.SecretsPub)
	if err != nil {
		return ""
	}
	return fp
}

// appRegion reads the app's stored region, under ctx, through the test seam
// when one is set.
func (s *Server) appRegion(ctx context.Context, accountID int64, app string) (string, string, error) {
	if s.appRegionOf != nil {
		return s.appRegionOf(accountID, app)
	}
	return s.store.AppRegionContext(ctx, accountID, app)
}

// logRegionConfig names, once at startup, each configuration that leaves
// part of the feature off. The secrets-key line does not depend on the
// switch: the guess endpoint answers with the switch off too (R9).
func logRegionConfig(cfg Config) {
	if cfg.AppRegions && cfg.HomeRegion == "" {
		log.Print("console: CONSOLE_APP_REGIONS=on but CONSOLE_HOME_REGION is unset, so app regions stay off until the home is named")
	}
	if cfg.SecretsPub == "" {
		log.Print("console: CARLOS_SECRETS_PUBKEY is unset, so no region outside the home can be chosen automatically")
	}
}
