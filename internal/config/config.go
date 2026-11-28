// Package config reads settings from environment variables (the same style as Lantern).
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is everything set by the environment.
type Config struct {
	DataDir   string
	MorpheJar string
	// PatchesRepos seeds the patch sources on the very first run only; after that the list lives in
	// settings.json (edited from the page) and every source can be removed.
	PatchesRepos []string
	Prerelease   bool
	BytecodeMode string
	Interval     time.Duration
	// WatchEvery is how often the TVs are looked at between runs (plain TCP, no ADB session, so
	// no notice on the TV), to put the fixed ADB port back after a restart and to keep the page's
	// reachability line current. 0 turns it off.
	WatchEvery time.Duration
	// WatchAlertAfter is how long a TV may stay silent before the watch sends its own Telegram
	// message saying what to do (0 = never; the run's own alert after two failed runs remains).
	// A TV switched off looks the same as one with Wireless debugging off, so this is long.
	WatchAlertAfter time.Duration

	FlareSolverrURL     string
	DirectOK            bool // false with APKMIRROR_DIRECT_DISABLED=true (tests the other routes)
	FailuresBeforeAlert int
	// AllowUnverifiedSignature accepts app files when apksigner is not installed, so no signature
	// can be checked. The image always has apksigner; this is for runs without the Android SDK.
	AllowUnverifiedSignature bool
	// BootHelperAPK is the tiny app that switches Wireless debugging back on after a TV reboot;
	// the image carries it. Empty or missing means the step is skipped.
	BootHelperAPK string
	// VerifyEvery is how often a scheduled run connects to a TV only to check what is really
	// installed; in between it plans from its own records and connects when something needs
	// installing. Run now and Force always connect.
	VerifyEvery time.Duration
	// TVFixedADBPort pins ADB on the TV to a port that never changes (0 = leave it alone, which
	// means the random wireless-debugging port is found each time). Legacy ADB over TCP is not
	// encrypted and leaves a well-known port listening on the LAN, so this is opt-in.
	TVFixedADBPort int
	// ConnectAttempts is how many times a run goes through the whole connect sequence (known port,
	// mDNS, port scan) before it calls a TV unreachable; ConnectRetryWait is the pause after the
	// first failed round, doubling after each further one.
	ConnectAttempts  int
	ConnectRetryWait time.Duration
	// ScanLo, ScanHi bound the port scan that looks for the wireless-debugging port when neither
	// the remembered port nor mDNS found it. adbd picks it from the kernel's ephemeral range.
	ScanLo, ScanHi int
	// MirrorGap is the minimum time between APKMirror requests; MirrorCooldown is the first pause
	// after it pushes back (doubling while it keeps doing so).
	MirrorGap      time.Duration
	MirrorCooldown time.Duration

	WebBind string
	WebPort int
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

	TelegramToken string
	TelegramChat  string
	GitHubToken   string
}

