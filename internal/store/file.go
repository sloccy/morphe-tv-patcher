package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrInUse is returned by Open when another process (the running server) has the state folder.
var ErrInUse = errors.New("another tv-patcher is using this state folder")

// backup is the copy of a state file as it was before the last write.
func backup(path string) string { return path + ".bak" }

// saveFile replaces path so that a crash or a power cut at any moment leaves a complete file: the
// new content reaches the disk before it takes the name, and the old content stays beside it.
func saveFile(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // our own data directory
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync() // without this a power cut can leave the new name on an empty file
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(path, backup(path)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil { // best effort: the renames themselves
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// loadFile reads a state file into v. A file that is damaged, or missing because a crash fell between
// the two renames of saveFile, is replaced by the copy from the write before it; the damaged one is
// kept for a look. With no usable copy a damaged file is an error: starting empty would forget every TV.
func loadFile[T any](path string, v *T, readonly bool) error {
	read := func(p string) (T, error) {
		var x T
		b, err := os.ReadFile(p) //nolint:gosec // our own data directory
		if err == nil {
			err = json.Unmarshal(b, &x)
		}
		return x, err
	}
	x, err := read(path)
	if err == nil {
		*v = x
		return nil
	}
	missing := errors.Is(err, os.ErrNotExist)
	if _, unreadable := errors.AsType[*os.PathError](err); unreadable && !missing {
		return err // no permission, a disk error: says nothing about the content
	}
	old, oldErr := read(backup(path))
	if oldErr != nil {
		if missing && errors.Is(oldErr, os.ErrNotExist) {
			return nil // a first start
		}
		return fmt.Errorf("%s: %w (and no usable copy in %s)", filepath.Base(path), err, filepath.Base(backup(path)))
	}
	slog.Error("a state file was damaged or missing: using the copy from just before its last change",
		"file", filepath.Base(path), "err", err)
	*v = old
	if readonly {
		return nil
	}
	if !missing {
		_ = os.Rename(path, path+".damaged")
	}
	b, err := json.MarshalIndent(old, "", "  ")
	if err != nil {
		return err
	}
	return saveFile(path, b)
}

// lock takes the state folder for this process, waiting up to patience for a server that is just
// shutting down. The kernel drops the lock when the process ends, however it ends.
func (s *Store) lock(patience time.Duration) error {
	f, err := os.OpenFile(filepath.Join(s.dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	for until := time.Now().Add(patience); ; time.Sleep(100 * time.Millisecond) {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // a file descriptor
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		if !time.Now().Before(until) {
			_ = f.Close()
			return ErrInUse
		}
	}
	if err != nil { // a file system without locks: go on as before there were any
		slog.Warn("cannot lock the state folder", "err", err)
	}
	s.lockFile = f
	return nil
}

// Close gives up the state folder.
func (s *Store) Close() error {
	if s.lockFile == nil {
		return nil
	}
	return s.lockFile.Close()
}
