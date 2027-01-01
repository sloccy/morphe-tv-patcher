package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/agentapi"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

// home is the whole server (store, runner, the TVs' API, alerts) with simulated TVs talking to it over
// its real HTTP interface, and a clock that runs as fast as the test wants.
type home struct {
	*rig
	t   *testing.T
	api *agentapi.Server
	h   http.Handler
	tvs []*simTV
}

// simTV does what the app does at each check: ask, download, verify, install, report.
type simTV struct {
	home      *home
	addr      string
	token     string
	id        string
	on        bool
	has       map[string]string // package -> content id
	refuse    string            // why every install fails; empty: they work
	lostFiles int               // downloads the server could not serve
}

func newHome(t *testing.T) *home {
	t.Helper()
	hm := &home{rig: newRig(t), t: t}
	hm.now = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	hm.r.Cfg.AgentStaleAfter = 3 * day
	hm.wire()
	return hm
}

func (hm *home) wire() {
	hm.api = &agentapi.Server{Store: hm.st, Interval: time.Hour, AlertAfter: 7 * day, Now: func() time.Time { return hm.now },
		Notify: func(_ context.Context, s string) { hm.notes = append(hm.notes, s) }}
	hm.h = hm.api.Handler()
}

// restart is a new server process on the same data.
func (hm *home) restart() {
	hm.t.Helper()
	st, err := store.Open(filepath.Join(hm.r.Cfg.DataDir, "state"))
	if err != nil {
		hm.t.Fatal(err)
	}
	old := hm.r
	hm.st, hm.r = st, New(old.Cfg, st, old.Deps, old.Notify)
	hm.r.Now = old.Now
	hm.wire()
}

func (tv *simTV) call(method, path string, body, out any) int {
	tv.home.t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewReader(b))
	req.RemoteAddr = tv.addr + ":40000"
	req.Header.Set("Authorization", "Bearer "+tv.token)
	w := httptest.NewRecorder()
	tv.home.h.ServeHTTP(w, req)
	if p, ok := out.(*[]byte); ok {
		*p = w.Body.Bytes()
	} else if out != nil {
		_ = json.Unmarshal(w.Body.Bytes(), out)
	}
	return w.Code
}

func (hm *home) tv(name, addr string, apps ...string) *simTV {
	hm.t.Helper()
	tv := &simTV{home: hm, addr: addr, on: true, has: map[string]string{}}
	e, secret, err := hm.st.NewEnrollment(name, "", addr, []string{"armeabi-v7a"}, 34, hm.now)
	if err != nil {
		hm.t.Fatal(err)
	}
	d, err := hm.st.ApproveEnrollment(e.ID, e.Code, "", "", hm.now)
	if err != nil {
		hm.t.Fatal(err)
	}
	tv.id = d.ID
	tv.token, _, _, _ = hm.st.CollectEnrollment(e.ID, secret, hm.now)
	choices := make([]store.AppChoice, 0, len(apps))
	for _, a := range apps {
		choices = append(choices, store.AppChoice{Package: a, Source: defSrc})
	}
	if err := hm.st.SetApps(d.ID, choices); err != nil {
		hm.t.Fatal(err)
	}
	hm.tvs = append(hm.tvs, tv)
	return tv
}

func (tv *simTV) check() {
	var m struct {
		Packages []struct {
			Package, Name, SHA256, URL string
			ContentID                  string `json:"content_id"`
		} `json:"packages"`
	}
	if code := tv.call("GET", "/agent/manifest", nil, &m); code != http.StatusOK {
		tv.home.t.Fatalf("%s: manifest %d", tv.id, code)
	}
	type obj = map[string]any
	items, have, result := make([]obj, 0, len(m.Packages)), []obj{}, "ok"
	for _, p := range m.Packages {
		state, msg := "current", ""
		if tv.has[p.Package] != p.ContentID {
			var file []byte
			code := tv.call("GET", p.URL, nil, &file)
			sum := sha256.Sum256(file)
			switch {
			case code != http.StatusOK || hex.EncodeToString(sum[:]) != p.SHA256:
				tv.lostFiles++
				state, msg = "failed", p.Name+": download refused: HTTP 404"
			case tv.refuse != "":
				state, msg = "failed", p.Name+": "+tv.refuse
			default:
				state, tv.has[p.Package] = "installed", p.ContentID
			}
		}
		if msg != "" {
			result = msg
		}
		items = append(items, obj{"package": p.Package, "state": state, "message": msg})
		if id, ok := tv.has[p.Package]; ok {
			have = append(have, obj{"package": p.Package, "content_id": id, "version_name": "1"})
		}
	}
	if code := tv.call("POST", "/agent/report", obj{"agent_version": 29, "result": result, "items": items, "packages": have, "abis": []string{"armeabi-v7a"}, "sdk": 34}, nil); code != http.StatusOK {
		tv.home.t.Fatalf("%s: report %d", tv.id, code)
	}
}

