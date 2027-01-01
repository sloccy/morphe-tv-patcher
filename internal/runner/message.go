package runner

import (
	"html"
	"strings"
)

// telegramText is the Telegram message for a run: one short line per problem. Successful APK
// installations are deliberately absent; the TV app keeps those in its log and on its page.
func telegramText(results []Result) string {
	worth := false
	var problems []string
	seen := map[string]bool{}
	for _, x := range results {
		if x.OK {
			continue // a successful install is never a Telegram notification
		}
		worth = worth || x.Alert
		line := x.Short
		if line == "" {
			line = brief(x.Message)
		}
		if line = html.EscapeString(line); line != "" && !seen[line] {
			seen[line] = true
			problems = append(problems, line)
		}
	}
	if !worth || len(problems) == 0 {
		return ""
	}
	return "<b>Problems</b>\n" + strings.Join(problems, "\n")
}

// brief is the first sentence of s, cut to a length that fits on one line of a chat.
func brief(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > 120 {
		s = string(r[:119]) + "…"
	}
	return s
}
