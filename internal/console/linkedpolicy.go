package console

// The linked-app guard (linked deployments spec §6.0): one policy for every
// app door, browser and CLI alike. A linked app is an ordinary apps row
// marked with its link, served from its home deployment; Carloku keeps only
// the reads the spec names (analytics, protection, usage and the app's
// overview), and every door that acts on the app's code, config,
// instances, data, identity or lifetime refuses it, saying it is managed at
// home. Custom domains are refused too in slice 1, with their own sentence.
//
// The table is keyed by route pattern, exactly as routeDecls declares it.
// TestLinkedPolicyCoversEveryAppRoute fails on any {app} route the table
// does not classify, and on any entry that is no longer a declared route;
// a pattern the table does not know is refused (fail closed).

import (
	"context"
	"log"
	"net/http"
)

// linkedPolicy is what an app door does for a linked app.
type linkedPolicy uint8

const (
	// linkedRefuse: the door acts on what lives at home (code, config,
	// instances, data, identity, lifetime) and refuses with LD-C11. The
	// zero value, so an unclassified pattern refuses.
	linkedRefuse linkedPolicy = iota
	// linkedAllow: a read the spec keeps on Carloku for a linked app.
	linkedAllow
	// linkedRefuseDomains: a custom-domain door, refused in slice 1 with
	// LD-C12.
	linkedRefuseDomains
)

// linkedAppPolicy is the policy of the app door whose mux pattern is
// pattern. A pattern the table does not hold is linkedRefuse.
func linkedAppPolicy(pattern string) linkedPolicy {
	return linkedPolicies[pattern] // the zero value is linkedRefuse
}

