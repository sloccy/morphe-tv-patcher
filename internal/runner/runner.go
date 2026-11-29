// Package runner is one pass over every device: find the newest supported version of each
// chosen app, fetch and patch it once, install it where needed, and tell you what happened.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/abi"
	"github.com/sloccy/morphe-tv-patcher/internal/adb"
	"github.com/sloccy/morphe-tv-patcher/internal/config"
	"github.com/sloccy/morphe-tv-patcher/internal/helper"
	"github.com/sloccy/morphe-tv-patcher/internal/morphe"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/sources"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

const day = 24 * time.Hour

// ADB is the part of the adb client the runner uses.
type ADB interface {
	Connect(ctx context.Context, host string, known ...int) (int, error)
	// ConnectPort makes one attempt at one port and nothing more.
	ConnectPort(ctx context.Context, host string, port int) error
	// ConnectWithFallback tries fallback (the plain fixed port) only after known, mDNS and the scan failed.
	ConnectWithFallback(ctx context.Context, host string, fallback int, known ...int) (int, error)
	ABIs(ctx context.Context, serial string) ([]string, error)
	SDK(ctx context.Context, serial string) (int, error)
	InstalledVersion(ctx context.Context, serial, pkg string) (string, error)
	Install(ctx context.Context, serial, apk string) (bool, string)
	Pull(ctx context.Context, serial, devicePath, localPath string) error
	Uninstall(ctx context.Context, serial, pkg string) error
	Shell(ctx context.Context, serial, cmd string) (string, error)
	Playing(ctx context.Context, serial string) (bool, error)
	Reachable(ctx context.Context, host string, known ...int) (int, bool)
	// Probe is Reachable without the port scan, cheap enough to repeat every few minutes.
	Probe(ctx context.Context, host string, known ...int) (int, bool)
	Pair(ctx context.Context, host string, pairPort int, code string) error
	PairingPort(ctx context.Context, host string) int
	ConnectedPort(ctx context.Context, host string) int
	// LivePort is the port the adb server already has a working connection to host on (0 = none),
	// preferring prefer. It sends nothing to the TV.
	LivePort(ctx context.Context, host string, avoid int) int
	TCPIP(ctx context.Context, serial string, port int) error
	ResetServer(ctx context.Context) error
}

// Deps are the outside world; tests replace them. Patch sources are passed in so each
// repository gets its own release, bundle and app list.
type Deps struct {
	Latest   func(ctx context.Context, src store.Source) (*patches.Release, error)
	Download func(ctx context.Context, src store.Source, rel *patches.Release) (string, error)
	Apps     func(ctx context.Context, src store.Source, rel *patches.Release, mpp string) (*patches.List, error)
	// Cached returns the last bundle downloaded for a source, used when the repository cannot be
	// reached (or is gone) so existing setups keep working.
	Cached func(src store.Source) (*patches.Release, string, bool)
	// Probe asks which CPU builds an app version offers without downloading it.
	Probe func(ctx context.Context, src store.Source, pkg, name, version string) ([]string, error)
	// PausedUntil says when APKMirror lookups resume after it asked us to slow down (zero = not paused).
	PausedUntil func() time.Time
	Fetch       func(ctx context.Context, a sources.App, sdk int) (*sources.Fetched, error)
	Patch       func(ctx context.Context, o morphe.Options) error
	PackageOf   func(path string) (string, error)
}

// Options select what a run does.
type Options struct {
	DeviceID string   // only this device ("" = all)
	Package  string   // only this app
	Packages []string // with NoDevice: the apps to patch
	Force    bool     // reinstall even if up to date
	Manual   bool     // started from the page (Run now): connect to the TVs and check what is really installed
	DryRun   bool     // patch but do not install
	NoDevice bool     // do not touch adb at all (implies DryRun)
	ABIs     []string // with NoDevice: the CPU list to build for (default 32-bit)
	Source   string   // with NoDevice: the patch source id (default: the default source)
}

// Result is the outcome for one app on one device (or a device/run-level problem).
type Result struct {
	Device  string    `json:"device"`
	Package string    `json:"package,omitempty"`
	Name    string    `json:"name,omitempty"`
	OK      bool      `json:"ok"`
	Changed bool      `json:"changed"` // something was patched or installed
	Alert   bool      `json:"-"`       // worth a Telegram message
	Short   string    `json:"-"`       // the one-line form of a failure, for Telegram
	From    string    `json:"-"`       // an install: the version that was on the TV ("none" = nothing)
	To      string    `json:"-"`       // an install: the version now on the TV
	Patches string    `json:"-"`       // an install: the patches release it was built with
	Message string    `json:"message"`
	At      time.Time `json:"at"`
}

// SourceStatus is the state of one patch source's latest release.
type SourceStatus struct {
	ID      string `json:"id"`
	Repo    string `json:"repo"`
	Tag     string `json:"tag"`
	Error   string `json:"error,omitempty"`   // the source cannot be used at all
	Warning string `json:"warning,omitempty"` // unreachable, running on its last good bundle
}

// Status is what the UI shows about runs.
type Status struct {
	Running    bool           `json:"running"`
	StartedAt  time.Time      `json:"started_at"`
	FinishedAt time.Time      `json:"finished_at"`
	Sources    []SourceStatus `json:"sources"`
	Results    []Result       `json:"results"`
	// Steps says what the run is doing for each device id right now, while it runs.
	Steps map[string]string `json:"steps,omitempty"`
	// Reach is how each device id could be reached the last time the watch looked.
	Reach map[string]Reach `json:"reach,omitempty"`
}

// Runner holds the long-lived pieces.
type Runner struct {
	Cfg    config.Config
	Store  *store.Store
	ADB    ADB
	Deps   Deps
	Notify func(ctx context.Context, text string)
	Now    func() time.Time
	// Sleep waits between connect rounds; false means ctx ended first. Tests replace it.
	Sleep func(ctx context.Context, d time.Duration) bool

	mu        sync.Mutex
	status    Status
	lists     map[string]*patches.List // patch source id -> the apps its latest bundle supports
	listCache map[string]*patches.List // "<id>@<tag>@<repo>" -> parsed list, so a release is read once
	wake      chan Options
	learn     learner
	watching  watchState
	// reconnectPause is the wait between tries to reach adbd after it was restarted on the fixed port.
	reconnectPause time.Duration
}

// New makes a Runner.
func New(cfg config.Config, st *store.Store, a ADB, d Deps, notify func(context.Context, string)) *Runner {
	return &Runner{Cfg: cfg, Store: st, ADB: a, Deps: d, Notify: notify, Now: time.Now, Sleep: sleep, wake: make(chan Options, 1),
		lists: map[string]*patches.List{}, listCache: map[string]*patches.List{},
		reconnectPause: 2 * time.Second}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Status returns a copy of the current status.
func (r *Runner) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.status
	s.Results = append([]Result{}, s.Results...)
	s.Sources = append([]SourceStatus{}, s.Sources...)
	if s.Steps != nil {
		s.Steps = maps.Clone(s.Steps)
	}
	s.Reach = maps.Clone(s.Reach)
	return s
}

