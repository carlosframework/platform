package activator

import (
	"errors"
	"fmt"
	"log"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// warnUndeclaredMailBuild is the spawn-time half of "the precondition holds
// while on" (platform mail submission, decision 10 and plan gap G7). The
// console's serve doors refuse to make an undeclared build live for an app
// whose email submission is on; a build that becomes live anyway (an adopt
// that raced the switch, a box that missed the refusal) is never refused at
// the wake, because a refused wake turns a mail gap into a site outage. It
// is logged at error level instead, with an instance event, once per
// (host, version).
//
// version is the build this spawn actually runs, as its caller resolved it.
// It is called from every spawn path that composes agentOwnedVars for a
// process that serves: the flat spawn (spawnChildFrom), the unit spawn
// (spawnUnitFrom, nested and generation) and the rootfs spawn
// (spawnRootfs). It never fails the spawn: an unreadable manifest is logged
// once, and the spawn goes on.
func (b *ExecBackend) warnUndeclaredMailBuild(rt registry.Route, version string) {
	if b.MailSwitch == nil || b.ManifestOf == nil || version == "" {
		return
	}
	acct := release.RouteAccount(rt)
	if b.MailSwitch(acct, rt.App) != MailSwitchOn {
		return
	}
	key := rt.Host + "\x00" + version
	if _, seen := b.mailUndeclaredLogged.Load(key); seen {
		return
	}
	m, err := b.ManifestOf(rt, version)
	if err == nil && m == nil {
		err = errors.New("no staged manifest")
	}
	if err != nil {
		// Its own key, so a manifest that becomes readable later is still
		// checked, and logged if undeclared.
		if _, seen := b.mailUndeclaredLogged.LoadOrStore(key+"\x00unread", true); !seen {
			log.Printf("activator: ERROR: %s runs build %s, whose mail declaration could not be read (%v), and email submission is on for %s/%s: the wake goes on", rt.Host, version, err, acct, rt.App)
		}
		return
	}
	if m.Mail == release.MailSubmit {
		return
	}
	if _, seen := b.mailUndeclaredLogged.LoadOrStore(key, true); seen {
		return
	}
	log.Printf("activator: ERROR: %s runs build %s, which does not declare --mail submit, and email submission is on for %s/%s: ship with --mail submit, or switch submission off", rt.Host, version, acct, rt.App)
	emitEvent(b.Logs, rt, "error", fmt.Sprintf("build %s does not declare --mail submit, and email submission is on for this app, so it cannot send mail: ship with --mail submit, or switch submission off", version))
}
