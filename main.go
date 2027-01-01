// tv-patcher keeps patched Android TV apps installed on your Google TVs.
//
//	tv-patcher run          web page + scheduler (the container default)
//	tv-patcher once         one pass now, print the results
//	tv-patcher fetch        download and verify one app (debugging / CI)
//	tv-patcher resolve      find the APKMirror page for apps without downloading (CI)
//	tv-patcher digest       what an APK installs, to compare two builds (debugging)
//	tv-patcher healthcheck  for the Docker HEALTHCHECK
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/abi"
	"github.com/sloccy/morphe-tv-patcher/internal/agentapi"
	"github.com/sloccy/morphe-tv-patcher/internal/apk"
	"github.com/sloccy/morphe-tv-patcher/internal/apkmirror"
	"github.com/sloccy/morphe-tv-patcher/internal/config"
	"github.com/sloccy/morphe-tv-patcher/internal/morphe"
	"github.com/sloccy/morphe-tv-patcher/internal/notify"
	"github.com/sloccy/morphe-tv-patcher/internal/patches"
	"github.com/sloccy/morphe-tv-patcher/internal/runner"
	"github.com/sloccy/morphe-tv-patcher/internal/sources"
	"github.com/sloccy/morphe-tv-patcher/internal/store"
	"github.com/sloccy/morphe-tv-patcher/internal/verify"
	"github.com/sloccy/morphe-tv-patcher/internal/web"
)

