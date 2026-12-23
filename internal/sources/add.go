package sources

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/verify"
)

// Wanted is one version of an app that the patches accept.
type Wanted struct {
	Version string
	Codes   []uint32
}

// anyABIs judges an added file before it is known which TV will take it; Fetch checks that.
var anyABIs = []string{"arm64-v8a", "armeabi-v7a", "armeabi", "x86_64", "x86"}

// Add checks a file the user got themselves and, if it holds one of the wanted versions, keeps it
// in the app's drop folder. It returns that version.
func Add(ctx context.Context, e *Env, a App, wanted []Wanted, ext string, r io.Reader) (string, error) {
	ext = strings.ToLower(ext)
	if !bundleExt[ext] {
		return "", fmt.Errorf("not an app file: it must end in .apk, .apkm, .xapk or .apks, not %q", ext)
	}
	dir := filepath.Join(e.InputDir, a.Package)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	// outside the app's folder, so a run never picks up a half-written file
	tmp, err := os.CreateTemp(e.InputDir, ".adding-*"+ext)
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone already once renamed
	_, err = io.Copy(tmp, r)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return "", fmt.Errorf("receiving the file: %w", err)
	}

	pinned := a.SignerPin
	if pinned == "" {
		pinned = e.Store.App(a.Package).SignerSHA256
	}
	var last error
	var versions []string
	for _, w := range wanted {
		_, err := e.Verify(ctx, tmp.Name(), verify.Want{Package: a.Package, Version: w.Version, Codes: w.Codes, Source: verify.SourceDropFolder,
			Pinned: pinned, ABIs: anyABIs, AllowPhone: a.AllowPhone, AllowUnverified: e.AllowUnverified})
		if err == nil {
			return w.Version, os.Rename(tmp.Name(), filepath.Join(dir, "added-"+patches.Slug(w.Version)+ext))
		}
		last = err
		versions = append(versions, w.Version)
		if ve, ok := errors.AsType[*verify.Error](err); !ok || ve.Kind != verify.KindVersion {
			return "", err
		}
	}
	if len(versions) > 1 {
		return "", fmt.Errorf("%w (the patches accept %s)", last, strings.Join(versions, " or "))
	}
	return "", last
}
