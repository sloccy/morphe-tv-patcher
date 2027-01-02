package agentapi

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

const week = 168 * time.Hour

// live is a rig whose clock runs: the silence check happens every ten minutes, as in the server.
type live struct {
	*rig
	dir  string
	said []string
}

func newLive(t *testing.T) *live {
	t.Helper()
	r := newRig(t)
	l := &live{rig: r, dir: t.TempDir()}
	l.restart()
	if err := l.st.SetManualPairing(true); err != nil {
		t.Fatal(err)
	}
	return l
}

// restart is the server process ending and starting again on the same files.
func (l *live) restart() {
	l.t.Helper()
	st, err := store.Open(l.dir)
	if err != nil {
		l.t.Fatal(err)
	}
	l.st, l.srv.Store = st, st
	l.srv.AlertAfter = week
	l.srv.Notify = func(_ context.Context, s string) { l.said = append(l.said, s) }
	l.h = l.srv.Handler()
}

func (l *live) pass(d time.Duration) {
	for end := l.now.Add(d); l.now.Before(end); {
		l.now = l.now.Add(10 * time.Minute)
		l.srv.CheckSilence(context.Background())
	}
}

// passOnline lets time pass with the TV checking in every hour.
func (l *live) passOnline(d time.Duration, token string, body ReportIn) {
	for end := l.now.Add(d); l.now.Before(end); {
		l.pass(time.Hour)
		l.do("GET", "/agent/manifest", token, nil)
		l.report(token, body)
	}
}

func (l *live) report(token string, body ReportIn) {
	l.t.Helper()
	if w := l.do("POST", "/agent/report", token, body); w.Code != 200 {
		l.t.Fatalf("report: %d %s", w.Code, w.Body)
	}
}

func (l *live) expect(n int, when string) {
	l.t.Helper()
	if len(l.said) != n {
		l.t.Fatalf("%s: %d messages, want %d: %q", when, len(l.said), n, l.said)
	}
}

// The whole offline policy, in the order it happens to a TV.
func TestTheOfflinePolicy(t *testing.T) {
	l := newLive(t)
	dev, tok := l.pair()
	l.do("GET", "/agent/manifest", tok, nil)

	for day := 1; day <= 6; day++ {
		l.pass(24 * time.Hour)
		l.expect(0, "offline for up to 6 days")
	}
	l.pass(24 * time.Hour)
	l.expect(1, "offline for 7 days")
	if !strings.Contains(l.said[0], "Living room has not checked in for 7 days") {
		t.Fatalf("message = %q", l.said[0])
	}
	l.restart()
	l.pass(time.Hour)
	l.expect(1, "after a server restart during the outage")
	l.pass(week)
	l.expect(1, "offline for 14 days")

	l.do("GET", "/agent/manifest", tok, nil)
	l.report(tok, ReportIn{AgentVersion: 1, Result: "ok"})
	l.passOnline(24*time.Hour, tok, ReportIn{AgentVersion: 1, Result: "ok"})
	l.expect(1, "back after 14 days")
	if a, _ := l.st.Agent(dev.ID); a.SilentAlerted || a.ReconnectedAt == "" || a.BackAt == "" {
		t.Fatalf("the return was not recorded: %+v", a)
	}

	l.pass(6 * 24 * time.Hour)
	l.expect(1, "offline again for 6 days")
	l.pass(25 * time.Hour)
	l.expect(2, "offline again for 7 days")
	l.pass(3 * week)
	l.expect(2, "and staying offline")
}

func TestATVThatComesAndGoesNeverAlerts(t *testing.T) {
	l := newLive(t)
	_, tok := l.pair()
	for range 10 {
		l.pass(5 * 24 * time.Hour)
		l.do("GET", "/agent/manifest", tok, nil)
	}
	l.expect(0, "five days off at a time")
}

func TestTheServersOwnAbsenceIsNotTheTVsSilence(t *testing.T) {
	l := newLive(t)
	_, tok := l.pair()
	l.do("GET", "/agent/manifest", tok, nil)
	l.pass(time.Hour)
	l.now = l.now.Add(10 * 24 * time.Hour) // the server was off for ten days
	l.restart()
	l.pass(time.Hour)
	l.expect(0, "just back after ten days: no TV could have checked in")
	l.pass(week)
	l.expect(1, "a week after the server came back")

	// a restart for an update, however often, does not put the alert off
	l.remote = "192.168.1.51:41000"
	_, tok2 := l.pairAs("Den")
	l.do("GET", "/agent/manifest", tok2, nil)
	for range 8 * 4 {
		l.pass(6 * time.Hour)
		l.now = l.now.Add(5 * time.Minute)
		l.restart()
	}
	l.expect(2, "a server that restarts four times a day")
}