// Set at build time: -ldflags "-X main.version=... -X main.commit=..."
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	cmd := "run"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "run":
		err = cmdRun()
	case "once":
		err = cmdOnce(args)
	case "fetch":
		err = cmdFetch(args)
	case "resolve":
		err = cmdResolve(args)
	case "digest":
		err = cmdDigest(args)
	case "healthcheck":
		err = cmdHealth()
	case "version":
		fmt.Printf("tv-patcher %s (%s)\n", version, commit)
	default:
		err = fmt.Errorf("unknown command %q (run, once, fetch, resolve, digest, healthcheck, version)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

type app struct {
	cfg    config.Config
	st     *store.Store
	runner *runner.Runner
	ring   *runner.Ring
	hc     *http.Client
	tg     *notify.Outbox
}

// serverPatience is how long a starting server waits for the one it replaces to let go of the state.
const serverPatience = 30 * time.Second

// setup prepares everything with the store that open returns.
func setup(open func(dir string) (*store.Store, error)) (*app, error) {
	cfg, err := config.FromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	a := &app{cfg: cfg, hc: &http.Client{Timeout: 5 * time.Minute}}
	a.ring = runner.NewRing(300, os.Stderr)
	slog.SetDefault(a.ring.Logger())
	if a.st, err = open(filepath.Join(cfg.DataDir, "state")); err != nil {
		return nil, err
	}
	cfg.Beside = a.st.ReadOnly()
	a.cfg = cfg
	if err := cfg.Ensure(); err != nil {
		return nil, err
	}
	useServices(cfg)
	env := sources.DefaultEnv()
	env.InputDir, env.CacheDir, env.DebugDir, env.Store = cfg.Input(), cfg.Cache(), cfg.Debug(), a.st
	env.FlareURL, env.DirectOK = cfg.FlareSolverrURL, cfg.DirectOK
	env.AllowUnverified = cfg.AllowUnverifiedSignature
	for _, g := range []*apkmirror.Gate{apkmirror.Shared, apkmirror.SharedFlare} {
		g.MinGap, g.Cooldown = cfg.MirrorGap, cfg.MirrorCooldown
	}
	env.Gate, env.FlareGate = apkmirror.Shared, apkmirror.SharedFlare
	// First run only: seed the patch repositories from PATCHES_REPO. After that the list lives in
	// settings.json (backed up with the state volume) and every source can be removed.
	if err := a.st.SeedSources(cfg.PatchesRepos, cfg.Prerelease); err != nil {
		return nil, err
	}
	deps := runner.Deps{
		Latest: func(ctx context.Context, src store.Source) (*patches.Release, error) {
			return patches.LatestRelease(ctx, a.hc, src.Repo, cfg.GitHubToken, src.Prerelease)
		},
		Download: func(ctx context.Context, src store.Source, rel *patches.Release) (string, error) {
			return patches.Download(ctx, a.hc, rel, filepath.Join(cfg.PatchBundles(), src.ID))
		},
		Cached: func(src store.Source) (*patches.Release, string, bool) {
			return patches.Cached(filepath.Join(cfg.PatchBundles(), src.ID))
		},
		Apps: func(ctx context.Context, src store.Source, rel *patches.Release, mpp string) (*patches.List, error) {
			stable, err := morphe.ListPatches(ctx, cfg.MorpheJar, mpp, false)
			if err != nil {
				return nil, err
			}
			all, err := morphe.ListPatches(ctx, cfg.MorpheJar, mpp, true)
			if err != nil {
				return nil, err
			}
			// display names come from the repository's patches-list.json when it has one
			var names map[string]string
			if l, err := patches.FetchList(ctx, a.hc, src.Repo, rel.Tag, cfg.GitHubToken); err == nil {
				names = l.Names()
			}
			list := patches.FromCLI(rel.Tag, patches.ParseListPatches(stable), patches.ParseListPatches(all), names)
			list.SetPatches(patches.ParsePatchInfo(all))
			return list, nil
		},
		PausedUntil: apkmirror.Shared.BlockedUntil,
		Probe: func(ctx context.Context, src store.Source, pkg, name, version string) ([]string, error) {
			// a quick look at the release page (no download), used to learn which CPU builds exist
			o := apkmirror.Options{ProfileHint: a.st.LastProfile(), Gate: apkmirror.Shared, Priority: apkmirror.Background}
			if cfg.FlareSolverrURL != "" && !cfg.DirectOK {
				o = apkmirror.Options{FlareURL: cfg.FlareSolverrURL, Gate: apkmirror.SharedFlare, Priority: apkmirror.Background}
			}
			var codes []uint32
			if l := a.runner.Lists()[src.ID]; l != nil {
				app, _ := l.App(pkg)
				codes = app.Codes(version)
			}
			res, err := apkmirror.Probe(ctx, apkmirror.AppRequest{Package: pkg, Name: name, Version: version, Codes: codes,
				KnownSlug: a.st.App(pkg).Slug, Hint: apkmirror.Hints[pkg], ReleaseURL: a.st.ReleaseURL(pkg, version),
				AllowPhone: src.AllowPhone}, o)
			if err != nil {
				return nil, err
			}
			if res.Slug != "" {
				_ = a.st.UpdateApp(pkg, func(s *store.AppState) { s.Slug = res.Slug })
			}
			_ = a.st.SetReleaseURL(pkg, version, res.ReleaseURL)
			return res.Available, nil
		},
		Fetch: func(ctx context.Context, x sources.App, sdk int) (*sources.Fetched, error) {
			return sources.Fetch(ctx, &env, x, sdk)
		},
		Add: func(ctx context.Context, x sources.App, wanted []sources.Wanted, ext string, r io.Reader) (string, error) {
			return sources.Add(ctx, &env, x, wanted, ext, r)
		},
		Patch:     morphe.Patch,
		PackageOf: verify.PackageOf,
	}
	a.tg = notify.NewOutbox(&notify.Telegram{Token: cfg.TelegramToken, Chat: cfg.TelegramChat, API: cfg.TelegramAPI}, filepath.Join(cfg.DataDir, "state", "outbox.json"))
	a.runner = runner.New(cfg, a.st, deps, a.tg.Send)
	return a, nil
}

// useServices points the program at other services than the real ones, for tests of the whole of it.
func useServices(cfg config.Config) {
	if cfg.GitHubAPI != "" {
		patches.APIBase = cfg.GitHubAPI
	}
	if cfg.APKMirrorBase != "" {
		apkmirror.BaseURL = cfg.APKMirrorBase
	}
}

func cmdRun() error {
	a, err := setup(func(dir string) (*store.Store, error) { return store.OpenExclusive(dir, serverPatience) })
	if err != nil {
		return err
	}
	defer func() { _ = a.st.Close() }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	agent := &agentapi.Server{Store: a.st, Version: version, AgentAPK: a.cfg.AgentAPK, Interval: a.cfg.AgentInterval,
		AlertAfter: a.cfg.AgentAlertAfter, UpdateCooldown: a.cfg.AgentUpdateCooldown, TelegramToken: a.cfg.TelegramToken, TelegramChat: a.cfg.TelegramChat,
		Paired: a.runner.Soon, Servable: a.runner.Serve,
		Notify: func(_ context.Context, text string) { a.tg.Queue(text) }} // a TV's request does not wait for Telegram
	srv := &http.Server{
		Addr: net.JoinHostPort(strings.Trim(a.cfg.WebBind, "[]"), strconv.Itoa(a.cfg.WebPort)),
		Handler: (&web.Server{Store: a.st, Backend: a.runner, Notifier: a.tg, Log: a.ring, Version: version, Agent: agent.Handler(), Keystore: a.cfg.Keystore(),
			Interval: a.cfg.AgentInterval, AlertAfter: a.cfg.AgentAlertAfter,
			AllowedHostSuffixes: a.cfg.AllowedHostSuffixes, AllowedOwners: a.cfg.PatchSourcesAllowedOwners}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
	}
	go func() {
		slog.Info("web ui listening", "addr", srv.Addr, "version", version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("web server stopped", "err", err)
			stop()
		}
	}()
	var public *http.Server
	if a.cfg.PublicPort > 0 {
		public = &http.Server{
			Addr:              net.JoinHostPort(a.cfg.PublicBind, strconv.Itoa(a.cfg.PublicPort)),
			Handler:           agent.PublicHandler(),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       2 * time.Minute,
			WriteTimeout:      2 * time.Minute,
		}
		go func() {
			slog.Info("TV app endpoints listening for a proxy or tunnel", "addr", public.Addr)
			if err := public.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("public listener stopped", "err", err)
				stop()
			}
		}()
	}
	go a.tg.Run(ctx)
	if onlyLocal(a.cfg.WebBind) {
		slog.Info("the web page is only reachable from this machine, so TVs are not told where it is", "bind", a.cfg.WebBind)
	} else if err := agentapi.Advertise(ctx, a.cfg.WebPort); err != nil {
		slog.Warn("TVs cannot find this server on their own; the app will ask for its address", "err", err)
	}
	go func() { // the TVs' silence alert: a TV that is on and well checks in every AgentInterval
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			agent.CheckSilence(ctx) // also at once: it notes how long this server was away
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	go a.runner.RefreshLists(ctx) // so the page can list apps before the first run finishes
	a.runner.Loop(ctx)
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if public != nil {
		return errors.Join(srv.Shutdown(shutdown), public.Shutdown(shutdown))
	}
	return srv.Shutdown(shutdown)
}

// onlyLocal says whether a listener on bind can only be reached from this machine.
func onlyLocal(bind string) bool {
	ip := net.ParseIP(strings.Trim(bind, "[]"))
	return bind == "localhost" || (ip != nil && ip.IsLoopback())
}

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, strings.Split(v, ",")...); return nil }

