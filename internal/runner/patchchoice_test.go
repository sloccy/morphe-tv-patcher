package runner

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/apk/apktest"
	"github.com/sloccy/morphe-tv-patcher/internal/morphe"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

// choiceAPKs makes the fake patcher build a different app for each patch choice, as the real one does.
func (rg *rig) choiceAPKs() {
	rg.apkBody = func(o morphe.Options) []byte {
		return apktest.SignedAPK(map[string][]byte{
			"AndroidManifest.xml": []byte("manifest"),
			"classes.dex":         []byte("on:" + strings.Join(o.Enable, ",") + " off:" + strings.Join(o.Disable, ",")),
		}, rg.cert)
	}
}

// a default patch of Prime Video in the test bundle
func (rg *rig) aDefaultPatch(t *testing.T, pkg string) string {
	t.Helper()
	ld := rg.r.loadSource(context.Background(), rg.st.Settings().Sources[0])
	app, _ := ld.list.App(pkg)
	for _, p := range app.Patches {
		if p.Default {
			return p.Name
		}
	}
	t.Fatalf("%s has no default patch in the test bundle", pkg)
	return ""
}

func TestChangingThePatchChoiceRebuildsForATVThatAlreadyHasTheApp(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	d := rg.device(t, "TV", "10.0.0.8", prime)
	rg.r.Run(context.Background(), Options{})
	before, _ := rg.st.DesiredFor(d.ID, prime)
	rg.tvTakes()

	if err := rg.st.SetPatchChoice(prime, nil, []string{rg.aDefaultPatch(t, prime)}); err != nil {
		t.Fatal(err)
	}
	rg.r.Run(context.Background(), Options{})
	after, _ := rg.st.DesiredFor(d.ID, prime)
	if after.ContentID == before.ContentID {
		t.Fatal("the patch choice was saved, the run finished, and the TV is still wanted the old build")
	}
}

// bundle replaces what the default source's bundle says its patches are for Prime Video.
func (rg *rig) bundle(t *testing.T, release string, own ...patches.Patch) {
	t.Helper()
	data, err := os.ReadFile("../patches/testdata/patches-list.json")
	if err != nil {
		t.Fatal(err)
	}
	l, err := patches.ParseList(data)
	if err != nil {
		t.Fatal(err)
	}
	l.SetPatches(map[string][]patches.Patch{prime: own}, nil)
	rg.sourceLists[defSrc] = l
	rg.tags[defSrc] = release
}

func (rg *rig) recordArgs() *[]morphe.Options {
	var got []morphe.Options
	inner := rg.r.Deps.Patch
	rg.r.Deps.Patch = func(ctx context.Context, o morphe.Options) error {
		got = append(got, o)
		return inner(ctx, o)
	}
	return &got
}

var (
	ads   = patches.Patch{Name: "Remove ads", Default: true}
	extra = patches.Patch{Name: "Extra"}
)

func TestANewDefaultPatchGoesInOnTopOfASavedChoice(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	rg.bundle(t, "v1", ads, extra)
	rg.device(t, "TV", "10.0.0.8", prime)
	_ = rg.st.SetPatchChoice(prime, []string{"Extra"}, nil)
	args := rg.recordArgs()
	rg.r.Run(context.Background(), Options{})

	rg.bundle(t, "v2", ads, extra, patches.Patch{Name: "Brand new", Default: true})
	rg.r.Run(context.Background(), Options{})
	last := (*args)[len(*args)-1]
	// nothing is said about the new patch, which is what leaves it on; the saved one is still asked for
	if !slices.Equal(last.Enable, []string{"Extra"}) || len(last.Disable) != 0 {
		t.Fatalf("enable %v disable %v", last.Enable, last.Disable)
	}
}

func TestPatchesThatAreGoneNeverReachThePatcher(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	rg.bundle(t, "v1", ads, extra)
	rg.device(t, "TV", "10.0.0.8", prime)
	_ = rg.st.SetPatchChoice(prime, []string{"Extra", "Deleted long ago"}, []string{"Also gone"})
	args := rg.recordArgs()
	rg.r.Run(context.Background(), Options{})
	if len(*args) != 1 || !slices.Equal((*args)[0].Enable, []string{"Extra"}) || len((*args)[0].Disable) != 0 {
		t.Fatalf("%+v", *args)
	}
	// and the choice itself is kept, so a patch that comes back is applied again
	if ov := rg.st.Override(prime); len(ov.Enable) != 2 || len(ov.Disable) != 1 {
		t.Fatalf("the saved choice was changed: %+v", ov)
	}
}

