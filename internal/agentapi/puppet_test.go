package agentapi

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The puppeteer in the TV app may press buttons in other apps' windows. What it is allowed to press
// is decided by tvagent/.../PuppetRules.java, plain Java with no Android types, so the safety rules
// are checked here by running it with a handful of windows.
func TestThePuppeteersClickRules(t *testing.T) {
	javaBin, err := exec.LookPath("java")
	if err != nil {
		t.Skip("no java")
	}
	out, _ := exec.CommandContext(context.Background(), javaBin, "--version").CombinedOutput() //nolint:gosec // java found on PATH, for a test
	major := 0
	if m := regexp.MustCompile(`\b(\d+)[.\s]`).FindStringSubmatch(string(out)); len(m) == 2 {
		major, _ = strconv.Atoi(m[1])
	}
	if major < 22 {
		t.Skip("running several source files needs Java 22 or newer")
	}
	src, err := os.ReadFile("../../tvagent/src/com/sloccy/tvagent/PuppetRules.java")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	java := regexp.MustCompile(`(?m)^package .*\n`).ReplaceAllString(string(src), "")
	if err := os.WriteFile(filepath.Join(dir, "PuppetRules.java"), []byte(java), 0o600); err != nil { //nolint:gosec // a temp dir
		t.Fatal(err)
	}
	const main = `import java.util.*;
public class Main {
  static List<String> L(String... s) { return Arrays.asList(s); }
  static void p(String name, Object v) { System.out.println(name + "=" + v); }
  public static void main(String[] a) {
    String PI = "com.google.android.packageinstaller";
    PuppetRules.Expect up = new PuppetRules.Expect("install", "com.netflix.ninja", "Netflix", 1000);
    p("update_named", PuppetRules.pickButton(up, 500, PI, L("Do you want to update Netflix?"), L("Cancel", "Update"), L(PI + ":id/cancel_button", PI + ":id/ok_button")));
    p("other_app", PuppetRules.pickButton(up, 500, PI, L("Do you want to update Prime Video?"), L("Cancel", "Update"), L(PI + ":id/cancel_button", PI + ":id/ok_button")));
    p("expired", PuppetRules.pickButton(up, 2000, PI, L("Do you want to update Netflix?"), L("Cancel", "Update"), L("", "")));
    p("not_an_installer_window", PuppetRules.pickButton(up, 500, "com.netflix.ninja", L("Netflix"), L("Cancel", "Update"), L("", "")));
    p("no_expectation", PuppetRules.pickButton(null, 500, PI, L("Do you want to update Netflix?"), L("Cancel", "Update"), L("", "")));
    p("open_is_never_pressed", PuppetRules.pickButton(up, 500, PI, L("Netflix installed"), L("Done", "Open"), L("", "")));
    p("play_protect_by_package", PuppetRules.pickButton(up, 500, "com.google.android.gms", L("Scan com.netflix.ninja?"), L("Don't install", "Install anyway"), L("", "")));
    p("dont_install_is_never_pressed", PuppetRules.pickButton(up, 500, "com.google.android.gms", L("Netflix"), L("Don't install", "More details"), L("", "")));
    PuppetRules.Expect un = new PuppetRules.Expect("uninstall", "com.netflix.ninja", "Netflix", 1000);
    p("uninstall_ok", PuppetRules.pickButton(un, 500, PI, L("Do you want to uninstall Netflix?"), L("Cancel", "OK"), L(PI + ":id/cancel_button", "android:id/button1")));
    p("uninstall_does_not_press_update", PuppetRules.pickButton(un, 500, PI, L("Netflix"), L("Cancel", "Update"), L("", "")));
    p("positive_id_but_cancel_text", PuppetRules.pickButton(up, 500, PI, L("Netflix"), L("Cancel"), L("android:id/button1")));
    p("tiny_label_does_not_match_everything", PuppetRules.pickButton(new PuppetRules.Expect("install", "", "a", 1000), 500, PI, L("Do you want to install a bank app?"), L("Install"), L("")));
    p("row", PuppetRules.pickRow(L("Chrome", "TV Patcher", "YouTube"), "tv patcher"));
    p("no_row", PuppetRules.pickRow(L("Chrome", "YouTube"), "TV Patcher"));
    p("switch_off", PuppetRules.pickSwitch(Arrays.asList(false, true, true), Arrays.asList(false, true, false), false));
    p("no_switch_off", PuppetRules.pickSwitch(Arrays.asList(true, true), Arrays.asList(true, true), false));
    p("switch_on", PuppetRules.pickSwitch(Arrays.asList(true, true), Arrays.asList(false, true), true));
    p("battery_choice", PuppetRules.pickUnrestricted(L("Optimize", "Don’t optimize")));
    p("label_exact_wins", PuppetRules.pickLabel(L("Apps", "All apps", "Special app access"), "special app access"));
    p("label_contains", PuppetRules.pickLabel(L("Battery optimization", "Usage access"), "battery optimi"));
    p("label_spelling", PuppetRules.pickLabel(L("Battery optimisation"), "battery optimi"));
    p("label_prefers_exact", PuppetRules.pickLabel(L("See all apps", "Apps"), "apps"));
    p("label_none", PuppetRules.pickLabel(L("Network", "Sound"), "apps"));
    p("label_other_name", PuppetRules.pickLabel(L("Usage access", "Energy optimization", "Display over other apps"), "battery optimi|energy optimi"));
    p("label_first_name_wins", PuppetRules.pickLabel(L("Energy optimization", "Battery optimization"), "battery optimi|energy optimi"));
    p("uninstall_other_key", PuppetRules.needsUninstall(true, "INSTALL_FAILED_UPDATE_INCOMPATIBLE: Package com.x signatures do not match previously installed version; ignoring!"));
    p("uninstall_downgrade", PuppetRules.needsUninstall(false, "INSTALL_FAILED_VERSION_DOWNGRADE: Downgrade detected"));
    p("uninstall_conflict_no_words", PuppetRules.needsUninstall(true, ""));
    p("uninstall_failure_no_words", PuppetRules.needsUninstall(false, null));
    p("uninstall_wrong_cpu", PuppetRules.needsUninstall(false, "INSTALL_FAILED_NO_MATCHING_ABIS: Failed to extract native libraries, res=-113"));
    p("uninstall_old_android", PuppetRules.needsUninstall(false, "INSTALL_FAILED_OLDER_SDK"));
    p("uninstall_other_app_in_the_way", PuppetRules.needsUninstall(true, "INSTALL_FAILED_CONFLICTING_PROVIDER: used by com.y"));
    p("uninstall_broken_file", PuppetRules.needsUninstall(false, "INSTALL_PARSE_FAILED_INCONSISTENT_CERTIFICATES"));
    p("said_no", PuppetRules.saidNo("INSTALL_FAILED_ABORTED: User rejected permissions"));
    p("said_nothing", PuppetRules.saidNo("INSTALL_FAILED_ABORTED: Session was abandoned"));
    p("why_cpu", PuppetRules.installFailure(false, "INSTALL_FAILED_NO_MATCHING_ABIS: res=-113", "x"));
    p("why_space", PuppetRules.installFailure(true, "", "x"));
    p("why_other", PuppetRules.installFailure(false, "odd", "x"));
    p("restricted_old_android", PuppetRules.restricted(31, 1));
    for (int sdk : new int[]{30, 31, 32, 33, 34, 35}) p("silent_" + sdk, PuppetRules.silentUpdates(sdk));
    p("restricted_allowed", PuppetRules.restricted(34, 0));
    p("restricted_ignored", PuppetRules.restricted(34, 1));
    p("restricted_errored", PuppetRules.restricted(34, 2));
    p("restricted_unknown", PuppetRules.restricted(34, 3));
    java.util.Set<String> quiet = new java.util.HashSet<>(Arrays.asList("com.spocky.projengmenu", "com.google.android.apps.tv.dreamx"));
    String me = "com.sloccy.tvagent";
    p("view_screen_off", PuppetRules.viewing(false, true, "com.netflix.ninja", quiet, me));
    p("view_playing", PuppetRules.viewing(true, true, "com.spocky.projengmenu", quiet, me));
    p("view_app_in_front", PuppetRules.viewing(true, false, "com.netflix.ninja.clone", quiet, me));
    p("view_home_screen", PuppetRules.viewing(true, false, "com.spocky.projengmenu", quiet, me));
    p("view_screensaver", PuppetRules.viewing(true, false, "com.google.android.apps.tv.dreamx", quiet, me));
    p("view_settings", PuppetRules.viewing(true, false, "com.android.tv.settings", quiet, me));
    p("view_our_own_app", PuppetRules.viewing(true, false, me, quiet, me));
    p("view_unknown_front_silent", PuppetRules.viewing(true, false, null, quiet, me));
    p("wake_off", PuppetRules.mayWake(false, false, "22:00", "08:00", 720));
    p("wake_any_hour", PuppetRules.mayWake(true, false, "22:00", "08:00", 180));
    p("wake_day", PuppetRules.mayWake(true, true, "22:00", "08:00", 720));
    p("wake_before_midnight", PuppetRules.mayWake(true, true, "22:00", "08:00", 1380));
    p("wake_after_midnight", PuppetRules.mayWake(true, true, "22:00", "08:00", 180));
    p("wake_at_start", PuppetRules.mayWake(true, true, "22:00", "08:00", 1320));
    p("wake_at_end", PuppetRules.mayWake(true, true, "22:00", "08:00", 480));
    p("wake_same_day_inside", PuppetRules.mayWake(true, true, "13:00", "15:00", 840));
    p("wake_same_day_outside", PuppetRules.mayWake(true, true, "13:00", "15:00", 960));
    p("wake_unreadable_window", PuppetRules.mayWake(true, true, "", "", 720));
    p("readable_installer", PuppetRules.readable(PI));
    p("readable_netflix", PuppetRules.readable("com.netflix.ninja"));
    p("readable_tv_settings", PuppetRules.readable("com.android.tv.settings"));
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "Main.java"), []byte(main), 0o600); err != nil { //nolint:gosec // a temp dir
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), javaBin, "Main.java") //nolint:gosec // our own test program
	cmd.Dir = dir
	got, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("java: %v\n%s", err, got)
	}
	want := map[string]string{
		"update_named": "1", "other_app": "-1", "expired": "-1", "not_an_installer_window": "-1", "no_expectation": "-1",
		"open_is_never_pressed": "-1", "play_protect_by_package": "1", "dont_install_is_never_pressed": "-1",
		"uninstall_ok": "1", "uninstall_does_not_press_update": "-1", "positive_id_but_cancel_text": "-1",
		"tiny_label_does_not_match_everything": "-1", "row": "1", "no_row": "-1", "switch_off": "2", "no_switch_off": "-1", "switch_on": "1",
		"battery_choice":   "1",
		"label_exact_wins": "2", "label_contains": "0", "label_spelling": "0", "label_prefers_exact": "1", "label_none": "-1", "label_other_name": "1", "label_first_name_wins": "1",
		"uninstall_other_key": "true", "uninstall_downgrade": "true", "uninstall_conflict_no_words": "true", "uninstall_failure_no_words": "false",
		"uninstall_wrong_cpu": "false", "uninstall_old_android": "false", "uninstall_other_app_in_the_way": "false", "uninstall_broken_file": "false",
		"said_no": "true", "said_nothing": "false",
		"why_cpu": "This build is not made for this TV's processor.", "why_space": "There is not enough free space on the TV.", "why_other": "x",
		"restricted_old_android": "not applicable", "restricted_allowed": "allowed", "restricted_ignored": "blocked",
		"restricted_errored": "blocked", "restricted_unknown": "unknown", "view_screen_off": "false", "view_playing": "true", "view_app_in_front": "true", "view_home_screen": "false",
		"view_screensaver": "false", "view_settings": "false", "view_our_own_app": "false", "view_unknown_front_silent": "false",
		"silent_30": "false", "silent_31": "true", "silent_32": "true", "silent_33": "true", "silent_34": "true", "silent_35": "true",
		"wake_off": "false", "wake_any_hour": "true", "wake_day": "true", "wake_before_midnight": "false", "wake_after_midnight": "false",
		"wake_at_start": "false", "wake_at_end": "true", "wake_same_day_inside": "false", "wake_same_day_outside": "true", "wake_unreadable_window": "false",
		"readable_installer": "true", "readable_netflix": "false", "readable_tv_settings": "true",
	}
	seen := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(got)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		seen[k] = v
	}
	for k, w := range want {
		if seen[k] != w {
			t.Errorf("%s = %q, want %q", k, seen[k], w)
		}
	}
}
