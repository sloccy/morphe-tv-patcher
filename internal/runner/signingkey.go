package runner

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// signingKey refuses to go on when the key the apps were signed with so far has disappeared. Morphe
// would simply make a new one, and then every TV would have to uninstall every app and log in again:
// not something to do by itself because a volume was not restored completely. A key that was replaced
// by another one is taken as meant.
func (r *Runner) signingKey() error {
	known := filepath.Join(r.Cfg.DataDir, "state", "signing-key.sha256")
	was, _ := os.ReadFile(known) //nolint:gosec // our own data directory
	sum, _, err := fileSHA(r.Cfg.Keystore())
	switch {
	case err == nil:
		if strings.TrimSpace(string(was)) != sum && !r.Store.ReadOnly() {
			if err := os.WriteFile(known, []byte(sum+"\n"), 0o600); err != nil {
				slog.Warn("could not note which signing key is in use", "err", err)
			}
		}
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("cannot read the signing key: %w", err)
	case len(was) == 0:
		return nil // nothing has been signed yet
	}
	return fmt.Errorf("the signing key %s is missing, so nothing is built: with a new key every TV would have to uninstall its apps and you would log in to each again. "+
		"Restore the file from your backup. If it is lost for good, delete %s and press Run now to start over with a new key", r.Cfg.Keystore(), known)
}
