//go:build live

// Package e2e runs the real program from end to end: it finds and downloads an app on APKMirror, checks
// it, patches it with Morphe, and hands it to a client that does over HTTP what the app on a TV does.
// It uses the network and takes minutes per app, so it only runs when asked for: make e2e
package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/apk"
)

const base = "http://127.0.0.1:18196"

type obj = map[string]any

func call(t *testing.T, method, path, token string, body, out any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(t.Context(), method, base+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: HTTP %d %.300s", method, path, resp.StatusCode, data)
		}
	}
	return resp.StatusCode
}

type state struct {
	Status struct {
		Running   bool      `json:"running"`
		StartedAt time.Time `json:"started_at"`
		Results   []struct {
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		} `json:"results"`
	} `json:"status"`
	Apps    []struct{ Package, Name string } `json:"apps"`
	Devices []struct {
		ID     string `json:"id"`
		Health struct {
			State, Title string
			Reasons      []string
		} `json:"health"`
		History []obj `json:"history"`
	} `json:"devices"`
	Problems []string `json:"problems"`
}

// run presses Run now and waits for that run to end.
func run(t *testing.T) state {
	t.Helper()
	asked := time.Now()
	for call(t, "POST", "/api/run", "", obj{}, nil) == http.StatusConflict {
		time.Sleep(time.Second)
	}
	return finished(t, asked)
}

// finished waits for the end of a run that started after asked.
func finished(t *testing.T, asked time.Time) state {
	t.Helper()
	for {
		var st state
		call(t, "GET", "/api/state", "", nil, &st)
		if !st.Status.Running && st.Status.StartedAt.After(asked) {
			return st
		}
		time.Sleep(time.Second)
	}
}

