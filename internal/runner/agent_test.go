package runner

import (
	"context"
	"strings"
	"testing"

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
	rg.pairAgent(t, d, "armeabi-v7a", "armeabi")

	res := rg.r.Run(context.Background(), Options{})
	if rg.adb.connects != 0 || len(rg.adb.installs) != 0 {
		t.Fatalf("an agent TV was connected to (%d) or installed over ADB %v", rg.adb.connects, rg.adb.installs)
	}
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
	rg.pairAgent(t, d, "armeabi-v7a")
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
	rg.pairAgent(t, d, "armeabi-v7a")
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
	rg.pairAgent(t, d, "armeabi-v7a")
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