// live lets time pass: silence checks and TV checks every hour, a run every six.
func (hm *home) live(d time.Duration) {
	for end := hm.now.Add(d); hm.now.Before(end); {
		if hm.now.Hour()%6 == 0 {
			hm.r.Run(context.Background(), Options{})
		}
		hm.now = hm.now.Add(time.Hour)
		hm.api.CheckSilence(context.Background())
		for _, tv := range hm.tvs {
			if tv.on {
				tv.check()
			}
		}
	}
}

func (hm *home) release(tag string) {
	hm.tags[defSrc], hm.dex = tag, "code of "+tag
}

func (hm *home) upToDate(tv *simTV) bool {
	want := hm.st.Desired(tv.id)
	for pkg, w := range want {
		in, ok := hm.st.Install(tv.id, pkg)
		if !ok || in.ContentID != w.ContentID || tv.has[pkg] != w.ContentID {
			return false
		}
	}
	return len(want) > 0
}

func (hm *home) expect(n int, when string) {
	hm.t.Helper()
	if len(hm.notes) != n {
		hm.t.Fatalf("%s: %d messages, want %d:\n%s", when, len(hm.notes), n, strings.Join(hm.notes, "\n---\n"))
	}
}

// Months of an ordinary home: releases, a TV that is away, restarts, outages. Messages only for what
// a person has to know.
func TestMonthsInAHomeWithThreeTVs(t *testing.T) {
	hm := newHome(t)
	hm.cacheFetch = true
	living, kids, guest := hm.tv("Living room", "10.0.0.1", prime, netflix), hm.tv("Kids", "10.0.0.2", prime), hm.tv("Guest", "10.0.0.3", prime, netflix)
	all := []*simTV{living, kids, guest}
	current := func(when string, tvs ...*simTV) {
		t.Helper()
		for _, tv := range tvs {
			if !hm.upToDate(tv) {
				t.Fatalf("%s: %s is not up to date", when, tv.id)
			}
		}
	}

	hm.live(2 * day)
	current("the first installs", all...)
	for _, tag := range []string{"v2", "v3", "v4"} {
		hm.release(tag)
		hm.live(2 * day)
		current(tag, all...)
		hm.restart()
	}
	hm.expect(0, "three releases and three restarts")
	if h := hm.st.History(living.id); len(h) != 8 {
		t.Fatalf("history has %d installs, want 8", len(h))
	}

	// a few days away, with releases in between
	guest.on = false
	hm.release("v5")
	hm.live(3 * day)
	hm.release("v6")
	hm.live(3 * day)
	guest.on = true
	hm.live(day)
	current("back after six days", all...)
	hm.expect(0, "six days off")

	// away for weeks: one message, over a restart and releases, none when it is back
	guest.on = false
	hm.live(8 * day)
	hm.expect(1, "eight days off")
	hm.restart()
	hm.release("v7")
	hm.live(10 * day)
	hm.expect(1, "eighteen days off")
	guest.on = true
	hm.live(2 * day)
	current("back after eighteen days", all...)
	hm.expect(1, "it is back and caught up")

	// the sources of everything are down for half a day: nobody hears of it
	hm.release("v8")
	hm.fetchErr = blocked
	hm.live(12 * time.Hour)
	hm.fetchErr = nil
	hm.live(day)
	current("after a short outage", all...)
	hm.expect(1, "a download outage of half a day")
	// and for days: said once, for all TVs together
	hm.release("v9")
	hm.fetchErr = blocked
	hm.live(4 * day)
	hm.expect(2, "a download outage of days")
	hm.fetchErr = nil
	hm.live(day)
	current("after a long outage", all...)
	hm.expect(2, "downloads work again")

	// a TV that cannot install: one message that says why, and nothing when it is solved
	kids.refuse = "not enough free space: 90 MB free"
	hm.release("v10")
	hm.live(6 * day)
	hm.expect(3, "a full TV, for days")
	if m := hm.notes[2]; !strings.Contains(m, "Kids") || !strings.Contains(m, "free space") {
		t.Fatalf("message = %q", m)
	}
	kids.refuse = ""
	hm.live(day)
	current("with space again", all...)
	hm.expect(3, "solved")
	if guest.lostFiles+kids.lostFiles+living.lostFiles != 0 {
		t.Fatal("a TV was told to take a file the server could not serve")
	}
}
