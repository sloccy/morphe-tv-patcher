package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/adb"
	"github.com/sloccy/morphe-tv-patcher/internal/apk/apktest"
	"github.com/sloccy/morphe-tv-patcher/internal/config"
	"github.com/sloccy/morphe-tv-patcher/internal/morphe"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/sources"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
	"github.com/sloccy/morphe-tv-patcher/internal/verify"
)

type fakeADB struct {
	mu           sync.Mutex
	down         map[string]bool     // host -> unreachable
	unpaired     map[string]bool     // host -> answers, but no longer trusts this server
	abis         map[string][]string // host -> abis
	installed    map[string]string   // "serial/pkg" -> version
	deviceAPK    string              // path to a copy of the helper APK the device holds
	installMsg   map[string]string   // pkg -> failure output (first attempt)
	installs     []string            // "serial pkg"
	uninstalled  []string
	pairErr      error
	paired       []string
	shells       []string        // commands run through Shell
	grantErr     string          // output of "pm grant" when it fails
	helperVer    string          // version a successful helper install leaves on the device
	connects     int             // adb connect calls (each one makes the real TV show a notice)
	playing      map[string]bool // host -> something is playing
	playingErr   error
	props        map[string]string       // getprop/setprop
	settings     map[string]string       // "settings get/put global"; a real TV starts with no key expiry
	refuses      map[string]bool         // global settings this TV will not keep
	openPorts    map[string]map[int]bool // host -> extra ports that answer (a listening fixed port)
	noSetprop    bool                    // the adb shell may not write properties (Android 14 on some TVs)
	disconnects  []string                // "host:port" the adb server was told to forget
	devicePort   int                     // what the adb server says it is already talking to
	live         map[string]int          // host -> port of a connection the adb server already holds
	pairingPort  int                     // what the TV advertises while its pairing dialog is open
	tcpip        []string                // "serial port"
	jobsDump     string                  // what "dumpsys jobscheduler" says
	helperLog    string                  // what "logcat -s BootAdb" says
	failFirst    int                     // the first N Connect calls fail as unreachable (a hiccup)
	notPairedN   int                     // the first N Connect calls fail as not paired
	resets       int                     // adb server restarts
	connectPorts []int                   // ports ConnectPort was asked for
	refusePort   map[int]bool            // ports ConnectPort will not connect to
	wirelessOff  map[string]bool         // host -> Wireless debugging is off: only a port in openPorts answers
}

func (f *fakeADB) ResetServer(ctx context.Context) error { f.resets++; return nil }

func (f *fakeADB) Playing(ctx context.Context, s string) (bool, error) {
	host, _, _ := strings.Cut(s, ":")
	return f.playing[host], f.playingErr
}

func newADB() *fakeADB {
	return &fakeADB{playing: map[string]bool{}, down: map[string]bool{}, unpaired: map[string]bool{}, abis: map[string][]string{},
		installed: map[string]string{}, installMsg: map[string]string{}, refuses: map[string]bool{},
		// Wireless debugging is on (we reached the TV), but the key expiry is Android's unset
		// default, which is exactly the state that unpaired a real TV.
		settings: map[string]string{"adb_wifi_enabled": "1"}}
}

func (f *fakeADB) Reachable(ctx context.Context, host string, known ...int) (int, bool) {
	return 40000, !f.down[host]
}

// Probe answers like a TV whose only open port is the random wireless-debugging one (40000),
// unless the test opened another with openPorts.
func (f *fakeADB) Probe(ctx context.Context, host string, known ...int) (int, bool) {
	if f.down[host] {
		return 0, false
	}
	for _, p := range known {
		if f.openPorts[host][p] {
			return p, true
		}
	}
	return 40000, !f.wirelessOff[host]
}
func (f *fakeADB) ConnectPort(ctx context.Context, host string, port int) error {
	f.connects++
	f.connectPorts = append(f.connectPorts, port)
	if f.down[host] || f.unpaired[host] || (port == 40000 && f.wirelessOff[host]) || f.refusePort[port] {
		return adb.ErrUnreachable
	}
	return nil
}
func (f *fakeADB) ConnectWithFallback(ctx context.Context, host string, fallback int, known ...int) (int, error) {
	p, err := f.Connect(ctx, host, known...)
	if err != nil && errors.Is(err, adb.ErrUnreachable) && fallback > 0 && f.openPorts[host][fallback] {
		return fallback, nil
	}
	return p, err
}
func (f *fakeADB) Connect(ctx context.Context, host string, known ...int) (int, error) {
	f.connects++
	if f.failFirst > 0 {
		f.failFirst--
		return 0, adb.ErrUnreachable
	}
	if f.notPairedN > 0 {
		f.notPairedN--
		return 0, adb.ErrNotPaired
	}
	if f.down[host] {
		return 0, adb.ErrUnreachable
	}
	if f.unpaired[host] {
		return 0, adb.ErrNotPaired
	}
	for _, p := range known { // the real adb returns the port it actually reached
		if p > 0 && ((p == 40000 && !f.wirelessOff[host]) || f.openPorts[host][p]) {
			return p, nil
		}
	}
	if f.wirelessOff[host] {
		return 0, adb.ErrUnreachable
	}
	return 40000, nil
}
func (f *fakeADB) PairingPort(ctx context.Context, host string) int         { return f.pairingPort }
func (f *fakeADB) ConnectedPort(ctx context.Context, host string) int       { return f.devicePort }
func (f *fakeADB) LivePort(ctx context.Context, host string, avoid int) int { return f.live[host] }
func (f *fakeADB) Disconnect(ctx context.Context, host string, port int) error {
	f.disconnects = append(f.disconnects, fmt.Sprintf("%s:%d", host, port))
	return nil
}
func (f *fakeADB) TCPIP(ctx context.Context, serial string, port int) error {
	f.tcpip = append(f.tcpip, fmt.Sprintf("%s %d", serial, port))
	host, _, _ := strings.Cut(serial, ":")
	if f.openPorts == nil {
		f.openPorts = map[string]map[int]bool{}
	}
	if f.openPorts[host] == nil {
		f.openPorts[host] = map[int]bool{}
	}
	f.openPorts[host][port] = true // adbd now listens there
	return nil
}
func (f *fakeADB) ABIs(ctx context.Context, s string) ([]string, error) {
	host, _, _ := strings.Cut(s, ":")
	if a, ok := f.abis[host]; ok {
		return a, nil
	}
	return []string{"armeabi-v7a"}, nil
}
func (f *fakeADB) SDK(context.Context, string) (int, error) { return 31, nil }
func (f *fakeADB) InstalledVersion(ctx context.Context, s, pkg string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.installed[s+"/"+pkg], nil
}
func (f *fakeADB) Install(ctx context.Context, s, apk string) (ok bool, output string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	base := filepath.Base(apk)
	for pkg, msg := range f.installMsg {
		if strings.HasPrefix(base, pkg) && msg != "" {
			f.installMsg[pkg] = "" // fail once
			return false, msg
		}
	}
	// Android refuses to update an app over one signed with a different certificate, which is
	// what an app squatting the package name would be. Model that: a different file already on
	// the device means the update is refused and the caller has to remove the app first.
	if base == "bootadb.apk" && f.installed[s+"/com.sloccy.bootadb"] != "" &&
		f.deviceAPK != "" && f.deviceAPK != apk {
		return false, "Failure [INSTALL_FAILED_UPDATE_INCOMPATIBLE: Existing package signatures do not match]"
	}
	f.installs = append(f.installs, s+" "+base)
	if base == "bootadb.apk" {
		f.installed[s+"/com.sloccy.bootadb"] = f.helperVer
		f.deviceAPK = apk // the TV now holds this very file
	}
	return true, "Success"
}

// Pull hands back a copy of whatever APK the fake says is installed at that path, so the content
// comparison in helperIsOurs has something real to read.
func (f *fakeADB) Pull(ctx context.Context, serial, devicePath, localPath string) error {
	f.mu.Lock()
	src := f.deviceAPK
	f.mu.Unlock()
	if src == "" {
		return errors.New("no such file")
	}
	b, err := os.ReadFile(src) //nolint:gosec,G703 // a path this test set itself
	if err != nil {
		return err
	}
	return os.WriteFile(localPath, b, 0o600) //nolint:gosec,G703 // a temp path the runner made
}

func (f *fakeADB) Uninstall(ctx context.Context, s, pkg string) error {
	f.uninstalled = append(f.uninstalled, s+" "+pkg)
	delete(f.installed, s+"/"+pkg)
	return nil
}
func (f *fakeADB) Shell(ctx context.Context, serial, cmd string) (string, error) {
	f.shells = append(f.shells, cmd)
	switch {
	case strings.HasPrefix(cmd, "pm grant"):
		if f.grantErr != "" {
			return f.grantErr, nil
		}
		return "", nil
	case strings.HasPrefix(cmd, "settings get global "):
		key := strings.TrimPrefix(cmd, "settings get global ")
		if v, ok := f.settings[key]; ok {
			return v + "\n", nil
		}
		return "null\n", nil // what a TV prints for a setting nobody ever wrote
	case strings.HasPrefix(cmd, "settings put global "):
		parts := strings.Fields(strings.TrimPrefix(cmd, "settings put global "))
		if len(parts) == 2 && !f.refuses[parts[0]] {
			f.settings[parts[0]] = parts[1]
		}
		return "", nil
	case cmd == "dumpsys jobscheduler":
		return f.jobsDump, nil
	case strings.HasPrefix(cmd, "logcat "):
		return f.helperLog, nil
	case strings.HasPrefix(cmd, "getprop "):
		return f.props[strings.TrimPrefix(cmd, "getprop ")] + "\n", nil
	case strings.HasPrefix(cmd, "setprop ") && f.noSetprop:
		return "Failed to set property\n", errors.New("exit status 1")
	case strings.HasPrefix(cmd, "setprop "):
		parts := strings.Fields(strings.TrimPrefix(cmd, "setprop "))
		if f.props == nil {
			f.props = map[string]string{}
		}
		f.props[parts[0]] = parts[1]
		return "", nil
	case cmd == "pm path com.sloccy.bootadb":
		if f.installed[serial+"/com.sloccy.bootadb"] == "" {
			return "", nil
		}
		return "package:" + helperDevicePath + "\n", nil
	}
	return "", nil
}

