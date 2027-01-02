package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/morphe"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/sources"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

var (
	blocked  = &sources.FetchError{Attempts: []string{"apkmirror: blocked"}}
	tampered = &sources.FetchError{Attempts: []string{"signature: mismatch"}, Fatal: true}
)

func TestAProblemCountsAsReportedOnlyOnceTheMessageIsHandedOver(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", netflix, prime) // Prime Video is handled first
	rg.fetchErrFor = map[string]error{prime: tampered}
	marked := int64(-1)
	rg.atPatch(func(string) { marked = rg.fetchState(prime).LastFetchAlert }) // Netflix is being patched: a restart here...
	rg.r.Run(context.Background(), Options{})
	if marked != 0 {
		t.Fatal("...would lose the message: the failure is already marked as reported")
	}
	if len(rg.notes) != 1 || rg.fetchState(prime).LastFetchAlert == 0 {
		t.Fatalf("after the run: %v %+v", rg.notes, rg.fetchState(prime))
	}
}

func TestShuttingDownIsNotAFailure(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime, netflix)
	ctx, cancel := context.WithCancel(context.Background())
	inner := rg.r.Deps.Fetch
	rg.r.Deps.Fetch = func(c context.Context, a sources.App, sdk int) (*sources.Fetched, error) {
		cancel()
		_, _ = inner(c, a, sdk)
		return nil, c.Err()
	}
	rg.r.Run(ctx, Options{})
	if rg.fetchState(netflix).FetchFailures+rg.fetchState(prime).FetchFailures != 0 || rg.fetches != 1 {
		t.Fatalf("a restart counted as a failed download (%d fetches)", rg.fetches)
	}
}

func TestATamperedFileIsNewsEvenAfterAnOrdinaryFailureWasReported(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	for _, err := range []error{blocked, blocked, blocked, blocked, tampered, tampered, blocked} {
		rg.fetchErr = err
		rg.r.Run(context.Background(), Options{})
	}
	if len(rg.notes) != 2 || !strings.Contains(rg.notes[0], "cannot download") || !strings.Contains(rg.notes[1], "was refused") {
		t.Fatalf("notes = %q", rg.notes)
	}
}

func TestAMessageDoesNotRepeatOldProblems(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime, netflix)
	rg.fetchErrFor = map[string]error{prime: tampered}
	rg.r.Run(context.Background(), Options{})
	rg.fetchErrFor[netflix] = tampered
	rg.tags[defSrc] = "v9" // so that Netflix is built again
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 2 || strings.Contains(rg.notes[1], "Prime Video") || !strings.Contains(rg.notes[1], "Netflix") {
		t.Fatalf("notes = %q", rg.notes)
	}
}

func TestAPatcherThatCrashesGetsAFewTriesFirst(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	inner := rg.r.Deps.Patch
	rg.r.Deps.Patch = func(context.Context, morphe.Options) error { return errors.New("java: killed") }
	rg.r.Run(context.Background(), Options{})
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 0 {
		t.Fatalf("reported after two tries: %q", rg.notes)
	}
	rg.r.Deps.Patch = inner
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 0 || len(rg.installs()) != 1 {
		t.Fatalf("it recovered by itself, but: %q %v", rg.notes, rg.installs())
	}
}

