package com.sloccy.tvagent;

import android.content.Context;
import android.content.Intent;
import android.net.Uri;
import android.os.Build;
import android.provider.Settings;

import java.util.ArrayList;
import java.util.List;
import java.util.function.Predicate;

/**
 * Every access the app could use, each with how to tell whether it is on, the screens that are meant
 * to open it (list-style first: on this kind of TV the "request" dialogs often close at once), and
 * the names of the settings activities it is likely to live in, for finding it on a TV whose
 * firmware does not use the standard intent.
 */
final class Accesses {
    private Accesses() {}

    static final class Access {
        final String key;
        final String name;
        final String why;
        final Predicate<Context> granted;
        final List<Intent> intents = new ArrayList<>();
        final String pattern;     // regex on the class names of settings activities
        final boolean puppetable; // the puppeteer can flip it by itself once it is switched on
        String path = "";         // where a person finds it in Settings, for when no screen will open
        String[] nav = null;      // the menu entries the puppeteer clicks through from Settings' front page

        Access(String key, String name, String why, Predicate<Context> granted, String pattern, boolean puppetable) {
            this.key = key;
            this.name = name;
            this.why = why;
            this.granted = granted;
            this.pattern = pattern;
            this.puppetable = puppetable;
        }

        Access intent(Intent i) {
            intents.add(i);
            return this;
        }

        Access path(String p) {
            path = p;
            return this;
        }

        /** The menu entries, as keywords, from Settings' front page down to this access's own entry. */
        Access nav(String... steps) {
            nav = steps;
            return this;
        }
    }

    static final String SERVICE = "com.sloccy.tvagent/com.sloccy.tvagent.PuppetService";

    /** Whether the accessibility service is switched on, read from Settings (no permission needed). */
    static boolean puppetEnabled(Context c) {
        try {
            String s = Settings.Secure.getString(c.getContentResolver(), Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES);
            return s != null && (s.contains(SERVICE) || s.contains("com.sloccy.tvagent/.PuppetService"));
        } catch (Exception e) {
            return false;
        }
    }

    /**
     * Adds the accessibility service back to Android's enabled list. Works only when someone has granted this app
     * WRITE_SECURE_SETTINGS over ADB (once); otherwise Android refuses and nothing changes. Other services in the list are kept.
     */
    static boolean reenablePuppet(Context c) {
        try {
            if (c.checkSelfPermission("android.permission.WRITE_SECURE_SETTINGS") != android.content.pm.PackageManager.PERMISSION_GRANTED) return false;
            String cur = Settings.Secure.getString(c.getContentResolver(), Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES);
            if (cur == null) cur = "";
            if (!puppetEnabled(c)) {
                Settings.Secure.putString(c.getContentResolver(), Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES, cur.isEmpty() ? SERVICE : cur + ":" + SERVICE);
            }
            Settings.Secure.putString(c.getContentResolver(), Settings.Secure.ACCESSIBILITY_ENABLED, "1");
            return puppetEnabled(c);
        } catch (Exception e) {
            return false;
        }
    }