const helperDevicePath = "/data/app/~~abc==/com.sloccy.bootadb-1/base.apk"

func (f *fakeADB) Pair(ctx context.Context, host string, port int, code string) error {
	f.paired = append(f.paired, fmt.Sprintf("%s:%d %s", host, port, code))
	return f.pairErr
}

type rig struct {
	r        *Runner
	st       *store.Store
	adb      *fakeADB
	fetches  int
	fetchABI [][]string
	patches  int
	fetchErr error
	// fetchErrFor makes the download of one package fail while the others work
	fetchErrFor map[string]error
	pkgName     func(path string) string
	// patch sources: the release each reports (default "v1.42.2"), failures, and extra lists
	tags        map[string]string
	sourceErr   map[string]error
	sourceLists map[string]*patches.List
	cached      map[string]*patches.Release // last good bundle per source (what Deps.Cached returns)
	appsCalls   []string
	notes       []string
	now         time.Time
	cacheFetch  bool
	stripLibs   [][]string // StripLibs of every patch call
	// apkBody makes the bytes the fake patcher writes. Left nil it writes "apk", which has no
	// identity at all, so a test written before builds had one behaves exactly as it did.
	apkBody func(o morphe.Options) []byte
	cert    []byte
	dex     string // what the fake patcher puts in classes.dex: change it to change the build
}

// realAPKs makes the fake patcher write a genuine signed APK, so the runner can tell what it
// built. rg.dex decides what is in it.
func (rg *rig) realAPKs() {
	rg.cert, _ = apktest.Cert("rig")
	rg.dex = "dex one"
	rg.apkBody = func(o morphe.Options) []byte {
		return apktest.SignedAPK(map[string][]byte{
			"AndroidManifest.xml": []byte("manifest"),
			"classes.dex":         []byte(rg.dex),
		}, rg.cert)
	}
}

const (
	tag    = "v1.42.2"
	defSrc = "o-default" // the repository seeded on the first run
)

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Config{DataDir: dir, MorpheJar: "m.jar", BytecodeMode: "STRIP_SAFE", Interval: time.Hour, FailuresBeforeAlert: 3, DirectOK: true}
	_ = cfg.Ensure()
	st, err := store.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SeedSources([]string{"o/default"}, false)
	rg := &rig{st: st, adb: newADB(), now: time.Unix(1_700_000_000, 0),
		tags: map[string]string{}, sourceErr: map[string]error{}, sourceLists: map[string]*patches.List{}, cached: map[string]*patches.Release{}}
	data, _ := os.ReadFile("../patches/testdata/patches-list.json")
	list, err := patches.ParseList(data)
	if err != nil {
		t.Fatal(err)
	}
	deps := Deps{
		Latest:   func(ctx context.Context, src store.Source) (*patches.Release, error) { return rg.latest(src) },
		Download: func(ctx context.Context, src store.Source, rel *patches.Release) (string, error) { return "p.mpp", nil },
		Apps: func(ctx context.Context, src store.Source, rel *patches.Release, mpp string) (*patches.List, error) {
			rg.appsCalls = append(rg.appsCalls, src.ID)
			if l, ok := rg.sourceLists[src.ID]; ok {
				return l, nil
			}
			return list, nil
		},
		Fetch: func(ctx context.Context, a sources.App, sdk int) (*sources.Fetched, error) {
			rg.fetches++
			rg.fetchABI = append(rg.fetchABI, a.ABIs)
			if rg.fetchErr != nil {
				return nil, rg.fetchErr
			}
			if err := rg.fetchErrFor[a.Package]; err != nil {
				return nil, err
			}
			path := "in.apkm"
			if rg.cacheFetch { // a download that lands in the cache folder, as the real one does
				path = filepath.Join(cfg.Cache(), a.Package+"-"+a.Version+".apkm")
				_ = os.WriteFile(path, []byte("x"), 0o600)
			}
			return &sources.Fetched{Verified: &verify.Verified{Path: path, Package: a.Package, Version: a.Version}, Detail: "apkmirror (chrome)"}, nil
		},
		Patch: func(ctx context.Context, o morphe.Options) error {
			rg.patches++
			rg.stripLibs = append(rg.stripLibs, o.StripLibs)
			body := []byte("apk")
			if rg.apkBody != nil {
				body = rg.apkBody(o)
			}
			return os.WriteFile(o.Out, body, 0o600)
		},
		Cached: func(src store.Source) (*patches.Release, string, bool) {
			if rel := rg.cached[src.ID]; rel != nil {
				return rel, "cached.mpp", true
			}
			return nil, "", false
		},
		PackageOf: func(path string) (string, error) {
			if rg.pkgName != nil {
				return rg.pkgName(path), nil
			}
			return "", errors.New("unknown")
		},
	}
	rg.r = New(cfg, st, rg.adb, deps, func(ctx context.Context, text string) { rg.notes = append(rg.notes, text) })
	rg.r.Now = func() time.Time { return rg.now }
	return rg
}

func (rg *rig) latest(src store.Source) (*patches.Release, error) {
	if err := rg.sourceErr[src.ID]; err != nil {
		return nil, err
	}
	t := tag
	if v, ok := rg.tags[src.ID]; ok {
		t = v
	}
	return &patches.Release{Tag: t, Name: "patches.mpp"}, nil
}

func (rg *rig) device(t *testing.T, name, host string, apps ...string) store.Device {
	t.Helper()
	d, err := rg.st.AddDevice(name, host)
	if err != nil {
		t.Fatal(err)
	}
	choices := make([]store.AppChoice, 0, len(apps))
	for _, a := range apps {
		choices = append(choices, store.AppChoice{Package: a, Source: defSrc})
	}
	_ = rg.st.SetApps(d.ID, choices)
	return d
}

const (
	prime   = "com.amazon.amazonvideo.livingroom"
	netflix = "com.netflix.ninja"
)

func TestOneDeviceOfflineDoesNotBlockTheOther(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "Living room", "10.0.0.6", prime)
	rg.device(t, "Bedroom", "10.0.0.7", prime)
	rg.adb.down["10.0.0.7"] = true
	res := rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 1 || !strings.HasPrefix(rg.adb.installs[0], "10.0.0.6:40000 ") {
		t.Errorf("installs %v", rg.adb.installs)
	}
	var offline, ok bool
	for _, x := range res {
		offline = offline || (!x.OK && strings.Contains(x.Message, "Bedroom") && strings.Contains(x.Message, "not reachable"))
		ok = ok || (x.OK && x.Changed && x.Device == "Living room")
	}
	if !offline || !ok {
		t.Errorf("%+v", res)
	}
	if in, _ := rg.st.Install("living-room", prime); in.APKVersion != "6.23.23+v15.5.0.70-armv7a" || in.PatchesVersion != tag {
		t.Errorf("install record %+v", in)
	}
	if rg.st.Port("living-room") != 40000 {
		t.Error("working port should be remembered")
	}
}

func TestFetchAndPatchOncePerAppAndCPUGroup(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "A", "10.0.0.1", prime)
	rg.device(t, "B", "10.0.0.2", prime)
	rg.device(t, "C", "10.0.0.3", prime)
	rg.adb.abis["10.0.0.3"] = []string{"arm64-v8a", "armeabi-v7a"} // a different ABI set
	rg.r.Run(context.Background(), Options{})
	if rg.fetches != 2 {
		t.Errorf("fetched %d times, want once per CPU group (2)", rg.fetches)
	}
	if rg.patches != 2 {
		t.Errorf("patched %d times, want once per CPU group (2)", rg.patches)
	}
	if len(rg.adb.installs) != 3 {
		t.Errorf("installs %v", rg.adb.installs)
	}
}

func TestUpToDateSkipsAndForceReinstalls(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Run(context.Background(), Options{})
	rg.adb.installed[d.Host+":40000/"+prime] = "6.23.23+v15.5.0.70-armv7a"
	rg.fetches, rg.patches, rg.adb.installs = 0, 0, nil
	res := rg.r.Run(context.Background(), Options{})
	if rg.fetches != 0 || rg.patches != 0 || len(rg.adb.installs) != 0 || !strings.Contains(res[0].Message, "up to date") {
		t.Errorf("%d %d %v %+v", rg.fetches, rg.patches, rg.adb.installs, res)
	}
	rg.r.Run(context.Background(), Options{Force: true})
	if rg.fetches != 1 || len(rg.adb.installs) != 1 {
		t.Errorf("force: %d fetches %v", rg.fetches, rg.adb.installs)
	}
	// the app vanished from the TV: install again even though state says done
	rg.adb.installed[d.Host+":40000/"+prime] = ""
	rg.adb.installs = nil
	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 0 {
		t.Error("a scheduled run goes by its records and does not connect just to look")
	}
	rg.r.Run(context.Background(), Options{Manual: true})
	if len(rg.adb.installs) != 1 {
		t.Error("Run now checks the TV, and an app that is no longer on it must be reinstalled")
	}
	// a newer patches release triggers a reinstall
	rg.adb.installed[d.Host+":40000/"+prime] = "x"
	rg.tags[defSrc] = "v9"
	rg.adb.installs = nil
	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 1 {
		t.Error("new patches release should reinstall")
	}
}

