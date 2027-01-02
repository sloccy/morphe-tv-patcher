package patches

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/sloccy/morphe-tv-patcher/internal/abi"
)

// Patch is one patch in a bundle: what it does and whether it is applied unless asked otherwise.
type Patch struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Default     bool   `json:"default"` // applied when the app's patch choice is left alone
	// Versions are the versions of the app this patch is for; none means any. Morphe leaves a patch
	// that does not fit out without calling it a failure, so the page says it beforehand.
	Versions []string `json:"versions,omitempty"`
	// Unfit says that none of them is the version built by default.
	Unfit bool `json:"unfit,omitempty"`
}

// App is one app the patch bundle supports.
type App struct {
	Package      string   `json:"package"`
	Name         string   `json:"name"`
	Versions     []string `json:"versions"`     // oldest first
	Target       string   `json:"target"`       // the version to build by default (see Pick)
	Experimental bool     `json:"experimental"` // the target version is marked experimental
	Patches      []Patch  `json:"patches"`      // the patches written for this app
	stable       map[string]bool
	codes        map[string][]uint32
}

// Codes are the version codes the patches accept for one of the app's versions; empty means any.
func (a App) Codes(version string) []uint32 { return a.codes[version] }

// Pick returns the version to build: the newest stable one. Only when no version is stable is the
// newest of all of them used, and flagged experimental.
func (a App) Pick() (version string, experimental bool) {
	vs, experimental := a.candidates()
	if len(vs) == 0 {
		return "", false
	}
	return vs[len(vs)-1], experimental
}

// candidates are the versions that may be built, oldest first: the stable ones, or all of them
// when none is stable. How many patches support a version plays no part: the newest is built with
// whichever default patches support it, even if an older version has more.
func (a App) candidates() (vs []string, experimental bool) {
	for _, v := range a.Versions {
		if a.stable[v] {
			vs = append(vs, v)
		}
	}
	if len(vs) == 0 {
		return a.Versions, len(a.Versions) > 0
	}
	return vs, false
}

// Some apps carry the CPU in their version name (6.23.23+v15.5.0.70-armv7a).
var (
	cpuSuffix   = regexp.MustCompile(`(?i)[-_](arm64-v8a|arm64|armv8a?|armeabi-v7a|armv7a?|x86_64|x86)$`)
	versionCore = regexp.MustCompile(`^\d+(?:\.\d+)*`)
)

func versionABI(v string) string {
	m := cpuSuffix.FindStringSubmatch(v)
	if m == nil {
		return ""
	}
	switch s := strings.ToLower(m[1]); {
	case strings.HasPrefix(s, "arm64"), strings.HasPrefix(s, "armv8"):
		return "arm64-v8a"
	case strings.HasPrefix(s, "arm"):
		return "armeabi-v7a"
	default:
		return s
	}
}

// TargetFor is the version to build for a device with these ABIs. It is Target, unless the same
// release is listed once per CPU: then it is the one for the device's most preferred ABI.
func (a App) TargetFor(device []string) string {
	if versionABI(a.Target) == "" {
		return a.Target
	}
	best, bestRank := a.Target, -1
	vs, _ := a.candidates()
	for _, v := range vs {
		cpu := versionABI(v)
		if cpu == "" || versionCore.FindString(v) != versionCore.FindString(a.Target) {
			continue
		}
		if rank, ok := abi.Rank(map[string]bool{cpu: true}, device); ok && (bestRank < 0 || rank <= bestRank) {
			best, bestRank = v, rank
		}
	}
	return best
}

// Targets is every version TargetFor can answer with.
func (a App) Targets() []string {
	out := []string{a.Target}
	if versionABI(a.Target) == "" {
		return out
	}
	vs, _ := a.candidates()
	for _, v := range vs {
		if v != a.Target && versionABI(v) != "" && versionCore.FindString(v) == versionCore.FindString(a.Target) {
			out = append(out, v)
		}
	}
	return out
}

// List is the parsed patches-list.json.
type List struct {
	Version   string
	Apps      []App
	Universal []Patch // patches that name no app and can go on any of them
	byPkg     map[string]*App
}

// SetPatches attaches what each app's patches are, and the patches that fit any app.
func (l *List) SetPatches(perPkg map[string][]Patch, universal []Patch) {
	l.Universal = universal
	for i := range l.Apps {
		l.Apps[i].Patches = judged(perPkg[l.Apps[i].Package], l.Apps[i].Target)
	}
}