// Whatever happened to a published file, a TV that still needs it must not be left asking for it.
func TestAPublishedFileThatIsGoneOrChangedIsBuiltAgain(t *testing.T) {
	for name, damage := range map[string]func(string) error{
		"gone":    os.Remove,
		"changed": func(p string) error { return os.WriteFile(p, []byte("another build"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			rg := newRig(t)
			d := rg.device(t, "TV", "10.0.0.6", prime)
			rg.r.Run(context.Background(), Options{})
			w, _ := rg.st.DesiredFor(d.ID, prime)
			rg.r.Run(context.Background(), Options{})
			if rg.patches != 1 {
				t.Fatalf("an intact file was built again (%d times)", rg.patches)
			}
			if err := damage(w.File); err != nil {
				t.Fatal(err)
			}
			rg.r.Run(context.Background(), Options{})
			w, _ = rg.st.DesiredFor(d.ID, prime)
			if sha, _, err := fileSHA(w.File); err != nil || sha != w.SHA256 {
				t.Fatalf("the TV is still told to take a file that is not there: %v", err)
			}
		})
	}
}

func TestRunNowReachesTheTVWithTheNewSetNotBeforeIt(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.8", prime, netflix)
	seq := func() int { a, _ := rg.st.Agent(d.ID); return a.RunSeq }
	during := -1
	rg.atPatch(func(string) { during = seq() })
	rg.r.Run(context.Background(), Options{Manual: true})
	if during != 0 {
		t.Fatal("a TV checking in during the build would use Run now up on its old apps")
	}
	if seq() != 1 {
		t.Fatalf("after the run: %d", seq())
	}
}

func TestACrashInARunIsReportedOnceAndTheNextRunWorks(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.8", prime)
	inner := rg.r.Deps.Patch
	rg.r.Deps.Patch = func(context.Context, morphe.Options) error { panic("bug") }
	rg.r.Run(context.Background(), Options{})
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 1 || rg.r.Status().Running {
		t.Fatalf("notes %q, running %v", rg.notes, rg.r.Status().Running)
	}
	if _, waiting := rg.st.Preparing(d.ID); waiting {
		t.Fatal("the TV is left waiting for a run that is gone")
	}
	rg.r.Deps.Patch = inner
	if res := rg.r.Run(context.Background(), Options{}); !res[0].OK || rg.st.App("crash").LastFetchAlert != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestAFullDiskIsReportedOnceAndOldPartFilesGo(t *testing.T) {
	rg := newRig(t)
	rg.now = time.Now()
	rg.device(t, "TV", "10.0.0.8", prime)
	old, fresh := filepath.Join(rg.r.Cfg.Cache(), "a.apkm.part"), filepath.Join(rg.r.Cfg.Cache(), "b.apkm.part")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chtimes(old, rg.now.Add(-2*day), rg.now.Add(-2*day))
	free, actual := uint64(500<<20), freeSpace
	freeSpace = func(string) (uint64, error) { return free, nil }
	defer func() { freeSpace = actual }()
	rg.r.Run(context.Background(), Options{})
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 1 || !strings.Contains(rg.notes[0], "500 MB") {
		t.Fatalf("notes = %q", rg.notes)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("an abandoned download was kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a download that may be going on was deleted")
	}
	free = 50 << 30
	rg.r.Run(context.Background(), Options{})
	free = 1 << 20
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 2 {
		t.Fatalf("a disk that filled up again was not reported: %q", rg.notes)
	}
}

func TestAMissingSigningKeyPausesUpdatesInsteadOfMakingANewOne(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.8", prime)
	key := rg.r.Cfg.Keystore()
	rg.atPatch(func(string) { // as the first build does
		_ = os.MkdirAll(filepath.Dir(key), 0o750)
		if _, err := os.Stat(key); err != nil {
			_ = os.WriteFile(key, []byte("a key"), 0o600)
		}
	})
	rg.r.Run(context.Background(), Options{})
	before, _ := rg.st.DesiredFor(d.ID, prime)
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	rg.tags[defSrc] = "v9"
	rg.r.Run(context.Background(), Options{})
	rg.r.Run(context.Background(), Options{})
	if after, _ := rg.st.DesiredFor(d.ID, prime); rg.patches != 1 || after != before {
		t.Fatal("apps were signed with a new key: every TV would uninstall them")
	}
	if len(rg.notes) != 1 || !strings.Contains(rg.notes[0], "signing key") {
		t.Fatalf("notes = %q", rg.notes)
	}
	if err := os.WriteFile(key, []byte("a key"), 0o600); err != nil { // restored
		t.Fatal(err)
	}
	if res := rg.r.Run(context.Background(), Options{}); !res[0].OK {
		t.Fatalf("%+v", res)
	}
}

func TestACrashDoesNotSwallowWhatTheRunHadFound(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime, netflix)
	rg.fetchErrFor = map[string]error{prime: tampered} // found first
	inner := rg.r.Deps.Patch
	rg.r.Deps.Patch = func(context.Context, morphe.Options) error { panic("bug") }
	rg.r.Run(context.Background(), Options{})
	rg.r.Deps.Patch = inner
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 2 || !strings.Contains(rg.notes[1], "was refused") {
		t.Fatalf("notes = %q", rg.notes)
	}
}

func TestEmptyingTheWorkFolderCostsNothingWhileTheTVsAreUpToDate(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Run(context.Background(), Options{})
	rg.tvTakes()
	w, _ := rg.st.DesiredFor(d.ID, prime)
	if err := os.Remove(w.File); err != nil {
		t.Fatal(err)
	}
	rg.r.Run(context.Background(), Options{})
	if rg.patches != 1 || rg.fetches != 1 {
		t.Fatalf("%d downloads and %d builds for a TV that has the app", rg.fetches, rg.patches)
	}
	// the app is removed on the TV: now it is needed again
	if err := rg.st.RemoveInstall(d.ID, prime); err != nil {
		t.Fatal(err)
	}
	rg.r.Run(context.Background(), Options{})
	if w, _ = rg.st.DesiredFor(d.ID, prime); !rg.r.intact(w) {
		t.Fatal("the TV needs the file and it was not built")
	}
}

func TestABuildBesideTheServerLeavesItsFilesAlone(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Run(context.Background(), Options{})
	w, _ := rg.st.DesiredFor(d.ID, prime)

	st, err := store.OpenReadOnly(filepath.Join(rg.r.Cfg.DataDir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := rg.r.Cfg
	cfg.Beside = true
	_ = cfg.Ensure()
	beside := New(cfg, st, rg.r.Deps, nil)
	rg.dex = "something else"
	for _, o := range []Options{{DryRun: true, Force: true}, {NoDevice: true, Force: true}} {
		if res := beside.Run(context.Background(), o); !res[0].OK {
			t.Fatalf("%+v", res)
		}
	}
	if sha, _, err := fileSHA(w.File); err != nil || sha != w.SHA256 {
		t.Fatalf("the file the TVs download was overwritten: %v", err)
	}
}

func TestAFailureThatMayPassIsMarkedAsSuch(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.sourceErr[defSrc] = errors.New("GitHub is away")
	got := make([]bool, 0, 4)
	for range 4 {
		got = append(got, rg.r.Run(context.Background(), Options{})[0].Retrying)
	}
	if fmt.Sprint(got) != "[true true false false]" || len(rg.notes) != 1 {
		t.Fatalf("retrying = %v, notes %q", got, rg.notes)
	}
}

func TestChangesOfTheSettingsStartOneRun(t *testing.T) {
	rg := newRig(t)
	rg.r.Cfg.Interval, rg.r.Settle = time.Hour, 150*time.Millisecond
	rg.device(t, "TV", "10.0.0.6", prime)
	var runs atomic.Int32
	orig := rg.r.Deps.Latest
	rg.r.Deps.Latest = func(ctx context.Context, src store.Source) (*patches.Release, error) {
		runs.Add(1)
		return orig(ctx, src)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { rg.r.Loop(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	until := func(n int32) {
		t.Helper()
		for range 300 {
			if runs.Load() >= n && !rg.r.Status().Running {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%d runs, expected %d", runs.Load(), n)
	}
	until(1)
	for range 5 { // five TVs, one after the other
		rg.r.Soon()
		time.Sleep(20 * time.Millisecond)
	}
	until(2)
	time.Sleep(300 * time.Millisecond)
	if n := runs.Load(); n != 2 {
		t.Fatalf("%d runs for one round of changes", n-1)
	}
	if at := rg.r.Status().NextAt; time.Until(at) < 50*time.Minute {
		t.Errorf("the next run is at %s", at)
	}
	// Run now for one TV in between does not use up the run that is due
	rg.r.Soon()
	time.Sleep(20 * time.Millisecond)
	rg.r.Trigger(Options{DeviceID: "tv", Manual: true})
	until(4)
}

func TestAFailureThatMayPassIsTriedAgainSoonAndNotCountedTwice(t *testing.T) {
	rg := newRig(t)
	rg.r.Cfg.Interval, rg.r.Retry = time.Hour, 30*time.Millisecond
	rg.device(t, "TV", "10.0.0.6", prime)
	var mu sync.Mutex
	away, tries := true, 0
	orig := rg.r.Deps.Fetch
	rg.r.Deps.Fetch = func(ctx context.Context, x sources.App, sdk int) (*sources.Fetched, error) {
		mu.Lock()
		defer mu.Unlock()
		tries++
		if away {
			return nil, &sources.FetchError{Attempts: []string{"apkmirror: a browser check"}, Blocked: true}
		}
		return orig(ctx, x, sdk)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { rg.r.Loop(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	until := func(what string, ok func() bool) {
		t.Helper()
		for range 300 {
			if ok() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(what)
	}
	until("it is not tried again", func() bool { mu.Lock(); defer mu.Unlock(); return tries >= 4 })
	if n := rg.fetchState(prime).FetchFailures; n != 1 {
		t.Errorf("four tries in one interval count as %d failures", n)
	}
	mu.Lock()
	away = false
	mu.Unlock()
	until("it did not recover", func() bool { _, ok := rg.st.DesiredFor("tv", prime); return ok })
	if len(rg.notes) != 0 {
		t.Errorf("messages about something that passed: %q", rg.notes)
	}
}

func TestEachCPUHasItsOwnCountOfFailedDownloads(t *testing.T) {
	rg := newRig(t)
	rg.abis["10.0.0.7"] = []string{"arm64-v8a", "armeabi-v7a"}
	rg.device(t, "Old", "10.0.0.6", prime)
	rg.device(t, "New", "10.0.0.7", prime)
	orig := rg.r.Deps.Fetch
	rg.r.Deps.Fetch = func(ctx context.Context, x sources.App, sdk int) (*sources.Fetched, error) {
		if x.ABIs[0] == "arm64-v8a" {
			return orig(ctx, x, sdk)
		}
		return nil, &sources.FetchError{Attempts: []string{"gone"}}
	}
	for range 3 {
		rg.r.Run(context.Background(), Options{})
	}
	if len(rg.notes) != 1 {
		t.Fatalf("one TV never gets the app and the other does: %d messages", len(rg.notes))
	}
}

// What a TV asks for and cannot have is built again, even if it has the app: it may be installing it anew.
func TestAFileATVAsksForInVainIsBuiltAgain(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Run(context.Background(), Options{})
	rg.tvTakes()
	w, _ := rg.st.DesiredFor(d.ID, prime)
	if !rg.r.Serve(w) {
		t.Fatal("the file is there")
	}
	if err := os.Remove(w.File); err != nil {
		t.Fatal(err)
	}
	if rg.r.Serve(w) {
		t.Fatal("the file is gone")
	}
	select {
	case <-rg.r.changed:
	default:
		t.Fatal("no run was asked for")
	}
	rg.r.Run(context.Background(), Options{Extra: true})
	if w, _ = rg.st.DesiredFor(d.ID, prime); !rg.r.Serve(w) {
		t.Fatal("it was not built again")
	}
	n := rg.patches
	rg.r.Run(context.Background(), Options{})
	if rg.patches != n {
		t.Error("and it is built once, not at every run")
	}
}

func TestWhatIsTriedAgain(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.r.Cfg.FailuresBeforeAlert = 1
	run := func() bool { rg.r.Run(context.Background(), Options{}); return rg.r.again }
	if run() {
		t.Error("nothing went wrong")
	}
	rg.sourceErr[defSrc] = errors.New("GitHub is away") // the cached bundle is used, and all apps are fine
	for range 2 {
		if !run() {
			t.Error("a repository that was away is asked again soon, reported or not")
		}
	}
	delete(rg.sourceErr, defSrc)
	rg.device(t, "Other", "10.0.0.7", netflix)
	rg.fetchErrFor = map[string]error{netflix: tampered}
	if run() {
		t.Error("a file with the wrong signature stays wrong")
	}
}

func TestTheOtherAppsFollowAsSoonAsAPKMirrorsPauseIsOver(t *testing.T) {
	rg := newRig(t)
	rg.r.Cfg.Interval, rg.r.Retry, rg.r.Settle = 6*time.Hour, 30*time.Minute, 0
	rg.device(t, "TV", "10.0.0.6", prime)
	var until atomic.Int64
	var tries atomic.Int32
	rg.r.Deps.PausedUntil = func() time.Time { return time.Unix(0, until.Load()) }
	rg.r.Deps.Fetch = func(context.Context, sources.App, int) (*sources.Fetched, error) {
		tries.Add(1)
		until.Store(time.Now().Add(20 * time.Millisecond).UnixNano()) // every run meets another pause
		return nil, &sources.FetchError{Attempts: []string{"x"}, Blocked: true}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { rg.r.Loop(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for range 300 {
		if tries.Load() > maxPauses && time.Until(rg.r.Status().NextAt) > time.Minute {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n, in := tries.Load(), time.Until(rg.r.Status().NextAt); n != maxPauses+1 || in < 29*time.Minute {
		t.Errorf("%d tries, the next in %s: it follows the pauses, but not for ever", n, in)
	}
}

// Waiting does not help, so it is said at the first try and not tried again within the interval.
func TestAnAppOnlyOnGooglePlayIsReportedAtOnce(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	rg.fetchErrFor = map[string]error{prime: &sources.FetchError{Attempts: []string{"x"}, PlayStore: true}}
	for range 3 {
		rg.r.Run(context.Background(), Options{})
		if rg.r.again {
			t.Error("it is tried again soon")
		}
		if len(rg.notes) != 1 || !strings.Contains(rg.notes[0], "Add the file") { // after the first run, and no more after the others
			t.Fatalf("one message that says what to do: %q", rg.notes)
		}
	}
	rg.fetchErrFor[prime] = &sources.FetchError{Attempts: []string{"paused"}, Blocked: true}
	rg.r.Run(context.Background(), Options{})
	if got := rg.r.Status().Results[0].Get; got != "https://play.google.com/store/apps/details?id="+prime {
		t.Errorf("the link leads to %q", got)
	}
	if got := rg.fetchState(prime).LastFetchError; got != sources.ErrPlayStore.Error() {
		t.Errorf("recorded as %q", got)
	}
}

// What was found out about one version says nothing about the next.
func TestPlayStoreIsAboutOneVersion(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.6", prime)
	away := map[string]error{prime: &sources.FetchError{Attempts: []string{"x"}, Blocked: true}}
	rg.fetchErrFor = away
	_ = rg.st.UpdateApp(rg.fetchKey(prime), func(a *store.AppState) {
		a.FetchFailures, a.LastFetchError, a.PlayStoreOnly = 1, sources.ErrPlayStore.Error(), "an older one"
	})
	rg.r.Run(context.Background(), Options{})
	if res := rg.r.Status().Results[0]; !rg.r.again || strings.Contains(res.Get, "play.google") || rg.fetchState(prime).LastFetchError != sources.TurnedAway {
		t.Errorf("again %v: %+v", rg.r.again, res)
	}
}

func TestWhenTheNextRunIs(t *testing.T) {
	rg := newRig(t)
	rg.r.Cfg.Interval, rg.r.Retry, rg.r.Settle = 6*time.Hour, 30*time.Minute, 0
	rg.device(t, "TV", "10.0.0.6", prime)
	var tries atomic.Int32
	rg.r.Deps.Fetch = func(context.Context, sources.App, int) (*sources.Fetched, error) {
		tries.Add(1)
		return nil, &sources.FetchError{Attempts: []string{"x"}, Blocked: true}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { rg.r.Loop(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	wait := func(runs int32) {
		t.Helper()
		for range 300 {
			if tries.Load() >= runs && !rg.r.Status().Running && time.Until(rg.r.Status().NextAt) > time.Minute {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("run %d did not happen", runs)
	}
	wait(1)
	for i := range int32(3) { // saving while it fails does not push the retry away
		rg.r.Soon()
		wait(i + 2)
	}
	if in := time.Until(rg.r.Status().NextAt); in > 31*time.Minute {
		t.Errorf("the next try is in %s", in)
	}
}
