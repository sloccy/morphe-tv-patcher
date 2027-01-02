// Package sources finds a verified app bundle: a file you dropped in, the cache, APKMirror
// (direct, then through FlareSolverr). The first file that passes every check
// wins. Nothing is ever downgraded: if the newest supported version cannot be found, that is
// reported instead of falling back to an older one.
package sources

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/sloccy/morphe-tv-patcher/internal/abi"
	"github.com/sloccy/morphe-tv-patcher/internal/apkmirror"
	"github.com/sloccy/morphe-tv-patcher/internal/flaresolverr"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
	"github.com/sloccy/morphe-tv-patcher/internal/verify"
)

// TurnedAway is what is recorded and shown for a FetchError that is Blocked; the log has the details.
const TurnedAway = "APKMirror is not letting the server download at the moment"

// ErrPlayStore is what is recorded and shown for a FetchError that is PlayStore: only a person can help.
var ErrPlayStore = errors.New("APKMirror has no file for it, only a link to Google Play")

// ErrMissing is what is recorded and shown for a FetchError that is Missing.
var ErrMissing = errors.New("this version is not on APKMirror, or not yet")

// App is what to fetch.
type App struct {
	Package      string
	Name         string
	Version      string
	Codes        []uint32 // version codes the patches accept for Version; empty means any
	Sources      []string // "apkmirror" is the only network source; empty means the default
	SignerPin    string   // from a settings override; otherwise the recorded signer is used
	SlugOverride string
	ABIs         []string // the device's ABIs in order of preference; nil = the 32-bit default
	AllowPhone   bool     // accept phone builds (no Android TV launcher)
}

// Env holds the dependencies (functions so tests can fake the network).
type Env struct {
	InputDir  string // <InputDir>/<package>/ is the drop folder
	CacheDir  string
	DebugDir  string // where APKMirror pages of failed searches are kept; empty = nowhere
	Store     *store.Store
	FlareURL  string
	Gate      *apkmirror.Gate // paces direct APKMirror requests (nil = unpaced, for tests)
	FlareGate *apkmirror.Gate // paces requests made through FlareSolverr
	DirectOK  bool            // APKMirror direct requests allowed
	// AllowUnverified accepts files when apksigner is not installed (ALLOW_UNVERIFIED_SIGNATURES).
	AllowUnverified bool

	Mirror func(context.Context, apkmirror.AppRequest, apkmirror.Options) (apkmirror.Result, string, error)
	Verify func(ctx context.Context, path string, w verify.Want) (*verify.Verified, error)
}

// DefaultEnv wires the real implementations.
func DefaultEnv() Env {
	return Env{
		DirectOK: true,
		Mirror:   apkmirror.Download,
		Verify:   verify.Verify,
	}
}

// Fetched is a verified bundle.
type Fetched struct {
	*verify.Verified
	Detail        string   // "dropfolder", "cache", "apkmirror (chrome)", ...
	LearnedSigner bool     // first time we recorded this app's signer
	Available     []string // CPU builds the release page listed; empty when no page was read or it did not say
}

// FetchError says why nothing worked. Fatal means a wrong or tampered file was seen.
type FetchError struct {
	Attempts []string
	Fatal    bool
	// NoBuild means the release exists but has no build for the device's CPU: not a download
	// problem, so it must not feed the "cannot download" alert counters.
	NoBuild bool
	// Blocked means nothing is wrong except that APKMirror turned us away, which passes.
	Blocked bool
	// Missing means nothing is wrong except that APKMirror does not have this version.
	Missing bool
	// PlayStore means APKMirror only links to Google Play for this version.
	PlayStore bool
	// Available lists the CPU builds the release does offer, when a source reported them.
	Available []string
}

func (e *FetchError) Error() string {
	if len(e.Attempts) == 0 {
		return "no source available"
	}
	return strings.Join(e.Attempts, "; ")
}

var bundleExt = map[string]bool{".apkm": true, ".xapk": true, ".apks": true, ".apk": true}

