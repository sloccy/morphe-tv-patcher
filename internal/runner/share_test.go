package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sloccy/morphe-tv-patcher/internal/sources"
	"github.com/sloccy/morphe-tv-patcher/internal/verify"
)

func TestTVsThatGetTheSameFileShareOnePatch(t *testing.T) {
	for _, force := range []bool{false, true} {
		rg := newRig(t)
		in := filepath.Join(rg.r.Cfg.Cache(), "same.apkm")
		if err := os.WriteFile(in, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		rg.r.Deps.Fetch = func(ctx context.Context, a sources.App, sdk int) (*sources.Fetched, error) {
			return &sources.Fetched{Verified: &verify.Verified{Path: in, Package: a.Package, Version: a.Version}}, nil
		}
		rg.abis["10.0.0.2"] = []string{"arm64-v8a", "armeabi-v7a", "armeabi"}
		a := rg.device(t, "Old", "10.0.0.1", prime)
		b := rg.device(t, "New", "10.0.0.2", prime)
		rg.r.Run(context.Background(), Options{Force: force})
		if rg.patches != 1 {
			t.Fatalf("force=%v: patched %d times, want once", force, rg.patches)
		}
		wa, okA := rg.st.DesiredFor(a.ID, prime)
		wb, okB := rg.st.DesiredFor(b.ID, prime)
		if !okA || !okB || wa.ContentID == "" || wa.ContentID != wb.ContentID {
			t.Fatalf("force=%v: both TVs should be handed the same build: %+v / %+v", force, wa, wb)
		}
		if wa.File == wb.File {
			t.Errorf("force=%v: each CPU list keeps its own file, got %s twice", force, wa.File)
		}
	}
}
