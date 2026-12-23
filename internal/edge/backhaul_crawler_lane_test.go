package edge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
)

const (
	crawlerLaneEnv = "CARLOS_BACKHAUL_CRAWLER_LANE"
	googlebotUA    = "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"
	chromeUA       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36"
)

// Every name on the list, with one full User-Agent that holds it.
func TestCrawlerLaneListed(t *testing.T) {
	for visitor, tc := range map[string]struct {
		names []string
		uas   map[string]string
	}{
		"crawler": {crawlerNames, map[string]string{
			"googlebot":                "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.7390.122 Mobile Safari/537.36 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			"googlebot-image":          "Googlebot-Image/1.0",
			"googlebot-video":          "Googlebot-Video/1.0",
			"googlebot-news":           "Googlebot-News",
			"googleother":              "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GoogleOther) Chrome/141.0.7390.122 Safari/537.36",
			"googleother-image":        "GoogleOther-Image/1.0",
			"googleother-video":        "GoogleOther-Video/1.0",
			"google-safety":            "Google-Safety",
			"storebot-google":          "Mozilla/5.0 (X11; Linux x86_64; Storebot-Google/1.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.7390.122 Safari/537.36",
			"adsbot-google":            "AdsBot-Google (+http://www.google.com/adsbot.html)",
			"adsbot-google-mobile":     "Mozilla/5.0 (iPhone; CPU iPhone OS 14_7_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/14.1.2 Mobile/15E148 Safari/604.1 (compatible; AdsBot-Google-Mobile; +http://www.google.com/mobile/adsbot.html)",
			"mediapartners-google":     "Mediapartners-Google",
			"bingbot":                  "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm) Chrome/141.0.7390.122 Safari/537.36",
			"adidxbot":                 "Mozilla/5.0 (compatible; adidxbot/2.0; +http://www.bing.com/bingbot.htm)",
			"applebot":                 "Mozilla/5.0 (iPhone; CPU iPhone OS 17_4_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4.1 Mobile/15E148 Safari/604.1 (Applebot/0.1; +http://www.apple.com/go/applebot)",
			"duckduckbot":              "DuckDuckBot/1.1; (+http://duckduckgo.com/duckduckbot.html)",
			"duckduckbot-https":        "Mozilla/5.0 (compatible; DuckDuckBot-Https/1.1; https://duckduckgo.com/duckduckbot)",
			"yahoo! slurp":             "Mozilla/5.0 (compatible; Yahoo! Slurp; http://help.yahoo.com/help/us/ysearch/slurp)",
			"yandexbot":                "Mozilla/5.0 (compatible; YandexBot/3.0; +http://yandex.com/bots)",
			"yandexmobilebot":          "Mozilla/5.0 (iPhone; CPU iPhone OS 8_1 like Mac OS X) AppleWebKit/600.1.4 (KHTML, like Gecko) Version/8.0 Mobile/12B411 Safari/600.1.4 (compatible; YandexMobileBot/3.0; +http://yandex.com/bots)",
			"yandexaccessibilitybot":   "Mozilla/5.0 (compatible; YandexAccessibilityBot/3.0; +http://yandex.com/bots)",
			"yandexrenderresourcesbot": "Mozilla/5.0 (compatible; YandexRenderResourcesBot/1.0; +http://yandex.com/bots)",
			"yandexscreenshotbot":      "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/41.0.2228.0 Safari/537.36 (compatible; YandexScreenshotBot/3.0; +http://yandex.com/bots)",
			"yandexcombot":             "Mozilla/5.0 (compatible; YandexComBot/3.0; +http://ya.cc/bots)",
			"yandeximages":             "Mozilla/5.0 (compatible; YandexImages/3.0; +http://yandex.com/bots)",
			"yandexvideo":              "Mozilla/5.0 (compatible; YandexVideo/3.0; +http://yandex.com/bots)",
			"yandexvideoparser":        "Mozilla/5.0 (compatible; YandexVideoParser/1.0; +http://yandex.com/bots)",
			"yandexmedia":              "Mozilla/5.0 (compatible; YandexMedia/3.0; +http://yandex.com/bots)",
			"yandexblogs":              "Mozilla/5.0 (compatible; YandexBlogs/0.99; robot; +http://yandex.com/bots)",
			"yandexfavicons":           "Mozilla/5.0 (compatible; YandexFavicons/1.0; +http://yandex.com/bots)",
			"yandexadnet":              "Mozilla/5.0 (compatible; YandexAdNet/1.0; +http://yandex.com/bots)",
			"yandexdirect":             "Mozilla/5.0 (compatible; YandexDirect/3.0; +http://yandex.com/bots)",
			"baiduspider":              "Mozilla/5.0 (compatible; Baiduspider/2.0; +http://www.baidu.com/search/spider.html)",
			"baiduspider-render":       "Mozilla/5.0 (compatible; Baiduspider-render/2.0; +http://www.baidu.com/search/spider.html)",
			"petalbot":                 "Mozilla/5.0 (compatible;PetalBot;+https://webmaster.petalsearch.com/site/petalbot)",
			"360spider":                "Mozilla/5.0 (Windows NT 6.1; WOW64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/50.0.2661.102 Safari/537.36; 360Spider",
			"sogou web spider":         "Sogou web spider/4.0(+http://www.sogou.com/docs/help/webmasters.htm#07)",
			"seznambot":                "Mozilla/5.0 (compatible; SeznamBot/4.0; +http://napoveda.seznam.cz/seznambot-intro/)",
			"mojeekbot":                "Mozilla/5.0 (compatible; MojeekBot/0.6; +https://www.mojeek.com/bot.html)",
			"qwantbot":                 "Mozilla/5.0 (compatible; Qwantbot/1.0_800166; +https://help.qwant.com/bot/)",
			"coccocbot-web":            "Mozilla/5.0 (compatible; coccocbot-web/1.0; +http://help.coccoc.com/searchengine)",
			"coccocbot-image":          "Mozilla/5.0 (compatible; coccocbot-image/1.0; +http://help.coccoc.com/searchengine)",
			"compatible; yeti":         "Mozilla/5.0 (compatible; Yeti/1.1; +http://naver.me/bot)",
			"gptbot":                   "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; GPTBot/1.4; +https://openai.com/gptbot",
			"oai-searchbot":            "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36; compatible; OAI-SearchBot/1.4; +https://openai.com/searchbot",
			"claudebot":                "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; ClaudeBot/1.0; +claudebot@anthropic.com)",
			"claude-searchbot":         "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; Claude-SearchBot/1.0; +https://www.anthropic.com)",
			"perplexitybot":            "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; PerplexityBot/1.0; +https://perplexity.ai/perplexitybot)",
			"meta-externalagent":       "meta-externalagent/1.1",
			"meta-externalads":         "meta-externalads/1.1",
			"meta-webindexer":          "meta-webindexer/1.1 (+https://developers.facebook.com/docs/sharing/webmasters/crawler)",
			"amazonbot":                "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; Amazonbot/0.1) Chrome/141.0.7390.122 Safari/537.36",
			"amzn-searchbot":           "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; Amzn-SearchBot/0.1) Chrome/141.0.7390.122 Safari/537.36",
			"ccbot":                    "CCBot/2.0 (https://commoncrawl.org/faq/)",
			"bytespider":               "Mozilla/5.0 (Linux; Android 5.0) AppleWebKit/537.36 (KHTML, like Gecko) Mobile Safari/537.36 (compatible; Bytespider; spider-feedback@bytedance.com)",
			"tiktokspider":             "Mozilla/5.0 (Linux; Android 5.0) AppleWebKit/537.36 (KHTML, like Gecko) Mobile Safari/537.36 (compatible; TikTokSpider; ttspider-feedback@tiktok.com)",
			"ahrefsbot":                "Mozilla/5.0 (compatible; AhrefsBot/7.0; +http://ahrefs.com/robot/)",
			"semrushbot":               "Mozilla/5.0 (compatible; SemrushBot/7~bl; +http://www.semrush.com/bot.html)",
			"dotbot":                   "Mozilla/5.0 (compatible; DotBot/1.2; +https://opensiteexplorer.org/dotbot; help@moz.com)",
			"mj12bot":                  "Mozilla/5.0 (compatible; MJ12bot/v1.4.8; http://mj12bot.com/)",
			"dataforseobot":            "Mozilla/5.0 (compatible; DataForSeoBot/1.0; +https://dataforseo.com/dataforseo-bot)",
			"blexbot":                  "Mozilla/5.0 (compatible; BLEXBot/1.0; +http://webmeup-crawler.com/)",
			"serpstatbot":              "serpstatbot/1.0 (advanced backlink tracking bot; curl/7.58.0; http://serpstatbot.com/; abuse@serpstatbot.com)",
			"barkrowler":               "Barkrowler/0.9 (+http://www.exensa.com/crawl)",
		}},
		"scanner": {scannerNames, map[string]string{
			"zgrab":                 "Mozilla/5.0 zgrab/0.x",
			"masscan":               "masscan/1.3 (https://github.com/robertdavidgraham/masscan)",
			"sqlmap":                "sqlmap/1.8.10.1#dev (https://sqlmap.org)",
			"nikto":                 "Mozilla/5.00 (Nikto/2.1.5) (Evasions:None) (Test:Port Check)",
			"wpscan":                "WPScan v3.8.22 (https://wpscan.com/wordpress-security-scanner)",
			"gobuster":              "gobuster/3.1.0",
			"dirbuster-1.0-rc1":     "DirBuster-1.0-RC1 (http://www.owasp.org/index.php/Category:OWASP_DirBuster_Project)",
			"fuzz faster u fool":    "Fuzz Faster U Fool v2.1.0-dev",
			"libredtail-http":       "libredtail-http",
			"nmap scripting engine": "Mozilla/5.0 (compatible; Nmap Scripting Engine; https://nmap.org/book/nse.html)",
			"censysinspect":         "Mozilla/5.0 (compatible; CensysInspect/1.1; +https://about.censys.io/)",
			"palo alto networks":    "Expanse, a Palo Alto Networks company, searches across the global IPv4 space multiple times per day to identify customers' presences on the Internet.",
			"nuclei - open-source":  "Nuclei - Open-source project (github.com/projectdiscovery/nuclei)",
			"httpx - open-source":   "httpx - Open-source project (github.com/projectdiscovery/httpx)",
		}},
	} {
		if len(tc.names) != len(tc.uas) {
			t.Errorf("%d %s names and %d User-Agents", len(tc.names), visitor, len(tc.uas))
		}
		for _, name := range tc.names {
			ua := tc.uas[name]
			if !namesOne(strings.ToLower(ua), []string{name}) {
				t.Errorf("%q does not name %s", ua, name)
			}
			if got, lane := crawlerLane(ua); got != visitor || !lane {
				t.Errorf("crawlerLane(%q) = %s, %v, want %s in the lane", ua, got, lane, visitor)
			}
		}
	}
}

