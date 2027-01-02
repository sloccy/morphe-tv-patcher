package apkmirror

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"

	"github.com/sloccy/morphe-tv-patcher/internal/patches"
)

// BaseURL is the site root (APKMIRROR_BASE_URL and the tests point it at a local server).
var BaseURL = "https://www.apkmirror.com"

// Client drives the page chain: release page -> variant -> download page -> file.
type Client struct {
	F     Fetcher
	Base  string
	Sleep func(ctx context.Context, lo, hi time.Duration) // jittered pause between page loads
}

func (c *Client) base() string {
	if c.Base != "" {
		return c.Base
	}
	return BaseURL
}

func (c *Client) pause(ctx context.Context, lo, hi time.Duration) {
	if _, gated := c.F.(*Gated); gated {
		return // the Gate already spaces requests
	}
	if c.Sleep != nil {
		c.Sleep(ctx, lo, hi)
		return
	}
	sleep(ctx, lo+time.Duration(rand.Int64N(int64(hi-lo)+1))) //nolint:gosec // jitter between requests, not security
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// AppRequest says which app version to get.
type AppRequest struct {
	Package    string
	Name       string // display name, used to recognise search results
	Version    string
	Codes      []uint32 // version codes the patches accept for Version; empty means any
	KnownSlug  string   // cached or overridden publisher/app path, tried first
	Hint       string   // built-in guess, tried next
	ReleaseURL string   // release page found for this exact version before; loaded directly
	SDK        int      // device API level; 0 = unknown
	DestDir    string
	ABIs       []string // the device's ABIs in order of preference; nil = the 32-bit default
	AllowPhone bool     // phone apps are acceptable (affects which search results come first)
	DryRun     bool     // find the page and variant but do not download (Result.Path is the release URL)
	// Accept judges a downloaded file. An error wrapping ErrWrongFile moves on to the next
	// variant, any other one stops the search; a refused file is deleted. Nil takes anything.
	Accept func(variant, path string) error
	// Rejected says why a variant need not be downloaded, or "" to download it.
	Rejected  func(variant string) string
	Downloads *int   // counts downloads across routes, up to MaxDownloads; nil = unlimited
	DebugDir  string // where the release page of a failed search is kept; empty = nowhere
}

// Result is a downloaded bundle and the app page that produced it.
type Result struct {
	Path string
	Slug string
	// ReleaseURL is the release page of this version, worth remembering to skip the search.
	ReleaseURL string
	// Available lists the CPU builds the release offers (ABI names; "*" for a universal build).
	// Empty when the release page does not say (single-variant releases).
	Available []string
	Offered   string // the variants the release lists, for reports
	Matched   bool   // a variant names the wanted version, rather than being the only guess
}

// NoBuildError is ErrNoBuild plus what the release does offer.
type NoBuildError struct {
	Available  []string
	Slug       string // the app page that has the release
	ReleaseURL string
	Err        error
}

func (e *NoBuildError) Error() string { return e.Err.Error() }
func (e *NoBuildError) Unwrap() error { return e.Err }

// AvailableABIs returns the union of CPU builds over every BUNDLE/APK row of a release page
// ("*" stands for universal/noarch). Rows are counted whatever their Android version.
func AvailableABIs(rel *Page) []string { return abisOf(Variants(rel)) }

func abisOf(rows []Variant) []string {
	set := map[string]bool{}
	for _, v := range rows {
		for _, a := range v.Arch.ABIs {
			set[a] = true
		}
		if v.Arch.Universal {
			set["*"] = true
		}
	}
	out := make([]string, 0, len(set))
	for a := range set {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

var versionNumber = regexp.MustCompile(`^\d+(?:\.\d+)*`)

// releaseCores are the URL forms of a version that a release page may be named by. The numeric
// core (5.66.0 of 5.66.0-leanback) also matches: the variants and the file are checked anyway.
func releaseCores(t patches.Target) []string {
	cores := []string{patches.Slug(t.Label)}
	add := func(v string) {
		if s := patches.Slug(v); s != "" && !slices.Contains(cores, s) {
			cores = append(cores, s)
		}
	}
	for _, code := range t.Codes {
		add(fmt.Sprintf("%s build %d", t.Name, code))
	}
	add(versionNumber.FindString(t.Name))
	return cores
}

// releasePages is how far back the release listing is read (about 30 releases a page).
const releasePages = 3

// appReleases returns the release links for a version from the app's release listing, best first,
// reading newest-first until a page has some. The listing, not the app's own page: that one shows
// only the newest few releases and has no further pages.
func (c *Client) appReleases(ctx context.Context, slug string, t patches.Target) (found []string, all bool, err error) {
	category := url.QueryEscape(slug[strings.LastIndex(slug, "/")+1:])
	for page := 1; page <= releasePages; page++ {
		c.pause(ctx, 2*time.Second, 6*time.Second)
		u := fmt.Sprintf("%s/uploads/?appcategory=%s", c.base(), category)
		if page > 1 {
			u = fmt.Sprintf("%s/uploads/page/%d/?appcategory=%s", c.base(), page, category)
		}
		list, err := c.F.Page(ctx, u, c.base()+"/")
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, true, nil
			}
			return nil, false, err
		}
		hrefs := make([]string, 0, 64)
		for _, a := range find(list.Doc, isA) {
			h, _, _ := strings.Cut(attr(a, "href"), "#")
			if strings.HasPrefix(h, "/apk/"+slug+"/") { // the sidebar lists other apps' releases
				hrefs = append(hrefs, h)
			}
		}
		if len(hrefs) == 0 {
			return nil, true, nil // past the last page
		}
		if found := pickReleases(hrefs, releaseCores(t)); len(found) > 0 {
			for i, h := range found {
				found[i] = c.base() + h
			}
			return found, false, nil
		}
	}
	return nil, false, nil
}

// FindRelease finds the release page for a version under an app page. The URL is guessed
// first; if there is no such page the app's release listing is searched (release URLs often differ from the
// app's slug, e.g. Prime Video).
func (c *Client) FindRelease(ctx context.Context, slug, version string) (string, *Page, error) {
	return c.findRelease(ctx, slug, patches.ParseTarget(version))
}

func (c *Client) findRelease(ctx context.Context, slug string, t patches.Target) (string, *Page, error) {
	tail := slug[strings.LastIndex(slug, "/")+1:]
	guess := fmt.Sprintf("%s/apk/%s/%s-%s-release/", c.base(), slug, tail, patches.Slug(t.Label))
	p, err := c.F.Page(ctx, guess, c.base()+"/")
	if err == nil {
		return guess, p, nil
	}
	// An address that does not exist can be answered with a browser check instead of a 404.
	if !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrChallenge) {
		return "", nil, err
	}
	refused := err
	if errors.Is(refused, ErrChallenge) {
		ctx = context.WithValue(ctx, sameApp{}, true)
	}
	releases, all, err := c.appReleases(ctx, slug, t)
	if err != nil {
		return "", nil, err
	}
	if errors.Is(refused, ErrChallenge) && (slices.Contains(releases, guess) || (len(releases) == 0 && !all)) {
		return "", nil, refused // the page is real, or may be, and so is the check on it
	}
	if len(releases) == 0 {
		return "", nil, fmt.Errorf("%w: %s for %s", ErrNotFound, t.Label, slug)
	}
	c.pause(ctx, 2*time.Second, 6*time.Second)
	rp, err := c.F.Page(ctx, releases[0], c.base()+"/")
	return releases[0], rp, err
}