func cmdOnce(args []string) error {
	fs := flag.NewFlagSet("once", flag.ExitOnError)
	device := fs.String("device", "", "only this device id")
	force := fs.Bool("force", false, "reinstall even if up to date")
	dry := fs.Bool("dry-run", false, "patch but do not install")
	noDev := fs.Bool("no-device", false, "patch only: build the apps but record nothing for any TV")
	abiList := fs.String("abi", "", "CPU list to build for with --no-device, in order of preference (default armeabi-v7a,armeabi)")
	source := fs.String("source", "", "with --no-device: the patch source id (default: the default source)")
	var apps listFlag
	fs.Var(&apps, "app", "package to handle (repeatable, or comma separated)")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a, err := setup(func(dir string) (*store.Store, error) {
		st, err := store.OpenExclusive(dir, 0)
		if errors.Is(err, store.ErrInUse) && (*dry || *noDev) {
			return store.OpenReadOnly(dir) // builds only, beside the running server
		}
		return st, err
	})
	if errors.Is(err, store.ErrInUse) { // the server is running: it does the work, or it would undo what we record
		cfg, err := config.FromEnv(os.Getenv)
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "the server is running; asking it for the run")
		return askServer(ctx, serverURL(cfg), runRequest{Device: *device, Force: *force, Apps: apps}, 2*time.Second, os.Stdout)
	}
	if err != nil {
		return err
	}
	defer func() { _ = a.st.Close() }()
	o := runner.Options{DeviceID: *device, Force: *force, DryRun: *dry, NoDevice: *noDev, Packages: apps, ABIs: abi.Parse(*abiList), Source: *source}
	bad := false
	for _, r := range a.runner.Run(ctx, o) {
		status := "ok  "
		if !r.OK {
			status, bad = "FAIL", true
		}
		fmt.Printf("%s %s\n", status, r.Message)
	}
	if bad {
		return errors.New("some apps failed")
	}
	return nil
}