// Lists returns the apps each patch source supports (source id -> list); sources that have not
// loaded yet are missing.
func (r *Runner) Lists() map[string]*patches.List {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]*patches.List, len(r.lists))
	maps.Copy(out, r.lists)
	return out
}

// loaded is one patch source's latest release, bundle and app list.
type loaded struct {
	src  store.Source
	rel  *patches.Release
	mpp  string
	list *patches.List
	err  error
	warn string // set when the repository was unreachable and the last good bundle is used
}

// loadSource resolves a source's latest release, downloads the bundle and reads its apps. The
// parsed list is cached per release, so a release is read once however often this runs.
func (r *Runner) loadSource(ctx context.Context, src store.Source) *loaded {
	ld := &loaded{src: src}
	setStatus := func() {
		st := SourceStatus{ID: src.ID, Repo: src.Repo}
		if ld.rel != nil {
			st.Tag = ld.rel.Tag
		}
		if ld.err != nil {
			st.Error = ld.err.Error()
		}
		st.Warning = ld.warn
		r.mu.Lock()
		defer r.mu.Unlock()
		replaced := false
		for i := range r.status.Sources {
			if r.status.Sources[i].ID == src.ID {
				r.status.Sources[i], replaced = st, true
			}
		}
		if !replaced {
			r.status.Sources = append(r.status.Sources, st)
		}
	}
	defer setStatus()
	var fetchErr error
	if ld.rel, fetchErr = r.Deps.Latest(ctx, src); fetchErr != nil {
		fetchErr = fmt.Errorf("could not look up the latest release: %w", fetchErr)
	} else if ld.mpp, fetchErr = r.Deps.Download(ctx, src, ld.rel); fetchErr != nil {
		fetchErr = fmt.Errorf("could not download the patches: %w", fetchErr)
	}
	if fetchErr != nil {
		// the repository may be down, renamed or gone: keep working with the last good bundle
		cached, path, ok := (*patches.Release)(nil), "", false
		if r.Deps.Cached != nil {
			cached, path, ok = r.Deps.Cached(src)
		}
		if !ok {
			ld.rel, ld.err = nil, fetchErr
			return ld
		}
		ld.rel, ld.mpp = cached, path
		ld.warn = fmt.Sprintf("%v. Using the last good bundle (%s)", fetchErr, cached.Tag)
	}
	key := src.ID + "@" + ld.rel.Tag + "@" + src.Repo
	r.mu.Lock()
	cached := r.listCache[key]
	r.mu.Unlock()
	if cached == nil {
		if cached, ld.err = r.Deps.Apps(ctx, src, ld.rel, ld.mpp); ld.err != nil {
			ld.err = fmt.Errorf("could not read the patches: %w", ld.err)
			return ld
		}
		r.mu.Lock()
		r.listCache[key] = cached
		r.mu.Unlock()
	}
	ld.list = cached
	r.mu.Lock()
	r.lists[src.ID] = cached
	r.mu.Unlock()
	return ld
}

// RefreshLists loads every configured source so the page can list their apps straight away.
func (r *Runner) RefreshLists(ctx context.Context) {
	for _, src := range r.Store.Settings().Sources {
		if ld := r.loadSource(ctx, src); ld.err != nil {
			slog.Warn("patch source not loaded", "repo", src.Repo, "err", ld.err)
		}
	}
	r.LearnSelected(ctx)
}

// CheckRepo says whether a GitHub repository publishes a patch bundle, without saving anything.
func (r *Runner) CheckRepo(ctx context.Context, repo string, prerelease bool) error {
	rel, err := r.Deps.Latest(ctx, store.Source{Repo: repo, Prerelease: prerelease})
	if err != nil {
		return err
	}
	if rel.Size > patches.MaxBundleBytes {
		return fmt.Errorf("its bundle is %d MB, over the %d MB limit", rel.Size>>20, patches.MaxBundleBytes>>20)
	}
	return nil
}

// helperStep keeps the boot helper current on a reachable device and reports it as a result line
// only when it changed something or failed. It never stops the app updates.
func (r *Runner) helperStep(ctx context.Context, c *conn) []Result {
	res, err := r.ensureHelper(ctx, c)
	key := "helper:" + c.dev.ID
	line := Result{Device: c.dev.Name, Package: helper.Package, Name: "Boot helper"}
	switch {
	case err != nil:
		line.Message = "boot helper: " + err.Error()
		line.Short = c.dev.Name + ": boot helper problem: " + brief(err.Error())
		line.Alert = r.noteFailureAfter(key, err, false, min(2, r.Cfg.FailuresBeforeAlert))
		return []Result{line}
	case res.Installed:
		r.noteRecovered(key)
		line.OK, line.Changed = true, true
		how := "updated"
		if res.Replaced {
			// Worth saying: it means the app was removed first, so its grant, its Doze exemption
			// and its jobs were all set up again from nothing.
			how = "replaced"
		}
		line.Message = fmt.Sprintf("%s the boot helper (version %s); it switches Wireless debugging back on after the TV restarts and stops the TV expiring this server's pairing", how, res.Version)
		return []Result{line}
	}
	r.noteRecovered(key)
	return nil
}

// DeviceCheck is what a successful connection test found.
type DeviceCheck struct {
	Port   int
	ABIs   []string
	SDK    int
	Helper string // "installed (version N)", "not part of this build", or why it failed
	Tweaks string // what was done about the TV settings, if anything
	// KeyExpiry is the TV's adb_allowed_connection_time; "0" means the pairing never expires.
	KeyExpiry string
	// HelperJobs and HelperLog say whether the boot helper is really working: how many of its two
	// jobs Android has registered, and the last thing it logged.
	HelperJobs int
	HelperLog  string
}

// TestDevice connects to a device the way a run would (known port, mDNS, port scan) and reads
// its CPU. The error is plain advice the page can show as it is.
func (r *Runner) TestDevice(ctx context.Context, d store.Device) (DeviceCheck, error) {
	c, err := r.connectTries(ctx, d, 1) // one round: the page's button must answer quickly
	if err != nil {
		if errors.Is(err, adb.ErrNotPaired) {
			return DeviceCheck{}, fmt.Errorf("wireless debugging is on, but this server is not paired with %s (the pairing may have been reset). Use Pair… again", d.Name)
		}
		return DeviceCheck{}, fmt.Errorf("could not reach %s at %s. The TV may be off or asleep, or Wireless debugging is switched off (a reboot does that): turn it on in Developer options. The pairing is kept", d.Name, d.Host)
	}
	r.noteRecovered("device:" + d.ID)
	chk := DeviceCheck{Port: r.Store.Port(d.ID), ABIs: c.abis, SDK: c.sdk}
	res, err := r.ensureHelper(ctx, &c)
	chk.KeyExpiry = res.KeyExpiry
	switch {
	case err != nil:
		chk.Helper = "problem: " + err.Error()
	case res.Skipped:
		chk.Helper = "not part of this build"
	case res.Installed:
		chk.Helper = "installed just now (version " + res.Version + ")"
	default:
		chk.Helper = "installed (version " + res.Version + ")"
	}
	st := r.helperState(ctx, &c)
	chk.HelperJobs, chk.HelperLog = st.Jobs, st.Log
	// Last, because pinning the port restarts adbd and drops this connection.
	for _, l := range r.fixedPortStep(ctx, &c, true) {
		chk.Tweaks = l.Message
	}
	return chk, nil
}