func TestCloneInstalledPackageIsTrackedFromTheManifest(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.6", netflix)
	rg.pkgName = func(string) string { return "com.netflix.ninja.clone" }
	rg.r.Run(context.Background(), Options{})
	in, _ := rg.st.Install(d.ID, netflix)
	if in.InstalledPackage != "com.netflix.ninja.clone" {
		t.Fatalf("%+v", in)
	}
	rg.adb.installed[d.Host+":40000/com.netflix.ninja.clone"] = "13.0.1 build 25028"
	rg.adb.installs = nil
	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 0 {
		t.Error("the clone is installed; the stock app's version must not matter")
	}
}

func TestAnImplausiblePackageNameFromTheManifestIsIgnored(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.6", netflix)
	// the name reaches adb command lines and file paths, so a patch that renames the output to
	// something shell-shaped must not be followed
	rg.pkgName = func(string) string { return "com.netflix.ninja;id>/sdcard/p" }
	rg.r.Run(context.Background(), Options{})
	in, _ := rg.st.Install(d.ID, netflix)
	if in.InstalledPackage != netflix {
		t.Fatalf("want the original package, got %+v", in)
	}
}

func TestFetchFailureAlertRules(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.fetchErr = &sources.FetchError{Attempts: []string{"apkmirror: blocked"}}
	alerts := make([]bool, 0, 5)
	for range 5 {
		res := rg.r.Run(context.Background(), Options{})
		alerts = append(alerts, res[0].Alert)
		rg.now = rg.now.Add(6 * time.Hour)
	}
	// quiet for two cycles, alert on the third, then silent for 24 hours (the 4th and 5th are 6 and 12 hours later)
	want := []bool{false, false, true, false, false}
	if fmt.Sprint(alerts) != fmt.Sprint(want) {
		t.Errorf("alerts %v, want %v", alerts, want)
	}
	if !strings.Contains(rg.notes[0], "cannot download") || len(rg.notes) != 1 {
		t.Errorf("notes %v", rg.notes)
	}
	// recovery
	rg.fetchErr = nil
	rg.now = rg.now.Add(48 * time.Hour)
	rg.notes = nil
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 1 || !strings.Contains(rg.notes[0], "\u2192") {
		t.Errorf("notes %v", rg.notes)
	}
	if a := rg.st.App(prime); a.FetchFailures != 0 || a.LastFetchAlert != 0 {
		t.Errorf("counters not cleared: %+v", a)
	}
}

func TestFatalFetchAlertsImmediately(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.fetchErr = &sources.FetchError{Attempts: []string{"signature: mismatch"}, Fatal: true}
	if res := rg.r.Run(context.Background(), Options{}); !res[0].Alert {
		t.Error("a wrong signature must alert at once")
	}
}

func TestAProblemIsReportedOnceAndAgainOnlyAfterItHasCleared(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.fetchErr = &sources.FetchError{Attempts: []string{"signature: mismatch"}, Fatal: true}
	alerts := 0
	for range 12 { // twelve runs over three days of the same problem
		for _, r := range rg.r.Run(context.Background(), Options{}) {
			if r.Alert {
				alerts++
			}
		}
		rg.now = rg.now.Add(6 * time.Hour)
	}
	if alerts != 1 {
		t.Fatalf("the same problem was reported %d times, want once", alerts)
	}
	rg.fetchErr = nil
	rg.r.Run(context.Background(), Options{}) // it works again
	rg.fetchErr = &sources.FetchError{Attempts: []string{"signature: mismatch"}, Fatal: true}
	again := false
	for _, r := range rg.r.Run(context.Background(), Options{Force: true}) {
		again = again || r.Alert
	}
	if !again {
		t.Fatal("a problem that came back after it had cleared must be reported again")
	}
}

func TestOneMessagePerAppNotPerDevice(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "A", "10.0.0.1", prime)
	rg.device(t, "B", "10.0.0.2", prime)
	rg.fetchErr = &sources.FetchError{Attempts: []string{"x"}, Fatal: true}
	rg.r.Run(context.Background(), Options{})
	if strings.Count(rg.notes[0], "cannot download") != 1 {
		t.Errorf("%q", rg.notes[0])
	}
}

