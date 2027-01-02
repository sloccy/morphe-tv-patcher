package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/runner"
	"github.com/sloccy/morphe-tv-patcher/internal/sources"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

type stuckNotifier struct{ fakeNotifier }

func (stuckNotifier) Undelivered() (n int, lastErr string) { return 2, "Telegram answered HTTP 502" }

// The page's verdict on a TV, for everything that can be going on with it.
func TestHealthOfATV(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	const pkg = "com.netflix.ninja"
	fetchKey := store.FetchKey(pkg, "armeabi-v7a")
	trouble := func(kind string, n int) func(*store.Agent) {
		return func(a *store.Agent) {
			a.Troubles = map[string]store.Trouble{pkg: {Kind: kind, Count: n, Message: "Netflix: it says no"}}
		}
	}
	for _, c := range []struct {
		name         string
		agent        func(*store.Agent)
		world        func(*store.Store, *fakeBackend, string)
		state, level string
		reason       string
	}{
		{"healthy", nil, nil, "healthy", "ok", ""},
		{"never seen", func(a *store.Agent) { a.LastSeen = "" }, nil, "new", "warn", ""},
		{"two hours late is normal", func(a *store.Agent) { a.LastSeen = ago(2 * time.Hour) }, nil, "healthy", "ok", ""},
		{"overdue", func(a *store.Agent) { a.LastSeen = ago(30 * time.Hour) }, nil, "overdue", "warn", ""},
		{"a slow interval of its own", func(a *store.Agent) {
			a.LastSeen = ago(30 * time.Hour)
			a.Report.Settings = map[string]any{"interval_minutes": 1440.0}
		}, nil, "healthy", "ok", ""},
		{"offline", func(a *store.Agent) { a.LastSeen = ago(8 * 24 * time.Hour) }, nil, "offline", "bad", ""},
		{"a first failure", trouble("download", 1), nil, "retrying", "warn", "it says no"},
		{"failing", trouble("space", 3), nil, "failed", "bad", "it says no"},
		{"needs somebody", trouble(store.TroublePending, 20), nil, "waiting", "warn", "it says no"},
		{"to install", nil, func(st *store.Store, _ *fakeBackend, id string) {
			_ = st.SetDesiredBatch(id, map[string]store.Desired{pkg: {Package: pkg, ContentID: "1:b", APKVersion: "2"}})
		}, "updating", "busy", ""},
		{"held back on purpose", func(a *store.Agent) {
			a.Report.Items = []store.AgentItem{{Package: pkg, State: "deferred", Message: "next update after Sat 15:56"}}
		}, func(st *store.Store, _ *fakeBackend, id string) {
			_ = st.SetDesiredBatch(id, map[string]store.Desired{pkg: {Package: pkg, ContentID: "1:b", APKVersion: "2"}})
		}, "updating", "busy", "next update after Sat 15:56"},
		{"installed", nil, func(st *store.Store, _ *fakeBackend, id string) {
			_ = st.SetDesiredBatch(id, map[string]store.Desired{pkg: {Package: pkg, ContentID: "1:b", APKVersion: "2"}})
			_ = st.RecordInstall(id, pkg, "Netflix", store.Install{APKVersion: "13.0.1 build 25028", ContentID: "1:b", InstalledAt: ago(time.Hour)})
		}, "healthy", "ok", ""},
		{"not built yet", nil, func(st *store.Store, _ *fakeBackend, id string) { _ = st.RemoveInstall(id, pkg) }, "planned", "busy", ""},
		{"an app was taken off its list", nil, func(st *store.Store, _ *fakeBackend, id string) {
			_ = st.SetDesiredBatch(id, map[string]store.Desired{"gone.app": {Package: "gone.app", ContentID: "1:c", APKVersion: "2"}})
		}, "healthy", "ok", ""},
		{"no apps", nil, func(st *store.Store, _ *fakeBackend, id string) { _ = st.SetApps(id, nil) }, "empty", "warn", ""},
		{"the server is building", nil, func(st *store.Store, _ *fakeBackend, id string) {
			st.SetPreparing(id, store.Prep{Total: 2})
		}, "updating", "busy", ""},
		{"the download keeps failing", nil, func(st *store.Store, _ *fakeBackend, _ string) {
			_ = st.UpdateApp(fetchKey, func(a *store.AppState) { a.FetchFailures, a.LastFetchError = 4, "APKMirror blocked it" })
		}, "failed", "bad", "APKMirror blocked it"},
		{"the patch failed", nil, func(_ *store.Store, fb *fakeBackend, _ string) {
			fb.status.Results = []runner.Result{{Device: "Den", Package: pkg, Message: "Netflix: patching failed"}}
		}, "failed", "bad", "patching failed"},
		{"APKMirror turns us away", nil, func(st *store.Store, _ *fakeBackend, _ string) {
			_ = st.UpdateApp(fetchKey, func(a *store.AppState) {
				a.FetchFailures, a.LastFetchError = 1, sources.TurnedAway
			})
		}, "retrying", "warn", "at the moment: Netflix Android TV. It tries again"},
		{"the source was away once", nil, func(_ *store.Store, fb *fakeBackend, _ string) {
			fb.status.Results = []runner.Result{{Device: "Den", Package: pkg, Retrying: true, Message: "patch source unavailable"}}
		}, "retrying", "warn", "unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, s, fb := setup(t)
			s.Interval, s.AlertAfter, s.Now = time.Hour, 7*24*time.Hour, func() time.Time { return now }
			e, _, err := s.Store.NewEnrollment("Den", "", "10.0.0.4", []string{"armeabi-v7a"}, 34, now)
			if err != nil {
				t.Fatal(err)
			}
			d, err := s.Store.ApproveEnrollment(e.ID, e.Code, "", "", now)
			if err != nil {
				t.Fatal(err)
			}
			_ = s.Store.SetApps(d.ID, []store.AppChoice{{Package: pkg, Source: defSrc}})
			_ = s.Store.SetInstall(d.ID, pkg, store.Install{APKVersion: "13.0.1 build 25028", ContentID: "1:a", InstalledAt: ago(48 * time.Hour)})
			_ = s.Store.UpdateAgent(d.ID, func(a *store.Agent) {
				a.LastSeen, a.Report = ago(10*time.Minute), &store.AgentReport{Result: "ok"}
				if c.agent != nil {
					c.agent(a)
				}
			})
			if c.world != nil {
				c.world(s.Store, fb, d.ID)
			}
			var out struct {
				Devices []struct {
					Health  health               `json:"health"`
					Updated string               `json:"updated"`
					History []store.InstallEvent `json:"history"`
				} `json:"devices"`
			}
			_, body := do(t, srv, "GET", "/api/state", "", nil)
			if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.Devices) != 1 {
				t.Fatal(err)
			}
			h := out.Devices[0].Health
			if h.State != c.state || h.Level != c.level || !strings.Contains(strings.Join(h.Reasons, "\n"), c.reason) {
				t.Fatalf("health = %+v", h)
			}
			if c.name == "installed" && (len(out.Devices[0].History) != 1 || out.Devices[0].Updated != ago(time.Hour)) {
				t.Fatalf("%+v", out.Devices[0])
			}
		})
	}
}