// linkedPolicies classifies every route declaration whose pattern names an
// {app}. Only linkedAllow and linkedRefuseDomains need an entry to take
// effect; the linkedRefuse entries are written out so the coverage test can
// tell a classified door from a forgotten one.
var linkedPolicies = map[string]linkedPolicy{
	// The reads the spec keeps: the overview and its index, analytics,
	// protection; the personal star (the app list shows linked apps); the
	// pre-accounts URL, which only redirects to the overview; and the edge
	// switches below.
	"GET /a/{sqid}/apps/{app}":                 linkedAllow,
	"GET /a/{sqid}/apps/{app}/index":           linkedAllow,
	"GET /a/{sqid}/apps/{app}/analytics":       linkedAllow,
	"GET /a/{sqid}/apps/{app}/analytics/live":  linkedAllow,
	"GET /a/{sqid}/apps/{app}/protection":      linkedAllow,
	"GET /a/{sqid}/apps/{app}/protection/data": linkedAllow,
	"POST /a/{sqid}/apps/{app}/star":           linkedAllow,
	// Paul's ruling (2026-11-10): a published app's protection and
	// analytics switches live on Carloku's edge, and the hub applies them to
	// the link's forward row (internal/host/telemetry_pass.go reads
	// telemetry.AppKey for every listed route with an app; edge guard.go
	// protectionRecordOnly and analytics.go analyticsEnabled key on the
	// route's account and app). The gate and rate-limit doors stay refused:
	// they write a per-instance record, and the forward row carries no gate
	// (registry forwardShape: Gate forbidden).
	"POST /a/{sqid}/apps/{app}/analytics/setting":  linkedAllow,
	"POST /a/{sqid}/apps/{app}/protection/setting": linkedAllow,
	"GET /apps/{app}": linkedAllow,
	"GET /api/cli/apps/{account}/{app}/analytics": linkedAllow,
	"GET /api/cli/apps/{account}/{app}/geo":       linkedAllow,
	// The usage read (instance usage design §8) reads this console's own
	// count objects, never the instances at home.
	"GET /api/cli/apps/{account}/{app}/usage": linkedAllow,

	// Plan 1's app-scoped buy routes only redirect to the account's
	// (appdomainbuy.go): they depend on membership and a purchase's
	// account alone, never on the app's state, so a Checkout return lands
	// even when the name now belongs to a linked app. The account's doors
	// they lead to refuse a linked app themselves (startDomainPurchase).
	"GET /a/{sqid}/apps/{app}/domains/buy":                   linkedAllow,
	"POST /a/{sqid}/apps/{app}/domains/check":                linkedAllow,
	"POST /a/{sqid}/apps/{app}/domains/buy":                  linkedAllow,
	"GET /a/{sqid}/apps/{app}/domains/purchases/{id}":        linkedAllow,
	"GET /a/{sqid}/apps/{app}/domains/purchases/{id}/status": linkedAllow,

	// An operator's takedown takes the app off this deployment's edge, linked
	// or not; what runs at home is home's.
	"POST /api/cli/operator/accounts/{account}/apps/{app}/takedown": linkedAllow,

	// Custom domains, slice 1: refused with their own sentence (LD-C12).
	"POST /a/{sqid}/apps/{app}/domains/attach":                    linkedRefuseDomains,
	"POST /a/{sqid}/apps/{app}/domains/detach":                    linkedRefuseDomains,
	"POST /a/{sqid}/apps/{app}/domains/point":                     linkedRefuseDomains,
	"GET /api/cli/apps/{account}/{app}/domains":                   linkedRefuseDomains,
	"GET /api/cli/apps/{account}/{app}/domains/{host}":            linkedRefuseDomains,
	"GET /api/cli/apps/{account}/{app}/domains/{host}/placements": linkedRefuseDomains,
	"PUT /api/cli/apps/{account}/{app}/domains/{host}/placements": linkedRefuseDomains,
	"PUT /api/cli/apps/{account}/{app}/domains/{host}/cert":       linkedRefuseDomains,
	"DELETE /api/cli/apps/{account}/{app}/domains/{host}/cert":    linkedRefuseDomains,
	"POST /api/cli/apps/{account}/{app}/domains":                  linkedRefuseDomains,
	"DELETE /api/cli/apps/{account}/{app}/domains/{host}":         linkedRefuseDomains,
	"PUT /api/cli/apps/{account}/{app}/domains/{host}/paths":      linkedRefuseDomains,
	"POST /api/cli/apps/{account}/{app}/domains/point":            linkedRefuseDomains,

	// The browser's app doors that act on what lives at home.
	"GET /a/{sqid}/apps/{app}/source":                            linkedRefuse,
	"GET /a/{sqid}/apps/{app}/releases":                          linkedRefuse,
	"GET /a/{sqid}/apps/{app}/deployments":                       linkedRefuse,
	"GET /a/{sqid}/apps/{app}/account-review":                    linkedRefuse,
	"GET /a/{sqid}/apps/{app}/instances":                         linkedRefuse,
	"GET /a/{sqid}/apps/{app}/instances/{host}":                  linkedRefuse,
	"POST /a/{sqid}/apps/{app}/restart":                          linkedRefuse,
	"POST /a/{sqid}/apps/{app}/instances/{host}/restart":         linkedRefuse,
	"POST /a/{sqid}/apps/{app}/instances/{host}/retry":           linkedRefuse,
	"POST /a/{sqid}/apps/{app}/instances/{host}/updates":         linkedRefuse,
	"POST /a/{sqid}/apps/{app}/instances/{host}/updates/install": linkedRefuse,
	"GET /a/{sqid}/apps/{app}/logs":                              linkedRefuse,
	"GET /a/{sqid}/apps/{app}/logs/data":                         linkedRefuse,
	"GET /a/{sqid}/apps/{app}/errors":                            linkedRefuse,
	"POST /a/{sqid}/apps/{app}/errors/level":                     linkedRefuse,
	"GET /a/{sqid}/apps/{app}/availability":                      linkedRefuse,
	"GET /a/{sqid}/apps/{app}/activity":                          linkedRefuse,
	"GET /a/{sqid}/apps/{app}/settings":                          linkedRefuse,
	"GET /a/{sqid}/apps/{app}/settings/{section}":                linkedRefuse,
	"GET /a/{sqid}/apps/{app}/settings/index":                    linkedRefuse,
	"POST /a/{sqid}/apps/{app}/settings/environments":            linkedRefuse,
	"POST /a/{sqid}/apps/{app}/icon":                             linkedRefuse,
	"GET /a/{sqid}/apps/{app}/icon/{hash}":                       linkedRefuse,
	"GET /a/{sqid}/apps/{app}/pipeline":                          linkedRefuse,
	"POST /a/{sqid}/apps/{app}/pipeline":                         linkedRefuse,
	"POST /a/{sqid}/apps/{app}/promote":                          linkedRefuse,
	"POST /a/{sqid}/apps/{app}/rollback":                         linkedRefuse,
	"POST /a/{sqid}/apps/{app}/production":                       linkedRefuse,
	"POST /a/{sqid}/apps/{app}/fasttrack":                        linkedRefuse,
	"POST /a/{sqid}/apps/{app}/pending/{id}/confirm":             linkedRefuse,
	"POST /a/{sqid}/apps/{app}/pending/{id}/reject":              linkedRefuse,
	"POST /a/{sqid}/apps/{app}/canary":                           linkedRefuse,
	"POST /a/{sqid}/apps/{app}/canary/retire":                    linkedRefuse,
	"POST /a/{sqid}/apps/{app}/place":                            linkedRefuse,
	"POST /a/{sqid}/apps/{app}/gate":                             linkedRefuse,
	"POST /a/{sqid}/apps/{app}/signin-gate":                      linkedRefuse,
	"POST /a/{sqid}/apps/{app}/ratelimit":                        linkedRefuse,
	"POST /a/{sqid}/apps/{app}/swap":                             linkedRefuse,
	"POST /a/{sqid}/apps/{app}/rename":                           linkedRefuse,
	"POST /a/{sqid}/apps/{app}/region":                           linkedRefuse,
	"POST /a/{sqid}/apps/{app}/keep":                             linkedRefuse,
	"POST /a/{sqid}/apps/{app}/extend":                           linkedRefuse,
	"POST /a/{sqid}/apps/{app}/delete":                           linkedRefuse,
	"POST /a/{sqid}/apps/{app}/move":                             linkedRefuse,
	"POST /a/{sqid}/apps/{app}/control-plane/clear":              linkedRefuse,
	"POST /a/{sqid}/apps/{app}/control-plane/set":                linkedRefuse,
	"POST /a/{sqid}/apps/{app}/store/destroy":                    linkedRefuse,

	// The CLI's app doors that act on what lives at home.
	"POST /api/cli/apps/{account}/{app}/ttl":                                  linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/keep":                                 linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/source":                                linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/region":                                linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/region":                                linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/channels":                              linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/promote":                              linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/rollback":                             linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/channels/resign":                      linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/canary/retire":                        linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/releases/{version}/authorize":          linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/releases/{version}/authorize":         linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/releases/unbound":                      linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/releases/unbound":                     linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/releases":                             linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/restart":                              linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/restart/scope":                        linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/schedules":                             linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/schedules":                            linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/schedules/{name}/delete":              linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/schedules/{name}/run":                 linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/retention":                             linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/retention":                            linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/version-target":                        linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/version-target":                        linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/tags":                                  linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/tags/{version}":                        linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/releases":                              linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/releases/{version}/manifest":           linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/releases/{version}/artifacts/{file}":   linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/pipeline":                              linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/pipeline":                              linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/pending":                               linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/delete":                               linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/restore":                              linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/ledgers":                               linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/ledgers/publish":                      linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/ledgers/{ledger}/head":                 linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/ledgers/{ledger}/append":              linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/ledgers/{ledger}/blobs":               linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/instances-manifest":                    linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/instances":                             linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/regions":                               linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/regions/guess":                        linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/channel":             linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/instances/{host}/updates":              linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/instances/{host}/updates":              linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/updates/install":     linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/updates":                               linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/logs":                                  linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/edge-refs/{code}":                      linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/errors":                                linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/availability":                          linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/telemetry":                             linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/telemetry":                             linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/edge-rules":                            linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/edge-rules":                            linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances":                            linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/platform-host":                        linkedRefuse, // the create above, with its body built by the door
	"GET /api/cli/apps/{account}/{app}/instances/{host}":                      linkedRefuse,
	"PATCH /api/cli/apps/{account}/{app}/instances/{host}":                    linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/assets/purge":                         linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/assets":                                linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/images/key":                           linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/images/key":                         linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/images/rotate-key":                    linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/gate-pass":           linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/signin-gate":                           linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/signin-gate":                        linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/signin-pass":         linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/instances/{host}/backups":              linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/instances/{host}/move":                 linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/instances/{host}/rate-limit":           linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move":                linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/cut":            linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/instances/{host}/move":              linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/instances/{host}/move/offline":         linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline":        linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/stage":  linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/seal":   linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/flip":   linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/open":   linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/finish": linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/abort":  linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/nudge":  linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/instances/{host}":                   linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/instances/{host}/import":               linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/import/stopped":      linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/import/commit":       linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/import/abort":        linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/runs":                linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/instances/{host}/runs":                 linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}":            linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/cancel":    linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/expire":    linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/ack":       linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/instances/{host}/interactive":          linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/retry":               linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/label":               linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/db/{host}/ltx/{level}":                 linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/db/{host}/ltx/{level}/{span}":          linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/db/{host}/reads":                      linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instance-token":                       linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/door-keys":                             linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/door-keys":                            linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/door-keys/{id}/revoke":                linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/sidecars-manifest":                     linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/sidecars":                              linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/sidecars":                             linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/sidecars/{name}":                       linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/sidecars/{name}":                    linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/sidecars/{name}/wake":                 linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/features":                              linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/features":                             linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/config":                                linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/config":                                linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/config/sync":                          linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/config/effective":                      linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/routes":                                linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/place":                                linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/build-probe":                          linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/copies":                                linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/swap":                                  linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/icon":                                  linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/icon":                               linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/interactive":                           linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/interactive":                           linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/interactive/approvals/{id}":            linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/interactive/approvals/{id}":         linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/policy":                                linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/policy":                                linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/policy/process-size":                   linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store":                                linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/store":                                 linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/provision":                      linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/grant":                          linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/rotate":                         linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/rotate/finish":                  linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/scan":                           linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/store/scan":                            linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/scan/grant":                     linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/scan/revoke":                    linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/scan/sweep":                     linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/scan/enforce":                   linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/scan/callback-key/rotate":       linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/scan/object":                    linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/store/scan/object":                     linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/uploads":                        linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/store/uploads":                         linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/credentials":                    linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/credentials/revoke":             linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/versioning":                     linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/store/versioning":                      linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/store/versions":                        linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/store/restore":                        linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/pdf/{route...}":                       linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/pdf/health":                            linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/pdf/health":                           linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/media/conversions":                    linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/media/conversions/{id}":                linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/relay":                                linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/relay":                                 linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/relay/disable":                        linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/relay/adopted":                        linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/inference/enable":                     linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/inference/disable":                    linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/inference":                             linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/environments/{name}/adopt":            linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/environments/{name}/release":          linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/environments/fork":                    linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/resolve":        linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/email":                                linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/email":                              linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/email":                                 linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/email/events":                          linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/email/events/push":                     linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/email/events/push":                     linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/email/events/push":                  linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/email/enable":                         linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/email/rotate":                         linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/email/credentials":                    linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/email/credentials/{name}":           linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/email/pause":                          linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/email/submission":                     linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/email/domains":                        linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/email/domains/{domain}/verify":        linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/email/domains/{domain}":             linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/push":                                  linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/push/pause":                           linkedRefuse,
	// Instance senders (instance senders §5): a linked app's instances and
	// their senders live at home.
	"POST /api/cli/apps/{account}/{app}/instances/{host}/email":                       linkedRefuse,
	"GET /api/cli/apps/{account}/{app}/instances/{host}/email":                        linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/instances/{host}/email":                     linkedRefuse,
	"PUT /api/cli/apps/{account}/{app}/instances/{host}/email/addresses/{address}":    linkedRefuse,
	"DELETE /api/cli/apps/{account}/{app}/instances/{host}/email/addresses/{address}": linkedRefuse,
	"POST /api/cli/apps/{account}/{app}/email/per-instance":                           linkedRefuse,

	// The box doors: a linked app has no instance records for them to name.
	"POST /api/fleet/replicas/{account}/{app}/{host}/coordinator": linkedRefuse,
	"POST /api/fleet/replicas/{account}/{app}/{host}/release":     linkedRefuse,
	"POST /api/fleet/replicas/{account}/{app}/{host}/deploy":      linkedRefuse,
	"POST /api/fleet/seeds/{account}/{app}/{host}/placed":         linkedRefuse,
	"POST /api/fleet/seeds/{account}/{app}/{host}/failed":         linkedRefuse,
	"POST /api/fleet/seeds/{account}/{app}/{host}/rolledback":     linkedRefuse,
}