// PairDevice registers this machine with a device's wireless debugging (one time), notes when
// it was paired, and then reads the device's CPU so the page can use it straight away. Reading
// the CPU is best effort: the pairing itself already worked if it fails.
func (r *Runner) PairDevice(ctx context.Context, d store.Device, pairPort int, code string) (cpuKnown bool, err error) {
	if err := r.ADB.Pair(ctx, d.Host, pairPort, code); err != nil {
		return false, err
	}
	_ = r.Store.UpdateDeviceInfo(d.ID, func(i *store.DeviceInfo) { i.PairedAt = r.Now().Format(time.RFC3339) })
	// Pairing leaves the adb server knowing the TV's current port, which is almost never the one
	// on record: without this the next connection dials the old one and looks like a dead TV.
	if p := r.ADB.ConnectedPort(ctx, d.Host); p > 0 {
		_ = r.Store.SetPort(d.ID, p)
	}
	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if _, err := r.connectTries(cctx, d, 1); err != nil {
		slog.Info("paired, but could not read the device yet", "device", d.Name, "err", err)
		return false, nil
	}
	return true, nil
}

// Trigger asks the scheduler for a run now. It returns false if one is already queued.
func (r *Runner) Trigger(o Options) bool {
	select {
	case r.wake <- o:
		return true
	default:
		return false
	}
}

// Loop runs once at start-up, then every Interval or when triggered, until ctx ends. Between
// runs it looks at the TVs every WatchEvery. One goroutine, so a manual and a scheduled run, or
// either of them and a watch, can never overlap.
func (r *Runner) Loop(ctx context.Context) {
	opts := Options{}
	for {
		r.Run(ctx, opts)
		r.watch(ctx)
		timer := time.NewTimer(r.Cfg.Interval)
		var tick <-chan time.Time
		var ticker *time.Ticker
		if r.Cfg.WatchEvery > 0 {
			ticker = time.NewTicker(r.Cfg.WatchEvery)
			tick = ticker.C
		}
		stop := func() {
			timer.Stop()
			if ticker != nil {
				ticker.Stop()
			}
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				stop()
				return
			case opts = <-r.wake:
				break wait
			case <-timer.C:
				opts = Options{}
				break wait
			case <-tick:
				r.watch(ctx)
			}
		}
		stop()
	}
}

// step records what the run is doing for these devices, for the page's progress line.
func (r *Runner) step(devs []*conn, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status.Steps == nil {
		r.status.Steps = map[string]string{}
	}
	for _, c := range devs {
		if c.dev.ID != "" {
			r.status.Steps[c.dev.ID] = text
			if p, ok := r.Store.Preparing(c.dev.ID); ok { // the TV, if it asks now, is told what the server is doing
				p.Step = text
				r.Store.SetPreparing(c.dev.ID, p)
			}
		}
	}
}

// CanRollback says whether an install may go back to an older version by uninstalling first.
func CanRollback(installedPkg string, ov store.Override) bool {
	return ov.CanUninstall() && installedPkg != "com.netflix.ninja"
}

// Run does one pass and sends any alerts.
func (r *Runner) Run(ctx context.Context, o Options) []Result {
	r.mu.Lock()
	r.status.Running, r.status.StartedAt, r.status.Steps = true, r.Now(), nil
	r.mu.Unlock()

	results := r.pass(ctx, o)

	for i := range results {
		results[i].At = r.Now()
	}
	r.mu.Lock()
	r.status.Running, r.status.FinishedAt, r.status.Results, r.status.Steps = false, r.Now(), results, nil
	r.mu.Unlock()
	if text := telegramText(results); text != "" && r.Notify != nil {
		r.Notify(ctx, text)
	}
	return results
}

type conn struct {
	dev    store.Device
	apps   []store.AppChoice // what this device should have (its sets plus its own extras)
	serial string
	abis   []string
	sdk    int
	// connected is false while the run is planning from what is on record. A TV with no open connection is only
	// connected to (ensureConn) when something needs it, because every new ADB session makes the
	// TV show a notice; one the adb server already holds is simply used.
	connected bool
	connErr   error    // why connecting failed this run, so it is tried and reported once
	reported  bool     // the unreachable message has been given for this device
	extra     []Result // lines from the connection-time steps (boot helper, TV settings)
	tcpipDue  bool     // adbd must be restarted on the fixed port once the run is done with it
	// agent is true for a TV that runs the TV Patcher app: the server never connects to it, it
	// only records which build the TV should have and the app pulls it.
	agent bool
	// staged holds the builds made for an agent TV during this run. They are published together
	// when its last app is finished (commit), never one at a time.
	staged map[string]store.Desired
}

// keyExpirySafety is how long tv-patcher lets a TV go untouched while Android is still counting
// down to dropping this server's pairing key. Android deletes a key that has not connected for
// adb_allowed_connection_time, 7 days by default, so a TV whose firmware would not take the
// helper's "never expire" is connected to well inside that week rather than on its edge.
const keyExpirySafety = 120 * time.Hour

// verifyDue says whether a scheduled run should connect to this TV just to check what is
// really installed: when it has not been reached for VerifyEvery, or never. A TV that has not
// confirmed its pairing keys never expire is reached sooner, whatever VerifyEvery says.
func (r *Runner) verifyDue(info store.DeviceInfo, known bool) bool {
	if !known || len(info.ABIs) == 0 {
		return true
	}
	every := r.Cfg.VerifyEvery
	if info.KeyExpiry != "0" && every > keyExpirySafety {
		every = keyExpirySafety
	}
	seen, err := time.Parse(time.RFC3339, info.SeenAt)
	return err != nil || r.Now().Sub(seen) > every
}

// ensureConn connects to the TV once per run, and then runs the steps that belong to a
// connection: keeping the boot helper current and the TV settings applied.
func (r *Runner) ensureConn(ctx context.Context, c *conn) error {
	if c.connected {
		return nil
	}
	if c.connErr != nil {
		return c.connErr
	}
	got, err := r.connect(ctx, c.dev)
	if err != nil {
		c.connErr = err
		return err
	}
	c.serial, c.abis, c.sdk, c.connected = got.serial, got.abis, got.sdk, true
	r.noteRecovered("device:" + c.dev.ID)
	c.extra = append(c.extra, r.helperStep(ctx, c)...)
	c.extra = append(c.extra, r.fixedPortStep(ctx, c, false)...)
	return nil
}

