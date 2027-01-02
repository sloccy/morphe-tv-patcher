package com.sloccy.tvagent;

import java.util.Arrays;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;
import java.util.Set;

/**
 * What the puppeteer is allowed to click, as plain Java with no Android types, so it can be tested
 * on a desktop. The service only collects the words and ids on a window and asks these rules.
 *
 * The rule that matters most: a button in an installer window is only ever pressed while the app
 * itself has just started that install or uninstall, and only when the window names that app.
 */
final class PuppetRules {
    private PuppetRules() {}

    /** An install or uninstall this app started and is waiting for the system to ask about. */
    static final class Expect {
        final String kind;   // "install" or "uninstall"
        final String pkg;
        final String label;  // what the system shows as the app's name
        final long until;    // epoch ms

        Expect(String kind, String pkg, String label, long until) {
            this.kind = kind;
            this.pkg = pkg;
            this.label = label == null ? "" : label;
            this.until = until;
        }
    }

    private static final Set<String> INSTALLER = new HashSet<>(Arrays.asList(
            "com.google.android.packageinstaller", "com.android.packageinstaller",
            "com.google.android.permissioncontroller", "com.android.permissioncontroller",
            "com.google.android.gms", "com.android.vending"));

    private static final Set<String> SETTINGS = new HashSet<>(Arrays.asList(
            "com.android.tv.settings", "com.android.settings", "com.google.android.tv.settings",
            "com.google.android.permissioncontroller", "com.android.permissioncontroller"));

    static boolean isInstaller(String pkg) { return pkg != null && INSTALLER.contains(pkg); }

    static boolean isSettings(String pkg) { return pkg != null && SETTINGS.contains(pkg); }

    /** The only windows whose contents the service ever reads. Everything else, it sees the package name of and nothing more. */
    static boolean readable(String pkg) { return isInstaller(pkg) || isSettings(pkg); }

    private static String norm(String s) {
        return s == null ? "" : s.replace('’', '\'').toLowerCase(Locale.ROOT).trim();
    }

    private static final List<String> INSTALL_WORDS = Arrays.asList("install", "update", "ok", "continue", "install anyway");
    private static final List<String> UNINSTALL_WORDS = Arrays.asList("uninstall", "ok", "delete");
    private static final List<String> BUTTON_IDS = Arrays.asList("ok_button", "button1", "continue_button", "install_button", "permission_allow_button");

    /** Whether the window's text names the app the expectation is about. */
    static boolean namesApp(Expect e, List<String> windowTexts) {
        String label = norm(e.label);
        String pkg = norm(e.pkg);
        for (String t : windowTexts) {
            String n = norm(t);
            if (n.isEmpty()) continue;
            if (label.length() >= 2 && n.contains(label)) return true;
            if (!pkg.isEmpty() && n.contains(pkg)) return true;
        }
        return false;
    }

    /**
     * Which button to press in an installer window, as an index into the buttons, or -1 for none.
     * None when there is no live expectation, it has expired, the window is not an installer window,
     * the window does not name the app, or no button is one we press. Never "Open", "Cancel" or "Don't install".
     */
    static int pickButton(Expect e, long now, String windowPkg, List<String> windowTexts, List<String> buttonTexts, List<String> buttonIds) {
        if (e == null || now > e.until || !isInstaller(windowPkg) || !namesApp(e, windowTexts)) return -1;
        List<String> words = e.kind.equals("uninstall") ? UNINSTALL_WORDS : INSTALL_WORDS;
        // a button whose id says it is the positive one wins
        for (int i = 0; i < buttonIds.size(); i++) {
            String id = norm(buttonIds.get(i));
            for (String want : BUTTON_IDS) {
                if (id.endsWith("/" + want) || id.equals(want)) {
                    if (!words.contains(norm(buttonTexts.get(i))) && !buttonTexts.get(i).isEmpty()) continue; // an id named like a positive button but labelled something else
                    return i;
                }
            }
        }
        for (int i = 0; i < buttonTexts.size(); i++) {
            if (words.contains(norm(buttonTexts.get(i)))) return i;
        }
        return -1;
    }

    /**
     * Whether someone is watching the TV, which is when nothing may pop a dialog over the screen. Not watching: the screen is
     * off, or nothing is playing and what is in front is the home screen, the screensaver, Settings, the installer or TV
     * Patcher itself. Watching: something is playing, or any other app is in front. quiet lists the packages that count as
     * "not watching" (the launchers, the screensaver); front is null when it cannot be known, in which case only sound counts.
     */
    static boolean viewing(boolean screenOn, boolean playing, String front, Set<String> quiet, String self) {
        if (!screenOn) return false;
        if (playing) return true;
        if (front == null) return false;
        if (front.equals(self) || isSettings(front) || isInstaller(front) || quiet.contains(front)) return false;
        return true;
    }

    /** Minutes since midnight for "HH:MM", or -1 when it is not a time. */
    static int minuteOf(String t) {
        if (t == null || !t.matches("([01]\\d|2[0-3]):[0-5]\\d")) return -1;
        return Integer.parseInt(t.substring(0, 2)) * 60 + Integer.parseInt(t.substring(3));
    }