// A listed name inside a longer word names nobody.
func TestCrawlerLaneWholeNames(t *testing.T) {
	const joins = "abcdefghijklmnopqrstuvwxyz0123456789-_.@"
	for _, name := range append(append([]string{}, crawlerNames...), scannerNames...) {
		for _, c := range joins {
			for _, word := range []string{string(c) + name, name + string(c), string(c) + name + string(c)} {
				for _, format := range []string{"%s", "%s/1.0", "Mozilla/5.0 (compatible; %s; +https://example.com)", "Shop/2.0 (%s) okhttp/4.12.0"} {
					ua := fmt.Sprintf(format, word)
					if _, lane := crawlerLane(ua); lane {
						t.Errorf("crawlerLane(%q) is in the lane", ua)
					}
				}
			}
		}
		if _, lane := crawlerLane("x" + name + " " + name); !lane {
			t.Errorf("%s is missed after a longer word", name)
		}
	}
}

// Everyone else is out, whatever their name or device holds.
func TestCrawlerLaneOutsiders(t *testing.T) {
	const android = "Mozilla/5.0 (Linux; Android 6.0; %s) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/78.0.3904.96 Mobile Safari/537.36"
	phone := func(model string) string { return fmt.Sprintf(android, model) }
	for visitor, uas := range map[string][]string{
		"empty": {""},
		"browser": {
			chromeUA, phone("SM-G991B"),
			"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15",
			"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0",
			"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; MicrosoftPreview/2.0; +https://aka.ms/MicrosoftPreview) Chrome/141.0.7390.122 Safari/537.36",
			// Naver's app on a phone.
			"Mozilla/5.0 (Linux; Android 14; SM-S918N; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/129.0.0.0 Mobile Safari/537.36 NAVER(inapp; search; 2000; 12.9.4)",
		},
		"tool": {
			"curl/8.7.1", "okhttp/4.12.0", "axios/1.7.2", "python-requests/2.32.3", "Go-http-client/2.0", "Java/21.0.4",
			"Slackbot 1.0 (+https://api.slack.com/robots) okhttp/4.12.0",
			"LinkedInBot/1.0 (compatible; Mozilla/5.0; Apache-HttpClient +http://www.linkedin.com)",
		},
		"other": {
			"Mozilla/5.0 (Windows NT 6.1; WOW64) AppleWebKit/534+ (KHTML, like Gecko) BingPreview/1.0b",
			"ShopApp/3.1 (iPhone)", "WhatsApp/2.24.20.89 A", "GuzzleHttp/7",
			"Stripe/1.0 (+https://stripe.com/docs/webhooks)", "GitHub-Hookshot/a1b2c3d", "Shopify-Captain-Hook", "Discord-Interactions/1.0 (+https://discord.com)",
			"facebookexternalua", "APIs-Google (+https://developers.google.com/webmasters/APIs-Google.html)",
			"meta-externalfetcher/1.1", "Amazon-Route53-Health-Check-Service (ref b0eb04d5; report http://amzn.to/1vsZADi)",
			"Site24x7", "Yeti/3.0 (iPhone)",
			"Mozilla/5.0 (compatible; Claude-User/1.0; +Claude-User@anthropic.com)",
			"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; Perplexity-User/1.0; +https://perplexity.ai/perplexity-user)",
			// Too long to read, whatever it says.
			googlebotUA + strings.Repeat(" ", maxLaneUA), strings.Repeat("a ", 1<<18),
		},
		// UAFamily's guess is wrong or unsure about all of these.
		"possible crawler": {
			// Phones, in-app browsers, a TV and a bank's desktop build.
			phone("CUBOT X30"), phone("CUBOT_NOTE_S"), phone("M BOT 551 Build/MRA58K"), phone("VR BOT 552 PLUS"),
			phone("IDbot553 Build/MRA58K"), phone("XBot_Senior Build/O11019"), phone("C Bot Tab 70"), phone("POWER BOT Build/MRA58K"),
			"Mozilla/5.0 (Linux; Android 5.1; S550 Pro Build/LMY47D; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/74.0.3729.157 Mobile Safari/537.36 Instagram 94.0.0.22.116 Android (22/5.1; 320dpi; 720x1280; CUBOT/CUBOT; S550 Pro; S550_Pro; mt6735; it_IT)",
			"Mozilla/5.0 (Linux; Andr0id 9; ATV R1) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/77.0.3865.120 Safari/537.36 OPR/46.0.2207.0 HbbTV/1.5.1 (+DRM;BOTECH;ATV R1;Demo 1.0;TVs;) FVC/5.0 (BOTECH;TVs;)",
			"Mozilla/5.0 (Windows NT 6.1; WOW64; Trident/7.0; Banca Caboto s.p.a.; rv:11.0) like Gecko",
			"Mozilla/5.0 (Linux; Android 5.1.1; SM-T285 Build/LMY47V) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/71.0.3578.99 Safari/537.36 YandexSearch/8.50 YandexSearchBrowser/8.50",
			"Mozilla/5.0 (Linux; arm_64; Android 11; IN2010) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/90.0.4430.216 BroPP/1.0 SA/3 YaSearchBrowser/21.53.1 YaApp_Android/21.53.1 ru.yandex.searchplugin/21.53.210503023 (OnePlus IN2010; Android 11) Mobile Safari/537.36",
			// Libraries, apps and webhook senders.
			"Boto3/1.17.18 Python/3.8.5 Darwin/19.6.0 Botocore/1.20.18", "Hubot/13.1.4", "LineBotWebhook/2.0",
			"Slackbot 1.0 (+https://api.slack.com/robots)", "Microsoft-SkypeBotApi (Microsoft-BotFramework/3.0)",
			"SupportBot/4.1 CFNetwork/1494.0.7 Darwin/23.4.0", "Yandex.Music/2019-11-01.trunk.5885661",
			"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) DeskBot/1.2.0 Chrome/128.0.6613.36 Electron/32.0.1 Safari/537.36",
			// Uptime and performance monitors.
			"Better Stack Better Uptime Bot Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36",
			"Better Uptime Bot Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/74.0.3729.169 Safari/537.36",
			"HetrixTools Uptime Monitoring Bot. https://hetrix.tools/uptime-monitoring-bot.html",
			"Pingdom.com_bot_version_1.4_(http://www.pingdom.com/)",
			"Mozilla/5.0+(compatible; UptimeRobot/2.0; http://www.uptimerobot.com/)",
			"Mozilla/5.0 (Windows NT 6.2; WOW64) AppleWebKit/537.4 (KHTML, like Gecko) Chrome/98 Safari/537.4 (StatusCake)",
			"Mozilla/5.0 (Linux; Android 11; moto g power (2022)) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Mobile Safari/537.36 Chrome-Lighthouse",
			// Link previews. The first is iMessage, on the person's own device.
			"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_11_1) AppleWebKit/601.2.4 (KHTML, like Gecko) Version/9.0.1 Safari/601.2.4 facebookexternalhit/1.1 Facebot Twitterbot/1.0",
			"facebookexternalhit/1.1 (+http://www.facebook.com/externalhit_uatext.php)",
			"Twitterbot/1.0",
			"Mozilla/5.0 (compatible; Pinterestbot/1.0; +http://www.pinterest.com/bot.html)",
			"Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)",
			"TelegramBot (like TwitterBot)",
			"Mozilla/5.0 (compatible; redditbot/1.0; +http://www.reddit.com/feedback)",
			"Slackbot-LinkExpanding 1.0 (+https://api.slack.com/robots)",
			// One person's request, and crawls a site's owner starts.
			"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; Google-CloudVertexBot; +https://cloud.google.com/enterprise-search) Chrome/141.0.7390.122 Safari/537.36",
			"Mozilla/5.0 (compatible; YaDirectFetcher/1.0; Dyatel; +http://yandex.com/bots)",
			"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; ChatGPT-User/1.0; +https://openai.com/bot",
			"Mozilla/5.0 (compatible; SiteAuditBot/0.97; +http://www.semrush.com/bot.html)",
			"rogerbot/1.2 (http://moz.com/help/pro/what-is-rogerbot-, rogerbot-crawler@moz.com)",
			// A real crawler that is not listed is an ordinary visitor too.
			"Mozilla/5.0 (compatible; Timpibot/0.9; +http://www.timpi.io)",
		},
		"possible scanner": {"OpenMap/1.0 okhttp/4.12.0", "python-httpx/0.28.1", "httpx.rb/1.4.0", phone("Expanse 5")},
	} {
		for _, ua := range uas {
			if got, lane := crawlerLane(ua); got != visitor || lane {
				t.Errorf("crawlerLane(%.120q) = %s, %v, want %s outside the lane", ua, got, lane, visitor)
			}
		}
	}
}

