package patches

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Target is one app version the patches are written for. The patches name it in text, which this
// file alone takes apart: "13.2.2", "13.2.2 build 27250" (the build number is the version code)
// or, from the CLI's "Version codes" list, "1.0.1: ARM64_V8A=101, ARMEABI_V7A=101".
type Target struct {
	Label string   // what is stored, shown and searched for
	Name  string   // the version name alone
	Codes []uint32 // the version codes that are accepted; empty means any
}

var (
	buildSuffix = regexp.MustCompile(`^(.+) build (\d+)$`)
	codeList    = regexp.MustCompile(`^(.*?):\s+([A-Z0-9_]+=\d+(?:,\s*[A-Z0-9_]+=\d+)*)$`)
)

// ParseTarget reads a version as the patches write it.
func ParseTarget(v string) Target {
	t := Target{Label: strings.TrimSpace(v)}
	var listed []string
	if m := codeList.FindStringSubmatch(t.Label); m != nil {
		t.Label = m[1]
		listed = strings.Split(m[2], ",")
	}
	t.Name = t.Label
	if m := buildSuffix.FindStringSubmatch(t.Label); m != nil {
		t.Name = m[1]
		listed = append(listed, "build="+m[2])
	}
	for _, p := range listed {
		_, code, _ := strings.Cut(p, "=")
		if n, err := strconv.ParseUint(strings.TrimSpace(code), 10, 32); err == nil {
			t.Codes = addCode(t.Codes, uint32(n))
		}
	}
	return t
}

// sameBuild says whether two names may mean the same build: "13.2.2" and "13.2.2 build 27250" do,
// as labelled treats them, and two different builds of 13.2.2 do not.
func sameBuild(a, b Target) bool {
	return a.Label == b.Label || a.Name == b.Name && (a.Label == a.Name || b.Label == b.Name)
}

// judged marks the patches that none of their versions make fit for target.
func judged(ps []Patch, target string) []Patch {
	t := ParseTarget(target)
	out := slices.Clone(ps)
	for i, p := range out {
		out[i].Unfit = target != "" && len(p.Versions) > 0 &&
			!slices.ContainsFunc(p.Versions, func(v string) bool { return sameBuild(ParseTarget(v), t) })
	}
	return out
}

// NewTarget is a stored label together with the version codes the patch list gave for it.
func NewTarget(label string, codes []uint32) Target {
	t := ParseTarget(label)
	for _, c := range codes {
		t.Codes = addCode(t.Codes, c)
	}
	return t
}

func addCode(codes []uint32, c uint32) []uint32 {
	if slices.Contains(codes, c) {
		return codes
	}
	return append(codes, c)
}

// HasCode says whether code is one the target names.
func (t Target) HasCode(code uint32) bool { return slices.Contains(t.Codes, code) }

// Matches reports whether an APK with this version name and code is the target. A name that
// spells the build out ("13.0.1 build 25028") is enough by itself; otherwise the name must match
// and, when the patches name codes, so must the code.
func (t Target) Matches(name string, code uint32) bool {
	if t.Label != t.Name && name == t.Label {
		return true
	}
	return name == t.Name && (len(t.Codes) == 0 || t.HasCode(code))
}

// labelled turns the versions as written into labels and the codes each one accepts. A bare
// "13.2.2" listed beside "13.2.2 build 27250" means that build too, so it takes its code rather
// than standing for every build of 13.2.2.
func labelled(versions []string) (labels []string, codes map[string][]uint32) {
	codes = map[string][]uint32{}
	targets := make([]Target, 0, len(versions))
	for _, v := range versions {
		t := ParseTarget(v)
		targets = append(targets, t)
		labels = append(labels, t.Label)
		codes[t.Label] = NewTarget(t.Label, append(codes[t.Label], t.Codes...)).Codes
	}
	bare := map[string]bool{}
	for _, t := range targets {
		if t.Label == t.Name && len(codes[t.Label]) == 0 {
			bare[t.Label] = true
		}
	}
	for _, t := range targets {
		if t.Label != t.Name && bare[t.Name] {
			for _, c := range t.Codes {
				codes[t.Name] = addCode(codes[t.Name], c)
			}
		}
	}
	return labels, codes
}