// pickReleases returns the release links for a version from an app page's links, best first. For
// each candidate version slug an exact match comes first, then ones where APKMirror inserted
// "-apk", then a trailing "-2" style counter it adds to a re-uploaded version
// (paramount-...-16-19-0-2-release).
func pickReleases(hrefs, cores []string) []string {
	var out []string
	for _, core := range cores {
		for _, tier := range []*regexp.Regexp{
			regexp.MustCompile(`-` + regexp.QuoteMeta(core) + `-release$`),
			regexp.MustCompile(`-` + regexp.QuoteMeta(core) + `-apk-release$`),
			regexp.MustCompile(`-` + regexp.QuoteMeta(core) + `(-apk)?-\d+-release$`),
		} {
			for _, h := range hrefs {
				if tier.MatchString(strings.TrimSuffix(h, "/")) && !slices.Contains(out, h) {
					out = append(out, h)
				}
			}
		}
	}
	return out
}

// APILevel maps the "Android 12L+" style minimum shown on APKMirror to an API level.
func APILevel(major int, l bool) int {
	m := map[int]int{4: 19, 5: 21, 6: 23, 7: 24, 8: 26, 9: 28, 10: 29, 11: 30, 12: 31, 13: 33, 14: 34, 15: 35, 16: 36}
	api := m[major]
	if major == 12 && l {
		api = 32
	}
	return api
}

