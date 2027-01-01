// Package web is the small control page: approve TVs, pick their apps, run now.
// It has no login (LAN/Tailscale only, like the other homelab tools), so every
// state-changing request is checked against requests coming from other web pages.
package web

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/abi"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/runner"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

//go:embed ui/index.html ui/favicon.svg
var ui embed.FS

// Backend is what the server needs from the runner.
type Backend interface {
	Status() runner.Status
	Trigger(runner.Options) bool
	Soon()                           // the settings changed: build what that needs, in a minute
	Lists() map[string]*patches.List // patch source id -> the apps its latest bundle supports
	Compat(ctx context.Context, st store.Settings, deviceIDs []string) ([]runner.Problem, []string)
	CheckRepo(ctx context.Context, repo string, prerelease bool) error
	RefreshLists(ctx context.Context)
	Warnings() []runner.Problem // apps saved devices are known not to be able to run (no network)
	Learning() runner.Learning  // CPU checks still running in the background
	AddFile(ctx context.Context, pkg, ext string, body io.Reader) (version string, err error)
}

// Notifier is the message channel the page can test.
type Notifier interface {
	Configured() bool
	Test(ctx context.Context) error
}

// Outbox is a Notifier that keeps what it could not deliver.
type Outbox interface {
	Undelivered() (n int, lastErr string)
}

// Server serves the API and the page.
type Server struct {
	Store    *store.Store
	Backend  Backend
	Log      interface{ Lines() []string }
	Notifier Notifier // nil when messages are not set up
	// Agent serves what the app on each TV talks to (/agent/ and /agent.apk). It has its own token
	// authentication and is not behind the page's Origin and JSON checks. Nil turns it off.
	Agent               http.Handler
	Version             string
	AllowedHostSuffixes []string
	// AllowedOwners restricts patch sources added from the page to these GitHub owners
	// (lower case). Empty means any repository.
	AllowedOwners []string
	// Keystore is the path of the signing keystore, for the backup reminder. Empty shows none.
	Keystore string
	// Interval is how often a TV is meant to check in, and AlertAfter how long it may be silent before
	// a message says so (0 = no message). The health of each TV is judged by them.
	Interval   time.Duration
	AlertAfter time.Duration
	Now        func() time.Time // nil = time.Now

	saving sync.Mutex // one change to apps or sets is checked at a time
}

const (
	maxBody = 64 << 10
	maxFile = 1 << 30 // an app file added by hand
)

// Handler returns the routed, guarded handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /favicon.svg", s.favicon)
	mux.HandleFunc("GET /favicon.ico", s.favicon)
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("GET /api/state", s.state)
	mux.HandleFunc("GET /api/log", s.log)
	mux.HandleFunc("DELETE /api/devices/{id}", s.removeDevice)
	mux.HandleFunc("PUT /api/devices/{id}/apps", s.exclusive(s.setApps))
	mux.HandleFunc("PUT /api/devices/{id}/sets", s.exclusive(s.setDeviceSets))
	mux.HandleFunc("PUT /api/devices/{id}/wake", s.setDeviceWake)
	mux.HandleFunc("POST /api/sets", s.exclusive(s.addSet))
	mux.HandleFunc("PUT /api/sets/{id}", s.exclusive(s.updateSet))
	mux.HandleFunc("DELETE /api/sets/{id}", s.removeSet)
	mux.HandleFunc("PUT /api/apps/{pkg}/patches", s.exclusive(s.setPatches))
	mux.HandleFunc("POST /api/apps/{pkg}/file", s.addFile)
	mux.HandleFunc("POST /api/keystore/ack", s.ackKeystore)
	mux.HandleFunc("POST /api/sources", s.addSource)
	mux.HandleFunc("DELETE /api/sources/{id}", s.removeSource)
	mux.HandleFunc("POST /api/run", s.run)
	mux.HandleFunc("POST /api/notify/test", s.notifyTest)
	mux.HandleFunc("POST /api/enrollments/{id}/approve", s.approveEnrollment)
	mux.HandleFunc("DELETE /api/enrollments/{id}", s.dismissEnrollment)
	mux.HandleFunc("DELETE /api/enrollments", s.dismissRemoteEnrollments)
	mux.HandleFunc("PUT /api/pairing", s.setPairing)
	mux.HandleFunc("DELETE /api/devices/{id}/agent", s.revokeAgent)
	mux.HandleFunc("POST /api/devices/{id}/agent/sendlog", s.agentSendLog)
	mux.HandleFunc("GET /api/devices/{id}/agent/log", s.agentLog)
	guarded := s.guard(mux)
	if s.Agent == nil {
		return guarded
	}
	root := http.NewServeMux()
	root.Handle("/agent/", s.Agent)
	root.Handle("GET /agent.apk", s.Agent)
	root.Handle("GET /d", s.Agent) // the short download page and its file: no Lantern, no page guards
	root.Handle("GET /d/", s.Agent)
	root.Handle("/", guarded)
	return root
}

