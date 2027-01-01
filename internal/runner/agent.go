package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/apk"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

// A TV that runs the TV Patcher app is never connected to. The run builds the app as it always did,
// and then records which build the TV should have. The app asks
// for that list, downloads what differs from what it has, installs it itself and reports back; the
// install record is written from that report (see agentapi), not from here.

// deliver records the build a TV should have of one app.
func (r *Runner) deliver(c *conn, o Options, pkg, name, newest, tag, srcID, detail, id string,
	ov store.Override, p *patched, cur store.Install) Result {
	res := Result{Device: c.dev.Name, Package: pkg, Name: name}
	failKey := "deliver:" + c.dev.ID + "/" + pkg
	failed := func(err error) Result {
		res.Message = fmt.Sprintf("%s on %s: %v", name, c.dev.Name, err)
		res.Short = fmt.Sprintf("%s on %s: the patched file cannot be used (%v)", name, c.dev.Name, err)
		r.again = true
		res.Alert = r.noteFailure(failKey, err, false)
		res.Retrying = r.unreported(failKey)
		return res
	}
	if id == "" {
		// the app compares what it has with this identity; without one it could never tell
		return failed(errors.New("cannot identify the patched file, so the TV cannot tell whether it has it"))
	}
	sha, size, err := fileSHA(p.path)
	if err != nil {
		return failed(fmt.Errorf("cannot read the patched file: %w", err))
	}
	r.noteRecovered(failKey)
	var vname string
	var vcode uint32
	if m, err := apk.ReadManifest(p.path); err == nil { // unreadable: the TV falls back to comparing the label
		vname, vcode = m.VersionName, m.VersionCode
	}
	prev, _ := r.Store.DesiredFor(c.dev.ID, pkg)
	r.mu.Lock()
	delete(r.gone, sha) // there again, should it be the very same file
	r.mu.Unlock()
	want := store.Desired{Name: name, InstalledPackage: p.installedPkg, APKVersion: newest, PatchesVersion: tag, PatchSource: srcID, Choice: p.choice,
		Source: detail, ContentID: id, File: p.path, VersionName: vname, VersionCode: vcode, SHA256: sha, Size: size, AllowUninstall: CanRollback(p.installedPkg, ov),
		ForceSeq: prev.ForceSeq, At: r.Now().Format(time.RFC3339)}
	if o.Force {
		want.ForceSeq++
	}
	// Held back until every app for this TV has been built or has failed (see commit), so the TV
	// is never handed some of its new apps and the rest of its old ones.
	if c.staged == nil {
		c.staged = map[string]store.Desired{}
	}
	c.staged[pkg] = want
	r.staged[p.path] = true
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
	res.Message = fmt.Sprintf("%s on %s: %s -> %s (patches %s) will be ready for the TV, which installs it at its next check (within %s, or at once with Check now on the TV)",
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
			r.noteRecovered(staleKey(deviceID, pkg)) // if it comes back one day, its wait starts over
		}
	}
}

// fileSum is a remembered checksum: id is the fileID it was worked out for.
type fileSum struct{ id, sha string }

// intact says whether the file published for a TV is still the one it was told about. It can be gone
// (the work folder was emptied) or be another one (a forced or dry run built over it and was then
// interrupted). Reading it is only needed again when the file changes.
func (r *Runner) intact(w store.Desired) bool {
	id := fileID(w.File)
	r.sumMu.Lock()
	defer r.sumMu.Unlock()
	s, ok := r.sums[w.File]
	if !ok || s.id != id {
		sha, _, err := fileSHA(w.File)
		if err != nil {
			slog.Warn("a published file cannot be read, so it is built again", "file", w.File, "err", err)
			return false
		}
		s = fileSum{id, sha}
		r.sums[w.File] = s
	}
	return s.sha == w.SHA256
}

// Serve says whether the file published as w can be given to a TV. If not, a run that starts soon builds
// it again, even if the TV already has the app: it may be installing it anew.
func (r *Runner) Serve(w store.Desired) bool {
	if r.intact(w) {
		return true
	}
	r.mu.Lock()
	r.gone[w.SHA256] = true
	r.mu.Unlock()
	r.Soon()
	return false
}

// asked says whether a TV asked for this file and could not have it.
func (r *Runner) asked(sha string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gone[sha]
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

// commit publishes every build staged for a TV in one write. It is called once the last app for
// that TV has finished, whether it was built, was already up to date or failed, so the manifest
// the TV reads is always a complete set: the old one until now, the new one from now on.
func (r *Runner) commit(c *conn) []Result {
	staged := c.staged
	c.staged = nil
	if len(staged) == 0 {
		return nil
	}
	failKey := "publish:" + c.dev.ID
	if err := r.Store.SetDesiredBatch(c.dev.ID, staged); err != nil {
		r.again = true
		alert := r.noteFailure(failKey, err, false)
		return []Result{{Device: c.dev.Name, OK: false, Alert: alert, Retrying: r.unreported(failKey), Short: c.dev.Name + ": could not publish its apps",
			Message: fmt.Sprintf("%s: the apps are built but could not be recorded for the TV: %v", c.dev.Name, err)}}
	}
	r.noteRecovered(failKey)
	for pkg, d := range staged {
		r.dropOld(pkg, d.APKVersion)
	}
	slog.Info("published the set of apps for the TV", "device", c.dev.Name, "apps", len(staged))
	return nil
}

// notePrepared counts one more app finished for an agent TV, and publishes the TV's set when it
// was the last. out is where a failure to publish is reported.
//
// Run now is passed on here and not when the run starts: a TV that checks in while its apps are still
// being built would use it up on the old set, and then leave the new one until its cooldown is over.
func (r *Runner) notePrepared(ctx context.Context, o Options, c *conn, remaining map[string]int, out *[]Result) {
	id := c.dev.ID
	remaining[id]--
	if p, ok := r.Store.Preparing(id); ok {
		p.Done++
		r.Store.SetPreparing(id, p)
	}
	if remaining[id] > 0 {
		return
	}
	if ctx.Err() == nil { // a cancelled run publishes nothing; the next one reuses what was built
		*out = append(*out, r.commit(c)...)
		if o.Manual || o.Force {
			r.Store.BumpRunSeq(id) // the app installs without waiting for the TV to be idle
			r.Store.Kick(id)       // and looks again even when there is nothing new to install
		}
	}
	r.Store.ClearPreparing(id)
}