func downloadButton(p *Page) (string, error) {
	pred := func(n *html.Node) bool { return isA(n) && hasClass(n, "downloadButton") }
	for _, a := range find(p.Doc, pred) {
		if strings.Contains(attr(a, "href"), "/download/") {
			return attr(a, "href"), nil
		}
	}
	if a := first(p.Doc, pred); a != nil {
		return attr(a, "href"), nil
	}
	return "", fmt.Errorf("%w: download button missing", ErrNotFound)
}

// leadsToPlayStore reports whether the page's only download button is a "Play Store Download".
func leadsToPlayStore(p *Page) bool {
	buttons := find(p.Doc, func(n *html.Node) bool { return isA(n) && hasClass(n, "downloadButton") })
	for _, b := range buttons {
		if !strings.Contains(text(b), "Play Store") {
			return false
		}
	}
	return len(buttons) > 0
}

// isFile reports whether a link leads to the file itself and not to another page.
func isFile(href string) bool { return strings.Contains(href, "download.php") }

func fileLink(p *Page) (string, error) {
	for _, a := range find(p.Doc, isA) {
		if isFile(attr(a, "href")) {
			return attr(a, "href"), nil
		}
	}
	for _, a := range find(p.Doc, isA) {
		if attr(a, "rel") == "nofollow" && strings.Contains(attr(a, "href"), "key=") {
			return attr(a, "href"), nil
		}
	}
	return "", fmt.Errorf("%w: final download link missing", ErrBlocked)
}

// MaxDownloads is how many files one search downloads before giving up (see AppRequest.Downloads).
const MaxDownloads = 3

// release is what one release page yielded.
type release struct {
	path      string
	available []string
	offered   string // the variants the page lists
	matched   bool   // the chosen row names the wanted version
}

// fetchSlug runs the whole chain for one candidate app page: the release for the version, then,
// if that one holds nothing usable, any other release of the same version.
func (c *Client) fetchSlug(ctx context.Context, req AppRequest, slug string) (f release, rel string, err error) {
	t := patches.NewTarget(req.Version, req.Codes)
	var rp *Page
	if req.ReleaseURL != "" && slug == req.KnownSlug {
		if rp, err = c.F.Page(ctx, req.ReleaseURL, c.base()+"/"); err == nil {
			rel = req.ReleaseURL
		} else if !errors.Is(err, ErrNotFound) {
			return release{}, "", err
		}
	}
	if rp == nil {
		if rel, rp, err = c.findRelease(ctx, slug, t); err != nil {
			return release{}, "", err
		}
	}
	f, err = c.fromRelease(ctx, req, slug, t, rel, rp)
	if !errors.Is(err, ErrUnavailable) {
		return f, rel, err
	}
	// the same version can have a second release page
	c.pause(ctx, 2*time.Second, 6*time.Second)
	others, _, lerr := c.appReleases(ctx, slug, t)
	// "Only on Google Play" is final, so it is not said while a second page could not be looked at.
	unsure := func(why error) bool { return errors.Is(err, ErrPlayStore) && errors.Is(why, ErrBlocked) }
	if lerr != nil {
		if unsure(lerr) {
			return f, rel, lerr
		}
		return f, rel, err
	}
	for _, u := range others {
		if u == rel {
			continue
		}
		c.pause(ctx, 2*time.Second, 6*time.Second)
		p, perr := c.F.Page(ctx, u, c.base()+"/")
		if perr != nil {
			if unsure(perr) {
				return f, rel, perr
			}
			break
		}
		next, nerr := c.fromRelease(ctx, req, slug, t, u, p)
		if nerr == nil {
			return next, u, nil
		}
		if !errors.Is(nerr, ErrUnavailable) && !errors.Is(nerr, ErrNotFound) {
			return next, u, nerr
		}
	}
	return f, rel, err
}