// deviceDownAlert is how long a TV has to stay unreachable, with no success in between, before
// tv-patcher sends a message about it.
const deviceDownAlert = day

// unreachable is the result line for a TV that could not be connected to.
func (r *Runner) unreachable(d store.Device, err error) Result {
	// Losing the pairing needs somebody at the TV, so it is said at once and not dressed up as a
	// TV that might just be asleep.
	if errors.Is(err, adb.ErrNotPaired) {
		return Result{Device: d.Name, Alert: r.noteDownFor("device:"+d.ID, err, deviceDownAlert), Short: d.Name + ": no longer paired, pair it again from the page",
			Message: fmt.Sprintf("%s (%s) answers but no longer accepts this server: pair it again from the page (Pair…). Android drops a pairing key it has not seen for a week, which the boot helper switches off once it is installed.", d.Name, d.Host)}
	}
	// A TV that does not answer is only worth a message once it has not answered for a full day.
	alert := r.noteDownFor("device:"+d.ID, err, deviceDownAlert)
	tries := ""
	if n := r.Cfg.ConnectAttempts; n > 1 {
		tries = fmt.Sprintf(" after %d tries", n)
	}
	return Result{Device: d.Name, Alert: alert, Short: d.Name + ": not reachable", Message: fmt.Sprintf("%s (%s) is not reachable%s: %v. If the TV is on, Wireless debugging is off (a restart does that, and so does joining an access point Android has not been told to trust): turn it back on in Developer options and tick \"Always allow on this network\" if asked. The pairing is kept.", d.Name, d.Host, tries, err)}
}

// appKey is one app from one patch source; devices that picked the same pair share the work.
type appKey struct{ pkg, src string }

func (r *Runner) pass(ctx context.Context, o Options) []Result {
	var out []Result

	// connect
	var conns []conn
	settings := r.Store.Settings()
	if o.NoDevice {
		src := o.Source // empty means the first patch source
		var choices []store.AppChoice
		if len(o.Packages) > 0 {
			for _, p := range o.Packages {
				choices = append(choices, store.AppChoice{Package: p, Source: src})
			}
		} else {
			seen := map[string]bool{}
			for _, d := range settings.Devices {
				for _, e := range store.Effective(settings, d.ID) {
					if !seen[e.Package+"\x00"+e.Source] {
						seen[e.Package+"\x00"+e.Source] = true
						choices = append(choices, e.AppChoice)
					}
				}
			}
		}
		conns = append(conns, conn{dev: store.Device{ID: "", Name: "(no device)"}, apps: choices, abis: abi.Normalize(o.ABIs)})
	} else {
		for _, d := range settings.Devices {
			if o.DeviceID != "" && d.ID != o.DeviceID {
				continue
			}
			var apps []store.AppChoice
			for _, e := range store.Effective(settings, d.ID) {
				apps = append(apps, e.AppChoice)
			}
			if len(apps) == 0 {
				r.forgetUnwanted(d.ID, nil) // a TV with nothing selected is wanted nothing (no-op without an agent)
				continue
			}
			info, known := r.Store.DeviceInfo(d.ID)
			c := conn{dev: d, abis: info.ABIs, sdk: info.SDK}
			if r.Store.HasAgent(d.ID) {
				c.agent, c.apps = true, apps
				if len(c.abis) == 0 {
					out = append(out, Result{Device: d.Name, Message: d.Name + ": its app has not told the server which CPU it has yet; open TV Patcher on the TV and press Check now"})
					continue
				}
				r.forgetUnwanted(d.ID, apps)
				if o.Manual || o.Force {
					r.Store.BumpRunSeq(d.ID) // so the app installs without waiting for the TV to be idle
				}
				conns = append(conns, c)
				continue
			}
			// Plan from what is on record. Connect now only for a manual run, a forced one, a TV
			// not yet seen for VerifyEvery (or never); otherwise only when an install needs it.
			if o.Manual || o.Force || r.verifyDue(info, known) || r.ADB.LivePort(ctx, d.Host, r.Cfg.TVFixedADBPort) > 0 { // a held connection costs the TV nothing
				r.step([]*conn{&c}, "Connecting")
				if err := r.ensureConn(ctx, &c); err != nil {
					out = append(out, r.unreachable(d, err))
					continue
				}
			}
			c.apps = apps
			conns = append(conns, c)
		}
	}

	// which apps, from which patch source, on which devices
	byApp := map[appKey][]*conn{}
	for i := range conns {
		for _, c := range conns[i].apps {
			if o.Package == "" || o.Package == c.Package {
				id := c.Source
				if src, ok := r.Store.Source(id); ok {
					id = src.ID // an empty source means the first one
				}
				k := appKey{c.Package, id}
				byApp[k] = append(byApp[k], &conns[i])
			}
		}
	}
	keys := make([]appKey, 0, len(byApp))
	for k := range byApp {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].pkg != keys[j].pkg {
			return keys[i].pkg < keys[j].pkg
		}
		return keys[i].src < keys[j].src
	})

	// load each patch source that is actually used, once
	srcs := map[string]*loaded{}
	for _, k := range keys {
		if _, done := srcs[k.src]; done {
			continue
		}
		src, ok := r.Store.Source(k.src)
		if !ok {
			srcs[k.src] = &loaded{src: store.Source{ID: k.src}, err: errors.New("this patch source was removed")}
			continue
		}
		srcs[k.src] = r.loadSource(ctx, src)
	}

	// A TV is handed its apps together: once every app in its set has been built or has failed, not
	// as each one finishes. remaining counts the apps still to do for each such TV.
	remaining := map[string]int{}
	for _, k := range keys {
		for _, c := range byApp[k] {
			if c.agent {
				remaining[c.dev.ID]++
			}
		}
	}
	for id, n := range remaining {
		r.Store.SetPreparing(id, store.Prep{Total: n, Since: r.Now()})
	}
	defer func() { // whatever happens, no TV is left waiting for this run
		for id := range remaining {
			r.Store.ClearPreparing(id)
		}
	}()
	defer func() { // Run now: every TV in it looks again, even one with nothing new to install
		if o.Manual || o.Force {
			for id := range remaining {
				r.Store.Kick(id)
			}
		}
	}()
	finished := func(k appKey) {
		for _, c := range byApp[k] {
			if c.agent {
				r.notePrepared(ctx, c, remaining, &out)
			}
		}
	}

	warned := map[string]bool{}
	for _, k := range keys {
		ld := srcs[k.src]
		if ld.err != nil {
			alert := r.noteFailure("source:"+k.src, ld.err, false)
			for i, c := range byApp[k] {
				out = append(out, Result{Device: c.dev.Name, Package: k.pkg, Name: patches.PrettyName(k.pkg), OK: false, Alert: alert && i == 0, Short: "Patch source " + ld.src.Repo + " unavailable",
					Message: fmt.Sprintf("%s: patch source %s unavailable: %v", patches.PrettyName(k.pkg), ld.src.Repo, ld.err)})
			}
			finished(k)
			continue
		}
		if ld.warn != "" {
			// running on the cached bundle: say so (once the failure repeats), then carry on
			if r.noteFailure("source:"+k.src, errors.New(ld.warn), false) && !warned[k.src] {
				warned[k.src] = true
				out = append(out, Result{OK: false, Alert: true, Short: "Patch source " + ld.src.Repo + " unreachable, using the cached bundle", Message: fmt.Sprintf("patch source %s is unreachable and its apps are running on a cached bundle: %s. If the repository is gone for good, remove it on the page.", ld.src.Repo, ld.warn)})
			}
		} else {
			r.noteRecovered("source:" + k.src)
		}
		out = append(out, r.app(ctx, o, ld, k.pkg, byApp[k])...)
		finished(k)
	}
	r.finishFixedPort(ctx, conns) // last: it restarts adbd, which drops the connection
	for i := range conns {
		out = append(out, conns[i].extra...)
	}
	if len(out) == 0 {
		out = append(out, Result{OK: true, Message: "nothing to do: no device has any apps selected"})
	}
	return out
}

