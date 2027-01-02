// Package agentapi is what the app on each TV talks to. The TV asks this server for work; the
// server never connects to the TV. Every route except enrolling, polling an enrollment, the ping
// and the agent's own APK needs the bearer token that approving the pairing on the page created.
package agentapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/apk"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

// Server serves /agent/ and /agent.apk.
type Server struct {
	Store   *store.Store
	Version string
	Now     func() time.Time
	// AgentAPK is the file served as the app itself (and offered to the app as its own update).
	AgentAPK string
	// Interval is how often the agent is told to check in.
	Interval time.Duration
	// AlertAfter is how long an enrolled TV may stay silent before CheckSilence says so (0 = never).
	AlertAfter time.Duration
	// Servable, if set, says whether a published file is still there and unchanged, and sees to it that
	// it is built again if not.
	Servable func(store.Desired) bool
	// Paired, if set, is called when a TV has been paired: its apps can be built now.
	Paired func()
	// UpdateCooldown is the least time between two sets of updates on a TV (0 = none).
	UpdateCooldown time.Duration
	// TelegramToken and TelegramChat are handed to an agent when it is approved and in every manifest,
	// so the TV can send its own messages (with its debug log) even when this server is down.
	TelegramToken, TelegramChat string
	// Notify sends this server's own messages (the silence alert).
	Notify func(ctx context.Context, text string)
	// WaitFor is how long a waiting app is held before being told "nothing yet" (default 50 s).
	WaitFor time.Duration

	mu        sync.Mutex
	agentInfo agentFileInfo
}

type agentFileInfo struct {
	path    string
	mod     time.Time
	size    int64
	sha     string
	version uint32
	err     error
}

// Handler returns the routes under /agent/ and the public /agent.apk.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agent.apk", s.serveAgentAPK)
	mux.HandleFunc("GET /d", s.downloadPage)
	mux.HandleFunc("GET /d/", s.downloadPage)
	mux.HandleFunc("GET /d/tv-patcher.apk", s.serveAgentAPK)
	mux.HandleFunc("GET /agent/ping", s.ping)
	mux.HandleFunc("POST /agent/enroll", s.enroll)
	mux.HandleFunc("GET /agent/enroll/{id}", s.collect)
	mux.HandleFunc("GET /agent/manifest", s.authed(s.manifest))
	mux.HandleFunc("GET /agent/wait", s.authed(s.wait))
	mux.HandleFunc("POST /agent/report", s.authed(s.report))
	mux.HandleFunc("POST /agent/log", s.authed(s.uploadLog))
	mux.HandleFunc("GET /agent/apk/{sha}", s.authed(s.apkFile))
	return mux
}

// PublicHandler is for a listener that may be exposed to the internet through a reverse proxy or a
// tunnel: what the TV app needs and nothing else. It has no page, and a TV that asks to be paired
// here always waits for its code to be typed on the LAN page, whatever address it seems to have.
func (s *Server) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agent.apk", s.serveAgentAPK)
	mux.HandleFunc("GET /agent/ping", s.ping)
	mux.HandleFunc("POST /agent/enroll", s.enrollRemote)
	mux.HandleFunc("GET /agent/enroll/{id}", s.collect)
	mux.HandleFunc("GET /agent/manifest", s.authed(s.manifest))
	mux.HandleFunc("GET /agent/wait", s.authed(s.wait))
	mux.HandleFunc("POST /agent/report", s.authed(s.report))
	mux.HandleFunc("POST /agent/log", s.authed(s.uploadLog))
	mux.HandleFunc("GET /agent/apk/{sha}", s.authed(s.apkFile))
	return mux
}

const (
	maxJSON = 1 << 20
	maxLog  = 1 << 20
)

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSON)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "bad request: "+err.Error())
		return false
	}
	return true
}

func (s *Server) ping(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"service": "tv-patcher", "version": s.Version})
}

// authed runs h for a request that carries a valid agent token, and notes that the TV is alive.
func (s *Server) authed(h func(http.ResponseWriter, *http.Request, store.Agent)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		a, found := s.Store.AgentByToken(strings.TrimSpace(tok))
		if !ok || !found {
			fail(w, http.StatusUnauthorized, "unknown or revoked token: pair this TV again")
			return
		}
		a = s.seen(a)
		h(w, r, a)
	}
}