// guard rejects requests that look like they come from another web page: a Host that is not
// an IP/localhost/allowed name (DNS rebinding), a mismatched Origin, or a non-JSON body.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.hostOK(r.Host) {
			http.Error(w, "unknown host name", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if o := r.Header.Get("Origin"); o != "" {
				u, err := url.Parse(o)
				if err != nil || !strings.EqualFold(u.Host, r.Host) {
					http.Error(w, "cross-origin request refused", http.StatusForbidden)
					return
				}
			}
			kind, limit := "application/json", int64(maxBody)
			// Like JSON, this type cannot be sent cross-origin without a preflight.
			if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/apps/") && strings.HasSuffix(r.URL.Path, "/file") {
				kind, limit = "application/octet-stream", maxFile
			}
			if r.Method != http.MethodDelete && !strings.HasPrefix(r.Header.Get("Content-Type"), kind) {
				http.Error(w, "content type must be "+kind, http.StatusUnsupportedMediaType)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) hostOK(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	if h == "localhost" || net.ParseIP(h) != nil {
		return true
	}
	for _, suf := range s.AllowedHostSuffixes {
		// On a label boundary, so "example.com" cannot be matched by "evil-example.com": under DNS
		// rebinding this check is the only one left (the browser sees the attacker's own origin,
		// so Origin equals Host and a JSON body needs no preflight).
		bare := strings.TrimPrefix(suf, ".")
		if h == bare || strings.HasSuffix(h, "."+bare) {
			return true
		}
	}
	return false
}

// exclusive lets one app/set change at a time be checked and saved; a second one that arrives
// while it runs is told so at once instead of starting more work.
func (s *Server) exclusive(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.saving.TryLock() {
			fail(w, http.StatusConflict, "another change is still being checked; wait a moment and try again")
			return
		}
		defer s.saving.Unlock()
		h(w, r)
	}
}

// addFile takes an app file the user downloaded themselves, then runs so the TVs get it.
func (s *Server) addFile(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w) // the server's limits are for small requests
	_ = rc.SetReadDeadline(time.Now().Add(15 * time.Minute))
	_ = rc.SetWriteDeadline(time.Now().Add(20 * time.Minute))
	version, err := s.Backend.AddFile(r.Context(), r.PathValue("pkg"), path.Ext(r.URL.Query().Get("name")), r.Body)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": version, "started": s.Backend.Trigger(runner.Options{Manual: true})})
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	b, _ := ui.ReadFile("ui/index.html")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

// favicon serves the page icon as a real file so tools like Lantern can fetch it.
func (s *Server) favicon(w http.ResponseWriter, _ *http.Request) {
	b, _ := ui.ReadFile("ui/favicon.svg")
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "max-age=86400")
	_, _ = w.Write(b)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			fail(w, http.StatusRequestEntityTooLarge, "request too large")
		} else {
			fail(w, http.StatusBadRequest, "bad request body")
		}
		return false
	}
	return true
}

type appSource struct {
	ID           string          `json:"id"`
	Target       string          `json:"target"`
	Experimental bool            `json:"experimental"`
	Patches      []patches.Patch `json:"patches"`
}

type appRow struct {
	Package string      `json:"package"`
	Name    string      `json:"name"`
	Sources []appSource `json:"sources"` // every patch source that supports it (the default first)
}

type sourceRow struct {
	store.Source
	Tag     string `json:"tag"`
	Error   string `json:"error,omitempty"`
	Warning string `json:"warning,omitempty"`
	Apps    int    `json:"apps"`
}