func TestADemotedDefaultFollowsUpstream(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	rg.bundle(t, "v1", ads, extra)
	rg.device(t, "TV", "10.0.0.8", prime)
	_ = rg.st.SetPatchChoice(prime, nil, []string{"Remove ads"})
	args := rg.recordArgs()
	rg.r.Run(context.Background(), Options{})
	rg.bundle(t, "v2", patches.Patch{Name: "Remove ads"}, extra)
	rg.r.Run(context.Background(), Options{})
	if len(*args) != 2 || !slices.Equal((*args)[0].Disable, []string{"Remove ads"}) {
		t.Fatalf("%+v", *args)
	}
	if last := (*args)[1]; len(last.Enable)+len(last.Disable) != 0 {
		t.Fatalf("an off-by-default patch needs no arguments: %+v", last)
	}
}

func TestAChoiceThatChangesNothingInThisBundleDoesNotRebuild(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	rg.bundle(t, "v1", ads, extra)
	rg.device(t, "TV", "10.0.0.8", prime)
	rg.r.Run(context.Background(), Options{})
	rg.tvTakes()
	_ = rg.st.SetPatchChoice(prime, []string{"Deleted long ago"}, nil)
	rg.fetches, rg.patches = 0, 0
	rg.r.Run(context.Background(), Options{})
	if rg.fetches != 0 || rg.patches != 0 {
		t.Fatalf("%d fetches, %d patch runs", rg.fetches, rg.patches)
	}
}