// fromRelease downloads the first of a release's candidates that Accept takes.
func (c *Client) fromRelease(ctx context.Context, req AppRequest, slug string, t patches.Target, rel string, rp *Page) (f release, err error) {
	if !strings.Contains(rp.Raw, req.Package) {
		return f, fmt.Errorf("%w: %s is a different app (page never mentions %s)", ErrNotFound, slug, req.Package)
	}
	kind := ErrUnavailable
	rows := Variants(rp)
	f.available, f.offered = abisOf(rows), describe(rows)
	slog.Info("apkmirror release page", "url", rel, "offers", f.offered)
	var cands []candidate
	switch {
	case len(rows) == 0:
		// a release with a single file has no table: the download button is on this page
		if btn, err := downloadButton(rp); err != nil || (!strings.Contains(btn, "/download/") && !isFile(btn)) {
			return f, fmt.Errorf("%w: no variants and no download button on the release page", ErrNotFound)
		}
		cands = []candidate{{}}
		f.matched = true
	default:
		if cands, err = candidates(rp, rows, t, req.SDK, req.ABIs); err != nil {
			if errors.Is(err, ErrNoBuild) {
				return f, &NoBuildError{Available: f.available, Err: err}
			}
			if errors.Is(err, ErrUnavailable) {
				saveDebugPage(req, rp)
			}
			return f, err
		}
		f.matched = cands[0].match != unnamed
	}
	if req.DryRun {
		f.path = rel
		return f, nil
	}
	var why []string
	for _, cand := range cands {
		key, what := cand.Href, cand.String()
		if key == "" {
			key, what = rel, "the release's only file"
		}
		if req.Rejected != nil {
			if reason := req.Rejected(key); reason != "" {
				why = append(why, what+": "+reason+", not downloaded again")
				continue
			}
		}
		if req.Downloads != nil && *req.Downloads >= MaxDownloads {
			why = append(why, fmt.Sprintf("stopped after %d downloads", MaxDownloads))
			break
		}
		path, err := c.download(ctx, req, slug, rel, rp, cand.Href)
		if errors.Is(err, ErrUnavailable) {
			if errors.Is(err, ErrPlayStore) {
				kind = ErrPlayStore
			}
			why = append(why, what+": "+err.Error())
			continue
		}
		if err != nil {
			return f, err
		}
		if req.Accept != nil {
			if err := req.Accept(key, path); err != nil {
				_ = os.Remove(path)
				saveDebugPage(req, rp)
				if !errors.Is(err, ErrWrongFile) {
					return f, err
				}
				why = append(why, what+": "+err.Error())
				continue
			}
		}
		f.path = path
		return f, nil
	}
	saveDebugPage(req, rp)
	offered := f.offered
	if offered == "" {
		offered = "a single file"
	}
	return f, fmt.Errorf("%w: %s (the release offers %s)", kind, strings.Join(why, "; "), offered)
}

// saveDebugPage keeps the release page of a failed search, one per app, for working out why.
func saveDebugPage(req AppRequest, p *Page) {
	if req.DebugDir == "" || os.MkdirAll(req.DebugDir, 0o750) != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(req.DebugDir, filepath.Base(req.Package)+".html"), []byte(p.Raw), 0o600)
}

