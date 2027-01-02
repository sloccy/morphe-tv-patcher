package apkmirror

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/html"

	"github.com/sloccy/morphe-tv-patcher/internal/abi"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
)

// Variant is one row of a release page's variants table: one downloadable build.
type Variant struct {
	Href   string // the variant's page
	Label  string // the version name the row shows
	Code   uint32 // the version code; 0 when the row does not show one
	Type   string // "BUNDLE" or "APK"
	Arch   abi.Row
	MinAPI int    // 0 when the row does not say
	text   string // the whole row, lower case
}

var (
	variantType = regexp.MustCompile(`\b(bundle|apk)\b`)
	androidMin  = regexp.MustCompile(`android\s+(\d+)(?:\.\d+)?(l?)\+`)
	// the code follows the BUNDLE/APK badge (and the split count), used when it is not marked up
	rowCode = regexp.MustCompile(`\b(?:bundle(?:\s+\d+\s+s)?|apk)\s+(\d{3,})(?:\s|$)`)
)

// Variants reads the variants table of a release page. It is empty for a release with one file.
func Variants(rel *Page) []Variant {
	var out []Variant
	for _, row := range find(rel.Doc, func(n *html.Node) bool { return n.Data == "div" && hasClass(n, "table-row", "headerFont") }) {
		t := strings.ToLower(text(row))
		kind := variantType.FindString(t)
		if kind == "" { // the header row, or something else
			continue
		}
		link := first(row, func(n *html.Node) bool { return isA(n) && hasClass(n, "accent_color") })
		if link == nil {
			continue
		}
		v := Variant{Href: attr(link, "href"), Label: text(link), Code: codeOf(row, t), Type: strings.ToUpper(kind),
			Arch: abi.ParseRow(t), text: t}
		if m := androidMin.FindStringSubmatch(t); m != nil {
			major, _ := strconv.Atoi(m[1])
			v.MinAPI = APILevel(major, m[2] == "l")
		}
		out = append(out, v)
	}
	return out
}

func codeOf(row *html.Node, rowText string) uint32 {
	for _, n := range find(row, func(n *html.Node) bool { return hasClass(n, "colorLightBlack") }) {
		if c, err := strconv.ParseUint(text(n), 10, 32); err == nil {
			return uint32(c)
		}
	}
	if m := rowCode.FindStringSubmatch(rowText); m != nil {
		if c, err := strconv.ParseUint(m[1], 10, 32); err == nil {
			return uint32(c)
		}
	}
	return 0
}

func (v Variant) String() string {
	arch := strings.Join(v.Arch.ABIs, "+")
	if v.Arch.Universal {
		arch = strings.TrimPrefix(arch+"+universal", "+")
	}
	code := "?"
	if v.Code != 0 {
		code = strconv.FormatUint(uint64(v.Code), 10)
	}
	needs := ""
	if v.MinAPI > 0 {
		needs = fmt.Sprintf(" API %d+", v.MinAPI)
	}
	return fmt.Sprintf("%s/%s %s %s%s", v.Label, code, v.Type, arch, needs)
}

func describe(rows []Variant) string {
	s := make([]string, len(rows))
	for i, v := range rows {
		s[i] = v.String()
	}
	return strings.Join(s, ", ")
}

// How surely a row holds the target, best first.
const (
	byCode = iota // it shows a version code the patches name
	byLabel
	byName
	unnamed
)

// names reports whether the row's text has the version as words of its own.
func (v Variant) names(version string) bool {
	return version != "" && strings.Contains(" "+v.text+" ", " "+strings.ToLower(version)+" ")
}

func (v Variant) match(t patches.Target) int {
	switch {
	case t.HasCode(v.Code):
		return byCode
	case v.names(t.Label):
		return byLabel
	case v.names(t.Name):
		return byName
	}
	return unnamed
}

type candidate struct {
	Variant
	match, score int
}

// candidates are the rows worth downloading for a device, best first: by how surely they hold the
// target, then by CPU match (a native 64-bit build for a 64-bit device), then the one offering
// more ABIs, then page order. A row showing a version code the patches do not name is never one,
// and when some rows name the version the ones that do not are left out. The page only narrows
// the choice; the downloaded file's manifest decides. A nil abis means the 32-bit default.
func candidates(rel *Page, rows []Variant, t patches.Target, sdk int, abis []string) ([]candidate, error) {
	var out []candidate
	otherBuild, arch, tooNew := 0, 0, 0
	for _, v := range rows {
		if len(t.Codes) > 0 && v.Code != 0 && !t.HasCode(v.Code) {
			otherBuild++
			continue
		}
		score, ok := v.Arch.Score(abis)
		if !ok {
			arch++
			continue
		}
		if sdk > 0 && v.MinAPI > sdk {
			tooNew++
			continue
		}
		out = append(out, candidate{v, v.match(t), score})
	}
	if slices.ContainsFunc(out, func(c candidate) bool { return c.match != unnamed }) {
		out = slices.DeleteFunc(out, func(c candidate) bool { return c.match == unnamed })
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.match != b.match {
			return a.match < b.match
		}
		if a.score != b.score {
			return a.score < b.score
		}
		return len(a.Arch.ABIs) > len(b.Arch.ABIs)
	})
	if len(out) > 0 {
		return out, nil
	}
	title := rel.Title
	if len(title) > 80 {
		title = title[:80]
	}
	switch {
	case arch > 0 && tooNew == 0:
		return nil, fmt.Errorf("%w: %w: the release has no build for %v (title %q)", ErrNoBuild, ErrNotFound, abi.Normalize(abis), title)
	case otherBuild > 0 && tooNew == 0:
		return nil, fmt.Errorf("%w: no build of %s with version code %v; the release offers %s", ErrUnavailable, t.Name, t.Codes, describe(rows))
	}
	if tooNew > 0 {
		return nil, fmt.Errorf("%w: %w: Android API %d, %v (title %q); the release offers %s",
			ErrIncompatible, ErrNotFound, sdk, abi.Normalize(abis), title, describe(rows))
	}
	return nil, fmt.Errorf("%w: no compatible variant (BUNDLE or APK for %v, Android API %d) on the release page (title %q); it offers %s",
		ErrNotFound, abi.Normalize(abis), sdk, title, describe(rows))
}

// PickVariant is the page of the first candidate for a version.
func PickVariant(rel *Page, version string, sdk int, abis []string) (string, error) {
	c, err := candidates(rel, Variants(rel), patches.ParseTarget(version), sdk, abis)
	if err != nil {
		return "", err
	}
	return c[0].Href, nil
}