// Fetch finds, downloads and verifies the app at a.Version. sdk is the device API level (0 unknown).
func Fetch(ctx context.Context, e *Env, a App, sdk int) (*Fetched, error) {
	pinned := a.SignerPin
	if pinned == "" {
		pinned = e.Store.App(a.Package).SignerSHA256
	}
	var attempts, fatals []string
	noBuild, playStore := false, false
	want := func(source string) verify.Want {
		return verify.Want{Package: a.Package, Version: a.Version, Codes: a.Codes, Source: source, Pinned: pinned, ABIs: a.ABIs,
			AllowPhone: a.AllowPhone, AllowUnverified: e.AllowUnverified}
	}
	var seenAvail []string // what a release page said it offers (kept even when nothing was usable)
	finish := func(v *verify.Verified, detail string) *Fetched {
		learned := pinned == ""
		if learned {
			_ = e.Store.UpdateApp(a.Package, func(s *store.AppState) { s.SignerSHA256 = v.Signer })
			slog.Warn("recorded signer for app (pin it with signer_sha256 to lock it in)", "package", a.Package, "signer", v.Signer)
		}
		// Available comes from a release page only. The file's own CPUs (v.ABIs) say nothing about
		// the release's other builds.
		return &Fetched{Verified: v, Detail: detail, LearnedSigner: learned, Available: seenAvail}
	}
	blocked, missing := true, true // as long as nothing else went wrong
	note := func(label string, err error) {
		if !errors.Is(err, apkmirror.ErrBlocked) || errors.Is(err, flaresolverr.ErrUnavailable) {
			blocked = false
		}
		missing = missing && errors.Is(err, apkmirror.ErrNotFound) && !errors.Is(err, apkmirror.ErrNoBuild) && !errors.Is(err, apkmirror.ErrIncompatible)
		playStore = playStore || errors.Is(err, apkmirror.ErrPlayStore)
		if errors.Is(err, apkmirror.ErrNoBuild) {
			noBuild = true
		}
		if nb, ok := errors.AsType[*apkmirror.NoBuildError](err); ok && len(nb.Available) > 0 {
			seenAvail = nb.Available
		}
		if ve, ok := errors.AsType[*verify.Error](err); ok {
			noBuild = noBuild || ve.Kind == verify.KindArch
			if ve.Fatal() {
				fatals = append(fatals, fmt.Sprintf("%s: %v", label, err))
				slog.Warn("source failed", "source", label, "err", err)
				return
			}
		}
		attempts = append(attempts, fmt.Sprintf("%s: %v", label, err))
		slog.Warn("source failed", "source", label, "err", err)
	}

	// 1. files you dropped in, 2. the cache. A file that matches the device's best ABI wins at
	// once; otherwise keep the best seen and look online for a better one.
	var bestLocal *Fetched
	for _, loc := range []struct{ dir, label string }{
		{filepath.Join(e.InputDir, a.Package), verify.SourceDropFolder},
		{e.CacheDir, "cache"},
	} {
		entries, _ := os.ReadDir(loc.dir)
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, en := range entries {
			if en.IsDir() || !bundleExt[filepath.Ext(en.Name())] {
				continue
			}
			p := filepath.Join(loc.dir, en.Name())
			v, err := e.Verify(ctx, p, want(loc.label))
			if err == nil {
				if loc.label == verify.SourceDropFolder && pinned == "" {
					slog.Warn("manual file accepted with no signer on record", "package", a.Package)
				}
				if v.Rank == 0 {
					return finish(v, loc.label), nil
				}
				if bestLocal == nil || v.Rank < bestLocal.Rank {
					bestLocal = &Fetched{Verified: v, Detail: loc.label}
				}
				continue
			}
			if ve, ok := errors.AsType[*verify.Error](err); ok {
				// an old version is expected; the cache is shared by every app, and its files
				// may be for another CPU
				if ve.Kind == verify.KindVersion || (loc.label == "cache" && (ve.Kind == verify.KindUnpinned || ve.Kind == verify.KindPackage || ve.Kind == verify.KindArch)) {
					continue
				}
			}
			note(loc.label+" "+en.Name(), err)
		}
	}
	// withBest returns the downloaded file unless a local one matches the device better.
	withBest := func(f *Fetched) (*Fetched, error) {
		if bestLocal != nil && bestLocal.Rank < f.Rank {
			return finish(bestLocal.Verified, bestLocal.Detail), nil
		}
		return f, nil
	}

	// A cached or dropped file that is as good as any build the release offers ends the search:
	// there is nothing better to fetch, so APKMirror is not visited at all.
	if bestLocal != nil {
		if builds, known := e.Store.Builds(a.Package, a.Version); known {
			if best, ok := abi.BestRank(builds, a.ABIs); ok && bestLocal.Rank <= best {
				slog.Info("using the file already on disk; the release offers nothing better", "package", a.Package, "version", a.Version, "from", bestLocal.Detail)
				return finish(bestLocal.Verified, bestLocal.Detail), nil
			}
		}
	}

	// 3+. downloads
	accepted := map[string]*verify.Verified{} // files APKMirror's search already had verified
	download := func(label, source string, fn func() (string, string, error)) *Fetched {
		path, detail, err := fn()
		if err != nil {
			note(label, err)
			return nil
		}
		v, err := accepted[path], error(nil)
		if v == nil {
			v, err = e.Verify(ctx, path, want(source))
		}
		if err != nil {
			_ = os.Remove(path)
			note(label, err)
			return nil
		}
		return finish(v, detail)
	}
	srcs := a.Sources
	if len(srcs) == 0 {
		srcs = []string{"apkmirror"}
	}
	app := e.Store.App(a.Package)
	slug := a.SlugOverride
	if slug == "" {
		slug = app.Slug
	}
	downloads := 0
	target := patches.NewTarget(a.Version, a.Codes)
	req := apkmirror.AppRequest{Package: a.Package, Name: a.Name, Version: a.Version, Codes: a.Codes, KnownSlug: slug,
		Downloads: &downloads, DebugDir: e.DebugDir,
		// a file that turns out to be another build or CPU is noted and the next variant tried
		Accept: func(variant, path string) error {
			v, err := e.Verify(ctx, path, want(verify.SourceAPKMirror))
			if err == nil {
				accepted[path] = v
				return nil
			}
			ve, ok := errors.AsType[*verify.Error](err)
			if !ok || (ve.Kind != verify.KindVersion && ve.Kind != verify.KindArch) {
				return err
			}
			if f := ve.Facts; f != nil {
				_ = e.Store.SetMirrorFile(a.Package, variant, store.MirrorFile{Version: f.Version, Code: f.VersionCode, ABIs: slices.Sorted(maps.Keys(f.ABIs))})
			}
			return fmt.Errorf("%w: %w", apkmirror.ErrWrongFile, err)
		},
		Rejected: func(variant string) string {
			f, ok := e.Store.MirrorFile(a.Package, variant)
			if !ok {
				return ""
			}
			have := map[string]bool{}
			for _, x := range f.ABIs {
				have[x] = true
			}
			if _, runs := abi.Rank(have, a.ABIs); runs && target.Matches(f.Version, f.Code) {
				return ""
			}
			return fmt.Sprintf("holds %s (code %d) %s", f.Version, f.Code, strings.Join(f.ABIs, "+"))
		},
		Hint: apkmirror.Hints[a.Package], ReleaseURL: e.Store.ReleaseURL(a.Package, a.Version), SDK: sdk, DestDir: e.CacheDir,
		ABIs: a.ABIs, AllowPhone: a.AllowPhone}
	for _, src := range srcs {
		if src != "apkmirror" {
			continue
		}
		run := func(label string, o apkmirror.Options) *Fetched {
			return download(label, verify.SourceAPKMirror, func() (string, string, error) {
				res, used, err := e.Mirror(ctx, req, o)
				if err != nil {
					return "", "", err
				}
				if len(res.Available) > 0 {
					seenAvail = res.Available
				}
				_ = e.Store.UpdateApp(a.Package, func(s *store.AppState) { s.Slug = res.Slug })
				_ = e.Store.SetReleaseURL(a.Package, a.Version, res.ReleaseURL)
				if o.FlareURL == "" {
					_ = e.Store.SetLastProfile(used)
				}
				return res.Path, "apkmirror (" + used + ")", nil
			})
		}
		if e.DirectOK {
			if f := run("apkmirror", apkmirror.Options{ProfileHint: e.Store.LastProfile(), Gate: e.Gate, Priority: apkmirror.Foreground}); f != nil {
				return withBest(f)
			}
		}
		if e.FlareURL != "" {
			if f := run("apkmirror via flaresolverr", apkmirror.Options{FlareURL: e.FlareURL, Gate: e.FlareGate, Priority: apkmirror.Foreground}); f != nil {
				return withBest(f)
			}
		}
	}
	if bestLocal != nil { // downloads failed or found nothing, but a usable (if not ideal) file exists
		return finish(bestLocal.Verified, bestLocal.Detail), nil
	}
	return nil, &FetchError{Attempts: append(attempts, fatals...), Fatal: len(fatals) > 0, NoBuild: noBuild && len(fatals) == 0, Blocked: blocked && len(attempts) > 0, Missing: missing && len(attempts) > 0,
		PlayStore: playStore && len(fatals) == 0, Available: seenAvail}
}
