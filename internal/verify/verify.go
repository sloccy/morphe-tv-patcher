// Package verify runs the checks every candidate app file must pass, whatever its source:
// right package and version, an Android TV launcher, armeabi-v7a, and the publisher's
// signing certificate.
package verify

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/abi"
	"github.com/sloccy/morphe-tv-patcher/internal/apk"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
)

// maxBaseAPK bounds how much we extract from a bundle (a decompression-bomb guard).
const maxBaseAPK = 1 << 30

// Kind classifies a failed check.
type Kind string

const (
	KindVersion   Kind = "version"
	KindPackage   Kind = "package"
	KindLeanback  Kind = "leanback"
	KindArch      Kind = "arch"
	KindSignature Kind = "signature"
	KindFormat    Kind = "format"
	KindUnpinned  Kind = "unpinned"
	// KindUnverifiable means the signature could not be checked at all (no apksigner installed).
	KindUnverifiable Kind = "unverifiable"
)

// Error is a failed check.
type Error struct {
	Kind  Kind
	Msg   string
	Facts *Facts // what the file held, set for a wrong version or CPU
}

func (e *Error) Error() string { return string(e.Kind) + ": " + e.Msg }

// Fatal errors mean "wrong or tampered app", never "try again later".
func (e *Error) Fatal() bool {
	return e.Kind == KindSignature || e.Kind == KindLeanback || e.Kind == KindPackage ||
		e.Kind == KindUnverifiable // retrying will not make apksigner appear
}

// Sources trusted to establish a signer when none is on record yet.
const (
	SourceAPKMirror  = "apkmirror"
	SourceDropFolder = "dropfolder"
)

// Verified is a file that passed every check.
type Verified struct {
	Path    string
	Source  string
	Signer  string
	Package string
	Version string
	Rank    int      // how well the bundle's native code matches the device (0 = its best ABI)
	ABIs    []string // native code in the bundle (empty when it has none)
}

// Want is what a file has to be.
type Want struct {
	Package string
	Version string
	Codes   []uint32 // version codes the patches accept for Version; empty means any
	Source  string   // where the file came from (decides whether an unknown signer is acceptable)
	Pinned  string   // signer on record, may be empty
	ABIs    []string // the device's ABIs in order of preference; empty means the 32-bit default
	// AllowPhone accepts builds without an Android TV launcher (phone apps). Off by default.
	AllowPhone bool
	// AllowUnverified accepts a file when apksigner is not installed, so no signature can be
	// checked cryptographically. Off by default (ALLOW_UNVERIFIED_SIGNATURES).
	AllowUnverified bool
}

// Facts are what Inspect learned from a file.
type Facts struct {
	Package     string
	Version     string
	VersionCode uint32
	Leanback    bool
	ABIs        map[string]bool
	Signer      string
	SignerOK    *bool // apksigner verdict; nil when apksigner is not installed
	SignerNotes string
}

var abiSplit = regexp.MustCompile(`(?:^|/)(?:split_)?config\.(armeabi_v7a|arm64_v8a|x86_64|x86)\.apk$`)

// topAPKs lists a bundle's top-level *.apk entries: the base plus the splits.
func topAPKs(zr *zip.Reader) []*zip.File {
	var tops []*zip.File
	for _, f := range zr.File {
		if !strings.Contains(f.Name, "/") && strings.HasSuffix(f.Name, ".apk") {
			tops = append(tops, f)
		}
	}
	return tops
}

