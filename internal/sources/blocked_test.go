package sources

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sloccy/morphe-tv-patcher/internal/apkmirror"
	"github.com/sloccy/morphe-tv-patcher/internal/flaresolverr"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

// "It passes by itself" is only said when that is the whole story.
func TestBlockedMeansNothingElseIsWrong(t *testing.T) {
	down := fmt.Errorf("%w: %w", apkmirror.ErrBlocked, flaresolverr.ErrUnavailable)
	for _, c := range []struct {
		name          string
		direct, flare error
		blocked       bool
	}{
		{"turned away", apkmirror.ErrChallenge, apkmirror.ErrBlocked, true},
		{"the sidecar is down", apkmirror.ErrChallenge, down, false},
		{"only on Google Play", apkmirror.ErrPlayStore, apkmirror.ErrBlocked, false},
		{"not on APKMirror", apkmirror.ErrNotFound, apkmirror.ErrNotFound, false},
		{"needs a newer Android", fmt.Errorf("%w: %w", apkmirror.ErrIncompatible, apkmirror.ErrNotFound), apkmirror.ErrNotFound, false},
		{"not there, and blocked", apkmirror.ErrNotFound, apkmirror.ErrBlocked, false},
		{"not there", errors.New("no such app"), apkmirror.ErrBlocked, false},
	} {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		e := &Env{InputDir: t.TempDir(), CacheDir: t.TempDir(), Store: st, DirectOK: true, FlareURL: "http://x",
			Mirror: func(_ context.Context, _ apkmirror.AppRequest, o apkmirror.Options) (apkmirror.Result, string, error) {
				if o.FlareURL != "" {
					return apkmirror.Result{}, "", c.flare
				}
				return apkmirror.Result{}, "", c.direct
			}}
		_, err = Fetch(context.Background(), e, App{Package: "a.b", Version: "1"}, 34)
		fe, ok := errors.AsType[*FetchError](err)
		if !ok || fe.Blocked != c.blocked || fe.PlayStore != errors.Is(c.direct, apkmirror.ErrPlayStore) || fe.Missing != (c.name == "not on APKMirror") {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