// The lane starts at half full by count: 2 of 3 and 3 of 5, not 1 and 2.
func TestCrawlerLaneOddPools(t *testing.T) {
	for limit, half := range map[int64]int{3: 2, 5: 3} {
		for held := range int(limit) {
			t.Run(fmt.Sprintf("%d of %d", held, limit), func(t *testing.T) {
				e, _ := laneEdge(t, limit) // the lane holds 1
				if held > 0 {
					admitN(t, e, "dest", 1, 0, googlebotUA)
					admitN(t, e, "dest", held-1, 10, chromeUA)
				}
				rel, ok := e.backhaulAdmit(httptest.NewRecorder(), laneRequest(1, googlebotUA), "192.0.2.5", "dest")
				if ok != (held < half) {
					t.Fatalf("admitted %v", ok)
				}
				if ok {
					rel()
				}
			})
		}
	}
}

// A visitor chooses the host under a wildcard route, so neither log line
// repeats one that is not shaped like a hostname, and a line the throttle
// drops is not built.
func TestCrawlerLaneLogHost(t *testing.T) {
	for host, want := range map[string]string{
		"shop.example.com":                          "shop.example.com",
		strings.Repeat("a", 5000) + ".example.com":  "(invalid host)",
		"x refused by y.example.com":                "(invalid host)",
		strings.Repeat("a.", 200) + "a.example.com": "(invalid host)",
	} {
		t.Setenv(fairShareEnv, "observe")
		t.Setenv(crawlerLaneEnv, "observe")
		e, _, _ := hopEdge(t, "annie")
		backhaulCap(t, 4)
		buf := captureLog(t)
		for range 3 {
			r := laneRequest(0, googlebotUA)
			r.Host = host
			rel, ok := e.backhaulAdmit(httptest.NewRecorder(), r, "192.0.2.5", "dest")
			if !ok {
				t.Fatal("observe refused")
			}
			t.Cleanup(rel)
		}
		if got := strings.Count(buf.String(), "would refuse the request for "+want+", visitor type"); got != 2 {
			t.Errorf("host %.40q: %d lines name %s, want both: %.600s", host, got, want, buf.String())
		}
	}
	e := new(Edge)
	built := 0
	for range 10 {
		e.logThrottledFunc("k", func() string { built++; return "m" })
	}
	if built != 1 {
		t.Fatalf("built %d messages for one line", built)
	}
}