// beside opens the state for a debugging command: normally, or without writing while the server runs.
func beside(dir string) (*store.Store, error) {
	st, err := store.OpenExclusive(dir, 0)
	if errors.Is(err, store.ErrInUse) {
		return store.OpenReadOnly(dir)
	}
	return st, err
}

func cmdFetch(args []string) error {
	fs := flag.NewFlagSet("fetch", flag.ExitOnError)
	pkg := fs.String("package", "", "package name")
	ver := fs.String("version", "", "version (default: newest the patches support)")
	sdk := fs.Int("sdk", 31, "device API level")
	abiList := fs.String("abi", "", "CPU list in order of preference (default armeabi-v7a,armeabi)")
	source := fs.String("source", "", "patch source id (default: the first one)")
	_ = fs.Parse(args)
	if *pkg == "" {
		return errors.New("usage: fetch --package com.example.app [--version V]")
	}
	a, err := setup(beside)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a.runner.RefreshLists(ctx)
	srcCfg, ok := a.st.Source(*source)
	if !ok {
		return errors.New("no patch source is configured: add one on the page or set PATCHES_REPO before the first run")
	}
	list := a.runner.Lists()[srcCfg.ID]
	if list == nil {
		return fmt.Errorf("patch source %q could not be loaded (see the messages above)", srcCfg.Repo)
	}
	app, ok := list.App(*pkg)
	if !ok {
		return fmt.Errorf("%s is not supported by %s %s", *pkg, srcCfg.Repo, list.Version)
	}
	if *ver == "" {
		*ver = app.Target
	}
	env := sources.DefaultEnv()
	env.InputDir, env.CacheDir, env.DebugDir, env.Store = a.cfg.Input(), a.cfg.Cache(), a.cfg.Debug(), a.st
	env.FlareURL, env.DirectOK = a.cfg.FlareSolverrURL, a.cfg.DirectOK
	env.AllowUnverified = a.cfg.AllowUnverifiedSignature
	ov := a.st.Override(*pkg)
	f, err := sources.Fetch(ctx, &env, sources.App{Package: *pkg, Name: app.Name, Version: *ver, Sources: ov.Sources,
		Codes: app.Codes(*ver), SignerPin: ov.SignerSHA256, SlugOverride: ov.APKMirror, ABIs: abi.Parse(*abiList), AllowPhone: srcCfg.AllowPhone}, *sdk)
	if err != nil {
		return err
	}
	facts, err := verify.Inspect(ctx, f.Path)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{"path": f.Path, "source": f.Detail, "package": f.Package, "version": f.Version,
		"leanback": facts.Leanback, "abis": facts.ABIs, "signer": f.Signer, "apksigner_ok": facts.SignerOK,
		"slug": a.st.App(*pkg).Slug, "signer_learned": f.LearnedSigner})
}

