package agentapi

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/notify"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

// A TV never sends messages by itself, so what it cannot sort out reaches a person from here. The
// evidence is the TV's own reports: a TV that is off reports nothing and is the silence alert's business.

// limit is how long a kind of trouble has to last before it is worth a message. Both must be met: the
// count so that a TV which was simply off in between does not count, the time so that somebody
// pressing Check now a few times does not.
type limit struct {
	count int
	time  time.Duration
}

var (
	failedLimit  = limit{3, 6 * time.Hour}   // it has been tried again and again and does not work
	waitingLimit = limit{12, 72 * time.Hour} // it only needs a press on the TV, which mostly comes by itself
)

func limitFor(kind string) limit {
	if kind == kindPending || kind == kindOldApp {
		return waitingLimit
	}
	return failedLimit
}

const (
	kindPending = store.TroublePending
	kindOldApp  = store.TroubleOldApp
	kindCrash   = "crash"
)

var installStatus = regexp.MustCompile(`\((FAILURE[A-Z_]*)\)`)

// kindOf sorts a failure the TV reports, so that the same problem with other numbers in its text (the
// space left, a port, a session) is still the same problem.
func kindOf(msg string) string {
	m := strings.ToLower(msg)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(m, w) })
	}
	switch {
	case has("not enough free space", "failure_storage", "enospc", "no space left"):
		return "space"
	case has("sha256", "the downloaded file is not"):
		return "wrong-file"
	case has("uninstalling is switched off"):
		return "needs-uninstall"
	case has("the uninstall did not happen"):
		return "uninstall"
	case has("install failed"):
		if s := installStatus.FindStringSubmatch(msg); s != nil {
			return "install:" + s[1]
		}
		switch {
		case has("for this tv's processor"):
			return "install:CPU"
		case has("needs a newer android"):
			return "install:ANDROID"
		case has("is in its way"):
			return "install:CONFLICT"
		}
		return "install"
	case has("download", "java.net.", "failed to connect", "timeout", "timed out", "econn", "unable to resolve"):
		return "download"
	}
	return "other"
}

// advice is what a person can do about a kind of trouble; empty when there is nothing but to look.
func advice(kind string) string {
	switch kind {
	case "space":
		return "Free up some space on the TV; the update then goes on by itself."
	case "needs-uninstall":
		return "Uninstall the app on the TV by hand, or allow uninstalling for it."
	case "wrong-file":
		return "The server builds the file again at its next run if it is damaged."
	case kindPending, kindOldApp:
		return "Open TV Patcher on the TV and press Check now to confirm it."
	case kindCrash:
		return "Use Ask for log on the page to see why."
	}
	return "TV Patcher keeps trying. Ask for log on the page shows the details."
}