func TestCrawlerLaneLimit(t *testing.T) {
	for limit, want := range map[int64]int64{256: 64, 64: 16, 8: 2, 5: 1, 4: 1, 3: 1, 1: 1} {
		if got := crawlerLaneLimit(limit); got != want {
			t.Errorf("crawlerLaneLimit(%d) = %d, want %d", limit, got, want)
		}
	}
}

// Unset observes, whatever the other two limiters are set to, and only
// enforce refuses.
func TestCrawlerLaneSetting(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  RateMode
	}{{"", RateObserve}, {"off", RateOff}, {"observe", RateObserve}, {"enforce", RateEnforce}, {"ENFORCE", RateObserve}} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("CARLOS_RATE_LIMIT", "enforce")
			t.Setenv(fairShareEnv, "off")
			t.Setenv(crawlerLaneEnv, tc.value)
			if tc.value == "" {
				os.Unsetenv(crawlerLaneEnv)
			}
			buf := captureLog(t)
			e, _, _ := hopEdge(t, "annie")
			if e.crawlerLane != tc.want || strings.Contains(buf.String(), crawlerLaneEnv) != (tc.value == "ENFORCE") {
				t.Fatalf("mode %v, want %v, log %q", e.crawlerLane, tc.want, buf.String())
			}
			backhaulCap(t, 8) // busy from 4, the lane holds 2
			for i := range 5 {
				rel, ok := e.backhaulAdmit(httptest.NewRecorder(), laneRequest(i, googlebotUA), "192.0.2.5", "dest")
				if want := i < 4 || tc.want != RateEnforce; ok != want {
					t.Fatalf("crawler %d: admitted %v, want %v", i, ok, want)
				}
				if ok {
					t.Cleanup(rel)
				}
			}
			var want metrics.BackhaulPoolCounts
			switch tc.want {
			case RateObserve:
				want.CrawlerLaneWouldRefuse = 1
			case RateEnforce:
				want.CrawlerLane = 1
			}
			if got := e.BackhaulSheds(); got.ByBox["dest"].Requests != want || got.FairShare+got.Requests+got.Streams != 0 {
				t.Fatalf("counts %+v, want %+v and no totals", got, want)
			}
			if held, want := laneHeld(e, "dest"), int64(5); tc.want == RateObserve && held != want {
				t.Fatalf("observe holds %d lane places, want %d", held, want)
			}
		})
	}
}

// laneRequest is a request from address i of a documentation range.
func laneRequest(i int, ua string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	r.RemoteAddr = fmt.Sprintf("198.51.100.%d:40000", i+1)
	r.Header.Set("User-Agent", ua)
	return r
}

func laneHeld(e *Edge, box string) int64 {
	p := e.requestPool().forBox(box)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lane
}

// laneEdge is an edge from New with the lane enforced and the fair share
// observing, over a request pool of limit slots.
func laneEdge(t *testing.T, limit int64) (*Edge, *homeMap) {
	t.Helper()
	t.Setenv("CARLOS_RATE_LIMIT", "observe")
	t.Setenv(fairShareEnv, "observe")
	t.Setenv(crawlerLaneEnv, "enforce")
	e, m, _ := hopEdge(t, "annie")
	backhaulCap(t, limit)
	return e, m
}

func admitN(t *testing.T, e *Edge, box string, n, from int, ua string) []func() {
	t.Helper()
	var rels []func()
	for i := range n {
		rel, ok := e.backhaulAdmit(httptest.NewRecorder(), laneRequest(from+i, ua), "192.0.2.5", box)
		if !ok {
			t.Fatalf("%q request %d refused", ua, i)
		}
		t.Cleanup(rel)
		rels = append(rels, rel)
	}
	return rels
}

// Below half full there is no lane limit. From half full the lane's total
// over all addresses is limited, and nobody else is.
func TestCrawlerLaneAggregate(t *testing.T) {
	e, _ := laneEdge(t, 16) // busy from 8, the lane holds 4
	buf := captureLog(t)
	bots := admitN(t, e, "dest", 7, 0, googlebotUA)
	admitN(t, e, "dest", 1, 50, chromeUA)
	w := httptest.NewRecorder()
	if _, ok := e.backhaulAdmit(w, laneRequest(20, googlebotUA), "192.0.2.5", "dest"); ok || w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("a new crawler address over the lane: %v %d %v", ok, w.Code, w.Header())
	}
	if n := poolCount(&e.backhaulInflight, "dest"); n != 8 || laneHeld(e, "dest") != 7 || e.requestPool().forBox("dest").Held("198.51.100.21/32") != 0 {
		t.Fatalf("the refused crawler left something held: pool %d, lane %d", n, laneHeld(e, "dest"))
	}
	// Another destination has its own lane.
	admitN(t, e, "elsewhere", 1, 20, googlebotUA)
	// Visitors outside the lane are not affected by it.
	for i, ua := range []string{chromeUA, "curl/8.7.1", "okhttp/4.12.0", "", "UptimeRobot/2.0"} {
		admitN(t, e, "dest", 1, 60+i, ua)
	}
	// At 13 in use the lane holds 7. It has room again only below 4.
	for i := range 3 {
		bots[i]()
		if _, ok := e.backhaulAdmit(httptest.NewRecorder(), laneRequest(21, googlebotUA), "192.0.2.5", "dest"); ok {
			t.Fatalf("admitted with %d in the lane", laneHeld(e, "dest"))
		}
	}
	bots[3]()
	admitN(t, e, "dest", 1, 22, googlebotUA)
	line := buf.String()
	for _, want := range []string{"backhaul to dest ", "8 of 16 slots", "crawlers hold 7", "refused the request for example.com", "visitor type crawler", "client 198.51.100.21/32", "crawler limit 4"} {
		if !strings.Contains(line, want) {
			t.Errorf("log lacks %q: %s", want, line)
		}
	}
	if strings.Contains(line, "Googlebot") {
		t.Errorf("the raw User-Agent was logged: %s", line)
	}
	if n := strings.Count(line, "occurrence #"); n != 1 {
		t.Errorf("%d lines, want one throttled line: %s", n, line)
	}
}