// connectRound is one pass of the connect sequence: find the port, then read the TV's CPU over it.
func (r *Runner) connectRound(ctx context.Context, d store.Device) (conn, error) {
	fixed := r.Cfg.TVFixedADBPort
	// A connection the adb server already holds is used as it is: reconnecting would only make the
	// TV show another notice, and the fallbacks below are for when it has dropped. The encrypted
	// wireless port is preferred; the fixed one is dialled last, after mDNS and the port scan.
	port := r.ADB.LivePort(ctx, d.Host, fixed)
	if port > 0 && port == fixed {
		if up := r.leaveFixedPort(ctx, d.ID, d.Host, d.Name); up > 0 {
			port = up
		}
	}
	if port == 0 {
		var known []int
		if p := r.Store.Port(d.ID); p > 0 && p != fixed {
			known = append(known, p)
		}
		var err error
		if port, err = r.ADB.ConnectWithFallback(ctx, d.Host, fixed, known...); err != nil {
			return conn{}, err
		}
	}
	// A remembered port that has gone is kept on failure: one dropped Wi-Fi packet must not erase
	// the right answer. A connect that works saves the port it really reached, so a moved port is
	// still replaced.
	if port != fixed { // the fixed port is always there; what is remembered is the one that has to be found
		_ = r.Store.SetPort(d.ID, port)
	}
	serial := fmt.Sprintf("%s:%d", d.Host, port)
	abis, err := r.ADB.ABIs(ctx, serial)
	if err != nil {
		return conn{}, err
	}
	sdk, _ := r.ADB.SDK(ctx, serial)
	_ = r.Store.SetDeviceInfo(d.ID, store.DeviceInfo{ABIs: abis, SDK: sdk, SeenAt: r.Now().Format(time.RFC3339)})
	return conn{dev: d, serial: serial, abis: abis, sdk: sdk}, nil
}

// roundTimeout bounds one connect round, so a wedged adb cannot hold a run for good.
const roundTimeout = 90 * time.Second

// connect goes through the whole connect sequence from the start, up to ConnectAttempts times,
// before it gives up: a TV on Wi-Fi often misses the first packets or answers mDNS late, and it
// is not worth a message to say so. The adb server is restarted before the last round.
func (r *Runner) connect(ctx context.Context, d store.Device) (conn, error) {
	return r.connectTries(ctx, d, max(1, r.Cfg.ConnectAttempts))
}

func (r *Runner) connectTries(ctx context.Context, d store.Device, attempts int) (conn, error) {
	var lastErr error
	notPaired := 0
	wait := r.Cfg.ConnectRetryWait
	for round := 1; round <= attempts; round++ {
		if round > 1 {
			r.stepFor(d.ID, fmt.Sprintf("Connecting (try %d of %d)", round, attempts))
			if round == attempts {
				r.resetAdbServer(ctx, d)
			}
		}
		rctx, cancel := context.WithTimeout(ctx, roundTimeout)
		c, err := r.connectRound(rctx, d)
		cancel()
		if err == nil {
			return c, nil
		}
		lastErr = err
		if errors.Is(err, adb.ErrNotPaired) {
			notPaired++
		} else {
			notPaired = 0
		}
		// Losing the pairing is only believed when it is said twice in a row
		if notPaired >= 2 || ctx.Err() != nil || round == attempts {
			break
		}
		slog.Warn("connecting to the TV failed, trying again from the start", "device", d.Name, "try", round, "of", attempts, "err", err)
		if !r.Sleep(ctx, wait) {
			break
		}
		wait *= 2
	}
	return conn{}, lastErr
}

// leaveFixedPort is for a TV whose held connection is the plain fixed port: it asks the LAN whether
// the encrypted wireless-debugging port is advertised and, if so, connects to it, remembers it and
// returns it. Otherwise (not advertised, would not connect) it returns 0 and the fixed connection
// stays in use. mDNS opens no session, so the TV only shows a notice for the one real switch.
func (r *Runner) leaveFixedPort(ctx context.Context, id, host, name string) int {
	fixed := r.Cfg.TVFixedADBPort
	var known []int
	if p := r.Store.Port(id); p > 0 && p != fixed {
		known = append(known, p)
	}
	p, ok := r.ADB.Probe(ctx, host, known...)
	if !ok || p == fixed {
		return 0
	}
	if err := r.ADB.ConnectPort(ctx, host, p); err != nil {
		slog.Info("the encrypted port is advertised but did not connect, staying on the fixed port", "device", name, "port", p, "err", err)
		return 0
	}
	_ = r.Store.SetPort(id, p)
	slog.Info("moved from the fixed port to the encrypted wireless-debugging port", "device", name, "port", p)
	return p
}

// resetAdbServer restarts the adb server in case it is wedged, unless another TV holds a working
// connection through it: killing the server drops every session, and each reconnect makes that
// TV show a notice, for a problem that is not its own.
func (r *Runner) resetAdbServer(ctx context.Context, d store.Device) {
	for _, o := range r.Store.Settings().Devices {
		if o.ID != d.ID && r.ADB.LivePort(ctx, o.Host, r.Cfg.TVFixedADBPort) > 0 {
			slog.Info("not restarting the adb server: another TV is connected through it", "device", o.Name)
			return
		}
	}
	if err := r.ADB.ResetServer(ctx); err != nil {
		slog.Warn("could not restart the adb server", "err", err)
	}
}

// stepFor is step for one device id.
func (r *Runner) stepFor(id, text string) {
	r.step([]*conn{{dev: store.Device{ID: id}}}, text)
}

type patched struct {
	path, installedPkg string
	err                error
}

