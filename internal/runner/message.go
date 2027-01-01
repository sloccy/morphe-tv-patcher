package runner

import (
	"strings"

	"github.com/sloccy/morphe-tv-patcher/internal/notify"
)

// telegramText is the Telegram message for a run: one short line per problem that is news. Problems
// that were reported before, or have not lasted long enough to be worth a message, are on the page,
// and so is everything that went well.
func telegramText(results []Result) string {
	var problems []string
	seen := map[string]bool{}
	for _, x := range results {
		if x.OK || !x.Alert {
			continue
		}
		line := x.Short
		if line == "" {
			line = brief(x.Message)
		}
		if line != "" && !seen[line] {
			seen[line] = true
			problems = append(problems, "• "+line)
		}
	}
	if len(problems) == 0 {
		return ""
	}
	return notify.Text("⚠️ TV Patcher needs a look", problems...)
}

// brief is the first sentence of s, cut to a length that fits on one line of a chat.
func brief(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if i := strings.Index(s, ". "); i > 0 {
		s = s[:i]
	}
	return clip(s, 120)
}

// clip cuts s to at most n characters.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
