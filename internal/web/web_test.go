package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/runner"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

const defSrc = "owner-default" // the repository seeded on the first run

type fakeBackend struct {
	lists     map[string]*patches.List
	status    runner.Status
	triggered []runner.Options
	queueFull bool
	problems  []runner.Problem // what Compat reports as known mismatches
	unchecked []string
	compatSaw map[string][]string // device id -> the packages it would receive, per Compat call
	checkErr  error
	checked   []string
	refreshed atomic.Int32 // written by the background refresh, read by the test
	warnings  []runner.Problem
	learning  runner.Learning
	hold      chan struct{} // when set, Compat blocks until it is closed
	compatN   atomic.Int32
	soon      int // runs asked for because the settings changed
}

func (f *fakeBackend) AddFile(_ context.Context, pkg, ext string, body io.Reader) (string, error) {
	b, _ := io.ReadAll(body)
	if string(b) != "app" || ext != ".apkm" {
		return "", fmt.Errorf("%s: bad file", pkg)
	}
	return "1.0", nil
}

func (f *fakeBackend) Warnings() []runner.Problem { return f.warnings }
func (f *fakeBackend) Learning() runner.Learning  { return f.learning }

func (f *fakeBackend) Status() runner.Status { return f.status }
func (f *fakeBackend) Trigger(o runner.Options) bool {
	if f.queueFull {
		return false
	}
	f.triggered = append(f.triggered, o)
	return true
}
func (f *fakeBackend) Lists() map[string]*patches.List { return f.lists }
func (f *fakeBackend) CheckRepo(ctx context.Context, repo string, prerelease bool) error {
	f.checked = append(f.checked, repo)
	return f.checkErr
}
func (f *fakeBackend) Soon()                        { f.soon++ }
func (f *fakeBackend) RefreshLists(context.Context) { f.refreshed.Add(1) }
func (f *fakeBackend) Compat(ctx context.Context, st store.Settings, ids []string) (problems []runner.Problem, unchecked []string) {
	f.compatN.Add(1)
	if f.hold != nil {
		<-f.hold
	}
	if f.compatSaw == nil {
		f.compatSaw = map[string][]string{}
	}
	for _, id := range ids {
		eff := store.Effective(st, id)
		pk := make([]string, 0, len(eff))
		for _, e := range eff {
			pk = append(pk, e.Package)
		}
		f.compatSaw[id] = pk
	}
	return f.problems, f.unchecked
}

type ring struct{ lines []string }

func (r ring) Lines() []string { return r.lines }

func setup(t *testing.T) (srv *httptest.Server, s *Server, fb *fakeBackend) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile("../patches/testdata/patches-list.json")
	list, _ := patches.ParseList(data)
	_ = st.SeedSources([]string{"owner/default"}, false)
	fb = &fakeBackend{lists: map[string]*patches.List{defSrc: list}}
	s = &Server{Store: st, Backend: fb, Log: ring{[]string{"line one", "line two"}}, Version: "test"}
	srv = httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, s, fb
}

func do(t *testing.T, srv *httptest.Server, method, path, body string, hdr map[string]string) (status int, respBody string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), method, srv.URL+path, strings.NewReader(body))
	if body != "" || method == "POST" || method == "PUT" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if k == "Host" { // net/http only honours req.Host, not a Host header entry
			req.Host = v
			continue
		}
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPageAndHealth(t *testing.T) {
	srv, _, _ := setup(t)
	code, body := do(t, srv, "GET", "/", "", nil)
	if code != 200 || !strings.Contains(body, "TV Patcher") {
		t.Errorf("%d %.80q", code, body)
	}
	if code, body := do(t, srv, "GET", "/api/health", "", nil); code != 200 || body != "ok" {
		t.Errorf("%d %q", code, body)
	}
	if code, _ := do(t, srv, "GET", "/nope", "", nil); code != 404 {
		t.Errorf("unknown path: %d", code)
	}
}