func (r *Runner) app(ctx context.Context, o Options, ld *loaded, pkg string, cs []*conn) []Result {
	rel, src := ld.rel, ld.src
	var out []Result
	name := pkg
	newest := ""
	if a, ok := ld.list.App(pkg); ok {
		name, newest = a.Name, a.Target
	}
	res := func(c *conn, ok bool, msg string) Result {
		return Result{Device: c.dev.Name, Package: pkg, Name: name, OK: ok, Message: msg}
	}
	if newest == "" {
		for _, c := range cs {
			out = append(out, res(c, false, fmt.Sprintf("%s: not supported by %s %s", name, src.Repo, rel.Tag)))
		}
		return out
	}

	// who needs it
	var need []*conn
	for _, c := range cs {
		in, has := r.Store.Install(c.dev.ID, pkg)
		if c.agent && !o.Force {
			// The TV pulls: the build is wanted once the server has recorded it, and it is there once the
			// app has reported it. Either way there is nothing to build.
			if w, ok := r.Store.DesiredFor(c.dev.ID, pkg); ok && w.APKVersion == newest && w.PatchesVersion == rel.Tag && w.PatchSource == src.ID {
				state := "queued for the TV, which takes it at its next check"
				if has && in.ContentID == w.ContentID && in.APKVersion == newest {
					state = "up to date"
				}
				out = append(out, res(c, true, fmt.Sprintf("%s on %s: %s (%s, patches %s)", name, c.dev.Name, state, newest, rel.Tag)))
				continue
			}
			need = append(need, c)
			continue
		}
		if !o.Force && has && in.APKVersion == newest && in.PatchesVersion == rel.Tag && !o.NoDevice &&
			in.PatchSource == src.ID {
			ip := in.InstalledPackage
			if ip == "" {
				ip = pkg
			}
			if !c.connected { // not connected this run: the record is what we go by
				out = append(out, res(c, true, fmt.Sprintf("%s on %s: up to date (%s, patches %s)", name, c.dev.Name, newest, rel.Tag)))
				continue
			}
			if v, _ := r.ADB.InstalledVersion(ctx, c.serial, ip); v != "" {
				out = append(out, res(c, true, fmt.Sprintf("%s on %s: up to date (%s, patches %s)", name, c.dev.Name, newest, rel.Tag)))
				continue
			}
		}
		need = append(need, c)
	}
	if len(need) == 0 {
		return out
	}

	// Devices with the same CPU list share one fetch and one patched file; a device with a
	// different list (a 64-bit box next to a 32-bit one) gets its own build.
	ov := r.Store.Override(pkg)
	groups := map[string][]*conn{}
	var keys []string
	for _, c := range need {
		k := abi.Key(c.abis)
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], c)
	}
	sort.Strings(keys)
	recovered := false
	for _, key := range keys {
		gc := groups[key]
		out = append(out, r.appGroup(ctx, o, ld, pkg, name, newest, ov, gc, key, &recovered)...)
	}
	r.prune(pkg)
	return out
}