// A full pool is a 503 for a crawler too, and is not counted as the lane's.
func TestCrawlerLaneFullPoolIs503(t *testing.T) {
	e, _ := laneEdge(t, 4)
	admitN(t, e, "dest", 2, 0, googlebotUA)
	admitN(t, e, "dest", 2, 10, chromeUA)
	w := httptest.NewRecorder()
	if _, ok := e.backhaulAdmit(w, laneRequest(5, googlebotUA), "192.0.2.5", "dest"); ok || w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "2" {
		t.Fatalf("full pool: %v %d %v", ok, w.Code, w.Header())
	}
	if got := e.BackhaulSheds().ByBox["dest"].Requests; got != (metrics.BackhaulPoolCounts{Cap: 1}) {
		t.Fatalf("counts %+v", got)
	}
}

// A door call and a request from a fleet tunnel take no part. An address
// with no usable prefix has no share, but counts in the lane.
func TestCrawlerLaneExemptions(t *testing.T) {
	e, _ := laneEdge(t, 4)
	r := laneRequest(0, googlebotUA)
	if v := e.backhaulVisitor(r); !v.lane {
		t.Fatal("a crawler is not in the lane")
	}
	door := r.WithContext(context.WithValue(r.Context(), doorCallerKey{}, doorCaller{Account: "abc", App: "shop"}))
	if v := e.backhaulVisitor(door); v.lane || v.key != "" {
		t.Fatalf("door call: %+v", v)
	}
	saved := fromTunnel
	t.Cleanup(func() { fromTunnel = saved })
	fromTunnel = func(context.Context) bool { return true }
	if v := e.backhaulVisitor(r); v.lane || v.key != "" {
		t.Fatalf("tunnel request: %+v", v)
	}
	fromTunnel = saved
	r.RemoteAddr = "unknown"
	if v := e.backhaulVisitor(r); !v.lane || v.key != "" || v.client != "unknown" {
		t.Fatalf("no address: %+v", v)
	}
	r.Host = "example.com:8443"
	if v := e.backhaulVisitor(r); v.host != "example.com" {
		t.Fatalf("host %q", v.host)
	}
}

// One crawler over both limits, in every pair of modes: a refusal is counted
// once, for the rule that refused, and a would-refuse only for a request
// that was let through. The lane does not depend on the share being on.
func TestCrawlerLaneAndFairShareModes(t *testing.T) {
	type counts = metrics.BackhaulPoolCounts
	for _, tc := range []struct {
		share, lane string
		want        counts
	}{
		{"off", "off", counts{}},
		{"off", "observe", counts{CrawlerLaneWouldRefuse: 1}},
		{"off", "enforce", counts{CrawlerLane: 1}},
		{"observe", "off", counts{WouldRefuse: 1}},
		{"observe", "observe", counts{WouldRefuse: 1, CrawlerLaneWouldRefuse: 1}},
		{"observe", "enforce", counts{CrawlerLane: 1}},
		{"enforce", "off", counts{FairShare: 1}},
		{"enforce", "observe", counts{FairShare: 1}},
		{"enforce", "enforce", counts{FairShare: 1}},
	} {
		t.Run(tc.share+"/"+tc.lane, func(t *testing.T) {
			t.Setenv(fairShareEnv, tc.share)
			t.Setenv(crawlerLaneEnv, tc.lane)
			e, _, _ := hopEdge(t, "annie")
			backhaulCap(t, 8)
			buf := captureLog(t)
			var rels []func()
			for i := range 5 {
				rel, ok := e.backhaulAdmit(httptest.NewRecorder(), laneRequest(0, googlebotUA), "192.0.2.5", "dest")
				if want := i < 4 || tc.want.FairShare+tc.want.CrawlerLane == 0; ok != want {
					t.Fatalf("request %d: admitted %v", i, ok)
				}
				if ok {
					rels = append(rels, rel)
				}
			}
			if got := e.BackhaulSheds().ByBox["dest"].Requests; got != tc.want {
				t.Fatalf("counts %+v, want %+v", got, tc.want)
			}
			share := e.requestPool().forBox("dest")
			if tc.share != "off" && share.Held("198.51.100.1/32") != len(rels) || tc.lane != "off" && laneHeld(e, "dest") != int64(len(rels)) {
				t.Fatalf("%d admitted, share %d, lane %d", len(rels), share.Held("198.51.100.1/32"), laneHeld(e, "dest"))
			}
			if strings.Contains(buf.String(), " and client ") {
				for _, want := range []string{"the request for example.com, visitor type crawler (fair share 2)", "client 198.51.100.1/32 holds 4"} {
					if !strings.Contains(buf.String(), want) {
						t.Errorf("fair-share line lacks %q: %s", want, buf.String())
					}
				}
			}
			for _, rel := range rels {
				rel()
				rel()
			}
			if poolCount(&e.backhaulInflight, "dest") != 0 || laneHeld(e, "dest") != 0 || share.Held("198.51.100.1/32") != 0 {
				t.Fatal("something is still held after every release")
			}
			if tc.share == "observe" && tc.lane == "enforce" {
				// The share only observes, so an ordinary visitor over it is
				// still let through.
				admitN(t, e, "dest", 2, 0, chromeUA)
				for range 5 {
					admitN(t, e, "dest", 1, 0, chromeUA)
				}
			}
		})
	}
}