    static List<Access> all(Context c) {
        String pkg = c.getPackageName();
        Uri me = Uri.parse("package:" + pkg);
        List<Access> l = new ArrayList<>();
        l.add(new Access("puppet", "Operate the TV for you", "lets TV Patcher press the install confirmations for its own updates and switch on its own settings",
                x -> Puppet.connected || puppetEnabled(x), "Accessibility(Settings)?(Activity|Fragment)?$", false) // not the captions, colours or shortcuts
                .intent(new Intent("android.settings.ACCESSIBILITY_DETAILS_SETTINGS").putExtra("android.intent.extra.COMPONENT_NAME", SERVICE))
                .intent(new Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS))
                .path("Settings → Device Preferences → Accessibility → TV Patcher"));
        l.add(new Access("install", "Install apps", "needed to install the updates", DeviceFacts::canInstall,
                "ExternalSources|InstallUnknown|ManageAppExternal", true)
                .intent(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, me))
                .path("Settings → Apps → Special app access → Install unknown apps").nav("apps", "special app access", "install unknown"));
        l.add(new Access("usage", "Usage access", "sees which app is in front, so that one is not updated while you are in it",
                DeviceFacts::usageAccess, "UsageAccess|UsageStats|AppUsage", true)
                .intent(new Intent(Settings.ACTION_USAGE_ACCESS_SETTINGS, me)).intent(new Intent(Settings.ACTION_USAGE_ACCESS_SETTINGS))
                .path("Settings → Apps → Special app access → Usage access").nav("apps", "special app access", "usage access"));
        l.add(new Access("battery", "Battery optimisation", "lets checks run while the TV rests", DeviceFacts::batteryExempt,
                "HighPower|BatteryOptim|IgnoreBattery", true)
                .intent(new Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))
                .intent(new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, me))
                .path("Settings → Apps → Special app access → Energy optimization (battery optimization)").nav("apps", "special app access", "energy optimi|battery optimi"));
        l.add(new Access("hibernation", "Keep when unused", "stops Android pausing the app if nobody opens it for months",
                DeviceFacts::hibernationExempt, "AutoRevoke|Hibernat|UnusedApp", false)
                .path("Settings → Apps → Unused apps").nav("apps", "unused apps"));
        l.add(new Access("overlay", "Display over other apps", "lets it answer Android's confirmation for a new app while TV Patcher is not open",
                DeviceFacts::canDrawOverlays, "Overlay|DrawOverApps|SystemAlert", true)
                .intent(new Intent(Settings.ACTION_MANAGE_OVERLAY_PERMISSION, me))
                .path("Settings → Apps → Special app access → Display over other apps").nav("apps", "special app access", "display over"));
        l.add(new Access("write", "Modify system settings", "for a future setting that needs it", DeviceFacts::canWriteSettings,
                "WriteSettings|ModifySystem", true)
                .intent(new Intent(Settings.ACTION_MANAGE_WRITE_SETTINGS, me))
                .path("Settings → Apps → Special app access → Modify system settings").nav("apps", "special app access", "modify system"));
        l.add(new Access("data", "Unrestricted data", "keeps Data Saver from blocking checks in the background", DeviceFacts::backgroundDataAllowed,
                "DataSaver|RestrictBackground|UnrestrictedData", true)
                .intent(new Intent(Settings.ACTION_IGNORE_BACKGROUND_DATA_RESTRICTIONS_SETTINGS, me))
                .path("Settings → Apps → Special app access → Unrestricted data usage").nav("apps", "special app access", "unrestricted data"));
        l.add(new Access("appinfo", "App info", "Android's own page for this app, where every other switch lives", x -> true,
                "InstalledAppDetails|AppInfo", false)
                .intent(new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, me)));
        return l;
    }

    /** What keeping the apps up to date without anybody's help takes. */
    static final String[] ESSENTIAL = {"puppet", "install", "overlay", "usage", "battery"};

    /**
     * A person chose to go on without the accessibility service, as they must where Android blocks it for an app that came from a
     * browser. Nobody is asked for it again, nor for what only serves it: the app works without, a person answers Android instead.
     */
    static boolean refused(Context c) {
        return !Puppet.connected && new Prefs(c).getInt("puppet_refused", 0) == 1;
    }

    /** The essential accesses that are still off. */
    static List<String> missing(Context c) {
        List<String> l = new ArrayList<>();
        boolean refused = refused(c);
        for (String k : ESSENTIAL) {
            if (refused && !k.equals("install") && !k.equals("usage")) continue;
            Access a = byKey(c, k);
            if (a != null && !a.granted.test(c)) l.add(k);
        }
        return l;
    }

    /** Notes which of them are on, to tell later whether a restart lost one. */
    static void remember(Context c, Prefs prefs) {
        StringBuilder on = new StringBuilder();
        for (String k : ESSENTIAL) {
            Access a = byKey(c, k);
            if (a != null && !k.equals("puppet") && a.granted.test(c)) on.append(k).append(' ');
        }
        prefs.put("access_on", on.toString().trim());
        prefs.putInt("access_boot", boots(c));
    }

    /** Somebody was in Settings and may have switched one off: noted at once, or a restart would pass for the reason. */
    static void noteChange(Context c, Prefs prefs) {
        if (prefs.getInt("access_boot", 0) == boots(c)) remember(c, prefs); // else what the restart lost is still to be repaired
    }

    /**
     * What was on before the device restarted and is off now: Android writes these switches to disk late, so a TV that
     * loses power soon after they were set forgets them. One that went off without a restart was switched off by a person.
     */
    static List<String> lost(Context c, Prefs prefs) {
        List<String> l = new ArrayList<>();
        if (prefs.getInt("access_boot", 0) == boots(c)) return l;
        List<String> was = java.util.Arrays.asList(prefs.get("access_on").split(" "));
        for (String k : missing(c)) {
            if (was.contains(k)) l.add(k);
        }
        return l;
    }

    private static int boots(Context c) {
        return Settings.Global.getInt(c.getContentResolver(), Settings.Global.BOOT_COUNT, 0);
    }

    static Access byKey(Context c, String key) {
        for (Access a : all(c)) {
            if (a.key.equals(key)) return a;
        }
        return null;
    }
}