// appGroup fetches, patches and installs one app for devices that share a CPU list.
func (r *Runner) appGroup(ctx context.Context, o Options, ld *loaded, pkg, name, newest string,
	ov store.Override, gc []*conn, key string, recovered *bool) []Result {
	rel, mpp, src := ld.rel, ld.mpp, ld.src
	var out []Result
	res := func(c *conn, ok bool, msg string) Result {
		return Result{Device: c.dev.Name, Package: pkg, Name: name, OK: ok, Message: msg}
	}
	abis := gc[0].abis
	sdk := 0
	for _, c := range gc {
		if c.sdk > 0 && (sdk == 0 || c.sdk < sdk) {
			sdk = c.sdk
		}
	}
	r.step(gc, "Downloading "+name)
	fetched, err := r.Deps.Fetch(ctx, sources.App{Package: pkg, Name: name, Version: newest, Sources: ov.Sources,
		SignerPin: strings.ToLower(ov.SignerSHA256), SlugOverride: ov.APKMirror, ABIs: abis, AllowPhone: src.AllowPhone}, sdk)
	if err != nil {
		fe, _ := errors.AsType[*sources.FetchError](err)
		if fe != nil {
			_ = r.Store.SetBuilds(pkg, newest, fe.Available)
		}
		if fe != nil && fe.NoBuild {
			// the release exists, but not for this CPU: say so once, it is not a download failure
			alert := r.noteNoBuild(pkg, newest, key)
			msg := fmt.Sprintf("%s: no build of %s runs on %s (%s). The app or its patches only offer other CPU architectures",
				name, newest, gc[0].dev.Name, strings.Join(abis, ","))
			for i, c := range gc {
				x := res(c, false, msg)
				x.Alert = alert && i == 0
				x.Short = fmt.Sprintf("%s: no %s build for %s", name, newest, gc[0].dev.Name)
				out = append(out, x)
			}
			return out
		}
		alert := r.noteFailure(pkg, err, fe != nil && fe.Fatal)
		n := r.Store.App(pkg).FetchFailures
		msg := fmt.Sprintf("%s: cannot get %s (%d cycle%s in a row): %v. Drop the .apkm into %s/ (newest supported version; no fallback to older)",
			name, newest, n, plural(n), err, filepath.Join(r.Cfg.Input(), pkg))
		for i, c := range gc {
			x := res(c, false, msg)
			x.Alert = alert && i == 0 // one message per app and CPU group, not per device
			x.Short = fmt.Sprintf("%s: cannot download %s", name, newest)
			out = append(out, x)
		}
		return out
	}
	_ = r.Store.SetBuilds(pkg, newest, fetched.Available)
	if filepath.Dir(fetched.Path) == filepath.Clean(r.Cfg.Cache()) {
		_ = r.Store.UpdateApp(pkg, func(a *store.AppState) {
			if a.CacheFiles == nil {
				a.CacheFiles = map[string]string{}
			}
			a.CacheFiles[fetched.Path] = newest
		})
	}
	if r.noteRecovered(pkg) {
		*recovered = true
	}

	// Patch once for this CPU list, unless this very build was made before and its result is
	// still on disk. id identifies what came out, so the devices below can tell whether they
	// already have it.
	out2 := r.outputPath(pkg, newest, rel.Tag, key, src.ID)
	bk := r.buildKey(pkg, newest, src.ID, mpp, key, fetched.Path, ov)
	var patchErr error
	id := ""
	if !o.Force {
		id = r.reuse(pkg, bk, out2)
	}
	if id != "" {
		slog.Info("reusing the patched apk already built from these inputs", "package", pkg,
			"version", newest, "file", filepath.Base(out2))
	} else {
		r.step(gc, "Patching "+name)
		patchErr = r.Deps.Patch(ctx, morphe.Options{Jar: r.Cfg.MorpheJar, MPP: mpp, Input: fetched.Path, Out: out2,
			Keystore: r.Cfg.Keystore(), BytecodeMode: r.Cfg.BytecodeMode,
			OptionsFile: ov.OptionsFile, Enable: ov.Enable, Disable: ov.Disable})
		if patchErr == nil {
			if id = contentID(pkg, out2); id != "" {
				_ = r.Store.SetPatchedID(pkg, bk, id)
			}
		}
	}
	p := &patched{path: out2, err: patchErr, installedPkg: pkg}
	if patchErr == nil {
		// A clone patch legitimately renames the package, but the name comes from the patched
		// APK's own manifest and ends up in adb command lines and file paths, so take it only
		// when it really looks like a package name.
		if ip, err := r.Deps.PackageOf(out2); err == nil && ip != "" {
			if store.ValidPackage(ip) {
				p.installedPkg = ip
			} else {
				slog.Warn("patched apk declares an implausible package name; keeping the original",
					"package", pkg, "declared", ip)
			}
		}
	}

	for _, c := range gc {
		if p.err != nil {
			x := res(c, false, fmt.Sprintf("%s: patching %s failed: %v", name, newest, p.err))
			x.Short = fmt.Sprintf("%s: patching %s failed", name, newest)
			x.Alert = true
			out = append(out, x)
			continue
		}
		via := "via " + fetched.Detail
		if o.NoDevice || o.DryRun {
			x := res(c, true, fmt.Sprintf("%s: patched %s %s (dry run, not installed) -> %s", name, newest, via, filepath.Base(p.path)))
			x.Changed = true
			out = append(out, x)
			continue
		}
		prev, cur := "", store.Install{}
		if in, ok := r.Store.Install(c.dev.ID, pkg); ok {
			prev, cur = in.APKVersion, in
		}
		if c.agent {
			out = append(out, r.deliver(c, o, pkg, name, newest, rel.Tag, src.ID, fetched.Detail, id, ov, p, cur))
			continue
		}
		// This release changes nothing for this app: the rebuild is the very APK the device
		// already has. Record the new release and leave the TV alone, so no connection is made,
		// nothing shows on the screen and the app is not restarted. A run that is connected to the
		// TV anyway asks it first, the way the up-to-date check does, so Run now still notices an
		// app that was removed by hand.
		if !o.Force && id != "" && cur.ContentID == id && cur.APKVersion == newest && r.stillThere(ctx, c, cur, pkg) {
			cur.PatchesVersion, cur.PatchSource = rel.Tag, src.ID
			_ = r.Store.SetInstall(c.dev.ID, pkg, cur)
			msg := fmt.Sprintf("%s on %s: patches %s change nothing for it, keeping the installed %s",
				name, c.dev.Name, rel.Tag, newest)
			x := res(c, true, msg)
			if *recovered { // or the news that the download problem is over never goes out
				x.Message, x.Alert, *recovered = "recovered, "+msg, true, false
			}
			out = append(out, x)
			continue
		}
		// Nothing playing on the TV may be interrupted by an install; the next scheduled run tries
		// again. Run now, Force and dry runs go ahead regardless. This is asked only once it is
		// clear the device really needs the new build, so a release that changes nothing for an app
		// never reaches the TV at all.
		if !o.Manual && !o.Force && r.playing(ctx, c) {
			r.step([]*conn{c}, "Waiting: something is playing")
			out = append(out, res(c, true, fmt.Sprintf("%s on %s: update to %s is waiting, something is playing; the next scheduled run will try again", name, c.dev.Name, newest)))
			continue
		}
		r.step([]*conn{c}, "Installing "+name)
		if err := r.ensureConn(ctx, c); err != nil {
			x := Result{Device: c.dev.Name, Message: fmt.Sprintf("%s on %s: not installed, the TV is not reachable", name, c.dev.Name)}
			if !c.reported { // the explanation and the alert once per TV, not once per app
				x, c.reported = r.unreachable(c.dev, err), true
			}
			x.Package, x.Name = pkg, name
			out = append(out, x)
			continue
		}
		if err := r.install(ctx, c, pkg, p, ov); err != nil {
			x := res(c, false, fmt.Sprintf("%s on %s: %v", name, c.dev.Name, err))
			x.Short = fmt.Sprintf("%s on %s: %s", name, c.dev.Name, brief(err.Error()))
			x.Alert = true
			out = append(out, x)
			continue
		}
		_ = r.Store.SetInstall(c.dev.ID, pkg, store.Install{APKVersion: newest, PatchesVersion: rel.Tag, PatchSource: src.ID,
			InstalledPackage: p.installedPkg, Source: fetched.Detail, InstalledAt: r.Now().Format(time.RFC3339),
			ContentID: id})
		r.dropOld(pkg, newest)
		if prev == "" {
			prev = "none"
		}
		msg := fmt.Sprintf("%s on %s: %s -> %s (patches %s) %s", name, c.dev.Name, prev, newest, rel.Tag, via)
		if prev == newest {
			msg = fmt.Sprintf("%s on %s: reinstalled %s: same app version, but patches %s changed the patched app (code the patches share between apps counts) %s",
				name, c.dev.Name, newest, rel.Tag, via)
		}
		if *recovered {
			msg = "recovered, " + msg
			*recovered = false
		}
		x := res(c, true, msg)
		x.Changed, x.Alert = true, true
		x.From, x.To, x.Patches = prev, newest, rel.Tag
		out = append(out, x)
	}
	return out
}

// playing connects to the TV and says whether something is playing on it. A TV that cannot be
// reached, or a check that fails, counts as idle so the normal flow reports the problem and an
// unreliable check can never hold updates back for good.
func (r *Runner) playing(ctx context.Context, c *conn) bool {
	if err := r.ensureConn(ctx, c); err != nil {
		return false
	}
	busy, err := r.ADB.Playing(ctx, c.serial)
	if err != nil {
		slog.Warn("could not tell whether the TV is playing", "device", c.dev.Name, "err", err)
		return false
	}
	return busy
}

// noteNoBuild records that a version has no build for a CPU list and reports whether this is
// the first time (so the message goes out once, not every cycle).
func (r *Runner) noteNoBuild(pkg, version, key string) bool {
	k := "nobuild:" + pkg + ":" + version + ":" + key
	first := r.Store.App(k).LastFetchAlert == 0
	if first {
		now := r.Now().Unix()
		_ = r.Store.UpdateApp(k, func(a *store.AppState) { a.LastFetchAlert = now })
	}
	return first
}

func (r *Runner) install(ctx context.Context, c *conn, pkg string, p *patched, ov store.Override) error {
	ok, msg := r.ADB.Install(ctx, c.serial, p.path)
	if ok {
		return nil
	}
	why := ""
	switch {
	case strings.Contains(msg, "UPDATE_INCOMPATIBLE"):
		// signed with a different key than the installed copy (e.g. installed by Morphe Manager)
		why = "signature differs from the installed app"
	case strings.Contains(msg, "VERSION_DOWNGRADE"):
		// Android only goes back to an older version of a non-debuggable app by uninstalling first
		why = "the installed app is newer than this build, and Android can only go back by uninstalling it"
	}
	if why != "" {
		if CanRollback(p.installedPkg, ov) {
			if err := r.ADB.Uninstall(ctx, c.serial, p.installedPkg); err != nil {
				return err
			}
			if ok, msg = r.ADB.Install(ctx, c.serial, p.path); ok {
				return nil
			}
		} else {
			return fmt.Errorf("%s. Uninstall %s on the TV (you will have to log in again) or remove allow_uninstall=false for %s in settings.json", why, p.installedPkg, pkg)
		}
	}
	if len(msg) > 300 {
		msg = msg[len(msg)-300:]
	}
	return fmt.Errorf("install failed: %s", strings.TrimSpace(msg))
}