    /**
     * Whether the device may be woken at this minute of its day. The no-wake window includes its start, not its end, and
     * may cross midnight. A window that cannot be read means no waking: better a late update than a TV on at night.
     */
    static boolean mayWake(boolean enabled, boolean quiet, String from, String to, int now) {
        if (!enabled) return false;
        if (!quiet) return true;
        int a = minuteOf(from), b = minuteOf(to);
        if (a < 0 || b < 0 || a == b) return false;
        boolean inside = a < b ? now >= a && now < b : now >= a || now < b;
        return !inside;
    }

    /** The row on a settings list whose text is this app's name, or -1. */
    static int pickRow(List<String> texts, String label) {
        String want = norm(label);
        for (int i = 0; i < texts.size(); i++) {
            if (norm(texts.get(i)).equals(want)) return i;
        }
        return -1;
    }

    /**
     * The entry on a settings list that is this step of a path (such as "Special app access"): the one whose text is exactly
     * that, else the first that contains it, ignoring case. A keyword rather than the whole label lets "Battery optimi"
     * match both "optimization" and "optimisation"; several names can be given with "|" because makers rename these
     * screens (this TV calls battery optimisation "Energy optimization").
     */
    static int pickLabel(List<String> texts, String keyword) {
        for (String alt : keyword.split("\\|")) {
            String want = norm(alt);
            if (want.isEmpty()) continue;
            for (int i = 0; i < texts.size(); i++) {
                if (norm(texts.get(i)).equals(want)) return i;
            }
        }
        for (String alt : keyword.split("\\|")) {
            String want = norm(alt);
            if (want.isEmpty()) continue;
            for (int i = 0; i < texts.size(); i++) {
                if (norm(texts.get(i)).contains(want)) return i;
            }
        }
        return -1;
    }

    /**
     * What Android's "restricted settings" check says about this app, in words. mode is the AppOps answer for
     * "android:access_restricted_settings": 0 allowed, 1 ignored, 2 errored, anything else unknown. Before Android 13
     * there is no such restriction.
     */
    static String restricted(int sdk, int mode) {
        if (sdk < 33) return "not applicable";
        if (mode == 0) return "allowed";
        if (mode == 1 || mode == 2) return "blocked";
        return "unknown";
    }

    /**
     * Whether an uninstall is what gets past a refused update: the installed copy has another signing key or is newer. An uninstall
     * costs the person their login, so every other refusal (wrong CPU, Android too old, no room, a broken file, another app in the
     * way) leaves the installed copy alone. Android's words decide; its bare "conflict" only when it gives none.
     */
    static boolean needsUninstall(boolean conflict, String message) {
        String m = message == null ? "" : message.toUpperCase(java.util.Locale.ROOT);
        if (m.trim().isEmpty()) return conflict;
        return m.contains("FAILED_UPDATE_INCOMPATIBLE") || m.contains("VERSION_DOWNGRADE") || m.contains("SIGNATURES DO NOT MATCH")
                || m.contains("SIGNATURES_DO_NOT_MATCH");
    }

    /** Whether Android says a person turned the install down; it also stops installs for reasons of its own. */
    static boolean saidNo(String message) {
        return message != null && message.toUpperCase(java.util.Locale.ROOT).contains("USER REJECTED");
    }

    /** What a failed install means, in plain words, or other when Android's message is not one of the common ones. */
    static String installFailure(boolean storage, String message, String other) {
        String m = message == null ? "" : message.toUpperCase(java.util.Locale.ROOT);
        if (storage || m.contains("INSUFFICIENT_STORAGE")) return "There is not enough free space on the TV.";
        if (m.contains("NO_MATCHING_ABIS") || m.contains("CPU_ABI_INCOMPATIBLE")) return "This build is not made for this TV's processor.";
        if (m.contains("OLDER_SDK")) return "This app needs a newer Android than this TV has.";
        if (m.contains("CONFLICTING_PROVIDER") || m.contains("DUPLICATE_PERMISSION")) return "Another app on the TV is in its way: " + message;
        return other;
    }

    /**
     * Whether this Android can update an app with no screen at all, for the app that installed it. New in Android 12 (API 31);
     * before that every install is confirmed, by a person or the puppeteer.
     */
    static boolean silentUpdates(int sdk) {
        return sdk >= 31;
    }

    /** The first switch or checkbox in the given state, or -1. */
    static int pickSwitch(List<Boolean> checkable, List<Boolean> checked, boolean on) {
        for (int i = 0; i < checkable.size(); i++) {
            if (checkable.get(i) && checked.get(i) == on) return i;
        }
        return -1;
    }

    /** On a battery-optimisation choice, the option that stops Android restricting the app: "Don't optimize" / "Allow". */
    static int pickUnrestricted(List<String> texts) {
        for (int i = 0; i < texts.size(); i++) {
            String n = norm(texts.get(i));
            if (n.startsWith("don't optimi") || n.startsWith("dont optimi") || n.startsWith("don't optimise") || n.equals("allow") || n.equals("unrestricted")) return i;
        }
        return -1;
    }
}