// Applicable narrows a patch choice to what it changes in this bundle: switching on a patch that
// is here and off by default, switching off one that is here and on by default. Names the bundle
// no longer has are dropped, so they never reach the patcher. When the bundle's patches could not
// be read at all the choice is returned as it is, rather than silently ignored.
func (l *List) Applicable(pkg string, enable, disable []string) (on, off []string) {
	app, _ := l.App(pkg)
	if len(app.Patches) == 0 && len(l.Universal) == 0 {
		return enable, disable
	}
	def := map[string]bool{}
	for _, p := range l.Universal {
		def[p.Name] = p.Default
	}
	for _, p := range app.Patches {
		def[p.Name] = p.Default
	}
	for _, n := range enable {
		if d, ok := def[n]; ok && !d {
			on = append(on, n)
		}
	}
	for _, n := range disable {
		if d, ok := def[n]; ok && d {
			off = append(off, n)
		}
	}
	return on, off
}

// PatchNames is the names of every patch in the bundle, by package ("*" for the ones that fit any app).
func (l *List) PatchNames() map[string][]string {
	out := map[string][]string{}
	for _, a := range l.Apps {
		for _, p := range a.Patches {
			out[a.Package] = append(out[a.Package], p.Name)
		}
	}
	for _, p := range l.Universal {
		out["*"] = append(out["*"], p.Name)
	}
	return out
}

type listFile struct {
	Version  string            `json:"version"`
	AppNames map[string]string `json:"appNames"`
	Patches  []struct {
		Name               string              `json:"name"`
		Description        string              `json:"description"`
		Use                *bool               `json:"use"`
		CompatiblePackages map[string][]string `json:"compatiblePackages"`
		Compatibility      []struct {
			PackageName string `json:"packageName"`
			Targets     []struct {
				Version      string `json:"version"`
				Experimental bool   `json:"experimental"`
			} `json:"targets"`
		} `json:"compatibility"`
	} `json:"patches"`
}

// ParseList decodes patches-list.json. Versions come from both "compatibility" and
// "compatiblePackages" so an older or newer file format still works.
func ParseList(data []byte) (*List, error) {
	var f listFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("patches-list.json: %w", err)
	}
	versions := map[string][]string{}
	stableMark := map[string]map[string]bool{} // a version is stable if any patch lists it as stable
	mark := func(pkg, v string) {
		if stableMark[pkg] == nil {
			stableMark[pkg] = map[string]bool{}
		}
		stableMark[pkg][v] = true
	}
	perPkgPatches := map[string][]Patch{}
	var universal []Patch
	for _, p := range f.Patches {
		perPkg := map[string][]string{}
		inCompat := map[string]bool{}
		for _, c := range p.Compatibility {
			inCompat[c.PackageName] = true
			for _, t := range c.Targets {
				perPkg[c.PackageName] = append(perPkg[c.PackageName], t.Version)
				if !t.Experimental {
					mark(c.PackageName, t.Version)
				}
			}
		}
		for pkg, vs := range p.CompatiblePackages {
			if inCompat[pkg] {
				continue // the newer "compatibility" form says more (experimental flags)
			}
			perPkg[pkg] = append(perPkg[pkg], vs...)
			for _, v := range vs {
				mark(pkg, v)
			}
		}
		for pkg, vs := range perPkg {
			versions[pkg] = append(versions[pkg], vs...)
		}
		if p.Name != "" {
			info := Patch{Name: p.Name, Description: p.Description, Default: p.Use == nil || *p.Use}
			if len(perPkg) == 0 {
				universal = appendPatch(universal, info)
			}
			for pkg, vs := range perPkg {
				info.Versions = vs
				perPkgPatches[pkg] = appendPatch(perPkgPatches[pkg], info)
			}
		}
	}
	l := &List{Version: f.Version, Universal: universal, byPkg: map[string]*App{}}
	for pkg, vs := range versions {
		a := buildApp(pkg, f.AppNames[pkg], vs, stableMark[pkg])
		a.Patches = judged(perPkgPatches[pkg], a.Target)
		if f.AppNames[pkg] == "" {
			a.Name = pkg
		}
		l.Apps = append(l.Apps, a)
	}
	sort.Slice(l.Apps, func(i, j int) bool { return l.Apps[i].Name < l.Apps[j].Name })
	for i := range l.Apps {
		l.byPkg[l.Apps[i].Package] = &l.Apps[i]
	}
	return l, nil
}

// App returns the app for a package, if the bundle supports it.
func (l *List) App(pkg string) (App, bool) {
	a, ok := l.byPkg[pkg]
	if !ok {
		return App{}, false
	}
	return *a, true
}

// FetchList downloads patches-list.json as of a release tag.
func FetchList(ctx context.Context, hc *http.Client, repo, tag, token string) (*List, error) {
	url := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/patches-list.json", repo, tag)
	body, err := get(ctx, hc, url, token, 8<<20)
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 404") {
			return nil, ErrNoList
		}
		return nil, err
	}
	return ParseList(body)
}

// appendPatch adds a patch unless one with that name is already listed.
func appendPatch(list []Patch, p Patch) []Patch {
	for _, x := range list {
		if x.Name == p.Name {
			return list
		}
	}
	return append(list, p)
}