// PickBase chooses the main APK inside a bundle. APKMirror names it base.apk; other XAPK layouts
// name it <package>.apk and call the splits config.*.apk (so the largest file is a split).
func PickBase(zr *zip.Reader) (*zip.File, error) {
	tops := topAPKs(zr)
	for _, f := range tops {
		if f.Name == "base.apk" {
			return f, nil
		}
	}
	for _, f := range zr.File {
		if f.Name == "manifest.json" {
			if rc, err := f.Open(); err == nil {
				var m struct {
					Package string `json:"package_name"`
				}
				_ = json.NewDecoder(io.LimitReader(rc, 1<<20)).Decode(&m)
				_ = rc.Close()
				for _, t := range tops {
					if m.Package != "" && t.Name == m.Package+".apk" {
						return t, nil
					}
				}
			}
		}
	}
	var best *zip.File
	for _, t := range tops {
		if strings.HasPrefix(t.Name, "config.") || strings.HasPrefix(t.Name, "split_config.") {
			continue
		}
		if best == nil || t.UncompressedSize64 > best.UncompressedSize64 {
			best = t
		}
	}
	if best == nil {
		return nil, &Error{Kind: KindFormat, Msg: "no base apk inside bundle"}
	}
	return best, nil
}

// Inspect reads the facts about a bundle or a plain .apk.
func Inspect(ctx context.Context, path string) (*Facts, error) {
	return inspect(ctx, path, func(*Facts) error { return nil })
}

// inspect is Inspect, except that it stops with the error of early, which sees everything but the
// signer. Checking signatures takes seconds per file, and most files looked at are of another app.
func inspect(ctx context.Context, path string, early func(*Facts) error) (*Facts, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, &Error{Kind: KindFormat, Msg: "not a zip/apk"}
	}
	defer func() { _ = zr.Close() }()

	// A name may appear only once: Go reads the first entry of a duplicate pair and Java the last,
	// so a bundle carrying base.apk twice could have one copy verified and the other patched.
	seen := make(map[string]bool, len(zr.File))
	for _, f := range zr.File {
		if seen[f.Name] {
			return nil, &Error{Kind: KindFormat, Msg: "duplicate entry " + f.Name}
		}
		seen[f.Name] = true
	}

	abis := map[string]bool{}
	basePath := path
	var dir string
	var splits []*zip.File
	plain := false
	for _, f := range zr.File {
		if f.Name == "AndroidManifest.xml" {
			plain = true // a single APK, whatever it is called
			break
		}
	}
	if !plain {
		for _, f := range zr.File {
			if m := abiSplit.FindStringSubmatch(f.Name); m != nil {
				abis[strings.ReplaceAll(m[1], "_", "-")] = true
			}
		}
		bf, err := PickBase(&zr.Reader)
		if err != nil {
			return nil, err
		}
		for _, f := range topAPKs(&zr.Reader) {
			if f != bf {
				splits = append(splits, f)
			}
		}
		dir, err = os.MkdirTemp("", "base-*")
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.RemoveAll(dir) }()
		tmp := filepath.Join(dir, "base.apk")
		if err := extract(bf, tmp); err != nil {
			return nil, err
		}
		basePath = tmp
	}

	bz, err := zip.OpenReader(basePath)
	if err != nil {
		return nil, &Error{Kind: KindFormat, Msg: "base apk is not a zip"}
	}
	defer func() { _ = bz.Close() }()
	var manifest []byte
	for _, f := range bz.File {
		if strings.HasPrefix(f.Name, "lib/") {
			if parts := strings.Split(f.Name, "/"); len(parts) > 2 {
				abis[parts[1]] = true
			}
		}
		if f.Name == "AndroidManifest.xml" {
			rc, err := f.Open()
			if err != nil {
				return nil, &Error{Kind: KindFormat, Msg: err.Error()}
			}
			manifest, err = io.ReadAll(io.LimitReader(rc, 16<<20))
			_ = rc.Close()
			if err != nil {
				return nil, &Error{Kind: KindFormat, Msg: err.Error()}
			}
		}
	}
	m, err := apk.ParseManifest(manifest)
	if err != nil {
		return nil, &Error{Kind: KindFormat, Msg: "unreadable manifest: " + err.Error()}
	}
	f := &Facts{Package: m.Package, Version: m.VersionName, VersionCode: m.VersionCode, Leanback: m.Leanback, ABIs: abis}
	if err := early(f); err != nil {
		return nil, err
	}
	signer, ok, notes, err := signerFacts(ctx, basePath)
	if err != nil {
		return nil, err
	}
	f.Signer, f.SignerOK, f.SignerNotes = signer, ok, notes
	bad, why, err := checkSplits(ctx, dir, splits, signer)
	if err != nil {
		return nil, err
	}
	if bad != nil { // a split nobody can vouch for condemns the whole bundle
		f.SignerOK, f.SignerNotes = bad, why
	}
	return f, nil
}