func TestSeveralSilentTVsAreOneMessageAndNamesCannotBreakIt(t *testing.T) {
	l := newLive(t)
	for i, name := range []string{"Kids <3", "Tom & Jerry"} {
		l.remote = fmt.Sprintf("192.168.1.%d:41000", 60+i)
		l.pairAs(name)
	}
	l.pass(week + time.Hour)
	l.expect(1, "two TVs at once")
	if !strings.Contains(l.said[0], "Kids &lt;3") || !strings.Contains(l.said[0], "Tom &amp; Jerry") || strings.Contains(l.said[0], "Kids <3") {
		t.Fatalf("message = %q", l.said[0])
	}
}

func TestACheckInDuringTheSilenceCheckWins(t *testing.T) {
	l := newLive(t)
	dev, tok := l.pair()
	l.do("GET", "/agent/manifest", tok, nil)
	l.pass(week - 20*time.Minute)
	l.now = l.now.Add(40 * time.Minute)
	var wg sync.WaitGroup
	wg.Go(func() { l.srv.CheckSilence(context.Background()) })
	wg.Go(func() {
		req := "/agent/manifest"
		if w := l.do("GET", req, tok, nil); w.Code != 200 {
			t.Errorf("%d", w.Code)
		}
	})
	wg.Wait()
	if a, _ := l.st.Agent(dev.ID); a.SilentAlerted {
		t.Fatal("a TV that has just checked in is marked as silent")
	}
}

const app = "com.example.tv"

func wantApp(t *testing.T, l *live, dev string) {
	t.Helper()
	if err := l.st.SetDesiredBatch(dev, map[string]store.Desired{app: {Package: app, Name: "Example", APKVersion: "2.0", PatchesVersion: "v2",
		ContentID: "1:new", SHA256: strings.Repeat("a", 64), File: "x.apk"}}); err != nil {
		t.Fatal(err)
	}
}

func item(state, msg string) ReportIn {
	return ReportIn{AgentVersion: 1, Result: "ok", Items: []store.AgentItem{{Package: app, State: state, Message: msg}}}
}

func TestASuccessfulInstallSaysNothingAndGoesIntoTheHistory(t *testing.T) {
	l := newLive(t)
	dev, tok := l.pair()
	wantApp(t, l, dev.ID)
	in := item("installed", "")
	in.Packages = []reportedApp{{app, "2.0", "1:new"}}
	l.passOnline(3*24*time.Hour, tok, in)
	l.expect(0, "an app was installed")
	if h := l.st.History(dev.ID); len(h) != 1 || h[0].Package != app || h[0].To != "2.0" || h[0].From != "" {
		t.Fatalf("history = %+v", h)
	}
}

func TestAFailingInstallIsReportedOnceAfterItHasBeenTriedEnough(t *testing.T) {
	l := newLive(t)
	dev, tok := l.pair()
	wantApp(t, l, dev.ID)
	l.passOnline(3*time.Hour, tok, item("failed", "Example: not enough free space: 120 MB"))
	l.expect(0, "three hours of failures")
	l.passOnline(6*time.Hour, tok, item("failed", "Example: not enough free space: 80 MB")) // other numbers, same problem
	l.expect(1, "nine hours of failures")
	if !strings.Contains(l.said[0], "Living room") || !strings.Contains(l.said[0], "Example (for") || !strings.Contains(l.said[0], "Free up some space") {
		t.Fatalf("message = %q", l.said[0])
	}
	l.restart()
	l.passOnline(5*24*time.Hour, tok, item("failed", "Example: not enough free space: 10 MB"))
	l.expect(1, "the same problem for days, over a restart")

	l.passOnline(12*time.Hour, tok, item("failed", "Example: install failed (FAILURE_INCOMPATIBLE)"))
	l.expect(2, "a different problem")
	l.passOnline(12*time.Hour, tok, item("failed", "Example: not enough free space: 9 MB"))
	l.expect(2, "back to the first one without ever working")

	l.passOnline(time.Hour, tok, item("current", ""))
	l.expect(2, "it works")
	l.passOnline(24*time.Hour, tok, item("failed", "Example: not enough free space: 9 MB"))
	l.expect(3, "the first problem came back after it had been solved")
}