// Contention: at the barrier the lane count is the lane's holders, and after
// the releases every count is zero. Run under -race.
func TestCrawlerLaneUnderContention(t *testing.T) {
	const limit, attempts, rounds = 16, 48, 25
	e, _ := laneEdge(t, limit)
	for round := range rounds {
		rels := make([]func(), attempts)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range attempts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				ua := googlebotUA
				if i%3 == 0 {
					ua = chromeUA
				}
				if rel, ok := e.backhaulAdmit(httptest.NewRecorder(), laneRequest(i, ua), "192.0.2.5", "dest"); ok {
					rels[i] = rel
				}
			}()
		}
		close(start)
		wg.Wait()
		var held, lane int64
		for i, rel := range rels {
			if rel != nil {
				held++
				if i%3 != 0 {
					lane++
				}
			}
		}
		if got := laneHeld(e, "dest"); got != lane || poolCount(&e.backhaulInflight, "dest") != held || held > limit || lane > limit/2 {
			t.Fatalf("round %d: lane %d with %d holders, pool %d with %d", round, got, lane, poolCount(&e.backhaulInflight, "dest"), held)
		}
		for _, rel := range rels {
			if rel == nil {
				continue
			}
			for range 2 {
				wg.Add(1)
				go func() { defer wg.Done(); rel() }()
			}
		}
		wg.Wait()
		if laneHeld(e, "dest") != 0 || poolCount(&e.backhaulInflight, "dest") != 0 {
			t.Fatalf("round %d: lane %d, pool %d after every release", round, laneHeld(e, "dest"), poolCount(&e.backhaulInflight, "dest"))
		}
	}
}

// The queued-read path: a crawler that waited for a slot is refused by the
// lane at the head of the queue, holding nothing, and the read behind it is
// served. One that finds room in the lane keeps its place until release.
func TestCrawlerLaneQueuedRead(t *testing.T) {
	e, _ := laneEdge(t, 4) // busy from 2, the lane holds 1
	entered := make(chan struct{}, 4)
	e.queueEntered = func() { entered <- struct{}{} }
	bots := admitN(t, e, "dest", 2, 0, googlebotUA)
	others := admitN(t, e, "dest", 2, 10, chromeUA)
	queue := func(i int, ua string) <-chan queueGrant {
		done := make(chan queueGrant, 1)
		v := e.backhaulVisitor(laneRequest(i, ua))
		go func() { done <- e.reserveRead(t.Context(), "dest", v, nil) }()
		waitQueue(t, entered)
		return done
	}
	bot, browser := queue(5, googlebotUA), queue(15, chromeUA)
	others[0]()
	if g := waitQueue(t, bot); g.result != queueShare || g.release != nil {
		t.Fatalf("queued crawler over the lane: %+v", g)
	}
	g := waitQueue(t, browser)
	if g.release == nil {
		t.Fatalf("the browser behind it: %+v", g)
	}
	if got := e.BackhaulSheds().ByBox["dest"].Requests; got != (metrics.BackhaulPoolCounts{CrawlerLane: 1}) {
		t.Fatalf("counts %+v", got)
	}
	if laneHeld(e, "dest") != 2 || poolCount(&e.backhaulInflight, "dest") != 4 {
		t.Fatalf("lane %d, pool %d, want 2 and 4", laneHeld(e, "dest"), poolCount(&e.backhaulInflight, "dest"))
	}
	g.release()

	// With the lane down to one, the crawler that takes that place from the
	// queue counts until its own release.
	bots[0]()
	admitN(t, e, "dest", 2, 20, chromeUA)
	bot = queue(6, googlebotUA)
	bots[1]()
	g = waitQueue(t, bot)
	if g.release == nil || laneHeld(e, "dest") != 1 {
		t.Fatalf("queued crawler with room in the lane: %+v, lane %d", g, laneHeld(e, "dest"))
	}
	g.release()
	g.release()
	if laneHeld(e, "dest") != 0 {
		t.Fatalf("lane %d after every release", laneHeld(e, "dest"))
	}
}

// blockedLog is a log writer that never returns until released.
type blockedLog struct{ entered, release chan struct{} }

func (b blockedLog) Write(p []byte) (int, error) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	<-b.release
	return len(p), nil
}

// A log that blocks on the line about one read must not hold up the queue:
// the read behind it still gets the free slot. For both rules, refusing and
// observing, at the head of the queue and on arrival at an empty one.
func TestQueueMovesWhileTheLogBlocks(t *testing.T) {
	for _, tc := range []struct {
		name        string
		share, lane RateMode
		ua          string
	}{
		{"lane refuses", RateOff, RateEnforce, googlebotUA},
		{"lane observes", RateOff, RateObserve, googlebotUA},
		{"share refuses", RateEnforce, RateOff, chromeUA},
		{"share observes", RateObserve, RateOff, chromeUA},
	} {
		for _, arrival := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s arrival=%v", tc.name, arrival), func(t *testing.T) {
				backhaulCap(t, 8) // both rules start at 4, and allow 2
				e := &Edge{backhaulFairShare: &tc.share, crawlerLane: tc.lane}
				entered := make(chan struct{}, 4)
				e.queueEntered = func() { entered <- struct{}{} }
				over := e.backhaulVisitor(laneRequest(0, tc.ua))
				for range 2 {
					if _, ok, _ := e.backhaulAcquire("home", over); !ok {
						t.Fatal("no slot")
					}
				}
				n := 6
				if arrival {
					n = 4
				}
				slots := queueSlots(t, e, "home", n)
				read := func(v hopVisitor) <-chan queueGrant {
					done := make(chan queueGrant, 1)
					go func() { done <- e.reserveRead(t.Context(), "home", v, nil) }()
					return done
				}
				w := blockedLog{make(chan struct{}, 1), make(chan struct{})}
				prev := log.Writer()
				log.SetOutput(w)
				unblock := sync.OnceFunc(func() { close(w.release) })
				t.Cleanup(func() { unblock(); log.SetOutput(prev) })

				first := read(over)
				var behind <-chan queueGrant
				if arrival {
					waitQueue(t, w.entered)
					behind = read(e.backhaulVisitor(laneRequest(9, chromeUA)))
				} else {
					waitQueue(t, entered)
					behind = read(e.backhaulVisitor(laneRequest(9, chromeUA)))
					waitQueue(t, entered)
					slots[0]()
					slots[1]()
					waitQueue(t, w.entered)
				}
				if g := waitQueue(t, behind); g.release == nil {
					t.Fatalf("the read behind: %+v", g)
				}
				unblock()
				refuses := tc.share == RateEnforce || tc.lane == RateEnforce
				if g := waitQueue(t, first); (g.result == queueShare) != refuses || (g.release == nil) != refuses {
					t.Fatalf("the read over the limit: %+v", g)
				}
			})
		}
	}
}

// queueStatsShare is how many reads box's queue refused with a 429.
func queueStatsShare(e *Edge, box string) int {
	q := &e.requestPool().forBox(box).queue
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.stats.share
}

