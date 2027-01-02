package patches

import (
	"strings"
	"testing"
)

func TestTheNewestVersionWinsHoweverManyPatchesItHas(t *testing.T) {
	// Pluto TV: three default patches for 5.66.0, one for 17.3.0.
	l, err := ParseList([]byte(`{"patches":[
		{"name":"Mask live ad breaks","compatiblePackages":{"p":["5.66.0-leanback"]}},
		{"name":"Skip ads","compatiblePackages":{"p":["5.66.0-leanback"]}},
		{"name":"Disable auto-updates","compatiblePackages":{"p":["5.66.0-leanback"]}},
		{"name":"Skip ads (v17)","compatiblePackages":{"p":["17.3.0"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := l.App("p"); a.Target != "17.3.0" {
		t.Errorf("target %s, want 17.3.0", a.Target)
	}
}

func TestVersionsListedPerCPU(t *testing.T) {
	vs := map[string][]string{"p": {"6.22.0+v15-arm64", "6.23.23+v15.5.0.70-armv7a", "6.23.23+v15.5.0.71-arm64"}}
	a, _ := FromCLI("t", vs, vs, nil).App("p")
	for _, c := range []struct {
		device []string
		want   string
	}{
		{[]string{"arm64-v8a", "armeabi-v7a", "armeabi"}, "6.23.23+v15.5.0.71-arm64"},
		{[]string{"armeabi-v7a", "armeabi"}, "6.23.23+v15.5.0.70-armv7a"},
	} {
		if got := a.TargetFor(c.device); got != c.want {
			t.Errorf("TargetFor(%v) = %s, want %s", c.device, got, c.want)
		}
	}
	only := map[string][]string{"p": {"6.23.23+v15.5.0.70-armv7a"}}
	a, _ = FromCLI("t", only, only, nil).App("p")
	if got := a.TargetFor([]string{"arm64-v8a", "armeabi-v7a"}); got != "6.23.23+v15.5.0.70-armv7a" {
		t.Errorf("a 32-bit-only version is still the target on a 64-bit TV: got %s", got)
	}
}

func TestAPatchForTheBareVersionFitsItsBuild(t *testing.T) {
	ps := []Patch{
		{Name: "bare", Versions: []string{"13.2.2"}},
		{Name: "same build", Versions: []string{"13.0.1 build 25028", "13.2.2 build 27250"}},
		{Name: "any"},
		{Name: "another build", Versions: []string{"13.2.2 build 1"}},
		{Name: "another version", Versions: []string{"13.0.1"}},
	}
	for _, p := range judged(ps, "13.2.2 build 27250") {
		if want := strings.HasPrefix(p.Name, "another"); p.Unfit != want {
			t.Errorf("%s: unfit = %v, want %v", p.Name, p.Unfit, want)
		}
	}
	if judged(ps, "13.2.2")[3].Unfit {
		t.Error("a target without a build number refuses a patch for one build of it")
	}
}
