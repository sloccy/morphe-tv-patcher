package runner

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// lowDisk is the free space under which a run is likely to fail: an app bundle, its merged copy and
// the patched result can each be a few hundred MB.
const lowDisk = 1 << 30

// freeSpace is replaced in tests.
var freeSpace = func(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil //nolint:gosec // a block size is never negative
}

// housekeeping removes what interrupted downloads left behind and says when the disk is nearly full,
// which otherwise only shows as downloads and patches that fail for no clear reason.
func (r *Runner) housekeeping() []Result {
	for _, dir := range []string{r.Cfg.Cache(), r.Cfg.Output(), r.Cfg.Input()} {
		entries, _ := os.ReadDir(dir)
		for _, en := range entries {
			n := en.Name()
			if en.IsDir() || (!strings.HasSuffix(n, ".part") && !strings.HasPrefix(n, ".adding-")) {
				continue
			}
			// an upload or a download that is still going on is never a day old
			if p := filepath.Join(dir, n); r.Now().Sub(mtime(p)) > day && os.Remove(p) == nil {
				slog.Info("removed an unfinished download", "file", n)
			}
		}
	}
	const key = "disk"
	free, err := freeSpace(r.Cfg.DataDir)
	if err != nil || free >= lowDisk {
		r.noteRecovered(key)
		return nil
	}
	low := fmt.Errorf("only %d MB free in %s", free>>20, r.Cfg.DataDir)
	return []Result{{Alert: r.noteFailure(key, low, true), Short: "The server's disk is almost full (" + low.Error() + "), so updates will start to fail",
		Message: "the server's disk is almost full: " + low.Error() + ". Apps cannot be downloaded or patched without space; updates go on by themselves once there is some"}}
}