func optOutUninstall(t *testing.T, rg *rig, d store.Device, pkg string) {
	t.Helper()
	settings := `{"sources":[{"id":"o-default","repo":"o/default"}],"devices":[{"id":"` + d.ID + `","name":"TV","host":"10.0.0.6","apps":["` + pkg + `"]}],"overrides":{"` + pkg + `":{"allow_uninstall":false}}}`
	_ = os.WriteFile(filepath.Join(rg.r.Cfg.DataDir, "state", "settings.json"), []byte(settings), 0o600)
	st, err := store.Open(filepath.Join(rg.r.Cfg.DataDir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	rg.r.Store = st
}

func TestUninstallBeyondSignatureOrDowngrade(t *testing.T) {
	for _, msg := range []string{
		"Failure [INSTALL_FAILED_UPDATE_INCOMPATIBLE: signatures do not match]",
		"Failure [INSTALL_FAILED_VERSION_DOWNGRADE: Downgrade detected]",
	} {
		rg := newRig(t)
		d := rg.device(t, "TV", "10.0.0.6", prime)
		rg.adb.installMsg[prime] = msg
		// opted out: guidance, nothing uninstalled
		optOutUninstall(t, rg, d, prime)
		res := rg.r.Run(context.Background(), Options{})
		if res[0].OK || !res[0].Alert || !strings.Contains(res[0].Message, "allow_uninstall") || len(rg.adb.uninstalled) != 0 {
			t.Fatalf("%s: %+v uninstalled %v", msg, res, rg.adb.uninstalled)
		}
		// default: removes the old copy and retries
		rg = newRig(t)
		rg.device(t, "TV", "10.0.0.6", prime)
		rg.adb.installMsg[prime] = msg
		res = rg.r.Run(context.Background(), Options{})
		if !res[0].OK || len(rg.adb.uninstalled) != 1 || !strings.HasSuffix(rg.adb.uninstalled[0], prime) {
			t.Errorf("%s: %+v uninstalled %v", msg, res, rg.adb.uninstalled)
		}
	}
}

func TestStockNetflixIsNeverUninstalled(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", netflix)
	rg.pkgName = func(string) string { return "com.netflix.ninja" } // pretend the clone patch did not rename it
	rg.adb.installMsg[netflix] = "Failure [INSTALL_FAILED_VERSION_DOWNGRADE]"
	res := rg.r.Run(context.Background(), Options{})
	if res[0].OK || len(rg.adb.uninstalled) != 0 {
		t.Errorf("%+v uninstalled %v", res, rg.adb.uninstalled)
	}
}

func TestNoDeviceAndDryRunNeverInstall(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	res := rg.r.Run(context.Background(), Options{NoDevice: true, Packages: []string{netflix}})
	if len(rg.adb.installs) != 0 || len(res) != 1 || !res[0].Changed || !strings.Contains(res[0].Message, "dry run") || res[0].Package != netflix {
		t.Errorf("%+v", res)
	}
	rg.r.Run(context.Background(), Options{DryRun: true})
	if len(rg.adb.installs) != 0 {
		t.Error("dry run installed something")
	}
	if _, ok := rg.st.Install("tv", prime); ok {
		t.Error("a dry run must not record an install")
	}
}

func TestUnsupportedPackageAndNoApps(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", "com.not.supported")
	res := rg.r.Run(context.Background(), Options{})
	if res[0].OK || !strings.Contains(res[0].Message, "not supported") {
		t.Errorf("%+v", res)
	}
	rg2 := newRig(t)
	rg2.device(t, "Empty", "10.0.0.8")
	res = rg2.r.Run(context.Background(), Options{})
	if len(res) != 1 || !res[0].OK || !strings.Contains(res[0].Message, "nothing to do") {
		t.Errorf("%+v", res)
	}
}

func TestOnlyTheRequestedDeviceAndApp(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "A", "10.0.0.1", prime, netflix)
	rg.device(t, "B", "10.0.0.2", prime)
	rg.r.Run(context.Background(), Options{DeviceID: "a", Package: netflix})
	if len(rg.adb.installs) != 1 || !strings.HasPrefix(rg.adb.installs[0], "10.0.0.1:") || !strings.Contains(rg.adb.installs[0], netflix) {
		t.Errorf("%v", rg.adb.installs)
	}
}

func TestPatchFailureAlerts(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Deps.Patch = func(context.Context, morphe.Options) error { return errors.New("patches failed: X") }
	res := rg.r.Run(context.Background(), Options{})
	if res[0].OK || !res[0].Alert || !strings.Contains(res[0].Message, "patching") {
		t.Errorf("%+v", res)
	}
	if _, ok := rg.st.Install("tv", prime); ok {
		t.Error("nothing was installed")
	}
}

func TestLoopRunsOnStartThenOnTriggerAndStops(t *testing.T) {
	rg := newRig(t)
	rg.r.Cfg.Interval = time.Hour
	rg.device(t, "TV", "10.0.0.6", prime)
	var mu sync.Mutex
	runs := 0
	orig := rg.r.Deps.Latest
	rg.r.Deps.Latest = func(ctx context.Context, src store.Source) (*patches.Release, error) {
		mu.Lock()
		runs++
		mu.Unlock()
		return orig(ctx, src)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { rg.r.Loop(ctx); close(done) }()
	wait := func(n int) {
		for range 200 {
			mu.Lock()
			got := runs
			mu.Unlock()
			if got >= n {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("expected %d runs", n)
	}
	wait(1)
	if !rg.r.Trigger(Options{Force: true}) {
		t.Fatal("trigger refused")
	}
	wait(2)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not stop")
	}
	if s := rg.r.Status(); s.Running || len(s.Sources) == 0 || s.Sources[0].Tag != tag {
		t.Errorf("%+v", s)
	}
}

func TestTriggerQueuesAtMostOne(t *testing.T) {
	rg := newRig(t)
	if !rg.r.Trigger(Options{}) || rg.r.Trigger(Options{}) {
		t.Error("only one pending run should be queued")
	}
}

func TestRingKeepsLastLines(t *testing.T) {
	r := NewRing(3, nil)
	for i := range 5 {
		_, _ = fmt.Fprintf(r, "line %d\n", i)
	}
	_, _ = fmt.Fprint(r, "partial")
	got := r.Lines()
	if strings.Join(got, "|") != "line 2|line 3|line 4" {
		t.Errorf("%v", got)
	}
}

func TestEachCPUGroupGetsItsOwnBuild(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "Old", "10.0.0.1", prime)
	rg.device(t, "New", "10.0.0.2", prime)
	rg.adb.abis["10.0.0.1"] = []string{"armeabi-v7a", "armeabi"}
	rg.adb.abis["10.0.0.2"] = []string{"arm64-v8a", "armeabi-v7a", "armeabi"}
	var strips [][]string
	orig := rg.r.Deps.Patch
	rg.r.Deps.Patch = func(ctx context.Context, o morphe.Options) error {
		strips = append(strips, o.StripLibs)
		return orig(ctx, o)
	}
	rg.r.Run(context.Background(), Options{})
	if len(rg.fetchABI) != 2 || len(strips) != 2 {
		t.Fatalf("fetches %v patches %v", rg.fetchABI, strips)
	}
	seen := map[string]bool{}
	for _, a := range rg.fetchABI {
		seen[strings.Join(a, ",")] = true
	}
	if !seen["armeabi-v7a,armeabi"] || !seen["arm64-v8a,armeabi-v7a,armeabi"] {
		t.Errorf("each group must be fetched with its own preference order: %v", rg.fetchABI)
	}
	if len(rg.adb.installs) != 2 || rg.adb.installs[0] == rg.adb.installs[1] {
		t.Errorf("two different patched files expected: %v", rg.adb.installs)
	}
	if info, ok := rg.st.DeviceInfo("new"); !ok || len(info.ABIs) != 3 || info.SDK != 31 {
		t.Errorf("device info not saved: %+v %v", info, ok)
	}
}

func TestNoBuildForThisCPUIsOneQuietMessageNotAFailureCount(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "Chromebox", "10.0.0.5", prime)
	rg.adb.abis["10.0.0.5"] = []string{"arm64-v8a"}
	rg.fetchErr = &sources.FetchError{Attempts: []string{"apkmirror: no build"}, NoBuild: true}
	res := rg.r.Run(context.Background(), Options{})
	if res[0].OK || !res[0].Alert || !strings.Contains(res[0].Message, "no build of") || !strings.Contains(res[0].Message, "arm64-v8a") {
		t.Fatalf("%+v", res)
	}
	if a := rg.st.App(prime); a.FetchFailures != 0 {
		t.Errorf("a CPU mismatch is not a download failure: %+v", a)
	}
	rg.now = rg.now.Add(6 * time.Hour)
	if res = rg.r.Run(context.Background(), Options{}); res[0].Alert {
		t.Error("the same mismatch must not alert again every cycle")
	}
	if len(rg.adb.installs) != 0 {
		t.Error("nothing should be installed")
	}
}

func TestNoDeviceRunsBuildForTheRequestedCPUs(t *testing.T) {
	rg := newRig(t)
	var strip []string
	rg.r.Deps.Patch = func(ctx context.Context, o morphe.Options) error {
		strip = o.StripLibs
		return os.WriteFile(o.Out, []byte("apk"), 0o600)
	}
	rg.r.Run(context.Background(), Options{NoDevice: true, Packages: []string{prime}, ABIs: []string{"arm64-v8a", "armeabi-v7a"}})
	if len(strip) != 0 || strings.Join(rg.fetchABI[0], ",") != "arm64-v8a,armeabi-v7a" {
		t.Errorf("strip %v fetch %v", strip, rg.fetchABI)
	}
	rg.fetchABI = nil
	rg.r.Run(context.Background(), Options{NoDevice: true, Packages: []string{prime}})
	if strings.Join(rg.fetchABI[0], ",") != "armeabi-v7a,armeabi" {
		t.Errorf("no CPU given should mean the 32-bit default: %v", rg.fetchABI)
	}
}

// ---- patch sources ----

const yt = "com.google.android.youtube"

func (rg *rig) secondSource(t *testing.T, allowPhone bool) store.Source {
	t.Helper()
	src, err := rg.st.AddSource("MorpheApp/morphe-patches", false, allowPhone)
	if err != nil {
		t.Fatal(err)
	}
	stable := map[string][]string{yt: {"20.1.0", "20.2.0"}, prime: {"1.0"}}
	rg.sourceLists[src.ID] = patches.FromCLI("v1.48.0", stable, stable, nil)
	rg.tags[src.ID] = "v1.48.0"
	return src
}

func (rg *rig) deviceWith(t *testing.T, name, host string, choices ...store.AppChoice) store.Device {
	t.Helper()
	d, err := rg.st.AddDevice(name, host)
	if err != nil {
		t.Fatal(err)
	}
	if err := rg.st.SetApps(d.ID, choices); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAppFromASecondPatchSourceUsesThatSourcesBundleAndPhonePolicy(t *testing.T) {
	rg := newRig(t)
	src := rg.secondSource(t, true)
	d := rg.deviceWith(t, "TV", "10.0.0.6", store.AppChoice{Package: yt, Source: src.ID}, store.AppChoice{Package: prime, Source: defSrc})
	var gotApps []sources.App
	orig := rg.r.Deps.Fetch
	rg.r.Deps.Fetch = func(ctx context.Context, a sources.App, sdk int) (*sources.Fetched, error) {
		gotApps = append(gotApps, a)
		return orig(ctx, a, sdk)
	}
	res := rg.r.Run(context.Background(), Options{})
	for _, x := range res {
		if !x.OK {
			t.Fatalf("%+v", res)
		}
	}
	byPkg := map[string]sources.App{}
	for _, a := range gotApps {
		byPkg[a.Package] = a
	}
	if a := byPkg[yt]; a.Version != "20.2.0" || !a.AllowPhone {
		t.Errorf("youtube from the second source: %+v", a)
	}
	if a := byPkg[prime]; a.AllowPhone || a.Version != "6.23.23+v15.5.0.70-armv7a" {
		t.Errorf("an app from the default source keeps the strict TV check: %+v", a)
	}
	in, _ := rg.st.Install(d.ID, yt)
	if in.PatchSource != src.ID || in.PatchesVersion != "v1.48.0" || in.APKVersion != "20.2.0" {
		t.Errorf("install record %+v", in)
	}
	if got := rg.r.Lists(); len(got) != 2 || got[src.ID] == nil || got[defSrc] == nil {
		t.Errorf("lists %v", got)
	}
	st := rg.r.Status()
	if len(st.Sources) != 2 || st.Sources[0].Tag != tag || st.Sources[1].Tag != "v1.48.0" {
		t.Errorf("status %+v", st)
	}
}

func TestSameAppFromTwoSourcesOnTwoDevicesIsPatchedSeparately(t *testing.T) {
	rg := newRig(t)
	src := rg.secondSource(t, false)
	rg.deviceWith(t, "A", "10.0.0.1", store.AppChoice{Package: prime, Source: defSrc})
	rg.deviceWith(t, "B", "10.0.0.2", store.AppChoice{Package: prime, Source: src.ID})
	rg.r.Run(context.Background(), Options{})
	if rg.fetches != 2 || rg.patches != 2 || len(rg.adb.installs) != 2 || rg.adb.installs[0] == rg.adb.installs[1] {
		t.Errorf("fetches %d patches %d installs %v", rg.fetches, rg.patches, rg.adb.installs)
	}
}

func TestSwitchingAnAppsPatchSourceReinstallsIt(t *testing.T) {
	rg := newRig(t)
	src := rg.secondSource(t, false)
	d := rg.deviceWith(t, "TV", "10.0.0.6", store.AppChoice{Package: prime, Source: defSrc})
	rg.r.Run(context.Background(), Options{})
	rg.adb.installed[d.Host+":40000/"+prime] = "6.23.23+v15.5.0.70-armv7a"
	rg.adb.installs = nil
	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 0 {
		t.Fatal("unchanged: nothing to do")
	}
	_ = rg.st.SetApps(d.ID, []store.AppChoice{{Package: prime, Source: src.ID}})
	rg.sourceLists[src.ID] = patches.FromCLI("v1.48.0", map[string][]string{prime: {"1.0"}}, map[string][]string{prime: {"1.0"}}, nil)
	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 1 {
		t.Errorf("a different patch source must reinstall: %v", rg.adb.installs)
	}
}

func TestUnreachablePatchSourceDoesNotStopTheOthers(t *testing.T) {
	rg := newRig(t)
	src := rg.secondSource(t, false)
	rg.sourceErr[src.ID] = errors.New("HTTP 404")
	rg.deviceWith(t, "TV", "10.0.0.6", store.AppChoice{Package: yt, Source: src.ID}, store.AppChoice{Package: prime, Source: defSrc})
	res := rg.r.Run(context.Background(), Options{})
	var bad, good bool
	for _, x := range res {
		bad = bad || (!x.OK && strings.Contains(x.Message, "MorpheApp/morphe-patches") && strings.Contains(x.Message, "unavailable") && !x.Alert)
		good = good || (x.OK && x.Package == prime)
	}
	if !bad || !good {
		t.Errorf("%+v", res)
	}
	if st := rg.r.Status(); len(st.Sources) != 2 || (st.Sources[1].Error == "" && st.Sources[0].Error == "") {
		t.Errorf("the failing source should show its error: %+v", st.Sources)
	}
	// like a download problem, it alerts only after repeated failures
	alerts := 0
	for range 4 {
		rg.now = rg.now.Add(6 * time.Hour)
		for _, x := range rg.r.Run(context.Background(), Options{}) {
			if x.Alert && !x.OK {
				alerts++
			}
		}
	}
	if alerts != 1 {
		t.Errorf("one alert after repeated failures, got %d", alerts)
	}
}

func TestRemovedPatchSourceIsReportedNotCrashed(t *testing.T) {
	rg := newRig(t)
	src := rg.secondSource(t, false)
	d := rg.deviceWith(t, "TV", "10.0.0.6", store.AppChoice{Package: yt, Source: src.ID})
	// simulate settings.json edited by hand so the choice points at a source that no longer exists
	settings := `{"sources":[{"id":"o-default","repo":"o/default"}],"devices":[{"id":"` + d.ID + `","name":"TV","host":"10.0.0.6","apps":[{"package":"` + yt + `","source":"gone"}]}]}`
	_ = os.WriteFile(filepath.Join(rg.r.Cfg.DataDir, "state", "settings.json"), []byte(settings), 0o600)
	rg.r.Store, _ = store.Open(filepath.Join(rg.r.Cfg.DataDir, "state"))
	res := rg.r.Run(context.Background(), Options{})
	if res[0].OK || !strings.Contains(res[0].Message, "removed") {
		t.Errorf("%+v", res)
	}
}

func TestRefreshListsReadsEachReleaseOnce(t *testing.T) {
	rg := newRig(t)
	rg.secondSource(t, false)
	rg.r.RefreshLists(context.Background())
	rg.r.RefreshLists(context.Background())
	if len(rg.appsCalls) != 2 {
		t.Errorf("each source's release is parsed once, got %v", rg.appsCalls)
	}
	rg.tags[defSrc] = "v2"
	rg.r.RefreshLists(context.Background())
	if len(rg.appsCalls) != 3 {
		t.Errorf("a new release is parsed again: %v", rg.appsCalls)
	}
}

func TestCheckRepo(t *testing.T) {
	rg := newRig(t)
	rg.r.Deps.Latest = func(ctx context.Context, src store.Source) (*patches.Release, error) {
		switch src.Repo {
		case "a/ok":
			return &patches.Release{Tag: "v1", Size: 5 << 20}, nil
		case "a/huge":
			return &patches.Release{Tag: "v1", Size: 500 << 20}, nil
		}
		return nil, errors.New("no release with an .mpp asset")
	}
	if err := rg.r.CheckRepo(context.Background(), "a/ok", false); err != nil {
		t.Error(err)
	}
	if rg.r.CheckRepo(context.Background(), "a/huge", false) == nil || rg.r.CheckRepo(context.Background(), "a/none", false) == nil {
		t.Error("a repo without a usable bundle must be refused")
	}
}

func TestNoDeviceRunsUseTheChosenSource(t *testing.T) {
	rg := newRig(t)
	src := rg.secondSource(t, true)
	res := rg.r.Run(context.Background(), Options{NoDevice: true, Packages: []string{yt}, Source: src.ID})
	if len(res) != 1 || !res[0].OK || !strings.Contains(res[0].Message, "dry run") {
		t.Errorf("%+v", res)
	}
}

func TestVanishedRepositoryKeepsWorkingOnItsLastGoodBundle(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.6", prime)
	rg.cached[defSrc] = &patches.Release{Tag: "v1.42.2", Name: "patches-1.42.2.mpp"}
	rg.sourceErr[defSrc] = errors.New("HTTP 404: repository deleted")

	res := rg.r.Run(context.Background(), Options{})
	var installed bool
	for _, x := range res {
		installed = installed || (x.OK && x.Changed && x.Package == prime)
	}
	if !installed {
		t.Fatalf("with the repository gone, the cached bundle must still be used: %+v", res)
	}
	if in, _ := rg.st.Install(d.ID, prime); in.PatchesVersion != "v1.42.2" {
		t.Errorf("%+v", in)
	}
	st := rg.r.Status()
	if len(st.Sources) != 1 || st.Sources[0].Warning == "" || st.Sources[0].Error != "" || st.Sources[0].Tag != "v1.42.2" {
		t.Errorf("the page should show a warning, not an error: %+v", st.Sources)
	}
	// quiet at first; after repeated cycles one message says the repository is gone
	alerts := 0
	for range 4 {
		rg.now = rg.now.Add(6 * time.Hour)
		for _, x := range rg.r.Run(context.Background(), Options{}) {
			if x.Alert && !x.OK {
				alerts++
				if !strings.Contains(x.Message, "remove it on the page") {
					t.Errorf("message should say what to do: %q", x.Message)
				}
			}
		}
	}
	if alerts != 1 {
		t.Errorf("one alert after the failure repeats, got %d", alerts)
	}
	// it comes back: the warning clears
	delete(rg.sourceErr, defSrc)
	rg.r.Run(context.Background(), Options{})
	if st := rg.r.Status(); st.Sources[0].Warning != "" {
		t.Errorf("warning should clear: %+v", st.Sources)
	}
}

func TestNoCachedBundleAndNoRepositoryIsAnErrorNotACrash(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.sourceErr[defSrc] = errors.New("HTTP 404")
	res := rg.r.Run(context.Background(), Options{})
	if res[0].OK || !strings.Contains(res[0].Message, "unavailable") {
		t.Errorf("%+v", res)
	}
	if st := rg.r.Status(); st.Sources[0].Error == "" {
		t.Errorf("%+v", st.Sources)
	}
}

func TestRemovingTheFirstRepositoryLeavesTheAppRunningForOthers(t *testing.T) {
	rg := newRig(t)
	src := rg.secondSource(t, false)
	rg.deviceWith(t, "TV", "10.0.0.6", store.AppChoice{Package: prime, Source: defSrc}, store.AppChoice{Package: yt, Source: src.ID})
	if _, err := rg.st.RemoveSource(defSrc); err != nil {
		t.Fatal(err)
	}
	res := rg.r.Run(context.Background(), Options{})
	for _, x := range res {
		if !x.OK || x.Package == prime {
			t.Fatalf("only the other repository's app should run: %+v", res)
		}
	}
	if len(rg.adb.installs) != 1 || !strings.Contains(rg.adb.installs[0], yt) {
		t.Errorf("%v", rg.adb.installs)
	}
}

func TestAppsWithNoSourceUseTheFirstOne(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.6", prime)
	settings := `{"sources_seeded":true,"sources":[{"id":"o-default","repo":"o/default"}],"devices":[{"id":"` + d.ID + `","name":"TV","host":"10.0.0.6","apps":["` + prime + `"]}]}`
	_ = os.WriteFile(filepath.Join(rg.r.Cfg.DataDir, "state", "settings.json"), []byte(settings), 0o600)
	rg.r.Store, _ = store.Open(filepath.Join(rg.r.Cfg.DataDir, "state"))
	rg.r.Run(context.Background(), Options{})
	if in, _ := rg.r.Store.Install(d.ID, prime); in.PatchSource != defSrc {
		t.Errorf("a plain package name uses the first source: %+v", in)
	}
}

func TestNoPatchSourcesAtAllIsHandled(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6")
	_, _ = rg.st.RemoveSource(defSrc)
	res := rg.r.Run(context.Background(), Options{})
	if len(res) != 1 || !res[0].OK || !strings.Contains(res[0].Message, "nothing to do") {
		t.Errorf("%+v", res)
	}
	rg.r.RefreshLists(context.Background()) // must not panic with no sources
	if len(rg.r.Lists()) != 1 {             // the list loaded earlier is not invented or lost
		t.Logf("lists: %v", rg.r.Lists())
	}
}

// ---- app sets, compatibility, pairing ----

func (rg *rig) knownDevice(t *testing.T, name, host string, abis ...string) store.Device {
	t.Helper()
	d, err := rg.st.AddDevice(name, host)
	if err != nil {
		t.Fatal(err)
	}
	_ = rg.st.SetDeviceInfo(d.ID, store.DeviceInfo{ABIs: abis, SDK: 31, SeenAt: "t"})
	return d
}

func TestADeviceGetsItsSetsPlusItsOwnExtras(t *testing.T) {
	rg := newRig(t)
	a := rg.device(t, "Living room", "10.0.0.1", disney)
	b := rg.device(t, "Bedroom", "10.0.0.2")
	set, err := rg.st.AddSet("Streaming", []store.AppChoice{{Package: prime}, {Package: netflix}}, []string{a.ID, b.ID})
	if err != nil {
		t.Fatal(err)
	}
	_ = set
	res := rg.r.Run(context.Background(), Options{})
	for _, x := range res {
		if !x.OK {
			t.Fatalf("%+v", res)
		}
	}
	if len(rg.adb.installs) != 5 { // living room: disney + prime + netflix, bedroom: prime + netflix
		t.Errorf("installs %v", rg.adb.installs)
	}
	if rg.fetches != 3 { // each app is fetched once for the one CPU group, however many devices use it
		t.Errorf("fetches %d", rg.fetches)
	}
	if _, ok := rg.st.Install(b.ID, disney); ok {
		t.Error("the bedroom TV does not have the living room's extra app")
	}
	// the set changes once; both TVs follow on the next run
	_ = rg.st.UpdateSet("streaming", "Streaming", []store.AppChoice{{Package: netflix}}, nil)
	rg.adb.installs = nil
	rg.r.Run(context.Background(), Options{Force: true})
	if len(rg.adb.installs) != 3 { // living room: disney + netflix, bedroom: netflix
		t.Errorf("after editing the set: %v", rg.adb.installs)
	}
}

const disney = "com.disney.disneyplus"

func TestCompatBlocksOnlyKnownMismatches(t *testing.T) {
	rg := newRig(t)
	rg.r.RefreshLists(context.Background())
	onn := rg.knownDevice(t, "Onn", "10.0.0.1", "armeabi-v7a", "armeabi")
	box := rg.knownDevice(t, "Box64", "10.0.0.2", "arm64-v8a", "armeabi-v7a", "armeabi")
	only := rg.knownDevice(t, "OnlyArm64", "10.0.0.3", "arm64-v8a")
	nev := rg.st.Settings()
	_ = nev
	_ = rg.st.SetBuilds(netflix, "13.0.1 build 25028", []string{"armeabi-v7a"})
	_ = rg.st.SetBuilds(disney, "26.16.0+rc2-2026.09.08", []string{"arm64-v8a", "armeabi-v7a"})
	set, _ := rg.st.AddSet("All", []store.AppChoice{{Package: netflix}, {Package: disney}}, []string{onn.ID, box.ID, only.ID})
	_ = set
	problems, unchecked := rg.r.Compat(context.Background(), rg.st.Settings(), []string{onn.ID, box.ID, only.ID})
	if len(problems) != 1 || problems[0].Device != "OnlyArm64" || problems[0].Package != netflix ||
		!strings.Contains(problems[0].Reason, "armeabi-v7a") || !strings.Contains(problems[0].Reason, "arm64-v8a") {
		t.Fatalf("only the arm64-only box cannot run Netflix: %+v", problems)
	}
	if len(unchecked) != 0 {
		t.Errorf("%v", unchecked)
	}
}

func TestCompatUniversalBuildsRunEverywhereAndUnknownsDoNotBlock(t *testing.T) {
	rg := newRig(t)
	rg.r.RefreshLists(context.Background())
	fresh, _ := rg.st.AddDevice("Never reached", "10.0.0.9") // CPU unknown
	only := rg.knownDevice(t, "OnlyArm64", "10.0.0.3", "arm64-v8a")
	_ = rg.st.SetBuilds(prime, "6.23.23+v15.5.0.70-armv7a", []string{"*"})
	_, _ = rg.st.AddSet("S", []store.AppChoice{{Package: prime}, {Package: netflix}}, []string{fresh.ID, only.ID})
	// netflix: builds unknown and no probe available
	problems, unchecked := rg.r.Compat(context.Background(), rg.st.Settings(), []string{fresh.ID, only.ID})
	if len(problems) != 0 {
		t.Errorf("universal builds run anywhere and unknowns are never blocked: %+v", problems)
	}
	joined := strings.Join(unchecked, "|")
	if !strings.Contains(joined, "Never reached") || !strings.Contains(joined, "could not check") {
		t.Errorf("the page should say what was not checked: %v", unchecked)
	}
}

func TestCompatLearnsBuildsByProbingOnceAndRemembersThem(t *testing.T) {
	rg := newRig(t)
	rg.r.RefreshLists(context.Background())
	a := rg.knownDevice(t, "A", "10.0.0.1", "arm64-v8a")
	b := rg.knownDevice(t, "B", "10.0.0.2", "arm64-v8a")
	_, _ = rg.st.AddSet("S", []store.AppChoice{{Package: netflix}}, []string{a.ID, b.ID})
	calls := 0
	rg.r.Deps.Probe = func(ctx context.Context, src store.Source, pkg, name, version string) ([]string, error) {
		calls++
		return []string{"armeabi-v7a"}, nil
	}
	problems, _ := rg.r.Compat(context.Background(), rg.st.Settings(), []string{a.ID, b.ID})
	if calls != 1 || len(problems) != 2 {
		t.Fatalf("one probe serves both devices: calls %d problems %+v", calls, problems)
	}
	rg.r.Compat(context.Background(), rg.st.Settings(), []string{a.ID})
	if calls != 1 {
		t.Errorf("what was learned is remembered; probed %d times", calls)
	}
	// a failing probe is "unchecked", never a block
	rg2 := newRig(t)
	rg2.r.RefreshLists(context.Background())
	c := rg2.knownDevice(t, "C", "10.0.0.3", "arm64-v8a")
	_, _ = rg2.st.AddSet("S", []store.AppChoice{{Package: netflix}}, []string{c.ID})
	rg2.r.Deps.Probe = func(context.Context, store.Source, string, string, string) ([]string, error) {
		return nil, errors.New("HTTP 429")
	}
	problems, unchecked := rg2.r.Compat(context.Background(), rg2.st.Settings(), []string{c.ID})
	if len(problems) != 0 || len(unchecked) != 1 {
		t.Errorf("%+v %v", problems, unchecked)
	}
}

func TestRunsRememberWhichBuildsAnAppOffers(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	orig := rg.r.Deps.Fetch
	rg.r.Deps.Fetch = func(ctx context.Context, a sources.App, sdk int) (*sources.Fetched, error) {
		f, err := orig(ctx, a, sdk)
		f.Available = []string{"armeabi-v7a"}
		return f, err
	}
	rg.r.Run(context.Background(), Options{})
	if b, ok := rg.st.Builds(prime, "6.23.23+v15.5.0.70-armv7a"); !ok || len(b) != 1 {
		t.Errorf("%v %v", b, ok)
	}
	// and a 'no build' failure records what the release does have
	rg2 := newRig(t)
	d := rg2.device(t, "Box", "10.0.0.5", netflix)
	rg2.adb.abis["10.0.0.5"] = []string{"arm64-v8a"}
	rg2.fetchErr = &sources.FetchError{NoBuild: true, Available: []string{"armeabi-v7a"}}
	rg2.r.Run(context.Background(), Options{})
	_ = d
	if b, ok := rg2.st.Builds(netflix, "13.0.1 build 25028"); !ok || b[0] != "armeabi-v7a" {
		t.Errorf("%v %v", b, ok)
	}
}

func TestPairingSavesWhenAndReadsTheCPU(t *testing.T) {
	rg := newRig(t)
	d, _ := rg.st.AddDevice("TV", "10.0.0.6")
	rg.adb.abis["10.0.0.6"] = []string{"arm64-v8a", "armeabi-v7a"}
	cpu, err := rg.r.PairDevice(context.Background(), d, 38000, "123456")
	if err != nil || !cpu {
		t.Fatalf("%v %v", cpu, err)
	}
	info, _ := rg.st.DeviceInfo(d.ID)
	if info.PairedAt == "" || len(info.ABIs) != 2 || info.SDK != 31 {
		t.Errorf("%+v", info)
	}
	if len(rg.adb.paired) != 1 || rg.adb.paired[0] != "10.0.0.6:38000 123456" {
		t.Errorf("%v", rg.adb.paired)
	}
	// a later run keeps the pairing time
	_, _ = rg.r.connect(context.Background(), d)
	if again, _ := rg.st.DeviceInfo(d.ID); again.PairedAt == "" {
		t.Error("reaching the device again must not forget it was paired")
	}
	// paired, but the TV cannot be read right now: still success
	rg.adb.down["10.0.0.7"] = true
	d2, _ := rg.st.AddDevice("TV2", "10.0.0.7")
	cpu, err = rg.r.PairDevice(context.Background(), d2, 38001, "654321")
	if err != nil || cpu {
		t.Errorf("%v %v", cpu, err)
	}
	if i2, _ := rg.st.DeviceInfo(d2.ID); i2.PairedAt == "" {
		t.Error("pairing worked, so it is recorded")
	}
	// a wrong code is an error and records nothing
	rg.adb.pairErr = errors.New("pairing failed: wrong code")
	d3, _ := rg.st.AddDevice("TV3", "10.0.0.8")
	if _, err := rg.r.PairDevice(context.Background(), d3, 38002, "000000"); err == nil {
		t.Error("expected an error")
	}
	if _, ok := rg.st.DeviceInfo(d3.ID); ok {
		t.Error("nothing is recorded for a failed pairing")
	}
}

// TestAReleaseThatChangesNothingInstallsNothing is what all of this is for: a new patch bundle
// carries a new tag for every app, while usually only changing the patches of one or two of them.
func TestAReleaseThatChangesNothingInstallsNothing(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	d := rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 1 {
		t.Fatalf("the first run installs: %v", rg.adb.installs)
	}
	in, _ := rg.st.Install(d.ID, prime)
	if in.ContentID == "" {
		t.Fatal("an install has to record what it put on the device")
	}
	installedAt := in.InstalledAt

	// a new patches release that leaves this app's patches alone
	rg.tags[defSrc] = "v1.43.0"
	rg.adb.installs, rg.patches, rg.fetches, rg.notes = nil, 0, 0, nil
	connects := rg.adb.connects
	res := rg.r.Run(context.Background(), Options{})

	if rg.patches != 1 {
		t.Errorf("the app has to be built once to find out whether it changed: %d", rg.patches)
	}
	if len(rg.adb.installs) != 0 {
		t.Errorf("nothing changed, so nothing should be installed: %v", rg.adb.installs)
	}
	if rg.adb.connects != connects {
		t.Error("the TV should not be connected to at all, so it shows no notice")
	}
	if len(rg.notes) != 0 {
		t.Errorf("nothing happened, so no alert should go out: %v", rg.notes)
	}
	var line *Result
	for i := range res {
		if res[i].Package == prime {
			line = &res[i]
		}
	}
	if line == nil || !line.OK || line.Changed || line.Alert {
		t.Errorf("want one quiet, unchanged line: %+v", res)
	}
	if in, _ = rg.st.Install(d.ID, prime); in.PatchesVersion != "v1.43.0" {
		t.Errorf("the new release must be recorded, or every run repeats the work: %+v", in)
	}
	if in.InstalledAt != installedAt {
		t.Error("nothing was installed, so the install time must not move")
	}

	// from here the cheap up-to-date check takes over: no download and no patching at all
	rg.patches, rg.fetches = 0, 0
	rg.r.Run(context.Background(), Options{})
	if rg.fetches != 0 || rg.patches != 0 {
		t.Errorf("the next run should be free: %d fetches, %d patch runs", rg.fetches, rg.patches)
	}
}

func TestAReleaseThatReallyChangesTheAppIsInstalled(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Run(context.Background(), Options{})
	rg.tags[defSrc] = "v1.43.0"
	rg.dex = "dex two" // this release does change this app
	rg.adb.installs, rg.notes = nil, nil
	res := rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 1 {
		t.Errorf("a real change has to be installed: %v", rg.adb.installs)
	}
	changed, explained := false, false
	for _, x := range res {
		changed = changed || (x.Package == prime && x.OK && x.Changed && x.Alert)
		explained = explained || strings.Contains(x.Message, "same app version")
	}
	if !changed || len(rg.notes) != 1 {
		t.Errorf("and reported: %+v %v", res, rg.notes)
	}
	if !explained {
		t.Errorf("a reinstall of the same version should say why: %+v", res)
	}
}

// TestIdenticalInputsAreNotPatchedTwice: patching is minutes of CPU, so a build that was already
// made for the same inputs is reused.
func TestIdenticalInputsAreNotPatchedTwice(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	rg.device(t, "A", "10.0.0.1", prime)
	rg.r.Run(context.Background(), Options{})
	// a second TV with the same CPU joins: it needs the build that is already on disk
	rg.device(t, "B", "10.0.0.2", prime)
	rg.patches, rg.adb.installs = 0, nil
	rg.r.Run(context.Background(), Options{})
	if rg.patches != 0 {
		t.Errorf("the build on disk should have been reused: %d patch runs", rg.patches)
	}
	if len(rg.adb.installs) != 1 || !strings.HasPrefix(rg.adb.installs[0], "10.0.0.2:") {
		t.Errorf("the new TV still gets the app: %v", rg.adb.installs)
	}
}

// TestChangedSettingsRebuild covers settings that decided the output but were not noticed before:
// the bytecode mode and the per-app patch selection.
func TestChangedSettingsRebuild(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	rg.device(t, "A", "10.0.0.1", prime)
	rg.r.Run(context.Background(), Options{})
	rg.device(t, "B", "10.0.0.2", prime)
	rg.patches = 0
	rg.r.Run(context.Background(), Options{})
	if rg.patches != 0 {
		t.Fatalf("the identical build should have been reused: %d patch runs", rg.patches)
	}
	rg.device(t, "C", "10.0.0.3", prime)
	rg.r.Cfg.BytecodeMode = "FULL"
	rg.patches = 0
	rg.r.Run(context.Background(), Options{})
	if rg.patches != 1 {
		t.Errorf("a changed bytecode mode has to rebuild: %d patch runs", rg.patches)
	}
}

func TestForceRebuildsAndReinstalls(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Run(context.Background(), Options{})
	rg.patches, rg.adb.installs = 0, nil
	rg.r.Run(context.Background(), Options{Force: true})
	if rg.patches != 1 || len(rg.adb.installs) != 1 {
		t.Errorf("force has to rebuild and reinstall: %d patch runs, %v", rg.patches, rg.adb.installs)
	}
}

// TestRunNowPutsBackAnAppRemovedByHand: the skip goes by what is on record, but a run that is
// talking to the TV anyway asks it first.
func TestRunNowPutsBackAnAppRemovedByHand(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	d := rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Run(context.Background(), Options{})
	rg.adb.installed[d.Host+":40000/"+prime] = "" // taken off the TV by hand
	rg.tags[defSrc] = "v1.43.0"
	rg.adb.installs = nil
	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 0 {
		t.Errorf("a scheduled run goes by its records and never connects: %v", rg.adb.installs)
	}
	rg.r.Run(context.Background(), Options{Manual: true})
	if len(rg.adb.installs) != 1 {
		t.Errorf("Run now asks the TV and puts the app back: %v", rg.adb.installs)
	}
}

// TestDryRunNeverSkips: a dry run is asked to build, so it says what it built.
func TestDryRunNeverSkips(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Run(context.Background(), Options{})
	rg.adb.installs = nil
	res := rg.r.Run(context.Background(), Options{DryRun: true, Force: true})
	dry := false
	for _, x := range res {
		dry = dry || (x.Package == prime && x.OK && x.Changed && strings.Contains(x.Message, "dry run"))
	}
	if !dry || len(rg.adb.installs) != 0 {
		t.Errorf("a dry run reports its build and installs nothing: %+v %v", res, rg.adb.installs)
	}
}

func TestBusyTVIsLeftAloneUntilARunFindsItIdle(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.adb.playing["10.0.0.6"] = true
	res := rg.r.Run(context.Background(), Options{})
	// What must not happen while something is playing is the install. Patching happens on this
	// machine and costs the TV nothing, and it is what tells us whether the TV needs anything at
	// all, so it is no longer held back.
	if len(rg.adb.installs) != 0 {
		t.Errorf("a playing TV must not be installed to: %v", rg.adb.installs)
	}
	if len(res) == 0 || !res[0].OK || res[0].Alert || !strings.Contains(res[0].Message, "waiting") {
		t.Errorf("want a quiet waiting line, got %+v", res)
	}
	if _, has := rg.st.Install(rg.st.Settings().Devices[0].ID, prime); has {
		t.Error("a deferred install must leave no install record")
	}
	rg.adb.playing["10.0.0.6"] = false
	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 1 {
		t.Errorf("once idle the next run installs: %v", rg.adb.installs)
	}
}

func TestRunNowAndForceIgnorePlayback(t *testing.T) {
	for _, o := range []Options{{Manual: true}, {Force: true}} {
		rg := newRig(t)
		rg.device(t, "TV", "10.0.0.6", prime)
		rg.adb.playing["10.0.0.6"] = true
		rg.r.Run(context.Background(), o)
		if len(rg.adb.installs) != 1 {
			t.Errorf("%+v should install while playing: %v", o, rg.adb.installs)
		}
	}
}

func TestOnlyTheBusyTVWaits(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "A", "10.0.0.1", prime)
	rg.device(t, "B", "10.0.0.2", prime)
	rg.adb.playing["10.0.0.1"] = true
	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 1 || !strings.HasPrefix(rg.adb.installs[0], "10.0.0.2:") {
		t.Errorf("only the idle TV should be updated: %v", rg.adb.installs)
	}
}

func TestFailedPlaybackCheckDoesNotBlockUpdates(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.adb.playingErr = errors.New("dumpsys failed")
	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 1 {
		t.Errorf("a broken check must not hold updates back: %v", rg.adb.installs)
	}
}

func TestInstallRemovesOlderVersionsFromCacheAndOutput(t *testing.T) {
	rg := newRig(t)
	rg.cacheFetch = true
	rg.device(t, "TV", "10.0.0.6", prime)
	cfg := rg.r.Cfg
	const oldVer = "5.0.0"
	oldBundle := filepath.Join(cfg.Cache(), prime+"-"+oldVer+".apkm")
	oldApk := filepath.Join(cfg.Output(), prime+"-"+oldVer+"-v1-abc.apk")
	oldResult := filepath.Join(cfg.Output(), prime+"-"+oldVer+"-v1-abc.result.json")
	other := filepath.Join(cfg.Cache(), "com.other-1.0.apkm")
	dropped := filepath.Join(cfg.Input(), prime, "mine.apkm")
	_ = os.MkdirAll(filepath.Dir(dropped), 0o750)
	for _, f := range []string{oldBundle, oldApk, oldResult, other, dropped} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = rg.st.UpdateApp(prime, func(a *store.AppState) { a.CacheFiles = map[string]string{oldBundle: oldVer} })

	rg.r.Run(context.Background(), Options{})
	if len(rg.adb.installs) != 1 {
		t.Fatalf("installs %v", rg.adb.installs)
	}
	for _, gone := range []string{oldBundle, oldApk, oldResult} {
		if _, err := os.Stat(gone); err == nil {
			t.Errorf("%s should have been deleted after the update", filepath.Base(gone))
		}
	}
	for _, kept := range []string{other, dropped} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s belongs to something else and must stay", filepath.Base(kept))
		}
	}
	files, _ := filepath.Glob(filepath.Join(cfg.Cache(), prime+"-*.apkm"))
	apks, _ := filepath.Glob(filepath.Join(cfg.Output(), prime+"-*.apk"))
	if len(files) != 1 || len(apks) != 1 {
		t.Errorf("the current version's files must remain: %v %v", files, apks)
	}
}