// set gives devices an app set with Prime Video and, optionally, its own patch choice.
func (rg *rig) set(t *testing.T, name string, choice *store.PatchChoice, devs ...store.Device) store.AppSet {
	t.Helper()
	ids := make([]string, 0, len(devs))
	for _, d := range devs {
		ids = append(ids, d.ID)
	}
	var m map[string]*store.PatchChoice
	if choice != nil {
		m = map[string]*store.PatchChoice{prime: choice}
	}
	s, err := rg.st.AddSetPatches(name, []store.AppChoice{{Package: prime, Source: defSrc}}, ids, m)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEachSetGetsItsOwnBuild(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	rg.bundle(t, "v1", ads, extra)
	a, b, c := rg.device(t, "A", "10.0.0.1"), rg.device(t, "B", "10.0.0.2"), rg.device(t, "C", "10.0.0.3")
	rg.set(t, "Plain", nil, a)
	rg.set(t, "Kids", &store.PatchChoice{Disable: []string{"Remove ads"}}, b)
	rg.set(t, "Power", &store.PatchChoice{Enable: []string{"Extra"}}, c)
	_ = rg.st.SetPatchChoice(prime, []string{"Extra"}, nil) // the default choice, which Plain uses
	rg.r.Run(context.Background(), Options{})

	wa, _ := rg.st.DesiredFor(a.ID, prime)
	wb, _ := rg.st.DesiredFor(b.ID, prime)
	wc, _ := rg.st.DesiredFor(c.ID, prime)
	if wa.ContentID == "" || wb.ContentID == "" || wa.ContentID == wb.ContentID || wa.File == wb.File {
		t.Fatalf("two choices must be two builds: %+v / %+v", wa, wb)
	}
	if wa.ContentID != wc.ContentID || wa.File != wc.File {
		t.Fatalf("the same choice reached two ways must be one build: %+v / %+v", wa, wc)
	}
	// both files are really there and are what was recorded
	for _, w := range []store.Desired{wa, wb} {
		sha, _, err := fileSHA(w.File)
		if err != nil || sha != w.SHA256 {
			t.Fatalf("%s: %v", w.File, err)
		}
	}
	// and a second run has nothing to do
	rg.fetches, rg.patches = 0, 0
	rg.r.Run(context.Background(), Options{})
	if rg.fetches != 0 || rg.patches != 0 {
		t.Fatalf("the sets rebuild each other's app: %d fetches, %d patch runs", rg.fetches, rg.patches)
	}
}

func TestMovingATVToASetWithAnotherChoiceRebuildsItAndOnlyIt(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	rg.bundle(t, "v1", ads, extra)
	a, b := rg.device(t, "A", "10.0.0.1"), rg.device(t, "B", "10.0.0.2")
	rg.set(t, "Plain", nil, a, b)
	kids := rg.set(t, "Kids", &store.PatchChoice{Disable: []string{"Remove ads"}})
	rg.r.Run(context.Background(), Options{})
	rg.tvTakes()
	rg.mark()
	if err := rg.st.SetDeviceSets(b.ID, []string{kids.ID}); err != nil {
		t.Fatal(err)
	}
	rg.r.Run(context.Background(), Options{})
	if got := rg.installs(); !slices.Equal(got, []string{b.ID + "/" + prime}) {
		t.Fatalf("changed builds: %v", got)
	}
}

func TestManyChoicesDoNotPruneEachOthersUnpublishedBuilds(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	own := make([]patches.Patch, 0, 6)
	for i := range 6 {
		own = append(own, patches.Patch{Name: fmt.Sprintf("opt%d", i)})
	}
	rg.bundle(t, "v1", own...)
	devs := make([]store.Device, 0, 6)
	for i := range 6 {
		d := rg.device(t, fmt.Sprintf("TV%d", i), fmt.Sprintf("10.0.1.%d", i+1))
		rg.set(t, fmt.Sprintf("S%d", i), &store.PatchChoice{Enable: []string{own[i].Name}}, d)
		// a second app that sorts last keeps every TV's set unpublished until all six builds exist
		if err := rg.st.SetApps(d.ID, []store.AppChoice{{Package: netflix, Source: defSrc}}); err != nil {
			t.Fatal(err)
		}
		devs = append(devs, d)
	}
	rg.r.Run(context.Background(), Options{})
	for _, d := range devs {
		w, ok := rg.st.DesiredFor(d.ID, prime)
		if _, err := os.Stat(w.File); !ok || err != nil {
			t.Fatalf("%s is wanted a file that was cleaned up: %v %v", d.Name, ok, err)
		}
	}
}

// failPatches makes the fake patcher fail whenever one of these patches would be applied by request.
func (rg *rig) failPatches(names ...string) {
	inner := rg.r.Deps.Patch
	rg.r.Deps.Patch = func(ctx context.Context, o morphe.Options) error {
		var failed []string
		for _, n := range names {
			if !slices.Contains(o.Disable, n) && (slices.Contains(o.Enable, n) || n == ads.Name) {
				failed = append(failed, n)
			}
		}
		if len(failed) > 0 {
			rg.patches++
			return &morphe.PatchError{Failed: failed, Detail: strings.Join(failed, ", ")}
		}
		return inner(ctx, o)
	}
}

func TestAnOptionalPatchThatFailsIsLeftOutAndSaidOnce(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	rg.bundle(t, "v1", ads, extra)
	d := rg.device(t, "TV", "10.0.0.8", prime)
	_ = rg.st.SetPatchChoice(prime, []string{"Extra"}, nil)
	rg.failPatches("Extra")

	res := rg.r.Run(context.Background(), Options{})
	if _, ok := rg.st.DesiredFor(d.ID, prime); !ok {
		t.Fatalf("the app was not built without the failing patch: %+v", res)
	}
	if rg.patches != 2 {
		t.Fatalf("patched %d times, want the failure and one retry", rg.patches)
	}
	if len(rg.notes) != 1 || !strings.Contains(rg.notes[0], "Extra failed") || !strings.Contains(rg.notes[0], "built without it") {
		t.Fatalf("notes %v", rg.notes)
	}
	if ov := rg.st.Override(prime); !slices.Equal(ov.Enable, []string{"Extra"}) {
		t.Fatalf("the saved choice was changed: %+v", ov)
	}
	rg.r.Run(context.Background(), Options{})
	if rg.patches != 2 || len(rg.notes) != 1 {
		t.Fatalf("it is retried or repeated with nothing new: %d patch runs, notes %v", rg.patches, rg.notes)
	}
}

func TestADefaultPatchThatFailsIsNotLeftOutAndIsReportedOnce(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	rg.bundle(t, "v1", ads, extra)
	d := rg.device(t, "TV", "10.0.0.8", prime)
	_ = rg.st.SetPatchChoice(prime, []string{"Extra"}, nil)
	ok := rg.r.Deps.Patch
	rg.failPatches("Extra", "Remove ads") // one of the two is a default

	for range 5 {
		rg.r.Run(context.Background(), Options{})
		rg.now = rg.now.Add(6 * time.Hour)
	}
	if _, has := rg.st.DesiredFor(d.ID, prime); has {
		t.Fatal("an app whose default patch fails must not be published")
	}
	if rg.patches != 5 {
		t.Fatalf("patched %d times, want one try per run and no retry without patches", rg.patches)
	}
	if len(rg.notes) != 1 {
		t.Fatalf("the same failure was sent %d times: %v", len(rg.notes), rg.notes)
	}
	rg.r.Deps.Patch = ok
	rg.r.Run(context.Background(), Options{})
	rg.failPatches("Remove ads")
	rg.tags[defSrc] = "v3"
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 2 {
		t.Fatalf("a failure that came back after it had cleared must be reported: %v", rg.notes)
	}
}

func TestAnAppItsSourceDropsIsReportedOnce(t *testing.T) {
	rg := newRig(t)
	rg.device(t, "TV", "10.0.0.8", prime)
	rg.r.Run(context.Background(), Options{})
	rg.tags[defSrc] = "v2"
	rg.sourceLists[defSrc] = patches.FromCLI("v2", nil, map[string][]string{netflix: {"1.0"}}, nil)
	for range 8 {
		rg.r.Run(context.Background(), Options{})
		rg.now = rg.now.Add(6 * time.Hour)
	}
	if len(rg.notes) != 1 || !strings.Contains(rg.notes[0], "no longer supported by o/default") {
		t.Fatalf("notes %v", rg.notes)
	}
}

func TestAppsOfARemovedSourceStillInASetFailCleanly(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.8")
	rg.set(t, "Streaming", nil, d)
	if _, err := rg.st.RemoveSource(defSrc); err != nil {
		t.Fatal(err)
	}
	res := rg.r.Run(context.Background(), Options{})
	if len(res) != 1 || res[0].OK || !strings.Contains(res[0].Message, "removed") {
		t.Fatalf("%+v", res)
	}
}

func TestAnUpdateATVSitsOnIsReportedOnce(t *testing.T) {
	rg := newRig(t)
	rg.r.Cfg.AgentStaleAfter = 7 * day
	d := rg.device(t, "TV", "10.0.0.8", prime)
	checkIn := func() {
		_ = rg.st.UpdateAgent(d.ID, func(a *store.Agent) {
			a.LastSeen = rg.now.Format(time.RFC3339)
			a.ReconnectedAt = ""
		})
	}
	rg.r.Run(context.Background(), Options{}) // publishes
	rg.r.Run(context.Background(), Options{}) // first sees it waiting
	rg.now = rg.now.Add(6 * day)
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 0 {
		t.Fatalf("too early: %v", rg.notes)
	}
	rg.now = rg.now.Add(2 * day)
	checkIn() // this TV is online and checking in; only the update is pending
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 1 || !strings.Contains(rg.notes[0], "waiting for over 7 days") {
		t.Fatalf("notes %v", rg.notes)
	}
	rg.now = rg.now.Add(30 * day)
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 1 {
		t.Fatalf("repeated: %v", rg.notes)
	}
	// it catches up, and a later update starts a new clock
	rg.tvTakes()
	checkIn() // the TV is online again and catches up
	rg.r.Run(context.Background(), Options{})
	rg.dex = "another"
	rg.choiceAPKs()
	rg.tags[defSrc] = "v9"
	_ = rg.st.SetPatchChoice(prime, nil, []string{rg.aDefaultPatch(t, prime)})
	rg.r.Run(context.Background(), Options{})
	rg.r.Run(context.Background(), Options{})
	rg.now = rg.now.Add(8 * day)
	checkIn() // the later update is still pending on an online TV
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 2 {
		t.Fatalf("a second long wait was not reported: %v", rg.notes)
	}
}

func TestStaleAlertPausesWhileOfflineAndRestartsOnReconnect(t *testing.T) {
	rg := newRig(t)
	rg.r.Cfg.AgentStaleAfter = 7 * day
	d := rg.device(t, "TV", "10.0.0.8", prime)
	rg.r.Run(context.Background(), Options{}) // publish
	rg.r.Run(context.Background(), Options{}) // start the waiting clock
	checkIn := func() {
		_ = rg.st.UpdateAgent(d.ID, func(a *store.Agent) {
			a.LastSeen = rg.now.Format(time.RFC3339)
			a.ReconnectedAt = ""
		})
	}
	checkIn()
	rg.now = rg.now.Add(6 * day)
	checkIn()                    // the TV was online for the first six days
	rg.now = rg.now.Add(2 * day) // then away for two days; the total wait is now eight days
	rg.r.Run(context.Background(), Options{})
	rg.r.Run(context.Background(), Options{}) // the same offline condition must not produce another alert
	if len(rg.notes) != 0 {
		t.Fatalf("stale alert while the TV is offline: %v", rg.notes)
	}
	// A real check-in records this marker; the runner must consume it once and restart each wait.
	_ = rg.st.UpdateAgent(d.ID, func(a *store.Agent) {
		a.LastSeen = rg.now.Format(time.RFC3339)
		a.ReconnectedAt = rg.now.Format(time.RFC3339)
	})
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 0 {
		t.Fatalf("stale alert immediately after reconnect: %v", rg.notes)
	}
	// After a new week of recent check-ins, the new wait may alert once.
	rg.now = rg.now.Add(8 * day)
	checkIn()
	rg.r.Run(context.Background(), Options{})
	if len(rg.notes) != 1 || !strings.Contains(rg.notes[0], "waiting for over 7 days") {
		t.Fatalf("new waiting clock did not alert once: %v", rg.notes)
	}
}

func TestATVThatIsUpToDateIsNeverStale(t *testing.T) {
	rg := newRig(t)
	rg.r.Cfg.AgentStaleAfter = 7 * day
	rg.device(t, "TV", "10.0.0.8", prime)
	rg.r.Run(context.Background(), Options{})
	rg.tvTakes()
	for range 5 {
		rg.now = rg.now.Add(10 * day)
		rg.r.Run(context.Background(), Options{})
	}
	if len(rg.notes) != 0 {
		t.Fatalf("notes %v", rg.notes)
	}
}

func TestTwoOptionalPatchesThatFailAreBothLeftOut(t *testing.T) {
	rg := newRig(t)
	rg.choiceAPKs()
	rg.bundle(t, "v1", ads, extra, patches.Patch{Name: "Second"})
	d := rg.device(t, "TV", "10.0.0.8", prime)
	_ = rg.st.SetPatchChoice(prime, []string{"Extra", "Second"}, nil)
	inner := rg.r.Deps.Patch
	rg.r.Deps.Patch = func(ctx context.Context, o morphe.Options) error {
		for _, n := range []string{"Extra", "Second"} { // like Morphe, it stops at the first one that fails
			if slices.Contains(o.Enable, n) {
				rg.patches++
				return &morphe.PatchError{Failed: []string{n}, Detail: n}
			}
		}
		return inner(ctx, o)
	}
	res := rg.r.Run(context.Background(), Options{})
	if _, ok := rg.st.DesiredFor(d.ID, prime); !ok {
		t.Fatalf("not built: %+v", res)
	}
	if rg.patches != 3 || len(rg.notes) != 1 || !strings.Contains(rg.notes[0], "Extra, Second failed") {
		t.Fatalf("%d patch runs, notes %v", rg.patches, rg.notes)
	}
}

// A TV that takes every new build, each a day or two after it is offered, is never "behind for a week":
// the wait starts over each time it catches up.
func TestATVThatKeepsUpWithNewBuildsIsNeverStale(t *testing.T) {
	rg := newRig(t)
	rg.r.Cfg.AgentStaleAfter = 7 * day
	rg.device(t, "TV", "10.0.0.8", prime)
	build := 0
	rg.apkBody = func(morphe.Options) []byte { // every patches release changes what the app installs
		return apktest.SignedAPK(map[string][]byte{"AndroidManifest.xml": []byte("manifest"),
			"classes.dex": []byte(fmt.Sprintf("build %d", build))}, rg.cert)
	}
	for i := range 8 {
		build = i
		rg.bundle(t, fmt.Sprintf("v%d", i), patches.Patch{Name: fmt.Sprintf("P%d", i)})
		rg.r.Run(context.Background(), Options{})
		rg.now = rg.now.Add(2 * day)
		rg.r.Run(context.Background(), Options{}) // the TV has not taken it yet: the wait starts
		rg.tvTakes()
		rg.now = rg.now.Add(time.Hour)
		rg.r.Run(context.Background(), Options{}) // it has: the wait is over
	}
	if len(rg.notes) != 0 {
		t.Fatalf("notes %v", rg.notes)
	}
}
