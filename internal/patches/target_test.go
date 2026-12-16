package patches

import (
	"strings"
	"testing"
)

func TestAMinorPatchNamingANewerVersionDoesNotMoveTheApp(t *testing.T) {
	patch := func(name, enabled string, versions ...string) string {
		return "Name: " + name + "\nEnabled: " + enabled + "\nCompatible packages:\n\tPackage name: a.app\n\tCompatible versions:\n\t\t" +
			strings.Join(versions, "\n\t\t") + "\n\n"
	}
	pick := func(out string) string {
		p := ParseListPatches([]byte(out))
		l := FromCLI("t", p, p, nil)
		l.SetCoverage(ParseCoverage([]byte(out)))
		a, _ := l.App("a.app")
		return a.Target
	}
	main := patch("ads", "true", "1.0") + patch("speed", "true", "1.0") + patch("theme", "true", "1.0")
	if got := pick(main + patch("minor", "true", "1.0", "2.0")); got != "1.0" {
		t.Errorf("one patch of four names 2.0: got %s, want 1.0", got)
	}
	if got := pick(main + patch("opt-in", "false", "3.0")); got != "1.0" {
		t.Errorf("only an opt-in patch names 3.0: got %s, want 1.0", got)
	}
	dropped := patch("ads", "true", "1.0", "2.0") + patch("speed", "true", "1.0", "2.0") + patch("obsolete", "true", "1.0")
	if got := pick(dropped); got != "2.0" {
		t.Errorf("2.0 only lost one patch of three: got %s, want 2.0", got)
	}
}

func TestCoverageFromPatchesListJSON(t *testing.T) {
	l, err := ParseList([]byte(`{"patches":[
		{"name":"a","compatiblePackages":{"p":["1.0"]}},
		{"name":"b","compatiblePackages":{"p":["1.0"]}},
		{"name":"c","compatiblePackages":{"p":["1.0","2.0"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := l.App("p"); a.Target != "1.0" {
		t.Errorf("target %s, want 1.0", a.Target)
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

func TestCoverageLeavesTheRealBundlesTargetsAlone(t *testing.T) {
	for _, f := range []struct{ stable, all string }{
		{"list-patches-ajstrick81.txt", "list-patches-ajstrick81.txt"},
		{"list-patches-morphe.txt", "list-patches-morphe-x.txt"},
	} {
		all := readFile(t, f.all)
		l := FromCLI("t", ParseListPatches(readFile(t, f.stable)), ParseListPatches(all), nil)
		before := map[string]string{}
		for _, a := range l.Apps {
			before[a.Package] = a.Target
		}
		l.SetCoverage(ParseCoverage(all))
		for _, a := range l.Apps {
			if a.Target != before[a.Package] {
				t.Errorf("%s %s: target moved from %s to %s", f.all, a.Package, before[a.Package], a.Target)
			}
		}
	}
}