func TestTheStateSaysWhenMessagesAreStuck(t *testing.T) {
	srv, s, _ := setup(t)
	s.Notifier = stuckNotifier{fakeNotifier{on: true}}
	if _, body := do(t, srv, "GET", "/api/state", "", nil); !strings.Contains(body, `"undelivered":2`) || !strings.Contains(body, "502") {
		t.Fatal("the page cannot tell that Telegram is not taking the messages")
	}
}

func TestTheServersOwnProblemsAreOnThePage(t *testing.T) {
	srv, _, fb := setup(t)
	fb.status.Results = []runner.Result{{OK: true, Message: "fine"}, {Message: "the signing key is missing"}, {Device: "Den", Message: "only there"}}
	if _, body := do(t, srv, "GET", "/api/state", "", nil); !strings.Contains(body, `"problems":["the signing key is missing"]`) {
		t.Fatal("nothing on the page says why updates are paused")
	}
}

func TestRunTakesTheAppsToHandle(t *testing.T) {
	srv, _, fb := setup(t)
	if code, _ := do(t, srv, "POST", "/api/run", `{"apps":["com.netflix.ninja"]}`, nil); code != 202 || len(fb.triggered) != 1 || len(fb.triggered[0].Packages) != 1 {
		t.Fatalf("%d %+v", code, fb.triggered)
	}
}

// Saving is all there is to do: what was chosen is built and installed without pressing anything else.
func TestSavingStartsTheWork(t *testing.T) {
	srv, s, fb := setup(t)
	d, _ := s.Store.AddDevice("TV", "10.0.0.6")
	id := d.ID
	pkg := "com.amazon.amazonvideo.livingroom"
	for i, c := range []struct{ method, path, body string }{
		{"PUT", "/api/devices/" + id + "/apps", `{"apps":[{"package":"` + pkg + `"}]}`},
		{"POST", "/api/sets", `{"name":"Everyone","apps":[{"package":"` + pkg + `"}]}`},
		{"PUT", "/api/devices/" + id + "/sets", `{"sets":["everyone"]}`},
		{"PUT", "/api/sets/everyone", `{"name":"All","apps":[{"package":"` + pkg + `"}]}`},
		{"PUT", "/api/apps/" + pkg + "/patches", `{}`},
	} {
		if code, body := do(t, srv, c.method, c.path, c.body, nil); code >= 300 {
			t.Fatalf("%s %s: %d %s", c.method, c.path, code, body)
		}
		if fb.soon != i+1 {
			t.Errorf("%s %s did not ask for a run", c.method, c.path)
		}
	}
	for _, path := range []string{"/api/sets/everyone", "/api/sources/" + defSrc} { // the TVs are not to be offered its apps any more
		n := fb.soon
		if code, body := do(t, srv, "DELETE", path, "", nil); code != 200 || fb.soon != n+1 {
			t.Errorf("%s: %d %s, run asked for: %v", path, code, body, fb.soon > n)
		}
	}
	n := fb.soon
	if code, _ := do(t, srv, "PUT", "/api/devices/nobody/apps", `{"apps":[]}`, nil); code < 400 || fb.soon != n {
		t.Error("a refused change must not start a run")
	}
}

func TestAboutSaysTheNameOnce(t *testing.T) {
	for msg, want := range map[string]string{
		"Netflix: install failed":            "Netflix: install failed",
		"Netflix is waiting for an answer":   "Netflix is waiting for an answer",
		"waiting until you are not watching": "Netflix: waiting until you are not watching",
	} {
		if got := about("Netflix", msg); got != want {
			t.Errorf("about(%q) = %q, want %q", msg, got, want)
		}
	}
}
