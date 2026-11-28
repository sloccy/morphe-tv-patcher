package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

// A TV that runs the TV Patcher app is never connected to. The run builds the app as it always did,
// and then, instead of pushing it over ADB, records which build the TV should have. The app asks
// for that list, downloads what differs from what it has, installs it itself and reports back; the
// install record is written from that report (see agentapi), not from here.

// deliver records the build a TV should have of one app.
func (r *Runner) deliver(c *conn, o Options, pkg, name, newest, tag, srcID, detail, id string,
	ov store.Override, p *patched, cur store.Install) Result {
	res := Result{Device: c.dev.Name, Package: pkg, Name: name}
	if id == "" {
		// the app compares what it has with this identity; without one it could never tell
		res.Message = fmt.Sprintf("%s on %s: cannot identify the patched file, so the TV cannot tell whether it has it", name, c.dev.Name)
		res.Alert = true
		return res
	}
	sha, size, err := fileSHA(p.path)
	if err != nil {
		res.Message = fmt.Sprintf("%s on %s: cannot read the patched file: %v", name, c.dev.Name, err)
		res.Alert = true
		return res
	}
	prev, _ := r.Store.DesiredFor(c.dev.ID, pkg)
	want := store.Desired{Name: name, InstalledPackage: p.installedPkg, APKVersion: newest, PatchesVersion: tag, PatchSource: srcID,
		Source: detail, ContentID: id, File: p.path, SHA256: sha, Size: size, AllowUninstall: CanRollback(p.installedPkg, ov),
		ForceSeq: prev.ForceSeq, At: r.Now().Format(time.RFC3339)}
	if o.Force {
		want.ForceSeq++
	}
	if err := r.Store.SetDesired(c.dev.ID, pkg, want); err != nil {
		res.Message = fmt.Sprintf("%s on %s: cannot record the build for the TV: %v", name, c.dev.Name, err)
		res.Alert = true
		return res
	}
	r.dropOld(pkg, newest)
	res.OK = true
	if !o.Force && cur.ContentID == id && cur.APKVersion == newest {
		// the rebuild is the very app the TV already has: say that the release changed nothing for it
		cur.PatchesVersion, cur.PatchSource = tag, srcID
		_ = r.Store.SetInstall(c.dev.ID, pkg, cur)
		res.Message = fmt.Sprintf("%s on %s: patches %s change nothing for it, keeping the installed %s", name, c.dev.Name, tag, newest)
		return res
	}
	from := cur.APKVersion
	if from == "" {
		from = "none"
	}
	res.Changed = true
	res.Message = fmt.Sprintf("%s on %s: %s -> %s (patches %s) is ready for the TV, which installs it at its next check (within %s, or at once with Check now on the TV)",
		name, c.dev.Name, from, newest, tag, r.Cfg.AgentInterval)
	slog.Info("build queued for the TV", "device", c.dev.Name, "package", pkg, "version", newest, "patches", tag)
	return res
}

// forgetUnwanted drops the wanted builds of apps a TV no longer gets. Nothing is uninstalled.
func (r *Runner) forgetUnwanted(deviceID string, apps []store.AppChoice) {
	keep := map[string]bool{}
	for _, a := range apps {
		keep[a.Package] = true
	}
	for pkg := range r.Store.Desired(deviceID) {
		if !keep[pkg] {
			_ = r.Store.ClearDesired(deviceID, pkg)
		}
	}
}

func fileSHA(path string) (sha string, size int64, err error) {
	f, err := os.Open(path) //nolint:gosec // our own patched output
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if size, err = io.Copy(h, f); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}