func cmdHealth() error {
	port := os.Getenv("WEB_PORT")
	if port == "" {
		port = "8093"
	}
	c := &http.Client{Timeout: 4 * time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.1:"+port+"/api/health", http.NoBody) //nolint:gosec // localhost only; the port comes from our own environment
	if err != nil {
		return err
	}
	resp, err := c.Do(req) //nolint:gosec // localhost only; the port comes from our own environment
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16))
	if resp.StatusCode != http.StatusOK || string(b) != "ok" {
		return fmt.Errorf("unhealthy: HTTP %d", resp.StatusCode)
	}
	return nil
}

// cmdDigest prints what each APK installs: the identity the runner compares to decide whether a
// new patches release really changed an app. Patching the same input twice must print the same id
// even though sha256sum of the two files differs, which is what makes the comparison possible.
func cmdDigest(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: digest FILE [FILE...]  (compare with sha256sum of the same files)")
	}
	first, same := "", true
	for i, path := range args {
		id, err := apk.ContentID(path)
		if err != nil {
			return err
		}
		fmt.Printf("%s  %s\n", id, path)
		if i == 0 {
			first = id
		}
		same = same && id == first
	}
	if len(args) > 1 {
		if same {
			fmt.Println("same: these files install the same app, signed with the same key")
		} else {
			fmt.Println("different: these files do not install the same app")
		}
	}
	return nil
}

// cmdResolve checks that every supported app can be found on APKMirror, without downloading.
func cmdResolve(args []string) error {
	fs := flag.NewFlagSet("resolve", flag.ExitOnError)
	pkg := fs.String("package", "", "only this package (default: every supported app)")
	source := fs.String("source", "", "only this patch source id (default: every source)")
	_ = fs.Parse(args)
	a, err := setup(beside)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a.runner.RefreshLists(ctx)
	lists := a.runner.Lists()
	bad := false
	for _, src := range a.st.Settings().Sources {
		if *source != "" && *source != src.ID {
			continue
		}
		list := lists[src.ID]
		if list == nil {
			bad = true
			fmt.Printf("MISS patch source %s could not be loaded\n", src.Repo)
			continue
		}
		for _, app := range list.Apps {
			if *pkg != "" && app.Package != *pkg {
				continue
			}
			res, _, err := apkmirror.Download(ctx, apkmirror.AppRequest{Package: app.Package, Name: app.Name, Version: app.Target,
				Codes: app.Codes(app.Target), Hint: apkmirror.Hints[app.Package], AllowPhone: src.AllowPhone, DryRun: true,
				// a current 64-bit TV: the question is whether any TV could get the app
				SDK: 34, ABIs: []string{"arm64-v8a", "armeabi-v7a", "armeabi"}}, apkmirror.Options{ProfileHint: a.st.LastProfile()})
			switch {
			case errors.Is(err, apkmirror.ErrBlocked): // says nothing about whether the app is there
				bad = true
				fmt.Printf("BLOCKED %-37s %-28s %v\n", app.Name, app.Target, err)
			case err != nil:
				bad = true
				fmt.Printf("MISS %-40s %-28s %v\n", app.Name, app.Target, err)
			case !res.Matched:
				bad = true
				fmt.Printf("MISS %-40s %-28s no variant names this version; the release offers %s\n", app.Name, app.Target, res.Offered)
			default:
				fmt.Printf("ok   %-40s %-28s %s\n", app.Name, app.Target, res.Slug)
			}
			time.Sleep(8 * time.Second)
		}
	}
	if bad {
		return errors.New("some apps could not be found")
	}
	return nil
}
