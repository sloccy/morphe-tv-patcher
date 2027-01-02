package web

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/abi"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/sources"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

// health is the one answer to "is this TV all right?". It is worked out here and not in the page, from
// the same records the Telegram alerts use, so the two cannot disagree.
type health struct {
	State string `json:"state"` // unpaired | new | offline | failed | waiting | overdue | retrying | updating | planned | empty | healthy
	// Level is how much it matters: bad (somebody has to do something), warn (worth a look), busy, ok.
	Level string `json:"level"`
	Title string `json:"title"`
	// Reasons say what is wrong, app by app, in words.
	Reasons []string `json:"reasons,omitempty"`
	// Back is when a TV that had been away checked in again, for a day after it did.
	Back string `json:"back,omitempty"`
}

// defaultOffline is when a silent TV is called offline if the alert for it is switched off.
const defaultOffline = 7 * 24 * time.Hour

// seriousAfter is how many reports in a row make a failure more than a hiccup, as for the alerts.
const seriousAfter = 3

// lateAfter is how long a healthy TV may take between checks. Android delays them when it sleeps.
func lateAfter(a store.Agent, interval time.Duration) time.Duration {
	if a.Report != nil {
		if m, ok := a.Report.Settings["interval_minutes"].(float64); ok && m > 0 && m < 1e6 {
			interval = time.Duration(m) * time.Minute
		}
	}
	return max(3*interval, 3*time.Hour)
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) healthOf(row *deviceRow, a store.Agent, paired bool, wanted map[string]store.Desired) health {
	if !paired {
		return health{State: "unpaired", Level: "warn", Title: "TV Patcher is not on this TV yet"}
	}
	now := s.now()
	var h health
	if t, err := time.Parse(time.RFC3339, a.BackAt); err == nil && now.Sub(t) < 24*time.Hour {
		h.Back = a.BackAt
	}
	set := func(state, level, title string) health {
		h.State, h.Level, h.Title = state, level, title
		return h
	}
	name := func(pkg string) string {
		if pkg == store.SelfPackage {
			return "TV Patcher"
		}
		if d, ok := wanted[pkg]; ok && d.Name != "" {
			return d.Name
		}
		for _, l := range s.Backend.Lists() {
			if app, ok := l.App(pkg); ok && app.Name != "" {
				return app.Name
			}
		}
		return patches.PrettyName(pkg)
	}

	serious := 0 // how many of those failing need a person: failed often enough, or waiting cannot help
	failing, pending := 0, 0
	keys := make([]string, 0, len(a.Troubles))
	for pkg := range a.Troubles {
		keys = append(keys, pkg)
	}
	slices.Sort(keys)
	for _, pkg := range keys {
		t := a.Troubles[pkg]
		if t.Kind == store.TroublePending || t.Kind == store.TroubleOldApp {
			pending++
		} else {
			failing++
			if t.Count >= seriousAfter {
				serious++
			}
		}
		h.Reasons = append(h.Reasons, about(name(pkg), t.Message))
	}
	var blocked []string                       // one reason for all of them, not one each
	fetch := func(pkg string) store.AppState { // how getting this app for this TV's CPU went
		if row.Info == nil {
			return store.AppState{}
		}
		return s.Store.App(store.FetchKey(pkg, abi.Key(row.Info.ABIs)))
	}
	for _, e := range row.Effective {
		st := fetch(e.Package)
		if st.FetchFailures == 0 {
			continue
		}
		failing++
		if st.LastFetchAlert != 0 || st.FetchFailures >= seriousAfter {
			serious++
		}
		switch st.LastFetchError {
		case sources.TurnedAway:
			blocked = append(blocked, name(e.Package))
		case sources.ErrPlayStore.Error():
			h.Reasons = append(h.Reasons, name(e.Package)+": "+st.LastFetchError+". Add the file once, under Last run.")
		case sources.ErrMissing.Error():
			h.Reasons = append(h.Reasons, name(e.Package)+": "+st.LastFetchError+". The server looks again at every run.")
		default:
			h.Reasons = append(h.Reasons, name(e.Package)+": the server cannot get the file: "+st.LastFetchError)
		}
	}
	if len(blocked) > 0 {
		slices.Sort(blocked)
		h.Reasons = append(h.Reasons, sources.TurnedAway+": "+strings.Join(blocked, ", ")+". It tries again by itself; if it lasts, add the files under Last run.")
	}
	// What the last run said about this TV that is not in those records: a patch that failed, no build
	// for its CPU, no CPU known yet.
	for _, res := range row.Last {
		if !res.OK && (res.Package == "" || fetch(res.Package).FetchFailures == 0) {
			failing++
			if !res.Retrying { // the same rule as for the message
				serious++
			}
			h.Reasons = append(h.Reasons, res.Message)
		}
	}

	offline := s.AlertAfter
	if offline <= 0 {
		offline = defaultOffline
	}
	last, known := a.LastContact()
	gone := now.Sub(last)
	waiting := 0 // updates the TV has still to take
	for pkg, w := range wanted {
		if !slices.ContainsFunc(row.Effective, func(e store.EffectiveApp) bool { return e.Package == pkg }) {
			continue // taken off the list; the next run withdraws it
		}
		if in, ok := row.Installs[pkg]; !ok || in.ContentID != w.ContentID {
			waiting++
			if a.Report == nil {
				continue
			}
			for _, it := range a.Report.Items { // it may be holding it back on purpose, and says why
				if it.Package == pkg && it.State == "deferred" && it.Message != "" {
					h.Reasons = append(h.Reasons, about(name(pkg), it.Message))
				}
			}
		}
	}
	planned := 0 // what the next run changes
	for pkg, p := range row.Plan {
		if p.Kind == "blocked" {
			pending++
			h.Reasons = append(h.Reasons, fmt.Sprintf("%s: the TV has %s, newer than %s, and uninstalling is turned off for it", name(pkg), p.From, p.Target))
		} else if p.Kind != "current" {
			planned++
		}
	}
	slices.Sort(h.Reasons)
	switch {
	case a.SilentAlerted || (known && gone >= offline):
		return set("offline", "bad", "Offline: no check-in for "+span(gone))
	case serious > 0:
		return set("failed", "bad", plural(serious, "problem")+" to look at")
	case pending > 0:
		return set("waiting", "warn", plural(pending, "thing")+" to confirm on the TV")
	case a.LastSeen == "":
		return set("new", "warn", "Paired, but it has not checked in yet")
	case gone >= lateAfter(a, s.Interval):
		return set("overdue", "warn", "No check-in for "+span(gone)+"; it may be switched off")
	case failing > 0:
		return set("retrying", "warn", plural(failing, "problem")+", trying again by itself")
	case row.Preparing != nil:
		return set("updating", "busy", "The server is building its apps")
	case waiting > 0:
		return set("updating", "busy", plural(waiting, "update")+" for the TV to install")
	case len(row.Effective) == 0:
		return set("empty", "warn", "No apps chosen for it yet")
	case planned > 0:
		return set("planned", "busy", plural(planned, "app")+" to build at the next run")
	}
	return set("healthy", "ok", "Everything is up to date")
}

func plural(n int, one string) string {
	if n != 1 {
		one += "s"
	}
	return fmt.Sprintf("%d %s", n, one)
}

// span is a duration in the words a person would use.
func span(d time.Duration) string {
	if h := int(d.Hours()); h < 48 {
		return plural(max(h, 1), "hour")
	}
	return plural(int(d.Hours()/24), "day")
}

// about puts an app's name before what a TV said about it, unless that starts with the name already.
func about(name, msg string) string {
	if strings.HasPrefix(msg, name) {
		return msg
	}
	return name + ": " + msg
}
