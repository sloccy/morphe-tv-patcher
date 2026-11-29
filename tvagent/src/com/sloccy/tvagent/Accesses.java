package com.sloccy.tvagent;

import android.app.AlarmManager;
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

    static List<Access> all(Context c) {
        String pkg = c.getPackageName();
        Uri me = Uri.parse("package:" + pkg);
        List<Access> l = new ArrayList<>();
        l.add(new Access("puppet", "Operate the TV for you", "lets TV Patcher press the install confirmations for its own updates and switch on its own settings",
                x -> Puppet.connected || puppetEnabled(x), "Accessibility", false)
                .intent(new Intent("android.settings.ACCESSIBILITY_DETAILS_SETTINGS").putExtra("android.intent.extra.COMPONENT_NAME", SERVICE))
                .intent(new Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS)));
        l.add(new Access("install", "Install apps", "needed to install the updates", DeviceFacts::canInstall,
                "ExternalSources|InstallUnknown|ManageAppExternal", true)
                .intent(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, me)));
        l.add(new Access("usage", "Usage access", "sees which app is in front, so that one is not updated while you are in it",
                DeviceFacts::usageAccess, "UsageAccess|UsageStats", true)
                .intent(new Intent(Settings.ACTION_USAGE_ACCESS_SETTINGS, me)).intent(new Intent(Settings.ACTION_USAGE_ACCESS_SETTINGS)));
        l.add(new Access("battery", "Battery optimisation", "lets checks run while the TV rests", DeviceFacts::batteryExempt,
                "HighPower|BatteryOptim|IgnoreBattery", true)
                .intent(new Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))
                .intent(new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, me)));
        l.add(new Access("hibernation", "Keep when unused", "stops Android pausing the app if nobody opens it for months",
                DeviceFacts::hibernationExempt, "AutoRevoke|Hibernat|UnusedApp", true)
                .intent(new Intent(Intent.ACTION_AUTO_REVOKE_PERMISSIONS, me)));
        l.add(new Access("notifications", "Notifications", "the small “waiting for updates” notice", DeviceFacts::notificationsAllowed,
                "AppNotification|NotificationSettings", false)
                .intent(new Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_APP_PACKAGE, pkg)));
        l.add(new Access("overlay", "Display over other apps", "lets it show a confirmation on top of whatever is on screen",
                DeviceFacts::canDrawOverlays, "Overlay|DrawOverApps|SystemAlertWindow", true)
                .intent(new Intent(Settings.ACTION_MANAGE_OVERLAY_PERMISSION, me)));
        l.add(new Access("alarms", "Exact alarms", "wakes a resting TV on time for its check", DeviceFacts::canScheduleExactAlarms,
                "AlarmsAndReminders|ScheduleExactAlarm", true)
                .intent(new Intent(Settings.ACTION_REQUEST_SCHEDULE_EXACT_ALARM, me)));
        l.add(new Access("write", "Modify system settings", "for a future setting that needs it", DeviceFacts::canWriteSettings,
                "WriteSettings|ModifySystem", true)
                .intent(new Intent(Settings.ACTION_MANAGE_WRITE_SETTINGS, me)));
        l.add(new Access("data", "Unrestricted data", "keeps Data Saver from blocking checks in the background", DeviceFacts::backgroundDataAllowed,
                "DataSaver|RestrictBackground|UnrestrictedData", true)
                .intent(new Intent(Settings.ACTION_IGNORE_BACKGROUND_DATA_RESTRICTIONS_SETTINGS, me)));
        l.add(new Access("appinfo", "App info", "Android's own page for this app, where every other switch lives", x -> true,
                "InstalledAppDetails|AppInfo", false)
                .intent(new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, me)));
        if (Build.VERSION.SDK_INT < 31) l.removeIf(a -> a.key.equals("alarms"));
        return l;
    }

    static Access byKey(Context c, String key) {
        for (Access a : all(c)) {
            if (a.key.equals(key)) return a;
        }
        return null;
    }

    static boolean exactAlarms(Context c) {
        AlarmManager am = (AlarmManager) c.getSystemService(Context.ALARM_SERVICE);
        return am != null && am.canScheduleExactAlarms();
    }
}
