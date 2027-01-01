package config

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDefaults(t *testing.T) {
	c, err := FromEnv(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Interval != 6*time.Hour || c.WebPort != 8093 || !c.DirectOK || c.FailuresBeforeAlert != 3 ||
		c.DataDir != "/data" || c.AgentInterval != time.Hour || c.AgentAlertAfter != 168*time.Hour || c.AgentUpdateCooldown != 24*time.Hour {
		t.Errorf("%+v", c)
	}
	if !strings.HasSuffix(c.Keystore(), "keystore/morphe.keystore") || !strings.HasSuffix(c.Cache(), "work/cache") {
		t.Errorf("paths %s %s", c.Keystore(), c.Cache())
	}
}

func TestOverridesAndValidation(t *testing.T) {
	c, err := FromEnv(env(map[string]string{"INTERVAL": "90m", "WEB_PORT": "9000",
		"APKMIRROR_DIRECT_DISABLED": "1", "FLARESOLVERR_URL": "http://127.0.0.1:8191/", "AGENT_INTERVAL": "30m", "AGENT_ALERT_AFTER": "0", "AGENT_UPDATE_COOLDOWN": "0"}))
	if err != nil || c.AgentInterval != 30*time.Minute || c.AgentAlertAfter != 0 || c.Interval != 90*time.Minute || c.WebPort != 9000 || c.DirectOK || c.FlareSolverrURL != "http://127.0.0.1:8191" {
		t.Errorf("%+v %v", c, err)
	}
	for _, bad := range []map[string]string{{"INTERVAL": "soon"}, {"INTERVAL": "10s"}, {"WEB_PORT": "0"}, {"WEB_PORT": "x"}, {"FETCH_FAILURES_BEFORE_ALERT": "0"}, {"AGENT_INTERVAL": "5m"}, {"AGENT_INTERVAL": "soon"}, {"AGENT_ALERT_AFTER": "-1h"}, {"AGENT_UPDATE_COOLDOWN": "-1h"}, {"PUBLIC_PORT": "x"}, {"PUBLIC_PORT": "-1"}, {"PUBLIC_PORT": "8093"}, {"GITHUB_API_URL": "localhost:1"}, {"TELEGRAM_API_URL": "ftp://x"}} {
		if _, err := FromEnv(env(bad)); err == nil {
			t.Errorf("%v should be rejected", bad)
		}
	}
}

func TestServicesCanBePointedElsewhere(t *testing.T) {
	c, err := FromEnv(env(map[string]string{"GITHUB_API_URL": "http://127.0.0.1:1/", "TELEGRAM_API_URL": "http://127.0.0.1:2"}))
	if err != nil || c.GitHubAPI != "http://127.0.0.1:1" || c.TelegramAPI != "http://127.0.0.1:2" || c.APKMirrorBase != "" {
		t.Errorf("%+v %v", c, err)
	}
}

func TestPatchesRepoIsAFirstRunSeedList(t *testing.T) {
	c, _ := FromEnv(env(nil))
	if len(c.PatchesRepos) != 1 || c.PatchesRepos[0] != "ajstrick81/morphe-androidtv-patches" {
		t.Errorf("the built-in seed is the Android TV patches: %v", c.PatchesRepos)
	}
	c, _ = FromEnv(env(map[string]string{"PATCHES_REPO": "a/b, c/d e/f\ng/h", "DATA_DIR": "/d"}))
	if len(c.PatchesRepos) != 4 || c.PatchesRepos[1] != "c/d" || c.PatchesRepos[3] != "g/h" {
		t.Errorf("%v", c.PatchesRepos)
	}
	if c.PatchBundles() != "/d/patches" {
		t.Errorf("bundles live in the backed-up state volume, not the cache: %s", c.PatchBundles())
	}
}