// mergedApps lists each package once, with the sources that support it.
func mergedApps(sources []store.Source, lists map[string]*patches.List) []appRow {
	byPkg := map[string]*appRow{}
	for _, src := range sources { // settings order: the default source is first
		l := lists[src.ID]
		if l == nil {
			continue
		}
		for _, a := range l.Apps {
			if a.Target == "" {
				continue
			}
			row := byPkg[a.Package]
			if row == nil {
				row = &appRow{Package: a.Package, Name: a.Name}
				byPkg[a.Package] = row
			}
			row.Sources = append(row.Sources, appSource{ID: src.ID, Target: a.Target, Experimental: a.Experimental, Patches: a.Patches})
		}
	}
	rows := make([]appRow, 0, len(byPkg))
	for _, r := range byPkg {
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Name != rows[j].Name {
			return rows[i].Name < rows[j].Name
		}
		return rows[i].Package < rows[j].Package
	})
	return rows
}

type deviceRow struct {
	store.Device
	Effective []store.EffectiveApp     `json:"effective"` // everything it gets: its sets plus its own extras
	WakeNow   store.Wake               `json:"wake_now"`  // its wake choice, with the defaults filled in
	Installs  map[string]store.Install `json:"installs"`
	Last      []runner.Result          `json:"last"`
	Info      *store.DeviceInfo        `json:"info,omitempty"` // CPU list and Android level, once reached
	Is64      bool                     `json:"is64"`
	Plan      map[string]appPlan       `json:"plan"` // what the next run does for each app
	Agent     *agentRow                `json:"agent,omitempty"`
	Wanted    map[string]string        `json:"wanted,omitempty"`    // package -> version queued for the TV to take
	Preparing *store.Prep              `json:"preparing,omitempty"` // the run is still building this TV's set; it is published all at once
	Health    health                   `json:"health"`
	Updated   string                   `json:"updated,omitempty"` // the last time an app was installed or updated on it
	History   []store.InstallEvent     `json:"history,omitempty"` // newest first
}

// agentRow is what the page shows about a TV's app.
type agentRow struct {
	EnrolledAt string             `json:"enrolled_at"`
	LastSeen   string             `json:"last_seen,omitempty"`
	Version    int                `json:"version,omitempty"`
	SendLog    bool               `json:"send_log,omitempty"`
	Report     *store.AgentReport `json:"report,omitempty"`
}

// appPlan says what the next run does for one app on one device.
type appPlan struct {
	Kind   string `json:"kind"`   // new | current | update | patches | choice | rollback | blocked
	Target string `json:"target"` // the version the run aims for
	From   string `json:"from,omitempty"`
}

// planFor works out, from what is on record, what a run will do for one app.
func planFor(settings store.Settings, lists map[string]*patches.List, tags map[string]string, e store.EffectiveApp, in store.Install, installed bool) (appPlan, bool) {
	l := lists[e.Source]
	if l == nil {
		return appPlan{}, false
	}
	target := ""
	for _, a := range l.Apps {
		if a.Package == e.Package {
			target = a.Target
		}
	}
	if target == "" {
		return appPlan{}, false
	}
	p := appPlan{Target: target, From: in.APKVersion}
	switch {
	case !installed:
		p.Kind = "new"
	case patches.VersionLess(in.APKVersion, target):
		p.Kind = "update"
	case patches.VersionLess(target, in.APKVersion):
		p.Kind = "blocked"
		pkg := in.InstalledPackage
		if pkg == "" {
			pkg = e.Package
		}
		if runner.CanRollback(pkg, settings.Overrides[e.Package]) {
			p.Kind = "rollback"
		}
	case in.PatchesVersion != tags[e.Source] || (in.PatchSource != "" && in.PatchSource != e.Source):
		p.Kind = "patches"
	default:
		p.Kind = "current"
	}
	return p, true
}

// choiceChanged says whether the build queued for a TV was made with another patch choice than the
// one that applies now.
func choiceChanged(settings store.Settings, lists map[string]*patches.List, e store.EffectiveApp, w store.Desired) bool {
	l := lists[e.Source]
	if l == nil {
		return false
	}
	c := store.ResolvePatches(settings, e)
	on, off := l.Applicable(e.Package, c.Enable, c.Disable)
	return w.Choice != (store.PatchChoice{Enable: on, Disable: off}).Key()
}