// Dirs under the data volume.
func (c Config) Cache() string    { return filepath.Join(c.DataDir, "work", "cache") }
func (c Config) Input() string    { return filepath.Join(c.DataDir, "work", "input") }
func (c Config) Output() string   { return filepath.Join(c.DataDir, "work", "output") }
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
		BytecodeMode:              def("BYTECODE_MODE", "STRIP_SAFE"),
		FlareSolverrURL:           strings.TrimRight(def("FLARESOLVERR_URL", ""), "/"),
		DirectOK:                  !flag("APKMIRROR_DIRECT_DISABLED"),
		AllowUnverifiedSignature:  flag("ALLOW_UNVERIFIED_SIGNATURES"),
		BootHelperAPK:             def("BOOT_HELPER_APK", "/opt/bootadb/bootadb.apk"),
		WebBind:                   def("WEB_BIND", "0.0.0.0"),
		AllowedHostSuffixes:       splitList(def("ALLOWED_HOST_SUFFIXES", "")),
		PatchSourcesAllowedOwners: splitList(def("PATCH_SOURCES_ALLOWED_OWNERS", "")),
		TelegramToken:             def("TELEGRAM_BOT_TOKEN", ""),
		TelegramChat:              def("TELEGRAM_CHAT_ID", ""),
		GitHubToken:               def("GITHUB_TOKEN", ""),
		AgentAPK:                  def("TVAGENT_APK", "/opt/tvagent/tvagent.apk"),
	}
	var err error
	if c.AgentInterval, err = time.ParseDuration(def("AGENT_INTERVAL", "1h")); err != nil || c.AgentInterval < 15*time.Minute {
		return c, fmt.Errorf("AGENT_INTERVAL must be a duration of at least 15m (e.g. 1h): %q", getenv("AGENT_INTERVAL"))
	}
	if c.AgentAlertAfter, err = time.ParseDuration(def("AGENT_ALERT_AFTER", "26h")); err != nil || c.AgentAlertAfter < 0 {
		return c, fmt.Errorf("AGENT_ALERT_AFTER must be 0 (never) or a duration (e.g. 26h): %q", getenv("AGENT_ALERT_AFTER"))
	}
	if c.Interval, err = time.ParseDuration(def("INTERVAL", "6h")); err != nil || c.Interval < time.Minute {
		return c, fmt.Errorf("INTERVAL must be a duration of at least 1m (e.g. 6h): %q", getenv("INTERVAL"))
	}
	if c.WatchEvery, err = time.ParseDuration(def("WATCH_EVERY", "5m")); err != nil || (c.WatchEvery != 0 && c.WatchEvery < time.Minute) {
		return c, fmt.Errorf("WATCH_EVERY must be 0 (off) or a duration of at least 1m (e.g. 5m): %q", getenv("WATCH_EVERY"))
	}
	if c.WatchAlertAfter, err = time.ParseDuration(def("WATCH_ALERT_AFTER", "3h")); err != nil || c.WatchAlertAfter < 0 {
		return c, fmt.Errorf("WATCH_ALERT_AFTER must be 0 (never) or a duration (e.g. 3h): %q", getenv("WATCH_ALERT_AFTER"))
	}
	if c.MirrorGap, err = time.ParseDuration(def("APKMIRROR_MIN_INTERVAL", "4s")); err != nil || c.MirrorGap < 0 {
		return c, fmt.Errorf("APKMIRROR_MIN_INTERVAL must be a duration (e.g. 4s): %q", getenv("APKMIRROR_MIN_INTERVAL"))
	}
	if c.MirrorCooldown, err = time.ParseDuration(def("APKMIRROR_COOLDOWN", "5m")); err != nil || c.MirrorCooldown < time.Second {
		return c, fmt.Errorf("APKMIRROR_COOLDOWN must be a duration of at least 1s (e.g. 5m): %q", getenv("APKMIRROR_COOLDOWN"))
	}
	if c.VerifyEvery, err = time.ParseDuration(def("VERIFY_EVERY", "168h")); err != nil || c.VerifyEvery < time.Hour {
		return c, fmt.Errorf("VERIFY_EVERY must be a duration of at least 1h (e.g. 168h): %q", getenv("VERIFY_EVERY"))
	}
	if c.TVFixedADBPort, err = strconv.Atoi(def("TV_FIXED_ADB_PORT", "0")); err != nil || c.TVFixedADBPort < 0 || c.TVFixedADBPort > 65535 || (c.TVFixedADBPort > 0 && c.TVFixedADBPort < 1024) {
		return c, fmt.Errorf("TV_FIXED_ADB_PORT must be 0 (off) or a port from 1024 to 65535: %q", getenv("TV_FIXED_ADB_PORT"))
	}
	if c.ConnectAttempts, err = strconv.Atoi(def("CONNECT_ATTEMPTS", "3")); err != nil || c.ConnectAttempts < 1 || c.ConnectAttempts > 10 {
		return c, fmt.Errorf("CONNECT_ATTEMPTS must be from 1 to 10: %q", getenv("CONNECT_ATTEMPTS"))
	}
	if c.ConnectRetryWait, err = time.ParseDuration(def("CONNECT_RETRY_WAIT", "30s")); err != nil || c.ConnectRetryWait < 0 {
		return c, fmt.Errorf("CONNECT_RETRY_WAIT must be a duration (e.g. 30s): %q", getenv("CONNECT_RETRY_WAIT"))
	}
	if c.ScanLo, c.ScanHi, err = ports(def("ADB_SCAN_RANGE", "30000-61000")); err != nil {
		return c, fmt.Errorf("ADB_SCAN_RANGE must be two port numbers low-high (e.g. 30000-61000): %q", getenv("ADB_SCAN_RANGE"))
	}
	if c.WebPort, err = strconv.Atoi(def("WEB_PORT", "8093")); err != nil || c.WebPort < 1 || c.WebPort > 65535 {
		return c, fmt.Errorf("WEB_PORT must be a port number: %q", getenv("WEB_PORT"))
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

// ports reads a "low-high" port range.
func ports(s string) (lo, hi int, err error) {
	loStr, hiStr, ok := strings.Cut(s, "-")
	if !ok {
		return 0, 0, errors.New("not a range")
	}
	if lo, err = strconv.Atoi(strings.TrimSpace(loStr)); err != nil {
		return 0, 0, err
	}
	if hi, err = strconv.Atoi(strings.TrimSpace(hiStr)); err != nil {
		return 0, 0, err
	}
	if lo < 1 || hi > 65535 || lo > hi {
		return 0, 0, errors.New("out of order or out of range")
	}
	return lo, hi, nil
}
