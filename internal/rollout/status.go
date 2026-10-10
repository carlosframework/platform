package rollout

import (
	"github.com/carlosframework/platform/internal/status"
)

// Status is the box's rollout report (spec §8.4, §9.1), for the private
// Metrics block. It reads the queue, the failure book and the config tracks
// and never calls the activator, so it holds no lock the activator could
// wait on: Manager.mu is released before any scheduler.mu is taken (the
// lock order on Manager), and the book is read under a scheduler.mu as the
// order allows. The hosts' serving state is what the last agent pass and
// the last attempts recorded, not a fresh ask of the activator.
func (m *Manager) Status() status.RolloutReport {
	r := status.RolloutReport{Hosts: map[string]status.HostRollout{}, Apps: map[string]status.AppRollout{}}
	for _, f := range m.d.Book.List() {
		r.Failures = append(r.Failures, status.RolloutFailure{Account: f.Account, App: f.App, Build: f.Build, Host: f.Host,
			Mode: f.Mode, Reason: reasonWord(f.Reason), PromotedAt: f.PromotedAt, At: f.At, HeldDown: f.HeldDown})
	}
	m.mu.Lock()
	scheds := make([]*scheduler, 0, len(m.apps))
	for _, s := range m.apps {
		scheds = append(scheds, s)
	}
	observing := make(map[string]bool, len(m.observing))
	for h := range m.observing { // whichever wake's token: the host is settling
		observing[h] = true
	}
	type cfgView struct {
		pending bool
		reason  string
	}
	cfg := make(map[string]cfgView, len(m.cfg))
	for h, t := range m.cfg {
		if t.delivered != "" && t.delivered != t.active {
			v := cfgView{pending: true}
			if t.lastErr != "" {
				// A reason word, never the raw text (which can name paths).
				v.reason = reasonWord(t.lastErr)
			}
			cfg[h] = v
		}
	}
	m.mu.Unlock()
	for _, s := range scheds {
		app := status.AppRollout{}
		s.mu.Lock()
		for host, h := range s.q.hosts {
			hr := status.HostRollout{Account: s.key.acct, App: s.key.app, Installed: h.wantBuild, Serving: h.serving,
				Good: h.good, Awake: h.serving != ""}
			if v, ok := cfg[host]; ok {
				hr.ConfigPending, hr.ConfigError = true, v.reason
			}
			switch {
			case h.running != nil && (h.running.Canary || observing[host]):
				hr.Attempt, hr.AttemptBuild = status.AttemptSettling, h.running.ID.Build
				app.Settling++
			case h.running != nil:
				hr.Attempt, hr.AttemptBuild = status.AttemptRunning, h.running.ID.Build
				app.Running++
			case observing[host]:
				hr.Attempt, hr.AttemptBuild = status.AttemptSettling, h.wantBuild
				app.Settling++
			default:
				if d, ok := s.q.pending(h); ok {
					hr.Attempt, hr.AttemptBuild, app.Queued = status.AttemptQueued, d.ID.Build, app.Queued+1
				}
			}
			// A build held for this instance, with nothing else going on: the
			// failed words. A held-down instance is down.
			if hr.Attempt == "" && h.wantBuild != "" && h.serving != h.wantBuild {
				if rec, ok := m.d.Book.Lookup(s.key.acct, s.key.app, h.wantBuild); ok &&
					m.d.Book.Blocks(s.key.acct, s.key.app, h.wantBuild, host, h.wantBuild == h.good) {
					hr.Attempt, hr.AttemptBuild, hr.HeldBy, hr.Reason = status.AttemptFailed, rec.Build, rec.Build, reasonWord(rec.Reason)
					if m.d.Book.HeldDown(s.key.acct, s.key.app, h.wantBuild, host) {
						hr.Attempt = status.AttemptDown
					}
				}
			}
			// A hold build ran here without passing (final review wave 2, N2):
			// the instance is held to it, in the same words. Asleep on a
			// different held build, its wakes are refused rather than fall
			// back, so it is down. Awake, it serves what it serves.
			if mark, ok := holdRanFor(m.d.Book, s.key.acct, s.key.app, host); ok && h.serving == "" {
				switch {
				case hr.HeldBy != "" && hr.HeldBy != mark.Build && h.good != "":
					hr.Attempt = status.AttemptDown
				case hr.Attempt == "":
					hr.HeldBy = mark.Build
					if rec, ok := m.d.Book.Lookup(s.key.acct, s.key.app, mark.Build); ok {
						hr.Reason = reasonWord(rec.Reason)
					}
				}
			}
			r.Hosts[host] = hr
		}
		s.mu.Unlock()
		r.Apps[s.key.acct+"/"+s.key.app] = app
	}
	return r
}