func TestDeviceLifecycleAndState(t *testing.T) {
	srv, s, fb := setup(t)
	d, err := s.Store.AddDevice("Living room", "10.0.0.6")
	if err != nil || d.ID != "living-room" {
		t.Fatalf("%+v %v", d, err)
	}
	if code, body := do(t, srv, "PUT", "/api/devices/living-room/apps", `{"apps":["com.netflix.ninja","com.amazon.amazonvideo.livingroom"]}`, nil); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	fb.status = runner.Status{Results: []runner.Result{{Device: "Living room", Message: "ok", OK: true}}}
	code, body := do(t, srv, "GET", "/api/state", "", nil)
	var st struct {
		Apps    []map[string]any `json:"apps"`
		Devices []struct {
			ID   string            `json:"id"`
			Apps []store.AppChoice `json:"apps"`
			Last []runner.Result   `json:"last"`
		} `json:"devices"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil || code != 200 {
		t.Fatalf("%d %v %s", code, err, body)
	}
	if len(st.Apps) != 17 || len(st.Devices) != 1 || len(st.Devices[0].Apps) != 2 || len(st.Devices[0].Last) != 1 {
		t.Errorf("apps %d devices %+v", len(st.Apps), st.Devices)
	}
	if code, _ := do(t, srv, "DELETE", "/api/devices/living-room", "", nil); code != 200 {
		t.Errorf("delete: %d", code)
	}
	if code, _ := do(t, srv, "DELETE", "/api/devices/living-room", "", nil); code != 404 {
		t.Errorf("delete again: %d", code)
	}
}

func TestInputValidation(t *testing.T) {
	srv, s, fb := setup(t)
	_, _ = s.Store.AddDevice("TV", "10.0.0.6")
	bad := []struct{ method, path, body string }{
		{"PUT", "/api/devices/tv/apps", `{"apps":["com.evil.unknown"]}`},
		{"POST", "/api/run", `{"device":"nope"}`},
	}
	for _, c := range bad {
		if code, body := do(t, srv, c.method, c.path, c.body, nil); code < 400 || code >= 500 {
			t.Errorf("%s %s %s -> %d %s (want a 4xx)", c.method, c.path, c.body, code, body)
		}
	}
	if len(fb.triggered) != 0 {
		t.Error("bad requests must not reach the scheduler")
	}
	if got := len(s.Store.Settings().Devices); got != 1 {
		t.Errorf("devices %d: bad requests must not change anything", got)
	}
}

func TestOversizedBodyIsRejected(t *testing.T) {
	srv, _, _ := setup(t)
	big := `{"name":"` + strings.Repeat("a", 100_000) + `"}`
	if code, _ := do(t, srv, "POST", "/api/sets", big, nil); code != http.StatusRequestEntityTooLarge {
		t.Errorf("got %d", code)
	}
}

func TestCrossSiteProtections(t *testing.T) {
	srv, s, _ := setup(t)
	host := strings.TrimPrefix(srv.URL, "http://")
	body := `{"auto":true}`
	// another web page: its Origin does not match our Host
	if code, _ := do(t, srv, "PUT", "/api/pairing", body, map[string]string{"Origin": "https://evil.example"}); code != 403 {
		t.Errorf("foreign origin: %d", code)
	}
	// a plain HTML form cannot send application/json
	if code, _ := do(t, srv, "PUT", "/api/pairing", body, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}); code != 415 {
		t.Errorf("form post: %d", code)
	}
	// same-origin is fine
	if code, b := do(t, srv, "PUT", "/api/pairing", body, map[string]string{"Origin": "http://" + host}); code != 200 {
		t.Errorf("same origin: %d %s", code, b)
	}
	// DNS rebinding: an attacker's name pointing at this machine
	if code, _ := do(t, srv, "GET", "/api/state", "", map[string]string{"Host": "evil.example.com"}); code != 403 {
		t.Errorf("rebinding host: %d", code)
	}
	// named access is allowed only for configured suffixes
	s.AllowedHostSuffixes = []string{".sloccy.com"}
	if code, _ := do(t, srv, "GET", "/api/health", "", map[string]string{"Host": "tvpatcher.sloccy.com"}); code != 200 {
		t.Errorf("allowed suffix: %d", code)
	}
	if code, _ := do(t, srv, "GET", "/api/health", "", map[string]string{"Host": "sloccy.com.evil.net"}); code != 403 {
		t.Errorf("suffix must match the end: %d", code)
	}
	// a suffix written without the leading dot means the same thing: it still has to be a whole
	// label, or an attacker registers evil-sloccy.com and rebinds it to this machine
	s.AllowedHostSuffixes = []string{"sloccy.com"}
	for host, want := range map[string]int{"sloccy.com": 200, "tv.sloccy.com": 200, "evil-sloccy.com": 403} {
		if code, _ := do(t, srv, "GET", "/api/health", "", map[string]string{"Host": host}); code != want {
			t.Errorf("%s: got %d, want %d", host, code, want)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	srv, _, _ := setup(t)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/", http.NoBody)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'none'") ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "img-src 'self'") {
		t.Errorf("headers %v", resp.Header)
	}
}

func TestFaviconIsServedAsAFile(t *testing.T) {
	srv, _, _ := setup(t)
	for _, p := range []string{"/favicon.svg", "/favicon.ico"} {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+p, http.NoBody)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/svg+xml" || !strings.HasPrefix(string(b), "<svg") {
			t.Errorf("%s: %d %q %q", p, resp.StatusCode, resp.Header.Get("Content-Type"), b)
		}
	}
	if code, b := do(t, srv, "GET", "/", "", nil); code != 200 || !strings.Contains(b, `href="/favicon.svg"`) {
		t.Errorf("index does not link /favicon.svg: %d", code)
	}
}

func TestRunAndLog(t *testing.T) {
	srv, s, fb := setup(t)
	_, _ = s.Store.AddDevice("TV", "10.0.0.6")
	if code, _ := do(t, srv, "POST", "/api/run", `{"device":"tv","force":true}`, nil); code != 202 {
		t.Errorf("run: %d", code)
	}
	if code, _ := do(t, srv, "POST", "/api/run", ``, nil); code != 202 {
		t.Errorf("run with no body: %d", code)
	}
	if len(fb.triggered) != 2 || fb.triggered[0].DeviceID != "tv" || !fb.triggered[0].Force || !fb.triggered[0].Manual {
		t.Errorf("%+v", fb.triggered)
	}
	fb.queueFull = true
	if code, _ := do(t, srv, "POST", "/api/run", `{}`, nil); code != 409 {
		t.Errorf("queued: %d", code)
	}
	if code, b := do(t, srv, "GET", "/api/log", "", nil); code != 200 || !strings.Contains(b, "line two") {
		t.Errorf("%d %s", code, b)
	}
}

func TestAppListNotLoadedYet(t *testing.T) {
	srv, s, fb := setup(t)
	fb.lists = nil
	_, _ = s.Store.AddDevice("TV", "10.0.0.6")
	if code, _ := do(t, srv, "PUT", "/api/devices/tv/apps", `{"apps":["com.netflix.ninja"]}`, nil); code != 503 {
		t.Errorf("got %d", code)
	}
	if code, b := do(t, srv, "GET", "/api/state", "", nil); code != 200 || !strings.Contains(b, `"apps":[]`) {
		t.Errorf("%d %s", code, b)
	}
}

func TestNoSecretsInResponses(t *testing.T) {
	srv, _, _ := setup(t)
	t.Setenv("TELEGRAM_BOT_TOKEN", "SECRET123")
	for _, p := range []string{"/api/state", "/api/log", "/"} {
		if _, body := do(t, srv, "GET", p, "", nil); strings.Contains(body, "SECRET123") || strings.Contains(strings.ToLower(body), "keystore") && p != "/" {
			t.Errorf("%s leaked something: %.100s", p, body)
		}
	}
}

func TestDeviceCardCarriesCPUInfo(t *testing.T) {
	srv, s, _ := setup(t)
	d, _ := s.Store.AddDevice("Bedroom", "10.0.0.7")
	_ = s.Store.SetDeviceInfo(d.ID, store.DeviceInfo{ABIs: []string{"arm64-v8a", "armeabi-v7a", "armeabi"}, SDK: 34, SeenAt: "now"})
	_, body := do(t, srv, "GET", "/api/state", "", nil)
	var st struct {
		Devices []struct {
			Info *store.DeviceInfo `json:"info"`
			Is64 bool              `json:"is64"`
		} `json:"devices"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil || len(st.Devices) != 1 || !st.Devices[0].Is64 || st.Devices[0].Info == nil || st.Devices[0].Info.SDK != 34 {
		t.Errorf("%v %s", err, body)
	}
	d2, _ := s.Store.AddDevice("Old box", "10.0.0.8")
	_ = s.Store.SetDeviceInfo(d2.ID, store.DeviceInfo{ABIs: []string{"armeabi-v7a", "armeabi"}, SDK: 31})
	_, body = do(t, srv, "GET", "/api/state", "", nil)
	if !strings.Contains(body, `"is64":false`) {
		t.Errorf("a 32-bit box must not be reported as 64-bit: %s", body)
	}
}

// ---- patch sources ----

func twoSources(t *testing.T, s *Server, fb *fakeBackend) store.Source {
	t.Helper()
	src, err := s.Store.AddSource("MorpheApp/morphe-patches", false, true)
	if err != nil {
		t.Fatal(err)
	}
	st := map[string][]string{"com.google.android.youtube": {"20.1.0"}, "com.netflix.ninja": {"1.0"}}
	fb.lists[src.ID] = patches.FromCLI("v1.48.0", st, st, nil)
	return src
}

func TestStateMergesAppsAcrossSourcesDefaultFirst(t *testing.T) {
	srv, s, fb := setup(t)
	src := twoSources(t, s, fb)
	_, body := do(t, srv, "GET", "/api/state", "", nil)
	var st struct {
		Apps []struct {
			Package string `json:"package"`
			Name    string `json:"name"`
			Sources []struct {
				ID     string `json:"id"`
				Target string `json:"target"`
			} `json:"sources"`
		} `json:"apps"`
		Sources []map[string]any `json:"sources"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Apps) != 18 { // 17 from the default source + YouTube; Netflix appears once with two sources
		t.Errorf("apps %d", len(st.Apps))
	}
	for _, a := range st.Apps {
		switch a.Package {
		case "com.netflix.ninja":
			if len(a.Sources) != 2 || a.Sources[0].ID != defSrc || a.Sources[1].ID != src.ID || a.Name != "Netflix Android TV" {
				t.Errorf("netflix %+v", a)
			}
		case "com.google.android.youtube":
			if len(a.Sources) != 1 || a.Sources[0].ID != src.ID {
				t.Errorf("youtube %+v", a)
			}
		}
	}
	if len(st.Sources) != 2 || st.Sources[1]["allow_phone"] != true {
		t.Errorf("sources %v", st.Sources)
	}
}

func TestAddSourceFlow(t *testing.T) {
	srv, s, fb := setup(t)
	good := `{"repo":"MorpheApp/morphe-patches","trust":true}`
	if code, _ := do(t, srv, "POST", "/api/sources", `{"repo":"MorpheApp/morphe-patches"}`, nil); code != 400 {
		t.Errorf("without the trust confirmation: %d", code)
	}
	for _, bad := range []string{`{"repo":"nope","trust":true}`, `{"repo":"a/b/c","trust":true}`, `{"repo":"-x/y;z","trust":true}`, `{"repo":"","trust":true}`, `{"repo":"a/b","trust":true,"extra":1}`} {
		if code, _ := do(t, srv, "POST", "/api/sources", bad, nil); code != 400 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	if len(fb.checked) != 0 {
		t.Error("invalid input must not cause GitHub lookups")
	}
	fb.checkErr = errors.New("no release with an .mpp asset")
	if code, b := do(t, srv, "POST", "/api/sources", good, nil); code != http.StatusBadGateway || !strings.Contains(b, ".mpp") {
		t.Errorf("a repo without a bundle: %d %s", code, b)
	}
	if len(s.Store.Settings().Sources) != 1 {
		t.Error("a refused repository must not be saved")
	}
	fb.checkErr = nil
	if code, b := do(t, srv, "POST", "/api/sources", `{"repo":"https://github.com/MorpheApp/morphe-patches/","trust":true,"allow_phone":true}`, nil); code != 201 || !strings.Contains(b, `"allow_phone":true`) {
		t.Fatalf("a full GitHub URL is fine: %d %s", code, b)
	}
	if got := s.Store.Settings().Sources; len(got) != 2 || got[1].Repo != "MorpheApp/morphe-patches" || !got[1].AllowPhone {
		t.Errorf("%+v", got)
	}
	for range 50 { // the refresh runs in the background
		if fb.refreshed.Load() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if fb.refreshed.Load() == 0 {
		t.Error("adding a source should load its app list")
	}
	if code, _ := do(t, srv, "POST", "/api/sources", good, nil); code != 400 {
		t.Errorf("duplicate: %d", code)
	}
}

func TestOwnerAllowListWhenSet(t *testing.T) {
	srv, s, fb := setup(t)
	s.AllowedOwners = []string{"morpheapp"}
	if code, b := do(t, srv, "POST", "/api/sources", `{"repo":"someone-else/patches","trust":true}`, nil); code != 403 || !strings.Contains(b, "PATCH_SOURCES_ALLOWED_OWNERS") {
		t.Errorf("%d %s", code, b)
	}
	if len(fb.checked) != 0 {
		t.Error("a disallowed owner is refused before any network call")
	}
	if code, _ := do(t, srv, "POST", "/api/sources", `{"repo":"MorpheApp/morphe-patches","trust":true}`, nil); code != 201 {
		t.Errorf("allowed owner (any case): %d", code)
	}
}

func TestRemoveSource(t *testing.T) {
	srv, s, fb := setup(t)
	src := twoSources(t, s, fb)
	d, _ := s.Store.AddDevice("TV", "10.0.0.6")
	_ = s.Store.SetApps(d.ID, []store.AppChoice{{Package: "com.google.android.youtube", Source: src.ID}, {Package: "com.netflix.ninja"}})
	if code, _ := do(t, srv, "DELETE", "/api/sources/nope", "", nil); code != 404 {
		t.Errorf("unknown: %d", code)
	}
	if code, b := do(t, srv, "DELETE", "/api/sources/"+src.ID, "", nil); code != 200 || !strings.Contains(b, `"apps_dropped":1`) {
		t.Errorf("%d %s", code, b)
	}
	if apps := s.Store.Settings().Devices[0].Apps; len(apps) != 1 || apps[0].Package != "com.netflix.ninja" {
		t.Errorf("%+v", apps)
	}
}

func TestSetAppsWithSourceChoices(t *testing.T) {
	srv, s, fb := setup(t)
	src := twoSources(t, s, fb)
	_, _ = s.Store.AddDevice("TV", "10.0.0.6")
	ok := `{"apps":[{"package":"com.google.android.youtube","source":"` + src.ID + `"},{"package":"com.netflix.ninja","source":"owner-default"},"com.disney.disneyplus"]}`
	if code, b := do(t, srv, "PUT", "/api/devices/tv/apps", ok, nil); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	if apps := s.Store.Settings().Devices[0].Apps; len(apps) != 3 || apps[0].Package != "com.disney.disneyplus" || apps[0].Source != defSrc {
		t.Errorf("a plain package name means the default source: %+v", apps)
	}
	bad := map[string]int{
		`{"apps":[{"package":"com.netflix.ninja","source":"ghost"}]}`:                  400,
		`{"apps":[{"package":"com.google.android.youtube","source":"owner-default"}]}`: 400, // not in that source's bundle
		`{"apps":[{"package":"com.not.real","source":"` + src.ID + `"}]}`:              400,
	}
	for body, want := range bad {
		if code, _ := do(t, srv, "PUT", "/api/devices/tv/apps", body, nil); code != want {
			t.Errorf("%s: %d", body, code)
		}
	}
	delete(fb.lists, src.ID) // a source whose list has not loaded yet
	if code, _ := do(t, srv, "PUT", "/api/devices/tv/apps", ok, nil); code != 503 {
		t.Errorf("unloaded source: %d", code)
	}
}

func TestTheFirstRepositoryCanBeRemovedToo(t *testing.T) {
	srv, s, _ := setup(t)
	if code, _ := do(t, srv, "DELETE", "/api/sources/"+defSrc, "", nil); code != 200 {
		t.Fatalf("every patch source is removable: %d", code)
	}
	if len(s.Store.Settings().Sources) != 0 {
		t.Error("source still there")
	}
	_, body := do(t, srv, "GET", "/api/state", "", nil)
	if !strings.Contains(body, `"sources":[]`) || !strings.Contains(body, `"apps":[]`) {
		t.Errorf("an empty configuration should render, not crash: %s", body)
	}
}

func TestStateShowsAnUnreachableSourcesWarning(t *testing.T) {
	srv, _, fb := setup(t)
	fb.status = runner.Status{Sources: []runner.SourceStatus{{ID: defSrc, Repo: "owner/default", Tag: "v1", Warning: "HTTP 404. Using the last good bundle (v1)"}}}
	_, body := do(t, srv, "GET", "/api/state", "", nil)
	if !strings.Contains(body, `"warning":"HTTP 404. Using the last good bundle (v1)"`) {
		t.Errorf("%s", body)
	}
}

// ---- app sets ----

func twoTVs(t *testing.T, s *Server) (first, second store.Device) {
	t.Helper()
	a, _ := s.Store.AddDevice("Living room", "10.0.0.6")
	b, _ := s.Store.AddDevice("Bedroom", "10.0.0.7")
	return a, b
}

func TestCreateASetAndGiveItToBothTVs(t *testing.T) {
	srv, s, fb := setup(t)
	a, b := twoTVs(t, s)
	fb.unchecked = []string{"Bedroom has not been reached yet"}
	body := `{"name":"Streaming","apps":[{"package":"com.netflix.ninja"},"com.disney.disneyplus"],"devices":["` + a.ID + `","` + b.ID + `"]}`
	code, resp := do(t, srv, "POST", "/api/sets", body, nil)
	if code != 201 || !strings.Contains(resp, `"unchecked":["Bedroom has not been reached yet"]`) {
		t.Fatalf("%d %s", code, resp)
	}
	for _, d := range []store.Device{a, b} {
		if got := strings.Join(fb.compatSaw[d.ID], ","); got != "com.disney.disneyplus,com.netflix.ninja" {
			t.Errorf("the check must see what %s would receive (before saving): %q", d.Name, got)
		}
		if got := s.Store.EffectiveApps(d.ID); len(got) != 2 || got[0].Via != "set:streaming" {
			t.Errorf("%s: %+v", d.Name, got)
		}
	}
	if sets := s.Store.Settings().Sets; len(sets) != 1 || sets[0].Apps[0].Source != defSrc {
		t.Errorf("%+v", sets)
	}
}

func TestBlockedSaveSavesNothing(t *testing.T) {
	srv, s, fb := setup(t)
	a, b := twoTVs(t, s)
	fb.problems = []runner.Problem{{Device: "Bedroom", Package: "com.netflix.ninja", Name: "Netflix", Reason: "Netflix only has armeabi-v7a builds; Bedroom runs arm64-v8a"}}
	body := `{"name":"Streaming","apps":[{"package":"com.netflix.ninja"}],"devices":["` + a.ID + `","` + b.ID + `"]}`
	code, resp := do(t, srv, "POST", "/api/sets", body, nil)
	if code != http.StatusConflict {
		t.Fatalf("%d %s", code, resp)
	}
	var got struct {
		Error    string           `json:"error"`
		Problems []runner.Problem `json:"problems"`
	}
	if err := json.Unmarshal([]byte(resp), &got); err != nil || len(got.Problems) != 1 || got.Problems[0].Device != "Bedroom" || !strings.Contains(got.Error, "not saved") {
		t.Errorf("%v %+v", err, got)
	}
	if len(s.Store.Settings().Sets) != 0 || len(s.Store.EffectiveApps(a.ID)) != 0 {
		t.Error("a blocked save must change nothing, for any device")
	}
	// the same set for the device that can run it is accepted
	fb.problems = nil
	if code, _ := do(t, srv, "POST", "/api/sets", `{"name":"Streaming","apps":[{"package":"com.netflix.ninja"}],"devices":["`+a.ID+`"]}`, nil); code != 201 {
		t.Errorf("%d", code)
	}
	// editing the set so it would break a device is blocked as well, and leaves the set as it was
	fb.problems = []runner.Problem{{Device: "Living room", Package: "com.disney.disneyplus", Name: "Disney+", Reason: "x"}}
	if code, _ := do(t, srv, "PUT", "/api/sets/streaming", `{"name":"Streaming","apps":[{"package":"com.disney.disneyplus"}]}`, nil); code != 409 {
		t.Errorf("%d", code)
	}
	if apps := s.Store.Settings().Sets[0].Apps; len(apps) != 1 || apps[0].Package != "com.netflix.ninja" {
		t.Errorf("%+v", apps)
	}
}

func TestEditingASetChecksWhoUsesItAndNewDevices(t *testing.T) {
	srv, s, fb := setup(t)
	a, b := twoTVs(t, s)
	_, _ = s.Store.AddSet("Streaming", []store.AppChoice{{Package: "com.netflix.ninja"}}, []string{a.ID})
	// change the apps without naming devices: the device using it is checked
	if code, _ := do(t, srv, "PUT", "/api/sets/streaming", `{"name":"Streaming","apps":[{"package":"com.disney.disneyplus"}]}`, nil); code != 200 {
		t.Fatalf("%d", code)
	}
	if _, ok := fb.compatSaw[a.ID]; !ok {
		t.Error("the device that already uses the set must be checked")
	}
	if got := strings.Join(fb.compatSaw[a.ID], ","); got != "com.disney.disneyplus" {
		t.Errorf("%q", got)
	}
	// push it to the second TV as well in the same save
	if code, _ := do(t, srv, "PUT", "/api/sets/streaming", `{"name":"Streaming","apps":[{"package":"com.disney.disneyplus"}],"devices":["`+a.ID+`","`+b.ID+`"]}`, nil); code != 200 {
		t.Fatalf("%d", code)
	}
	if got := s.Store.EffectiveApps(b.ID); len(got) != 1 {
		t.Errorf("%+v", got)
	}
	// and take it off the first
	if code, _ := do(t, srv, "PUT", "/api/sets/streaming", `{"name":"Streaming","apps":[{"package":"com.disney.disneyplus"}],"devices":["`+b.ID+`"]}`, nil); code != 200 {
		t.Fatalf("%d", code)
	}
	if got := s.Store.EffectiveApps(a.ID); len(got) != 0 {
		t.Errorf("%+v", got)
	}
	if code, _ := do(t, srv, "PUT", "/api/sets/ghost", `{"name":"x","apps":[]}`, nil); code != 404 {
		t.Errorf("unknown set: %d", code)
	}
}

func TestDeviceSetsAndExtrasAreCheckedToo(t *testing.T) {
	srv, s, fb := setup(t)
	a, _ := twoTVs(t, s)
	_, _ = s.Store.AddSet("Streaming", []store.AppChoice{{Package: "com.netflix.ninja"}}, nil)
	if code, _ := do(t, srv, "PUT", "/api/devices/"+a.ID+"/sets", `{"sets":["streaming"]}`, nil); code != 200 {
		t.Fatalf("%d", code)
	}
	if got := strings.Join(fb.compatSaw[a.ID], ","); got != "com.netflix.ninja" {
		t.Errorf("%q", got)
	}
	for _, c := range []struct{ path, body string }{
		{"/api/devices/" + a.ID + "/sets", `{"sets":["ghost"]}`},
		{"/api/devices/ghost/sets", `{"sets":[]}`},
	} {
		if code, _ := do(t, srv, "PUT", c.path, c.body, nil); code < 400 || code >= 500 {
			t.Errorf("%s: %d", c.path, code)
		}
	}
	fb.problems = []runner.Problem{{Device: "Living room", Package: "com.disney.disneyplus", Name: "Disney+", Reason: "x"}}
	if code, _ := do(t, srv, "PUT", "/api/devices/"+a.ID+"/apps", `{"apps":[{"package":"com.disney.disneyplus"}]}`, nil); code != 409 {
		t.Errorf("extras are checked: %d", code)
	}
	if got := s.Store.Settings().Devices[0].Apps; len(got) != 0 {
		t.Errorf("%+v", got)
	}
	if code, _ := do(t, srv, "PUT", "/api/devices/"+a.ID+"/sets", `{"sets":["streaming"]}`, nil); code != 409 {
		t.Errorf("a set that breaks the device is refused: %d", code)
	}
}

func TestSetValidationAndRemoval(t *testing.T) {
	srv, s, fb := setup(t)
	a, _ := twoTVs(t, s)
	bad := map[string]int{
		`{"name":"","apps":[]}`:                                                  400,
		`{"name":"x","apps":[{"package":"com.not.real"}]}`:                       400,
		`{"name":"x","apps":[{"package":"com.netflix.ninja","source":"ghost"}]}`: 400,
		`{"name":"x","apps":[],"devices":["ghost"]}`:                             400,
		`{"name":"x","apps":[],"extra":1}`:                                       400,
		`{"name":"` + strings.Repeat("n", 70) + `","apps":[]}`:                   400,
	}
	for body, want := range bad {
		if code, _ := do(t, srv, "POST", "/api/sets", body, nil); code != want {
			t.Errorf("%s: %d", body, code)
		}
	}
	if len(s.Store.Settings().Sets) != 0 {
		t.Error("nothing saved")
	}
	if code, _ := do(t, srv, "POST", "/api/sets", `{"name":"Empty","apps":[]}`, nil); code != 201 {
		t.Errorf("an empty set is allowed: %d", code)
	}
	if code, _ := do(t, srv, "POST", "/api/sets", `{"name":"empty","apps":[]}`, nil); code != 400 {
		t.Errorf("names are unique: %d", code)
	}
	delete(fb.lists, defSrc)
	if code, _ := do(t, srv, "POST", "/api/sets", `{"name":"S2","apps":[{"package":"com.netflix.ninja"}]}`, nil); code != 503 {
		t.Errorf("source not loaded: %d", code)
	}
	_ = a
	if code, _ := do(t, srv, "DELETE", "/api/sets/empty", "", nil); code != 200 {
		t.Errorf("delete: %d", code)
	}
	if code, _ := do(t, srv, "DELETE", "/api/sets/empty", "", nil); code != 404 {
		t.Errorf("delete again: %d", code)
	}
	if code, _ := do(t, srv, "POST", "/api/sets", `{"name":"x","apps":[]}`, map[string]string{"Origin": "https://evil.example"}); code != 403 {
		t.Errorf("cross-origin: %d", code)
	}
}

func TestStateShowsSetsAndWhereEachAppComesFrom(t *testing.T) {
	srv, s, _ := setup(t)
	a, b := twoTVs(t, s)
	_, _ = s.Store.AddSet("Streaming", []store.AppChoice{{Package: "com.netflix.ninja"}}, []string{a.ID, b.ID})
	_ = s.Store.SetApps(a.ID, []store.AppChoice{{Package: "com.disney.disneyplus"}})
	_, body := do(t, srv, "GET", "/api/state", "", nil)
	var st struct {
		Sets []struct {
			ID      string   `json:"id"`
			Devices []string `json:"devices"`
		} `json:"sets"`
		Devices []struct {
			ID        string `json:"id"`
			Effective []struct {
				Package string `json:"package"`
				Via     string `json:"via"`
			} `json:"effective"`
			Sets []string `json:"sets"`
		} `json:"devices"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Sets) != 1 || len(st.Sets[0].Devices) != 2 {
		t.Errorf("%+v", st.Sets)
	}
	living := make([]string, 0, len(st.Devices[0].Effective))
	for _, e := range st.Devices[0].Effective {
		living = append(living, e.Package+"<"+e.Via)
	}
	if strings.Join(living, " ") != "com.disney.disneyplus<device com.netflix.ninja<set:streaming" || len(st.Devices[0].Sets) != 1 {
		t.Errorf("%v", living)
	}
}

func TestStateCarriesLearningAndWarningsAndAnETag(t *testing.T) {
	srv, _, fb := setup(t)
	fb.learning = runner.Learning{Pending: []string{"Netflix"}}
	fb.warnings = []runner.Problem{{Device: "TV", Package: "com.netflix.ninja", Name: "Netflix", Reason: "x"}}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/api/state", http.NoBody)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	etag := resp.Header.Get("ETag")
	if etag == "" || !strings.Contains(string(b), `"pending":["Netflix"]`) || !strings.Contains(string(b), `"warnings":[{`) {
		t.Fatalf("%q %s", etag, b)
	}
	if code, _ := do(t, srv, "GET", "/api/state", "", map[string]string{"If-None-Match": etag}); code != http.StatusNotModified {
		t.Errorf("unchanged state should be 304, got %d", code)
	}
	fb.learning = runner.Learning{}
	if code, _ := do(t, srv, "GET", "/api/state", "", map[string]string{"If-None-Match": etag}); code != 200 {
		t.Errorf("changed state must be sent again, got %d", code)
	}
	if code, _ := do(t, srv, "GET", "/", "", nil); code != 200 {
		t.Fatal(code)
	}
}

func TestOverlappingSavesDoNotStartMoreWork(t *testing.T) {
	srv, s, fb := setup(t)
	_, _ = s.Store.AddDevice("TV", "10.0.0.6")
	fb.hold = make(chan struct{})
	body := `{"apps":["com.netflix.ninja"]}`
	first := make(chan int, 1)
	go func() { code, _ := do(t, srv, "PUT", "/api/devices/tv/apps", body, nil); first <- code }()
	for fb.compatN.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	for range 5 {
		if code, b := do(t, srv, "PUT", "/api/devices/tv/apps", body, nil); code != http.StatusConflict || !strings.Contains(b, "still being checked") {
			t.Errorf("%d %s", code, b)
		}
	}
	close(fb.hold)
	if code := <-first; code != 200 {
		t.Errorf("the first save should finish normally: %d", code)
	}
	if fb.compatN.Load() != 1 {
		t.Errorf("only one check ran, got %d", fb.compatN.Load())
	}
}

// A pair request that fails validation must say which field was wrong. The old message named both
// at once, so a form that had silently lost the port read as "you typed it wrong".
type fakeNotifier struct {
	on  bool
	err error
}

func (f fakeNotifier) Configured() bool             { return f.on }
func (f fakeNotifier) Test(_ context.Context) error { return f.err }

func TestNotifyTestRoute(t *testing.T) {
	srv, s, _ := setup(t)
	if code, _ := do(t, srv, "POST", "/api/notify/test", "", nil); code != http.StatusConflict {
		t.Errorf("unconfigured: %d", code)
	}
	s.Notifier = fakeNotifier{on: true}
	if code, body := do(t, srv, "POST", "/api/notify/test", "", nil); code != http.StatusOK || !strings.Contains(body, "Test message sent") {
		t.Errorf("sent: %d %s", code, body)
	}
	_, state := do(t, srv, "GET", "/api/state", "", nil)
	if !strings.Contains(state, `"notify":{"configured":true,`) {
		t.Errorf("state: %s", state)
	}
	s.Notifier = fakeNotifier{on: true, err: errors.New("Telegram answered HTTP 401")}
	if code, body := do(t, srv, "POST", "/api/notify/test", "", nil); code != http.StatusBadGateway || !strings.Contains(body, "refused") {
		t.Errorf("refused: %d %s", code, body)
	}
}

func TestPlanForCoversEachKind(t *testing.T) {
	data, _ := os.ReadFile("../patches/testdata/patches-list.json")
	list, _ := patches.ParseList(data)
	lists := map[string]*patches.List{"s": list}
	var pkg, target string
	for _, a := range list.Apps {
		if a.Target != "" {
			pkg, target = a.Package, a.Target
			break
		}
	}
	tags := map[string]string{"s": "v2"}
	e := store.EffectiveApp{AppChoice: store.AppChoice{Package: pkg, Source: "s"}}
	no := false
	cases := []struct {
		name string
		in   store.Install
		have bool
		ov   store.Override
		want string
	}{
		{"new", store.Install{}, false, store.Override{}, "new"},
		{"update", store.Install{APKVersion: "0.0.1", PatchesVersion: "v2"}, true, store.Override{}, "update"},
		{"rollback", store.Install{APKVersion: "9999.0.0", PatchesVersion: "v2"}, true, store.Override{}, "rollback"},
		{"blocked", store.Install{APKVersion: "9999.0.0", PatchesVersion: "v2"}, true, store.Override{AllowUninstall: &no}, "blocked"},
		{"patches", store.Install{APKVersion: target, PatchesVersion: "v1"}, true, store.Override{}, "patches"},
		{"current", store.Install{APKVersion: target, PatchesVersion: "v2"}, true, store.Override{}, "current"},
	}
	for _, c := range cases {
		st := store.Settings{Overrides: map[string]store.Override{pkg: c.ov}}
		p, ok := planFor(st, lists, tags, e, c.in, c.have)
		if !ok || p.Kind != c.want || p.Target != target {
			t.Errorf("%s: got %+v ok=%v", c.name, p, ok)
		}
	}
	if _, ok := planFor(store.Settings{}, lists, tags, store.EffectiveApp{AppChoice: store.AppChoice{Package: pkg, Source: "gone"}}, store.Install{}, false); ok {
		t.Error("a missing source should give no plan")
	}
}

func TestPatchChoiceIsSavedShownAndValidated(t *testing.T) {
	srv, s, _ := setup(t)
	const pkg = "com.disney.disneyplus"
	_, body := do(t, srv, "GET", "/api/state", "", nil)
	var st struct {
		Apps []struct {
			Package string `json:"package"`
			Sources []struct {
				Patches []struct {
					Name    string `json:"name"`
					Default bool   `json:"default"`
				} `json:"patches"`
			} `json:"sources"`
		} `json:"apps"`
		Choice map[string]struct {
			Enable  []string `json:"enable"`
			Disable []string `json:"disable"`
		} `json:"patch_choice"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	offered := map[string]bool{}
	for _, a := range st.Apps {
		if a.Package == pkg {
			for _, p := range a.Sources[0].Patches {
				offered[p.Name] = p.Default
			}
		}
	}
	if def, ok := offered["Suppress Household Prompt"]; !ok || def {
		t.Fatalf("state should offer the opt-in patch: %v", offered)
	}
	if len(st.Choice) != 0 {
		t.Errorf("no choice yet: %v", st.Choice)
	}

	code, resp := do(t, srv, "PUT", "/api/apps/"+pkg+"/patches", `{"enable":["Suppress Household Prompt"],"disable":[]}`, nil)
	if code != http.StatusOK {
		t.Fatalf("save: %d %s", code, resp)
	}
	if ov := s.Store.Override(pkg); len(ov.Enable) != 1 || ov.Enable[0] != "Suppress Household Prompt" {
		t.Errorf("override %+v", ov)
	}
	_, body = do(t, srv, "GET", "/api/state", "", nil)
	if !strings.Contains(body, `"patch_choice":{"`+pkg+`":{"enable":["Suppress Household Prompt"],"disable":[],"saved_at":`) {
		t.Errorf("state: %s", body)
	}

	if code, resp = do(t, srv, "PUT", "/api/apps/"+pkg+"/patches", `{"enable":["Nope"],"disable":[]}`, nil); code != http.StatusBadRequest || !strings.Contains(resp, "Nope") {
		t.Errorf("unknown patch: %d %s", code, resp)
	}
	if code, _ = do(t, srv, "PUT", "/api/apps/not.an.app/patches", `{"enable":[],"disable":[]}`, nil); code != http.StatusNotFound {
		t.Errorf("unknown app: %d", code)
	}
	if code, _ = do(t, srv, "PUT", "/api/apps/"+pkg+"/patches", `{"enable":["Suppress Household Prompt"],"disable":["Suppress Household Prompt"]}`, nil); code != http.StatusBadRequest {
		t.Errorf("on and off at once: %d", code)
	}

	// back to the defaults removes the override altogether
	if code, _ = do(t, srv, "PUT", "/api/apps/"+pkg+"/patches", `{"enable":[],"disable":[]}`, nil); code != http.StatusOK {
		t.Fatal("reset")
	}
	if ov := s.Store.Override(pkg); len(ov.Enable)+len(ov.Disable) != 0 {
		t.Errorf("reset left %+v", ov)
	}
}

func TestAgentRoutesAreNotBehindThePageGuardsButThePageIs(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agent := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "agent") })
	s := &Server{Store: st, Backend: &fakeBackend{}, Log: ring{}, Version: "test", Agent: agent}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	// the TV is no web page: it sends no Origin, may use any content type, and is not held to the page's size limit
	if code, body := do(t, srv, "POST", "/agent/enroll", "x", map[string]string{"Content-Type": "text/plain"}); code != http.StatusOK || body != "agent" {
		t.Fatalf("/agent/enroll: %d %q", code, body)
	}
	if code, _ := do(t, srv, "GET", "/agent.apk", "", nil); code != http.StatusOK {
		t.Fatalf("/agent.apk: %d", code)
	}
	// the short download page is reachable by any Host name or by IP, with no allow-list involved
	for _, p := range []string{"/d", "/d/tv-patcher.apk"} {
		if code, _ := do(t, srv, "GET", p, "", map[string]string{"Host": "tv.sloccy.com"}); code != http.StatusOK {
			t.Fatalf("%s by name: %d", p, code)
		}
	}
	// the page keeps every guard, including for the new approval route
	if code, _ := do(t, srv, "POST", "/api/enrollments/x/approve", `{"code":"123456"}`, map[string]string{"Origin": "http://evil.example"}); code != http.StatusForbidden {
		t.Fatalf("a cross-origin approval got %d", code)
	}
	if code, _ := do(t, srv, "DELETE", "/api/enrollments/nope", "", nil); code != http.StatusNotFound {
		t.Fatalf("dismissing an unknown pairing got %d", code)
	}
	if code, _ := do(t, srv, "DELETE", "/api/enrollments/x", "", map[string]string{"Origin": "http://evil.example"}); code != http.StatusForbidden {
		t.Fatalf("a cross-origin dismissal got %d", code)
	}
	if code, _ := do(t, srv, "POST", "/api/enrollments/nope/approve", `{"code":"123456"}`, nil); code != http.StatusBadRequest {
		t.Fatalf("approving an unknown pairing got %d", code)
	}
}

func TestThePairingModeCanBeChangedFromThePage(t *testing.T) {
	srv, s, _ := setup(t)
	var state struct {
		Pairing struct {
			Auto bool `json:"auto"`
		} `json:"pairing"`
	}
	read := func() bool {
		_, body := do(t, srv, "GET", "/api/state", "", nil)
		_ = json.Unmarshal([]byte(body), &state)
		return state.Pairing.Auto
	}
	if !read() {
		t.Fatal("pairing by themselves is the default")
	}
	if code, _ := do(t, srv, "PUT", "/api/pairing", `{"auto":false}`, nil); code != http.StatusOK {
		t.Fatalf("PUT: %d", code)
	}
	if read() || !s.Store.ManualPairing() {
		t.Fatal("manual pairing was not switched on")
	}
	if code, _ := do(t, srv, "PUT", "/api/pairing", `{"auto":false}`, map[string]string{"Origin": "http://evil.example"}); code != http.StatusForbidden {
		t.Fatalf("a cross-origin change got %d", code)
	}
}

func TestInternetPairingRequestsAreMarkedAndDismissedTogether(t *testing.T) {
	srv, s, _ := setup(t)
	now := time.Now()
	if _, _, err := s.Store.NewEnrollment("lan tv", "", "192.168.1.9", nil, 34, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Store.NewRemoteEnrollment("stranger", "", "internet", nil, 34, now); err != nil {
		t.Fatal(err)
	}
	if code, body := do(t, srv, "GET", "/api/state", "", nil); code != http.StatusOK || !strings.Contains(body, `"remote":true`) {
		t.Fatalf("state: %d %s", code, body)
	}
	if code, _ := do(t, srv, "DELETE", "/api/enrollments", "", nil); code != http.StatusBadRequest {
		t.Fatalf("without ?remote=1: %d", code)
	}
	if code, body := do(t, srv, "DELETE", "/api/enrollments?remote=1", "", nil); code != http.StatusOK {
		t.Fatalf("dismiss all: %d %s", code, body)
	}
	if left := s.Store.Enrollments(now); len(left) != 1 || left[0].Name != "lan tv" {
		t.Fatalf("%+v", left)
	}
}

func TestWakeSettingsAreValidated(t *testing.T) {
	for _, c := range []struct {
		w  store.Wake
		ok bool
	}{
		{store.Wake{Enabled: true, Quiet: true, From: "22:00", To: "08:00"}, true},
		{store.Wake{Enabled: true, From: "00:00", To: "00:00"}, true},
		{store.Wake{Quiet: true, From: "09:00", To: "09:00"}, false},
		{store.Wake{Quiet: true, From: "25:00", To: "08:00"}, false},
		{store.Wake{Quiet: true, From: "9:00", To: "10:00"}, false},
		{store.Wake{Quiet: true}, false},
	} {
		if err := c.w.Validate(); (err == nil) != c.ok {
			t.Errorf("%+v: err = %v, want ok = %v", c.w, err, c.ok)
		}
	}
	if d := (store.Device{}).WakeSettings(); d.Enabled || !d.Quiet || d.Validate() != nil {
		t.Errorf("a device nobody has set up must not wake, and keeps the night free: %+v", d)
	}
}

const disney = "com.disney.disneyplus"

func kidsPatches(t *testing.T, s *Server) map[string]store.PatchChoice {
	t.Helper()
	const id = "kids"
	for _, set := range s.Store.Settings().Sets {
		if set.ID == id {
			return set.Patches
		}
	}
	t.Fatalf("no set %s", id)
	return nil
}

func TestASetCanHaveItsOwnPatchesAndGiveThemBack(t *testing.T) {
	srv, s, _ := setup(t)
	apps := `"apps":[{"package":"` + disney + `","source":"owner-default"}]`
	code, resp := do(t, srv, "POST", "/api/sets", `{"name":"Kids",`+apps+`,"patches":{"`+disney+`":{"enable":["Suppress Household Prompt"],"disable":[]}}}`, nil)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, resp)
	}
	if c := kidsPatches(t, s)[disney]; len(c.Enable) != 1 || c.SavedAt == 0 {
		t.Fatalf("%+v", c)
	}
	if ov := s.Store.Override(disney); len(ov.Enable) != 0 {
		t.Fatalf("a set's choice must not touch the default one: %+v", ov)
	}

	// an edit that says nothing about patches keeps them
	if code, resp = do(t, srv, "PUT", "/api/sets/kids", `{"name":"Children",`+apps+`}`, nil); code != 200 {
		t.Fatalf("rename: %d %s", code, resp)
	}
	if len(kidsPatches(t, s)) != 1 {
		t.Fatal("renaming the set dropped its patches")
	}
	// null goes back to the default choice
	if code, resp = do(t, srv, "PUT", "/api/sets/kids", `{"name":"Children",`+apps+`,"patches":{"`+disney+`":null}}`, nil); code != 200 {
		t.Fatalf("inherit: %d %s", code, resp)
	}
	if len(kidsPatches(t, s)) != 0 {
		t.Fatal("null did not remove the set's choice")
	}
	// custom with nothing changed is still custom: the source's defaults, whatever the default choice says
	if code, resp = do(t, srv, "PUT", "/api/sets/kids", `{"name":"Children",`+apps+`,"patches":{"`+disney+`":{"enable":[],"disable":[]}}}`, nil); code != 200 {
		t.Fatalf("empty custom: %d %s", code, resp)
	}
	if _, ok := kidsPatches(t, s)[disney]; !ok {
		t.Fatal("an empty custom choice must be kept apart from no choice")
	}
	// taking the app out of the set drops its choice
	if code, resp = do(t, srv, "PUT", "/api/sets/kids", `{"name":"Children","apps":[]}`, nil); code != 200 {
		t.Fatalf("remove app: %d %s", code, resp)
	}
	if len(kidsPatches(t, s)) != 0 {
		t.Fatal("the choice outlived the app in the set")
	}
}

func TestASetsPatchesAreCheckedAgainstItsOwnSource(t *testing.T) {
	srv, s, fb := setup(t)
	other, err := s.Store.AddSource("owner/other", false, false)
	if err != nil {
		t.Fatal(err)
	}
	l := patches.FromCLI("v1", nil, map[string][]string{disney: {"1.0"}}, nil)
	l.SetPatches(map[string][]patches.Patch{disney: {{Name: "Only in other", Default: true}}}, nil)
	fb.lists[other.ID] = l
	body := func(src, patch string) string {
		return `{"name":"X","apps":[{"package":"` + disney + `","source":"` + src + `"}],"patches":{"` + disney + `":{"enable":[],"disable":["` + patch + `"]}}}`
	}
	if code, resp := do(t, srv, "POST", "/api/sets", body(defSrc, "Only in other"), nil); code != 400 || !strings.Contains(resp, "unknown patch") {
		t.Fatalf("a patch from another source was accepted: %d %s", code, resp)
	}
	if len(s.Store.Settings().Sets) != 0 {
		t.Fatal("a refused save created the set")
	}
	if code, resp := do(t, srv, "POST", "/api/sets", body(other.ID, "Only in other"), nil); code != 201 {
		t.Fatalf("%d %s", code, resp)
	}
	for name, b := range map[string]string{
		"app not in the set": `{"name":"Y","apps":[],"patches":{"` + disney + `":{"enable":[],"disable":[]}}}`,
		"on and off":         `{"name":"Y","apps":[{"package":"` + disney + `","source":"` + other.ID + `"}],"patches":{"` + disney + `":{"enable":["Only in other"],"disable":["Only in other"]}}}`,
	} {
		if code, resp := do(t, srv, "POST", "/api/sets", b, nil); code != 400 {
			t.Errorf("%s: %d %s", name, code, resp)
		}
	}
}

func TestStateSaysWhosePatchesATVGets(t *testing.T) {
	srv, s, _ := setup(t)
	d, _ := s.Store.AddDevice("TV", "10.0.0.5")
	apps := []store.AppChoice{{Package: disney, Source: defSrc}}
	if _, err := s.Store.AddSetPatches("Kids", apps, []string{d.ID}, map[string]*store.PatchChoice{disney: {Enable: []string{"Suppress Household Prompt"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.AddSet("Living room", apps, []string{d.ID}); err != nil {
		t.Fatal(err)
	}
	_, body := do(t, srv, "GET", "/api/state", "", nil)
	if !strings.Contains(body, `"via":"set:kids","patches_from":"kids","also_in":["living-room"]`) {
		t.Fatalf("state: %s", body)
	}
}

func TestPlanShowsAChangedPatchChoice(t *testing.T) {
	srv, s, fb := setup(t)
	d, _ := s.Store.AddDevice("TV", "10.0.0.5")
	_ = s.Store.SetApps(d.ID, []store.AppChoice{{Package: disney, Source: defSrc}})
	e, _, _ := s.Store.NewEnrollment("TV", "TV", "10.0.0.5", nil, 34, time.Now())
	if _, err := s.Store.ApproveEnrollment(e.ID, e.Code, d.ID, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	app, _ := fb.lists[defSrc].App(disney)
	fb.status.Sources = []runner.SourceStatus{{ID: defSrc, Tag: "v1"}}
	_ = s.Store.SetInstall(d.ID, disney, store.Install{APKVersion: app.Target, PatchesVersion: "v1", PatchSource: defSrc})
	_ = s.Store.SetDesired(d.ID, disney, store.Desired{APKVersion: app.Target, PatchesVersion: "v1", PatchSource: defSrc})
	if _, body := do(t, srv, "GET", "/api/state", "", nil); !strings.Contains(body, `"kind":"current"`) {
		t.Fatalf("before: %s", body)
	}
	_ = s.Store.SetPatchChoice(disney, []string{"Suppress Household Prompt"}, nil)
	if _, body := do(t, srv, "GET", "/api/state", "", nil); !strings.Contains(body, `"kind":"choice"`) {
		t.Fatalf("after: %s", body)
	}
}

func TestKeystoreReminderStaysUntilDismissedAndComesBackForANewKey(t *testing.T) {
	srv, s, _ := setup(t)
	s.Keystore = filepath.Join(t.TempDir(), "morphe.keystore")
	has := func() bool {
		_, body := do(t, srv, "GET", "/api/state", "", nil)
		return strings.Contains(body, `"keystore":{"created":`)
	}
	if has() {
		t.Fatal("a reminder about a keystore that does not exist")
	}
	if code, _ := do(t, srv, "POST", "/api/keystore/ack", "{}", nil); code != 404 {
		t.Fatalf("ack with no keystore: %d", code)
	}
	if err := os.WriteFile(s.Keystore, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Fatal("no reminder")
	}
	if code, _ := do(t, srv, "POST", "/api/keystore/ack", "{}", nil); code != 200 {
		t.Fatalf("ack: %d", code)
	}
	if has() {
		t.Fatal("still reminding after it was dismissed")
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(s.Keystore, later, later); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Fatal("a new keystore must be reminded about")
	}
}

func TestAddFile(t *testing.T) {
	srv, _, fb := setup(t)
	octet := map[string]string{"Content-Type": "application/octet-stream"}
	if code, b := do(t, srv, "POST", "/api/apps/com.x/file?name=a.apkm", "app", octet); code != 200 || !strings.Contains(b, `"version":"1.0"`) {
		t.Fatalf("%d %s", code, b)
	}
	if len(fb.triggered) != 1 {
		t.Errorf("a run should start: %v", fb.triggered)
	}
	if code, b := do(t, srv, "POST", "/api/apps/com.x/file?name=a.apkm", "nope", octet); code != 422 || !strings.Contains(b, "bad file") {
		t.Errorf("%d %s", code, b)
	}
	// a form on another site can post text/plain without a preflight
	if code, _ := do(t, srv, "POST", "/api/apps/com.x/file?name=a.apkm", "app", map[string]string{"Content-Type": "text/plain"}); code != 415 {
		t.Errorf("want 415, got %d", code)
	}
	if code, _ := do(t, srv, "POST", "/api/run", "x", octet); code != 415 {
		t.Errorf("only the file route takes a raw body, got %d", code)
	}
}