// seen records a check-in and silently clears an outstanding silence alert.
func (s *Server) seen(a store.Agent) store.Agent {
	now := s.now()
	_ = s.Store.UpdateAgent(a.DeviceID, func(x *store.Agent) {
		last, known := x.LastContact()
		if x.SilentAlerted || (known && now.Sub(last) >= x.AwayAfter()) {
			x.ReconnectedAt = now.Format(time.RFC3339)
			x.BackAt = x.ReconnectedAt
		}
		x.LastSeen, x.SilentAlerted = now.Format(time.RFC3339), false
		a.LastSeen, a.SilentAlerted, a.ReconnectedAt = x.LastSeen, x.SilentAlerted, x.ReconnectedAt
	})
	return a
}

func (s *Server) wakeSettings(id string) store.Wake {
	for _, d := range s.Store.Settings().Devices {
		if d.ID == id {
			return d.WakeSettings()
		}
	}
	return store.Device{}.WakeSettings()
}

func (s *Server) deviceName(id string) string {
	for _, d := range s.Store.Settings().Devices {
		if d.ID == id {
			return d.Name
		}
	}
	return id
}

// wait holds the request until something changes for this TV (its set was published, a log was
// asked for) or the wait runs out, so the app learns of it within a moment instead of at its next
// hourly check. The number it passes is the last one it saw; the server's answer says whether it moved.
func (s *Server) wait(w http.ResponseWriter, r *http.Request, a store.Agent) {
	since, _ := strconv.Atoi(r.URL.Query().Get("since"))
	d := s.WaitFor
	if d <= 0 {
		d = 50 * time.Second
	}
	n, changed := s.Store.WaitKick(r.Context(), a.DeviceID, since, d)
	writeJSON(w, http.StatusOK, map[string]any{"kick": n, "changed": changed})
}

// ---- pairing ----

type enrollIn struct {
	Name  string   `json:"name"`
	Model string   `json:"model"`
	ABIs  []string `json:"abis"`
	SDK   int      `json:"sdk"`
}

