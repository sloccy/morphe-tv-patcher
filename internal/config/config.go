// Package config reads settings from environment variables (the same style as Lantern).
package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is everything set by the environment.
type Config struct {
	// Beside is set for a command that runs next to the server on the same data: what it builds goes
	// to a folder of its own, because the TVs may be downloading the server's files.
	Beside bool

	DataDir   string
	MorpheJar string
	// PatchesRepos seeds the patch sources on the very first run only; after that the list lives in
	// settings.json (edited from the page) and every source can be removed.
	PatchesRepos        []string
	Prerelease          bool
	Interval            time.Duration
	FlareSolverrURL     string
	DirectOK            bool // false with APKMIRROR_DIRECT_DISABLED=true (tests the other routes)
	FailuresBeforeAlert int
	// AllowUnverifiedSignature accepts app files when apksigner is not installed, so no signature
	// can be checked. The image always has apksigner; this is for runs without the Android SDK.
	AllowUnverifiedSignature bool
	// MirrorGap is the minimum time between APKMirror requests; MirrorCooldown is the first pause
	// after it pushes back (doubling while it keeps doing so).
	MirrorGap      time.Duration
	MirrorCooldown time.Duration

	WebBind string
	WebPort int
	// PublicBind and PublicPort are a second listener with only the TV app's endpoints, for people who
	// put a reverse proxy or tunnel in front of it. Port 0 (the default) means no such listener.
	PublicBind string
	PublicPort int
	// AllowedHostSuffixes lists extra Host header endings the web UI answers to (e.g. ".sloccy.com"),
	// besides IP addresses and localhost. This stops DNS-rebinding from other web pages.
	AllowedHostSuffixes []string
	// PatchSourcesAllowedOwners limits which GitHub owners can be added as patch sources from the
	// page. Empty (the default) allows any repository.
	PatchSourcesAllowedOwners []string

	// AgentAPK is the TV Patcher app the image carries, served at /agent.apk and used to update the
	// agent on the TVs. Empty or missing means no agent is offered.
	AgentAPK string
	// AgentInterval is how often an agent on a TV asks this server for work (the TV may override it).
	AgentInterval time.Duration
	// AgentAlertAfter is how long an enrolled TV may go without checking in before a message says so
	// (0 = never). A TV that is switched off looks the same, hence the long default.
	AgentAlertAfter time.Duration
	// AgentUpdateCooldown is the least time between two sets of updates on one TV (0 = none), so a source
	// that releases often does not keep restarting the apps. Run now / Check now ignore it.
	AgentUpdateCooldown time.Duration

	// AgentStaleAfter is how long a TV may sit on an update it was told to take before a message says so (0 = never).
	AgentStaleAfter time.Duration

	TelegramToken string
	TelegramChat  string
	GitHubToken   string

	// Where the services are. Empty means the real ones; tests of the whole program point them elsewhere.
	GitHubAPI, TelegramAPI, APKMirrorBase string
}

// Dirs under the data volume.
func (c Config) Cache() string { return filepath.Join(c.DataDir, "work", "cache") }
func (c Config) Input() string { return filepath.Join(c.DataDir, "work", "input") }
func (c Config) Output() string {
	if c.Beside {
		return filepath.Join(c.DataDir, "work", "output-once")
	}
	return filepath.Join(c.DataDir, "work", "output")
}
func (c Config) Debug() string    { return filepath.Join(c.DataDir, "work", "debug") }
func (c Config) Keystore() string { return filepath.Join(c.DataDir, "keystore", "morphe.keystore") }

// PatchBundles holds each patch source's latest bundle. It lives in the small state volume (not the
// cache) so the last good bundles are in the weekly backup and survive a repository disappearing.
func (c Config) PatchBundles() string { return filepath.Join(c.DataDir, "patches") }

// Ensure creates the working directories.
func (c Config) Ensure() error {
	for _, d := range []string{c.Cache(), c.Input(), c.Output(), filepath.Dir(c.Keystore()), c.PatchBundles()} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return err
		}
	}
	return nil
}

