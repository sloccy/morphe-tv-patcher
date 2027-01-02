// Package runner is one pass over every device: find the newest supported version of each
// chosen app, fetch and patch it once, install it where needed, and tell you what happened.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/abi"
	"github.com/sloccy/morphe-tv-patcher/internal/config"
	"github.com/sloccy/morphe-tv-patcher/internal/morphe"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/sources"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

const day = 24 * time.Hour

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
	// Add checks a file the user supplied and keeps it in the app's drop folder.
	Add func(ctx context.Context, a sources.App, wanted []sources.Wanted, ext string, r io.Reader) (string, error)
}

// Options select what a run does.
type Options struct {
	DeviceID string   // only this device ("" = all)
	Package  string   // only this app
	Packages []string // only these apps; with NoDevice: the apps to patch
	Force    bool     // reinstall even if up to date
	Manual   bool     // started from the page (Run now): connect to the TVs and check what is really installed
	Extra    bool     // not one of the scheduled runs: a failure it meets again does not count as one more
	DryRun   bool     // patch but do not install
	NoDevice bool     // build only: record nothing for any TV (implies DryRun)
	ABIs     []string // with NoDevice: the CPU list to build for (default 32-bit)
	Source   string   // with NoDevice: the patch source id (default: the default source)
}

// Result is the outcome for one app on one device (or a device/run-level problem).
type Result struct {
	Device  string `json:"device"`
	Package string `json:"package,omitempty"`
	Name    string `json:"name,omitempty"`
	OK      bool   `json:"ok"`
	Changed bool   `json:"changed"` // something was patched or installed
	Alert   bool   `json:"-"`       // worth a Telegram message
	Short   string `json:"-"`       // the one-line form of a failure, for Telegram
	From    string `json:"-"`       // an install: the version that was on the TV ("none" = nothing)
	To      string `json:"-"`       // an install: the version now on the TV
	Patches string `json:"-"`       // an install: the patches release it was built with
	Message string `json:"message"`
	// Retrying is a failure that has not lasted long enough to be worth a message: it may well pass.
	Retrying bool      `json:"retrying,omitempty"`
	Get      string    `json:"get,omitempty"` // the file could not be downloaded: where to get it by hand
	At       time.Time `json:"at"`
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
	NextAt     time.Time      `json:"next_at"` // when the next run starts by itself
	// Steps says what the run is doing for each device id right now, while it runs.
	Steps map[string]string `json:"steps,omitempty"`
}

// Runner holds the long-lived pieces.
type Runner struct {
	Cfg    config.Config
	Store  *store.Store
	Deps   Deps
	Notify func(ctx context.Context, text string)
	Now    func() time.Time
	Settle time.Duration // how long after the last change of the settings a run starts by itself
	Retry  time.Duration // how long after a run with failures that may pass it is tried again; doubles each time

	mu        sync.Mutex
	status    Status
	lists     map[string]*patches.List // patch source id -> the apps its latest bundle supports
	listCache map[string]*patches.List // "<id>@<tag>@<repo>" -> parsed list, so a release is read once
	wake      chan Options
	changed   chan struct{} // the settings changed: see Soon
	learn     learner
	// staged holds the files this run has built for TVs whose sets are not published yet, which
	// cleaning up the output folder must leave alone. Only the run's own goroutine touches it.
	staged map[string]bool
	// said holds the problems this run is about to report, by failure key. They are marked as
	// reported once the message has been handed over, so a restart in the middle of a run (which can
	// take an hour) does not lose the only message there would ever be.
	said  map[string]saidMark
	extra bool // the run under way is an extra one (Options.Extra)
	again bool // the run met something that may well have passed by the time it is tried again
	// gone holds the checksums of published files that TVs asked for in vain (see Serve).
	gone  map[string]bool
	sumMu sync.Mutex
	sums  map[string]fileSum // checksums of published files, by path
}

// saidMark is one problem being reported; fatal as in noteFailure.
type saidMark struct{ fatal bool }