type setRow struct {
	store.AppSet
	Devices []string `json:"devices"` // ids of the devices that use it
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	st := s.Backend.Status()
	settings := s.Store.Settings()
	lists := s.Backend.Lists()
	out := map[string]any{"version": s.Version, "status": st, "apps": mergedApps(settings.Sources, lists),
		"allowed_owners": s.AllowedOwners}
	tags := map[string]string{}
	for _, ss := range st.Sources {
		tags[ss.ID] = ss.Tag
	}
	srcRows := make([]sourceRow, 0, len(settings.Sources))
	for _, src := range settings.Sources {
		row := sourceRow{Source: src}
		for _, ss := range st.Sources {
			if ss.ID == src.ID {
				row.Tag, row.Error, row.Warning = ss.Tag, ss.Error, ss.Warning
			}
		}
		if l := lists[src.ID]; l != nil {
			row.Apps = len(l.Apps)
		}
		srcRows = append(srcRows, row)
	}
	out["sources"] = srcRows
	universal := map[string][]patches.Patch{}
	for id, l := range lists {
		if l != nil && len(l.Universal) > 0 {
			universal[id] = l.Universal
		}
	}
	out["universal"] = universal
	choice := map[string]patchChoice{}
	for pkg, ov := range settings.Overrides {
		if len(ov.Enable) > 0 || len(ov.Disable) > 0 {
			choice[pkg] = patchChoice{Enable: nonNil(ov.Enable), Disable: nonNil(ov.Disable), SavedAt: ov.PatchSavedAt}
		}
	}
	out["patch_choice"] = choice
	out["first_seen"] = s.Store.PatchFirstSeen()
	if t, ok := s.keystoreTime(); ok && t != settings.KeystoreAck {
		out["keystore"] = map[string]int64{"created": t}
	}
	devs := make([]deviceRow, 0, len(settings.Devices))
	for _, d := range settings.Devices {
		row := deviceRow{Device: d, WakeNow: d.WakeSettings(), Installs: map[string]store.Install{}, Plan: map[string]appPlan{}, Effective: store.Effective(settings, d.ID)}
		if info, ok := s.Store.DeviceInfo(d.ID); ok {
			row.Info, row.Is64 = &info, abi.Is64(info.ABIs)
		}
		wanted := s.Store.Desired(d.ID)
		a, paired := s.Store.Agent(d.ID)
		if paired {
			row.Agent = &agentRow{EnrolledAt: a.EnrolledAt, LastSeen: a.LastSeen, Version: a.Version, SendLog: a.SendLog, Report: a.Report}
			if p, ok := s.Store.Preparing(d.ID); ok {
				row.Preparing = &p
			}
			row.Wanted = map[string]string{}
			for pkg, w := range wanted {
				row.Wanted[pkg] = w.APKVersion
			}
		}
		for _, e := range row.Effective {
			in, ok := s.Store.Install(d.ID, e.Package)
			if ok {
				row.Installs[e.Package] = in
			}
			if p, known := planFor(settings, lists, tags, e, in, ok); known {
				if w, queued := wanted[e.Package]; queued && p.Kind == "current" && choiceChanged(settings, lists, e, w) {
					p.Kind = "choice"
				}
				row.Plan[e.Package] = p
			}
		}
		for _, res := range st.Results {
			if res.Device == d.Name {
				row.Last = append(row.Last, res)
			}
		}
		row.Health, row.History = s.healthOf(&row, a, paired, wanted), s.Store.History(d.ID)
		for _, in := range row.Installs {
			row.Updated = max(row.Updated, in.InstalledAt)
		}
		devs = append(devs, row)
	}
	out["devices"] = devs
	problems := []string{} // of the server itself, which no single TV's card would show
	for _, res := range st.Results {
		if !res.OK && res.Device == "" {
			problems = append(problems, res.Message)
		}
	}
	out["problems"] = problems
	out["enrollments"] = s.Store.Enrollments(time.Now())
	out["enroll_ttl_minutes"] = int(store.EnrollTTL / time.Minute)
	out["pairing"] = map[string]bool{"auto": !settings.ManualPairing}
	setRows := make([]setRow, 0, len(settings.Sets))
	for _, set := range settings.Sets {
		row := setRow{AppSet: set, Devices: []string{}}
		for _, d := range settings.Devices {
			if slices.Contains(d.Sets, set.ID) {
				row.Devices = append(row.Devices, d.ID)
			}
		}
		setRows = append(setRows, row)
	}
	out["sets"] = setRows
	out["learning"] = s.Backend.Learning()
	nt := map[string]any{"configured": s.Notifier != nil && s.Notifier.Configured(), "offline_days": int(s.AlertAfter / (24 * time.Hour))}
	if o, ok := s.Notifier.(Outbox); ok {
		if n, why := o.Undelivered(); n > 0 {
			nt["undelivered"], nt["error"] = n, why
		}
	}
	out["notify"] = nt
	warnings := s.Backend.Warnings()
	if warnings == nil {
		warnings = []runner.Problem{}
	}
	out["warnings"] = warnings
	body, err := json.Marshal(out)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (s *Server) log(w http.ResponseWriter, r *http.Request) {
	lines := []string{}
	if s.Log != nil {
		lines = s.Log.Lines()
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": lines})
}

func (s *Server) removeDevice(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.RemoveDevice(r.PathValue("id")); err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	slog.Info("device removed", "id", r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// validateChoices checks app choices against the loaded patch sources and returns them
// normalised (known source, one per package, sorted).
func (s *Server) validateChoices(in []store.AppChoice) (apps []store.AppChoice, code int, msg string) {
	lists := s.Backend.Lists()
	for i := range in {
		c := &in[i]
		src, ok := s.Store.Source(c.Source) // an empty source means the first one
		if !ok {
			return nil, http.StatusBadRequest, "unknown patch source: " + c.Source
		}
		c.Source = src.ID
		l := lists[c.Source]
		if l == nil {
			return nil, http.StatusServiceUnavailable, "that patch source has not loaded yet; try again in a moment"
		}
		if _, ok := l.App(c.Package); !ok {
			return nil, http.StatusBadRequest, "unknown app for that patch source: " + c.Package
		}
	}
	norm, err := s.Store.Normalize(in)
	if err != nil {
		return nil, http.StatusBadRequest, err.Error()
	}
	return norm, 0, ""
}

// conflict answers 409 with the apps that devices cannot run. It returns true when it answered.
func (s *Server) conflict(w http.ResponseWriter, r *http.Request, st store.Settings, deviceIDs []string) (unchecked []string, blocked bool) {
	problems, unchecked := s.Backend.Compat(r.Context(), st, deviceIDs)
	if len(problems) == 0 {
		return unchecked, false
	}
	names := map[string]bool{}
	for _, p := range problems {
		names[p.Device] = true
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":     fmt.Sprintf("not saved: %d app(s) cannot run on %d device(s)", len(problems), len(names)),
		"problems":  problems,
		"unchecked": unchecked,
	})
	return unchecked, true
}

func (s *Server) setApps(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Apps []store.AppChoice `json:"apps"`
	}
	if !decode(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	apps, code, msg := s.validateChoices(in.Apps)
	if code != 0 {
		fail(w, code, msg)
		return
	}
	if !s.hasDevice(id) {
		fail(w, http.StatusNotFound, "no such device")
		return
	}
	preview := s.Store.Preview(func(st *store.Settings) {
		for i := range st.Devices {
			if st.Devices[i].ID == id {
				st.Devices[i].Apps = apps
			}
		}
	})
	unchecked, blocked := s.conflict(w, r, preview, []string{id})
	if blocked {
		return
	}
	if err := s.Store.SetApps(id, apps); err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	s.Backend.Soon()
	writeJSON(w, http.StatusOK, map[string]any{"apps": len(apps), "unchecked": unchecked})
}

// setDeviceWake saves whether a TV's app may wake its device for installs, and its no-wake hours.
func (s *Server) setDeviceWake(w http.ResponseWriter, r *http.Request) {
	var in store.Wake
	if !decode(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	if !s.hasDevice(id) {
		fail(w, http.StatusNotFound, "no such device")
		return
	}
	if err := s.Store.SetDeviceWake(id, in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Store.Kick(id)
	writeJSON(w, http.StatusOK, in)
}

func (s *Server) hasDevice(id string) bool {
	for _, d := range s.Store.Settings().Devices {
		if d.ID == id {
			return true
		}
	}
	return false
}

func (s *Server) setDeviceSets(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Sets []string `json:"sets"`
	}
	if !decode(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	if !s.hasDevice(id) {
		fail(w, http.StatusNotFound, "no such device")
		return
	}
	known := map[string]bool{}
	for _, set := range s.Store.Settings().Sets {
		known[set.ID] = true
	}
	for _, sid := range in.Sets {
		if !known[sid] {
			fail(w, http.StatusBadRequest, "no such set: "+sid)
			return
		}
	}
	preview := s.Store.Preview(func(st *store.Settings) {
		for i := range st.Devices {
			if st.Devices[i].ID == id {
				st.Devices[i].Sets = in.Sets
			}
		}
	})
	unchecked, blocked := s.conflict(w, r, preview, []string{id})
	if blocked {
		return
	}
	if err := s.Store.SetDeviceSets(id, in.Sets); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Backend.Soon()
	writeJSON(w, http.StatusOK, map[string]any{"sets": len(in.Sets), "unchecked": unchecked})
}

type setBody struct {
	Name    string            `json:"name"`
	Apps    []store.AppChoice `json:"apps"`
	Devices *[]string         `json:"devices"`
	// Patches changes the set's own patch choices: a choice for an app, or null to go back to the
	// app's default choice. Apps not mentioned keep what they have.
	Patches map[string]*patchChoice `json:"patches"`
}

// setChoices checks the patch choices sent with a set, each against the patch source the set takes
// that app from.
func (s *Server) setChoices(in map[string]*patchChoice, apps []store.AppChoice) (out map[string]*store.PatchChoice, msg string) {
	lists := s.Backend.Lists()
	out = map[string]*store.PatchChoice{}
	for pkg, c := range in {
		if c == nil {
			out[pkg] = nil
			continue
		}
		i := slices.IndexFunc(apps, func(a store.AppChoice) bool { return a.Package == pkg })
		if i < 0 {
			return nil, "patches were chosen for an app that is not in the set: " + pkg
		}
		l := lists[apps[i].Source]
		known := map[string]bool{}
		app, _ := l.App(pkg)
		for _, p := range slices.Concat(app.Patches, l.Universal) {
			known[p.Name] = true
		}
		enable, disable := slices.Compact(sortedCopy(c.Enable)), slices.Compact(sortedCopy(c.Disable))
		if msg = checkChoice(known, enable, disable); msg != "" {
			return nil, msg
		}
		out[pkg] = &store.PatchChoice{Enable: enable, Disable: disable}
	}
	return out, ""
}

func checkChoice(known map[string]bool, enable, disable []string) string {
	for _, n := range slices.Concat(enable, disable) {
		if !known[n] {
			return "unknown patch: " + n + " (reload the page; the patches may have changed)"
		}
	}
	for _, n := range enable {
		if slices.Contains(disable, n) {
			return "patch is both on and off: " + n
		}
	}
	return ""
}

func (s *Server) addSet(w http.ResponseWriter, r *http.Request) {
	var in setBody
	if !decode(w, r, &in) {
		return
	}
	apps, code, msg := s.validateChoices(in.Apps)
	if code != 0 {
		fail(w, code, msg)
		return
	}
	choices, msg := s.setChoices(in.Patches, apps)
	if msg != "" {
		fail(w, http.StatusBadRequest, msg)
		return
	}
	devices := []string{}
	if in.Devices != nil {
		devices = *in.Devices
	}
	preview := s.Store.Preview(func(st *store.Settings) {
		st.Sets = append(st.Sets, store.AppSet{ID: "\x00new", Name: in.Name, Apps: apps})
		_ = st.Assign("\x00new", devices)
	})
	unchecked, blocked := s.conflict(w, r, preview, devices)
	if blocked {
		return
	}
	set, err := s.Store.AddSetPatches(in.Name, apps, devices, choices)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Backend.Soon()
	slog.Info("app set created", "set", set.ID, "apps", len(set.Apps), "devices", len(devices))
	writeJSON(w, http.StatusCreated, map[string]any{"set": set, "unchecked": unchecked})
}

func (s *Server) updateSet(w http.ResponseWriter, r *http.Request) {
	var in setBody
	if !decode(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	apps, code, msg := s.validateChoices(in.Apps)
	if code != 0 {
		fail(w, code, msg)
		return
	}
	choices, msg := s.setChoices(in.Patches, apps)
	if msg != "" {
		fail(w, http.StatusBadRequest, msg)
		return
	}
	cur := s.Store.Settings()
	found := false
	var using []string
	for _, set := range cur.Sets {
		found = found || set.ID == id
	}
	if !found {
		fail(w, http.StatusNotFound, "no such set")
		return
	}
	for _, d := range cur.Devices {
		if slices.Contains(d.Sets, id) {
			using = append(using, d.ID)
		}
	}
	affected := using // devices that use it now keep being checked, and so do newly added ones
	if in.Devices != nil {
		affected = slices.Concat(using, *in.Devices)
	}
	preview := s.Store.Preview(func(st *store.Settings) {
		for i := range st.Sets {
			if st.Sets[i].ID == id {
				st.Sets[i].Name, st.Sets[i].Apps = in.Name, apps
			}
		}
		if in.Devices != nil {
			_ = st.Assign(id, *in.Devices)
		}
	})
	still := affected
	if in.Devices != nil {
		still = *in.Devices // a device taken off the set no longer gets its apps
	}
	unchecked, blocked := s.conflict(w, r, preview, still)
	if blocked {
		return
	}
	if err := s.Store.UpdateSetPatches(id, in.Name, apps, in.Devices, choices); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Backend.Soon()
	slog.Info("app set updated", "set", id, "apps", len(apps))
	writeJSON(w, http.StatusOK, map[string]any{"apps": len(apps), "unchecked": unchecked})
}

func (s *Server) removeSet(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.RemoveSet(r.PathValue("id")); err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	s.Backend.Soon() // the TVs are offered its apps until a run has dropped them
	slog.Info("app set removed", "set", r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) addSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Repo       string `json:"repo"`
		Prerelease bool   `json:"prerelease"`
		AllowPhone bool   `json:"allow_phone"`
		Trust      bool   `json:"trust"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Repo = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(in.Repo, "https://github.com/"), "http://github.com/"))
	in.Repo = strings.TrimSuffix(in.Repo, "/")
	if !in.Trust {
		fail(w, http.StatusBadRequest, "tick the box to confirm you trust this repository: its patches run on this server and are installed on your TVs")
		return
	}
	if !store.ValidRepo(in.Repo) {
		fail(w, http.StatusBadRequest, "enter the repository as owner/name")
		return
	}
	if len(s.AllowedOwners) > 0 && !slices.Contains(s.AllowedOwners, strings.ToLower(store.RepoOwner(in.Repo))) {
		fail(w, http.StatusForbidden, "that owner is not in PATCH_SOURCES_ALLOWED_OWNERS ("+strings.Join(s.AllowedOwners, ", ")+")")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := s.Backend.CheckRepo(ctx, in.Repo, in.Prerelease); err != nil {
		fail(w, http.StatusBadGateway, "could not use that repository: "+err.Error())
		return
	}
	src, err := s.Store.AddSource(in.Repo, in.Prerelease, in.AllowPhone)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Warn("patch source added", "repo", src.Repo, "allow_phone", src.AllowPhone, "prerelease", src.Prerelease)
	go s.Backend.RefreshLists(context.WithoutCancel(r.Context())) // keep going after the response is sent
	writeJSON(w, http.StatusCreated, src)
}

func (s *Server) removeSource(w http.ResponseWriter, r *http.Request) {
	removed, err := s.Store.RemoveSource(r.PathValue("id"))
	if err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	s.Backend.Soon()
	slog.Warn("patch source removed", "id", r.PathValue("id"), "apps_dropped", removed)
	writeJSON(w, http.StatusOK, map[string]int{"apps_dropped": removed})
}

func (s *Server) run(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Device string   `json:"device"`
		Force  bool     `json:"force"`
		Apps   []string `json:"apps"` // only these packages (none = all)
	}
	if r.ContentLength != 0 && !decode(w, r, &in) {
		return
	}
	if in.Device != "" {
		found := false
		for _, d := range s.Store.Settings().Devices {
			found = found || d.ID == in.Device
		}
		if !found {
			fail(w, http.StatusNotFound, "no such device")
			return
		}
	}
	if !s.Backend.Trigger(runner.Options{DeviceID: in.Device, Force: in.Force, Packages: in.Apps, Manual: true}) {
		fail(w, http.StatusConflict, "a run is already queued")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"queued": true})
}

func (s *Server) notifyTest(w http.ResponseWriter, r *http.Request) {
	if s.Notifier == nil || !s.Notifier.Configured() {
		fail(w, http.StatusConflict, "Telegram is not set up: set TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID and restart")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := s.Notifier.Test(ctx); err != nil {
		fail(w, http.StatusBadGateway, "Telegram refused the message: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Test message sent. Check Telegram."})
}

// patchChoice is which optional patches are on and which default ones are off for an app.
type patchChoice struct {
	Enable  []string `json:"enable"`
	Disable []string `json:"disable"`
	SavedAt int64    `json:"saved_at,omitempty"`
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// setPatches saves the patch choice for one app. Every name must be a patch the app's loaded
// sources offer (its own, or one that fits any app), so a typo or a stale page is refused.
func (s *Server) setPatches(w http.ResponseWriter, r *http.Request) {
	pkg := r.PathValue("pkg")
	var in patchChoice
	if !decode(w, r, &in) {
		return
	}
	known := map[string]bool{}
	found := false
	for _, l := range s.Backend.Lists() {
		if l == nil {
			continue
		}
		for _, p := range l.Universal {
			known[p.Name] = true
		}
		if a, ok := l.App(pkg); ok {
			found = true
			for _, p := range a.Patches {
				known[p.Name] = true
			}
		}
	}
	if !found {
		fail(w, http.StatusNotFound, "no patch source supports that app")
		return
	}
	in.Enable, in.Disable = slices.Compact(sortedCopy(in.Enable)), slices.Compact(sortedCopy(in.Disable))
	if msg := checkChoice(known, in.Enable, in.Disable); msg != "" {
		fail(w, http.StatusBadRequest, msg)
		return
	}
	if err := s.Store.SetPatchChoice(pkg, in.Enable, in.Disable); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Backend.Soon()
	slog.Info("patch choice saved", "package", pkg, "enable", in.Enable, "disable", in.Disable)
	writeJSON(w, http.StatusOK, map[string]int{"on": len(in.Enable), "off": len(in.Disable)})
}

func (s *Server) keystoreTime() (int64, bool) {
	if s.Keystore == "" {
		return 0, false
	}
	st, err := os.Stat(s.Keystore)
	if err != nil {
		return 0, false
	}
	return st.ModTime().Unix(), true
}

// ackKeystore dismisses the reminder to back up the signing keystore, until there is another one.
func (s *Server) ackKeystore(w http.ResponseWriter, _ *http.Request) {
	t, ok := s.keystoreTime()
	if !ok {
		fail(w, http.StatusNotFound, "there is no signing keystore yet")
		return
	}
	if err := s.Store.AckKeystore(t); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func sortedCopy(s []string) []string {
	c := slices.Clone(s)
	slices.Sort(c)
	return c
}

// approveEnrollment pairs a TV that is showing a code: the person types the code, and either picks
// the device it belongs to or lets a new one be made from the name the TV gave.
func (s *Server) approveEnrollment(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code     string `json:"code"`
		DeviceID string `json:"device_id"`
		Name     string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	dev, err := s.Store.ApproveEnrollment(r.PathValue("id"), in.Code, in.DeviceID, in.Name, time.Now())
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, store.ErrBadCode) {
			code = http.StatusForbidden
		}
		fail(w, code, err.Error())
		return
	}
	slog.Info("TV approved", "device", dev.ID)
	writeJSON(w, http.StatusOK, dev)
}

func (s *Server) revokeAgent(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.RevokeAgent(r.PathValue("id")); err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	slog.Info("TV unpaired", "device", r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// agentSendLog asks the TV for its debug log at its next check; it goes to Telegram and to this page.
func (s *Server) agentSendLog(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.UpdateAgent(r.PathValue("id"), func(a *store.Agent) { a.SendLog = true }); err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	s.Store.Kick(r.PathValue("id")) // a waiting app answers within a moment
	writeJSON(w, http.StatusAccepted, map[string]bool{"queued": true})
}

func (s *Server) agentLog(w http.ResponseWriter, r *http.Request) {
	text, ok := s.Store.AgentLog(r.PathValue("id"))
	if !ok {
		fail(w, http.StatusNotFound, "this TV has not uploaded a log yet")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, text)
}

func (s *Server) dismissEnrollment(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DismissEnrollment(r.PathValue("id")); err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// dismissRemoteEnrollments clears every waiting pairing that came in on the public listener.
func (s *Server) dismissRemoteEnrollments(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("remote") != "1" {
		fail(w, http.StatusBadRequest, "say which pairings: ?remote=1")
		return
	}
	s.Store.DismissRemoteEnrollments()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// setPairing chooses whether TVs on the network are approved by themselves (the default) or only
// with the code the TV shows.
func (s *Server) setPairing(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Auto bool `json:"auto"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := s.Store.SetManualPairing(!in.Auto); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("pairing mode changed", "automatic", in.Auto)
	writeJSON(w, http.StatusOK, map[string]bool{"auto": in.Auto})
}