// noteFailure counts a failed cycle for key and reports whether to alert: only after
// FailuresBeforeAlert in a row (a wrong or tampered file alerts at once), and then only once: not again
// until it has cleared (noteRecovered) and gone wrong again.
func (r *Runner) noteFailure(key string, err error, fatal bool) bool {
	return r.noteFailureAfter(key, err, fatal, r.Cfg.FailuresBeforeAlert)
}

// noteFailureAfter is noteFailure with its own number of failed cycles before the alert.
func (r *Runner) noteFailureAfter(key string, err error, fatal bool, after int) bool {
	now := r.Now()
	alert := false
	_ = r.Store.UpdateApp(key, func(a *store.AppState) {
		a.FetchFailures++
		msg := err.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
		a.LastFetchError = msg
		first := a.LastFetchAlert == 0 // nothing was said about this since it last worked
		if first && (fatal || a.FetchFailures >= after) {
			alert = true
			a.LastFetchAlert = now.Unix()
		}
	})
	return alert
}

// noteDownFor counts a failed cycle for key and reports whether to alert: only once the failures
// have gone on, without a single success between them, for the whole of d. A TV that is off for the
// evening or drops off Wi-Fi for a while is not worth a message; one that stays gone for a day is.
func (r *Runner) noteDownFor(key string, err error, d time.Duration) bool {
	now := r.Now()
	alert := false
	_ = r.Store.UpdateApp(key, func(a *store.AppState) {
		a.FetchFailures++
		if a.FirstFailure == 0 {
			a.FirstFailure = now.Unix()
		}
		msg := err.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
		a.LastFetchError = msg
		down := now.Unix()-a.FirstFailure >= int64(d/time.Second)
		first := a.LastFetchAlert == 0
		if down && first {
			alert = true
			a.LastFetchAlert = now.Unix()
		}
	})
	return alert
}

// noteRecovered clears the failure counters and says whether an alert had gone out before.
func (r *Runner) noteRecovered(key string) bool {
	was := r.Store.App(key).LastFetchAlert != 0
	if r.Store.App(key).FetchFailures != 0 || was {
		_ = r.Store.UpdateApp(key, func(a *store.AppState) {
			a.FetchFailures, a.LastFetchError, a.LastFetchAlert, a.FirstFailure = 0, "", 0, 0
		})
	}
	return was
}

// dropOld runs after an app was installed at version: the downloaded bundles for older versions
// (that no patch source still targets) and the patched files for any other version are no longer needed, so they are deleted. Files you dropped into the input
// folder are never touched.
func (r *Runner) dropOld(pkg, version string) {
	cache := filepath.Clean(r.Cfg.Cache())
	// another patch source may still aim at a different version of this app
	wanted := map[string]bool{version: true}
	for _, l := range r.Lists() {
		if a, ok := l.App(pkg); ok {
			wanted[a.Target] = true
		}
	}
	_ = r.Store.UpdateApp(pkg, func(a *store.AppState) {
		for p, v := range a.CacheFiles {
			if wanted[v] || patches.VersionLess(version, v) { // needed, or newer than what was installed
				if _, err := os.Stat(p); err != nil {
					delete(a.CacheFiles, p) // already gone
				}
				continue
			}
			if filepath.Dir(p) == cache {
				_ = os.Remove(p)
			}
			delete(a.CacheFiles, p)
		}
		// a remembered build of a version that is gone can never be reused again
		for k := range a.Patched {
			v, _, ok := strings.Cut(k, "|")
			if !ok || (!wanted[v] && !patches.VersionLess(version, v)) {
				delete(a.Patched, k)
			}
		}
	})
	keep := pkg + "-" + safe(version) + "-"
	wantedByATV := r.Store.DesiredFiles() // a TV that has not downloaded its build yet still needs it
	for _, pat := range []string{pkg + "-*.apk", pkg + "-*.result.json"} {
		old, _ := filepath.Glob(filepath.Join(r.Cfg.Output(), pat))
		for _, f := range old {
			if !strings.HasPrefix(filepath.Base(f), keep) && !wantedByATV[f] {
				_ = os.Remove(f)
			}
		}
	}
}

// prune keeps the newest few patched files and bundles. Each kind is counted on its own: with
// both in one budget an app built for several CPU lists lost one of its APKs to the result files
// of another, and with it the chance to reuse that build.
func (r *Runner) prune(pkg string) {
	keepNewest(r.Cfg.Output(), []string{pkg + "-*.apk"}, 4, r.Store.DesiredFiles())
	keepNewest(r.Cfg.Output(), []string{pkg + "-*.result.json"}, 4, nil)
	r.pruneCache()
}

// cacheMaxAge is how long a downloaded bundle that nothing on record points to is kept.
const cacheMaxAge = 30 * day

// pruneCache removes only bundles that cannot be needed again. A downloaded bundle is never
// deleted just because the cache is "full": every app's current bundle stays, so a new patches
// release or a new TV never means downloading it from APKMirror a second time. Bundles recorded
// for an app are removed by dropOld once a newer version is installed. A file nothing records
// (from before that tracking) stays while its name carries an installed version, and otherwise
// goes after cacheMaxAge.
func (r *Runner) pruneCache() {
	tracked := r.Store.CacheFileSet()
	versions := r.Store.InstalledVersions()
	installed := make([]string, 0, len(versions))
	for _, v := range versions {
		installed = append(installed, "-"+patches.Slug(v)+"-")
	}
	entries, _ := os.ReadDir(r.Cfg.Cache())
	for _, en := range entries {
		switch filepath.Ext(en.Name()) {
		case ".apkm", ".xapk", ".apks", ".apk":
		default:
			continue
		}
		p := filepath.Join(r.Cfg.Cache(), en.Name())
		if en.IsDir() || tracked[p] || r.Now().Sub(mtime(p)) < cacheMaxAge {
			continue
		}
		if slices.ContainsFunc(installed, func(v string) bool { return strings.Contains(en.Name(), v) }) {
			continue
		}
		_ = os.Remove(p)
	}
}

func keepNewest(dir string, patterns []string, keep int, protected map[string]bool) {
	var files []string
	for _, p := range patterns {
		m, _ := filepath.Glob(filepath.Join(dir, p))
		files = append(files, m...)
	}
	sort.Slice(files, func(i, j int) bool { return mtime(files[i]).After(mtime(files[j])) })
	for _, f := range files[min(keep, len(files)):] {
		if protected[f] {
			continue
		}
		_ = os.Remove(f)
	}
}

func mtime(p string) time.Time {
	if st, err := os.Stat(p); err == nil {
		return st.ModTime()
	}
	return time.Time{}
}

func safe(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, " ", "_"), "/", "_") }

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
