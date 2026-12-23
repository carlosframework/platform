package edge

import (
	"log"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/reqrec"
)

// The crawler lane (#2043): while a destination box's request pool is at
// least half full, crawlers and scanners together may hold a quarter of it.
// The count is over all their addresses, because a crawler uses many. It has
// its own setting, so it can refuse while the fair share only observes.
// When it is enforced, crawlers may also hold only a quarter of a box's
// waiting places (reserveRead).

// crawlerLaneFromEnv reads CARLOS_BACKHAUL_CRAWLER_LANE: off, observe or
// enforce. Unset is observe, and so is anything else, with a log line.
func crawlerLaneFromEnv() RateMode {
	v := os.Getenv("CARLOS_BACKHAUL_CRAWLER_LANE")
	if v == "" {
		return RateObserve
	}
	mode, ok := parseBackhaulMode(v)
	if !ok {
		log.Print("edge: invalid CARLOS_BACKHAUL_CRAWLER_LANE. Use off, observe or enforce. Observing.")
		return RateObserve
	}
	return mode
}

// The lane is a closed list. A wrong guess refuses a person or an
// integration, so a visitor is in it only when its User-Agent holds one of
// these names, whole (namesOne). A bot that is not listed is an ordinary
// visitor, on purpose: it has the fair share, and a guess from words like
// "bot" also hits phones, monitors and webhooks. Each name comes from its
// owner's documentation or a real User-Agent, December 2026, in lower case,
// and TestCrawlerLaneListed has one User-Agent for each.
//
// Left out: fetches made for one person (ChatGPT-User, Claude-User,
// Google-Agent), link previews, which a person causes by sharing a link
// (facebookexternalhit, Twitterbot, Slackbot-LinkExpanding; iMessage sends
// the first two from the person's own device), webhook senders (Slackbot,
// APIs-Google), checks and crawls that a site's owner starts
// (Google-InspectionTool, Google-CloudVertexBot, YaDirectFetcher,
// SiteAuditBot, AhrefsSiteAudit, rogerbot, Screaming Frog), and BingPreview
// and MicrosoftPreview, which may be any of these.
//
// Googlebot and Bingbot stay in, although a few checks an owner asks for send
// the same names: they are the largest crawlers, and a refusal is a 429 with
// Retry-After.
var crawlerNames = []string{
	// Search.
	"googlebot", "googlebot-image", "googlebot-video", "googlebot-news",
	"googleother", "googleother-image", "googleother-video",
	"google-safety", "storebot-google",
	"adsbot-google", "adsbot-google-mobile", "mediapartners-google",
	"bingbot", "adidxbot",
	"applebot", "duckduckbot", "duckduckbot-https", "yahoo! slurp",
	"yandexbot", "yandexmobilebot", "yandexaccessibilitybot",
	"yandexrenderresourcesbot", "yandexscreenshotbot", "yandexcombot",
	"yandeximages", "yandexvideo", "yandexvideoparser", "yandexmedia",
	"yandexblogs", "yandexfavicons", "yandexadnet", "yandexdirect",
	"baiduspider", "baiduspider-render", "petalbot", "360spider",
	"sogou web spider", "seznambot", "mojeekbot", "qwantbot",
	"coccocbot-web", "coccocbot-image",
	"compatible; yeti", // Naver's; "yeti" alone is an ordinary word.

	// AI training and indexing.
	"gptbot", "oai-searchbot", "claudebot", "claude-searchbot",
	"perplexitybot", "meta-externalagent", "meta-externalads",
	"meta-webindexer", "amazonbot", "amzn-searchbot", "ccbot",
	"bytespider", "tiktokspider",

	// SEO.
	"ahrefsbot", "semrushbot", "dotbot", "mj12bot", "dataforseobot",
	"blexbot", "serpstatbot", "barkrowler",
}

// scannerNames are the scanners. The ones that share a name with something
// else (httpx is also two HTTP libraries) are spelled as they send it.
var scannerNames = []string{
	"zgrab", "masscan", "sqlmap", "nikto", "wpscan", "gobuster",
	"dirbuster-1.0-rc1", "fuzz faster u fool", "libredtail-http",
	"nmap scripting engine", "censysinspect", "palo alto networks",
	"nuclei - open-source", "httpx - open-source",
}

// maxLaneUA is the longest User-Agent the lane reads. No listed crawler
// comes near it.
const maxLaneUA = 1 << 10

// crawlerLane is a User-Agent's visitor type for the log lines, and whether
// it belongs in the crawler lane. Only the list decides the lane. For
// everyone else the type is reqrec.UAFamily's, which guesses, so its crawlers
// and scanners are only "possible" ones.
func crawlerLane(ua string) (visitor string, lane bool) {
	if len(ua) > maxLaneUA {
		return "other", false
	}
	ua = strings.ToLower(ua)
	if namesOne(ua, scannerNames) {
		return "scanner", true
	}
	if namesOne(ua, crawlerNames) {
		return "crawler", true
	}
	family := reqrec.UAFamily(ua)
	if family == "crawler" || family == "scanner" {
		return "possible " + family, false
	}
	return family, false
}

// namesOne reports whether ua holds one of names as a whole name: it starts
// ua or follows " ", "(" or ";", and it ends ua or "/", " ", ";" or ")"
// follows. So "openmap/1.0" is not nmap and "googlebot-image" is not
// googlebot.
func namesOne(ua string, names []string) bool {
	for _, name := range names {
		for at := 0; ; {
			i := strings.Index(ua[at:], name)
			if i < 0 {
				break
			}
			i += at
			end := i + len(name)
			if (i == 0 || strings.IndexByte(" (;", ua[i-1]) >= 0) &&
				(end == len(ua) || strings.IndexByte("/ ;)", ua[end]) >= 0) {
				return true
			}
			at = i + 1
		}
	}
	return false
}

// crawlerLaneLimit is the most slots the lane may hold in a request pool of
// limit slots while the pool is at least half full.
func crawlerLaneLimit(limit int64) int64 { return max(1, limit/4) }

// hopVisitor is what admission to a pool knows about the visitor behind a
// hop. host, kind and client are for the log lines only.
type hopVisitor struct {
	key    string // fair-share key, "" when it takes no part in the share
	lane   bool   // takes part in the crawler lane
	host   string // the requested host
	kind   string // the visitor type, never the raw User-Agent
	client string // the client's address prefix
}

// logHost is the requested host as a log line names it. A wildcard route
// matches any first label, so the visitor chooses the host's length.
func (v hopVisitor) logHost() string {
	if !controlname.ValidHostShape(v.host) {
		return "(invalid host)"
	}
	return v.host
}

// backhaulVisitor describes the client behind r. A door caller (the box's own
// traffic) and a request that came over a fleet tunnel (its address is the
// hub's, so every client would be one key) take part in neither rule. An
// address with no usable prefix has no fair share, but still counts in the
// crawler lane, which does not go by address.
func (e *Edge) backhaulVisitor(r *http.Request) hopVisitor {
	kind, lane := crawlerLane(r.UserAgent())
	v := hopVisitor{host: r.Host, kind: kind, client: "unknown"}
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		v.host = h
	}
	if _, door := doorCallerFrom(r.Context()); door || fromTunnel(r.Context()) {
		return v
	}
	v.lane = lane && e.crawlerLane != RateOff
	if p, ok := ratelimit.ClientKey(clientIP(r)); ok {
		v.client = p.String()
		if e.backhaulMode() != RateOff {
			v.key = v.client
		}
	}
	return v
}