func TestFailedInstallKeepsOlderFiles(t *testing.T) {
	rg := newRig(t)
	rg.cacheFetch = true
	rg.device(t, "TV", "10.0.0.6", prime)
	old := filepath.Join(rg.r.Cfg.Cache(), prime+"-5.0.0.apkm")
	_ = os.WriteFile(old, []byte("x"), 0o600)
	_ = rg.st.UpdateApp(prime, func(a *store.AppState) { a.CacheFiles = map[string]string{old: "5.0.0"} })
	rg.adb.installMsg[prime] = "Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]"
	rg.r.Run(context.Background(), Options{})
	if _, err := os.Stat(old); err != nil {
		t.Error("nothing may be deleted when the update did not succeed")
	}
}

func TestPatchingNeverStripsNativeLibraries(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "A", "10.0.0.1", prime)
	rg.device(t, "B", "10.0.0.2", prime)
	rg.adb.abis["10.0.0.2"] = []string{"arm64-v8a", "armeabi-v7a"}
	rg.r.Run(context.Background(), Options{})
	if len(rg.stripLibs) != 2 {
		t.Fatalf("patched %d times, want 2", len(rg.stripLibs))
	}
	for _, s := range rg.stripLibs {
		if len(s) != 0 {
			t.Errorf("--striplibs %v would drop architectures; the patched app must keep them all", s)
		}
	}
}

