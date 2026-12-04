package console

// Finishing a passkey-gated promotion in the console.
//
// A channel whose pipeline rules ask for a passkey (release pipelines v2 §2)
// can only be promoted onto by a person in the browser: the CLI door refuses,
// because there is no passkey at a bearer token, and names the console page
// to finish on (handleAPIPromote). That page has to have the control. Two
// things here make sure it does:
//
//   - The Releases tab offers the promote control on a ONE-CHANNEL app whose
//     channel carries a gate. Spec §5 hides the promote form on a one-channel
//     app because `carlos deploy` lands straight on its one channel, so
//     nothing is left to promote. That stops being true the moment the
//     channel asks for a passkey: deploy can only ship, and with the form
//     hidden nobody could ever move the channel (tito-billing, 2026-11-27).
//     The control keeps the one-channel vocabulary hidden: it says "Make
//     live", never the channel's name or "Promote".
//   - The CLI's refusal deep-links to that tab with the version and the
//     channel (promoteConsoleURL), and the tab draws a card for exactly that
//     promotion (promoteLinkFor).
//
// Neither adds a door. Both post to handlePromote, the app's one promote
// door, which keeps its whole gate order: membership, CSRF, the confirm
// card, then promoteGate's passkey step-up last. A link or a card grants
// nothing; it is a form a person still has to submit, confirm, and back with
// their passkey.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// promoteConsoleURL is where a CLI refusal of a passkey-gated promotion
// points: the Releases tab, carrying the version and the channel, so the
// page opens on the card that finishes that one promotion.
func (s *Server) promoteConsoleURL(acct *Account, app, version, channel string) string {
	q := url.Values{"promote": {version}, "channel": {channel}}
	return s.appConsoleURL(acct, app) + "/releases?" + q.Encode() + "#promote"
}

// channelNeedsPasskey reports whether promoting onto channel meets
// promoteGate's step-up on a pipelined app: a passkey rule, or an approvals
// rule (every confirmation toward a quorum is passkey-backed).
func channelNeedsPasskey(p *release.Pipeline, channel string) bool {
	rules := channelRules(p, channel)
	return rules.Passkey || rules.PromoteApprovals >= 1
}

// OneChannelGated reports a one-channel app whose channel needs a passkey to
// promote onto: the case where the Releases tab must offer the promote
// control even though the channel's name stays hidden.
func (v AppView) OneChannelGated() bool {
	return v.OneChannelPipeline() && channelNeedsPasskey(v.Pipeline, v.Pipeline.Channels[0].Name)
}

// OneChannelName is a one-channel app's channel, for the hidden field of the
// Releases tab's promote control. "" for any other app.
func (v AppView) OneChannelName() string {
	if !v.OneChannelPipeline() {
		return ""
	}
	return v.Pipeline.Channels[0].Name
}

// ShowPromoteColumn reports whether the Releases tab's Versions table carries
// a promote control: on every app with a signing key, except a one-channel
// app whose channel has no gate, where `carlos deploy` lands on it directly
// (spec §5).
func (p page) ShowPromoteColumn() bool {
	if !p.CanPromote || p.Detail == nil {
		return false
	}
	return !p.Detail.OneChannelPipeline() || p.Detail.OneChannelGated()
}

// promoteLink is the Releases tab's deep-linked promote card: the one
// promotion a CLI refusal sent this person to finish.
type promoteLink struct {
	Version, Channel string
	// OneChannel hides the channel's name, as everything else on a
	// one-channel app's page does.
	OneChannel bool
}

// promoteLinkTimeout bounds the one manifest read the card costs.
const promoteLinkTimeout = 5 * time.Second

// promoteLinkFor reads the Releases tab's ?promote= and ?channel= and
// answers the card to draw, or nil. It draws one only for a promotion the
// page could actually finish: a signing key on this host, a valid version
// that is a shipped release of this app, and a channel the app's pipeline
// declares and gates with a passkey (channelRules answers no rules for a
// channel outside the pipeline). Anything else draws nothing; a version
// that is not there, or could not be read, also says so. It writes nothing
// and grants nothing: the card's form posts to handlePromote, which checks
// all of it again.
func (s *Server) promoteLinkFor(ctx context.Context, r *http.Request, p *page, acct *Account) *promoteLink {
	q := r.URL.Query()
	version := strings.TrimSpace(q.Get("promote"))
	channel := strings.TrimSpace(q.Get("channel"))
	if version == "" || !p.CanPromote || s.cfg.Releases == nil || p.Detail == nil {
		return nil
	}
	if !release.ValidVersion(version) || !release.ValidChannel(channel) {
		return nil
	}
	pipe := p.Detail.Pipeline
	if pipe == nil || !channelNeedsPasskey(pipe, channel) {
		return nil
	}
	mctx, cancel := context.WithTimeout(ctx, promoteLinkTimeout)
	defer cancel()
	if _, err := release.GetManifest(mctx, s.cfg.Releases, acct.Sqid, p.AppName, version); err != nil {
		// Only a version that is really absent is called unshipped: the CLI
		// made this link after reading that manifest, so a slow or failing
		// read is not a reason to tell the person it does not exist. Either
		// way a flash already on the page keeps its place.
		if p.FlashErr == "" {
			if errors.Is(err, os.ErrNotExist) {
				p.FlashErr = "Version " + version + " is not a shipped release of " + p.AppName + "."
			} else {
				log.Printf("console: promote link %s/%s %s: %v", acct.Sqid, p.AppName, version, err)
				p.FlashErr = "Could not check version " + version + " right now. Reload to try again."
			}
		}
		return nil
	}
	return &promoteLink{Version: version, Channel: channel, OneChannel: p.Detail.OneChannelPipeline()}
}
