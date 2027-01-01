package patches

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed test data directory
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The CLI's own view of the current repository's bundle must agree with patches-list.json.
func TestCLIParseMatchesPatchesListJSON(t *testing.T) {
	fromJSON, err := ParseList(readFile(t, "patches-list.json"))
	if err != nil {
		t.Fatal(err)
	}
	cli := ParseListPatches(readFile(t, "list-patches-ajstrick81.txt"))
	if len(cli) != len(fromJSON.Apps) {
		t.Fatalf("packages: CLI %d, json %d", len(cli), len(fromJSON.Apps))
	}
	fromCLI := FromCLI("v1.42.2", cli, cli, fromJSON.Names())
	for _, a := range fromJSON.Apps {
		b, ok := fromCLI.App(a.Package)
		if !ok || b.Target != a.Target || strings.Join(b.Versions, "|") != strings.Join(a.Versions, "|") || b.Name != a.Name {
			t.Errorf("%s: json %+v, cli %+v (%v)", a.Package, a, b, ok)
		}
	}
}

func TestSecondRepositoryBundle(t *testing.T) {
	stable := ParseListPatches(readFile(t, "list-patches-morphe.txt"))
	all := ParseListPatches(readFile(t, "list-patches-morphe-x.txt"))
	l := FromCLI("v1.48.0", stable, all, nil)
	if len(l.Apps) != 3 {
		t.Fatalf("apps: %+v", l.Apps)
	}
	yt, ok := l.App("com.google.android.youtube")
	if !ok || yt.Name != "Youtube" || yt.Experimental {
		t.Fatalf("%+v", yt)
	}
	if len(yt.Versions) != 8 || len(stable["com.google.android.youtube"]) != 4 {
		t.Errorf("all %d stable %d", len(yt.Versions), len(stable["com.google.android.youtube"]))
	}
	// the target is the newest STABLE version; the newer experimental ones are listed but not chosen
	if yt.Target != Newest(stable["com.google.android.youtube"]) {
		t.Errorf("newest %q, want the newest stable %q", yt.Target, Newest(stable["com.google.android.youtube"]))
	}
	if all["com.google.android.youtube"][0] == "" {
		t.Error("versions should not be empty strings")
	}
	if rd, _ := l.App("com.reddit.frontpage"); rd.Name != "Reddit Frontpage" || rd.Target == "" {
		t.Errorf("%+v", rd)
	}
	if ytm, _ := l.App("com.google.android.apps.youtube.music"); ytm.Name != "Youtube Music" {
		t.Errorf("%+v", ytm)
	}
}

func TestExperimentalOnlyPackageIsFlagged(t *testing.T) {
	stable := map[string][]string{"a.app": nil}
	all := map[string][]string{"a.app": {"2.0", "1.0"}}
	a, _ := FromCLI("t", stable, all, nil).App("a.app")
	if a.Target != "2.0" || !a.Experimental {
		t.Errorf("%+v", a)
	}
}

func TestPatchesListJSONExperimentalVersionsAreNotChosenByDefault(t *testing.T) {
	data := `{"version":"1","appNames":{"p":"P"},"patches":[{"compatibility":[{"packageName":"p","targets":[
	  {"version":"1.0","experimental":false},{"version":"2.0","experimental":true}]}]}]}`
	l, err := ParseList([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := l.App("p"); a.Target != "1.0" || a.Experimental || len(a.Versions) != 2 {
		t.Errorf("%+v", a)
	}
}

func TestParseListPatchesEdgeCases(t *testing.T) {
	out := "Index: 0\nName: A\nCompatible packages:\n\tPackage name: p.one\n\tCompatible versions:\n\t\t1.0\n\t\t2.0\n\n" +
		"Index: 1\nName: B\nCompatible packages:\n\tPackage name: p.one\n\tCompatible versions:\n\t\t2.0\n\t\t3.0\n\n" +
		"Index: 2\nName: Any version\nCompatible packages:\n\tPackage name: p.two\n\nIndex: 3\nName: Universal\n"
	got := ParseListPatches([]byte(out))
	if strings.Join(got["p.one"], ",") != "1.0,2.0,3.0" {
		t.Errorf("versions are merged without duplicates: %v", got["p.one"])
	}
	if v, ok := got["p.two"]; !ok || len(v) != 0 {
		t.Errorf("a package whose patches name no versions has none: %v %v", v, ok)
	}
	if len(got) != 2 {
		t.Errorf("universal patches are not apps: %v", got)
	}
}

func TestPrettyName(t *testing.T) {
	cases := map[string]string{
		"com.google.android.apps.youtube.music": "Youtube Music",
		"com.reddit.frontpage":                  "Reddit Frontpage",
		"tv.pluto.android":                      "Pluto",
		"com.x":                                 "X",
		"tv.android":                            "tv.android",
	}
	for in, want := range cases {
		if got := PrettyName(in); got != want {
			t.Errorf("PrettyName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFetchListMissingFileIsNotAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	defer srv.Close()
	// FetchList builds a raw.githubusercontent.com URL, so check the 404 mapping on get() directly
	_, err := get(context.Background(), srv.Client(), srv.URL+"/x", "", 100)
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("got %v", err)
	}
}

func TestDownloadLimitsAndPerSourceFolders(t *testing.T) {
	dir := t.TempDir()
	if _, err := Download(context.Background(), http.DefaultClient, &Release{Name: "patches-1.mpp", Size: MaxBundleBytes + 1, AssetURL: "http://x"}, dir); err == nil {
		t.Error("oversized bundles must be refused before downloading")
	}
	for _, name := range []string{"../evil.mpp", "notes.txt", "sub/x.mpp"} {
		if _, err := Download(context.Background(), http.DefaultClient, &Release{Name: name, Size: 3, AssetURL: "http://x"}, dir); err == nil {
			t.Errorf("%q must be refused", name)
		}
	}
	// two repositories keep separate folders, so pruning one never touches the other
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	_ = os.MkdirAll(a, 0o750)
	_ = os.MkdirAll(b, 0o750)
	_ = os.WriteFile(filepath.Join(b, "patches-9.mpp"), []byte("keep"), 0o600)
	_ = os.WriteFile(filepath.Join(a, "patches-1.mpp"), []byte("old"), 0o600)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("new")) }))
	defer srv.Close()
	if _, err := Download(context.Background(), srv.Client(), &Release{Name: "patches-2.mpp", Size: 3, AssetURL: srv.URL}, a); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a, "patches-1.mpp")); err == nil {
		t.Error("old bundle in the same folder should go")
	}
	if _, err := os.Stat(filepath.Join(b, "patches-9.mpp")); err != nil {
		t.Error("another source's bundle must survive")
	}
}