func writeAged(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestCachePruneNeverDropsCurrentBundlesHoweverManyApps(t *testing.T) {
	rg := newRig(t)
	cache := rg.r.Cfg.Cache()
	ancient := rg.now.Add(-400 * day)
	for i := range 10 { // far more than the old cap of 6, all untouched for over a year
		pkg := fmt.Sprintf("com.app%d", i)
		p := filepath.Join(cache, pkg+"-1.0.apkm")
		writeAged(t, p, ancient)
		_ = rg.st.UpdateApp(pkg, func(a *store.AppState) { a.CacheFiles = map[string]string{p: "1.0"} })
	}
	untrackedOld := filepath.Join(cache, "mystery-9-9.apkm")
	writeAged(t, untrackedOld, rg.now.Add(-40*day))
	untrackedNew := filepath.Join(cache, "fresh-1-0.apkm")
	writeAged(t, untrackedNew, rg.now.Add(-2*day))
	untrackedInUse := filepath.Join(cache, "pub_app-2-5-abcd1234.apkm") // old, but names an installed version
	writeAged(t, untrackedInUse, rg.now.Add(-90*day))
	_ = rg.st.SetInstall("dev", "pub.app", store.Install{APKVersion: "2.5"})

	rg.r.pruneCache()

	left, _ := filepath.Glob(filepath.Join(cache, "com.app*.apkm"))
	if len(left) != 10 {
		t.Errorf("%d of 10 current bundles left; none may be deleted for being old or numerous", len(left))
	}
	if _, err := os.Stat(untrackedOld); err == nil {
		t.Error("an unrecorded file untouched for over 30 days should go")
	}
	for _, kept := range []string{untrackedNew, untrackedInUse} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s should stay", filepath.Base(kept))
		}
	}
}