func (s *Server) enroll(w http.ResponseWriter, r *http.Request) {
	var in enrollIn
	if !decode(w, r, &in) {
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	e, secret, err := s.Store.NewEnrollment(in.Name, in.Model, host, in.ABIs, in.SDK, s.now())
	if err != nil {
		fail(w, http.StatusTooManyRequests, err.Error())
		return
	}
	approved := s.autoApprove(e, host)
	if !approved {
		slog.Info("a TV asks to be paired", "name", e.Name, "model", e.Model, "from", host)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": e.ID, "secret": secret, "code": e.Code, "approved": approved})
}

// enrollRemote is enroll on the public listener. It never approves anything by itself.
func (s *Server) enrollRemote(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var in enrollIn
	if !decode(w, r, &in) {
		return
	}
	if len(in.ABIs) > 16 {
		fail(w, http.StatusBadRequest, "bad request: too many CPU types")
		return
	}
	// only shown on the page: without a proxy in front, the caller can put anything here
	host := "internet"
	if ip := net.ParseIP(r.Header.Get("Cf-Connecting-Ip")); ip != nil {
		host = ip.String()
	}
	e, secret, err := s.Store.NewRemoteEnrollment(in.Name, in.Model, host, in.ABIs, in.SDK, s.now())
	if err != nil {
		fail(w, http.StatusTooManyRequests, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": e.ID, "secret": secret, "code": e.Code, "approved": false})
}

// autoApprove pairs a TV without its code when that is switched on (the default) and the request
// comes from this network. The device is the one already at its address, else the one with its
// name, else a new one. The rules: a private address that is not this machine, at most a few an
// hour (Store.TryAutoApprove), and "manual pairing" on the page turns it all off.
func (s *Server) autoApprove(e store.Enrollment, host string) bool {
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsPrivate() || ip.IsLoopback() || isOwnAddress(ip) {
		return false
	}
	if !s.Store.TryAutoApprove(s.now()) {
		return false
	}
	dev, err := s.Store.ApproveEnrollment(e.ID, e.Code, s.Store.DeviceForTV(host, e.Name), e.Name, s.now())
	if err != nil {
		slog.Warn("could not pair a TV by itself; it will need its code", "name", e.Name, "from", host, "err", err)
		return false
	}
	slog.Info("a TV on the network was paired by itself", "device", dev.ID, "name", e.Name, "model", e.Model, "from", host)
	return true
}

// isOwnAddress says whether ip is one of this machine's addresses: a request that comes from
// the server itself (a reverse proxy in front of it, say) says nothing about which TV is asking.
func isOwnAddress(ip net.IP) bool {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// collect is the app asking whether its pairing was approved. The token is handed over once.
func (s *Server) collect(w http.ResponseWriter, r *http.Request) {
	token, deviceID, approved, ok := s.Store.CollectEnrollment(r.PathValue("id"), r.Header.Get("X-Enroll-Secret"), s.now())
	switch {
	case !ok:
		fail(w, http.StatusNotFound, "this pairing is unknown or has expired: start it again")
	case !approved:
		writeJSON(w, http.StatusOK, map[string]any{"state": "pending"})
	default:
		slog.Info("a TV was paired", "device", deviceID)
		if s.Paired != nil {
			s.Paired()
		}
		writeJSON(w, http.StatusOK, map[string]any{"state": "approved", "token": token, "device_id": deviceID,
			"telegram": map[string]string{"token": s.TelegramToken, "chat": s.TelegramChat}})
	}
}

// ---- the agent's own file ----

// agentFile returns facts about the agent APK, re-read when the file changes.
func (s *Server) agentFile() (agentFileInfo, error) {
	if s.AgentAPK == "" {
		return agentFileInfo{}, errors.New("no agent app is built into this image")
	}
	st, err := os.Stat(s.AgentAPK)
	if err != nil {
		return agentFileInfo{}, fmt.Errorf("no agent app is built into this image: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agentInfo.path == s.AgentAPK && s.agentInfo.mod.Equal(st.ModTime()) && s.agentInfo.size == st.Size() {
		return s.agentInfo, s.agentInfo.err
	}
	info := agentFileInfo{path: s.AgentAPK, mod: st.ModTime(), size: st.Size()}
	info.sha, info.err = fileSHA(s.AgentAPK)
	if info.err == nil {
		var m *apk.Manifest
		if m, info.err = apk.ReadManifest(s.AgentAPK); info.err == nil {
			info.version = m.VersionCode
		}
	}
	s.agentInfo = info
	return info, info.err
}

func fileSHA(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // a file of ours: the agent app in the image
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// FileSHA is the hex SHA-256 of a file, for the caller that records a patched APK.
func FileSHA(path string) (sha string, size int64, err error) {
	if sha, err = fileSHA(path); err != nil {
		return "", 0, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", 0, err
	}
	return sha, st.Size(), nil
}

func (s *Server) serveAgentAPK(w http.ResponseWriter, r *http.Request) {
	if s.AgentAPK == "" {
		fail(w, http.StatusNotFound, "no agent app is built into this image")
		return
	}
	serveFile(w, r, s.AgentAPK, "tv-patcher.apk")
}

// downloadTimeout replaces the server's write timeout for an APK: a patched app can take far longer
// than that to reach a TV on a slow connection.
const downloadTimeout = 30 * time.Minute

func serveFile(w http.ResponseWriter, r *http.Request, path, name string) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(downloadTimeout))
	f, err := os.Open(path) //nolint:gosec // a path we recorded ourselves, never one the caller chose
	if err != nil {
		fail(w, http.StatusNotFound, "file is gone: the server will build it again at its next run")
		return
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, st.ModTime(), f) // handles Range, so a dropped download resumes
}

// ---- manifest ----

type manifestPackage struct {
	Package          string `json:"package"`
	InstalledPackage string `json:"installed_package"`
	Name             string `json:"name"`
	Version          string `json:"version"`
	VersionName      string `json:"version_name,omitempty"`
	VersionCode      uint32 `json:"version_code,omitempty"`
	Patches          string `json:"patches"`
	ContentID        string `json:"content_id"`
	SHA256           string `json:"sha256"`
	Size             int64  `json:"size"`
	URL              string `json:"url"`
	AllowUninstall   bool   `json:"allow_uninstall"`
	ForceSeq         int    `json:"force_seq"`
}

type manifestAgent struct {
	VersionCode uint32 `json:"version_code"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	URL         string `json:"url"`
}

type manifestOut struct {
	ServerVersion string            `json:"server_version"`
	Now           string            `json:"now"`
	DeviceID      string            `json:"device_id"`
	Name          string            `json:"name"`
	RunSeq        int               `json:"run_seq"`
	SendLog       bool              `json:"send_log"`
	Settings      map[string]any    `json:"settings"`
	Telegram      map[string]string `json:"telegram"`
	Agent         *manifestAgent    `json:"agent,omitempty"`
	Packages      []manifestPackage `json:"packages"`
	// Preparing is present while the server is still building this TV's apps. Packages is then still
	// the last complete set: the new one is published all at once when it is ready.
	Preparing *manifestPrep `json:"preparing,omitempty"`
}

type manifestPrep struct {
	Total int    `json:"total"`
	Done  int    `json:"done"`
	Step  string `json:"step"`
}

func (s *Server) manifest(w http.ResponseWriter, _ *http.Request, a store.Agent) {
	out := manifestOut{ServerVersion: s.Version, Now: s.now().Format(time.RFC3339), DeviceID: a.DeviceID,
		Name: s.deviceName(a.DeviceID), RunSeq: a.RunSeq, SendLog: a.SendLog,
		Settings: map[string]any{"interval_minutes": int(s.Interval / time.Minute), "install_while_playing": false,
			"update_cooldown_minutes": int(s.UpdateCooldown / time.Minute), "wake": s.wakeSettings(a.DeviceID)},
		Telegram: map[string]string{"token": s.TelegramToken, "chat": s.TelegramChat},
		Packages: []manifestPackage{}}
	if info, err := s.agentFile(); err == nil {
		out.Agent = &manifestAgent{VersionCode: info.version, SHA256: info.sha, Size: info.size, URL: "/agent/apk/" + info.sha}
	}
	for _, d := range s.Store.Desired(a.DeviceID) {
		out.Packages = append(out.Packages, manifestPackage{Package: d.Package, InstalledPackage: d.InstalledPackage, Name: d.Name,
			Version: d.APKVersion, VersionName: d.VersionName, VersionCode: d.VersionCode, Patches: d.PatchesVersion, ContentID: d.ContentID, SHA256: d.SHA256, Size: d.Size,
			URL: "/agent/apk/" + d.SHA256, AllowUninstall: d.AllowUninstall, ForceSeq: d.ForceSeq})
	}
	if p, ok := s.Store.Preparing(a.DeviceID); ok {
		out.Preparing = &manifestPrep{Total: p.Total, Done: p.Done, Step: p.Step}
	}
	writeJSON(w, http.StatusOK, out)
}

// apkFile serves a build this device is meant to take (or the agent app), found by its SHA-256.
// A file is only ever found through the device's own wanted list, never by a name the caller made up.
func (s *Server) apkFile(w http.ResponseWriter, r *http.Request, a store.Agent) {
	sha := strings.ToLower(r.PathValue("sha"))
	if info, err := s.agentFile(); err == nil && sha == info.sha {
		serveFile(w, r, info.path, "tv-patcher.apk")
		return
	}
	for _, d := range s.Store.Desired(a.DeviceID) {
		if d.SHA256 == sha {
			if s.Servable != nil && !s.Servable(d) {
				w.Header().Set("Retry-After", "300")
				w.Header().Set("X-Tv-Patcher-Building", "1") // so that a proxy's own 503 is not taken for this
				fail(w, http.StatusServiceUnavailable, "the server is building this app again")
				return
			}
			serveFile(w, r, d.File, d.Package+".apk")
			return
		}
	}
	fail(w, http.StatusNotFound, "this device has no such file")
}

// ---- report ----

type reportedApp struct {
	Package     string `json:"package"`
	VersionName string `json:"version_name"`
	ContentID   string `json:"content_id"`
}

// ReportIn is what the agent says after each check.
type ReportIn struct {
	AgentVersion int            `json:"agent_version"`
	Name         string         `json:"name"`
	Model        string         `json:"model"`
	Android      string         `json:"android"`
	SDK          int            `json:"sdk"`
	ABIs         []string       `json:"abis"`
	Result       string         `json:"result"`
	Settings     map[string]any `json:"settings"`
	// Packages are the wanted apps that are installed. ContentID is empty when the app is there but
	// could not be read.
	Packages      []reportedApp        `json:"packages"`
	Items         []store.AgentItem    `json:"items"`
	Pending       []store.AgentPending `json:"pending"`
	LateMinutes   int                  `json:"late_minutes"`
	StandbyBucket int                  `json:"standby_bucket"`
	BatteryExempt bool                 `json:"battery_exempt"`
	Wake          string               `json:"wake"`
	// SentLog says the TV has sent its debug log, so the request for one is done.
	SentLog bool `json:"sent_log"`
	// SelfUpdate says why the app could not update itself, the last time it tried. Empty: no trouble.
	SelfUpdate string `json:"self_update"`
}

func (s *Server) report(w http.ResponseWriter, r *http.Request, a store.Agent) {
	var in ReportIn
	if !decode(w, r, &in) {
		return
	}
	now := s.now().Format(time.RFC3339)
	desired := s.Store.Desired(a.DeviceID)
	s.reconcile(a.DeviceID, desired, &in, now)
	if len(in.ABIs) > 0 {
		_ = s.Store.UpdateDeviceInfo(a.DeviceID, func(i *store.DeviceInfo) {
			i.ABIs, i.SDK, i.SeenAt = in.ABIs, in.SDK, now
		})
	}
	_ = s.Store.UpdateAgent(a.DeviceID, func(x *store.Agent) {
		x.Version = in.AgentVersion
		if in.SentLog {
			x.SendLog = false
		}
		x.Report = &store.AgentReport{At: now, Result: truncate(in.Result, 500), Pending: in.Pending, Items: in.Items,
			Settings: in.Settings, Model: truncate(in.Model, 80), Android: truncate(in.Android, 40), LogAt: logAt(x.Report),
			Wake: truncate(in.Wake, 300), LateMinutes: in.LateMinutes, StandbyBucket: in.StandbyBucket, BatteryExempt: in.BatteryExempt}
	})
	s.noteTroubles(r.Context(), a.DeviceID, desired, &in)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// reportsUnreadable is the first app version that also names the installed apps it could not read.
// Before it, a missing app may just be an unreadable one.
const reportsUnreadable = 29

// reconcile makes the install records say what the TV says it has. A wanted build the TV now has
// becomes an install; an app that somebody removed or replaced on the TV stops being recorded as the
// one this server put there, or the page would call it up to date while the TV has nothing.
func (s *Server) reconcile(deviceID string, desired map[string]store.Desired, in *ReportIn, now string) {
	has := map[string]reportedApp{}
	for _, p := range in.Packages {
		has[p.Package] = p
	}
	state := map[string]string{}
	for _, it := range in.Items {
		state[it.Package] = it.State
	}
	for pkg, d := range desired {
		ip := d.InstalledPackage
		if ip == "" {
			ip = pkg
		}
		got, there := has[ip]
		cur, had := s.Store.Install(deviceID, pkg)
		switch {
		case there && got.ContentID != "" && got.ContentID == d.ContentID:
			if had && cur.ContentID == d.ContentID && cur.APKVersion == d.APKVersion && cur.PatchesVersion == d.PatchesVersion {
				continue
			}
			rec := store.Install{APKVersion: d.APKVersion, PatchesVersion: d.PatchesVersion, PatchSource: d.PatchSource,
				InstalledPackage: d.InstalledPackage, Source: d.Source, InstalledAt: now, ContentID: d.ContentID}
			if had && cur.ContentID == d.ContentID { // the same app under a newer label: nothing was installed
				rec.InstalledAt = cur.InstalledAt
				_ = s.Store.SetInstall(deviceID, pkg, rec)
				continue
			}
			_ = s.Store.RecordInstall(deviceID, pkg, d.Name, rec)
			slog.Info("installed on a TV", "device", deviceID, "package", pkg, "version", d.APKVersion, "patches", d.PatchesVersion)
		case there && got.ContentID != "" && had && got.ContentID != cur.ContentID:
			if cur.ContentID != "" { // not what we installed (a record without an identity only lacks it)
				cur.PatchesVersion = ""
				if got.VersionName != "" && !strings.HasPrefix(cur.APKVersion, got.VersionName) {
					cur.APKVersion = got.VersionName
				}
			}
			cur.ContentID = got.ContentID
			_ = s.Store.SetInstall(deviceID, pkg, cur)
		case !there && had && in.AgentVersion >= reportsUnreadable && slices.Contains([]string{"failed", "pending", "deferred"}, state[pkg]):
			slog.Info("an app is no longer on a TV", "device", deviceID, "package", pkg)
			_ = s.Store.RemoveInstall(deviceID, pkg)
		}
	}
}

func logAt(r *store.AgentReport) string {
	if r == nil {
		return ""
	}
	return r.LogAt
}

func truncate(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "")
	}
	return s
}

// uploadLog keeps the TV's debug log so it can be read from the page.
func (s *Server) uploadLog(w http.ResponseWriter, r *http.Request, a store.Agent) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLog))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, err.Error())
		return
	}
	if err := s.Store.SaveAgentLog(a.DeviceID, string(b), s.now()); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.Store.UpdateAgent(a.DeviceID, func(x *store.Agent) { x.SendLog = false })
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
