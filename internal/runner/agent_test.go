package runner

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sloccy/morphe-tv-patcher/internal/apk/apktest"
	"github.com/sloccy/morphe-tv-patcher/internal/morphe"
	"github.com/sloccy/morphe-tv-patcher/internal/sources"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

// pairAgent gives a device the TV Patcher app, the way approving it on the page does.
func (rg *rig) pairAgent(t *testing.T, d store.Device, abis ...string) {
	t.Helper()
	e, _, err := rg.st.NewEnrollment(d.Name, "TV", d.Host, abis, 34, rg.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rg.st.ApproveEnrollment(e.ID, e.Code, d.ID, "", rg.now); err != nil {
		t.Fatal(err)
	}
}

func TestAnAgentTVIsNeverConnectedToAndGetsAWantedBuild(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	d := rg.device(t, "TV", "10.0.0.8", prime)

	res := rg.r.Run(context.Background(), Options{})
	w, ok := rg.st.DesiredFor(d.ID, prime)
	if !ok || w.ContentID == "" || w.SHA256 == "" || w.Size == 0 || w.PatchesVersion != tag {
		t.Fatalf("wanted = %+v %v", w, ok)
	}
	if len(res) != 1 || !res[0].OK || !strings.Contains(res[0].Message, "ready for the TV") || res[0].Alert {
		t.Fatalf("results = %+v", res)
	}
	if _, ok := rg.st.Install(d.ID, prime); ok {
		t.Fatal("the install record is written when the TV reports the app, not when it is queued")
	}

	// nothing changed: no download, no patching, and it says the TV has yet to take it
	rg.fetches, rg.patches = 0, 0
	res = rg.r.Run(context.Background(), Options{})
	if rg.fetches != 0 || rg.patches != 0 || !strings.Contains(res[0].Message, "queued for the TV") {
		t.Fatalf("%d %d %+v", rg.fetches, rg.patches, res)
	}

	// the TV reports it has the build
	_ = rg.st.SetInstall(d.ID, prime, store.Install{APKVersion: w.APKVersion, PatchesVersion: w.PatchesVersion,
		PatchSource: w.PatchSource, ContentID: w.ContentID})
	res = rg.r.Run(context.Background(), Options{})
	if !strings.Contains(res[0].Message, "up to date") {
		t.Fatalf("results = %+v", res)
	}
}

func TestANewReleaseThatChangesNothingKeepsTheTVsApp(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	d := rg.device(t, "TV", "10.0.0.8", prime)
	rg.r.Run(context.Background(), Options{})
	w, _ := rg.st.DesiredFor(d.ID, prime)
	_ = rg.st.SetInstall(d.ID, prime, store.Install{APKVersion: w.APKVersion, PatchesVersion: w.PatchesVersion,
		PatchSource: w.PatchSource, ContentID: w.ContentID})

	rg.tags[defSrc] = "v9" // a new release; the fake patcher builds the same app
	res := rg.r.Run(context.Background(), Options{})
	if len(res) != 1 || !strings.Contains(res[0].Message, "change nothing") || res[0].Changed {
		t.Fatalf("results = %+v", res)
	}
	if in, _ := rg.st.Install(d.ID, prime); in.PatchesVersion != "v9" {
		t.Fatalf("the record should follow the release: %+v", in)
	}

	rg.dex = "dex two" // now the build really differs
	rg.tags[defSrc] = "v10"
	res = rg.r.Run(context.Background(), Options{})
	if !res[0].Changed || !strings.Contains(res[0].Message, "ready for the TV") {
		t.Fatalf("results = %+v", res)
	}
	if now, _ := rg.st.DesiredFor(d.ID, prime); now.ContentID == w.ContentID || now.PatchesVersion != "v10" {
		t.Fatalf("wanted was not replaced: %+v", now)
	}
}

func TestRunNowAndForceTellTheAgent(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	d := rg.device(t, "TV", "10.0.0.8", prime)
	rg.r.Run(context.Background(), Options{})
	if a, _ := rg.st.Agent(d.ID); a.RunSeq != 0 {
		t.Fatalf("a scheduled run must not ask the TV to skip its idle check: %+v", a)
	}
	rg.r.Run(context.Background(), Options{Manual: true})
	if a, _ := rg.st.Agent(d.ID); a.RunSeq != 1 {
		t.Fatalf("Run now = %+v", a)
	}
	rg.r.Run(context.Background(), Options{Manual: true, Force: true})
	w, _ := rg.st.DesiredFor(d.ID, prime)
	if a, _ := rg.st.Agent(d.ID); a.RunSeq != 2 || w.ForceSeq != 1 {
		t.Fatalf("force: agent %+v wanted %+v", a, w)
	}
}

func TestDroppingAnAppForgetsItsWantedBuildButTheFileSurvivesUntilTaken(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	d := rg.device(t, "TV", "10.0.0.8", prime)
	rg.r.Run(context.Background(), Options{})
	w, _ := rg.st.DesiredFor(d.ID, prime)
	if !rg.st.DesiredFiles()[w.File] {
		t.Fatal("the file a TV still has to download must be protected from clean-up")
	}
	_ = rg.st.SetApps(d.ID, nil)
	rg.r.Run(context.Background(), Options{})
	if _, ok := rg.st.DesiredFor(d.ID, prime); ok {
		t.Fatal("a build the TV no longer gets is still wanted")
	}
}

// atPatch runs f every time the fake patcher starts building an app, with the package it is building.
func (rg *rig) atPatch(f func(pkg string)) {
	inner := rg.apkBody
	rg.apkBody = func(o morphe.Options) []byte {
		f(strings.SplitN(filepath.Base(o.Out), "-", 2)[0])
		return inner(o)
	}
}

func TestATVIsHandedItsWholeSetAtOnceNotOneAppAtATime(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	d := rg.device(t, "TV", "10.0.0.8", prime, netflix)

	var seen []int
	var prep []store.Prep
	rg.atPatch(func(string) {
		seen = append(seen, len(rg.st.Desired(d.ID)))
		p, _ := rg.st.Preparing(d.ID)
		prep = append(prep, p)
	})
	rg.r.Run(context.Background(), Options{})

	if len(seen) != 2 {
		t.Fatalf("patched %d times, want 2", len(seen))
	}
	for i, n := range seen {
		if n != 0 {
			t.Fatalf("while building app %d the TV already had %d wanted builds: it must get them together", i+1, n)
		}
		if prep[i].Total != 2 {
			t.Fatalf("while building, the TV is told %+v", prep[i])
		}
	}
	if prep[1].Done != 1 {
		t.Fatalf("the second app is built after one is done, got %+v", prep[1])
	}
	if got := rg.st.Desired(d.ID); len(got) != 2 {
		t.Fatalf("after the run the TV wants %d builds, want both", len(got))
	}
	if _, ok := rg.st.Preparing(d.ID); ok {
		t.Fatal("the TV is still told the server is preparing after the run")
	}
}

func TestAFailedAppDoesNotHoldBackTheOthersAndKeepsItsPreviousBuild(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	d := rg.device(t, "TV", "10.0.0.8", prime, netflix)
	_ = rg.st.SetDesired(d.ID, netflix, store.Desired{APKVersion: "old-version", ContentID: "1:old", File: "/old.apk", SHA256: "aa"})
	rg.fetchErrFor = map[string]error{netflix: &sources.FetchError{Attempts: []string{"apkmirror: blocked"}}}

	res := rg.r.Run(context.Background(), Options{})
	if w, ok := rg.st.DesiredFor(d.ID, prime); !ok || w.PatchesVersion != tag {
		t.Fatalf("the app that built was not published: %+v %v", w, ok)
	}
	if w, _ := rg.st.DesiredFor(d.ID, netflix); w.APKVersion != "old-version" {
		t.Fatalf("an app that failed must keep what the TV was told before: %+v", w)
	}
	failed := false
	for _, r := range res {
		failed = failed || (!r.OK && r.Package == netflix)
	}
	if !failed {
		t.Fatalf("the failure is not reported: %+v", res)
	}
}

func TestEachTVIsPublishedWhenItsOwnLastAppIsDone(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	a := rg.device(t, "A", "10.0.0.8", prime)          // one app
	b := rg.device(t, "B", "10.0.0.9", prime, netflix) // two

	var aWhenNetflixBuilds, bWhenNetflixBuilds int
	rg.atPatch(func(pkg string) {
		if pkg == netflix {
			aWhenNetflixBuilds = len(rg.st.Desired(a.ID))
			bWhenNetflixBuilds = len(rg.st.Desired(b.ID))
		}
	})
	rg.r.Run(context.Background(), Options{})
	if aWhenNetflixBuilds != 1 {
		t.Fatalf("A has only the one app and should not wait for B's second: it had %d", aWhenNetflixBuilds)
	}
	if bWhenNetflixBuilds != 0 {
		t.Fatalf("B was handed %d builds before its set was complete", bWhenNetflixBuilds)
	}
	if len(rg.st.Desired(b.ID)) != 2 {
		t.Fatal("B did not get both apps in the end")
	}
}

func TestNoTVIsLeftWaitingWhenEveryPatchSourceFails(t *testing.T) {
	rg := newRig(t)
	rg.realAPKs()
	d := rg.device(t, "TV", "10.0.0.8", prime, netflix)
	rg.sourceErr[defSrc] = errors.New("github is down")
	rg.r.Run(context.Background(), Options{})
	if _, ok := rg.st.Preparing(d.ID); ok {
		t.Fatal("the TV is still told the server is preparing")
	}
}

// The TV compares what Android reports with what the patched APK says about itself, never with the
// patches' label ("13.2.2 build 27250").
func TestTheWantedBuildCarriesTheAPKsOwnVersion(t *testing.T) {
	rg := newRig(t)
	d := rg.device(t, "TV", "10.0.0.6", prime)
	rg.apkBody = func(morphe.Options) []byte {
		return apktest.SignedAPK(map[string][]byte{
			"AndroidManifest.xml": apktest.ManifestNamed("com.example", "13.2.2", 27250, nil, nil),
		}, rg.cert)
	}
	rg.r.Run(context.Background(), Options{})
	w, ok := rg.st.DesiredFor(d.ID, prime)
	if !ok || w.VersionName != "13.2.2" || w.VersionCode != 27250 {
		t.Fatalf("%+v", w)
	}
}
