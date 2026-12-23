package runner

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/sloccy/morphe-tv-patcher/internal/apkmirror"
	"github.com/sloccy/morphe-tv-patcher/internal/sources"
)

// AddFile takes an app file the user got themselves and keeps it for the next run. It returns the
// version the file holds.
func (r *Runner) AddFile(ctx context.Context, pkg, ext string, body io.Reader) (string, error) {
	settings := r.Store.Settings()
	lists := r.Lists()
	a := sources.App{Package: pkg, SignerPin: strings.ToLower(settings.Overrides[pkg].SignerSHA256)}
	var wanted []sources.Wanted
	for _, src := range settings.Sources {
		l := lists[src.ID]
		if l == nil {
			continue
		}
		app, ok := l.App(pkg)
		if !ok {
			continue
		}
		a.AllowPhone = a.AllowPhone || src.AllowPhone
		for _, v := range app.Targets() {
			if v != "" {
				wanted = append(wanted, sources.Wanted{Version: v, Codes: app.Codes(v)})
			}
		}
	}
	if len(wanted) == 0 {
		return "", fmt.Errorf("no patch source supports %s", pkg)
	}
	return r.Deps.Add(ctx, a, wanted, ext, body)
}

// getURL is the APKMirror page where a person can get this version in their own browser.
func (r *Runner) getURL(pkg, version, override string) string {
	if u := r.Store.ReleaseURL(pkg, version); u != "" {
		return u
	}
	if slug := cmp.Or(override, r.Store.App(pkg).Slug, apkmirror.Hints[pkg]); slug != "" {
		return apkmirror.BaseURL + "/uploads/?appcategory=" + url.QueryEscape(slug[strings.LastIndex(slug, "/")+1:])
	}
	return apkmirror.BaseURL + "/?post_type=app_release&searchtype=apk&s=" + url.QueryEscape(pkg)
}