// With the lane enforced, crawlers from any addresses hold at most a quarter
// of a box's waiting places. The next one gets the 429 at once, counted once
// as the lane's, while a browser still gets a place. One that leaves the
// queue frees its place. Observe and off have no such limit.
func TestCrawlerLaneQueuePlaces(t *testing.T) {
	for _, mode := range []string{"enforce", "observe", "off"} {
		t.Run(mode, func(t *testing.T) {
			e, m := laneEdge(t, 4)
			switch mode {
			case "observe":
				e.crawlerLane = RateObserve
			case "off":
				e.crawlerLane = RateOff
			}
			rec, eip := fakeHomeEdge(t, nil)
			putJSON(t, m.s, "control/edges/betty.json", fmt.Sprintf(
				`{"v":1,"box":"betty","eip":%q,"hosts":{"example.com":{"role":"home","account":"abc","app":"shop"}}}`, eip))
			refreshHomeMap(t, m)
			entered := make(chan struct{}, 64)
			e.queueEntered = func() { entered <- struct{}{} }
			admitN(t, e, "betty", 4, 100, chromeUA)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var pending []<-chan queueGrant
			queue := func(ctx context.Context, i int, ua string) <-chan queueGrant {
				t.Helper()
				done := make(chan queueGrant, 1)
				v := e.backhaulVisitor(laneRequest(i, ua))
				go func() { done <- e.reserveRead(ctx, "betty", v, nil) }()
				select {
				case <-entered:
				case g := <-done:
					t.Fatalf("%q read %d got no place: %+v", ua, i, g)
				case <-time.After(5 * time.Second):
					t.Fatalf("%q read %d stuck", ua, i)
				}
				pending = append(pending, done)
				return done
			}
			firstCtx, leave := context.WithCancel(ctx)
			defer leave()
			first := queue(firstCtx, 0, googlebotUA)
			for i := range 15 {
				queue(ctx, 1+i, googlebotUA)
			}
			if mode != "enforce" {
				queue(ctx, 16, googlebotUA)
				queue(ctx, 17, googlebotUA)
			} else {
				w := httptest.NewRecorder()
				done := make(chan struct{})
				r := laneRequest(16, googlebotUA).WithContext(ctx)
				go func() { defer close(done); e.ServeHTTP(w, r) }()
				select {
				case <-done:
				case <-entered:
					t.Fatal("a 17th crawler got a waiting place")
				case <-time.After(5 * time.Second):
					t.Fatal("the 17th crawler is stuck")
				}
				if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" || rec.get().n != 0 {
					t.Fatalf("the 17th crawler: %d %v, home calls %d", w.Code, w.Header(), rec.get().n)
				}
				if n := queueStatsShare(e, "betty"); n != 1 {
					t.Fatalf("queue stats count %d, want 1", n)
				}
			}
			queue(ctx, 50, chromeUA)
			if mode == "enforce" {
				leave()
				if g := waitQueue(t, first); g.result != queueCancelled {
					t.Fatalf("the crawler that left: %+v", g)
				}
				pending = pending[1:]
				queue(ctx, 18, googlebotUA)
			}
			got := e.BackhaulSheds()
			want := metrics.BackhaulPoolCounts{}
			if mode == "enforce" {
				want.CrawlerLane = 1
			}
			if got.ByBox["betty"].Requests != want || got.FairShare+got.Requests != 0 {
				t.Fatalf("counts %+v, want %+v", got, want)
			}
			cancel()
			for _, done := range pending {
				if g := waitQueue(t, done); g.result != queueCancelled {
					t.Fatalf("withdrawn: %+v", g)
				}
			}
			if e.queueWaiting.Load() != 0 {
				t.Fatal("waiting count leaked")
			}
		})
	}
}

// One crawler address over both queue limits is counted once, for the fair
// share, which is checked first.
func TestCrawlerLaneQueueShareFirst(t *testing.T) {
	e, entered := queueScene(t)
	e.rateMode, e.crawlerLane = RateEnforce, RateEnforce
	queueSlots(t, e, "home", 64)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	v := e.backhaulVisitor(laneRequest(0, googlebotUA))
	var pending []<-chan queueGrant
	for range 16 {
		done := make(chan queueGrant, 1)
		go func() { done <- e.reserveRead(ctx, "home", v, nil) }()
		waitQueue(t, entered)
		pending = append(pending, done)
	}
	if g := e.reserveRead(ctx, "home", v, nil); g.result != queueShare {
		t.Fatalf("17th read: %+v", g)
	}
	if got := e.BackhaulSheds().ByBox["home"].Requests; got != (metrics.BackhaulPoolCounts{FairShare: 1}) || queueStatsShare(e, "home") != 1 {
		t.Fatalf("counts %+v, queue %d", got, queueStatsShare(e, "home"))
	}
	cancel()
	for _, done := range pending {
		waitQueue(t, done)
	}
}

// Expired crawler tickets free their places: the next busy spell starts with
// the lane's quarter of the queue empty.
func TestCrawlerLaneQueueExpiry(t *testing.T) {
	backhaulCap(t, 4)
	synctest.Test(t, func(t *testing.T) {
		e := &Edge{crawlerLane: RateEnforce}
		fill := func() (slots []func()) {
			for range 4 {
				rel, ok, _ := e.backhaulAcquire("home", keyed(""))
				if !ok {
					t.Fatal("no slot")
				}
				slots = append(slots, rel)
			}
			return slots
		}
		for spell := range 2 {
			slots := fill()
			results := make(chan queueResult, 17)
			for i := range 17 {
				v := e.backhaulVisitor(laneRequest(i, googlebotUA))
				go func() { results <- e.reserveRead(t.Context(), "home", v, nil).result }()
			}
			synctest.Wait()
			if len(results) != 1 || <-results != queueShare {
				t.Fatalf("spell %d: want one crawler refused and 16 waiting", spell)
			}
			<-time.After(queueLifetime + time.Millisecond)
			synctest.Wait()
			for range 16 {
				if r := <-results; r != queueExpired {
					t.Fatalf("spell %d: result %d, want expired", spell, r)
				}
			}
			for _, rel := range slots {
				rel()
			}
		}
		if got := e.BackhaulSheds().ByBox["home"].Requests; got != (metrics.BackhaulPoolCounts{CrawlerLane: 2}) {
			t.Fatalf("counts %+v", got)
		}
	})
}