// FromEnv builds a Config; getenv is os.Getenv in production.
func FromEnv(getenv func(string) string) (Config, error) {
	def := func(k, d string) string {
		if v := strings.TrimSpace(getenv(k)); v != "" {
			return v
		}
		return d
	}
	flag := func(k string) bool {
		v := strings.ToLower(strings.TrimSpace(getenv(k)))
		return v == "1" || v == "true" || v == "yes"
	}
	c := Config{
		DataDir:                   def("DATA_DIR", "/data"),
		MorpheJar:                 def("MORPHE_JAR", "/opt/morphe/morphe.jar"),
		PatchesRepos:              splitRepos(def("PATCHES_REPO", "ajstrick81/morphe-androidtv-patches")),
		Prerelease:                flag("PATCHES_PRERELEASE"),
		FlareSolverrURL:           strings.TrimRight(def("FLARESOLVERR_URL", ""), "/"),
		DirectOK:                  !flag("APKMIRROR_DIRECT_DISABLED"),
		AllowUnverifiedSignature:  flag("ALLOW_UNVERIFIED_SIGNATURES"),
		WebBind:                   def("WEB_BIND", "0.0.0.0"),
		PublicBind:                def("PUBLIC_BIND", "127.0.0.1"),
		AllowedHostSuffixes:       splitList(def("ALLOWED_HOST_SUFFIXES", "")),
		PatchSourcesAllowedOwners: splitList(def("PATCH_SOURCES_ALLOWED_OWNERS", "")),
		TelegramToken:             def("TELEGRAM_BOT_TOKEN", ""),
		TelegramChat:              def("TELEGRAM_CHAT_ID", ""),
		GitHubToken:               def("GITHUB_TOKEN", ""),
		AgentAPK:                  def("TVAGENT_APK", "/opt/tvagent/tvagent.apk"),
	}
	var err error
	for k, to := range map[string]*string{"GITHUB_API_URL": &c.GitHubAPI, "TELEGRAM_API_URL": &c.TelegramAPI, "APKMIRROR_BASE_URL": &c.APKMirrorBase} {
		if *to = strings.TrimRight(def(k, ""), "/"); *to == "" {
			continue
		}
		if u, err := url.Parse(*to); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return c, fmt.Errorf("%s must be an http(s) address", k) // not repeated: it may hold a password
		}
	}
	if c.AgentInterval, err = time.ParseDuration(def("AGENT_INTERVAL", "1h")); err != nil || c.AgentInterval < 15*time.Minute {
		return c, fmt.Errorf("AGENT_INTERVAL must be a duration of at least 15m (e.g. 1h): %q", getenv("AGENT_INTERVAL"))
	}
	if c.AgentAlertAfter, err = time.ParseDuration(def("AGENT_ALERT_AFTER", "168h")); err != nil || c.AgentAlertAfter < 0 {
		return c, fmt.Errorf("AGENT_ALERT_AFTER must be 0 (never) or a duration (e.g. 168h): %q", getenv("AGENT_ALERT_AFTER"))
	}
	if c.AgentUpdateCooldown, err = time.ParseDuration(def("AGENT_UPDATE_COOLDOWN", "24h")); err != nil || c.AgentUpdateCooldown < 0 {
		return c, fmt.Errorf("AGENT_UPDATE_COOLDOWN must be 0 (none) or a duration (e.g. 24h): %q", getenv("AGENT_UPDATE_COOLDOWN"))
	}
	if c.AgentStaleAfter, err = time.ParseDuration(def("AGENT_STALE_AFTER", "168h")); err != nil || c.AgentStaleAfter < 0 {
		return c, fmt.Errorf("AGENT_STALE_AFTER must be 0 (never) or a duration (e.g. 168h): %q", getenv("AGENT_STALE_AFTER"))
	}
	if c.Interval, err = time.ParseDuration(def("INTERVAL", "6h")); err != nil || c.Interval < time.Minute {
		return c, fmt.Errorf("INTERVAL must be a duration of at least 1m (e.g. 6h): %q", getenv("INTERVAL"))
	}
	if c.MirrorGap, err = time.ParseDuration(def("APKMIRROR_MIN_INTERVAL", "4s")); err != nil || c.MirrorGap < 0 {
		return c, fmt.Errorf("APKMIRROR_MIN_INTERVAL must be a duration (e.g. 4s): %q", getenv("APKMIRROR_MIN_INTERVAL"))
	}
	if c.MirrorCooldown, err = time.ParseDuration(def("APKMIRROR_COOLDOWN", "5m")); err != nil || c.MirrorCooldown < time.Second {
		return c, fmt.Errorf("APKMIRROR_COOLDOWN must be a duration of at least 1s (e.g. 5m): %q", getenv("APKMIRROR_COOLDOWN"))
	}
	if c.WebPort, err = strconv.Atoi(def("WEB_PORT", "8093")); err != nil || c.WebPort < 1 || c.WebPort > 65535 {
		return c, fmt.Errorf("WEB_PORT must be a port number: %q", getenv("WEB_PORT"))
	}
	if c.PublicPort, err = strconv.Atoi(def("PUBLIC_PORT", "0")); err != nil || c.PublicPort < 0 || c.PublicPort > 65535 || c.PublicPort == c.WebPort {
		return c, fmt.Errorf("PUBLIC_PORT must be 0 (off) or a port number other than WEB_PORT: %q", getenv("PUBLIC_PORT"))
	}
	if c.FailuresBeforeAlert, err = strconv.Atoi(def("FETCH_FAILURES_BEFORE_ALERT", "3")); err != nil || c.FailuresBeforeAlert < 1 {
		return c, fmt.Errorf("FETCH_FAILURES_BEFORE_ALERT must be 1 or more: %q", getenv("FETCH_FAILURES_BEFORE_ALERT"))
	}
	return c, nil
}

func splitList(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// splitRepos reads a comma or space separated list of owner/name repositories.
func splitRepos(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
