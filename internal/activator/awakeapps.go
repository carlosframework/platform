package activator

import "github.com/carlosframework/platform/internal/release"

func (a *Service) AwakeApps() map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	apps := make(map[string]int)
	for _, e := range a.entries {
		if a.ownedLocked(e, false) != nil {
			continue
		}
		acct, app := release.RouteAccount(e.route), e.route.App
		if release.ValidAccount(acct) && release.ValidApp(app) {
			apps[acct+"/"+app]++
		}
	}
	return apps
}