// signerFacts reads one APK's certificate digest and apksigner's verdict. The digest comes from the
// signing block, falling back to the certificate apksigner printed (a v1-only APK has no block).
func signerFacts(ctx context.Context, path string) (signer string, ok *bool, notes string, err error) {
	fh, err := os.Open(path) //nolint:gosec // a file we just extracted or the caller's own path
	if err != nil {
		return "", nil, "", err
	}
	st, _ := fh.Stat()
	signer, serr := apk.SignerSHA256(fh, st.Size())
	_ = fh.Close()
	ok, notes, certs := runAPKSigner(ctx, path)
	if serr != nil && signer == "" {
		signer = certs
	}
	return signer, ok, notes, nil
}

// checkSplits verifies the other APKs in a bundle, not just the base: Morphe merges the splits into
// the patched app, so a split nobody checked is unchecked code on the TV. Every split must carry the
// base's publisher certificate and must not be rejected by apksigner. It returns a false verdict and
// the reason for the first split that fails, which Check then treats like any bad signature. One
// split is on disk at a time.
func checkSplits(ctx context.Context, dir string, splits []*zip.File, baseSigner string) (verdict *bool, notes string, err error) {
	if baseSigner == "" {
		return nil, "", nil // Check reports the base's missing certificate, the clearer message
	}
	no := false
	for _, sf := range splits {
		p := filepath.Join(dir, "split.apk")
		if err := extract(sf, p); err != nil {
			return nil, "", err
		}
		signer, ok, notes, err := signerFacts(ctx, p)
		_ = os.Remove(p)
		if err != nil {
			return nil, "", err
		}
		switch {
		case ok != nil && !*ok:
			return &no, fmt.Sprintf("%s: apksigner rejected it: %s", sf.Name, notes), nil
		case signer == "":
			return &no, sf.Name + ": no signing certificate found", nil
		case signer != baseSigner:
			return &no, fmt.Sprintf("%s: signer %.16s… != the base apk's %.16s…", sf.Name, signer, baseSigner), nil
		}
	}
	return nil, "", nil
}