// download gets one variant's file; href "" is the single file on the release page itself.
func (c *Client) download(ctx context.Context, req AppRequest, slug, rel string, rp *Page, href string) (string, error) {
	c.pause(ctx, 2*time.Second, 6*time.Second)
	page, variant := rp, rel
	variantKey := "single" // which variant this is, so different builds never share a cache name
	if href != "" {
		variantKey, variant = href, c.base()+href
		var err error
		if page, err = c.F.Page(ctx, variant, rel); err != nil {
			return "", err
		}
	}
	if leadsToPlayStore(page) {
		return "", ErrPlayStore
	}
	btn, err := downloadButton(page)
	if err != nil {
		return "", fmt.Errorf("%w: no download is offered for this variant", ErrUnavailable)
	}
	fl, from := btn, variant
	if !isFile(btn) { // most variants have one more page between the button and the file; some have none
		c.pause(ctx, 2*time.Second, 6*time.Second)
		from = c.base() + btn
		dp, err := c.F.Page(ctx, from, variant)
		if err != nil {
			return "", err
		}
		if fl, err = fileLink(dp); err != nil {
			return "", err
		}
	}
	c.pause(ctx, 2*time.Second, 4*time.Second)
	h := fnv.New32a()
	_, _ = h.Write([]byte(variantKey))
	dest := filepath.Join(req.DestDir, fmt.Sprintf("%s-%s-%08x.apkm", slugFile(slug), patches.Slug(req.Version), h.Sum32()))
	if have := existing(dest); have != "" {
		return have, nil // the same release and variant is already cached
	}
	if err := c.F.File(ctx, c.base()+fl, from, dest); err != nil {
		return "", err
	}
	if req.Downloads != nil {
		*req.Downloads++
	}
	return fixExtension(dest), nil
}

// existing returns dest (or its plain-APK twin) if it is already on disk.
func existing(dest string) string {
	for _, p := range []string{dest, strings.TrimSuffix(dest, filepath.Ext(dest)) + ".apk"} {
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			return p
		}
	}
	return ""
}

// fixExtension renames a plain APK (AndroidManifest.xml at the top) from .apkm to .apk, since
// Morphe merges split bundles by extension.
func fixExtension(path string) string {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return path
	}
	plain := false
	for _, f := range zr.File {
		if f.Name == "AndroidManifest.xml" {
			plain = true
			break
		}
	}
	_ = zr.Close()
	if !plain {
		return path
	}
	apk := strings.TrimSuffix(path, filepath.Ext(path)) + ".apk"
	if os.Rename(path, apk) != nil {
		return path
	}
	return apk
}

func slugFile(slug string) string { return strings.ReplaceAll(slug, "/", "_") }

// Fetch downloads the bundle: the known and hinted app pages first, then search results.
// ErrBlocked is returned as soon as it happens so the caller can rotate or back off.
func (c *Client) Fetch(ctx context.Context, req AppRequest) (Result, error) {
	c.pause(ctx, time.Second, 3*time.Second)
	if g, ok := c.F.(*Gated); !ok || g.needsWarmup() { // warm-up: cookies before deep pages
		if _, err := c.F.Page(ctx, c.base()+"/", ""); err != nil {
			return Result{}, err
		}
		if ok {
			g.warmed()
		}
	}
	tried := map[string]bool{}
	var lastNotFound error
	try := func(slug string) (Result, bool, error) {
		if slug == "" || tried[slug] {
			return Result{}, false, nil
		}
		tried[slug] = true
		c.pause(ctx, 2*time.Second, 6*time.Second)
		f, rel, err := c.fetchSlug(ctx, req, slug)
		if nb, ok := errors.AsType[*NoBuildError](err); ok {
			nb.Slug, nb.ReleaseURL = slug, rel
		}
		switch {
		case err == nil:
			return Result{Path: f.path, Slug: slug, ReleaseURL: rel, Available: f.available, Offered: f.offered, Matched: f.matched}, true, nil
		case errors.Is(err, ErrNotFound):
			slog.Info("apkmirror candidate rejected", "slug", slug, "err", err)
			if !errors.Is(lastNotFound, ErrIncompatible) { // that one says more than what the search finds after it
				lastNotFound = err
			}
			return Result{}, false, nil
		}
		return Result{}, false, err
	}
	for _, slug := range []string{req.KnownSlug, req.Hint} {
		if r, ok, err := try(slug); ok || err != nil {
			return r, err
		}
	}
	cands, err := c.Candidates(ctx, req.Package, req.Name)
	if err != nil {
		return Result{}, err
	}
	for _, slug := range cands {
		if r, ok, err := try(slug); ok || err != nil {
			return r, err
		}
	}
	if lastNotFound != nil {
		return Result{}, lastNotFound
	}
	return Result{}, fmt.Errorf("%w: no APKMirror page found for %s", ErrNotFound, req.Package)
}