// refuseLinkedJSON answers an API door's linked refusal, if any, and
// reports whether it did: linkedAppRefusal for the resolvers that do not go
// through apiAccountAppSaying.
func (s *Server) refuseLinkedJSON(w http.ResponseWriter, r *http.Request, acct *Account, app string) bool {
	ref := s.linkedAppRefusal(r, acct, app)
	if ref == nil {
		return false
	}
	jsonError(w, ref.Status, ref.Msg)
	return true
}

// refuseLinkedPage is refuseLinkedJSON for a browser door: the refusal as
// accountApp renders it.
func (s *Server) refuseLinkedPage(w http.ResponseWriter, r *http.Request, acct *Account, app string) bool {
	ref := s.linkedAppRefusal(r, acct, app)
	if ref == nil {
		return false
	}
	s.renderMessage(w, r, ref.Status, "Refused", ref.Msg)
	return true
}

// linkedAppRefusal is the guard every app door's resolver consults
// (apiAccountAppSaying, accountApp and the other app resolvers): nil when the
// door may go ahead, else a 409 with the deck's sentence when app is a
// linked app and the matched route's policy refuses it. Consulted for every
// method, reads included. The policy is read first, so an allowed door
// costs no lookup. A store error refuses (503): the guard fails closed.
func (s *Server) linkedAppRefusal(r *http.Request, acct *Account, app string) *doorRefusal {
	return s.linkedRefusalFor(r.Context(), acct, app, linkedAppPolicy(r.Pattern))
}