func TestDropOldKeepsNewerAndStillTargetedVersions(t *testing.T) {
	rg := newRig(t)
	cache := rg.r.Cfg.Cache()
	mk := func(name string) string { p := filepath.Join(cache, name); writeAged(t, p, rg.now); return p }
	older, newer, targeted := mk("a-1.apkm"), mk("a-9.apkm"), mk("a-5.apkm")
	_ = rg.st.UpdateApp(prime, func(a *store.AppState) {
		a.CacheFiles = map[string]string{older: "1.0", newer: "9.0", targeted: "5.0"}
	})
	// a second patch source still aims at 5.0
	rg.r.lists["other"] = patches.FromCLI("t", map[string][]string{prime: {"5.0"}}, map[string][]string{prime: {"5.0"}}, nil)

	rg.r.dropOld(prime, "3.0")

	if _, err := os.Stat(older); err == nil {
		t.Error("an older version nothing targets should be deleted")
	}
	for _, kept := range []string{newer, targeted} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s must stay", filepath.Base(kept))
		}
	}
}

func TestRolledBackTargetDowngradesByUninstalling(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.6", prime)
	_ = rg.st.SetInstall(d.ID, prime, store.Install{APKVersion: "99.0.0", PatchesVersion: "v0", PatchSource: defSrc})
	rg.adb.installMsg[prime] = "Failure [INSTALL_FAILED_VERSION_DOWNGRADE]"
	res := rg.r.Run(context.Background(), Options{})
	if len(res) == 0 || !res[0].OK || len(rg.adb.uninstalled) != 1 || len(rg.adb.installs) == 0 {
		t.Errorf("a rollback must uninstall and install the older build: %+v uninstalled %v", res, rg.adb.uninstalled)
	}
}