// End to end with the edge New builds: ServeHTTP answers a crawler 429 while
// the lane is full, on the queued-read path and on the direct one, and a
// browser still gets the page.
func TestCrawlerLaneServeHTTP(t *testing.T) {
	for _, queue := range []string{"on", "off"} {
		t.Run("queue "+queue, func(t *testing.T) {
			t.Setenv("CARLOS_BACKHAUL_QUEUE", queue)
			e, m := laneEdge(t, 8)
			rec, eip := fakeHomeEdge(t, nil)
			putJSON(t, m.s, "control/edges/betty.json", fmt.Sprintf(
				`{"v":1,"box":"betty","eip":%q,"hosts":{"example.com":{"role":"home","account":"abc","app":"shop"}}}`, eip))
			refreshHomeMap(t, m)
			serve := func(i int, ua string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				e.ServeHTTP(w, laneRequest(i, ua))
				return w
			}
			if w := serve(0, googlebotUA); w.Code != http.StatusOK {
				t.Fatalf("a crawler on a quiet pool: %d", w.Code)
			}
			if laneHeld(e, "betty") != 0 {
				t.Fatal("a finished request still holds its lane place")
			}
			admitN(t, e, "betty", 4, 10, googlebotUA)
			w := serve(1, googlebotUA)
			if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" || w.Header().Get("Cache-Control") != "no-store" || w.Body.String() != rateLimitBody {
				t.Fatalf("a crawler over the lane: %d %v %q", w.Code, w.Header(), w.Body.String())
			}
			if rec.get().n != 1 {
				t.Fatalf("the home saw %d requests, want 1: a refused hop must not dial", rec.get().n)
			}
			if w := serve(2, chromeUA); w.Code != http.StatusOK || w.Body.String() != homeEdgeBody {
				t.Fatalf("a browser while the lane is full: %d %q", w.Code, w.Body.String())
			}
			if poolCount(&e.backhaulInflight, "betty") != 4 || laneHeld(e, "betty") != 4 {
				t.Fatalf("pool %d, lane %d, want the 4 held", poolCount(&e.backhaulInflight, "betty"), laneHeld(e, "betty"))
			}
			if got := e.BackhaulSheds().ByBox["betty"].Requests; got != (metrics.BackhaulPoolCounts{CrawlerLane: 1}) {
				t.Fatalf("counts %+v", got)
			}
		})
	}
}

// A far asset fill takes part, and a refusal settles its flight.
func TestCrawlerLaneFarFill(t *testing.T) {
	t.Setenv(fairShareEnv, "observe")
	t.Setenv(crawlerLaneEnv, "enforce")
	s := newFarScene(t, assetOK(laBody))
	backhaulCap(t, 8)
	admitN(t, s.e, "betty", 4, 0, googlebotUA)
	rec := s.serve(s.req(http.MethodGet, "/assets/app.js", "User-Agent", googlebotUA))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("crawler's fill = %d %v, want 429", rec.Code, rec.Header())
	}
	if s.rec.get().n != 0 || len(s.e.assets.Load().flight.m) != 0 {
		t.Fatalf("home saw %d requests, %d flights left", s.rec.get().n, len(s.e.assets.Load().flight.m))
	}
	if got := s.e.BackhaulSheds().ByBox["betty"].Requests.CrawlerLane; got != 1 {
		t.Fatalf("lane refusals = %d, want 1", got)
	}
	if rec := s.serve(s.req(http.MethodGet, "/assets/app.js", "User-Agent", chromeUA)); rec.Code != http.StatusOK {
		t.Fatalf("browser's fill = %d, want 200", rec.Code)
	}
	if laneHeld(s.e, "betty") != 4 || poolCount(&s.e.backhaulInflight, "betty") != 4 {
		t.Fatalf("lane %d, pool %d, want the 4 held", laneHeld(s.e, "betty"), poolCount(&s.e.backhaulInflight, "betty"))
	}
}

// A 101 gives the lane place back with the request slot, and the stream pool
// has no lane.
func TestCrawlerLaneUpgrade(t *testing.T) {
	e, m := laneEdge(t, 4)
	backhaulStreamCap(t, 4)
	_, eip := fakeHomeEdge(t, wsHome(t, nil))
	homedOn(t, m, "betty", eip, "example.com")
	seen := make(chan int64, 8)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("User-Agent", googlebotUA)
		e.ServeHTTP(w, r)
		seen <- laneHeld(e, "betty")
	}))
	t.Cleanup(front.Close)
	var socks []interface{ Close() error }
	for i := range 3 {
		c, resp := openBackhaulSocket(t, front, "")
		if c == nil {
			t.Fatalf("socket %d: %d", i, resp.StatusCode)
		}
		socks = append(socks, c)
	}
	if laneHeld(e, "betty") != 0 || poolCount(&e.backhaulInflight, "betty") != 0 || poolCount(&e.backhaulStreamInflight, "betty") != 3 {
		t.Fatalf("with 3 sockets open: lane %d, requests %d, streams %d", laneHeld(e, "betty"), poolCount(&e.backhaulInflight, "betty"), poolCount(&e.backhaulStreamInflight, "betty"))
	}
	if got := e.streamPool().forBox("betty").lane; got != 0 {
		t.Fatalf("the stream pool counted %d lane places", got)
	}
	for _, c := range socks {
		c.Close()
	}
	for range socks {
		select {
		case n := <-seen:
			if n != 0 {
				t.Fatalf("lane %d after a socket ended, want 0", n)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a closed socket's hop did not end")
		}
	}
	// A 101 refused for want of a stream slot gives the place back too.
	for range 4 {
		rel, err := e.backhaulStreamAt101("betty", eip, hopVisitor{lane: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(rel)
	}
	if _, err := e.backhaulStreamAt101("betty", eip, hopVisitor{lane: true}); !errors.Is(err, errBackhaulStreamsBusy) {
		t.Fatalf("over the stream cap: %v", err)
	}
	if got := e.BackhaulSheds().ByBox["betty"]; got.Streams.CrawlerLane+got.Streams.CrawlerLaneWouldRefuse+got.Requests.CrawlerLane != 0 {
		t.Fatalf("lane counts for sockets: %+v", got)
	}
}

// The counters from the edge to JSON and back, and between versions: an
// older reader ignores the new fields, and an older sample reads as zero.
func TestCrawlerLaneCountersRoundTrip(t *testing.T) {
	e := new(Edge)
	e.backhaulShed.record("dest", false, overLane)
	e.backhaulShed.record("dest", false, wouldRefuseLane)
	e.backhaulShed.record("dest", false, wouldRefuseLane)
	b, err := json.Marshal(e.BackhaulSheds())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"requests":{"crawler_lane":1,"crawler_lane_would_refuse":2},"streams":{}`) {
		t.Fatalf("wire shape: %s", b)
	}
	var back metrics.BackhaulShedSample
	if err := json.Unmarshal(b, &back); err != nil || back.ByBox["dest"] != e.BackhaulSheds().ByBox["dest"] {
		t.Fatalf("round trip %+v (%v)", back, err)
	}
	var old struct {
		ByBox map[string]struct {
			Requests struct{ Cap uint64 }
		} `json:"by_box"`
	}
	if err := json.Unmarshal(b, &old); err != nil || len(old.ByBox) != 1 {
		t.Fatalf("an older reader: %+v (%v)", old, err)
	}
}