func TestWaitingForAPersonIsOnlyNewsAfterDays(t *testing.T) {
	l := newLive(t)
	dev, tok := l.pair()
	wantApp(t, l, dev.ID)
	l.passOnline(70*time.Hour, tok, item("pending", "Example: confirm the update on the TV"))
	l.expect(0, "under three days")
	l.passOnline(6*time.Hour, tok, item("pending", "Example: confirm the update on the TV"))
	l.expect(1, "three days")
	// an app that is taken off the list takes its problem with it
	if err := l.st.ClearDesired(dev.ID, app); err != nil {
		t.Fatal(err)
	}
	l.passOnline(time.Hour, tok, ReportIn{AgentVersion: 1, Result: "ok"})
	if a, _ := l.st.Agent(dev.ID); len(a.Troubles) != 0 {
		t.Fatalf("troubles = %+v", a.Troubles)
	}
}

func TestAnAppThatKeepsCrashingIsReported(t *testing.T) {
	l := newLive(t)
	_, tok := l.pair()
	l.passOnline(2*time.Hour, tok, ReportIn{AgentVersion: 1, Result: "crashed: NullPointerException"})
	l.expect(0, "two crashes")
	l.passOnline(6*time.Hour, tok, ReportIn{AgentVersion: 1, Result: "crashed: NullPointerException"})
	l.expect(1, "crashing for hours")
}

func TestTheInstallRecordFollowsWhatIsOnTheTV(t *testing.T) {
	l := newLive(t)
	dev, tok := l.pair()
	wantApp(t, l, dev.ID)
	ok := item("current", "")
	ok.Packages = []reportedApp{{app, "2.0", "1:new"}}
	l.report(tok, ok)
	if in, had := l.st.Install(dev.ID, app); !had || in.ContentID != "1:new" {
		t.Fatalf("install = %+v %v", in, had)
	}

	unread := item("failed", "could not read it")
	unread.Packages = []reportedApp{{app, "2.0", ""}}
	l.report(tok, unread)
	if _, had := l.st.Install(dev.ID, app); !had {
		t.Fatal("an app that is there but could not be read was forgotten")
	}

	store1 := item("pending", "confirm")
	store1.Packages = []reportedApp{{app, "3.1", "1:from-the-store"}}
	l.report(tok, store1)
	if in, _ := l.st.Install(dev.ID, app); in.ContentID != "1:from-the-store" || in.APKVersion != "3.1" || in.PatchesVersion != "" {
		t.Fatalf("replaced on the TV, but the record says %+v", in)
	}

	l.report(tok, ReportIn{AgentVersion: 1, Result: "server unreachable"}) // says nothing about the app
	if _, had := l.st.Install(dev.ID, app); !had {
		t.Fatal("a report without the app removed its record")
	}
	gone := item("pending", "confirm")
	l.report(tok, gone) // an older app on the TV leaves out what it could not read
	if _, had := l.st.Install(dev.ID, app); !had {
		t.Fatal("a report of an older app was read as an uninstall")
	}
	gone.AgentVersion = reportsUnreadable
	l.report(tok, gone)
	if _, had := l.st.Install(dev.ID, app); had {
		t.Fatal("the app was uninstalled on the TV and is still recorded as installed")
	}
}

func TestKindsOfFailure(t *testing.T) {
	for msg, want := range map[string]string{
		"X: not enough free space: 12 MB":                                                    "space",
		"X: install failed (FAILURE_STORAGE) no room":                                        "space",
		"X: the downloaded file is not the one the server":                                   "wrong-file",
		"X: install failed (FAILURE_INVALID): bad":                                           "install:FAILURE_INVALID",
		"X: download failed: HTTP 502":                                                       "download",
		"X: java.net.SocketTimeoutException":                                                 "download",
		"X: uninstalling is switched off for this app":                                       "needs-uninstall",
		"something nobody thought of":                                                        "other",
		"X: install failed. This build is not made for this TV's processor.":                 "install:CPU",
		"X: install failed. This app needs a newer Android than this TV has.":                "install:ANDROID",
		"X: install failed. Another app on the TV is in its way: INSTALL_FAILED_CONFLICTING": "install:CONFLICT",
		"X: install failed. There is not enough free space on the TV.":                       "space",
	} {
		if got := kindOf(msg); got != want {
			t.Errorf("%q is %q, want %q", msg, got, want)
		}
	}
}