// New makes a Runner.
func New(cfg config.Config, st *store.Store, d Deps, notify func(context.Context, string)) *Runner {
	return &Runner{Cfg: cfg, Store: st, Deps: d, Notify: notify, Now: time.Now, wake: make(chan Options, 1), changed: make(chan struct{}, 1), Settle: time.Minute, Retry: 30 * time.Minute,
		lists: map[string]*patches.List{}, listCache: map[string]*patches.List{}, said: map[string]saidMark{}, gone: map[string]bool{}, sums: map[string]fileSum{}}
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
	if err := r.Store.NotePatches(src.ID, cached.PatchNames(), r.Now()); err != nil {
		slog.Warn("could not record the patches seen", "repo", src.Repo, "err", err)
	}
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

// Trigger asks the scheduler for a run now. It returns false if one is already queued.
func (r *Runner) Trigger(o Options) bool {
	select {
	case r.wake <- o:
		return true
	default:
		return false
	}
}

// Soon asks for a run because the settings changed. It starts Settle after the last change, so that
// going through several TVs on the page is one run and not many. Unlike Trigger it is an ordinary
// scheduled run: the TVs keep to their rules about when an update may be installed.
func (r *Runner) Soon() {
	select {
	case r.changed <- struct{}{}:
	default: // already asked for
	}
}

// agenda is when runs start by themselves.
type agenda struct {
	scheduled time.Time // the next ordinary run
	extra     time.Time // an extra one before that; zero when none is needed
	retry     bool      // the extra run is there because something failed, not because the settings changed
}

// Loop runs once at start-up, then every Interval, when triggered, soon after a change of the
// settings, and again after a run with failures that may pass, until ctx ends. One goroutine, so two
// runs can never overlap.
func (r *Runner) Loop(ctx context.Context) {
	var opts Options
	next, wait, retrying := agenda{scheduled: time.Now()}, r.Retry, false
	pauses := 0
	for {
		r.Run(ctx, opts)
		if opts.DeviceID == "" && len(opts.Packages) == 0 { // a run for one TV or a few apps does not stand in for the ones that are due
			next.extra = time.Time{}
			if !opts.Extra {
				next.scheduled, wait, pauses = time.Now().Add(r.Cfg.Interval), r.Retry, 0
			}
		}
		if retrying {
			wait *= 2
		}
		// A site that was blocking us or a server that was away is usually back long before the next
		// scheduled run. What worked is not done again.
		if r.again && next.extra.IsZero() {
			next.extra, next.retry = time.Now().Add(wait), true
			// APKMirror lets through a few apps at a time: go on with the others once its pause is over
			if until := r.pausedUntil().Add(r.Settle); until.After(time.Now()) && until.Before(next.extra) && pauses < maxPauses {
				next.extra, next.retry = until, false
				pauses++
			}
		}
		var ok bool
		if opts, retrying, ok = r.await(ctx, &next); !ok {
			return
		}
	}
}

// maxPauses is how often, between two scheduled runs, the end of a pause starts another.
const maxPauses = 12

func (r *Runner) pausedUntil() time.Time {
	if r.Deps.PausedUntil == nil {
		return time.Time{}
	}
	return r.Deps.PausedUntil()
}

// await waits for the next run and returns what to do in it, and whether it is a retry; ok is false when ctx ended.
func (r *Runner) await(ctx context.Context, a *agenda) (o Options, retry, ok bool) {
	for {
		next, due := a.scheduled, Options{}
		if !a.extra.IsZero() && a.extra.Before(a.scheduled) {
			next, due = a.extra, Options{Extra: true}
		}
		r.mu.Lock()
		r.status.NextAt = next
		r.mu.Unlock()
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return Options{}, false, false
		case o = <-r.wake:
			timer.Stop()
			return o, false, true
		case <-r.changed:
			timer.Stop()
			a.extra, a.retry = time.Now().Add(r.Settle), false
		case <-timer.C:
			return due, due.Extra && a.retry, true
		}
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

	r.said, r.extra, r.again = map[string]saidMark{}, o.Extra, false
	var results []Result
	if !o.NoDevice && !o.DryRun {
		results = append(r.housekeeping(), r.stale()...) // before the pass, while what is wanted is still what the TVs have had a chance to take
	}
	results = append(results, r.guardedPass(ctx, o)...)

	for i := range results {
		results[i].At = r.Now()
	}
	r.mu.Lock()
	r.status.Running, r.status.FinishedAt, r.status.Results, r.status.Steps = false, r.Now(), results, nil
	r.mu.Unlock()
	if o.NoDevice || o.DryRun { // somebody is watching the output, and nothing on a TV depends on it
		r.said = map[string]saidMark{}
		return results
	}
	if text := telegramText(results); text != "" && r.Notify != nil {
		r.Notify(ctx, text)
	}
	r.markSaid()
	return results
}

// guardedPass is pass, except that a bug in it costs one run and not the server: the scheduler, the
// page and the TVs' requests all live in this process.
func (r *Runner) guardedPass(ctx context.Context, o Options) (out []Result) {
	const key = "crash"
	before := maps.Clone(r.said)
	defer func() {
		p := recover()
		if p == nil {
			r.noteRecovered(key)
			return
		}
		r.said = before // what the pass had found goes down with its results: it is news again next time
		slog.Error("a run crashed", "panic", p, "stack", string(debug.Stack()))
		err := fmt.Errorf("the run crashed: %v", p)
		out = append(out, Result{Alert: r.noteFailure(key, err, true), Message: err.Error() + ". Nothing more was done in it; the next run tries again. The log on the page has the details.",
			Short: "A run crashed; the log on the page has the details"})
	}()
	return r.pass(ctx, o)
}

// conn is one device's share of a run. A device has an agent (the TV Patcher app on it) or, for a patch-only run,
// is the empty device.
type conn struct {
	dev  store.Device
	apps []store.AppChoice // what this device should have (its sets plus its own extras)
	// choices is the patch choice that applies to each of those apps on this device, by package
	choices map[string]store.PatchChoice
	abis    []string
	sdk     int
	// agent is true for a TV that runs the TV Patcher app: the server never connects to it, it
	// only records which build the TV should have and the app pulls it.
	agent bool
	// staged holds the builds made for an agent TV during this run. They are published together
	// when its last app is finished (commit), never one at a time.
	staged map[string]store.Desired
}

// appKey is one app from one patch source with one patch choice; devices that get the same three
// share the work.
type appKey struct{ pkg, src, choice string }

func (r *Runner) pass(ctx context.Context, o Options) []Result {
	var out []Result
	r.staged = map[string]bool{}
	if err := r.signingKey(); err != nil {
		return []Result{{Alert: r.noteFailure("signing-key", err, true), Message: err.Error(),
			Short: "The signing key is missing, so updates are paused. Restore keystore/morphe.keystore from your backup; the page says more"}}
	}
	r.noteRecovered("signing-key")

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
		patchChoices := map[string]store.PatchChoice{}
		for _, c := range choices {
			patchChoices[c.Package] = store.ResolvePatches(settings, store.EffectiveApp{AppChoice: c, Via: "device"})
		}
		conns = append(conns, conn{dev: store.Device{ID: "", Name: "(no device)"}, apps: choices, choices: patchChoices, abis: abi.Normalize(o.ABIs)})
	} else {
		for _, d := range settings.Devices {
			if o.DeviceID != "" && d.ID != o.DeviceID {
				continue
			}
			var apps []store.AppChoice
			patchChoices := map[string]store.PatchChoice{}
			for _, e := range store.Effective(settings, d.ID) {
				apps = append(apps, e.AppChoice)
				patchChoices[e.Package] = store.ResolvePatches(settings, e)
			}
			if len(apps) == 0 {
				r.forgetUnwanted(d.ID, nil) // a TV with nothing selected is wanted nothing (no-op without an agent)
				continue
			}
			if !r.Store.HasAgent(d.ID) {
				// nothing connects to a TV any more: the TV runs the TV Patcher app, which pulls its apps from here
				out = append(out, Result{Device: d.Name, Message: d.Name + ": install TV Patcher on it to get these apps (open /d on this server in the TV's web browser, then open the app). Nothing is installed on a TV that has not got the app."})
				continue
			}
			info, _ := r.Store.DeviceInfo(d.ID)
			c := conn{dev: d, abis: info.ABIs, sdk: info.SDK, agent: true, apps: apps, choices: patchChoices}
			if len(c.abis) == 0 {
				out = append(out, Result{Device: d.Name, Message: d.Name + ": its app has not told the server which CPU it has yet; open TV Patcher on the TV and press Check now"})
				continue
			}
			r.forgetUnwanted(d.ID, apps)
			conns = append(conns, c)
		}
	}

	// which apps, from which patch source, on which devices
	byApp := map[appKey][]*conn{}
	for i := range conns {
		for _, c := range conns[i].apps {
			if (o.Package == "" || o.Package == c.Package) && (len(o.Packages) == 0 || slices.Contains(o.Packages, c.Package)) {
				id := c.Source
				if src, ok := r.Store.Source(id); ok {
					id = src.ID // an empty source means the first one
				}
				k := appKey{c.Package, id, conns[i].choices[c.Package].Key()}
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
		if keys[i].src != keys[j].src {
			return keys[i].src < keys[j].src
		}
		return keys[i].choice < keys[j].choice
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
	finished := func(k appKey) {
		for _, c := range byApp[k] {
			if c.agent {
				r.notePrepared(ctx, o, c, remaining, &out)
			}
		}
	}

	warned := map[string]bool{}
	for _, k := range keys {
		if ctx.Err() != nil { // shutting down: what fails from here says nothing about the apps
			break
		}
		ld := srcs[k.src]
		if ld.err != nil {
			r.again = true
			alert := r.noteFailure("source:"+k.src, ld.err, false)
			for i, c := range byApp[k] {
				out = append(out, Result{Device: c.dev.Name, Package: k.pkg, Name: patches.PrettyName(k.pkg), OK: false, Alert: alert && i == 0, Retrying: r.unreported("source:" + k.src), Short: "Patch source " + ld.src.Repo + " unavailable",
					Message: fmt.Sprintf("%s: patch source %s unavailable: %v", patches.PrettyName(k.pkg), ld.src.Repo, ld.err)})
			}
			finished(k)
			continue
		}
		if ld.warn != "" {
			// running on the cached bundle: say so (once the failure repeats), then carry on
			r.again = true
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
	if len(out) == 0 {
		out = append(out, Result{OK: true, Message: "nothing to do: no device has any apps selected"})
	}
	return out
}

type patched struct {
	path, installedPkg string
	choice             string // key of the patch choice the build is for
	err                error
}

func (r *Runner) app(ctx context.Context, o Options, ld *loaded, pkg string, cs []*conn) []Result {
	rel, src := ld.rel, ld.src
	var out []Result
	name := pkg
	listed, ok := ld.list.App(pkg)
	if ok {
		name = listed.Name
	}
	res := func(c *conn, ok bool, msg string) Result {
		return Result{Device: c.dev.Name, Package: pkg, Name: name, OK: ok, Message: msg}
	}
	droppedKey := "dropped:" + src.ID + ":" + pkg
	if listed.Target == "" {
		if !ok {
			name = patches.PrettyName(pkg)
		}
		msg := fmt.Sprintf("%s: not supported by %s %s", name, src.Repo, rel.Tag)
		// the app stays as it is on the TVs and gets no more updates, which nobody would notice by themselves
		alert := r.noteFailure(droppedKey, errors.New(msg), false)
		for i, c := range cs {
			x := res(c, false, msg)
			x.Alert, x.Retrying = alert && i == 0, r.unreported(droppedKey)
			x.Short = fmt.Sprintf("%s: no longer supported by %s, so it gets no updates", name, src.Repo)
			out = append(out, x)
		}
		return out
	}
	r.noteRecovered(droppedKey)

	// The choice as it applies to this bundle. Every conn here has the same one.
	ov := r.Store.Override(pkg)
	chosen := cs[0].choices[pkg]
	ov.Enable, ov.Disable = ld.list.Applicable(pkg, chosen.Enable, chosen.Disable)
	choice := store.PatchChoice{Enable: ov.Enable, Disable: ov.Disable}.Key()

	// who needs it
	var need []*conn
	for _, c := range cs {
		in, has := r.Store.Install(c.dev.ID, pkg)
		newest := listed.TargetFor(c.abis)
		if c.agent && !o.Force {
			// The TV pulls: the build is wanted once the server has recorded it, and it is there once the
			// app has reported it. Either way there is nothing to build.
			// The exception is a file that a TV still has to take and that is no longer what it was promised.
			if w, ok := r.Store.DesiredFor(c.dev.ID, pkg); ok && w.APKVersion == newest && w.PatchesVersion == rel.Tag && w.PatchSource == src.ID && w.Choice == choice &&
				((has && in.ContentID == w.ContentID && !r.asked(w.SHA256)) || r.intact(w)) {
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
		need = append(need, c)
	}
	if len(need) == 0 {
		return out
	}

	// Devices with the same CPU list share one fetch and one patched file; a device with a
	// different list (a 64-bit box next to a 32-bit one) gets its own build.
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
	built := map[string]string{} // build key -> the file this run patched for it
	for _, key := range keys {
		gc := groups[key]
		out = append(out, r.appGroup(ctx, o, ld, pkg, name, listed.TargetFor(gc[0].abis), ov, gc, key, built)...)
	}
	r.prune(pkg)
	return out
}

// appGroup fetches, patches and installs one app for devices that share a CPU list.
func (r *Runner) appGroup(ctx context.Context, o Options, ld *loaded, pkg, name, newest string,
	ov store.Override, gc []*conn, key string, built map[string]string) []Result {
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
	fetchKey := store.FetchKey(pkg, key)
	r.step(gc, "Downloading "+name)
	listed, _ := ld.list.App(pkg)
	fetched, err := r.Deps.Fetch(ctx, sources.App{Package: pkg, Name: name, Version: newest, Codes: listed.Codes(newest), Sources: ov.Sources,
		SignerPin: strings.ToLower(ov.SignerSHA256), SlugOverride: ov.APKMirror, ABIs: abis, AllowPhone: src.AllowPhone}, sdk)
	if err != nil {
		if ctx.Err() != nil {
			return out // shutting down, not a failed download
		}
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
		fatal := fe != nil && fe.Fatal
		// being turned away does not change what was found out before
		playStore := fe != nil && (fe.PlayStore || (fe.Blocked && r.Store.App(fetchKey).PlayStoreOnly == newest))
		if playStore {
			_ = r.Store.UpdateApp(fetchKey, func(a *store.AppState) { a.PlayStoreOnly = newest })
		}
		r.again = r.again || (!fatal && !playStore)
		switch {
		case playStore:
			err = sources.ErrPlayStore
		case fe != nil && fe.Blocked:
			err = errors.New(sources.TurnedAway)
		case fe != nil && fe.Missing:
			err = sources.ErrMissing
		}
		alert := r.noteFailure(fetchKey, err, fatal)
		n := r.Store.App(fetchKey).FetchFailures
		often := ""
		if n > 1 {
			often = fmt.Sprintf(" (%d runs in a row)", n)
		}
		msg := fmt.Sprintf("%s: cannot get %s%s: %v. The server tries again by itself; you can also add the file here", name, newest, often, err)
		if fatal { // it stays wrong
			msg = fmt.Sprintf("%s: a file for %s was refused: %v. Nothing was installed. You can add another file here", name, newest, err)
		}
		if fe != nil && fe.Blocked {
			msg = fmt.Sprintf("%s: %s, so there is no %s yet. It tries again by itself; you can also add the file here", name, sources.TurnedAway, newest)
		}
		if playStore {
			msg = fmt.Sprintf("%s %s: %v. If you have this version as a file, add it here once; the rest happens by itself", name, newest, err)
		}
		get := r.getURL(pkg, newest, ov.APKMirror)
		if playStore { // APKMirror's page would only send a person on to here
			get = "https://play.google.com/store/apps/details?id=" + url.QueryEscape(pkg)
		}
		for i, c := range gc {
			x := res(c, false, msg)
			x.Retrying = r.unreported(fetchKey)
			x.Alert = alert && i == 0 // one message per app and CPU group, not per device
			x.Short = fmt.Sprintf("%s: cannot download %s. Add the file on the page, under Last run", name, newest)
			if fe != nil && fe.Fatal {
				x.Short = fmt.Sprintf("%s: a file for %s was refused (wrong signature or not the right app). Nothing was installed; the page has the details", name, newest)
			}
			x.Get = get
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
	r.noteRecovered(fetchKey)

	// Patch once for this input file, unless this very build was made before and its result is
	// still on disk: earlier, or a moment ago for TVs with another CPU list that get the same
	// file. id identifies what came out, so the devices below can tell whether they already have it.
	choice := store.PatchChoice{Enable: ov.Enable, Disable: ov.Disable}.Key()
	out2 := r.outputPath(pkg, newest, rel.Tag, key, src.ID, choice)
	bk := r.buildKey(pkg, newest, src.ID, mpp, fetched.Path, ov)
	var patchErr error
	id := ""
	switch {
	case !o.Force:
		id = r.reuse(pkg, newest, rel.Tag, bk, out2)
	case built[bk] != "": // forced, but this run has already rebuilt it
		id = r.reuseFrom(out2, r.Store.PatchedID(pkg, bk), built[bk])
	}
	if id != "" {
		slog.Info("reusing the patched apk already built from these inputs", "package", pkg,
			"version", newest, "file", filepath.Base(out2))
	} else {
		r.step(gc, "Patching "+name)
		build := func(ov store.Override, bk string) error {
			err := r.Deps.Patch(ctx, morphe.Options{Jar: r.Cfg.MorpheJar, MPP: mpp, Input: fetched.Path, Out: out2,
				Keystore:    r.Cfg.Keystore(),
				OptionsFile: ov.OptionsFile, Enable: ov.Enable, Disable: ov.Disable})
			if err != nil {
				return err
			}
			_ = r.signingKey() // the first build makes the key: remember it from now on
			if id = contentID(pkg, out2); id != "" {
				_ = r.Store.SetPatchedID(pkg, bk, id)
				built[bk] = out2
			}
			return nil
		}
		patchErr = build(ov, bk)
		// An optional patch that was switched on does not apply to this build. Going on without it
		// keeps the app updating; the saved choice is not touched, so the next release tries it again.
		// Morphe stops at the first patch that fails, so there may be another one behind it.
		var dropped []string
		for without := ov; patchErr != nil && ctx.Err() == nil; {
			var failed []string
			if without, failed = withoutFailedOptional(without, patchErr); len(failed) == 0 {
				break
			}
			dropped = append(dropped, failed...)
			slog.Warn("an optional patch failed, building without it", "package", pkg, "version", newest, "patches", failed)
			r.step(gc, "Patching "+name+" without "+strings.Join(dropped, ", "))
			patchErr = build(without, r.buildKey(pkg, newest, src.ID, mpp, fetched.Path, without))
		}
		if patchErr == nil && len(dropped) > 0 {
			note := fmt.Sprintf("%s: %s failed on %s, built without it", name, strings.Join(dropped, ", "), newest)
			out = append(out, Result{Device: gc[0].dev.Name, Package: pkg, Name: name, Short: note,
				Alert:   r.noteOnce("patchdrop:" + pkg + ":" + newest + ":" + rel.Tag + ":" + strings.Join(dropped, ",")),
				Message: note + ". It is still switched on and is tried again with the next patches release or app version."})
		}
	}
	failKey := "patch:" + src.ID + ":" + pkg + ":" + key + ":" + choice
	alertPatch := false
	if patchErr == nil {
		r.noteRecovered(failKey)
	} else if ctx.Err() == nil {
		// A patch that does not apply fails the same way every time, so that is said at once. Anything
		// else (Java ran out of memory, the disk was full) gets the usual few tries.
		_, certain := errors.AsType[*morphe.PatchError](patchErr)
		r.again = r.again || !certain
		alertPatch = r.noteFailure(failKey, patchErr, certain)
	}
	p := &patched{path: out2, err: patchErr, installedPkg: pkg, choice: choice}
	if patchErr == nil {
		// A clone patch legitimately renames the package, but the name comes from the patched
		// APK's own manifest and ends up in file paths, so take it only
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

	for i, c := range gc {
		if p.err != nil {
			x := res(c, false, fmt.Sprintf("%s: patching %s failed: %v", name, newest, p.err))
			x.Short = fmt.Sprintf("%s: patching %s failed", name, newest)
			x.Alert, x.Retrying = alertPatch && i == 0, r.unreported(failKey)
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
		cur := store.Install{}
		if in, ok := r.Store.Install(c.dev.ID, pkg); ok {
			cur = in
		}
		if c.agent {
			out = append(out, r.deliver(c, o, pkg, name, newest, rel.Tag, src.ID, fetched.Detail, id, ov, p, cur))
			continue
		}
		out = append(out, res(c, false, name+" on "+c.dev.Name+": no TV app on this device"))
	}
	return out
}

// withoutFailedOptional is ov without the patches that failed, if err says that patches failed and
// every one of them is an optional patch that ov switches on. dropped is empty otherwise.
func withoutFailedOptional(ov store.Override, err error) (out store.Override, dropped []string) {
	pe, ok := errors.AsType[*morphe.PatchError](err)
	if !ok || len(pe.Failed) == 0 {
		return ov, nil
	}
	for _, n := range pe.Failed {
		if !slices.Contains(ov.Enable, n) {
			return ov, nil
		}
	}
	out = ov
	out.Enable = slices.DeleteFunc(slices.Clone(ov.Enable), func(n string) bool { return slices.Contains(pe.Failed, n) })
	return out, pe.Failed
}

// stale reports each app a TV was told to take longer ago than AgentStaleAfter and still has not:
// the catch-all for whatever no single error explains. Once per app and TV, until it has caught up.
func (r *Runner) stale() []Result {
	if r.Cfg.AgentStaleAfter <= 0 {
		return nil
	}
	var out []Result
	for _, d := range r.Store.Settings().Devices {
		agent, ok := r.Store.Agent(d.ID)
		if !ok || agent.SilentAlerted {
			continue // a TV that is not checking in has its own message
		}
		now := r.Now()
		if last, ok := agent.LastContact(); ok && now.Sub(last) >= agent.AwayAfter() {
			continue // while the TV is away, the offline policy owns notifications
		}
		reset := agent.ReconnectedAt != ""
		for pkg, w := range r.Store.Desired(d.ID) {
			k := staleKey(d.ID, pkg)
			if in, ok := r.Store.Install(d.ID, pkg); ok && in.ContentID == w.ContentID {
				r.noteRecovered(k)
				continue
			}
			now := r.Now()
			alert := false
			_ = r.Store.UpdateApp(k, func(a *store.AppState) {
				if reset {
					// A reconnect starts a new waiting period; do not alert for the old one immediately.
					a.FetchFailures, a.LastFetchError, a.LastFetchAlert = 0, "", 0
					a.FirstFailure = now.Unix()
					return
				}
				if a.FirstFailure == 0 {
					a.FirstFailure = now.Unix()
				}
				alert = a.LastFetchAlert == 0 && now.Sub(time.Unix(a.FirstFailure, 0)) >= r.Cfg.AgentStaleAfter
			})
			if t, ok := agent.Troubles[pkg]; ok && len(t.Alerted) > 0 {
				continue // the TV said why, and that was passed on already
			}
			if alert {
				r.said[k] = saidMark{}
				// and if the TV has a reason of its own, this message covers it
				_ = r.Store.UpdateAgent(d.ID, func(a *store.Agent) {
					if t, ok := a.Troubles[pkg]; ok {
						t.Alerted = append(t.Alerted, t.Kind)
						a.Troubles[pkg] = t
					}
				})
				name := w.Name
				if name == "" {
					name = patches.PrettyName(pkg)
				}
				days := int(r.Cfg.AgentStaleAfter / day)
				msg := fmt.Sprintf("%s on %s: an update has been waiting for over %d day%s and the TV has not installed it", name, d.Name, days, plural(days))
				out = append(out, Result{Device: d.Name, Package: pkg, Name: name, Alert: true, Short: msg, Message: msg + ". Its card on the page shows what the TV last said."})
			}
		}
		if reset {
			_ = r.Store.UpdateAgent(d.ID, func(a *store.Agent) { a.ReconnectedAt = "" })
		}
	}
	return out
}

func staleKey(deviceID, pkg string) string { return "stale:" + deviceID + "/" + pkg }

// noteNoBuild records that a version has no build for a CPU list and reports whether this is
// the first time (so the message goes out once, not every cycle).
func (r *Runner) noteNoBuild(pkg, version, key string) bool {
	return r.noteOnce("nobuild:" + pkg + ":" + version + ":" + key)
}

// noteOnce reports whether this is the first time k has come up.
func (r *Runner) noteOnce(k string) bool {
	_, saying := r.said[k]
	if saying || r.Store.App(k).LastFetchAlert != 0 {
		return false
	}
	r.said[k] = saidMark{}
	return true
}

// noteFailure counts a failed cycle for key and reports whether to alert: only after
// FailuresBeforeAlert in a row (a wrong or tampered file alerts at once), and then only once: not again
// until it has cleared (noteRecovered) and gone wrong again. The one exception is a problem that was
// reported as an ordinary failure and turns out to be a fatal one: that is different news.
func (r *Runner) noteFailure(key string, err error, fatal bool) bool {
	alert := false
	mark, saying := r.said[key]
	_ = r.Store.UpdateApp(key, func(a *store.AppState) {
		if !r.extra || a.FetchFailures == 0 {
			a.FetchFailures++
		}
		a.LastFetchError = clip(err.Error(), 500)
		if fatal {
			alert = !a.FatalAlerted && !mark.fatal
		} else {
			alert = a.LastFetchAlert == 0 && !saying && (a.FetchFailures >= r.Cfg.FailuresBeforeAlert || errors.Is(err, sources.ErrPlayStore))
		}
	})
	if alert {
		r.said[key] = saidMark{fatal: fatal}
	}
	return alert
}

// unreported says whether the failure under key has not been, and is not about to be, reported.
func (r *Runner) unreported(key string) bool {
	_, saying := r.said[key]
	return !saying && r.Store.App(key).LastFetchAlert == 0
}

// markSaid records that the problems this run found have been reported.
func (r *Runner) markSaid() {
	now := r.Now().Unix()
	for k, m := range r.said {
		_ = r.Store.UpdateApp(k, func(a *store.AppState) {
			a.LastFetchAlert, a.FatalAlerted = now, a.FatalAlerted || m.fatal
		})
	}
	r.said = map[string]saidMark{}
}

// noteRecovered clears the failure counters. That is not news: a problem that is over is not reported.
func (r *Runner) noteRecovered(key string) {
	delete(r.said, key)
	if st := r.Store.App(key); st.FetchFailures != 0 || st.LastFetchAlert != 0 || st.FirstFailure != 0 {
		_ = r.Store.UpdateApp(key, func(a *store.AppState) {
			a.FetchFailures, a.LastFetchError, a.LastFetchAlert, a.FirstFailure, a.FatalAlerted = 0, "", 0, 0, false
		})
	}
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
			for _, v := range a.Targets() {
				wanted[v] = true
			}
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
	keep := make([]string, 0, len(wanted)) // including another CPU's build of it, not published yet
	for v := range wanted {
		keep = append(keep, pkg+"-"+safe(v)+"-")
	}
	wantedByATV := r.Store.DesiredFiles() // a TV that has not downloaded its build yet still needs it
	for _, pat := range []string{pkg + "-*.apk", pkg + "-*.result.json"} {
		old, _ := filepath.Glob(filepath.Join(r.Cfg.Output(), pat))
		for _, f := range old {
			kept := slices.ContainsFunc(keep, func(k string) bool { return strings.HasPrefix(filepath.Base(f), k) })
			if !kept && !wantedByATV[f] {
				_ = os.Remove(f)
			}
		}
	}
}

// prune keeps the newest few patched files and bundles. Each kind is counted on its own: with
// both in one budget an app built for several CPU lists lost one of its APKs to the result files
// of another, and with it the chance to reuse that build.
func (r *Runner) prune(pkg string) {
	protected := r.Store.DesiredFiles()
	maps.Copy(protected, r.staged) // built this run for a TV whose set is not published yet
	keepNewest(r.Cfg.Output(), []string{pkg + "-*.apk"}, 4, protected)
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
	if r.Store.ReadOnly() {
		return // the server's business
	}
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