// linkedRefusalFor is linkedAppRefusal under policy pol rather than the
// matched route's: the guard for the paths that take their app from a
// body, a form or a stored record instead of an {app} in the route
// (TestLinkedPolicyCoversBodyAppDoors lists those doors): a domain
// purchase and its completion's attach (linkedRefuseDomains), and a
// placement (linkedRefuse).
func (s *Server) linkedRefusalFor(ctx context.Context, acct *Account, app string, pol linkedPolicy) *doorRefusal {
	if pol == linkedAllow {
		return nil
	}
	linkID, err := s.store.appLinkIDContext(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: linked check %s/%s: %v", acct.Sqid, app, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copyLinkedCheckFailed}
	}
	return s.linkedRefusalOf(ctx, acct, app, pol, linkID)
}

// linkedRefusalOf is linkedRefusalFor on the link the caller has already
// read for app ("" for an ordinary app): the gate that admits an app by its
// identity (admitAppIdentity) applies the policy to the link that same read
// found.
func (s *Server) linkedRefusalOf(ctx context.Context, acct *Account, app string, pol linkedPolicy, linkID string) *doorRefusal {
	if pol == linkedAllow || linkID == "" {
		return nil
	}
	if pol == linkedRefuseDomains {
		return &doorRefusal{Status: http.StatusConflict, Msg: copyLD12}
	}
	home := linkID
	if l, err := s.store.LinkByIDContext(ctx, linkID); err != nil {
		log.Printf("console: linked check %s/%s: link %s: %v", acct.Sqid, app, linkID, err)
	} else if l.IsShare() {
		// A share's app runs on its creator's computer (public share spec
		// §4.1): LD-C11's home deployment and its unpublish would misdirect.
		return &doorRefusal{Status: http.StatusConflict, Msg: linkCopy(copySHC21, "app", app, "person", l.CreatedBy)}
	} else if l != nil && l.Name != "" {
		home = l.Name
	}
	return &doorRefusal{Status: http.StatusConflict, Msg: linkCopy(copyLD11, "app", app, "home", home)}
}