func TestPickIgnoresExperimentalUnlessAlone(t *testing.T) {
	stable := map[string][]string{"p": {"1.0"}}
	all := map[string][]string{"p": {"1.0", "2.0"}}
	a, _ := FromCLI("t", stable, all, nil).App("p")
	if a.Target != "1.0" || a.Experimental {
		t.Errorf("got %q experimental=%v, want stable 1.0 even though 2.0 is newer", a.Target, a.Experimental)
	}
}

func TestLiveListPicksMatchPreviousTargets(t *testing.T) {
	l, err := ParseList(readFile(t, "patches-list.json"))
	if err != nil {
		t.Fatal(err)
	}
	for pkg, want := range map[string]string{"com.disney.disneyplus": "26.16.0+rc2-2026.09.08", "com.peacocktv.peacockandroid": "7.10.102", "com.wbd.hbomax": "7.9.0.61"} {
		if a, _ := l.App(pkg); a.Target != want {
			t.Errorf("%s target %q, want %q", pkg, a.Target, want)
		}
	}
}

// The patch choices the page offers must come out the same from patches-list.json and from the CLI.
func TestPatchInfoFromJSONAndCLIAgree(t *testing.T) {
	fromJSON, err := ParseList(readFile(t, "patches-list.json"))
	if err != nil {
		t.Fatal(err)
	}
	disney, ok := fromJSON.App("com.disney.disneyplus")
	if !ok || len(disney.Patches) < 2 {
		t.Fatalf("disney patches: %+v", disney.Patches)
	}
	byName := map[string]Patch{}
	for _, p := range disney.Patches {
		byName[p.Name] = p
	}
	if hh := byName["Suppress Household Prompt"]; hh.Default || hh.Description == "" {
		t.Errorf("household prompt should be opt-in and described: %+v", hh)
	}
	if !byName["Disney+ Android TV"].Default {
		t.Errorf("the main Disney patch is on by default: %+v", byName)
	}

	perPkg, universal := ParsePatchInfo(readFile(t, "list-patches-ajstrick81.txt"))
	cli := perPkg["com.disney.disneyplus"]
	if len(cli) != len(disney.Patches) {
		t.Fatalf("CLI %d patches, json %d", len(cli), len(disney.Patches))
	}
	for _, p := range cli {
		if want := byName[p.Name]; want.Default != p.Default || want.Description != p.Description {
			t.Errorf("%s: CLI %+v, json %+v", p.Name, p, want)
		}
	}
	_ = universal
}

func TestAPatchKnowsTheVersionsItIsFor(t *testing.T) {
	perPkg, _ := ParsePatchInfo([]byte("Name: Old\nEnabled: true\nCompatible packages:\n\tPackage name: a.b\n\tCompatible versions:\n\t\t1.0\n\t\t1.1\n\tPackage name: c.d\n\n" +
		"Name: New\nCompatible packages:\n\tPackage name: a.b\n\tCompatible versions:\n\t\t2.0\n"))
	ab := perPkg["a.b"]
	if len(ab) != 2 || !slices.Equal(ab[0].Versions, []string{"1.0", "1.1"}) || !slices.Equal(ab[1].Versions, []string{"2.0"}) || perPkg["c.d"][0].Versions != nil {
		t.Errorf("%+v", perPkg)
	}
	l, err := ParseList([]byte(`{"patches":[{"name":"Old","compatibility":[{"packageName":"a.b","targets":[{"version":"1.0"}]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := l.App("a.b"); !slices.Equal(a.Patches[0].Versions, []string{"1.0"}) {
		t.Errorf("%+v", a)
	}
}

func TestPatchInfoKeepsUniversalPatchesApart(t *testing.T) {
	perPkg, universal := ParsePatchInfo(readFile(t, "list-patches-morphe.txt"))
	names := map[string]bool{}
	for _, p := range universal {
		names[p.Name] = true
	}
	if !names["Clone app"] || len(universal) == 0 {
		t.Errorf("universal patches: %v", names)
	}
	if len(perPkg["com.google.android.apps.youtube.music"]) == 0 {
		t.Error("a patch that names a package belongs to it")
	}
	l := &List{Apps: []App{{Package: "x.y"}}}
	l.SetPatches(map[string][]Patch{"x.y": {{Name: "A"}}}, universal)
	if len(l.Apps[0].Patches) != 1 || len(l.Universal) != len(universal) {
		t.Errorf("SetPatches: %+v", l)
	}
}