func TestRunReportsWhatItIsDoingPerDevice(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "Living room", "10.0.0.6", prime)
	var during string
	inner := rg.r.Deps.Patch
	rg.r.Deps.Patch = func(ctx context.Context, o morphe.Options) error {
		during = rg.r.Status().Steps["living-room"]
		return inner(ctx, o)
	}
	rg.r.Run(context.Background(), Options{})
	if !strings.HasPrefix(during, "Patching ") {
		t.Errorf("step while patching = %q", during)
	}
	if s := rg.r.Status(); s.Steps != nil {
		t.Errorf("steps should clear when the run ends: %v", s.Steps)
	}
}

func TestCanRollbackFollowsTheOptOutAndNetflix(t *testing.T) {
	no := false
	if !CanRollback(prime, store.Override{}) || CanRollback(prime, store.Override{AllowUninstall: &no}) || CanRollback(netflix, store.Override{}) {
		t.Error("rollback rule is wrong")
	}
}

// retryRig is a rig that goes through the connect sequence three times and never really waits.
func retryRig(t *testing.T) (rg *rig, slept *int) {
	t.Helper()
	rg, slept = newRig(t), new(int)
	rg.r.Cfg.ConnectAttempts, rg.r.Cfg.ConnectRetryWait = 3, time.Second
	rg.r.Sleep = func(context.Context, time.Duration) bool { *slept++; return true }
	return rg, slept
}

func TestAHiccupIsRetriedFromTheStartWithoutAnAlert(t *testing.T) {
	rg, slept := retryRig(t)
	d := rg.deviceWith(t, "TV", "10.0.0.6", store.AppChoice{Package: prime, Source: defSrc})
	_ = rg.r.Store.SetPort(d.ID, 41000)
	rg.adb.failFirst = 2
	for _, x := range rg.r.Run(context.Background(), Options{Manual: true}) {
		if (x.Alert && !x.OK) || strings.Contains(x.Message, "not reachable") {
			t.Fatalf("a TV that answers on the third try must not alert: %+v", x)
		}
	}
	if rg.adb.connects < 3 || *slept != 2 {
		t.Errorf("connects %d, sleeps %d", rg.adb.connects, *slept)
	}
	if rg.adb.resets != 1 {
		t.Errorf("the adb server is restarted before the last round, got %d", rg.adb.resets)
	}
}

func TestUnreachableAfterEveryRoundRestartsAdbAndKeepsThePort(t *testing.T) {
	rg, _ := retryRig(t)
	d := rg.deviceWith(t, "TV", "10.0.0.6", store.AppChoice{Package: prime, Source: defSrc})
	_ = rg.r.Store.SetPort(d.ID, 41000)
	rg.adb.down["10.0.0.6"] = true
	res := rg.r.Run(context.Background(), Options{Manual: true})
	if rg.adb.connects != 3 || rg.adb.resets != 1 {
		t.Errorf("connects %d, resets %d", rg.adb.connects, rg.adb.resets)
	}
	if len(res) == 0 || res[0].OK || !strings.Contains(res[0].Message, "after 3 tries") {
		t.Errorf("%+v", res)
	}
	if p := rg.r.Store.Port(d.ID); p != 41000 {
		t.Errorf("one failed run must not forget the right port, got %d", p)
	}
}

func TestLostPairingNeedsTwoRoundsInARow(t *testing.T) {
	rg, _ := retryRig(t)
	rg.deviceWith(t, "TV", "10.0.0.6", store.AppChoice{Package: prime, Source: defSrc})
	rg.adb.notPairedN = 1
	for _, x := range rg.r.Run(context.Background(), Options{Manual: true}) {
		if (x.Alert && !x.OK) || strings.Contains(x.Message, "no longer accepts") {
			t.Fatalf("one refusal followed by success is not a lost pairing: %+v", x)
		}
	}
	rg.adb.notPairedN, rg.adb.connects = 5, 0
	rg.r.Run(context.Background(), Options{Manual: true})
	rg.now = rg.now.Add(25 * time.Hour)
	rg.adb.notPairedN, rg.adb.connects = 5, 0
	res := rg.r.Run(context.Background(), Options{Manual: true})
	if rg.adb.connects != 2 || len(res) == 0 || !res[0].Alert || !strings.Contains(res[0].Message, "no longer accepts") {
		t.Errorf("connects %d: %+v", rg.adb.connects, res)
	}
}
