package analytics

import "strings"

// Who a request came from, in words from fixed lists (Paul, 2026-10-30:
// which bots crawl the site, which browsers read it). A user agent is
// matched and named here, at the edge, and only the name is counted: no
// user agent string is stored, so nothing a visitor's browser sends lands
// in a day file except one of the names below.

// botNames names the bot a user agent belongs to, most specific first. The
// first marker the lower-cased user agent contains wins. A user agent that
// IsBot flags and none of these name is "Other bot".
var botNames = []struct{ marker, name string }{
	{"googlebot", "Googlebot"}, {"google-inspectiontool", "Google"}, {"adsbot-google", "Google"},
	{"bingbot", "Bingbot"}, {"applebot", "Applebot"}, {"duckduckbot", "DuckDuckGo"},
	{"yandex", "Yandex"}, {"baiduspider", "Baidu"}, {"slurp", "Yahoo"},
	{"gptbot", "GPTBot"}, {"oai-searchbot", "OpenAI search"}, {"chatgpt-user", "ChatGPT"},
	{"claudebot", "ClaudeBot"}, {"claude-user", "Claude"}, {"perplexitybot", "PerplexityBot"},
	{"amazonbot", "Amazonbot"}, {"meta-externalagent", "Meta"}, {"facebookexternalhit", "Facebook"},
	{"ccbot", "Common Crawl"}, {"bytespider", "Bytespider"}, {"petalbot", "PetalBot"},
	{"ahrefs", "Ahrefs"}, {"semrush", "Semrush"}, {"mj12", "Majestic"}, {"dotbot", "DotBot"},
	{"linkedinbot", "LinkedIn"}, {"twitterbot", "X (Twitter)"}, {"discordbot", "Discord"},
	{"telegrambot", "Telegram"}, {"whatsapp", "WhatsApp"}, {"slackbot", "Slack"},
	{"pingdom", "Pingdom"}, {"uptimerobot", "UptimeRobot"}, {"statuscake", "StatusCake"},
	{"site24x7", "Site24x7"}, {"newrelicpinger", "New Relic"},
	{"lighthouse", "Lighthouse"}, {"pagespeed", "PageSpeed"}, {"gtmetrix", "GTmetrix"},
	{"headlesschrome", "Headless Chrome"}, {"phantomjs", "PhantomJS"},
	{"curl/", "curl"}, {"wget/", "Wget"}, {"python-requests", "Python requests"},
	{"go-http-client", "Go HTTP client"}, {"okhttp", "OkHttp"}, {"java/", "Java"},
	{"libwww", "libwww"}, {"scrapy", "Scrapy"}, {"node-fetch", "node-fetch"}, {"axios/", "axios"},
	{"postmanruntime", "Postman"}, {"insomnia", "Insomnia"}, {"httpclient", "HTTP client"},
}

// Names the edge gives to bots that are not named by their user agent.
const (
	BotNoUserAgent = "No user agent"
	BotOther       = "Other bot"
	// BotByPace is a visitor whose browser looked like a person's but who
	// read pages faster than a person does (Meter's pace check).
	BotByPace = "Unnamed crawler"
)

// BotName is the name a bot's user agent is counted under.
func BotName(ua string) string {
	if strings.TrimSpace(ua) == "" {
		return BotNoUserAgent
	}
	l := strings.ToLower(ua)
	for _, b := range botNames {
		if strings.Contains(l, b.marker) {
			return b.name
		}
	}
	return BotOther
}

// BrowserFamily is the browser a person's user agent names. Order matters:
// Edge, Opera and Samsung Internet also say Chrome, and Chrome also says
// Safari.
func BrowserFamily(ua string) string {
	l := strings.ToLower(ua)
	switch {
	case strings.Contains(l, "edg/") || strings.Contains(l, "edga/") || strings.Contains(l, "edgios/"):
		return "Edge"
	case strings.Contains(l, "opr/") || strings.Contains(l, "opera"):
		return "Opera"
	case strings.Contains(l, "samsungbrowser"):
		return "Samsung Internet"
	case strings.Contains(l, "firefox/") || strings.Contains(l, "fxios/"):
		return "Firefox"
	case strings.Contains(l, "crios/") || strings.Contains(l, "chrome/") || strings.Contains(l, "chromium/"):
		return "Chrome"
	case strings.Contains(l, "safari/") && strings.Contains(l, "version/"):
		return "Safari"
	}
	return "Other"
}

// DeviceClass is the kind of device a person's user agent says it is.
func DeviceClass(ua string) string {
	l := strings.ToLower(ua)
	switch {
	case strings.Contains(l, "ipad") || strings.Contains(l, "tablet") ||
		(strings.Contains(l, "android") && !strings.Contains(l, "mobile")):
		return "Tablet"
	case strings.Contains(l, "mobi") || strings.Contains(l, "iphone") || strings.Contains(l, "android"):
		return "Mobile"
	}
	return "Desktop"
}