// noteTroubles keeps count of what the TV reports as wrong and sends one message about what has
// lasted too long, for all its apps together.
func (s *Server) noteTroubles(ctx context.Context, deviceID string, desired map[string]store.Desired, in *ReportIn) {
	now := s.now()
	type news struct{ pkg, kind, msg, since string }
	var say []news
	file, fileErr := s.agentFile()
	_ = s.Store.UpdateAgent(deviceID, func(a *store.Agent) {
		note := func(key, kind, msg string) {
			t := a.Troubles[key]
			if t.Kind != kind {
				t = store.Trouble{Kind: kind, Since: now.Format(time.RFC3339), Alerted: t.Alerted}
			}
			t.Count++
			t.Message = truncate(msg, 400)
			since, err := time.Parse(time.RFC3339, t.Since)
			if l := limitFor(kind); err == nil && t.Count >= l.count && now.Sub(since) >= l.time && !slices.Contains(t.Alerted, kind) {
				t.Alerted = append(t.Alerted, kind)
				say = append(say, news{key, kind, t.Message, t.Since})
			}
			if a.Troubles == nil {
				a.Troubles = map[string]store.Trouble{}
			}
			a.Troubles[key] = t
		}
		for key := range a.Troubles {
			if _, wanted := desired[key]; !wanted && key != store.SelfPackage {
				delete(a.Troubles, key)
			}
		}
		for _, it := range in.Items {
			if _, wanted := desired[it.Package]; !wanted {
				continue
			}
			switch it.State {
			case "failed":
				note(it.Package, kindOf(it.Message), it.Message)
			case "pending":
				note(it.Package, kindPending, it.Message)
			case "current", "installed":
				delete(a.Troubles, it.Package)
			} // deferred: on hold on purpose, which says nothing about an earlier problem
		}
		switch {
		case strings.Contains(in.Result, "crashed"):
			note(store.SelfPackage, kindCrash, in.Result)
		case fileErr == nil && in.AgentVersion > 0 && in.AgentVersion < int(file.version):
			msg := fmt.Sprintf("the app on the TV is still version %d; the server offers %d", in.AgentVersion, file.version)
			if in.SelfUpdate != "" {
				msg += " (" + truncate(in.SelfUpdate, 300) + ")"
			}
			note(store.SelfPackage, kindOldApp, msg)
		default:
			delete(a.Troubles, store.SelfPackage)
		}
	})
	if len(say) == 0 || s.Notify == nil {
		return
	}
	slices.SortFunc(say, func(a, b news) int { return strings.Compare(a.pkg, b.pkg) })
	var lines, todo []string
	for _, n := range say {
		name := desired[n.pkg].Name
		switch {
		case n.pkg == store.SelfPackage:
			name = "TV Patcher"
		case name == "":
			name = patches.PrettyName(n.pkg)
		}
		msg := strings.TrimPrefix(n.msg, name+": ")
		if r := []rune(msg); len(r) > 240 {
			msg = string(r[:239]) + "…"
		}
		since, _ := time.Parse(time.RFC3339, n.since)
		lines = append(lines, fmt.Sprintf("• %s (for %s): %s", name, span(now.Sub(since)), msg))
		if t := advice(n.kind); !slices.Contains(todo, t) {
			todo = append(todo, t)
		}
	}
	what := "an app needs attention"
	if len(say) > 1 {
		what = fmt.Sprintf("%d apps need attention", len(say))
	}
	s.Notify(ctx, notify.Text("⚠️ "+s.deviceName(deviceID)+": "+what, append(lines, todo...)...))
}

// CheckSilence sends one message about the TVs that have not checked in for AlertAfter, each once per
// outage. Time during which this server was off does not count: no TV could have checked in then.
func (s *Server) CheckSilence(ctx context.Context) {
	now := s.now()
	gap := store.ReconnectGap
	if s.AlertAfter > 0 {
		gap = min(gap, s.AlertAfter)
	}
	from := s.Store.Watching(now, gap)
	if s.AlertAfter <= 0 || s.Notify == nil {
		return
	}
	var quiet []string
	for _, d := range s.Store.Settings().Devices {
		if a, ok := s.Store.Agent(d.ID); !ok || a.SilentAlerted {
			continue
		} else if last, ok := a.LastContact(); !ok || now.Sub(last) < s.AlertAfter {
			continue
		}
		var gone time.Duration
		_ = s.Store.UpdateAgent(d.ID, func(a *store.Agent) { // judged under the lock: it may be checking in right now
			last, ok := a.LastContact()
			if !ok || now.Sub(last) < s.AlertAfter || now.Sub(from) < s.AlertAfter {
				return
			}
			a.SilentAlerted, gone = true, now.Sub(last)
		})
		if gone > 0 {
			quiet = append(quiet, fmt.Sprintf("%s has not checked in for %s", d.Name, span(gone)))
		}
	}
	const todo = "If it is meant to be on, open TV Patcher on it and press Check now; the log there says why."
	switch len(quiet) {
	case 0:
	case 1:
		s.Notify(ctx, notify.Text("📺 "+quiet[0], todo))
	default:
		for i := range quiet {
			quiet[i] = "• " + quiet[i]
		}
		s.Notify(ctx, notify.Text(fmt.Sprintf("📺 %d TVs have gone quiet", len(quiet)), append(quiet, todo)...))
	}
}

// span is a duration in the words a person would use.
func span(d time.Duration) string {
	n, unit := int(d.Hours()/24), "day"
	if n < 2 {
		n, unit = max(int(d.Hours()), 1), "hour"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}
