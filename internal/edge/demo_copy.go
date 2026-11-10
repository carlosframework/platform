package edge

import "fmt"

// Approved plan-2 copy, keyed by the controller's copy-table IDs.
var demoCopy = map[string]string{
	"DEMO-BANNER":         "This app was built by an AI. It is temporary. Do not enter real passwords or sensitive information.",
	"DEMO-REPORT-LINK":    "Report abuse",
	"DEMO-LIMIT-PRECLAIM": "This demo has reached its limit. Claiming will be available in a future release.",
	"DEMO-STOPPED":        "Demo serving is temporarily off.",
	"DEMO-GONE":           "This demo is no longer available.",
	"DEMO-UNAVAILABLE":    "This demo cannot be checked right now. Please try again shortly.",
	"DEMO-RESPONSE":       "This demo returned a response that cannot be shown.",
}

// Luna-approved claim UX copy; placeholders are replaced at rendering time.
var demoUXCopy = map[string]string{
	"BANNER-UX-01": "Made by an AI. Temporary. Don’t enter real passwords. {time}",
	"BANNER-UX-02": "This is a demo that someone made with their coding agent. It ends {date} unless they keep it, and nothing in it is backed up.",
	"BANNER-UX-03": "Don’t enter real passwords or personal details.",
	"BANNER-UX-04": "Report abuse",
	"BANNER-UX-05": "This app was built by an AI. It is temporary. Do not enter real passwords or sensitive information.",
	"BANNER-UX-07": "Demo terms",
	"BANNER-UX-06": "Made by an AI. Temporary. Don’t enter real passwords. {time}",
	"MOVED-UX-01":  "This app has moved",
	"MOVED-UX-02":  "{old address}",
	"MOVED-UX-03":  "{new address}",
	"MOVED-UX-04":  "This notice stays here until {date}. After that, this address stops working.",
	"MOVED-UX-05":  "Visit your app",
	"MOVED-UX-06":  "This demo has moved. Open this address in your browser to visit its new home.",
}

// COUNTDOWN-02..10: the banner has no script, so its final minutes use ranges.
func demoBannerCountdown(seconds int64) string {
	switch {
	case seconds <= 0:
		return "Expired"
	case seconds >= 3600:
		return fmt.Sprintf("%d h %d m left", seconds/3600, seconds/60%60)
	case seconds >= 300:
		return fmt.Sprintf("%d min left", seconds/60)
	case seconds >= 60:
		return "less than 5 min left"
	default:
		return "less than 1 min left"
	}
}
