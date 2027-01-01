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
	versions := make([]string, 0, len(wanted))
	for _, w := range wanted {
		versions = append(versions, w.Version)
	}
	var last error
	for _, w := range wanted {
		_, err := e.Verify(ctx, tmp.Name(), verify.Want{Package: a.Package, Version: w.Version, Codes: w.Codes, Source: verify.SourceDropFolder,
			Pinned: pinned, ABIs: anyABIs, AllowPhone: a.AllowPhone, AllowUnverified: e.AllowUnverified})
		if err == nil {
			return w.Version, os.Rename(tmp.Name(), filepath.Join(dir, "added-"+patches.Slug(w.Version)+ext))
		}
		if ve, ok := errors.AsType[*verify.Error](err); !ok || ve.Kind != verify.KindVersion {
			return "", inWords(err)
		}
		last = err
	}
	holds := "another version"
	if ve, ok := errors.AsType[*verify.Error](last); ok && ve.Facts != nil {
		holds = fmt.Sprintf("version %s (code %d)", ve.Facts.Version, ve.Facts.VersionCode)
	}
	return "", fmt.Errorf("this file holds %s; the patches need %s", holds, strings.Join(versions, " or "))
}

// inWords says what is wrong with a file to the person who just picked it.
func inWords(err error) error {
	ve, ok := errors.AsType[*verify.Error](err)
	if !ok {
		return fmt.Errorf("this file is damaged or incomplete; download it again (%w)", err)
	}
	switch ve.Kind {
	case verify.KindPackage:
		return fmt.Errorf("this is the file of another app (%w)", err)
	case verify.KindFormat:
		return fmt.Errorf("this is not an app file, or the download is incomplete (%w)", err)
	case verify.KindLeanback:
		return fmt.Errorf("this is the phone version; get the Android TV one (%w)", err)
	case verify.KindSignature:
		return fmt.Errorf("this file is not signed by the app's publisher, so it may have been tampered with and is not used (%w)", err)
	default:
		return err
	}
}
