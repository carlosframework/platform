package console

import (
	"fmt"
	"strings"
)

// themeCarloku is the one brand the console carries: the hosted Carloku
// deployment's colours, face and mark on the doorway pages (door.html).
const themeCarloku = "carloku"

// parseConsoleTheme reads CARLOS_CONSOLE_THEME. Empty is the neutral look
// every self-hosted console gets. An unknown name is refused at start-up
// rather than served as the neutral look, where a typo would go unseen.
func parseConsoleTheme(raw string) (string, error) {
	switch theme := strings.TrimSpace(raw); theme {
	case "", themeCarloku:
		return theme, nil
	default:
		return "", fmt.Errorf("console theme %q: want empty or %q", raw, themeCarloku)
	}
}
