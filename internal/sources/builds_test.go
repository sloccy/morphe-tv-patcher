package sources

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sloccy/morphe-tv-patcher/internal/verify"
)

// One file says nothing about which other builds its release has. Reporting its CPUs as what the
// release offers told a 32-bit TV that an app had no build for it, as soon as a 64-bit TV had
// fetched its own.
func TestALocalFileDoesNotSayWhichBuildsTheReleaseOffers(t *testing.T) {
	for _, where := range []string{"cache", "dropfolder"} {
		t.Run(where, func(t *testing.T) {
			r := newRig(t)
			dir := r.env.CacheDir
			if where == "dropfolder" {
				dir = filepath.Join(r.env.InputDir, app.Package)
			}
			_ = os.MkdirAll(dir, 0o750)
			_ = os.WriteFile(filepath.Join(dir, "a64.apkm"), []byte("x"), 0o600)
			r.env.Verify = func(ctx context.Context, path string, w verify.Want) (*verify.Verified, error) {
				return &verify.Verified{Path: path, Source: w.Source, Signer: "aa", ABIs: []string{"arm64-v8a"}}, nil
			}
			a := app
			a.ABIs = []string{"arm64-v8a", "armeabi-v7a", "armeabi"}
			f, err := Fetch(context.Background(), r.env, a, 31)
			if err != nil {
				t.Fatal(err)
			}
			if len(f.Available) != 0 {
				t.Errorf("Available = %v, want nothing: no release page was read", f.Available)
			}
		})
	}
}