func extract(f *zip.File, dest string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	out, err := os.Create(dest) //nolint:gosec // dest is inside our own temp directory
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(rc, maxBaseAPK+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxBaseAPK {
		err = &Error{Kind: KindFormat, Msg: "base apk is implausibly large"}
	}
	return err
}

// checkKind applies the rules that do not concern the signer: is this the app that is wanted?
func checkKind(f *Facts, w Want) error {
	pkg, version := w.Package, w.Version
	_, archOK := abi.Rank(f.ABIs, w.ABIs)
	target := patches.NewTarget(version, w.Codes)
	switch {
	case f.Package != pkg:
		return &Error{Kind: KindPackage, Msg: fmt.Sprintf("%s != %s", f.Package, pkg)}
	case !target.Matches(f.Version, f.VersionCode):
		return &Error{Kind: KindVersion, Msg: fmt.Sprintf("%s (code %d) != %s", f.Version, f.VersionCode, version), Facts: f}
	case !f.Leanback && !w.AllowPhone:
		return &Error{Kind: KindLeanback, Msg: "no Android TV launcher activity (phone build?)"}
	case !archOK:
		return &Error{Kind: KindArch, Msg: fmt.Sprintf("native code for %v, the device runs %v", keys(f.ABIs), abi.Normalize(w.ABIs)), Facts: f}
	}
	return nil
}

// Check applies the rules to facts. w.Pinned is the signer on record (may be empty).
func Check(f *Facts, w Want) error {
	if err := checkKind(f, w); err != nil {
		return err
	}
	source, pinned := w.Source, w.Pinned
	switch {
	case f.Signer == "":
		return &Error{Kind: KindSignature, Msg: "no signing certificate found"}
	case f.SignerOK != nil && !*f.SignerOK:
		return &Error{Kind: KindSignature, Msg: "signature check failed: " + f.SignerNotes}
	case f.SignerOK == nil && !w.AllowUnverified:
		return &Error{Kind: KindUnverifiable, Msg: "apksigner is not installed, so the signature cannot be checked; " +
			"install it or set ALLOW_UNVERIFIED_SIGNATURES=true"}
	case pinned != "" && f.Signer != pinned:
		return &Error{Kind: KindSignature, Msg: fmt.Sprintf("signer %.16s… != pinned %.16s…", f.Signer, pinned)}
	case pinned == "" && source != SourceAPKMirror && source != SourceDropFolder:
		return &Error{Kind: KindUnpinned, Msg: "no signer on record yet; only APKMirror or a manual drop can set it (" + source + ")"}
	}
	return nil
}

// Verify inspects a file and applies the rules.
func Verify(ctx context.Context, path string, w Want) (*Verified, error) {
	f, err := inspect(ctx, path, func(f *Facts) error { return checkKind(f, w) })
	if err != nil {
		return nil, err
	}
	if err := Check(f, w); err != nil {
		return nil, err
	}
	rank, _ := abi.Rank(f.ABIs, w.ABIs)
	have := keys(f.ABIs)
	sort.Strings(have)
	return &Verified{Path: path, Source: w.Source, Signer: f.Signer, Package: f.Package, Version: w.Version, Rank: rank, ABIs: have}, nil
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// ---- apksigner ----

var (
	warnOnce      sync.Once
	signerDigest  = regexp.MustCompile(`(?m)^Signer #1 certificate SHA-256 digest: ([0-9a-fA-F]{64})`)
	lookPath      = exec.LookPath
	execAPKSigner = func(ctx context.Context, exe, apkPath string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "verify", "--print-certs", apkPath) //nolint:gosec // exe came from LookPath; the path is a temp file we created
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		return out.Bytes(), err
	}
)

// runAPKSigner returns (verdict, notes, signer from its output). nil verdict if not installed.
func runAPKSigner(ctx context.Context, apkPath string) (verdict *bool, notes, signer string) {
	exe, err := lookPath("apksigner")
	if err != nil {
		warnOnce.Do(func() { slog.Warn("apksigner not found; skipping the cryptographic signature check") })
		return nil, "", ""
	}
	out, err := execAPKSigner(ctx, exe, apkPath)
	ok := err == nil
	var cert string
	if m := signerDigest.FindSubmatch(out); m != nil {
		cert = strings.ToLower(string(m[1]))
	}
	notes = string(out)
	if len(notes) > 300 {
		notes = notes[:300]
	}
	if errors.Is(err, context.DeadlineExceeded) {
		notes = "apksigner timed out"
	}
	return &ok, notes, cert
}

// PackageOf reads the package name from a plain APK's manifest (used on patched output, where
// a clone patch may have renamed the package, e.g. com.netflix.ninja.clone).
func PackageOf(apkPath string) (string, error) {
	zr, err := zip.OpenReader(apkPath)
	if err != nil {
		return "", &Error{Kind: KindFormat, Msg: "not a zip/apk"}
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		if f.Name != "AndroidManifest.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		b, err := io.ReadAll(io.LimitReader(rc, 16<<20))
		_ = rc.Close()
		if err != nil {
			return "", err
		}
		m, err := apk.ParseManifest(b)
		if err != nil {
			return "", &Error{Kind: KindFormat, Msg: err.Error()}
		}
		return m.Package, nil
	}
	return "", &Error{Kind: KindFormat, Msg: "no AndroidManifest.xml"}
}