func TestFromAPKMirrorToTheTV(t *testing.T) {
	apps := strings.Split(os.Getenv("E2E_APPS"), ",")
	dir := os.Getenv("E2E_DATA") // kept between runs, so that nothing is downloaded twice
	if apps[0] == "" || dir == "" {
		t.Fatal("set E2E_APPS and E2E_DATA (see the Makefile)")
	}
	freshStart(t, filepath.Join(dir, "state"))
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(dir, "tv-patcher"), "..").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	logFile, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	// a Telegram that only listens
	var mu sync.Mutex
	var messages []string
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		messages = append(messages, req.FormValue("text"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(telegram.Close)
	said := func() []string {
		time.Sleep(2 * time.Second) // messages leave through a queue
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, messages...)
	}
	srv := exec.CommandContext(context.Background(), filepath.Join(dir, "tv-patcher"), "run")
	srv.Stdout, srv.Stderr = logFile, logFile
	srv.Env = append(os.Environ(), "DATA_DIR="+dir, "WEB_BIND=127.0.0.1", "WEB_PORT=18196", "TELEGRAM_BOT_TOKEN=test", "TELEGRAM_CHAT_ID=1", "TELEGRAM_API_URL="+telegram.URL)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Signal(os.Interrupt); _ = srv.Wait(); _ = logFile.Close() })
	for range 50 {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/api/health", http.NoBody)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	// pairing, with the code a TV shows
	var e struct{ ID, Secret, Code string }
	call(t, "POST", "/agent/enroll", "", obj{"name": "Test TV", "model": "e2e", "abis": []string{"arm64-v8a", "armeabi-v7a", "armeabi"}, "sdk": 34}, &e)
	var dev struct{ ID string }
	if code := call(t, "POST", "/api/enrollments/"+e.ID+"/approve", "", obj{"code": e.Code, "name": "Test TV"}, &dev); code >= 300 {
		t.Fatalf("approve: %d", code)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/agent/enroll/"+e.ID, http.NoBody)
	req.Header.Set("X-Enroll-Secret", e.Secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&got)
	_ = resp.Body.Close()
	if got.Token == "" {
		t.Fatal("the TV got no token")
	}

	var st state
	for range 120 { // the list of supported apps
		call(t, "GET", "/api/state", "", nil, &st)
		if len(st.Apps) > 0 {
			break
		}
		time.Sleep(time.Second)
	}
	if apps[0] == "all" {
		apps = nil
		for _, a := range st.Apps {
			apps = append(apps, a.Package)
		}
	}
	choices := make([]obj, 0, len(apps))
	for _, a := range apps {
		choices = append(choices, obj{"package": a})
	}
	var saved obj
	if code := call(t, "PUT", "/api/devices/"+dev.ID+"/apps", "", obj{"apps": choices}, &saved); code != http.StatusOK {
		t.Fatalf("choosing the apps: %d %v", code, saved)
	}

	t0 := time.Now()
	st = finished(t, t0) // nobody presses Run now: saving is enough
	failed := 0
	for _, r := range st.Status.Results {
		t.Logf("server: ok=%v %s", r.OK, r.Message)
		if !r.OK {
			failed++
		}
	}
	t.Logf("from saving to ready: %s", time.Since(t0).Round(time.Second))

	// what the app on the TV does at its check
	type pkg struct {
		Package, Name, Version, SHA256, URL string
		Installed                           string `json:"installed_package"`
		ContentID                           string `json:"content_id"`
		VersionName                         string `json:"version_name"`
		VersionCode                         int64  `json:"version_code"`
		Size                                int64
	}
	var m struct{ Packages []pkg }
	call(t, "GET", "/agent/manifest", got.Token, nil, &m)
	if len(m.Packages)+failed != len(apps) {
		t.Errorf("%d apps offered, %d failed, %d chosen", len(m.Packages), failed, len(apps))
	}
	items, have, signers := make([]obj, 0, len(m.Packages)), make([]obj, 0, len(m.Packages)), map[string]bool{}
	for _, p := range m.Packages {
		file := filepath.Join(t.TempDir(), "app.apk")
		size, sha := download(t, p.URL, got.Token, file)
		if size != p.Size || sha != p.SHA256 {
			t.Errorf("%s: got %d bytes %s, promised %d %s", p.Name, size, sha, p.Size, p.SHA256)
		}
		id, err := apk.ContentID(file)
		if err != nil || id != p.ContentID {
			t.Errorf("%s: identity %s %v, promised %s", p.Name, id, err, p.ContentID)
		}
		mf, err := apk.ReadManifest(file)
		if err != nil {
			t.Fatalf("%s: %v", p.Name, err)
		}
		if mf.Package != p.Installed || mf.VersionName != p.VersionName || int64(mf.VersionCode) != p.VersionCode || !mf.Leanback {
			t.Errorf("%s: the file says %s %s (%d), leanback %v; the server %s %s (%d)", p.Name, mf.Package, mf.VersionName, mf.VersionCode, mf.Leanback, p.Installed, p.VersionName, p.VersionCode)
		}
		// what Android itself checks before it installs: the signature, and that the file is well formed
		out, err := exec.CommandContext(t.Context(), "apksigner", "verify", "--min-sdk-version", "30", "--print-certs", file).Output()
		if err != nil {
			t.Errorf("%s: apksigner refuses it: %v %s", p.Name, err, out)
		}
		for l := range strings.SplitSeq(string(out), "\n") {
			if _, cert, ok := strings.Cut(l, "certificate SHA-256 digest: "); ok {
				signers[cert] = true
			}
		}
		if out, err := exec.CommandContext(t.Context(), "zipalign", "-c", "4", file).CombinedOutput(); err != nil {
			t.Errorf("%s: not aligned, which Android 11 and later refuse: %s", p.Name, out)
		}
		t.Logf("TV: %s %s, %d MB, verified", p.Name, p.Version, size>>20)
		items = append(items, obj{"package": p.Package, "state": "installed", "message": "installed"})
		have = append(have, obj{"package": p.Installed, "version_name": p.VersionName, "content_id": id})
	}
	if len(signers) > 1 {
		t.Errorf("the apps are signed with %d different keys: %v", len(signers), signers)
	}
	if code := call(t, "POST", "/agent/report", got.Token, obj{"agent_version": 1 << 20, "result": "ok", "items": items, "packages": have}, nil); code != http.StatusOK {
		t.Fatalf("report: %d", code)
	}

	// and the page agrees, and a second run finds nothing to do
	t0 = time.Now()
	st = run(t)
	for _, r := range st.Status.Results {
		if r.OK && !strings.Contains(r.Message, "up to date") {
			t.Errorf("the second run did something: %s", r.Message)
		}
	}
	d := st.Devices[0]
	t.Logf("second run %s; page: %s: %s %v; %d in the history; server problems %v", time.Since(t0).Round(time.Second), d.Health.State, d.Health.Title, d.Health.Reasons, len(d.History), st.Problems)
	if len(d.History) != len(m.Packages) || (failed == 0 && d.Health.State != "healthy") {
		t.Error("the page does not show what happened")
	}
	if m := said(); failed == 0 && len(m) > 0 {
		t.Errorf("everything worked, and yet Telegram got %q", m)
	}
	before := len(said())
	if code := call(t, "POST", "/api/notify/test", "", obj{}, nil); code != http.StatusOK || len(said()) != before+1 {
		t.Errorf("the test message: HTTP %d, %q", code, said())
	}
	if failed > 0 {
		t.Errorf("%d of %d apps failed", failed, len(apps))
	}
}

// freshStart forgets the TVs and settings of the last time. What was learned about the apps stays (who
// signs them, which builds there are): without it the kept downloads would not be trusted.
func freshStart(t *testing.T, dir string) {
	t.Helper()
	var old struct {
		Apps map[string]map[string]any `json:"apps"`
	}
	if b, err := os.ReadFile(filepath.Join(dir, "state.json")); err == nil {
		_ = json.Unmarshal(b, &old)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	apps := map[string]map[string]any{}
	for pkg, a := range old.Apps {
		keep := map[string]any{}
		for _, k := range []string{"apkmirror_slug", "release_builds", "release_urls", "signer_sha256", "apkmirror_files"} {
			if v, ok := a[k]; ok {
				keep[k] = v
			}
		}
		apps[pkg] = keep
	}
	b, _ := json.Marshal(map[string]any{"apps": apps})
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func download(t *testing.T, path, token, dest string) (size int64, sha string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, base+path, http.NoBody)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || f.Close() != nil {
		t.Fatalf("download: HTTP %d %v", resp.StatusCode, err)
	}
	return n, hex.EncodeToString(h.Sum(nil))
}