var genericWords = map[string]bool{"android": true, "tv": true, "app": true, "com": true, "org": true, "net": true,
	"the": true, "www": true, "mobile": true, "player": true, "production": true}

// tokens returns lowercase words that identify an app, for matching search results.
func tokens(pkg, name string) []string {
	var out []string
	add := func(w string) {
		w = strings.ToLower(w)
		if len(w) >= 2 && !genericWords[w] {
			out = append(out, w)
		}
	}
	for _, w := range regexp.MustCompile(`[A-Za-z0-9]+`).FindAllString(name, -1) {
		add(w)
	}
	for _, seg := range regexp.MustCompile(`[A-Za-z0-9]+`).FindAllString(pkg, -1) { // mitele_xdk is two words
		if len(seg) >= 4 {
			add(seg)
		}
	}
	return out
}

// matches reports whether a publisher/app path contains one of the identifying tokens as a
// whole word (so "fox" does not match "firefox"). Longer tokens may also match across the
// dashes of the path ("formulaone" in "formula-one").
func matches(slug string, toks []string) bool {
	words := map[string]bool{}
	for _, w := range regexp.MustCompile(`[a-z0-9]+`).FindAllString(strings.ToLower(slug), -1) {
		words[w] = true
	}
	joined := strings.ReplaceAll(strings.ToLower(slug), "-", "")
	joined = strings.ReplaceAll(joined, "/", "")
	for _, t := range toks {
		if words[t] || (len(t) >= 7 && strings.Contains(joined, t)) {
			return true
		}
	}
	return false
}

// Candidates searches APKMirror by package id and returns up to four publisher/app paths
// that look like this app, Android TV pages first. Results are only guesses: the release
// page must also name the package, and the downloaded file is verified.
func (c *Client) Candidates(ctx context.Context, pkg, name string) ([]string, error) {
	c.pause(ctx, 2*time.Second, 6*time.Second)
	q := url.Values{"post_type": {"app_release"}, "searchtype": {"apk"}, "s": {pkg}}
	p, err := c.F.Page(ctx, c.base()+"/?"+q.Encode(), c.base()+"/")
	if err != nil {
		return nil, err
	}
	toks := tokens(pkg, name)
	seen := map[string]bool{}
	var tv, other []string
	// the results column only: the sidebar's popular apps (all of google-inc's among them) are on
	// every page
	results := first(p.Doc, func(n *html.Node) bool { return attr(n, "id") == "content" })
	if results == nil {
		results = p.Doc
	}
	for _, a := range find(results, isA) {
		m := regexp.MustCompile(`^/apk/([^/]+/[^/]+)/`).FindStringSubmatch(attr(a, "href"))
		if len(m) == 0 || seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		if !matches(m[1], toks) {
			continue
		}
		if strings.Contains(m[1], "android-tv") {
			tv = append(tv, m[1])
		} else {
			other = append(other, m[1])
		}
	}
	out := slices.Concat(tv, other)
	if len(out) > 4 {
		out = out[:4]
	}
	return out, nil
}

// Options tune Download.
type Options struct {
	FlareURL    string          // use a FlareSolverr sidecar instead of direct requests
	ProfileHint string          // browser profile that last worked
	Backoff     []time.Duration // waits between blocked attempts (default 30s, 90s)
	Base        string
	Sleep       func(ctx context.Context, lo, hi time.Duration)
	// Gate, when set, carries every request: one at a time, spaced, with a shared cool-down.
	// With a Gate, a block is not retried on another profile (the cool-down applies to all).
	Gate     *Gate
	Priority Priority
}

var (
	sessMu   sync.Mutex
	sessions = map[string]*Gated{}
)

// session returns the long-lived gated fetcher for a route, so cookies and the warm-up are reused.
func session(o Options, key string, mk func() Fetcher) *Gated {
	sessMu.Lock()
	defer sessMu.Unlock()
	k := fmt.Sprintf("%p|%s|%s|%d", o.Gate, key, o.Base, o.Priority)
	if g, ok := sessions[k]; ok {
		return g
	}
	g := &Gated{F: mk(), G: o.Gate, Prio: o.Priority}
	sessions[k] = g
	return g
}

// Download gets the bundle. Direct mode rotates through browser profiles when blocked; with
// FlareURL set it makes one attempt through the sidecar. It returns what worked ("chrome",
// "flaresolverr", ...) for the caller to remember.
func Download(ctx context.Context, req AppRequest, o Options) (Result, string, error) {
	if o.Gate != nil {
		name := o.ProfileHint
		if o.FlareURL != "" {
			name = "flaresolverr"
		}
		var g *Gated
		if o.FlareURL != "" {
			g = session(o, "flare|"+o.FlareURL, func() Fetcher { return NewFlare(o.FlareURL) })
		} else {
			p := Profiles[0]
			for _, q := range Profiles {
				if q.Name == o.ProfileHint {
					p = q
				}
			}
			name = p.Name
			g = session(o, "direct|"+p.Name, func() Fetcher { return NewDirect(p) })
		}
		r, err := (&Client{F: g, Base: o.Base, Sleep: o.Sleep}).Fetch(ctx, req)
		return r, name, err
	}
	if o.FlareURL != "" {
		c := &Client{F: NewFlare(o.FlareURL), Base: o.Base, Sleep: o.Sleep}
		r, err := c.Fetch(ctx, req)
		return r, "flaresolverr", err
	}
	backoff := o.Backoff
	if backoff == nil {
		backoff = []time.Duration{30 * time.Second, 90 * time.Second}
	}
	order := append([]Profile{}, Profiles...)
	for i, p := range order {
		if p.Name == o.ProfileHint && i > 0 {
			order = append([]Profile{p}, append(order[:i:i], order[i+1:]...)...)
			break
		}
	}
	var last error
	for i, p := range order {
		c := &Client{F: NewDirect(p), Base: o.Base, Sleep: o.Sleep}
		r, err := c.Fetch(ctx, req)
		if err == nil {
			return r, p.Name, nil
		}
		last = err
		if !errors.Is(err, ErrBlocked) {
			return Result{}, p.Name, err
		}
		if i < len(order)-1 {
			wait := backoff[min(i, len(backoff)-1)]
			wait = time.Duration(float64(wait) * (0.8 + 0.5*rand.Float64())) //nolint:gosec // jitter, not security
			slog.Warn("blocked; backing off", "profile", p.Name, "wait", wait.Round(time.Second), "err", err)
			sleep(ctx, wait)
		}
	}
	return Result{}, "", last
}

// Probe finds out which CPU builds an app version offers without downloading anything. It
// returns what the release lists, or nothing when APKMirror does not say (or cannot be reached).
func Probe(ctx context.Context, req AppRequest, o Options) (Result, error) {
	req.DryRun = true
	res, _, err := Download(ctx, req, o)
	if err == nil {
		return res, nil
	}
	if nb, ok := errors.AsType[*NoBuildError](err); ok {
		// the release exists; it just has no build for the default CPU
		return Result{Slug: nb.Slug, ReleaseURL: nb.ReleaseURL, Available: nb.Available}, nil
	}
	return Result{}, err
}
